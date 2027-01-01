package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Leitura: contatos, um chat, contexto de uma mensagem, atividade e citações,
// com os nomes e parâmetros do fork.

func registrarLeitura(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsSearchContacts]{
		Nome: "search_contacts",
		Descricao: "Search WhatsApp contacts (one-to-one chats) by name or phone number. Each line is " +
			"name · phone; the phone (or the JID shown for contacts without one) works as jid or " +
			"sender_phone_number in other tools.",
		Anotacoes: Leitura(),
		Rodar:     searchContacts,
	})
	adicionar(s, srv, Ferramenta[argsGetChat]{
		Nome:      "get_chat",
		Descricao: "Get a WhatsApp chat by JID: name, kind, archived and, optionally, its last message (Brasília time).",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"include_last_message": true},
		Rodar:     getChat,
	})
	adicionar(s, srv, Ferramenta[argsDirectChat]{
		Nome: "get_direct_chat_by_contact",
		Descricao: "Find the one-to-one WhatsApp chat with a phone number (any formatting, or part of it) " +
			"and return its chat_jid and last message (Brasília time).",
		Anotacoes: Leitura(),
		Rodar:     getDirectChat,
	})
	adicionar(s, srv, Ferramenta[argsContactChats]{
		Nome: "get_contact_chats",
		Descricao: "List the WhatsApp chats involving a contact: the one-to-one chat and the groups where " +
			"they wrote, most recently active first, with each chat_jid.",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"limit": 20, "page": 0},
		Rodar:     getContactChats,
	})
	adicionar(s, srv, Ferramenta[argsLastInteraction]{
		Nome: "get_last_interaction",
		Descricao: "Get the most recent WhatsApp message with a contact (sent by them or in the one-to-one " +
			"chat with them), with its chat and time in Brasília time.",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"with_ids": true},
		Rodar:     getLastInteraction,
	})
	adicionar(s, srv, Ferramenta[argsMessageContext]{
		Nome: "get_message_context",
		Descricao: "Read a WhatsApp message in full (never cut) with the messages around it in the same chat, " +
			"in chronological order, Brasília time. The target line starts with \"»\".",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"before": 5, "after": 5, "with_ids": true},
		Rodar:     getMessageContext,
	})
	adicionar(s, srv, Ferramenta[argsChatsActivity]{
		Nome: "get_chats_activity",
		Descricao: "Everything said in WhatsApp conversations during a period, grouped by conversation (busiest " +
			"first), with sender names and Brasília times. Suited to daily digests. Counts cover the whole " +
			"period; each conversation shows its most recent max_messages_per_chat messages. Times without " +
			"an offset are Brasília time. Archived conversations are included by default.",
		Anotacoes: Leitura(),
		Padroes: map[string]any{"kind": "group", "max_messages_per_chat": 150, "include_archived": true,
			"with_ids": false},
		Opcoes: map[string][]any{"kind": {"group", "direct", "all"}},
		Rodar:  getChatsActivity,
	})
	adicionar(s, srv, Ferramenta[argsFindMentions]{
		Nome: "find_mentions",
		Descricao: "WhatsApp messages whose text mentions any of the terms (a company, a person, a product): " +
			"whole words, ignoring case and accents; a multi-word term matches as a phrase. Grouped by " +
			"conversation, chronological, Brasília time. The total count is always reported. Times without " +
			"an offset are Brasília time. Use with_ids to get ids for get_message_context.",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"kind": "all", "limit": 100, "with_ids": false},
		Opcoes:    map[string][]any{"kind": {"group", "direct", "all"}},
		Rodar:     findMentions,
	})
}

// --- contatos e chats ---

type argsSearchContacts struct {
	Query string `json:"query" jsonschema:"Search term matched against contact names or phone numbers"`
}

