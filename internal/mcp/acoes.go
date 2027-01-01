package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Ações: send_message, react_to_message, edit_message e delete_message, com
// os nomes e parâmetros do fork. Os erros não repetem argumentos nem texto:
// vão para o agente e para o log de ações.

// Limites do WhatsApp para o próprio remetente.
const (
	JanelaEdicao = 15 * time.Minute
	JanelaApagar = 48 * time.Hour
	reacaoPadrao = "✅"
)

func registrarAcoes(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsSendMessage]{
		Nome: "send_message",
		Descricao: "Send a WhatsApp text message to a person or group. For group chats use the JID. " +
			"Returns the message_id and chat_jid of the new message: keep them to edit, delete or react to it later.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(false), IdempotentHint: false, OpenWorldHint: verdade(true)},
		Rodar:     s.sendMessage,
	})
	adicionar(s, srv, Ferramenta[argsReact]{
		Nome: "react_to_message",
		Descricao: "React to a WhatsApp message with an emoji, e.g. to mark it as read or done. " +
			"Reacting again replaces the previous reaction; an empty reaction removes it.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(false), IdempotentHint: true, OpenWorldHint: verdade(true)},
		Padroes:   map[string]any{"reaction": reacaoPadrao},
		Rodar:     s.reactToMessage,
	})
	adicionar(s, srv, Ferramenta[argsEdit]{
		Nome: "edit_message",
		Descricao: "Replace the text of a message this account sent. WhatsApp only allows edits within " +
			"15 minutes of sending; after that, send a new message (and delete the old one if needed).",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(true), IdempotentHint: true, OpenWorldHint: verdade(true)},
		Rodar:     s.editMessage,
	})
	adicionar(s, srv, Ferramenta[argsDelete]{
		Nome: "delete_message",
		Descricao: "Delete for everyone a message this account sent (\"apagar para todos\"); the chat shows " +
			"\"this message was deleted\". WhatsApp allows it for about 2 days after sending. " +
			"Only this account's own messages can be deleted.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(true), IdempotentHint: true, OpenWorldHint: verdade(true)},
		Rodar:     s.deleteMessage,
	})
}

type argsSendMessage struct {
	Recipient string `json:"recipient" jsonschema:"Phone number with country code (no + or symbols) or a JID, e.g. 123456789@s.whatsapp.net or a group JID like 123456789@g.us"`
	Message   string `json:"message" jsonschema:"The message text to send"`
}

type argsReact struct {
	MessageID string `json:"message_id" jsonschema:"ID of the message (shown as [id …] by list_messages, or returned by send_message)"`
	Reaction  string `json:"reaction,omitempty" jsonschema:"A single emoji; an empty string removes this account's reaction"`
	ChatJID   string `json:"chat_jid,omitempty" jsonschema:"JID of the conversation; optional, found from the message_id when omitted"`
}

type argsEdit struct {
	MessageID string `json:"message_id" jsonschema:"ID of the sent message (returned by send_message or shown by list_messages)"`
	Message   string `json:"message" jsonschema:"The new full text"`
	ChatJID   string `json:"chat_jid,omitempty" jsonschema:"JID of the conversation; optional, found from the message_id when omitted"`
}

type argsDelete struct {
	MessageID string `json:"message_id" jsonschema:"ID of the sent message (returned by send_message or shown by list_messages)"`
	ChatJID   string `json:"chat_jid,omitempty" jsonschema:"JID of the conversation; optional, found from the message_id when omitted"`
}

var (
	errSemSessoes     = errors.New("envio indisponível neste servidor")
	errDestinatario   = errors.New("recipient inválido: use o telefone com DDI (só dígitos) ou um JID")
	errTextoVazio     = errors.New("message é obrigatório")
	errSemMessageID   = errors.New("message_id é obrigatório")
	errNaoEncontrada  = errors.New("mensagem não encontrada nesta conta")
	errChatInvalido   = errors.New("chat_jid inválido")
	errEditarAlheia   = errors.New("só dá para editar mensagem enviada por esta conta")
	errApagarAlheia   = errors.New("só dá para apagar para todos mensagem enviada por esta conta")
	errRemetenteVazio = errors.New("não sei quem mandou esta mensagem no grupo; não dá para reagir")
	errBloqueada      = errors.New("o dono da conta bloqueou esta conversa para agentes: as mensagens chegam, mas nenhum agente lê nem envia nela; só o dono desbloqueia, em Conversas, no painel")
	errDesconectada   = errors.New("a conta não está conectada ao WhatsApp agora; confira o painel e tente de novo")
)

