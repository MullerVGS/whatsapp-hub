package sessoes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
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
		w := &clienteWA{container: container, db: db, log: wl}
		w.cli = w.novoCliente(dev)
		return w, nil
	}
}

type clienteWA struct {
	container *sqlstore.Container
	db        *sql.DB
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

func (w *clienteWA) Agenda() Agenda { return w }

func (w *clienteWA) Proprio() types.JID {
	if id := w.atual().Store.ID; id != nil {
		return id.ToNonAD()
	}
	return types.JID{}
}

func (w *clienteWA) TelefoneDoLID(ctx context.Context, lid types.JID) (types.JID, bool) {
	// O mapa é do container: vale mesmo antes de o dispositivo estar pareado.
	pn, err := w.container.LIDMap.GetPNForLID(ctx, lid.ToNonAD())
	if err != nil || pn.IsEmpty() {
		return types.JID{}, false
	}
	return pn.ToNonAD(), true
}

// MapaLID lê a tabela do store direto: a interface do whatsmeow não lista o mapa.
func (w *clienteWA) MapaLID(ctx context.Context) (map[string]string, error) {
	rows, err := w.db.QueryContext(ctx, `SELECT lid, pn FROM whatsmeow_lid_map`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var lid, pn string
		if err := rows.Scan(&lid, &pn); err != nil {
			return nil, err
		}
		if lid != "" && pn != "" {
			m[lid] = pn
		}
	}
	return m, rows.Err()
}

func (w *clienteWA) Contato(ctx context.Context, jid types.JID) (types.ContactInfo, bool) {
	st := w.atual().Store
	if st.Contacts == nil {
		return types.ContactInfo{}, false
	}
	c, err := st.Contacts.GetContact(ctx, jid.ToNonAD())
	if err != nil || !c.Found {
		return types.ContactInfo{}, false
	}
	return c, true
}

func (w *clienteWA) Contatos(ctx context.Context) (map[types.JID]types.ContactInfo, error) {
	st := w.atual().Store
	if st.Contacts == nil {
		return nil, nil
	}
	return st.Contacts.GetAllContacts(ctx)
}

func (w *clienteWA) NomeGrupo(ctx context.Context, grupo types.JID) string {
	cli := w.atual()
	if !cli.IsConnected() {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := cli.GetGroupInfo(ctx, grupo)
	if err != nil || info == nil {
		return ""
	}
	return info.Name
}

// LIDDoTelefone consulta o mapa do container, como TelefoneDoLID.
func (w *clienteWA) LIDDoTelefone(ctx context.Context, telefone types.JID) (types.JID, bool) {
	lid, err := w.container.LIDMap.GetLIDForPN(ctx, telefone.ToNonAD())
	if err != nil || lid.IsEmpty() {
		return types.JID{}, false
	}
	return lid.ToNonAD(), true
}

func (w *clienteWA) EnviarTexto(ctx context.Context, para types.JID, texto string) (Enviada, error) {
	resp, err := w.atual().SendMessage(ctx, para, &waE2E.Message{Conversation: proto.String(texto)})
	if err != nil {
		return Enviada{}, err
	}
	e := Enviada{ID: resp.ID, Em: resp.Timestamp}
	if e.Em.IsZero() {
		e.Em = time.Now()
	}
	return e, nil
}

func (w *clienteWA) Reagir(ctx context.Context, chat, remetente types.JID, id, reacao string) error {
	cli := w.atual()
	_, err := cli.SendMessage(ctx, chat, cli.BuildReaction(chat, remetente, id, reacao))
	return err
}

func (w *clienteWA) Editar(ctx context.Context, chat types.JID, id, texto string) error {
	cli := w.atual()
	_, err := cli.SendMessage(ctx, chat, cli.BuildEdit(chat, id, &waE2E.Message{Conversation: proto.String(texto)}))
	return err
}

func (w *clienteWA) Apagar(ctx context.Context, chat types.JID, id string) error {
	cli := w.atual()
	_, err := cli.SendMessage(ctx, chat, cli.BuildRevoke(chat, types.EmptyJID, id))
	return err
}

func (w *clienteWA) GrupoPorLID(ctx context.Context, grupo types.JID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := w.atual().GetGroupInfo(ctx, grupo)
	if err != nil {
		return false, err
	}
	return info != nil && info.AddressingMode == types.AddressingModeLID, nil
}

func (w *clienteWA) Grupo(ctx context.Context, grupo types.JID) (DadosGrupo, error) {
	info, err := w.atual().GetGroupInfo(ctx, grupo)
	if err != nil {
		return DadosGrupo{}, err
	}
	return DadosGrupo{Nome: info.Name, Descricao: info.Topic, DescricaoID: info.TopicID}, nil
}

func (w *clienteWA) MudarNomeGrupo(ctx context.Context, grupo types.JID, nome string) error {
	return w.atual().SetGroupName(ctx, grupo, nome)
}

func (w *clienteWA) MudarDescricaoGrupo(ctx context.Context, grupo types.JID, atual DadosGrupo, descricao string) error {
	return w.atual().SetGroupTopic(ctx, grupo, atual.DescricaoID, "", descricao)
}

func (w *clienteWA) MudarFotoGrupo(ctx context.Context, grupo types.JID, jpeg []byte) (string, error) {
	return w.atual().SetGroupPhoto(ctx, grupo, jpeg)
}

func (w *clienteWA) FotoGrupoIgual(ctx context.Context, grupo types.JID, id string) (bool, error) {
	info, err := w.atual().GetProfilePictureInfo(ctx, grupo, &whatsmeow.GetProfilePictureParams{Preview: true, ExistingID: id})
	if errors.Is(err, whatsmeow.ErrProfilePictureNotSet) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info == nil || info.ID == id, nil
}

// tiposWA leva o tipo guardado ao tipo de mídia do whatsmeow (as chaves da
// cifra dependem dele; figurinha usa as de imagem).
var tiposWA = map[string]whatsmeow.MediaType{
	"image": whatsmeow.MediaImage, "sticker": whatsmeow.MediaImage, "video": whatsmeow.MediaVideo,
	"audio": whatsmeow.MediaAudio, "document": whatsmeow.MediaDocument,
}

// baixavel apresenta a Midia guardada como whatsmeow.DownloadableMessage.
type baixavel struct {
	m    Midia
	tipo whatsmeow.MediaType
}

func (b baixavel) GetDirectPath() string             { return b.m.DirectPath }
func (b baixavel) GetMediaKey() []byte               { return b.m.MediaKey }
func (b baixavel) GetFileSHA256() []byte             { return b.m.FileSHA256 }
func (b baixavel) GetFileEncSHA256() []byte          { return b.m.FileEncSHA256 }
func (b baixavel) GetMediaType() whatsmeow.MediaType { return b.tipo }
func (b baixavel) GetFileLength() uint64             { return b.m.Tamanho }

func (w *clienteWA) BaixarMidia(ctx context.Context, m Midia, destino Destino) error {
	tipo, ok := tiposWA[m.Tipo]
	if !ok {
		return fmt.Errorf("tipo de mídia sem download: %q", m.Tipo)
	}
	if m.DirectPath == "" {
		// Sem DirectPath guardado: o caminho sai da URL, com a query que o assina.
		if _, depois, ok := strings.Cut(m.URL, ".net/"); ok {
			m.DirectPath = "/" + depois
		}
	}
	return w.atual().DownloadToFile(ctx, baixavel{m: m, tipo: tipo}, destino)
}

func (w *clienteWA) EnviarMidia(ctx context.Context, para types.JID, m MidiaEnvio) (Enviada, Midia, error) {
	tipo, ok := tiposWA[m.Tipo]
	if !ok || m.Tipo == "sticker" {
		return Enviada{}, Midia{}, fmt.Errorf("tipo de envio desconhecido: %q", m.Tipo)
	}
	cli := w.atual()
	// O whatsmeow cifra num temporário e sobe dele: o arquivo não fica inteiro na memória.
	up, err := cli.UploadReader(ctx, m.Conteudo, nil, tipo)
	if err != nil {
		return Enviada{}, Midia{}, err
	}
	var legenda *string
	if m.Legenda != "" {
		legenda = proto.String(m.Legenda)
	}
	msg := &waE2E.Message{}
	switch m.Tipo {
	case EnvioImagem:
		msg.ImageMessage = &waE2E.ImageMessage{
			Caption: legenda, Mimetype: proto.String(m.Mimetype),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength,
		}
	case EnvioVideo:
		msg.VideoMessage = &waE2E.VideoMessage{
			Caption: legenda, Mimetype: proto.String(m.Mimetype),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength,
		}
	case EnvioVoz:
		msg.AudioMessage = &waE2E.AudioMessage{
			Mimetype: proto.String("audio/ogg; codecs=opus"),
			URL:      &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength,
			Seconds: proto.Uint32(m.Segundos), PTT: proto.Bool(true), Waveform: m.Onda,
		}
	default:
		msg.DocumentMessage = &waE2E.DocumentMessage{
			Title: proto.String(m.Nome), FileName: proto.String(m.Nome), Caption: legenda,
			Mimetype: proto.String(m.Mimetype),
			URL:      &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength,
		}
		if legenda != nil {
			// Documento com legenda: o WhatsApp atual só mostra a legenda neste envelope.
			msg = &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: msg}}
		}
	}
	resp, err := cli.SendMessage(ctx, para, msg)
	if err != nil {
		return Enviada{}, Midia{}, err
	}
	e := Enviada{ID: resp.ID, Em: resp.Timestamp}
	if e.Em.IsZero() {
		e.Em = time.Now()
	}
	return e, Midia{
		Tipo: m.Tipo, URL: up.URL, DirectPath: up.DirectPath, MediaKey: up.MediaKey,
		FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256, Tamanho: up.FileLength,
	}, nil
}

