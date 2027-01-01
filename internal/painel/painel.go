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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	arqs "github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/painel/estaticos"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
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
	// AntesDeParear prepara a conta para receber o histórico; nil = nada a fazer.
	AntesDeParear func(ctx context.Context, c contas.Conta)
	// OAuth dá o nome dos conectores no log de ações; nil mostra "Agente".
	OAuth *oauth.Servico
	// Stream guarda os tokens de stream (Ajustes e "Com acesso" em
	// Agentes); nil esconde a criação.
	Stream *stream.Tokens
	// Eventos é o log de eventos (último evento e aviso do 463 no Início);
	// nil esconde os dois.
	Eventos *registro.Log
	// Arquivos guarda os links de mídia, invalidados ao apagar a conta e ao
	// bloquear uma conversa.
	Arquivos *arqs.Servico
	// Transcreve diz que o serviço transcreve áudios; sem isso, Ajustes não
	// mostra a chave.
	Transcreve bool
	Log        *slog.Logger
}

// Registrar põe as rotas do painel e dos estáticos no mux.
func (p *Painel) Registrar(mux *http.ServeMux) {
	mux.Handle("GET /estaticos/", estaticos.Handler())
	mux.HandleFunc("GET /{$}", p.Inicio)
	mux.HandleFunc("GET /conversas", p.Conversas)
	mux.HandleFunc("GET /conversas/lista", p.ListaConversas)
	for _, a := range []aba{abaBloqueio, abaConfirmacao} {
		mux.HandleFunc("POST /conversas/"+a.Id, p.marcar(a))
	}
	mux.HandleFunc("GET /agentes", p.Agentes)
	mux.HandleFunc("GET /agentes/acoes", p.AcoesAgentes)
	mux.HandleFunc("GET /ajustes", p.Ajustes)
	mux.HandleFunc("POST /ajustes/transcricao", p.MarcarTranscricao)
	mux.HandleFunc("GET /sessao", p.Sessao)
	mux.HandleFunc("POST /parear", p.Parear)
	mux.HandleFunc("POST /desparear", p.Desparear)
	mux.HandleFunc("POST /ajustes/tokens", p.CriarToken)
	mux.HandleFunc("POST /ajustes/tokens/revogar", p.RevogarToken)
	mux.HandleFunc("POST /agentes/revogar", p.RevogarConector)
	mux.HandleFunc("POST /ajustes/apagar", p.ApagarConta)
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
	// Conexao diz que o bloco está na página de um agente pedindo acesso
	// (/login), e não no Início.
	Conexao bool

	// Cartão de estado do Início com número pareado (estadoDetalhado):
	// telefone mascarado, último evento, pareado desde, histórico e avisos.
	Telefone     string
	UltimoEvento string
	PareadoDesde string
	Historico    string
	Avisos       []avisoSessao
}

func (p *Painel) vista(ctx context.Context, c contas.Conta) vistaSessao {
	contaID := c.ID
	v := vistaSessao{Situacao: p.Sessoes.Situacao(contaID)}
	p.estadoDetalhado(ctx, c, &v)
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
	h := sha256.Sum256([]byte(fmt.Sprintf("%t|%t|%t|%s|%s|%s|%s|%s|%s|%s|%s|%v", v.Pareado, v.Conectado, v.Pareando, v.Codigo, v.QR, v.Aviso, v.Erro,
		v.Telefone, v.UltimoEvento, v.PareadoDesde, v.Historico, v.Avisos)))
	v.Versao = hex.EncodeToString(h[:8])
}

type dadosInicio struct {
	Sessao    vistaSessao
	URLMCP    string
	Atividade vistaAtividade
	// SemAgentes: ninguém conectado ainda; o Início mostra como conectar.
	SemAgentes bool
}

type dadosAjustes struct {
	Sessao      vistaSessao
	Transcricao *vistaTranscricao
	Tokens      vistaTokens
	Apagar      vistaApagar
}

type dadosAgentes struct {
	URLMCP    string
	ComAcesso vistaComAcesso
	Acoes     vistaAcoes
}

// Inicio mostra o estado do número: sem número chama para parear, pareando
// mostra código e QR, conectado mostra o estado.
func (p *Painel) Inicio(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.paginaInicio(w, r, c, p.vista(r.Context(), c))
}

