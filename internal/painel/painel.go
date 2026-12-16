// Package painel serve as páginas do dono da conta.
//
// O painel só é alcançável atrás do SSO do Pangolin, que injeta o cabeçalho
// Remote-Email; é nele que a conta é identificada. Nenhuma rota pública pode
// confiar nesse cabeçalho.
//
// Templates, CSS, JS e o htmx vêm embutidos no binário (telas.go). Como uma
// tela nova se monta está no AGENTS.md do repositório.
package painel

import (
	"log/slog"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// CabecalhoEmail é o cabeçalho que o SSO preenche com o e-mail de quem entrou.
const CabecalhoEmail = "Remote-Email"

// Painel atende as páginas do dono da conta.
type Painel struct {
	Contas *contas.Store
	Log    *slog.Logger
}

// Registrar põe as rotas do painel e dos estáticos no mux.
func (p *Painel) Registrar(mux *http.ServeMux) {
	mux.Handle("GET /estaticos/", Estaticos())
	mux.HandleFunc("GET /{$}", p.Inicio)
	mux.HandleFunc("GET /mensagens", p.Mensagens)
	mux.HandleFunc("GET /agentes", p.Agentes)
	mux.HandleFunc("GET /ajustes", p.Ajustes)
}

// conta identifica quem entrou pelo Remote-Email, criando a conta no primeiro
// acesso. Sem o cabeçalho responde 401 sem citar o produto e devolve false.
func (p *Painel) conta(w http.ResponseWriter, r *http.Request) (contas.Conta, bool) {
	email := r.Header.Get(CabecalhoEmail)
	if email == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Acesso restrito.\n"))
		return contas.Conta{}, false
	}
	c, err := p.Contas.ObterOuCriar(r.Context(), email)
	if err != nil {
		p.Log.Error("obter conta", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return contas.Conta{}, false
	}
	return c, true
}

// Inicio mostra o estado da conta. Sem número pareado, chama para parear.
func (p *Painel) Inicio(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "inicio", Pagina{Titulo: "Início", Secao: SecaoInicio, Conta: c})
}

// Mensagens lista as conversas (vazia até haver ingestão).
func (p *Painel) Mensagens(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "mensagens", Pagina{Titulo: "Mensagens", Secao: SecaoMensagens, Conta: c})
}

type dadosAgentes struct {
	URLMCP string
}

// Agentes mostra como conectar um agente, quem tem acesso e o que fizeram.
func (p *Painel) Agentes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "agentes", Pagina{Titulo: "Agentes", Secao: SecaoAgentes, Conta: c, Dados: dadosAgentes{URLMCP: urlMCP(r)}})
}

// Ajustes reúne conta, confirmação automática, tokens de stream e sessão.
func (p *Painel) Ajustes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "ajustes", Pagina{Titulo: "Ajustes", Secao: SecaoAjustes, Conta: c})
}

// urlMCP é o endereço público do MCP, montado do host por onde o dono chegou.
// O endpoint é um só; a conta sai do token, não do endereço.
func urlMCP(r *http.Request) string {
	esquema := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		esquema = "https"
	}
	return esquema + "://" + r.Host + "/mcp"
}