func searchContacts(ctx context.Context, c *Chamada, in argsSearchContacts) (*sdk.CallToolResult, error) {
	busca := strings.TrimSpace(in.Query)
	if busca == "" {
		return nil, errors.New("query vazia")
	}
	// Telefone formatado (+55 27 9…) busca pelos dígitos.
	if d := digitos(busca); d != "" && !strings.ContainsFunc(busca, unicode.IsLetter) {
		busca = d
	}
	chats, err := c.Banco.ListarChats(ctx, mensagens.FiltroChats{Busca: busca, Tipo: "individual", PorNome: true, Limite: 50})
	if err != nil {
		return nil, errors.New("erro ao ler os contatos")
	}
	var b strings.Builder
	b.WriteString(contagem(len(chats), "contato", "contatos"))
	for _, ch := range chats {
		b.WriteString("\n- ")
		ident := ch.JID
		if strings.HasSuffix(ch.JID, "@s.whatsapp.net") {
			ident = mensagens.NumeroLegivel(ch.JID)
		}
		if ch.Nome != mensagens.NumeroLegivel(ch.JID) {
			b.WriteString(ch.Nome)
			b.WriteString(" · ")
		}
		b.WriteString(ident)
		if ch.Bloqueada {
			b.WriteString(" (" + marcaBloqueada + ")")
		}
	}
	return Texto(b.String()), nil
}

type argsGetChat struct {
	ChatJID            string `json:"chat_jid" jsonschema:"The JID of the chat (from list_chats)"`
	IncludeLastMessage bool   `json:"include_last_message,omitempty" jsonschema:"Include the last message"`
}

func getChat(ctx context.Context, c *Chamada, in argsGetChat) (*sdk.CallToolResult, error) {
	c.Chat = strings.TrimSpace(in.ChatJID)
	ch, err := c.Banco.Chat(ctx, c.Chat)
	if errors.Is(err, mensagens.ErrNaoEncontrado) {
		return Texto("Nenhuma conversa com esse chat_jid."), nil
	}
	if err != nil {
		return nil, errors.New("erro ao ler a conversa")
	}
	return Texto("Horário de Brasília\n" + linhaChat(ch, in.IncludeLastMessage, false)), nil
}

type argsDirectChat struct {
	SenderPhoneNumber string `json:"sender_phone_number" jsonschema:"Phone number (any formatting, or part of it) or JID"`
}

func getDirectChat(ctx context.Context, c *Chamada, in argsDirectChat) (*sdk.CallToolResult, error) {
	alvo := remetente(in.SenderPhoneNumber)
	if alvo == "" {
		return nil, errors.New("sender_phone_number vazio")
	}
	ch, err := c.Banco.Chat(ctx, alvo)
	if errors.Is(err, mensagens.ErrNaoEncontrado) && !strings.Contains(strings.TrimSpace(in.SenderPhoneNumber), "@") {
		// Como o fork: parte do número também acha (sem DDI, por exemplo).
		ch, err = chatPorTrechoDoNumero(ctx, c.Banco, digitos(in.SenderPhoneNumber))
	}
	if errors.Is(err, mensagens.ErrNaoEncontrado) || (err == nil && mensagens.EhGrupo(ch.JID)) {
		return Texto("Nenhuma conversa individual com esse número."), nil
	}
	if err != nil {
		return nil, errors.New("erro ao ler a conversa")
	}
	c.Chat = ch.JID
	return Texto("Horário de Brasília\n" + linhaChat(ch, true, true)), nil
}

// chatPorTrechoDoNumero acha o chat individual mais recente cujo número
// contém os dígitos.
func chatPorTrechoDoNumero(ctx context.Context, b *mensagens.Banco, d string) (mensagens.Chat, error) {
	if len(d) < 4 {
		return mensagens.Chat{}, mensagens.ErrNaoEncontrado
	}
	l, err := b.ListarChats(ctx, mensagens.FiltroChats{Busca: d, Tipo: "individual", Limite: 20})
	if err != nil {
		return mensagens.Chat{}, err
	}
	for _, ch := range l {
		if usuario, _, _ := strings.Cut(ch.JID, "@"); strings.Contains(usuario, d) {
			return ch, nil
		}
	}
	return mensagens.Chat{}, mensagens.ErrNaoEncontrado
}

type argsContactChats struct {
	JID   string `json:"jid" jsonschema:"The contact's JID or phone number"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of chats to return"`
	Page  int    `json:"page,omitempty" jsonschema:"Page number for pagination, starting at 0"`
}

