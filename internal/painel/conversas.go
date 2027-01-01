package painel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/MullerVGS/whatsapp-hub/internal/confirmacao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Tela Conversas: o que os agentes podem em cada conversa. Tem duas abas com a
// mesma lista de chaves, cada uma com a sua marca no mensagens.db da conta. O
// MCP e o /stream consultam a marca a cada leitura, então a mudança vale na
// hora.

// aba é uma marca que o dono liga e desliga por conversa.
type aba struct {
	// Id vai no POST /conversas/<id> e em ?ver=<id>.
	Id      string
	listar  func(context.Context, *mensagens.Banco) ([]string, error)
	definir func(ctx context.Context, b *mensagens.Banco, jid string, ligado bool) error
}

var (
	// abaBloqueio: conversas que nenhum agente lê nem usa para enviar
	// (chats.bloqueada).
	abaBloqueio = aba{
		Id: "bloqueio",
		listar: func(ctx context.Context, b *mensagens.Banco) ([]string, error) {
			return b.Bloqueadas(ctx)
		},
		definir: func(ctx context.Context, b *mensagens.Banco, jid string, ligado bool) error {
			err := b.DefinirBloqueada(ctx, jid, ligado)
			if errors.Is(err, mensagens.ErrNaoEncontrado) && !ligado {
				return nil
			}
			return err
		},
	}
	// abaConfirmacao: conversas em que o read_and_confirm pode ler e reagir ✅
	// sem pedir (pacote confirmacao).
	abaConfirmacao = aba{Id: "confirmacao", listar: confirmacao.Listar, definir: confirmacao.Definir}
)

const (
	// recentesChats é quantas conversas não marcadas aparecem sem busca.
	recentesChats = 30
	// limiteBuscaChats é o máximo de conversas que a busca devolve.
	limiteBuscaChats = 50
)

type vistaConversas struct {
	Aba   string
	Busca string
	// Total de marcadas em cada aba.
	Bloqueadas, Confirmadas int
	// Sem busca, Marcadas e Recentes; com ela, só Achadas, ligadas ou não.
	Marcadas, Recentes, Achadas []itemChat
	// SemConversas: a conta ainda não tem conversa nenhuma.
	SemConversas bool
}

type itemChat struct {
	Aba, Id, JID, Nome string
	Grupo, Ligado      bool
	// Apoio é a linha pequena: "Grupo", "Bloqueada".
	Apoio string
	// Erro aparece na linha quando a mudança não foi guardada.
	Erro string
}

// respostaChat é a linha trocada pelo htmx e o novo total da aba.
type respostaChat struct {
	itemChat
	Total int
}

func itemDe(a aba, ch mensagens.Chat, ligado bool) itemChat {
	id := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, ch.JID)
	it := itemChat{Aba: a.Id, Id: "chat-" + id, JID: ch.JID, Nome: ch.Nome, Grupo: ch.Grupo, Ligado: ligado}
	switch {
	case a.Id == abaConfirmacao.Id && ch.Bloqueada:
		it.Apoio = "Bloqueada: os agentes não leem"
	case ch.Grupo:
		it.Apoio = "Grupo"
	}
	return it
}

// chatSemBanco descreve um chat marcado que sumiu do banco.
func chatSemBanco(jid string) mensagens.Chat {
	return mensagens.Chat{JID: jid, Nome: mensagens.NumeroLegivel(jid), Grupo: mensagens.EhGrupo(jid)}
}

func abaDe(r *http.Request) aba {
	if r.URL.Query().Get("ver") == abaConfirmacao.Id {
		return abaConfirmacao
	}
	return abaBloqueio
}

