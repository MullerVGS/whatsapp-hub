package painel

import (
	"context"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/transcricao"
)

// Bloco "Transcrição de áudio" de Ajustes: a chave da conta para as notas de
// voz que chegam (pacote transcricao).

type vistaTranscricao struct {
	Ligada bool
	Erro   string
}

// vistaTranscricao devolve nil quando o serviço não transcreve: o bloco some.
func (p *Painel) vistaTranscricao(ctx context.Context, contaID string) *vistaTranscricao {
	if !p.Transcreve || p.Bancos == nil {
		return nil
	}
	b, err := p.Bancos.Da(contaID)
	if err == nil {
		var ligada bool
		if ligada, err = transcricao.Ligada(ctx, b); err == nil {
			return &vistaTranscricao{Ligada: ligada}
		}
	}
	p.Log.Error("painel: ler ajuste da transcrição", "conta", contaID, "erro", err)
	return nil
}

// MarcarTranscricao liga ou desliga a transcrição automática (campo
// ligado=1). Com htmx devolve a chave como ficou; sem, volta para Ajustes.
func (p *Painel) MarcarTranscricao(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	v := p.vistaTranscricao(r.Context(), c.ID)
	if v == nil {
		http.NotFound(w, r)
		return
	}
	ligada := r.FormValue("ligado") == "1"
	b, err := p.Bancos.Da(c.ID)
	if err == nil {
		err = transcricao.Definir(r.Context(), b, ligada)
	}
	if err != nil {
		p.Log.Error("painel: guardar ajuste da transcrição", "conta", c.ID, "erro", err)
		v.Erro = "Não foi possível guardar. Tente de novo."
	} else {
		v.Ligada = ligada
	}
	if htmx(r) {
		p.fragmento(w, "ajustes", "transcricao-chave", v)
		return
	}
	http.Redirect(w, r, "/ajustes#transcricao", http.StatusSeeOther)
}