// usar roda f com o cliente conectado da conta, traduzindo os erros de envio
// para textos sem argumentos.
func (s *Servico) usar(ctx context.Context, c *Chamada, acao string, f func(sessoes.Cliente) error) error {
	if s.o.Sessoes == nil {
		return errSemSessoes
	}
	err := s.o.Sessoes.Usar(c.Conta.ID, f)
	switch {
	case err == nil:
		return nil
	case sessoes.Erro463(err):
		s.o.Eventos.Sessao(ctx, c.Conta.ID, eventos.Limite463)
		return errors.New("o WhatsApp recusou com o erro 463 (limite de contatos novos); espere antes de enviar de novo")
	case errors.Is(err, sessoes.ErrNaoConectado):
		return errDesconectada
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return fmt.Errorf("o WhatsApp não respondeu a tempo ao %s", acao)
	case errFixo(err):
		return err
	}
	// O erro do whatsmeow pode trazer JID: só o tipo vai para o log do processo.
	s.o.Log.Warn("mcp: envio falhou", "conta", c.Conta.ID, "acao", acao, "tipo_erro", fmt.Sprintf("%T", err))
	return fmt.Errorf("o WhatsApp não completou o %s; tente de novo", acao)
}

// usarNoChat é usar para o que age numa conversa: recusa a bloqueada.
func (s *Servico) usarNoChat(ctx context.Context, c *Chamada, acao string, chat types.JID, f func(sessoes.Cliente) error) error {
	return s.usar(ctx, c, acao, func(cli sessoes.Cliente) error {
		if err := barrar(ctx, c, cli, chat); err != nil {
			return err
		}
		return f(cli)
	})
}

// barrar recusa a conversa bloqueada, dada pelo telefone ou pelo LID.
func barrar(ctx context.Context, c *Chamada, cli sessoes.Cliente, chat types.JID) error {
	jids := []types.JID{chat}
	switch chat.Server {
	case types.HiddenUserServer:
		if tel, ok := cli.Agenda().TelefoneDoLID(ctx, chat); ok {
			jids = append(jids, tel)
		}
	case types.DefaultUserServer:
		if lid, ok := cli.Agenda().LIDDoTelefone(ctx, chat); ok {
			jids = append(jids, lid)
		}
	}
	for _, j := range jids {
		if err := c.barrada(ctx, j.ToNonAD().String()); err != nil {
			return erroAcao{err}
		}
	}
	return nil
}

// barrarArquivo recusa mandar adiante a mídia de uma conversa bloqueada.
func barrarArquivo(ctx context.Context, c *Chamada, cli sessoes.Cliente, a *arquivos.Arquivo) error {
	if a.Chat() == "" {
		return nil
	}
	chat, err := types.ParseJID(a.Chat())
	if err != nil {
		return erroAcao{errChatInvalido}
	}
	return barrar(ctx, c, cli, chat)
}

// barrada recusa a conversa (ou o contato) que o dono bloqueou para agentes.
func (c *Chamada) barrada(ctx context.Context, jid string) error {
	sim, err := c.Banco.Bloqueada(ctx, jid)
	if err != nil {
		return errors.New("erro ao conferir se a conversa está bloqueada")
	}
	if sim {
		return errBloqueada
	}
	return nil
}

// contarEnvio leva às métricas o resultado da chamada ao WhatsApp (acao:
// texto, midia, reacao, edicao, apagar ou grupo). LID com telefone conhecido é
// classificado pela conversa do telefone, que é como o mensagens.db guarda.
func (s *Servico) contarEnvio(ctx context.Context, c *Chamada, cli sessoes.Cliente, acao string, chat types.JID, err error) {
	if s.o.Metricas == nil {
		return
	}
	if chat.Server == types.HiddenUserServer {
		if tel, ok := cli.Agenda().TelefoneDoLID(ctx, chat); ok {
			chat = tel
		}
	}
	s.o.Metricas.Envio(context.WithoutCancel(ctx), c.Conta.ID, acao, c.Banco, chat, err)
}

// errFixo diz se o erro já é um texto nosso, sem argumentos.
func errFixo(err error) bool {
	_, ok := errors.AsType[erroAcao](err)
	return ok
}

// erroAcao é uma recusa nossa dentro de usar (já sem argumentos).
type erroAcao struct{ error }

