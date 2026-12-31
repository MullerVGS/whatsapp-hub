package registro

import (
	"context"
	"errors"
	"time"

	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// As fontes do log: mensagens gravadas, mudanças em mensagens e a sessão.
// Nenhuma devolve erro a quem chamou (ingestão e tools seguem); a falha vai
// para o log do processo, sem conteúdo.

// Mudanca é uma reação, edição ou apagada de uma mensagem.
type Mudanca struct {
	// Tipo: eventos.TipoReacao, TipoEdicao ou TipoApagada.
	Tipo    eventos.Tipo
	ChatJID string
	// MessageID é a mensagem afetada.
	MessageID string
	// Autor é o JID (sem dispositivo) de quem agiu; NomeAutor, o nome com
	// que apareceu (agenda ou PushName). Vazios quando DeMim.
	Autor, NomeAutor string
	DeMim            bool
	// ViaAPI: feita por um agente pelo hub.
	ViaAPI bool
	Em     time.Time
	// Emoji da reação ("" = removida).
	Emoji string
	// Texto novo da edição.
	Texto string
}

// MensagemAoVivo registra uma mensagem já gravada no mensagens.db (recebida,
// enviada pelo celular ou, com ViaAPI, pelo hub). Nomes e via_api saem do
// banco; texto e mídia, de m, porque em conta cifrada o banco não os devolve.
func (l *Log) MensagemAoVivo(ctx context.Context, contaID string, m mensagens.Mensagem) {
	b, err := l.bancos.Da(contaID)
	if err == nil {
		texto, md := m.Texto, m.Midia
		if m, err = b.Envelope(ctx, m.ChatJID, m.ID); err == nil {
			m.Texto, m.Midia = texto, md
		}
	}
	if err != nil {
		l.log.Warn("log de eventos: ler mensagem", "conta", contaID, "erro", err)
		return
	}
	texto, cortado := eventos.Cortar(m.Texto)
	l.gravarSemErro(ctx, contaID, &eventos.Mensagem{
		Conversa: conversaDe(m), Texto: texto, Cortado: cortado, Midia: midia(m.Midia),
	})
}

func conversaDe(m mensagens.Mensagem) eventos.Conversa {
	return eventos.Conversa{
		ChatJID: m.ChatJID, ChatNome: m.ChatNome, Grupo: m.ChatGrupo, MessageID: m.ID,
		Remetente: m.RemetenteNome, DeMim: m.DeMim, ViaAPI: m.ViaAPI, Horario: horario(m.Em),
	}
}

// TranscricaoPronta registra o texto de um áudio, já gravado no banco.
func (l *Log) TranscricaoPronta(ctx context.Context, contaID, chatJID, id, texto string) {
	b, err := l.bancos.Da(contaID)
	var m mensagens.Mensagem
	if err == nil {
		m, err = b.Envelope(ctx, chatJID, id)
	}
	if errors.Is(err, mensagens.ErrNaoEncontrado) || (err == nil && m.Transcricao == nil) {
		return // apagada logo depois de transcrita
	}
	if err != nil {
		l.log.Warn("log de eventos: ler transcrição", "conta", contaID, "erro", err)
		return
	}
	texto, cortado := eventos.Cortar(texto)
	l.gravarSemErro(ctx, contaID, &eventos.Transcricao{Conversa: conversaDe(m), Texto: texto, Cortado: cortado})
}

// MudancaAoVivo registra uma reação, edição ou apagada.
func (l *Log) MudancaAoVivo(ctx context.Context, contaID string, md Mudanca) {
	b, err := l.bancos.Da(contaID)
	if err != nil {
		l.log.Warn("log de eventos: abrir banco", "conta", contaID, "erro", err)
		return
	}
	conv := eventos.Conversa{
		ChatJID: md.ChatJID, ChatNome: mensagens.NumeroLegivel(md.ChatJID), Grupo: mensagens.EhGrupo(md.ChatJID),
		MessageID: md.MessageID, Remetente: nomeAutor(ctx, b, md), DeMim: md.DeMim, ViaAPI: md.ViaAPI,
		Horario: horario(md.Em),
	}
	if ch, err := b.Chat(ctx, md.ChatJID); err == nil {
		conv.ChatNome = ch.Nome
	} else if !errors.Is(err, mensagens.ErrNaoEncontrado) {
		l.log.Warn("log de eventos: ler chat", "conta", contaID, "erro", err)
	}
	var ev eventos.Evento
	switch md.Tipo {
	case eventos.TipoReacao:
		ev = &eventos.Reacao{Conversa: conv, Emoji: md.Emoji}
	case eventos.TipoEdicao:
		texto, cortado := eventos.Cortar(md.Texto)
		ev = &eventos.Edicao{Conversa: conv, Texto: texto, Cortado: cortado}
	case eventos.TipoApagada:
		ev = &eventos.Apagada{Conversa: conv}
	default:
		l.log.Warn("log de eventos: mudança de tipo desconhecido", "conta", contaID, "tipo", string(md.Tipo))
		return
	}
	l.gravarSemErro(ctx, contaID, ev)
}

// nomeAutor segue a regra do formato único: "Eu" para a conta; senão o nome
// do chat individual da pessoa, o nome com que apareceu e, por último, o número.
func nomeAutor(ctx context.Context, b *mensagens.Banco, md Mudanca) string {
	if md.DeMim {
		return "Eu"
	}
	autor := md.Autor
	if autor == "" && !mensagens.EhGrupo(md.ChatJID) {
		autor = md.ChatJID
	}
	if autor != "" {
		if ch, err := b.Chat(ctx, autor); err == nil && ch.Nome != mensagens.NumeroLegivel(autor) {
			return ch.Nome
		}
	}
	if md.NomeAutor != "" {
		return md.NomeAutor
	}
	if autor != "" {
		return mensagens.NumeroLegivel(autor)
	}
	return ""
}

// Sessao registra uma mudança de sessão. Conectado e desconectado repetidos
// em seguida entram uma vez só; ban e 463 entram sempre.
func (l *Log) Sessao(ctx context.Context, contaID string, estado eventos.EstadoSessao) {
	l.mu.Lock()
	repetido := l.estado[contaID] == estado && (estado == eventos.Conectado || estado == eventos.Desconectado)
	l.estado[contaID] = estado
	l.mu.Unlock()
	if repetido {
		return
	}
	l.gravarSemErro(ctx, contaID, &eventos.Sessao{Estado: estado, Horario: horario(l.agora())})
}

// Ligar passa a registrar a sessão das contas do gerente (conectou, caiu,
// ban temporário); chame antes de g.Iniciar. O 463 vem das tools de envio.
func (l *Log) Ligar(g *sessoes.Gerente) {
	g.Ouvir(func(contaID string, _ sessoes.Agenda, evt any) {
		var estado eventos.EstadoSessao
		switch evt.(type) {
		case *events.Connected:
			estado = eventos.Conectado
		case *events.Disconnected, *events.LoggedOut, *events.StreamReplaced:
			estado = eventos.Desconectado
		case *events.TemporaryBan:
			estado = eventos.BanTemporario
		default:
			return
		}
		l.Sessao(context.Background(), contaID, estado)
	})
}

func (l *Log) gravarSemErro(ctx context.Context, contaID string, ev eventos.Evento) {
	// O evento já aconteceu: grava mesmo que quem chamou desista.
	if _, err := l.Gravar(context.WithoutCancel(ctx), contaID, ev); err != nil {
		l.log.Warn("log de eventos: gravar", "conta", contaID, "tipo", string(ev.Cabecalho().Tipo), "erro", err)
	}
}

// horario é o instante em segundos, no fuso de Brasília (-03:00 no JSON).
func horario(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Truncate(time.Second).In(mensagens.Brasilia)
}

func midia(m *mensagens.Midia) *eventos.Midia {
	if m == nil {
		return nil
	}
	tipos := map[string]string{"image": "imagem", "video": "video", "audio": "audio", "document": "documento", "sticker": "figurinha"}
	t, ok := tipos[m.Tipo]
	if !ok {
		t = m.Tipo
	}
	return &eventos.Midia{Tipo: t, Nome: m.Arquivo, Mime: m.Mimetype, Tamanho: int64(m.Tamanho)}
}