func (p *Painel) vistaConversas(ctx context.Context, contaID string, a aba, busca string) vistaConversas {
	v := vistaConversas{Aba: a.Id, Busca: strings.TrimSpace(busca)}
	if p.Bancos == nil {
		v.SemConversas = true
		return v
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", contaID, "erro", err)
		v.SemConversas = true
		return v
	}
	v.Bloqueadas, v.Confirmadas = p.totalDa(ctx, contaID, b, abaBloqueio), p.totalDa(ctx, contaID, b, abaConfirmacao)
	marcadas, err := a.listar(ctx, b)
	if err != nil {
		p.Log.Error("painel: ler conversas marcadas", "conta", contaID, "aba", a.Id, "erro", err)
	}
	f := mensagens.FiltroChats{Limite: recentesChats + len(marcadas)}
	if v.Busca != "" {
		f = mensagens.FiltroChats{Busca: v.Busca, PorNome: true, Limite: limiteBuscaChats}
	}
	chats, err := b.ListarChats(ctx, f)
	if err != nil {
		p.Log.Error("painel: listar chats", "conta", contaID, "erro", err)
	}
	if v.Busca != "" {
		for _, ch := range chats {
			v.Achadas = append(v.Achadas, itemDe(a, ch, slices.Contains(marcadas, ch.JID)))
		}
		return v
	}
	for _, jid := range marcadas {
		ch, err := b.Chat(ctx, jid)
		if err != nil {
			ch = chatSemBanco(jid)
		}
		v.Marcadas = append(v.Marcadas, itemDe(a, ch, true))
	}
	// Em português, sem diferenciar caixa: "Ícaro" fica entre "Hugo" e "João".
	ordem := collate.New(language.BrazilianPortuguese, collate.IgnoreCase)
	slices.SortFunc(v.Marcadas, func(a, b itemChat) int {
		return ordem.CompareString(a.Nome, b.Nome)
	})
	for _, ch := range chats {
		if len(v.Recentes) < recentesChats && !slices.Contains(marcadas, ch.JID) {
			v.Recentes = append(v.Recentes, itemDe(a, ch, false))
		}
	}
	v.SemConversas = len(v.Marcadas) == 0 && len(v.Recentes) == 0
	return v
}

func (p *Painel) totalDa(ctx context.Context, contaID string, b *mensagens.Banco, a aba) int {
	l, err := a.listar(ctx, b)
	if err != nil {
		p.Log.Error("painel: contar conversas marcadas", "conta", contaID, "aba", a.Id, "erro", err)
	}
	return len(l)
}

// Conversas mostra a aba pedida (?ver=confirmacao; sem ele, as bloqueadas),
// com a busca em ?q=.
func (p *Painel) Conversas(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.renderizar(w, "conversas", Pagina{Titulo: "Conversas", Secao: SecaoConversas, Conta: c,
		Dados: p.vistaConversas(r.Context(), c.ID, abaDe(r), r.URL.Query().Get("q"))})
}

// ListaConversas devolve só a lista, para a busca (htmx).
func (p *Painel) ListaConversas(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "conversas", "lista", p.vistaConversas(r.Context(), c.ID, abaDe(r), r.URL.Query().Get("q")))
}

// marcar liga ou desliga a marca da aba numa conversa (campos chat e
// ligado=1). Com htmx devolve a linha como ficou guardada; sem, volta para a
// aba. Desmarcar vale mesmo para um chat que sumiu do banco; marcar, só
// conversa que a conta tem.
func (p *Painel) marcar(a aba) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !mesmaOrigem(w, r) {
			return
		}
		c, ok := p.conta(w, r)
		if !ok {
			return
		}
		jid := strings.TrimSpace(r.FormValue("chat"))
		ligado := r.FormValue("ligado") == "1"
		if jid == "" || p.Bancos == nil {
			http.Error(w, "Conversa inválida.", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		var resp respostaChat
		// Usar: uma troca do banco no meio (conversão da cifra) perderia a marca.
		err := p.Bancos.Usar(c.ID, func(b *mensagens.Banco) error {
			ch, err := b.Chat(ctx, jid)
			if errors.Is(err, mensagens.ErrNaoEncontrado) && !ligado {
				ch, err = chatSemBanco(jid), nil
			}
			if err != nil {
				return err
			}
			resp.itemChat = itemDe(a, ch, ligado)
			if err := a.definir(ctx, b, jid, ligado); err != nil {
				p.Log.Error("painel: guardar marca da conversa", "conta", c.ID, "aba", a.Id, "erro", err)
				resp.Erro = "Não foi possível guardar. Tente de novo."
				if l, err := a.listar(ctx, b); err == nil {
					resp.Ligado = slices.Contains(l, jid)
				}
			}
			resp.Total = p.totalDa(ctx, c.ID, b, a)
			return nil
		})
		switch {
		case errors.Is(err, mensagens.ErrNaoEncontrado):
			http.Error(w, "Conversa não encontrada.", http.StatusNotFound)
			return
		case err != nil:
			p.Log.Error("painel: ler chat", "conta", c.ID, "erro", err)
			http.Error(w, "Erro interno.", http.StatusInternalServerError)
			return
		}
		if a.Id == abaBloqueio.Id && ligado && resp.Erro == "" && p.Arquivos != nil {
			p.Arquivos.EsquecerChat(c.ID, jid)
		}
		if htmx(r) {
			p.fragmento(w, "conversas", "chat-trocado", resp)
			return
		}
		http.Redirect(w, r, "/conversas?ver="+a.Id, http.StatusSeeOther)
	}
}
