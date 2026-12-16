package sessoes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	_ "modernc.org/sqlite"
)

var configurarDispositivo sync.Once

// FabricaWhatsmeow cria clientes whatsmeow reais, com o store em
// <pasta>/sessão.db. Para os testes, use o Falso.
func FabricaWhatsmeow(log *slog.Logger) Fabrica {
	configurarDispositivo.Do(func() {
		// O celular entrega o histórico completo no pareamento (só lido nessa hora).
		store.DeviceProps.RequireFullSync = proto.Bool(true)
		store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()
		store.DeviceProps.HistorySyncConfig.FullSyncDaysLimit = proto.Uint32(3650)
		store.DeviceProps.HistorySyncConfig.FullSyncSizeMbLimit = proto.Uint32(10240)
	})
	return func(contaID, pasta string) (Cliente, error) {
		wl := logWA{log: log.With("conta", contaID), modulo: "whatsmeow"}
		dsn := "file:" + filepath.Join(pasta, ArquivoSessao) +
			"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
		container := sqlstore.NewWithDB(db, "sqlite3", wl.Sub("store"))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := container.Upgrade(ctx); err != nil {
			db.Close()
			return nil, fmt.Errorf("preparar %s: %w", ArquivoSessao, err)
		}
		dev, err := container.GetFirstDevice(ctx)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("ler dispositivo: %w", err)
		}
		w := &clienteWA{container: container, log: wl}
		w.cli = w.novoCliente(dev)
		return w, nil
	}
}

type clienteWA struct {
	container *sqlstore.Container
	log       waLog.Logger

	mu      sync.Mutex
	cli     *whatsmeow.Client
	handler func(any)
}

func (w *clienteWA) novoCliente(dev *store.Device) *whatsmeow.Client {
	cli := whatsmeow.NewClient(dev, w.log.Sub("cliente"))
	// A reconexão é do supervisor do Gerente, com backoff próprio.
	cli.EnableAutoReconnect = false
	cli.AddEventHandler(func(evt any) { w.despachar(cli, evt) })
	return cli
}

func (w *clienteWA) atual() *whatsmeow.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cli
}

func (w *clienteWA) despachar(cli *whatsmeow.Client, evt any) {
	w.mu.Lock()
	h, atual := w.handler, w.cli == cli
	w.mu.Unlock()
	if !atual || h == nil {
		return
	}
	// Sem a reconexão automática, o whatsmeow não derruba uma conexão cujo
	// keepalive morreu; derrubamos aqui para o supervisor reconectar.
	if v, ok := evt.(*events.KeepAliveTimeout); ok && time.Since(v.LastSuccess) > whatsmeow.KeepAliveMaxFailTime {
		go func() {
			cli.Disconnect()
			h(&events.Disconnected{})
		}()
	}
	h(evt)
}

func (w *clienteWA) AoEvento(h func(any)) {
	w.mu.Lock()
	w.handler = h
	w.mu.Unlock()
}

func (w *clienteWA) Estado() Estado {
	cli := w.atual()
	return Estado{
		Pareado:   cli.Store.ID != nil,
		Conectado: cli.IsConnected() && cli.IsLoggedIn(),
	}
}

func (w *clienteWA) Conectar(ctx context.Context) error {
	cli := w.atual()
	if cli.Store.ID == nil {
		return ErrNaoPareado
	}
	if cli.IsConnected() {
		return nil
	}
	if err := cli.ConnectContext(ctx); err != nil && !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return err
	}
	return nil
}