func (s *Servico) sendMessage(ctx context.Context, c *Chamada, in argsSendMessage) (*sdk.CallToolResult, error) {
	para, err := destinatario(in.Recipient)
	if err != nil {
		return nil, err
	}
	c.Chat = para.String()
	if strings.TrimSpace(in.Message) == "" {
		return nil, errTextoVazio
	}
	var enviada sessoes.Enviada
	var chat string
	var errGravar error
	err = s.usarNoChat(ctx, c, "envio", para, func(cli sessoes.Cliente) error {
		var err error
		enviada, err = cli.EnviarTexto(ctx, para, in.Message)
		s.contarEnvio(ctx, c, cli, "texto", para, err)
		if err != nil {
			return err
		}
		chat, errGravar = ingestao.GravarEnvio(context.WithoutCancel(ctx), c.Banco, cli.Agenda(), para, enviada, in.Message)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if errGravar != nil {
		s.o.Log.Error("mcp: gravar envio", "conta", c.Conta.ID, "erro", errGravar)
		chat = para.String()
	} else {
		s.o.Eventos.MensagemAoVivo(ctx, c.Conta.ID, mensagens.Mensagem{ChatJID: chat, ID: enviada.ID, Texto: in.Message})
	}
	c.Chat = chat
	txt := fmt.Sprintf("Mensagem enviada · message_id=%s · chat_jid=%s", enviada.ID, chat)
	if errGravar != nil {
		txt += " (não ficou gravada no histórico local)"
	}
	return Texto(txt), nil
}

// destinatario aceita telefone (com ou sem formatação) ou JID de pessoa, LID ou grupo.
func destinatario(s string) (types.JID, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "@") {
		j, err := types.ParseJID(s)
		if err != nil || j.User == "" {
			return types.JID{}, errDestinatario
		}
		switch j.Server {
		case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
			return j.ToNonAD(), nil
		}
		return types.JID{}, errDestinatario
	}
	tel, err := sessoes.NormalizarTelefone(s)
	if err != nil {
		return types.JID{}, errDestinatario
	}
	return types.NewJID(tel, types.DefaultUserServer), nil
}

// alvo acha a mensagem pelo ID e, se dado, pelo chat; sem chat_jid, o chat
// sai do banco (ambíguo pede o chat_jid).
func alvo(ctx context.Context, c *Chamada, id, chatJID string) (mensagens.Mensagem, types.JID, error) {
	id, chatJID = strings.TrimSpace(id), strings.TrimSpace(chatJID)
	if id == "" {
		return mensagens.Mensagem{}, types.JID{}, errSemMessageID
	}
	if chatJID == "" {
		chats, err := c.Banco.ChatsDaMensagem(ctx, id)
		if err != nil {
			return mensagens.Mensagem{}, types.JID{}, errors.New("erro ao procurar a mensagem")
		}
		switch len(chats) {
		case 0:
			return mensagens.Mensagem{}, types.JID{}, errNaoEncontrada
		case 1:
			chatJID = chats[0]
		default:
			return mensagens.Mensagem{}, types.JID{}, fmt.Errorf("o message_id existe em %d conversas; passe chat_jid", len(chats))
		}
	}
	c.Chat = chatJID
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return mensagens.Mensagem{}, types.JID{}, errChatInvalido
	}
	m, err := c.Banco.Mensagem(ctx, chatJID, id)
	if errors.Is(err, mensagens.ErrNaoEncontrado) {
		return mensagens.Mensagem{}, types.JID{}, errNaoEncontrada
	}
	if errors.Is(err, mensagens.ErrBloqueada) {
		return mensagens.Mensagem{}, types.JID{}, errBloqueada
	}
	if err != nil {
		return mensagens.Mensagem{}, types.JID{}, errors.New("erro ao ler a mensagem")
	}
	return m, chat, nil
}

func (s *Servico) reactToMessage(ctx context.Context, c *Chamada, in argsReact) (*sdk.CallToolResult, error) {
	m, chat, err := alvo(ctx, c, in.MessageID, in.ChatJID)
	if err != nil {
		return nil, err
	}
	if err := s.reagir(ctx, c, m, chat, in.Reaction); err != nil {
		return nil, err
	}
	if in.Reaction == "" {
		return Texto("Reação removida"), nil
	}
	return Texto("Reação " + in.Reaction + " enviada"), nil
}

// reagir manda a reação (ou a remove com "") à mensagem m do chat; o
// read_and_confirm (ticket 10) reaproveita.
func (s *Servico) reagir(ctx context.Context, c *Chamada, m mensagens.Mensagem, chat types.JID, reacao string) error {
	err := s.usarNoChat(ctx, c, "envio da reação", chat, func(cli sessoes.Cliente) error {
		remetente, err := remetenteDaChave(ctx, cli, m, chat)
		if err != nil {
			return erroAcao{err}
		}
		err = cli.Reagir(ctx, chat, remetente, m.ID, reacao)
		s.contarEnvio(ctx, c, cli, "reacao", chat, err)
		return err
	})
	if err == nil {
		s.mudanca(ctx, c, eventos.TipoReacao, m, func(md *registro.Mudanca) { md.Emoji = reacao })
	}
	return err
}

