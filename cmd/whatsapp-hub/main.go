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

const uso = `uso: whatsapp-hub [serve|channel]

  serve     roda o serviço (padrão)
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
