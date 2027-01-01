package painel

import (
	"context"
	"net/http"
	"strings"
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

// nomesDasAcoes diz em português o que cada tool faz.
var nomesDasAcoes = map[string]string{
	"list_chats":                 "Lista de conversas",
	"list_messages":              "Leitura de mensagens",
	"search_contacts":            "Busca de contato",
	"get_chat":                   "Dados da conversa",
	"get_direct_chat_by_contact": "Busca de conversa pelo número",
	"get_contact_chats":          "Conversas de um contato",
	"get_last_interaction":       "Última mensagem com um contato",
	"get_message_context":        "Leitura em volta de uma mensagem",
	"get_chats_activity":         "Resumo da atividade",
	"find_mentions":              "Busca por palavra",
	"get_new_messages":           "Leitura das novas",
	"read_and_confirm":           "Leitura com ✅ automático",
	"get_media":                  "Abertura de mídia",
	"create_upload_url":          "Link para subir arquivo",
	"send_message":               "Envio de mensagem",
	"send_file":                  "Envio de arquivo",
	"react_to_message":           "Reação",
	"edit_message":               "Edição de mensagem",
	"delete_message":             "Mensagem apagada para todos",
	"update_group":               "Mudança nos dados do grupo",
}

// nomeDaAcao é o nome da tool em português, ou o dela se não há um.
func nomeDaAcao(tool string) string {
	if n := nomesDasAcoes[tool]; n != "" {
		return n
	}
	return tool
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

// AcoesAgentes devolve só o bloco "O que fizeram", para a pílula de filtro (htmx).
func (p *Painel) AcoesAgentes(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	p.fragmento(w, "agentes", "acoes", p.vistaAcoes(r.Context(), c.ID, soEscritas(r)))
}

func soEscritas(r *http.Request) bool { return r.URL.Query().Get("so") == "escritas" }

// vistaComAcesso é o bloco "Com acesso" de Agentes: os conectores OAuth
// autorizados e os tokens de stream, cada um com Revogar.
type vistaComAcesso struct {
	Conectores []itemConector
	Tokens     []itemToken
	Erro       string
}

type itemConector struct {
	ClientID string
	Nome     string
	Info     string
}

func (p *Painel) vistaComAcesso(ctx context.Context, contaID string) vistaComAcesso {
	v := vistaComAcesso{}
	t := p.vistaTokens(ctx, contaID, false)
	v.Tokens, v.Erro = t.Itens, t.Erro
	if p.OAuth == nil {
		return v
	}
	lista, err := p.OAuth.Conectores(ctx, contaID)
	if err != nil {
		p.Log.Error("painel: listar conectores", "conta", contaID, "erro", err)
		v.Erro = "Não foi possível ler os conectores. Tente de novo."
		return v
	}
	agora := time.Now()
	for _, c := range lista {
		it := itemConector{ClientID: c.ClientID, Nome: c.Nome}
		if it.Nome == "" {
			it.Nome = c.Site
		}
		if it.Nome == "" {
			it.Nome = "Conector sem nome"
		}
		var partes []string
		if c.Site != "" && c.Site != it.Nome {
			partes = append(partes, c.Site)
		}
		if !c.AutorizadoEm.IsZero() {
			partes = append(partes, "autorizado em "+c.AutorizadoEm.In(mensagens.Brasilia).Format("02/01"))
		}
		if c.UsadoEm.IsZero() {
			partes = append(partes, "ainda não usado")
		} else {
			partes = append(partes, "usado "+haQuanto(c.UsadoEm, agora))
		}
		it.Info = strings.Join(partes, " · ")
		v.Conectores = append(v.Conectores, it)
	}
	return v
}

// RevogarConector corta na hora o acesso de um conector OAuth à conta (os
// tokens de acesso e de refresh dele). Com htmx devolve o bloco "Com acesso";
// sem, volta para Agentes.
func (p *Painel) RevogarConector(w http.ResponseWriter, r *http.Request) {
	if !mesmaOrigem(w, r) {
		return
	}
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	if p.OAuth == nil {
		http.NotFound(w, r)
		return
	}
	cliente := r.FormValue("cliente")
	_, err := p.OAuth.RevogarConector(r.Context(), c.ID, cliente)
	if err != nil {
		p.Log.Error("painel: revogar conector", "conta", c.ID, "erro", err)
	}
	if !htmx(r) {
		http.Redirect(w, r, "/agentes", http.StatusSeeOther)
		return
	}
	v := p.vistaComAcesso(r.Context(), c.ID)
	if err != nil {
		v.Erro = "Não foi possível revogar. Tente de novo."
	}
	p.fragmento(w, "agentes", "com-acesso", v)
}
