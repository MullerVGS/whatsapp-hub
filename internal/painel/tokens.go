package painel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
)

// LimiteChatsEscolha é quantas conversas (as mais recentes) o formulário de
// token novo oferece.
const LimiteChatsEscolha = 300

// vistaTokens é o bloco "Tokens de stream" de Ajustes (e a lista do canal em
// "Com acesso" de Agentes).
type vistaTokens struct {
	Ligado bool
	Itens  []itemToken
	// Novo é o token recém-criado: o valor aparece só nesta resposta.
	Novo *novoToken
	// Formulário: as conversas para escolher, o que foi digitado e o erro.
	Chats []opcaoChat
	Nome  string
	Erro  string
}

type itemToken struct {
	ID    string
	Nome  string
	Chats string
	Info  string
	EmUso bool
}

type novoToken struct {
	Nome   string
	Valor  string
	URLHub string
}

type opcaoChat struct {
	JID       string
	Nome      string
	Grupo     bool
	Escolhido bool
}

func (p *Painel) vistaTokens(ctx context.Context, contaID string, comFormulario bool) vistaTokens {
	v := vistaTokens{Ligado: p.Stream != nil}
	if p.Stream == nil {
		return v
	}
	lista, err := p.Stream.Listar(ctx, contaID)
	if err != nil {
		p.Log.Error("painel: listar tokens de stream", "conta", contaID, "erro", err)
		v.Erro = "Não foi possível ler os tokens. Tente de novo."
	}
	nomes := p.nomesDeChats(ctx, contaID)
	agora := time.Now().In(mensagens.Brasilia)
	for _, t := range lista {
		chats := make([]string, 0, len(t.Chats))
		for _, jid := range t.Chats {
			n := nomes[jid]
			if n == "" {
				n = mensagens.NumeroLegivel(jid)
			}
			chats = append(chats, n)
		}
		it := itemToken{ID: t.ID, Nome: t.Nome, Chats: strings.Join(chats, ", "), EmUso: t.Conexoes > 0}
		uso := "nunca usado"
		switch {
		case it.EmUso:
			uso = "em uso agora"
		case !t.UsadoEm.IsZero():
			uso = "usado " + quando(t.UsadoEm, agora)
		}
		it.Info = it.Chats + " · criado em " + t.CriadoEm.In(mensagens.Brasilia).Format("02/01") + " · " + uso
		v.Itens = append(v.Itens, it)
	}
	if comFormulario {
		v.Chats = p.opcoesDeChats(ctx, contaID)
	}
	return v
}

// quando diz "hoje às 14:02", "ontem às 09:10" ou "em 12/12".
func quando(t, agora time.Time) string {
	t = t.In(mensagens.Brasilia)
	a, m, d := agora.Date()
	hoje := time.Date(a, m, d, 0, 0, 0, 0, mensagens.Brasilia)
	switch {
	case !t.Before(hoje):
		return "hoje às " + t.Format("15:04")
	case !t.Before(hoje.AddDate(0, 0, -1)):
		return "ontem às " + t.Format("15:04")
	}
	return "em " + t.Format("02/01")
}

func (p *Painel) nomesDeChats(ctx context.Context, contaID string) map[string]string {
	m := map[string]string{}
	if p.Bancos == nil {
		return m
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		return m
	}
	lista, err := b.ListarChats(ctx, mensagens.FiltroChats{Limite: 500})
	if err != nil {
		return m
	}
	for _, c := range lista {
		m[c.JID] = c.Nome
	}
	return m
}

func (p *Painel) opcoesDeChats(ctx context.Context, contaID string) []opcaoChat {
	if p.Bancos == nil {
		return nil
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", contaID, "erro", err)
		return nil
	}
	lista, err := b.ListarChats(ctx, mensagens.FiltroChats{Limite: LimiteChatsEscolha})
	if err != nil {
		p.Log.Error("painel: listar chats", "conta", contaID, "erro", err)
		return nil
	}
	out := make([]opcaoChat, 0, len(lista))
	for _, c := range lista {
		out = append(out, opcaoChat{JID: c.JID, Nome: c.Nome, Grupo: c.Grupo})
	}
	return out
}

