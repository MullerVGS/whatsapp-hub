package painel

import (
	"context"
	"net/http"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// LimiteAcoes é quantas ações o bloco "O que fizeram" mostra.
const LimiteAcoes = 30

// vistaAcoes é o bloco "O que fizeram" de Agentes: as ações recentes dos
// agentes na conta, sem conteúdo de mensagem.
type vistaAcoes struct {
	SoEscritas bool
	Itens      []itemAcao
}

type itemAcao struct {
	Hora    string
	Tool    string
	Quem    string
	Chat    string
	Escrita bool
	Sucesso bool
}

func (p *Painel) vistaAcoes(ctx context.Context, contaID string, soEscritas bool) vistaAcoes {
	v := vistaAcoes{SoEscritas: soEscritas}
	if p.Bancos == nil {
		return v
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", contaID, "erro", err)
		return v
	}
	listar := acoes.Listar
	if soEscritas {
		listar = acoes.ListarEscritas
	}
	lista, err := listar(ctx, b, LimiteAcoes)
	if err != nil {
		p.Log.Error("painel: ler log de ações", "conta", contaID, "erro", err)
		return v
	}
	agora := time.Now().In(mensagens.Brasilia)
	quem, chats := map[string]string{}, map[string]string{}
	for _, a := range lista {
		it := itemAcao{Tool: a.Tool, Escrita: acoes.Escrita(a.Tool), Sucesso: a.Sucesso, Hora: horaCurta(a.Em, agora)}
		nome, ok := quem[a.ClienteID]
		if !ok {
			if p.OAuth != nil {
				nome = p.OAuth.NomeDoCliente(ctx, a.ClienteID)
			}
			if nome == "" {
				nome = "Agente"
			}
			quem[a.ClienteID] = nome
		}
		it.Quem = nome
		if a.Chat != "" {
			nome, ok := chats[a.Chat]
			if !ok {
				nome, _ = b.NomeDoChat(ctx, a.Chat)
				if nome == "" {
					nome = mensagens.NumeroLegivel(a.Chat)
				}
				chats[a.Chat] = nome
			}
			it.Chat = nome
		}
		v.Itens = append(v.Itens, it)
	}
	return v
}

// horaCurta: "11:07" hoje, "15/12" antes (horário de Brasília).
func horaCurta(t, agora time.Time) string {
	t = t.In(mensagens.Brasilia)
	if t.Year() == agora.Year() && t.YearDay() == agora.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("02/01")
}

// AcoesAgentes devolve só o bloco "O que fizeram", para a pílula de filtro (htmx).
func (p *Painel) AcoesAgentes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "agentes", "acoes", p.vistaAcoes(r.Context(), c.ID, soEscritas(r)))
}

func soEscritas(r *http.Request) bool { return r.URL.Query().Get("so") == "escritas" }
