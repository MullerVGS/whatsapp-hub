package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Conversas: list_chats e list_messages, com os nomes e parâmetros do fork.

func registrarConversas(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsListChats]{
		Nome: "list_chats",
		Descricao: "List WhatsApp chats, most recently active first, with each chat's JID " +
			"(use it as chat_jid in other tools) and its last message. Times are in Brasília time. " +
			"Status updates (status@broadcast) are left out.",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"limit": 20, "page": 0, "include_last_message": true, "sort_by": "last_active", "kind": "all"},
		Opcoes:    map[string][]any{"sort_by": {"last_active", "name"}, "kind": {"all", "group", "direct"}},
		Rodar:     listChats,
	})
	adicionar(s, srv, Ferramenta[argsListMessages]{
		Nome: "list_messages",
		Descricao: "List WhatsApp messages in chronological order, grouped by chat, under a header with the " +
			"period in Brasília time. Filter by chat, sender, time window or text (full-text search, " +
			"accent- and case-insensitive). Returns the most recent matches; use page for older ones. " +
			"Long messages are cut at 500 characters; get_message_context with the message id reads one in full. " +
			"Status updates are left out unless chat_jid is status@broadcast.",
		Anotacoes: Leitura(),
		Padroes: map[string]any{"limit": 20, "page": 0, "include_context": true,
			"context_before": 1, "context_after": 1, "with_ids": true},
		Rodar: listMessages,
	})
}

type argsListChats struct {
	Query              string `json:"query,omitempty" jsonschema:"Search term matched against chat name or JID"`
	Limit              int    `json:"limit,omitempty" jsonschema:"Maximum number of chats to return"`
	Page               int    `json:"page,omitempty" jsonschema:"Page number for pagination, starting at 0"`
	IncludeLastMessage bool   `json:"include_last_message,omitempty" jsonschema:"Include the last message of each chat"`
	SortBy             string `json:"sort_by,omitempty" jsonschema:"last_active or name"`
	Archived           *bool  `json:"archived,omitempty" jsonschema:"true: only archived chats; false: only non-archived; omitted: both"`
	Kind               string `json:"kind,omitempty" jsonschema:"group, direct (one-to-one) or all"`
}

