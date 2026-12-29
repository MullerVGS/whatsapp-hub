// Package ingestao transforma os eventos do whatsmeow de cada conta em linhas
// do mensagens.db dela: mensagem ao vivo e do histórico, arquivamento e a
// reconciliação de LID (na conexão e periodicamente).
//
// Porta do bridge do fork (main.go e identidade.go). Os logs nunca levam
// conteúdo, número ou nome: só a conta, o tipo do evento e contagens.
package ingestao

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// ReconciliarACada é o intervalo padrão da reconciliação de LID: o mapa
// LID→telefone continua chegando com o uso.
const ReconciliarACada = 30 * time.Minute

// Registro recebe da ingestão o que vira evento no log (registro.Log). É
// chamado de forma síncrona, depois de o banco estar atualizado. O histórico
// (HistorySync) não passa por aqui.
type Registro interface {
	// MensagemAoVivo: mensagem recebida ou enviada pelo celular, já gravada.
	MensagemAoVivo(ctx context.Context, contaID string, m mensagens.Mensagem)
	// MudancaAoVivo: reação, edição (texto já trocado no banco) ou apagada
	// para todos (linha já removida).
	MudancaAoVivo(ctx context.Context, contaID string, md registro.Mudanca)
}

// Transcricao põe na fila os áudios a transcrever (transcricao.Servico).
type Transcricao interface {
	AoVivo(ctx context.Context, contaID string, b *mensagens.Banco, m mensagens.Mensagem)
}

// Ingestor grava os eventos das contas nos bancos delas.
type Ingestor struct {
	// Registro, se não nil, recebe as mensagens ao vivo gravadas. Defina antes de Ligar.
	Registro Registro
	// Transcricao, se não nil, recebe as mensagens ao vivo já no log de
	// eventos. Defina antes de Ligar.
	Transcricao Transcricao

	bancos *mensagens.Bancos
	log    *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	agendas  map[string]sessoes.Agenda
	travas   map[string]*sync.Mutex // uma reconciliação por conta de cada vez
	encerrou bool
}

// Novo cria o ingestor sobre os bancos das contas.
func Novo(bancos *mensagens.Bancos, log *slog.Logger) *Ingestor {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Ingestor{
		bancos: bancos, log: log, ctx: ctx, cancel: cancel,
		agendas: map[string]sessoes.Agenda{}, travas: map[string]*sync.Mutex{},
	}
}

// Ligar passa a receber os eventos do gerente; chame antes de g.Iniciar.
func (i *Ingestor) Ligar(g *sessoes.Gerente) { g.Ouvir(i.Tratar) }

// Parar encerra as reconciliações em andamento e espera por elas.
func (i *Ingestor) Parar() {
	i.mu.Lock()
	i.encerrou = true
	i.mu.Unlock()
	i.cancel()
	i.wg.Wait()
}

// Rodar reconcilia todas as contas conhecidas a cada intervalo, até ctx acabar.
func (i *Ingestor) Rodar(ctx context.Context, cada time.Duration) {
	t := time.NewTicker(cada)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-i.ctx.Done():
			return
		case <-t.C:
		}
		i.mu.Lock()
		ids := make([]string, 0, len(i.agendas))
		for id := range i.agendas {
			ids = append(ids, id)
		}
		i.mu.Unlock()
		for _, id := range ids {
			if err := i.Reconciliar(ctx, id); err != nil {
				i.log.Warn("reconciliar LID", "conta", id, "erro", err)
			}
		}
	}
}

// Tratar recebe um evento da conta (é o Ouvinte ligado ao Gerente).
func (i *Ingestor) Tratar(contaID string, ag sessoes.Agenda, evt any) {
	i.mu.Lock()
	i.agendas[contaID] = ag
	i.mu.Unlock()

	ctx := i.ctx
	var err error
	switch v := evt.(type) {
	case *events.Connected:
		// Na partida e a cada reconexão: o que chegou antes do mapa é consertado.
		i.reconciliarEmSegundoPlano(contaID)
		return
	case *events.Message:
		err = i.comBanco(contaID, func(b *mensagens.Banco) error { return i.aoVivo(ctx, contaID, b, ag, v) })
	case *events.HistorySync:
		err = i.comBanco(contaID, func(b *mensagens.Banco) error { return i.historico(ctx, contaID, b, ag, v) })
	case *events.Archive:
		err = i.comBanco(contaID, func(b *mensagens.Banco) error {
			return b.DefinirArquivada(ctx, telefone(ctx, ag, v.JID).String(), v.Action.GetArchived())
		})
	default:
		return
	}
	if err != nil {
		i.log.Warn("ingestão", "conta", contaID, "evento", fmt.Sprintf("%T", evt), "erro", err)
	}
}

