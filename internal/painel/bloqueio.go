package painel

import (
	"context"
	"errors"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Bloco "Conversas bloqueadas" de Ajustes: o dono escolhe conversas que nenhum
// agente lê nem usa para enviar (chats.bloqueada no mensagens.db). O MCP e o
// /stream conferem a cada leitura, então a mudança vale na hora.

func (p *Painel) vistaBloqueio(ctx context.Context, contaID, busca string) vistaChats {
	return p.vistaChats(ctx, contaID, blocoBloqueio, busca, func(ctx context.Context, b *mensagens.Banco) ([]string, error) {
		return b.Bloqueadas(ctx)
	})
}

// OutrosBloqueio devolve as conversas não bloqueadas (recentes ou da busca),
// para a busca do bloco (htmx).
func (p *Painel) OutrosBloqueio(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "ajustes", "chats-outros", p.vistaBloqueio(r.Context(), c.ID, r.URL.Query().Get(parametroDaBusca(blocoBloqueio))))
}

// MarcarBloqueio bloqueia ou desbloqueia uma conversa (campos chat e
// ligado=1). Com htmx devolve a linha como ficou guardada; sem, volta para
// Ajustes.
func (p *Painel) MarcarBloqueio(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	_, ch, ligado, ok := p.chatDoForm(w, r, c.ID)
	if !ok {
		return
	}
	ctx := r.Context()
	it := itemDe(blocoBloqueio, ch, ligado)
	// Usar: uma troca do banco no meio (conversão da cifra) perderia a marca.
	err := p.Bancos.Usar(c.ID, func(b *mensagens.Banco) error { return b.DefinirBloqueada(ctx, ch.JID, ligado) })
	if errors.Is(err, mensagens.ErrNaoEncontrado) && !ligado {
		err = nil
	}
	if err != nil {
		p.Log.Error("painel: guardar conversa bloqueada", "conta", c.ID, "erro", err)
		it.Ligado = ch.Bloqueada
		it.Erro = "Não foi possível guardar. Tente de novo."
	} else if ligado && p.Arquivos != nil {
		p.Arquivos.EsquecerChat(c.ID, ch.JID)
	}
	if htmx(r) {
		p.fragmento(w, "ajustes", "chat-item", it)
		return
	}
	http.Redirect(w, r, "/ajustes#bloqueio", http.StatusSeeOther)
}