func listChats(ctx context.Context, c *Chamada, in argsListChats) (*sdk.CallToolResult, error) {
	limite := limiteOuPadrao(in.Limit, 20)
	f := mensagens.FiltroChats{
		Busca: in.Query, PorNome: in.SortBy == "name",
		Limite: limite, Deslocamento: max(in.Page, 0) * limite,
	}
	switch in.Kind {
	case "group":
		f.Tipo = "grupo"
	case "direct":
		f.Tipo = "individual"
	}
	if in.Archived != nil {
		f.SoArquivadas, f.OcultarArquivadas = *in.Archived, !*in.Archived
	}
	chats, err := c.Banco.ListarChats(ctx, f)
	if err != nil {
		return nil, errors.New("erro ao ler as conversas")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Horário de Brasília · %s", contagem(len(chats), "conversa", "conversas"))
	if in.Page > 0 {
		fmt.Fprintf(&b, " · página %d", in.Page)
	}
	b.WriteString("\n")
	for _, ch := range chats {
		tipo := "individual"
		if ch.Grupo {
			tipo = "grupo"
		}
		if ch.Arquivada {
			tipo += ", arquivada"
		}
		fmt.Fprintf(&b, "- %s (%s) · chat_jid=%s", ch.Nome, tipo, ch.JID)
		switch {
		case ch.UltimaEm.IsZero():
			b.WriteString(" · sem mensagens")
		case in.IncludeLastMessage && ch.Previa != "":
			fmt.Fprintf(&b, " · última %s: %s", mensagens.Hora(ch.UltimaEm, time.Time{}), cortarPrevia(ch.Previa))
		default:
			fmt.Fprintf(&b, " · última %s", mensagens.Hora(ch.UltimaEm, time.Time{}))
		}
		b.WriteString("\n")
	}
	if len(chats) == limite {
		fmt.Fprintf(&b, "Há mais conversas: page=%d\n", max(in.Page, 0)+1)
	}
	return Texto(strings.TrimRight(b.String(), "\n")), nil
}

type argsListMessages struct {
	After             string `json:"after,omitempty" jsonschema:"Only messages after this time, ISO-8601 (without an offset it is Brasília time)"`
	Before            string `json:"before,omitempty" jsonschema:"Only messages before this time, ISO-8601 (without an offset it is Brasília time)"`
	SenderPhoneNumber string `json:"sender_phone_number,omitempty" jsonschema:"Only messages from this sender: phone number or JID"`
	ChatJID           string `json:"chat_jid,omitempty" jsonschema:"Only messages from this chat (JID from list_chats)"`
	Query             string `json:"query,omitempty" jsonschema:"Search text: every word must appear, as a word or prefix"`
	Limit             int    `json:"limit,omitempty" jsonschema:"Maximum number of matching messages"`
	Page              int    `json:"page,omitempty" jsonschema:"Page number for pagination, starting at 0 (page 1 is older)"`
	IncludeContext    bool   `json:"include_context,omitempty" jsonschema:"Add messages around each match (ignored when reading a chat without query)"`
	ContextBefore     int    `json:"context_before,omitempty" jsonschema:"Messages of context before each match"`
	ContextAfter      int    `json:"context_after,omitempty" jsonschema:"Messages of context after each match"`
	WithIDs           bool   `json:"with_ids,omitempty" jsonschema:"Show each message id, needed to react, edit, delete or read in full"`
}

func listMessages(ctx context.Context, c *Chamada, in argsListMessages) (*sdk.CallToolResult, error) {
	c.Chat = strings.TrimSpace(in.ChatJID)
	depois, err := instante(in.After)
	if err != nil {
		return nil, errors.New("after inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	antes, err := instante(in.Before)
	if err != nil {
		return nil, errors.New("before inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	limite := limiteOuPadrao(in.Limit, 20)
	f := mensagens.FiltroMensagens{
		ChatJID: c.Chat, Remetente: remetente(in.SenderPhoneNumber), Ate: antes,
		Limite: limite, Deslocamento: max(in.Page, 0) * limite,
	}
	if !depois.IsZero() {
		// after é exclusivo, como no fork; o banco guarda segundos.
		f.Desde = time.Unix(depois.Unix()+1, 0)
	}

	var achadas []mensagens.Mensagem
	if strings.TrimSpace(in.Query) != "" {
		achadas, err = c.Banco.Buscar(ctx, in.Query, f)
		if errors.Is(err, mensagens.ErrBuscaVazia) {
			return nil, errors.New("query sem nenhuma palavra")
		}
	} else {
		achadas, err = c.Banco.Mensagens(ctx, f)
	}
	if err != nil {
		return nil, errors.New("erro ao ler as mensagens")
	}

	msgs := achadas
	// Lendo uma conversa inteira (sem busca), o contexto só repetiria as vizinhas.
	if in.IncludeContext && !(c.Chat != "" && in.Query == "") && (in.ContextBefore > 0 || in.ContextAfter > 0) {
		msgs, err = comContexto(ctx, c.Banco, achadas, min(max(in.ContextBefore, 0), 10), min(max(in.ContextAfter, 0), 10))
		if err != nil {
			return nil, errors.New("erro ao ler o contexto das mensagens")
		}
	}

	texto := mensagens.Formatar(msgs, mensagens.Formato{ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes, Desde: depois, Ate: antes})
	if len(achadas) == limite {
		texto += fmt.Sprintf("\nHá mais mensagens antes: page=%d", max(in.Page, 0)+1)
	}
	return Texto(texto), nil
}

// comContexto junta as vizinhas de cada mensagem, sem repetir nenhuma, em
// ordem cronológica.
func comContexto(ctx context.Context, b *mensagens.Banco, achadas []mensagens.Mensagem, antes, depois int) ([]mensagens.Mensagem, error) {
	vistas := map[string]bool{}
	var todas []mensagens.Mensagem
	juntar := func(l ...mensagens.Mensagem) {
		for _, m := range l {
			if k := m.ChatJID + "\x00" + m.ID; !vistas[k] {
				vistas[k] = true
				todas = append(todas, m)
			}
		}
	}
	for _, m := range achadas {
		ant, alvo, post, err := b.Contexto(ctx, m.ChatJID, m.ID, antes, depois)
		if errors.Is(err, mensagens.ErrNaoEncontrado) {
			juntar(m)
			continue
		}
		if err != nil {
			return nil, err
		}
		juntar(ant...)
		juntar(alvo)
		juntar(post...)
	}
	slices.SortStableFunc(todas, func(a, b mensagens.Mensagem) int { return a.Em.Compare(b.Em) })
	return todas, nil
}

// instante lê um horário ISO-8601; sem fuso, é horário de Brasília.
func instante(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, l := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	for _, l := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(l, s, mensagens.Brasilia); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("horário inválido")
}

// remetente aceita JID ou telefone em qualquer formatação (+55 27 9…).
func remetente(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "@") {
		return s
	}
	d := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if d == "" {
		return s
	}
	return d + "@s.whatsapp.net"
}

func limiteOuPadrao(n, padrao int) int {
	if n <= 0 {
		return padrao
	}
	return min(n, 500)
}

// cortarPrevia corta a última mensagem de um chat como o formato único corta
// uma mensagem.
func cortarPrevia(s string) string {
	n := utf8.RuneCountInString(s)
	if n <= mensagens.CorteAgentes {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:mensagens.CorteAgentes])) + "… (cortada: " + milhar(n) + " caracteres)"
}

func contagem(n int, um, varios string) string {
	if n == 1 {
		return "1 " + um
	}
	return milhar(n) + " " + varios
}

func milhar(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}
