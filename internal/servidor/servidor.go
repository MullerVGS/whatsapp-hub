// Package servidor monta as rotas HTTP do serviço.
package servidor

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mcp"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/painel"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
)

// Opcoes são as dependências do servidor.
type Opcoes struct {
	Contas *contas.Store
	// Sessoes cria o cliente de WhatsApp de cada conta (o falso nos testes).
	// Só é usada quando Gerente é nil.
	Sessoes sessoes.Fabrica
	// Gerente mantém as sessões. Quem o cria cuida de Iniciar e Parar e liga
	// a ingestão (ingestao.Novo(Mensagens, …) com Registro = Eventos, e
	// Ligar) e o log de eventos (Eventos.Ligar) antes de Iniciar; se nil, o
	// servidor cria um com Sessoes, já com os dois, sem subir as contas já
	// pareadas.
	Gerente *sessoes.Gerente
	// Mensagens dá o mensagens.db de cada conta; se nil, o servidor abre os
	// bancos na pasta de cada conta. Com OAuth, também serve o MCP em /mcp.
	Mensagens *mensagens.Bancos
	// Eventos é o log de eventos; se nil, o servidor abre um sobre Mensagens.
	Eventos *registro.Log
	Log     *slog.Logger
	// OAuth atende /authorize, /login, /token, /register, /revoke e
	// /.well-known/*; nil deixa essas rotas de fora.
	OAuth *oauth.Servico
	// Stream guarda os tokens de stream e atende /stream; se nil, o
	// servidor abre um sobre o hub.db de Contas.
	Stream *stream.Tokens
	// PingStream é o intervalo do ": ping" em /stream; zero usa 25 s.
	PingStream time.Duration
	// Versao é a revisão do binário, anunciada pelo MCP.
	Versao string
}

// Novo devolve o handler com todas as rotas.
func Novo(o Opcoes) http.Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Mensagens == nil {
		o.Mensagens = mensagens.NovosBancos(o.Contas.Pasta)
	}
	if o.Eventos == nil {
		o.Eventos = registro.Novo(o.Mensagens, registro.Opcoes{Log: o.Log})
	}
	if o.Gerente == nil {
		o.Gerente = sessoes.NovoGerente(o.Contas, o.Sessoes, o.Log)
		ing := ingestao.Novo(o.Mensagens, o.Log)
		ing.Registro = o.Eventos
		ing.Ligar(o.Gerente)
		o.Eventos.Ligar(o.Gerente)
	}
	if o.Stream == nil {
		tk, err := stream.Abrir(o.Contas.Dir())
		if err != nil {
			o.Log.Error("abrir tokens de stream", "erro", err)
		} else {
			o.Stream = tk
		}
	}
	p := &painel.Painel{Contas: o.Contas, Sessoes: o.Gerente, Bancos: o.Mensagens, OAuth: o.OAuth, Stream: o.Stream, Log: o.Log}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /saude", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	p.Registrar(mux)
	if o.Stream != nil {
		// Passa pela borda sem o SSO: a conta vem do token, nunca do Remote-Email.
		mux.Handle("/stream", &stream.Handler{Tokens: o.Stream, Eventos: o.Eventos, Log: o.Log, Ping: o.PingStream})
	}
	if o.OAuth != nil {
		o.OAuth.Registrar(mux)
	}
	if o.OAuth != nil && o.Mensagens != nil {
		h := mcp.Novo(mcp.Opcoes{Mensagens: o.Mensagens, OAuth: o.OAuth, Sessoes: o.Gerente, Eventos: o.Eventos, Log: o.Log, Versao: o.Versao}).Handler()
		mux.Handle("/mcp", h)
		mux.Handle("/mcp/", h)
	}
	return mux
}