func (w *clienteWA) Fechar() {
	w.atual().Disconnect()
	_ = w.container.Close()
}

// logWA leva os logs do whatsmeow para o slog, sem o nível Debug (que pode
// trazer conteúdo de mensagem). Info, Warn e Error citam JIDs (falha de
// decifrar, pareamento), então toda sequência de 8 dígitos ou mais sai
// mascarada, sobrando os 4 últimos.
type logWA struct {
	log    *slog.Logger
	modulo string
}

var digitosLongos = regexp.MustCompile(`\d{4,}(\d{4})`)

func mascararNumeros(s string) string {
	return digitosLongos.ReplaceAllString(s, "…$1")
}

func (l logWA) Warnf(msg string, args ...any) {
	l.log.Warn(mascararNumeros(fmt.Sprintf(msg, args...)), "modulo", l.modulo)
}
func (l logWA) Errorf(msg string, args ...any) {
	l.log.Error(mascararNumeros(fmt.Sprintf(msg, args...)), "modulo", l.modulo)
}
func (l logWA) Infof(msg string, args ...any) {
	l.log.Info(mascararNumeros(fmt.Sprintf(msg, args...)), "modulo", l.modulo)
}
func (l logWA) Debugf(string, ...any)     {}
func (l logWA) Sub(m string) waLog.Logger { return logWA{log: l.log, modulo: l.modulo + "/" + m} }
