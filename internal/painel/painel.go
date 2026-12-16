// Package painel serve a página do dono da conta.
//
// O painel só é alcançável atrás do SSO do Pangolin, que injeta o cabeçalho
// Remote-Email; é nele que a conta é identificada. Nenhuma rota pública pode
// confiar nesse cabeçalho.
package painel

import (
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

//go:embed modelos/*.html
var arquivos embed.FS

//go:embed estatico
var estatico embed.FS

var modelos = template.Must(template.ParseFS(arquivos, "modelos/*.html"))

// CabecalhoEmail é o cabeçalho que o SSO preenche com o e-mail de quem entrou.
const CabecalhoEmail = "Remote-Email"

// Painel atende as páginas do dono da conta.
type Painel struct {
	Contas  *contas.Store
	Sessoes *sessoes.Gerente
	Log     *slog.Logger
}

// vistaSessao é o bloco de estado/pareamento da página.
type vistaSessao struct {
	sessoes.Situacao
	QRSVG template.HTML
	// Erro é a recusa do formulário (telefone inválido).
	Erro string
	// Atualizar diz se o bloco se recarrega sozinho (htmx).
	Atualizar bool
	Intervalo string
}

type vistaInicio struct {
	Conta  contas.Conta
	Sessao vistaSessao
}

// Estatico serve os arquivos embutidos (htmx) em /estatico/.
func Estatico() http.Handler {
	return http.FileServerFS(estatico)
}

// conta identifica a conta pelo Remote-Email, criando-a no primeiro acesso.
func (p *Painel) conta(w http.ResponseWriter, r *http.Request) (contas.Conta, bool) {
	email := r.Header.Get(CabecalhoEmail)
	if email == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Acesso restrito.\n"))
		return contas.Conta{}, false
	}
	conta, err := p.Contas.ObterOuCriar(r.Context(), email)
	if err != nil {
		p.Log.Error("obter conta", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return contas.Conta{}, false
	}
	return conta, true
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
	return v
}

// responder devolve só o bloco da sessão para o htmx, ou a página inteira.
func (p *Painel) responder(w http.ResponseWriter, r *http.Request, conta contas.Conta, v vistaSessao) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var err error
	if r.Header.Get("HX-Request") == "true" {
		err = modelos.ExecuteTemplate(w, "sessao", v)
	} else {
		err = modelos.ExecuteTemplate(w, "inicio.html", vistaInicio{Conta: conta, Sessao: v})
	}
	if err != nil {
		p.Log.Error("renderizar painel", "erro", err)
	}
}

// Inicio mostra a página principal, criando a conta no primeiro acesso.
func (p *Painel) Inicio(w http.ResponseWriter, r *http.Request) {
	conta, ok := p.conta(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := modelos.ExecuteTemplate(w, "inicio.html", vistaInicio{Conta: conta, Sessao: p.vista(conta.ID)}); err != nil {
		p.Log.Error("renderizar início", "erro", err)
	}
}

// Sessao devolve o bloco de estado da sessão (usado pelo polling do htmx).
func (p *Painel) Sessao(w http.ResponseWriter, r *http.Request) {
	conta, ok := p.conta(w, r)
	if !ok {
		return
	}
	r.Header.Set("HX-Request", "true")
	p.responder(w, r, conta, p.vista(conta.ID))
}

// Parear pede o código e o QR para o telefone do formulário.
func (p *Painel) Parear(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	conta, ok := p.conta(w, r)
	if !ok {
		return
	}
	_, err := p.Sessoes.Parear(r.Context(), conta.ID, r.FormValue("telefone"))
	v := p.vista(conta.ID)
	switch {
	case errors.Is(err, sessoes.ErrTelefoneInvalido):
		v.Erro = "Número inválido. Use DDI + DDD + número, por exemplo 55 11 91234-5678."
	case err != nil && !errors.Is(err, sessoes.ErrJaPareado):
		p.Log.Warn("parear", "conta", conta.ID, "erro", err)
	}
	p.responder(w, r, conta, v)
}

// Desparear encerra a sessão da conta e mantém a pasta com as mensagens.
func (p *Painel) Desparear(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	conta, ok := p.conta(w, r)
	if !ok {
		return
	}
	err := p.Sessoes.Desparear(r.Context(), conta.ID)
	v := p.vista(conta.ID)
	if err != nil {
		v.Erro = "Não foi possível desparear. Tente de novo."
	}
	p.responder(w, r, conta, v)
}
