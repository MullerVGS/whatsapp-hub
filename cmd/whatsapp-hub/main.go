// Comando whatsapp-hub: um binário com subcomandos. Sem argumento, roda o serviço.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/channel"
	"github.com/MullerVGS/whatsapp-hub/internal/config"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// revisao é o commit da imagem, gravado no build.
var revisao = "desconhecida"

const uso = `uso: whatsapp-hub [serve|backup|channel]

  serve     roda o serviço (padrão), com o backup noturno agendado
  backup    faz o backup agora (DATA_DIR, BACKUP_DIR; ver README)
  channel   channel do Claude Code: MCP stdio que traz os eventos do hub
            para a sessão (HUB_URL, HUB_STREAM_TOKEN; ver README)
`

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "backup":
		os.Exit(rodarBackup())
	case "channel":
		os.Exit(rodarChannel())
	case "-h", "--help", "help":
		fmt.Print(uso)
		return
	default:
		fmt.Fprint(os.Stderr, uso)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("encerrado com erro", "erro", err)
		os.Exit(1)
	}
}

func serve() error {
	cfg := config.DoAmbiente()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	store, err := contas.Abrir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Fechar()

	bk, horario, err := novoBackup(cfg, log)
	if err != nil {
		return err
	}

	var auth *oauth.Servico
	if cfg.URLPublica == "" {
		log.Warn("PUBLIC_URL vazio: OAuth desligado")
	} else {
		auth, err = oauth.Novo(oauth.Opcoes{
			DataDir: cfg.DataDir, Contas: store, URLPublica: cfg.URLPublica, Apelidos: cfg.Apelidos,
			Callbacks: cfg.Callbacks, DuracaoAcesso: cfg.DuracaoAcesso, DuracaoRefresh: cfg.DuracaoRefresh, Log: log,
		})
		if err != nil {
			return err
		}
		defer auth.Fechar()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bancos := mensagens.NovosBancos(store.Pasta)
	defer bancos.Fechar()
	ing := ingestao.Novo(bancos, log)
	defer ing.Parar()

	gerente := sessoes.NovoGerente(store, sessoes.FabricaWhatsmeow(log), log)
	ing.Ligar(gerente)
	defer gerente.Parar()
	if err := gerente.Iniciar(ctx); err != nil {
		return err
	}
	go ing.Rodar(ctx, ingestao.ReconciliarACada)
	if horario != nil {
		go bk.Agendar(ctx, *horario)
	} else {
		log.Warn("backup noturno desligado (BACKUP_HORARIO)")
	}

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: servidor.Novo(servidor.Opcoes{
			Contas: store, Gerente: gerente, Log: log, OAuth: auth, Mensagens: bancos, Versao: revisao,
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		desligar, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(desligar)
	}()

	log.Info("servindo", "addr", cfg.Addr, "dados", cfg.DataDir, "revisao", revisao)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// novoBackup monta o backup da configuração. horario nil = agendador desligado.
func novoBackup(cfg config.Config, log *slog.Logger) (*backup.Backup, *backup.Horario, error) {
	fuso, err := time.LoadLocation(cfg.BackupFuso)
	if err != nil {
		return nil, nil, fmt.Errorf("BACKUP_FUSO: %w", err)
	}
	bk := backup.Novo(backup.Opcoes{
		DataDir: cfg.DataDir, Destino: cfg.BackupDir, Retencao: cfg.BackupRetencao, Fuso: fuso, Log: log,
	})
	if cfg.BackupHorario == backup.HorarioDesligado {
		return bk, nil, nil
	}
	h, err := backup.LerHorario(cfg.BackupHorario)
	if err != nil {
		return nil, nil, err
	}
	return bk, &h, nil
}

// rodarBackup faz um backup na hora e sai: 0 se deu certo.
func rodarBackup() int {
	cfg := config.DoAmbiente()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	bk, _, err := novoBackup(cfg, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub backup:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rel, err := bk.Rodar(ctx)
	if err != nil {
		return 1
	}
	fmt.Printf("%s: %d contas, %d arquivos, %d bytes em %s\n",
		rel.Pasta, rel.Contas, len(rel.Arquivos), rel.Bytes, rel.Duracao.Round(time.Millisecond))
	return 0
}

// rodarChannel roda o subcomando channel. stdout é do protocolo MCP: toda
// mensagem para pessoas vai para o stderr.
func rodarChannel() int {
	cfg, err := channel.DoAmbiente(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub channel:", err)
		return 2
	}
	cfg.Versao = revisao
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := channel.Rodar(ctx, cfg, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub channel: encerrado:", err)
		return 1
	}
	return 0
}