func (w *clienteWA) Parear(ctx context.Context, telefone string) (<-chan EventoPareamento, error) {
	w.mu.Lock()
	if w.cli.Store.ID != nil {
		w.mu.Unlock()
		return nil, ErrJaPareado
	}
	// Cada pareamento usa um dispositivo novo: o anterior pode ter ficado com
	// QR vencido ou store apagado por logout.
	w.cli.Disconnect()
	cli := w.novoCliente(w.container.NewDevice())
	w.cli = cli
	w.mu.Unlock()

	qrs, err := cli.GetQRChannel(ctx)
	if err != nil {
		return nil, err
	}
	// Connect usa o contexto do próprio cliente: a conexão precisa sobreviver ao pareamento.
	if err := cli.Connect(); err != nil {
		return nil, err
	}
	saida := make(chan EventoPareamento, 8)
	go func() {
		defer close(saida)
		pediuCodigo := false
		for {
			var item whatsmeow.QRChannelItem
			var ok bool
			select {
			case <-ctx.Done():
				cli.Disconnect()
				saida <- EventoPareamento{Fim: FimExpirou}
				return
			case item, ok = <-qrs:
			}
			if !ok {
				saida <- EventoPareamento{Fim: FimExpirou}
				return
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				saida <- EventoPareamento{QR: item.Code}
				if !pediuCodigo {
					pediuCodigo = true
					// Sem push: a pessoa digita o código em "Conectar com número de telefone".
					codigo, err := cli.PairPhone(ctx, telefone, false, whatsmeow.PairClientChrome, "Chrome (Linux)")
					if err != nil {
						saida <- EventoPareamento{ErroCodigo: err}
					} else {
						saida <- EventoPareamento{Codigo: codigo}
					}
				}
			case whatsmeow.QRChannelSuccess.Event:
				saida <- EventoPareamento{Fim: FimSucesso}
				return
			case whatsmeow.QRChannelTimeout.Event:
				saida <- EventoPareamento{Fim: FimExpirou}
				return
			case whatsmeow.QRChannelEventPasskeyRequest, whatsmeow.QRChannelEventPasskeyResponse:
				// Pareamento por passkey não é usado.
			case whatsmeow.QRChannelEventError:
				cli.Disconnect()
				saida <- EventoPareamento{Fim: FimErro, Erro: item.Error}
				return
			default:
				cli.Disconnect()
				saida <- EventoPareamento{Fim: FimErro, Erro: errors.New(item.Event)}
				return
			}
		}
	}()
	return saida, nil
}

func (w *clienteWA) Desparear(ctx context.Context) error {
	cli := w.atual()
	if cli.Store.ID == nil {
		cli.Disconnect()
		return nil
	}
	// O logout avisa o celular e precisa de conexão; sem ela, apaga só aqui.
	if !cli.IsLoggedIn() {
		_ = w.Conectar(ctx)
		for i := 0; i < 20 && !cli.IsLoggedIn(); i++ {
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	if err := cli.Logout(ctx); err != nil {
		w.log.Warnf("logout falhou, apagando a sessão só no servidor: %v", err)
		cli.Disconnect()
		if err := cli.Store.Delete(ctx); err != nil {
			return fmt.Errorf("apagar sessão: %w", err)
		}
	}
	return nil
}

func (w *clienteWA) Desconectar() { w.atual().Disconnect() }

func (w *clienteWA) Fechar() {
	w.atual().Disconnect()
	_ = w.container.Close()
}

// logWA leva os logs do whatsmeow para o slog, sem o nível Debug (que pode
// trazer conteúdo de mensagem).
type logWA struct {
	log    *slog.Logger
	modulo string
}

func (l logWA) Warnf(msg string, args ...any) {
	l.log.Warn(fmt.Sprintf(msg, args...), "modulo", l.modulo)
}
func (l logWA) Errorf(msg string, args ...any) {
	l.log.Error(fmt.Sprintf(msg, args...), "modulo", l.modulo)
}
func (l logWA) Infof(msg string, args ...any) {
	l.log.Info(fmt.Sprintf(msg, args...), "modulo", l.modulo)
}
func (l logWA) Debugf(string, ...any)     {}
func (l logWA) Sub(m string) waLog.Logger { return logWA{log: l.log, modulo: l.modulo + "/" + m} }
