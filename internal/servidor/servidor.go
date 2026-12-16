// Package servidor monta as rotas HTTP do serviço.
package servidor

import (
	"log/slog"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/painel"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Opcoes são as dependências do servidor.
type Opcoes struct {
	Contas *contas.Store
	// Sessoes cria o cliente de WhatsApp de cada conta (o falso nos testes).
	Sessoes sessoes.Fabrica
	Log     *slog.Logger
}

// Novo devolve o handler com todas as rotas.
func Novo(o Opcoes) http.Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	p := &painel.Painel{Contas: o.Contas, Log: o.Log}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /saude", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /{$}", p.Inicio)
	return mux
}
