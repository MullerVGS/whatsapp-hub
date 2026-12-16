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

	"github.com/MullerVGS/whatsapp-hub/internal/config"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// revisao é o commit da imagem, gravado no build.
var revisao = "desconhecida"

const uso = `uso: whatsapp-hub [serve]

  serve   roda o serviço (padrão)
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	gerente := sessoes.NovoGerente(store, sessoes.FabricaWhatsmeow(log), log)
	defer gerente.Parar()
	if err := gerente.Iniciar(ctx); err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           servidor.Novo(servidor.Opcoes{Contas: store, Gerente: gerente, Log: log}),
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
