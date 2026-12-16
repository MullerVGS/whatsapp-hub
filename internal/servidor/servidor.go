// Package servidor monta as rotas HTTP do serviço.
package servidor

import (
	"log/slog"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mcp"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/painel"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Opcoes são as dependências do servidor.
type Opcoes struct {
	Contas *contas.Store
	// Sessoes cria o cliente de WhatsApp de cada conta (o falso nos testes).
	// Só é usada quando Gerente é nil.
	Sessoes sessoes.Fabrica
	// Gerente mantém as sessões. Quem o cria cuida de Iniciar e Parar; se nil,
	// o servidor cria um com Sessoes, sem subir as contas já pareadas.
	Gerente *sessoes.Gerente
	Log     *slog.Logger
	// OAuth atende /authorize, /login, /token, /register, /revoke e
	// /.well-known/*; nil deixa essas rotas de fora.
	OAuth *oauth.Servico
	// Mensagens são os mensagens.db das contas. Com OAuth, liga o MCP em /mcp.
	Mensagens *mensagens.Bancos
	// Versao é a revisão do binário, anunciada pelo MCP.
	Versao string
}

// Novo devolve o handler com todas as rotas.
func Novo(o Opcoes) http.Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Gerente == nil {
		o.Gerente = sessoes.NovoGerente(o.Contas, o.Sessoes, o.Log)
	}
	p := &painel.Painel{Contas: o.Contas, Sessoes: o.Gerente, Log: o.Log}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /saude", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /estatico/", painel.Estatico())
	mux.HandleFunc("GET /{$}", p.Inicio)
	mux.HandleFunc("GET /sessao", p.Sessao)
	mux.HandleFunc("POST /parear", p.Parear)
	mux.HandleFunc("POST /desparear", p.Desparear)
	if o.OAuth != nil {
		o.OAuth.Registrar(mux)
	}
	if o.OAuth != nil && o.Mensagens != nil {
		h := mcp.Novo(mcp.Opcoes{Mensagens: o.Mensagens, OAuth: o.OAuth, Log: o.Log, Versao: o.Versao}).Handler()
		mux.Handle("/mcp", h)
		mux.Handle("/mcp/", h)
	}
	return mux
}