func getContactChats(ctx context.Context, c *Chamada, in argsContactChats) (*sdk.CallToolResult, error) {
	jid := remetente(in.JID)
	if jid == "" {
		return nil, errors.New("jid vazio")
	}
	c.Chat = jid
	if err := c.barrada(ctx, jid); err != nil {
		return nil, err
	}
	limite := limiteOuPadrao(in.Limit, 20)
	chats, err := c.Banco.ChatsDoContato(ctx, jid, limite, max(in.Page, 0)*limite)
	if err != nil {
		return nil, errors.New("erro ao ler as conversas")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Horário de Brasília · %s", contagem(len(chats), "conversa", "conversas"))
	if in.Page > 0 {
		fmt.Fprintf(&b, " · página %d", in.Page)
	}
	for _, ch := range chats {
		b.WriteString("\n" + linhaChat(ch, true, true))
	}
	if len(chats) == limite {
		fmt.Fprintf(&b, "\nHá mais conversas: page=%d", max(in.Page, 0)+1)
	}
	return Texto(b.String()), nil
}

const marcaBloqueada = "bloqueada para agentes"

// linhaChat é a linha de um chat nas listas: "- Nome (individual) ·
// chat_jid=… · última 15/12 23:57: prévia".
func linhaChat(ch mensagens.Chat, comUltima, comJID bool) string {
	var b strings.Builder
	tipo := "individual"
	if ch.Grupo {
		tipo = "grupo"
	}
	if ch.Arquivada {
		tipo += ", arquivada"
	}
	if ch.Bloqueada {
		tipo += ", " + marcaBloqueada
	}
	fmt.Fprintf(&b, "- %s (%s)", ch.Nome, tipo)
	if comJID {
		fmt.Fprintf(&b, " · chat_jid=%s", ch.JID)
	}
	switch {
	case ch.Bloqueada:
	case ch.UltimaEm.IsZero():
		b.WriteString(" · sem mensagens")
	case comUltima && ch.Previa != "":
		fmt.Fprintf(&b, " · última %s: %s", mensagens.Hora(ch.UltimaEm, time.Time{}), cortarPrevia(ch.Previa))
	default:
		fmt.Fprintf(&b, " · última %s", mensagens.Hora(ch.UltimaEm, time.Time{}))
	}
	return b.String()
}

// --- mensagens ---

type argsLastInteraction struct {
	JID     string `json:"jid" jsonschema:"The contact's JID or phone number"`
	WithIDs bool   `json:"with_ids,omitempty" jsonschema:"Show the message id, needed to react, edit or delete"`
}

func getLastInteraction(ctx context.Context, c *Chamada, in argsLastInteraction) (*sdk.CallToolResult, error) {
	jid := remetente(in.JID)
	if jid == "" {
		return nil, errors.New("jid vazio")
	}
	c.Chat = jid
	if err := c.barrada(ctx, jid); err != nil {
		return nil, err
	}
	m, err := c.Banco.UltimaComContato(ctx, jid)
	if errors.Is(err, mensagens.ErrNaoEncontrado) {
		return Texto("Nenhuma mensagem com esse contato."), nil
	}
	if err != nil {
		return nil, errors.New("erro ao ler as mensagens")
	}
	return Texto(mensagens.Formatar([]mensagens.Mensagem{m},
		mensagens.Formato{ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes})), nil
}

type argsMessageContext struct {
	MessageID string `json:"message_id" jsonschema:"The ID of the message"`
	Before    int    `json:"before,omitempty" jsonschema:"Messages to include before the target"`
	After     int    `json:"after,omitempty" jsonschema:"Messages to include after the target"`
	ChatJID   string `json:"chat_jid,omitempty" jsonschema:"JID of the chat; optional, found from message_id when omitted"`
	WithIDs   bool   `json:"with_ids,omitempty" jsonschema:"Show each message id"`
}

func getMessageContext(ctx context.Context, c *Chamada, in argsMessageContext) (*sdk.CallToolResult, error) {
	id := strings.TrimSpace(in.MessageID)
	if id == "" {
		return nil, errors.New("message_id vazio")
	}
	c.Chat = strings.TrimSpace(in.ChatJID)
	if c.Chat == "" {
		chats, err := c.Banco.ChatsDaMensagem(ctx, id)
		if err != nil {
			return nil, errors.New("erro ao procurar a mensagem")
		}
		if len(chats) == 0 {
			return Texto("Nenhuma mensagem com esse message_id."), nil
		}
		c.Chat = chats[0]
	}
	ant, alvo, post, err := c.Banco.Contexto(ctx, c.Chat, id, max(in.Before, 0), max(in.After, 0))
	if errors.Is(err, mensagens.ErrNaoEncontrado) {
		return Texto("Nenhuma mensagem com esse message_id nesse chat."), nil
	}
	if errors.Is(err, mensagens.ErrBloqueada) {
		return nil, errBloqueada
	}
	if err != nil {
		return nil, errors.New("erro ao ler o contexto da mensagem")
	}

	primeira, ultima := alvo.Em, alvo.Em
	if len(ant) > 0 {
		primeira = ant[0].Em
	}
	if len(post) > 0 {
		ultima = post[len(post)-1].Em
	}
	f := mensagens.Formato{ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes}
	var b strings.Builder
	fmt.Fprintf(&b, "Período: %s → %s (horário de Brasília) · 1 conversa · %s\n",
		mensagens.Hora(primeira, time.Time{}), mensagens.Hora(ultima, time.Time{}),
		contagem(len(ant)+1+len(post), "mensagem", "mensagens"))
	b.WriteString(cabecalhoChat(alvo.ChatNome, alvo.ChatGrupo))
	for _, m := range ant {
		b.WriteString("\n" + mensagens.Linha(m, f))
	}
	inteira := f
	inteira.Cortar = 0
	b.WriteString("\n» " + mensagens.Linha(alvo, inteira))
	for _, m := range post {
		b.WriteString("\n" + mensagens.Linha(m, f))
	}
	return Texto(b.String()), nil
}

func cabecalhoChat(nome string, grupo bool) string {
	if grupo {
		return "## " + nome + " (grupo)"
	}
	return "## " + nome + " (individual)"
}

// --- resumos por período ---

type argsChatsActivity struct {
	After              string `json:"after,omitempty" jsonschema:"ISO-8601 start of the period (inclusive); default 24 hours before before"`
	Before             string `json:"before,omitempty" jsonschema:"ISO-8601 end of the period (exclusive); default now"`
	Kind               string `json:"kind,omitempty" jsonschema:"group, direct (one-to-one) or all"`
	ChatQuery          string `json:"chat_query,omitempty" jsonschema:"Only conversations whose name or JID contains this text (case-insensitive)"`
	MaxMessagesPerChat int    `json:"max_messages_per_chat,omitempty" jsonschema:"Most recent messages shown per conversation; 0 shows only the counts"`
	IncludeArchived    bool   `json:"include_archived,omitempty" jsonschema:"Include archived conversations"`
	WithIDs            bool   `json:"with_ids,omitempty" jsonschema:"Show each chat_jid and message id (to act on them)"`
}

func getChatsActivity(ctx context.Context, c *Chamada, in argsChatsActivity) (*sdk.CallToolResult, error) {
	desde, ate, err := periodo(in.After, in.Before, 24*time.Hour)
	if err != nil {
		return nil, err
	}
	conversas, err := c.Banco.Atividade(ctx, mensagens.FiltroAtividade{
		Desde: desde, Ate: ate, Tipo: tipoDoKind(in.Kind), Busca: in.ChatQuery,
		OcultarArquivadas: !in.IncludeArchived, MaxPorChat: min(max(in.MaxMessagesPerChat, 0), 500),
	})
	if err != nil {
		return nil, errors.New("erro ao ler a atividade")
	}
	total := 0
	for _, a := range conversas {
		total += a.Total
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Período: %s → %s (horário de Brasília) · %s · %s",
		mensagens.Hora(desde, time.Time{}), mensagens.Hora(ate, time.Time{}),
		contagem(len(conversas), "conversa", "conversas"), contagem(total, "mensagem", "mensagens"))
	if len(conversas) == 0 {
		b.WriteString("\nNenhuma mensagem no período.")
	}
	f := mensagens.Formato{ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes}
	for _, a := range conversas {
		tipo := "individual"
		if a.Chat.Grupo {
			tipo = "grupo"
		}
		if a.Chat.Arquivada {
			tipo += ", arquivada"
		}
		fmt.Fprintf(&b, "\n## %s (%s) · %s de %s", a.Chat.Nome, tipo,
			contagem(a.Total, "mensagem", "mensagens"), contagem(a.Pessoas, "pessoa", "pessoas"))
		if in.WithIDs {
			fmt.Fprintf(&b, " · chat_jid=%s", a.Chat.JID)
		}
		if omitidas := a.Total - len(a.Mensagens); omitidas > 0 && len(a.Mensagens) > 0 {
			fmt.Fprintf(&b, "\n(%s)", contagem(omitidas, "mensagem anterior omitida", "mensagens anteriores omitidas"))
		}
		for _, m := range a.Mensagens {
			b.WriteString("\n" + mensagens.Linha(m, f))
		}
	}
	return Texto(b.String()), nil
}

type argsFindMentions struct {
	Terms   []string `json:"terms" jsonschema:"Words or phrases to look for, e.g. [\"Zapizi\", \"Francisco\"]"`
	After   string   `json:"after,omitempty" jsonschema:"ISO-8601 start of the period (inclusive); default 7 days before before"`
	Before  string   `json:"before,omitempty" jsonschema:"ISO-8601 end of the period (exclusive); default now"`
	Kind    string   `json:"kind,omitempty" jsonschema:"group, direct (one-to-one) or all"`
	Limit   int      `json:"limit,omitempty" jsonschema:"Most recent hits shown; the total count is always reported"`
	WithIDs bool     `json:"with_ids,omitempty" jsonschema:"Show each message id (for get_message_context)"`
}

func findMentions(ctx context.Context, c *Chamada, in argsFindMentions) (*sdk.CallToolResult, error) {
	desde, ate, err := periodo(in.After, in.Before, 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	var termos []string
	for _, t := range in.Terms {
		if t = strings.TrimSpace(t); t != "" {
			termos = append(termos, t)
		}
	}
	r, err := c.Banco.Citacoes(ctx, termos, mensagens.FiltroCitacoes{
		Desde: desde, Ate: ate, Tipo: tipoDoKind(in.Kind), Limite: in.Limit,
	})
	if errors.Is(err, mensagens.ErrBuscaVazia) {
		return nil, errors.New("informe ao menos um termo com letras ou números")
	}
	if err != nil {
		return nil, errors.New("erro ao procurar as citações")
	}

	var b strings.Builder
	cotados := make([]string, len(termos))
	for i, t := range termos {
		cotados[i] = fmt.Sprintf("%q", t)
	}
	fmt.Fprintf(&b, "Citações de %s (palavra inteira, sem diferenciar caixa e acento): %s",
		strings.Join(cotados, ", "), contagem(r.Total, "mensagem", "mensagens"))
	if r.Total > len(r.Mensagens) {
		fmt.Fprintf(&b, ", mostrando as %s mais recentes", milhar(len(r.Mensagens)))
	}
	if len(termos) > 1 {
		partes := make([]string, len(termos))
		for i, t := range termos {
			partes[i] = fmt.Sprintf("%s %s", t, milhar(r.PorTermo[i]))
		}
		b.WriteString(" · por termo: " + strings.Join(partes, ", "))
	}
	b.WriteString("\n")
	b.WriteString(mensagens.Formatar(r.Mensagens, mensagens.Formato{
		ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes, Desde: desde, Ate: ate,
	}))
	return Texto(b.String()), nil
}

// periodo lê after/before (sem fuso, horário de Brasília); before padrão é
// agora e after padrão é padrao antes de before.
func periodo(after, before string, padrao time.Duration) (desde, ate time.Time, err error) {
	if ate, err = instante(before); err != nil {
		return time.Time{}, time.Time{}, errors.New("before inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	if ate.IsZero() {
		ate = time.Now()
	}
	if desde, err = instante(after); err != nil {
		return time.Time{}, time.Time{}, errors.New("after inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	if desde.IsZero() {
		desde = ate.Add(-padrao)
	}
	if !desde.Before(ate) {
		return time.Time{}, time.Time{}, errors.New("after precisa ser anterior a before")
	}
	return desde, ate, nil
}

func tipoDoKind(kind string) string {
	switch kind {
	case "group":
		return "grupo"
	case "direct":
		return "individual"
	}
	return ""
}

func digitos(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}