func (i *Ingestor) comBanco(contaID string, f func(*mensagens.Banco) error) error {
	b, err := i.bancos.Da(contaID)
	if err != nil {
		return err
	}
	return f(b)
}

func (i *Ingestor) reconciliarEmSegundoPlano(contaID string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.encerrou {
		return
	}
	i.wg.Add(1)
	go func() {
		defer i.wg.Done()
		if err := i.Reconciliar(i.ctx, contaID); err != nil && i.ctx.Err() == nil {
			i.log.Warn("reconciliar LID", "conta", contaID, "erro", err)
		}
	}()
}

// Reconciliar conserta o que a conta gravou antes de conhecer o mapa
// LID→telefone e os nomes da agenda (ver mensagens.Banco.Reconciliar). Sem
// cliente conhecido da conta, não faz nada.
func (i *Ingestor) Reconciliar(ctx context.Context, contaID string) error {
	i.mu.Lock()
	ag := i.agendas[contaID]
	trava := i.travas[contaID]
	if trava == nil {
		trava = &sync.Mutex{}
		i.travas[contaID] = trava
	}
	i.mu.Unlock()
	if ag == nil {
		return nil
	}
	trava.Lock()
	defer trava.Unlock()

	mapa, err := ag.MapaLID(ctx)
	if err != nil {
		return fmt.Errorf("ler mapa LID: %w", err)
	}
	contatos, err := ag.Contatos(ctx)
	if err != nil {
		return fmt.Errorf("ler contatos: %w", err)
	}
	nomes := map[string]string{}
	// Primeiro os contatos pelo telefone; o LID só completa o que faltar.
	for jid, c := range contatos {
		if jid.Server != types.HiddenUserServer {
			if n := melhorNome(c, true); n != "" {
				nomes[jid.ToNonAD().String()] = n
			}
		}
	}
	for jid, c := range contatos {
		if jid.Server != types.HiddenUserServer {
			continue
		}
		n := melhorNome(c, true)
		if n == "" {
			continue
		}
		nomes[jid.ToNonAD().String()] = n
		if pn, ok := mapa[jid.User]; ok {
			k := types.NewJID(pn, types.DefaultUserServer).String()
			if nomes[k] == "" {
				nomes[k] = n
			}
		}
	}

	b, err := i.bancos.Da(contaID)
	if err != nil {
		return err
	}
	inicio := time.Now()
	res, err := b.Reconciliar(ctx, mapa, nomes)
	if err != nil {
		return err
	}
	if res.ChatsMovidos+res.Remetentes+res.Renomeados > 0 {
		i.log.Info("LID reconciliado", "conta", contaID, "chats_movidos", res.ChatsMovidos,
			"remetentes", res.Remetentes, "renomeados", res.Renomeados, "ms", time.Since(inicio).Milliseconds())
	}
	return nil
}

// aoVivo grava uma mensagem que acabou de chegar (ou que o dono mandou do celular).
func (i *Ingestor) aoVivo(ctx context.Context, contaID string, b *mensagens.Banco, ag sessoes.Agenda, v *events.Message) error {
	info := v.Info
	// Mensagens podem chegar endereçadas por LID; grava pelo telefone quando se sabe.
	remetente := preferirTelefone(ctx, ag, info.Sender, info.SenderAlt)
	if info.IsFromMe {
		if p := ag.Proprio(); !p.IsEmpty() {
			remetente = p
		}
	}
	chat := info.Chat
	if chat.Server == types.HiddenUserServer {
		switch {
		case info.IsFromMe:
			chat = preferirTelefone(ctx, ag, chat, info.RecipientAlt)
		case chat.ToNonAD() == info.Sender.ToNonAD():
			chat = remetente
		default:
			chat = telefone(ctx, ag, chat)
		}
	}
	chat = chat.ToNonAD()

	push := ""
	if !info.IsFromMe {
		push = info.PushName
	}
	pushChat := ""
	if chat.Server != types.GroupServer {
		pushChat = push
	}
	nome, err := nomeDoChat(ctx, b, ag, chat, "", pushChat, info.Chat)
	if err != nil {
		return err
	}
	if err := b.GravarChat(ctx, chat.String(), nome, info.Timestamp); err != nil {
		return err
	}
	texto, midia := extrair(v.Message)
	if texto == "" && midia == nil {
		return i.mudanca(ctx, contaID, b, ag, v, chat, remetente, push)
	}
	m := mensagens.Mensagem{
		ID: info.ID, ChatJID: chat.String(), Remetente: remetente.String(),
		Texto: texto, Em: info.Timestamp, DeMim: info.IsFromMe, Midia: midia,
	}
	if !info.IsFromMe {
		m.NomeEnviado = nomeContato(ctx, ag, push, remetente, info.Sender)
	}
	if err := b.GravarMensagem(ctx, m); err != nil {
		return err
	}
	if i.Registro != nil {
		i.Registro.MensagemAoVivo(ctx, contaID, m)
	}
	if i.Transcricao != nil {
		i.Transcricao.AoVivo(ctx, contaID, b, m)
	}
	return nil
}

