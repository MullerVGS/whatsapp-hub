package painel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Lista de conversas com uma chave em cada linha: as marcadas primeiro, depois
// as recentes ou as da busca. Serve aos blocos Confirmação automática e
// Conversas bloqueadas de Ajustes.

// Um bloco dá nome aos ids da página, à rota (/ajustes/<bloco>) e à âncora.
const (
	blocoConfirmacao = "confirmacao"
	blocoBloqueio    = "bloqueio"
)

const (
	// recentesChats é quantas conversas não marcadas aparecem sem busca.
	recentesChats = 8
	// limiteBuscaChats é o máximo de conversas que a busca devolve.
	limiteBuscaChats = 20
)

type vistaChats struct {
	Bloco string
	// Parametro é o nome da busca na URL de Ajustes, sem JS.
	Parametro, Busca string
	// Marcados vêm primeiro; Outros são as recentes ou o resultado da busca.
	Marcados, Outros []itemChat
	// SemConversas: a conta ainda não tem conversa nenhuma.
	SemConversas bool
}

type itemChat struct {
	Bloco, Id, JID, Nome string
	Grupo, Ligado        bool
	// Erro aparece na linha quando a mudança não foi guardada.
	Erro string
}

func idDoChat(bloco, jid string) string {
	return bloco[:4] + "-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, jid)
}

func itemDe(bloco string, ch mensagens.Chat, ligado bool) itemChat {
	return itemChat{Bloco: bloco, Id: idDoChat(bloco, ch.JID), JID: ch.JID, Nome: ch.Nome, Grupo: ch.Grupo, Ligado: ligado}
}

// parametroDaBusca: cada bloco tem o seu, para a busca sem JS de um não mexer no outro.
func parametroDaBusca(bloco string) string {
	if bloco == blocoBloqueio {
		return "bloquear"
	}
	return "q"
}

func (p *Painel) vistaChats(ctx context.Context, contaID, bloco, busca string, listar func(context.Context, *mensagens.Banco) ([]string, error)) vistaChats {
	v := vistaChats{Bloco: bloco, Parametro: parametroDaBusca(bloco), Busca: strings.TrimSpace(busca)}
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
	marcados, err := listar(ctx, b)
	if err != nil {
		p.Log.Error("painel: ler conversas marcadas", "conta", contaID, "bloco", bloco, "erro", err)
	}
	for _, jid := range marcados {
		ch, err := b.Chat(ctx, jid)
		if err != nil {
			ch = mensagens.Chat{JID: jid, Nome: mensagens.NumeroLegivel(jid), Grupo: mensagens.EhGrupo(jid)}
		}
		v.Marcados = append(v.Marcados, itemDe(bloco, ch, true))
	}
	slices.SortFunc(v.Marcados, func(a, b itemChat) int {
		return strings.Compare(strings.ToLower(a.Nome), strings.ToLower(b.Nome))
	})

	f := mensagens.FiltroChats{Limite: recentesChats + len(marcados)}
	if v.Busca != "" {
		f = mensagens.FiltroChats{Busca: v.Busca, PorNome: true, Limite: limiteBuscaChats + len(marcados)}
	}
	chats, err := b.ListarChats(ctx, f)
	if err != nil {
		p.Log.Error("painel: listar chats", "conta", contaID, "erro", err)
	}
	for _, ch := range chats {
		if slices.Contains(marcados, ch.JID) {
			continue
		}
		v.Outros = append(v.Outros, itemDe(bloco, ch, false))
	}
	max := recentesChats
	if v.Busca != "" {
		max = limiteBuscaChats
	}
	if len(v.Outros) > max {
		v.Outros = v.Outros[:max]
	}
	v.SemConversas = v.Busca == "" && len(v.Marcados) == 0 && len(v.Outros) == 0
	return v
}

// chatDoForm lê os campos chat e ligado=1 do POST de uma linha; responde o
// erro e devolve ok falso se a conversa não serve. Desmarcar vale mesmo para um
// chat que sumiu do banco; marcar, só conversa que a conta tem.
func (p *Painel) chatDoForm(w http.ResponseWriter, r *http.Request, contaID string) (b *mensagens.Banco, ch mensagens.Chat, ligado, ok bool) {
	jid := strings.TrimSpace(r.FormValue("chat"))
	ligado = r.FormValue("ligado") == "1"
	if jid == "" || p.Bancos == nil {
		http.Error(w, "Conversa inválida.", http.StatusBadRequest)
		return nil, ch, false, false
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", contaID, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return nil, ch, false, false
	}
	ch, err = b.Chat(r.Context(), jid)
	switch {
	case err == nil:
	case errors.Is(err, mensagens.ErrNaoEncontrado) && !ligado:
		ch = mensagens.Chat{JID: jid, Nome: mensagens.NumeroLegivel(jid), Grupo: mensagens.EhGrupo(jid)}
	case errors.Is(err, mensagens.ErrNaoEncontrado):
		http.Error(w, "Conversa não encontrada.", http.StatusNotFound)
		return nil, ch, false, false
	default:
		p.Log.Error("painel: ler chat", "conta", contaID, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return nil, ch, false, false
	}
	return b, ch, ligado, true
}
