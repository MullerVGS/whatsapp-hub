package painel

import (
	"context"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/confirmacao"
)

// Bloco "Confirmação automática" de Ajustes: o dono marca e desmarca os
// chats em que o read_and_confirm pode ler e reagir ✅ sem pedir. A lista
// fica no mensagens.db da conta (pacote confirmacao) e a tool a consulta a
// cada chamada, então a mudança vale na hora.

func (p *Painel) vistaConfirmacao(ctx context.Context, contaID, busca string) vistaChats {
	return p.vistaChats(ctx, contaID, blocoConfirmacao, busca, confirmacao.Listar)
}

// OutrosConfirmacao devolve as conversas não marcadas (recentes ou da busca),
// para a busca do bloco (htmx).
func (p *Painel) OutrosConfirmacao(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "ajustes", "chats-outros", p.vistaConfirmacao(r.Context(), c.ID, r.URL.Query().Get("q")))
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
	b, ch, ligado, ok := p.chatDoForm(w, r, c.ID)
	if !ok {
		return
	}
	ctx, jid := r.Context(), ch.JID
	it := itemDe(blocoConfirmacao, ch, ligado)
	if err := confirmacao.Definir(ctx, b, jid, ligado); err != nil {
		p.Log.Error("painel: guardar chat de confirmação", "conta", c.ID, "erro", err)
		it.Ligado, _ = confirmacao.Liberado(ctx, b, jid)
		it.Erro = "Não foi possível guardar. Tente de novo."
	}
	if htmx(r) {
		p.fragmento(w, "ajustes", "chat-item", it)
		return
	}
	http.Redirect(w, r, "/ajustes#confirmacao", http.StatusSeeOther)
}
