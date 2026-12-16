package painel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MullerVGS/whatsapp-hub/internal/confirmacao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Bloco "Confirmação automática" de Ajustes: o dono marca e desmarca os
// chats em que o read_and_confirm pode ler e reagir ✅ sem pedir. A lista
// fica no mensagens.db da conta (pacote confirmacao) e a tool a consulta a
// cada chamada, então a mudança vale na hora.

const (
	// recentesConfirmacao é quantas conversas não marcadas aparecem sem busca.
	recentesConfirmacao = 8
	// limiteBuscaConfirmacao é o máximo de conversas que a busca devolve.
	limiteBuscaConfirmacao = 20
)

type vistaConfirmacao struct {
	Busca string
	// Marcados vêm primeiro; Outros são as recentes ou o resultado da busca.
	Marcados, Outros []itemConfirmacao
	// SemConversas: a conta ainda não tem conversa nenhuma.
	SemConversas bool
}

type itemConfirmacao struct {
	Id, JID, Nome string
	Grupo, Ligado bool
	// Erro aparece na linha quando a mudança não foi guardada.
	Erro string
}

func idConfirmacao(jid string) string {
	return "conf-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, jid)
}

func itemDe(ch mensagens.Chat, ligado bool) itemConfirmacao {
	return itemConfirmacao{Id: idConfirmacao(ch.JID), JID: ch.JID, Nome: ch.Nome, Grupo: ch.Grupo, Ligado: ligado}
}

func (p *Painel) vistaConfirmacao(ctx context.Context, contaID, busca string) vistaConfirmacao {
	v := vistaConfirmacao{Busca: strings.TrimSpace(busca)}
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
	marcados, err := confirmacao.Listar(ctx, b)
	if err != nil {
		p.Log.Error("painel: ler chats de confirmação", "conta", contaID, "erro", err)
	}
	for _, jid := range marcados {
		ch, err := b.Chat(ctx, jid)
		if err != nil {
			ch = mensagens.Chat{JID: jid, Nome: mensagens.NumeroLegivel(jid), Grupo: mensagens.EhGrupo(jid)}
		}
		v.Marcados = append(v.Marcados, itemDe(ch, true))
	}
	slices.SortFunc(v.Marcados, func(a, b itemConfirmacao) int {
		return strings.Compare(strings.ToLower(a.Nome), strings.ToLower(b.Nome))
	})

	f := mensagens.FiltroChats{Limite: recentesConfirmacao + len(marcados)}
	if v.Busca != "" {
		f = mensagens.FiltroChats{Busca: v.Busca, PorNome: true, Limite: limiteBuscaConfirmacao + len(marcados)}
	}
	chats, err := b.ListarChats(ctx, f)
	if err != nil {
		p.Log.Error("painel: listar chats", "conta", contaID, "erro", err)
	}
	for _, ch := range chats {
		if slices.Contains(marcados, ch.JID) {
			continue
		}
		v.Outros = append(v.Outros, itemDe(ch, false))
	}
	max := recentesConfirmacao
	if v.Busca != "" {
		max = limiteBuscaConfirmacao
	}
	if len(v.Outros) > max {
		v.Outros = v.Outros[:max]
	}
	v.SemConversas = v.Busca == "" && len(v.Marcados) == 0 && len(v.Outros) == 0
	return v
}

// OutrosConfirmacao devolve as conversas não marcadas (recentes ou da busca),
// para a busca do bloco (htmx).
func (p *Painel) OutrosConfirmacao(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "ajustes", "confirmacao-outros", p.vistaConfirmacao(r.Context(), c.ID, r.URL.Query().Get("q")))
}

// MarcarConfirmacao liga ou desliga um chat (campos chat e ligado=1). Com
// htmx devolve a linha como ficou guardada; sem, volta para Ajustes.
func (p *Painel) MarcarConfirmacao(w http.ResponseWriter, r *http.Request) {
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
	b, err := p.Bancos.Da(c.ID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", c.ID, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	// Desmarcar vale mesmo para um chat que sumiu do banco; marcar, só
	// conversa que a conta tem.
	ch, err := b.Chat(ctx, jid)
	switch {
	case err == nil:
	case errors.Is(err, mensagens.ErrNaoEncontrado) && !ligado:
		ch = mensagens.Chat{JID: jid, Nome: mensagens.NumeroLegivel(jid), Grupo: mensagens.EhGrupo(jid)}
	case errors.Is(err, mensagens.ErrNaoEncontrado):
		http.Error(w, "Conversa não encontrada.", http.StatusNotFound)
		return
	default:
		p.Log.Error("painel: ler chat", "conta", c.ID, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	it := itemDe(ch, ligado)
	if err := confirmacao.Definir(ctx, b, jid, ligado); err != nil {
		p.Log.Error("painel: guardar chat de confirmação", "conta", c.ID, "erro", err)
		it.Ligado, _ = confirmacao.Liberado(ctx, b, jid)
		it.Erro = "Não foi possível guardar. Tente de novo."
	}
	if htmx(r) {
		p.fragmento(w, "ajustes", "confirmacao-item", it)
		return
	}
	http.Redirect(w, r, "/ajustes#confirmacao", http.StatusSeeOther)
}