// mudanca trata reação, edição e apagada para todos que chegam ao vivo: a
// edição troca o texto e a apagada remove a linha, como as ações do hub; as
// três vão para o log de eventos. Mensagem afetada que o banco não tem só
// vira evento.
func (i *Ingestor) mudanca(ctx context.Context, contaID string, b *mensagens.Banco, ag sessoes.Agenda, v *events.Message, chat, remetente types.JID, push string) error {
	md := registro.Mudanca{ChatJID: chat.String(), DeMim: v.Info.IsFromMe, Em: v.Info.Timestamp}
	if !md.DeMim {
		md.Autor = remetente.String()
		md.NomeAutor = nomeContato(ctx, ag, push, remetente, v.Info.Sender)
	}
	msg := desembrulhar(v.Message)
	pm := msg.GetProtocolMessage()
	switch {
	case msg.GetReactionMessage() != nil:
		r := msg.GetReactionMessage()
		md.Tipo, md.MessageID, md.Emoji = eventos.TipoReacao, r.GetKey().GetID(), r.GetText()
	case pm != nil && pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT:
		md.Tipo, md.MessageID = eventos.TipoEdicao, pm.GetKey().GetID()
		md.Texto, _ = extrair(pm.GetEditedMessage())
		if md.MessageID == "" || md.Texto == "" {
			return nil
		}
		if err := b.AtualizarTexto(ctx, md.ChatJID, md.MessageID, md.Texto); err != nil && !errors.Is(err, mensagens.ErrNaoEncontrado) {
			return err
		}
	case pm != nil && pm.GetType() == waE2E.ProtocolMessage_REVOKE:
		md.Tipo, md.MessageID = eventos.TipoApagada, pm.GetKey().GetID()
		if md.MessageID == "" {
			return nil
		}
		if err := b.ApagarMensagem(ctx, md.ChatJID, md.MessageID); err != nil && !errors.Is(err, mensagens.ErrNaoEncontrado) {
			return err
		}
	default:
		return nil
	}
	if md.MessageID != "" && i.Registro != nil {
		i.Registro.MudancaAoVivo(ctx, contaID, md)
	}
	return nil
}

