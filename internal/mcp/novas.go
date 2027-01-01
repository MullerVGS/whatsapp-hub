package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
)

// get_new_messages: o que chegou desde a última chamada do mesmo cliente
// OAuth, lido do log de eventos. A posição fica no servidor, por cliente e
// filtro (chat_jid + kind), para que uma chamada filtrada não engula as
// mensagens de outra conversa.

const (
	// janelaPrimeira é o que a primeira chamada de um cliente devolve.
	janelaPrimeira = 24 * time.Hour
	// maxNovas é o máximo de mensagens numa resposta; o resto fica para a próxima.
	maxNovas = 500
)

func registrarNovas(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsNovas]{
		Nome: "get_new_messages",
		Descricao: "Get the WhatsApp messages that arrived since this client's previous call, grouped by chat in " +
			"chronological order, under a header with the period in Brasília time. The server keeps the position " +
			"per OAuth client and filter, so a routine can start from scratch; the first call returns the last 24 hours. " +
			"A voice note read before its transcription was ready comes back once with the text. " +
			"since re-reads from a time without moving the position. Messages sent by agents through this server " +
			"and status updates are left out. Long messages are cut at 500 characters.",
		Anotacoes: Leitura(),
		Padroes:   map[string]any{"kind": "all", "with_ids": false},
		Opcoes:    map[string][]any{"kind": {"all", "group", "direct"}},
		Rodar:     s.getNewMessages,
	})
}

type argsNovas struct {
	ChatJID string `json:"chat_jid,omitempty" jsonschema:"Only messages from this chat (JID from list_chats); keeps its own position"`
	Kind    string `json:"kind,omitempty" jsonschema:"group, direct (one-to-one) or all"`
	Since   string `json:"since,omitempty" jsonschema:"Re-read messages from this time, ISO-8601 (without an offset it is Brasília time); the saved position does not move"`
	WithIDs bool   `json:"with_ids,omitempty" jsonschema:"Show each message id, needed to react, edit, delete or read in full"`
}

func (s *Servico) getNewMessages(ctx context.Context, c *Chamada, in argsNovas) (*sdk.CallToolResult, error) {
	c.Chat = strings.TrimSpace(in.ChatJID)
	desde, err := instante(in.Since)
	if err != nil {
		return nil, errors.New("since inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	if c.Chat != "" {
		if err := c.barrada(ctx, c.Chat); err != nil {
			return nil, err
		}
	}
	agora := time.Now()
	f := registro.Filtro{
		Tipos: []eventos.Tipo{eventos.TipoMensagem, eventos.TipoTranscricao}, SemViaAPI: true, SemBloqueadas: true, Limite: maxNovas + 1,
	}
	if c.Chat != "" {
		f.Chats = []string{c.Chat}
	} else {
		f.SemStatus = true
	}
	switch in.Kind {
	case "group":
		f.Conversas = "grupo"
	case "direct":
		f.Conversas = "individual"
	}

	conta := c.Conta.ID
	log := s.o.Eventos
	chave := "get_new_messages|" + c.ClienteID + "|" + c.Chat + "|" + in.Kind
	var depois int64
	periodo := desde
	relendo := !desde.IsZero()
	if !relendo {
		pos, ok, err := log.Posicao(ctx, conta, chave)
		if err != nil {
			return nil, errors.New("erro ao ler a posição guardada")
		}
		if ok {
			depois, periodo = pos.Cursor, pos.Em
		} else {
			periodo = agora.Add(-janelaPrimeira)
			f.Desde = periodo
		}
	} else {
		f.Desde = desde
	}
	// O teto fixa o que esta chamada viu: o que chegar durante a leitura fica
	// para a próxima.
	ultimo, err := log.Ultimo(ctx, conta)
	if err != nil {
		return nil, errors.New("erro ao ler o log de eventos")
	}
	f.Ate = ultimo

	evs, err := log.Depois(ctx, conta, depois, f)
	if err != nil {
		return nil, errors.New("erro ao ler o log de eventos")
	}
	cheio := len(evs) > maxNovas
	if cheio {
		evs = evs[:maxNovas]
	}
	msgs, err := mensagensDosEventos(ctx, c.Banco, evs)
	if err != nil {
		return nil, errors.New("erro ao ler as mensagens")
	}

	if !relendo {
		nova := ultimo
		if cheio {
			nova = evs[len(evs)-1].Cabecalho().Cursor
		}
		if err := log.GuardarPosicao(context.WithoutCancel(ctx), conta, chave, nova); err != nil {
			s.o.Log.Error("mcp: guardar posição", "conta", conta, "erro", err)
			return nil, errors.New("erro ao guardar a posição")
		}
	}

	if len(msgs) == 0 && !cheio {
		if relendo {
			return Texto(fmt.Sprintf("Nenhuma mensagem desde %s (horário de Brasília).", mensagens.Hora(desde, agora))), nil
		}
		return Texto("Nenhuma mensagem nova."), nil
	}
	texto := mensagens.Formatar(msgs, mensagens.Formato{
		ComIDs: in.WithIDs, Cortar: mensagens.CorteAgentes, Desde: periodo, Ate: agora, Agora: agora,
	})
	if cheio {
		if relendo {
			ult := msgs[len(msgs)-1].Em.Add(time.Second).In(mensagens.Brasilia)
			texto += "\nHá mais mensagens: chame de novo com since=" + ult.Format(time.RFC3339)
		} else {
			texto += "\nHá mais mensagens novas: chame get_new_messages de novo."
		}
	}
	return Texto(texto), nil
}

// conversaDoEvento é a mensagem a que o evento leva: a que chegou ou o áudio
// que ganhou transcrição.
func conversaDoEvento(ev eventos.Evento) (eventos.Conversa, bool) {
	switch e := ev.(type) {
	case *eventos.Mensagem:
		return e.Conversa, true
	case *eventos.Transcricao:
		return e.Conversa, true
	}
	return eventos.Conversa{}, false
}

// mensagensDosEventos lê do banco as mensagens dos eventos, no estado de
// agora (editadas com o texto novo; apagadas ficam de fora), sem repetir e
// em ordem cronológica.
func mensagensDosEventos(ctx context.Context, b *mensagens.Banco, evs []eventos.Evento) ([]mensagens.Mensagem, error) {
	vistas := map[string]bool{}
	var msgs []mensagens.Mensagem
	for _, ev := range evs {
		e, ok := conversaDoEvento(ev)
		if !ok {
			continue
		}
		k := e.ChatJID + "\x00" + e.MessageID
		if vistas[k] {
			continue
		}
		vistas[k] = true
		m, err := b.Mensagem(ctx, e.ChatJID, e.MessageID)
		if errors.Is(err, mensagens.ErrNaoEncontrado) || errors.Is(err, mensagens.ErrBloqueada) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.ViaAPI {
			continue
		}
		msgs = append(msgs, m)
	}
	slices.SortStableFunc(msgs, func(a, b mensagens.Mensagem) int { return a.Em.Compare(b.Em) })
	return msgs, nil
}
