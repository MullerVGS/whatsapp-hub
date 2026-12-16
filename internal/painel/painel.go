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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
)

// CabecalhoEmail é o cabeçalho que o SSO preenche com o e-mail de quem entrou.
const CabecalhoEmail = "Remote-Email"

// Painel atende as páginas do dono da conta.
type Painel struct {
	Contas  *contas.Store
	Sessoes *sessoes.Gerente
	// Bancos dá o mensagens.db de cada conta (bloco Mensagens e log de ações
	// em Agentes); nil mostra vazio.
	Bancos *mensagens.Bancos
	// OAuth dá o nome dos conectores no log de ações; nil mostra "Agente".
	OAuth *oauth.Servico
	// Stream guarda os tokens de stream (Ajustes e "Com acesso" em
	// Agentes); nil esconde a criação.
	Stream *stream.Tokens
	Log    *slog.Logger
}

// Registrar põe as rotas do painel e dos estáticos no mux.
func (p *Painel) Registrar(mux *http.ServeMux) {
	mux.Handle("GET /estaticos/", Estaticos())
	mux.HandleFunc("GET /{$}", p.Inicio)
	mux.HandleFunc("GET /mensagens", p.Mensagens)
	mux.HandleFunc("GET /mensagens/conversa", p.Conversa)
	mux.HandleFunc("GET /agentes", p.Agentes)
	mux.HandleFunc("GET /agentes/acoes", p.AcoesAgentes)
	mux.HandleFunc("GET /ajustes", p.Ajustes)
	mux.HandleFunc("GET /ajustes/confirmacao", p.OutrosConfirmacao)
	mux.HandleFunc("POST /ajustes/confirmacao", p.MarcarConfirmacao)
	mux.HandleFunc("GET /sessao", p.Sessao)
	mux.HandleFunc("POST /parear", p.Parear)
	mux.HandleFunc("POST /desparear", p.Desparear)
	mux.HandleFunc("POST /ajustes/tokens", p.CriarToken)
	mux.HandleFunc("POST /ajustes/tokens/revogar", p.RevogarToken)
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
	metricas.MarcarConta(r.Context(), c.ID)
	return c, true
}

// mesmaOrigem recusa POST vindo de outro site (o cookie do SSO iria junto).
func mesmaOrigem(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "Origem recusada.", http.StatusForbidden)
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			http.Error(w, "Origem recusada.", http.StatusForbidden)
			return false
		}
	}
	return true
}

func htmx(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// vistaSessao é o bloco de estado e pareamento (parcial "sessao").
type vistaSessao struct {
	sessoes.Situacao
	QRSVG template.HTML
	// Erro é a recusa do formulário (telefone inválido).
	Erro string
	// Atualizar diz se o bloco se consulta sozinho (htmx) e a cada quanto.
	Atualizar bool
	Intervalo string
	// Versao resume o que o bloco mostra: o polling manda a que tem e o
	// servidor responde 204 se nada mudou, sem redesenhar o bloco.
	Versao string
}

func (p *Painel) vista(contaID string) vistaSessao {
	v := vistaSessao{Situacao: p.Sessoes.Situacao(contaID)}
	if v.Pareando && v.QR != "" {
		svg, err := qrSVG(v.QR)
		if err != nil {
			p.Log.Warn("gerar QR", "conta", contaID, "erro", err)
		} else {
			v.QRSVG = svg
		}
	}
	switch {
	case v.Pareando:
		v.Atualizar, v.Intervalo = true, "2s"
	case v.Pareado:
		v.Atualizar, v.Intervalo = true, "10s"
	}
	v.versionar()
	return v
}

func (v *vistaSessao) versionar() {
	h := sha256.Sum256([]byte(fmt.Sprintf("%t|%t|%t|%s|%s|%s|%s", v.Pareado, v.Conectado, v.Pareando, v.Codigo, v.QR, v.Aviso, v.Erro)))
	v.Versao = hex.EncodeToString(h[:8])
}

type dadosInicio struct {
	Sessao vistaSessao
	URLMCP string
}

type dadosAjustes struct {
	Sessao      vistaSessao
	Confirmacao vistaConfirmacao
	Tokens      vistaTokens
}

type dadosAgentes struct {
	URLMCP string
	Tokens vistaTokens
	Acoes  vistaAcoes
}

// Inicio mostra o estado do número: sem número chama para parear, pareando
// mostra código e QR, conectado mostra o estado.
func (p *Painel) Inicio(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.paginaInicio(w, r, c, p.vista(c.ID))
}

func (p *Painel) paginaInicio(w http.ResponseWriter, r *http.Request, c contas.Conta, v vistaSessao) {
	p.renderizar(w, "inicio", Pagina{Titulo: "Início", Secao: SecaoInicio, Conta: c, Dados: dadosInicio{Sessao: v, URLMCP: urlMCP(r)}})
}

// Agentes mostra como conectar um agente, quem tem acesso e o que fizeram.
func (p *Painel) Agentes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "agentes", Pagina{Titulo: "Agentes", Secao: SecaoAgentes, Conta: c, Dados: dadosAgentes{
		URLMCP: urlMCP(r), Tokens: p.vistaTokens(r.Context(), c.ID, false), Acoes: p.vistaAcoes(r.Context(), c.ID, soEscritas(r)),
	}})
}

// Ajustes reúne conta, confirmação automática, tokens de stream e sessão (desparear).
func (p *Painel) Ajustes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.paginaAjustes(w, r, c, p.vista(c.ID))
}

func (p *Painel) paginaAjustes(w http.ResponseWriter, r *http.Request, c contas.Conta, v vistaSessao) {
	p.paginaAjustesCom(w, r, c, v, p.vistaTokens(r.Context(), c.ID, true))
}

// Sessao devolve o bloco da sessão, consultado pelo polling do htmx. Com a
// versão que o navegador já mostra e nada mudado, responde 204 (o htmx não troca).
func (p *Painel) Sessao(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	v := p.vista(c.ID)
	if versao := r.URL.Query().Get("versao"); versao != "" && versao == v.Versao {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p.fragmento(w, "inicio", "sessao", v)
}

// Parear pede o código e o QR para o telefone do formulário.
func (p *Painel) Parear(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	_, err := p.Sessoes.Parear(r.Context(), c.ID, r.FormValue("telefone"))
	v := p.vista(c.ID)
	switch {
	case errors.Is(err, sessoes.ErrTelefoneInvalido):
		v.Erro = "Número inválido. Use DDI + DDD + número, por exemplo 55 11 91234-5678."
	case err != nil && !errors.Is(err, sessoes.ErrJaPareado):
		p.Log.Warn("parear", "conta", c.ID, "erro", err)
	}
	v.versionar()
	if htmx(r) {
		p.fragmento(w, "inicio", "sessao", v)
		return
	}
	p.paginaInicio(w, r, c, v)
}

// Desparear encerra a sessão da conta e mantém a pasta com as mensagens. O
// botão fica em Ajustes, que pede de volta o cartão dele (HX-Target).
func (p *Painel) Desparear(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	err := p.Sessoes.Desparear(r.Context(), c.ID)
	v := p.vista(c.ID)
	if err != nil {
		v.Erro = "Não foi possível desparear. Tente de novo."
		v.versionar()
	}
	switch {
	case htmx(r) && r.Header.Get("HX-Target") == "sessao-ajustes":
		p.fragmento(w, "ajustes", "sessao-ajustes", v)
	case htmx(r):
		p.fragmento(w, "inicio", "sessao", v)
	default:
		p.paginaAjustes(w, r, c, v)
	}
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