// historico grava um lote do HistorySync, uma transação por conversa. Chats
// sem mensagem também ficam (aparecem vazios nas listas).
func (i *Ingestor) historico(ctx context.Context, contaID string, b *mensagens.Banco, ag sessoes.Agenda, v *events.HistorySync) error {
	gravadas, falhas := 0, 0
	for _, conv := range v.Data.GetConversations() {
		orig, err := types.ParseJID(conv.GetID())
		if conv.GetID() == "" || err != nil {
			falhas++
			continue
		}
		var alt types.JID
		if pn := conv.GetPnJID(); pn != "" {
			alt, _ = types.ParseJID(pn)
		}
		chat := preferirTelefone(ctx, ag, orig, alt).ToNonAD()

		err = b.EmTransacao(ctx, func(tx *mensagens.Banco) error {
			nomeConversa := ""
			if chat.Server == types.GroupServer {
				nomeConversa = conv.GetDisplayName()
				if nomeConversa == "" {
					nomeConversa = conv.GetName()
				}
			}
			nome, err := nomeDoChat(ctx, tx, ag, chat, nomeConversa, "", orig)
			if err != nil {
				return err
			}
			ultima := time.Time{}
			for _, hm := range conv.GetMessages() {
				if ts := hm.GetMessage().GetMessageTimestamp(); ts != 0 {
					if t := time.Unix(int64(ts), 0); t.After(ultima) {
						ultima = t
					}
				}
			}
			if ultima.IsZero() {
				if ts := max(conv.GetConversationTimestamp(), conv.GetLastMsgTimestamp()); ts != 0 {
					ultima = time.Unix(int64(ts), 0)
				}
			}
			if err := tx.GravarChat(ctx, chat.String(), nome, ultima); err != nil {
				return err
			}
			if conv.Archived != nil {
				if err := tx.DefinirArquivada(ctx, chat.String(), conv.GetArchived()); err != nil {
					return err
				}
			}
			for _, hm := range conv.GetMessages() {
				wm := hm.GetMessage()
				ts := wm.GetMessageTimestamp()
				id := wm.GetKey().GetID()
				if wm == nil || ts == 0 || id == "" {
					continue
				}
				texto, midia := extrair(wm.GetMessage())
				if texto == "" && midia == nil {
					continue
				}
				m := mensagens.Mensagem{
					ID: id, ChatJID: chat.String(), Texto: texto,
					Em: time.Unix(int64(ts), 0), DeMim: wm.GetKey().GetFromMe(), Midia: midia,
				}
				if m.DeMim {
					if p := ag.Proprio(); !p.IsEmpty() {
						m.Remetente = p.String()
					}
				} else {
					// Em grupo, o participante vem na chave ou, no histórico, no Participant da mensagem.
					participante := wm.GetKey().GetParticipant()
					if participante == "" {
						participante = wm.GetParticipant()
					}
					rem := chat
					if pj, err := types.ParseJID(participante); participante != "" && err == nil {
						rem = telefone(ctx, ag, pj)
					}
					m.Remetente = rem.String()
					m.NomeEnviado = nomeContato(ctx, ag, wm.GetPushName(), rem)
				}
				if err := tx.GravarMensagem(ctx, m); err != nil {
					return err
				}
				gravadas++
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	i.log.Info("histórico gravado", "conta", contaID, "conversas", len(v.Data.GetConversations()),
		"mensagens", gravadas, "ignoradas", falhas)
	return nil
}

// telefone devolve o JID pelo telefone quando o WhatsApp entregou um LID e o
// mapa já o conhece; senão o próprio JID, sem dispositivo.
func telefone(ctx context.Context, ag sessoes.Agenda, jid types.JID) types.JID {
	jid = jid.ToNonAD()
	if jid.Server != types.HiddenUserServer {
		return jid
	}
	if pn, ok := ag.TelefoneDoLID(ctx, jid); ok {
		return pn.ToNonAD()
	}
	return jid
}

// preferirTelefone escolhe o lado telefone entre um JID e seu alternativo
// (SenderAlt, RecipientAlt, PnJID do histórico) e, sem alternativo útil,
// consulta o mapa.
func preferirTelefone(ctx context.Context, ag sessoes.Agenda, jid, alt types.JID) types.JID {
	if jid.Server == types.HiddenUserServer && alt.Server == types.DefaultUserServer {
		return alt.ToNonAD()
	}
	return telefone(ctx, ag, jid)
}

// nomeDoChat decide o nome a gravar: o guardado, se já é um nome de verdade;
// num grupo, o da conversa do histórico ou o que o WhatsApp informa; num chat
// individual, o da agenda (por qualquer dos JIDs) ou o PushName. "" mantém o
// que houver.
func nomeDoChat(ctx context.Context, b *mensagens.Banco, ag sessoes.Agenda, chat types.JID, nomeConversa, push string, alts ...types.JID) (string, error) {
	atual, err := b.NomeDoChat(ctx, chat.String())
	if err != nil {
		return "", err
	}
	if !mensagens.NomeProvisorio(atual) {
		return atual, nil
	}
	switch chat.Server {
	case types.GroupServer:
		if nomeConversa != "" {
			return nomeConversa, nil
		}
		return ag.NomeGrupo(ctx, chat), nil
	case types.DefaultUserServer, types.HiddenUserServer:
		return nomeContato(ctx, ag, push, append([]types.JID{chat}, alts...)...), nil
	}
	return "", nil
}

// nomeContato escolhe o melhor nome de um contato: o da agenda, o comercial e,
// por último, o PushName (do store ou o que veio na mensagem).
func nomeContato(ctx context.Context, ag sessoes.Agenda, push string, jids ...types.JID) string {
	storePush := ""
	for _, jid := range jids {
		if jid.IsEmpty() || jid.Server == types.GroupServer {
			continue
		}
		c, ok := ag.Contato(ctx, jid)
		if !ok {
			continue
		}
		if n := melhorNome(c, false); n != "" {
			return n
		}
		if storePush == "" {
			storePush = c.PushName
		}
	}
	if push != "" {
		return push
	}
	return storePush
}

func melhorNome(c types.ContactInfo, comPush bool) string {
	switch {
	case c.FullName != "":
		return c.FullName
	case c.BusinessName != "":
		return c.BusinessName
	case comPush:
		return c.PushName
	}
	return ""
}