// CriarToken cria um token de stream com o nome e as conversas do formulário
// e mostra o valor uma vez.
func (p *Painel) CriarToken(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	if p.Stream == nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Formulário inválido.", http.StatusBadRequest)
		return
	}
	nome := r.PostForm.Get("nome")
	escolhidos := r.PostForm["chat"]

	// Só conversas que a conta tem.
	validos := map[string]bool{}
	for _, o := range p.opcoesDeChats(r.Context(), c.ID) {
		validos[o.JID] = true
	}
	var chats []string
	for _, j := range escolhidos {
		if validos[j] {
			chats = append(chats, j)
		}
	}

	tk, valor, err := p.Stream.Criar(r.Context(), c.ID, nome, chats)
	v := p.vistaTokens(r.Context(), c.ID, true)
	if err != nil {
		switch {
		case errors.Is(err, stream.ErrNomeVazio):
			v.Erro = "Dê um nome ao token, por exemplo o computador onde ele vai rodar."
		case errors.Is(err, stream.ErrSemChats):
			v.Erro = "Escolha ao menos uma conversa."
		case errors.Is(err, stream.ErrMuitos):
			v.Erro = fmt.Sprintf("Escolha no máximo %d conversas.", stream.MaxChats)
		default:
			p.Log.Error("painel: criar token de stream", "conta", c.ID, "erro", err)
			v.Erro = "Não foi possível criar o token. Tente de novo."
		}
		v.Nome = nome
		marcados := map[string]bool{}
		for _, j := range chats {
			marcados[j] = true
		}
		for i := range v.Chats {
			v.Chats[i].Escolhido = marcados[v.Chats[i].JID]
		}
	} else {
		p.Log.Info("painel: token de stream criado", "conta", c.ID, "token", tk.ID, "chats", len(tk.Chats))
		v.Novo = &novoToken{Nome: tk.Nome, Valor: valor, URLHub: p.urlBase(r)}
	}
	if htmx(r) {
		p.fragmento(w, "ajustes", "tokens", v)
		return
	}
	p.paginaAjustesCom(w, r, c, p.vista(r.Context(), c), v)
}

// RevogarToken apaga o token e derruba as conexões abertas com ele. De
// Agentes (HX-Target: com-acesso) devolve o bloco "Com acesso"; de Ajustes,
// o bloco dos tokens.
func (p *Painel) RevogarToken(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	if p.Stream == nil {
		http.NotFound(w, r)
		return
	}
	id := r.FormValue("id")
	achou, err := p.Stream.Revogar(r.Context(), c.ID, id)
	if err != nil {
		p.Log.Error("painel: revogar token de stream", "conta", c.ID, "erro", err)
	} else if achou {
		p.Log.Info("painel: token de stream revogado", "conta", c.ID, "token", id)
	}
	deAgentes := r.Header.Get("HX-Target") == "com-acesso" || r.FormValue("de") == "agentes"
	v := p.vistaTokens(r.Context(), c.ID, !deAgentes)
	if err != nil {
		v.Erro = "Não foi possível revogar. Tente de novo."
	}
	switch {
	case htmx(r) && deAgentes:
		ca := p.vistaComAcesso(r.Context(), c.ID)
		ca.Erro = v.Erro
		p.fragmento(w, "agentes", "com-acesso", ca)
	case htmx(r):
		p.fragmento(w, "ajustes", "tokens", v)
	case deAgentes:
		http.Redirect(w, r, "/agentes", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/ajustes#tokens", http.StatusSeeOther)
	}
}

func (p *Painel) paginaAjustesCom(w http.ResponseWriter, r *http.Request, c contas.Conta, v vistaSessao, t vistaTokens) {
	p.paginaAjustesTudo(w, r, http.StatusOK, c, v, t, vistaApagar{Frase: frase(c)})
}

func (p *Painel) paginaAjustesTudo(w http.ResponseWriter, r *http.Request, status int, c contas.Conta, v vistaSessao, t vistaTokens, a vistaApagar) {
	p.renderizarStatus(w, status, "ajustes", Pagina{Titulo: "Ajustes", Secao: SecaoAjustes, Conta: c, Dados: dadosAjustes{
		Transcricao: p.vistaTranscricao(r.Context(), c.ID),
		Sessao:      v, Tokens: t, Confirmacao: p.vistaConfirmacao(r.Context(), c.ID, r.URL.Query().Get("q")),
		Bloqueio: p.vistaBloqueio(r.Context(), c.ID, r.URL.Query().Get(parametroDaBusca(blocoBloqueio))), Apagar: a,
	}})
}
