package painel

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// vistaApagar é o cartão "Apagar conta" de Ajustes.
type vistaApagar struct {
	// Frase é o que o dono digita para confirmar: "apagar <email>".
	Frase string
	// Digitado volta no campo quando a frase não confere.
	Digitado string
	Erro     string
}

type dadosApagada struct {
	Email string
	// Deslogou: havia número pareado e o logout no WhatsApp deu certo.
	Deslogou bool
}

func frase(c contas.Conta) string { return "apagar " + c.Email }

// ApagarConta apaga a conta inteira depois da frase exata: tira o acesso dos
// agentes (tokens OAuth e de stream), faz logout do WhatsApp, fecha e apaga a
// pasta (sessão, mensagens, chats de confirmação, ações e eventos) e a linha
// do hub.db. Depois mostra a tela de conta apagada; o próximo acesso cria uma
// conta nova, vazia.
func (p *Painel) ApagarConta(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	digitado := r.FormValue("frase")
	if strings.TrimSpace(digitado) != frase(c) {
		p.paginaAjustesTudo(w, r, http.StatusBadRequest, c, p.vista(r.Context(), c), p.vistaTokens(r.Context(), c.ID, true), vistaApagar{
			Frase: frase(c), Digitado: digitado,
			Erro: "A frase não confere. Copie a frase acima ou digite exatamente igual.",
		})
		return
	}
	pareado := p.Sessoes.Situacao(c.ID).Pareado
	deslogou, err := p.apagar(r.Context(), c)
	if err != nil {
		p.Log.Error("painel: apagar conta", "conta", c.ID, "erro", err)
		p.paginaAjustesTudo(w, r, http.StatusInternalServerError, c, p.vista(r.Context(), c), p.vistaTokens(r.Context(), c.ID, true), vistaApagar{
			Frase: frase(c), Erro: "Não foi possível apagar tudo. Tente de novo.",
		})
		return
	}
	p.Log.Info("painel: conta apagada", "conta", c.ID)
	p.renderizar(w, "apagada", Pagina{Titulo: "Conta apagada", Dados: dadosApagada{Email: c.Email, Deslogou: pareado && deslogou}})
}

// apagar desliga tudo que a conta tem no serviço, na ordem que corta primeiro
// o acesso dos agentes. Um logout que falha (sem conexão com o WhatsApp) não
// impede o resto: a sessão sai com a pasta.
func (p *Painel) apagar(ctx context.Context, c contas.Conta) (deslogou bool, err error) {
	ctx = context.WithoutCancel(ctx)
	var errs []error
	if p.OAuth != nil {
		errs = append(errs, p.OAuth.ApagarConta(ctx, c.ID, c.Email))
	}
	if p.Stream != nil {
		errs = append(errs, p.Stream.RevogarDaConta(ctx, c.ID))
	}
	if err := p.Sessoes.Remover(ctx, c.ID); err != nil {
		p.Log.Warn("painel: logout ao apagar a conta; a sessão sai com a pasta", "conta", c.ID, "erro", err)
	} else {
		deslogou = true
	}
	if p.Arquivos != nil {
		p.Arquivos.EsquecerConta(c.ID)
	}
	if p.Bancos != nil {
		errs = append(errs, p.Bancos.FecharConta(c.ID))
	}
	if err := errors.Join(errs...); err != nil {
		return deslogou, err
	}
	return deslogou, p.Contas.Apagar(ctx, c.ID)
}