func (p *Painel) paginaInicio(w http.ResponseWriter, r *http.Request, c contas.Conta, v vistaSessao) {
	d := dadosInicio{Sessao: v, URLMCP: p.urlMCP(r)}
	if v.Pareado {
		d.Atividade = p.atividade(r.Context(), c.ID)
		a := p.vistaComAcesso(r.Context(), c.ID)
		d.SemAgentes = len(a.Conectores) == 0 && len(a.Tokens) == 0
	}
	p.renderizar(w, "inicio", Pagina{Titulo: "Início", Secao: SecaoInicio, Conta: c, Dados: d})
}

// Agentes mostra como conectar um agente, quem tem acesso e o que fizeram.
func (p *Painel) Agentes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "agentes", Pagina{Titulo: "Agentes", Secao: SecaoAgentes, Conta: c, Dados: dadosAgentes{
		URLMCP: p.urlMCP(r), ComAcesso: p.vistaComAcesso(r.Context(), c.ID), Acoes: p.vistaAcoes(r.Context(), c.ID, soEscritas(r)),
	}})
}

// Ajustes reúne conta, número (desparear), transcrição, tokens de stream e apagar conta.
func (p *Painel) Ajustes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.paginaAjustes(w, r, c, p.vista(r.Context(), c))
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
	v := p.vista(r.Context(), c)
	v.Conexao = naConexao(r)
	if versao := r.URL.Query().Get("versao"); versao != "" && versao == v.Versao {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// O pareamento acabou de concluir: a página inteira muda (atividade,
	// conectar um agente), então o htmx recarrega em vez de trocar o bloco.
	if estado := r.URL.Query().Get("estado"); htmx(r) && v.Pareado && (estado == "pareando" || estado == "sem-numero") {
		w.Header().Set("HX-Refresh", "true")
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
	if p.AntesDeParear != nil {
		p.AntesDeParear(r.Context(), c)
	}
	_, err := p.Sessoes.Parear(r.Context(), c.ID, r.FormValue("telefone"))
	v := p.vista(r.Context(), c)
	v.Conexao = naConexao(r)
	switch {
	case errors.Is(err, sessoes.ErrTelefoneInvalido):
		v.Erro = "Número inválido. Use DDI + DDD + número, por exemplo 55 11 91234-5678."
	case err != nil && !errors.Is(err, sessoes.ErrJaPareado):
		p.Log.Warn("parear", "conta", c.ID, "erro", err)
	}
	v.versionar()
	if htmx(r) {
		// Pareou em outra aba: a página inteira muda, como em Sessao.
		if v.Pareado {
			w.Header().Set("HX-Refresh", "true")
		}
		p.fragmento(w, "inicio", "sessao", v)
		return
	}
	p.paginaInicio(w, r, c, v)
}

// naConexao diz se o pedido do htmx saiu da página de consentimento.
func naConexao(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("HX-Current-URL"))
	return err == nil && u.Path == "/login"
}

type dadosConexao struct {
	Sessao  vistaSessao
	Cliente string
}

// Pareada e PaginaParear atendem oauth.Pareamento: quem conecta um agente sem
// ter número pareia ali mesmo e, com o HX-Refresh de Sessao, segue para o
// consentimento.
func (p *Painel) Pareada(contaID string) bool { return p.Sessoes.Situacao(contaID).Pareado }

func (p *Painel) PaginaParear(w http.ResponseWriter, r *http.Request, c contas.Conta, cliente string) {
	v := p.vista(r.Context(), c)
	v.Conexao = true
	p.renderizar(w, "conexao", Pagina{Titulo: "Conecte seu número", Conta: c, Dados: dadosConexao{Sessao: v, Cliente: cliente}})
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
	if err == nil {
		c.PareadaEm = time.Time{}
	}
	v := p.vista(r.Context(), c)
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

// urlMCP é o endereço público do MCP: o PUBLIC_URL (o principal, mesmo
// que o dono tenha chegado por um apelido) ou, sem ele, o host por onde o dono
// chegou. O endpoint é um só; a conta sai do token, não do endereço.
func (p *Painel) urlMCP(r *http.Request) string { return p.urlBase(r) + "/mcp" }

// urlBase é o endereço público do hub (o HUB_URL do channel), pela mesma regra.
func (p *Painel) urlBase(r *http.Request) string {
	if p.OAuth != nil {
		return p.OAuth.URLPublica()
	}
	esquema := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		esquema = "https"
	}
	return esquema + "://" + r.Host
}