// mudanca registra no log de eventos o que um agente fez numa mensagem.
func (s *Servico) mudanca(ctx context.Context, c *Chamada, tipo eventos.Tipo, m mensagens.Mensagem, ajustar func(*registro.Mudanca)) {
	md := registro.Mudanca{Tipo: tipo, ChatJID: m.ChatJID, MessageID: m.ID, DeMim: true, ViaAPI: true, Em: time.Now()}
	if ajustar != nil {
		ajustar(&md)
	}
	s.o.Eventos.MudancaAoVivo(ctx, c.Conta.ID, md)
}

// remetenteDaChave é quem mandou a mensagem, como a chave da reação pede:
// vazio para a própria conta; num grupo endereçado por LID, o LID de quem
// mandou (o banco guarda pelo telefone quando o conhece).
func remetenteDaChave(ctx context.Context, cli sessoes.Cliente, m mensagens.Mensagem, chat types.JID) (types.JID, error) {
	if m.DeMim {
		return types.EmptyJID, nil
	}
	rem, err := types.ParseJID(m.Remetente)
	if m.Remetente == "" || err != nil {
		if chat.Server == types.GroupServer {
			return types.JID{}, errRemetenteVazio
		}
		// Conversa individual: quem mandou é a outra pessoa.
		return chat, nil
	}
	rem = rem.ToNonAD()
	if chat.Server != types.GroupServer || rem.Server == types.HiddenUserServer {
		return rem, nil
	}
	porLID, err := cli.GrupoPorLID(ctx, chat)
	if err != nil || !porLID {
		return rem, nil
	}
	if lid, ok := cli.Agenda().LIDDoTelefone(ctx, rem); ok {
		return lid, nil
	}
	return rem, nil
}

func (s *Servico) editMessage(ctx context.Context, c *Chamada, in argsEdit) (*sdk.CallToolResult, error) {
	m, chat, err := alvo(ctx, c, in.MessageID, in.ChatJID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Message) == "" {
		return nil, errTextoVazio
	}
	if !m.DeMim {
		return nil, errEditarAlheia
	}
	if idade := time.Since(m.Em); idade > JanelaEdicao {
		return nil, fmt.Errorf("o WhatsApp só permite editar nos primeiros 15 minutos (enviada há %s)", idadeLegivel(idade))
	}
	if err := s.usarNoChat(ctx, c, "envio da edição", chat, func(cli sessoes.Cliente) error {
		err := cli.Editar(ctx, chat, m.ID, in.Message)
		s.contarEnvio(ctx, c, cli, "edicao", chat, err)
		return err
	}); err != nil {
		return nil, err
	}
	s.mudanca(ctx, c, eventos.TipoEdicao, m, func(md *registro.Mudanca) { md.Texto = in.Message })
	if err := c.Banco.AtualizarTexto(context.WithoutCancel(ctx), m.ChatJID, m.ID, in.Message); err != nil {
		s.o.Log.Error("mcp: gravar edição", "conta", c.Conta.ID, "erro", err)
		return Texto("Mensagem editada (o histórico local não foi atualizado)"), nil
	}
	return Texto("Mensagem editada"), nil
}

func (s *Servico) deleteMessage(ctx context.Context, c *Chamada, in argsDelete) (*sdk.CallToolResult, error) {
	m, chat, err := alvo(ctx, c, in.MessageID, in.ChatJID)
	if err != nil {
		return nil, err
	}
	if !m.DeMim {
		return nil, errApagarAlheia
	}
	if idade := time.Since(m.Em); idade > JanelaApagar {
		return nil, fmt.Errorf("o WhatsApp só permite apagar para todos por cerca de 2 dias (enviada há %s)", idadeLegivel(idade))
	}
	if err := s.usarNoChat(ctx, c, "pedido para apagar", chat, func(cli sessoes.Cliente) error {
		err := cli.Apagar(ctx, chat, m.ID)
		s.contarEnvio(ctx, c, cli, "apagar", chat, err)
		return err
	}); err != nil {
		return nil, err
	}
	s.mudanca(ctx, c, eventos.TipoApagada, m, nil)
	if err := c.Banco.ApagarMensagem(context.WithoutCancel(ctx), m.ChatJID, m.ID); err != nil {
		s.o.Log.Error("mcp: gravar apagada", "conta", c.Conta.ID, "erro", err)
		return Texto("Mensagem apagada para todos (o histórico local não foi atualizado)"), nil
	}
	return Texto("Mensagem apagada para todos"), nil
}

// idadeLegivel: "20 min", "3 h", "4 dias".
func idadeLegivel(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d dias", int(d.Hours()/24))
}
