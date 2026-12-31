package metricas

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Ligar ouve os eventos de todas as contas do gerente e lê dele a situação de
// cada sessão; chame antes de Iniciar.
func (m *Metricas) Ligar(g *sessoes.Gerente) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.gerente = g
	m.mu.Unlock()
	g.Ouvir(func(conta string, _ sessoes.Agenda, evt any) { m.aoEvento(conta, evt) })
}

// aoEvento conta os eventos de sessão e de mensagem de uma conta.
func (m *Metricas) aoEvento(conta string, evt any) {
	sessao := func(tipo, motivo string) { m.inc("wa_sessao_eventos_total", conta, "tipo", tipo, "motivo", motivo) }
	switch v := evt.(type) {
	case *events.Connected:
		m.mu.Lock()
		e := m.estado(conta)
		e.ultimoConectado = time.Now()
		e.banCodigo, e.banExpira = 0, time.Time{}
		m.mu.Unlock()
		sessao("conectado", "")
	case *events.Disconnected:
		sessao("desconectado", "")
	case *events.KeepAliveTimeout:
		sessao("keepalive_falhou", "")
	case *events.KeepAliveRestored:
		sessao("keepalive_voltou", "")
	case *events.StreamReplaced:
		sessao("substituida", "")
	case *events.LoggedOut:
		sessao("deslogado", v.Reason.NumberString())
	case *events.TemporaryBan:
		m.mu.Lock()
		e := m.estado(conta)
		e.banCodigo, e.banExpira = int(v.Code), time.Time{}
		if v.Expire > 0 {
			e.banExpira = time.Now().Add(v.Expire)
		}
		m.mu.Unlock()
		sessao("ban_temporario", fmt.Sprint(int(v.Code)))
	case *events.ConnectFailure:
		sessao("falha_conexao", v.Reason.NumberString())
	case *events.ClientOutdated:
		sessao("cliente_desatualizado", "")
	case *events.StreamError:
		sessao("erro_stream", v.Code)
	case *events.CATRefreshError:
		sessao("cat_erro", "")
	case *events.PairSuccess:
		sessao("pareado", "")
	case *events.UndecryptableMessage:
		m.inc("wa_falhas_decifrar_total", conta, "indisponivel", fmt.Sprint(v.IsUnavailable))
	case *events.Message:
		origem := "outros"
		if v.Info.IsFromMe {
			origem = "eu"
		}
		m.inc("wa_mensagens_ao_vivo_total", conta, "conversa", tipoConversa(v.Info.Chat), "origem", origem)
		if !v.Info.IsFromMe {
			m.mu.Lock()
			m.estado(conta).ultimaAoVivo = time.Now()
			m.mu.Unlock()
		}
	case *events.HistorySync:
		n := 0
		for _, c := range v.Data.GetConversations() {
			n += len(c.GetMessages())
		}
		m.somar("wa_historico_mensagens_total", float64(n), conta)
	}
}

func tipoConversa(chat types.JID) string {
	switch {
	case chat.Server == types.GroupServer:
		return "grupo"
	case chat == types.StatusBroadcastJID:
		return "status"
	case chat.Server == types.DefaultUserServer || chat.Server == types.HiddenUserServer:
		return "direto"
	}
	return "outro"
}

// Destino classifica o destino de um envio: "grupo", "direto" ou
// "direto_novo", que é conversa direta sem nenhuma mensagem recebida da
// pessoa, o perfil de envio que o WhatsApp mais pune. chat é o da conversa
// como o mensagens.db guarda (telefone quando o LID é conhecido).
func Destino(ctx context.Context, banco *mensagens.Banco, chat types.JID) string {
	switch tipoConversa(chat) {
	case "grupo":
		return "grupo"
	case "direto":
	default:
		return "direto"
	}
	if banco == nil {
		return "direto"
	}
	var recebidas int
	if err := banco.DB().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM messages WHERE chat_jid = ? AND is_from_me = 0)`, chat.ToNonAD().String(),
	).Scan(&recebidas); err == nil && recebidas == 0 {
		return "direto_novo"
	}
	return "direto"
}

var codigoErro = regexp.MustCompile(`\b([1-5]\d\d)\b`)

// CodigoErro tira do erro do WhatsApp só o código HTTP-like (463, 429…), ou "outro".
func CodigoErro(err error) string {
	if m := codigoErro.FindStringSubmatch(err.Error()); m != nil {
		return m[1]
	}
	return "outro"
}

// Envio conta uma ação de envio dos agentes (acao: texto, midia, reacao,
// edicao, apagar ou grupo) e, se falhou, o código do erro. Chame com o erro do
// próprio cliente, logo depois da chamada ao WhatsApp: recusas antes dela
// não contam.
func (m *Metricas) Envio(ctx context.Context, conta, acao string, banco *mensagens.Banco, chat types.JID, err error) {
	if m == nil {
		return
	}
	destino := Destino(ctx, banco, chat)
	if err == nil {
		m.inc("wa_envios_api_total", conta, "acao", acao, "destino", destino, "resultado", "ok")
		return
	}
	m.inc("wa_envios_api_total", conta, "acao", acao, "destino", destino, "resultado", "erro")
	m.inc("wa_envio_erros_total", conta, "acao", acao, "codigo", CodigoErro(err))
}

// medirConta lê no mensagens.db o comportamento de envio da conta inteira
// (celular incluso), que é o que o WhatsApp avalia para spam.
func (m *Metricas) medirConta(ctx context.Context, conta string) []amostra {
	if m.o.Bancos == nil {
		return nil
	}
	b, err := m.o.Bancos.Da(conta)
	if err != nil {
		return nil
	}
	// Sob escrita pesada, a coleta desiste em vez de travar.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	r := rotulos(conta)
	fila, err := b.FilaTranscricoes(ctx)
	if err != nil {
		m.o.Log.Warn("métricas: fila de transcrição", "conta", conta, "erro", err)
		return nil
	}
	desde := time.Now().Add(-24 * time.Hour).Unix()
	var enviadas, conversas, novas float64
	if err := b.DB().QueryRowContext(ctx,
		`SELECT count(*), count(DISTINCT chat_jid) FROM messages WHERE is_from_me = 1 AND timestamp > ?`, desde,
	).Scan(&enviadas, &conversas); err != nil {
		m.o.Log.Warn("métricas: envios da conta", "conta", conta, "erro", err)
		return nil
	}
	if err := b.DB().QueryRowContext(ctx, `
		SELECT count(DISTINCT m.chat_jid) FROM messages m
		WHERE m.is_from_me = 1 AND m.timestamp > ?
		  AND (m.chat_jid LIKE '%@s.whatsapp.net' OR m.chat_jid LIKE '%@lid')
		  AND NOT EXISTS (SELECT 1 FROM messages r WHERE r.chat_jid = m.chat_jid AND r.is_from_me = 0)`, desde,
	).Scan(&novas); err != nil {
		m.o.Log.Warn("métricas: conversas novas da conta", "conta", conta, "erro", err)
		return nil
	}
	return []amostra{
		{"wa_transcricao_fila", r, float64(fila)},
		{"wa_conta_enviadas_24h", r, enviadas},
		{"wa_conta_conversas_24h", r, conversas},
		{"wa_conta_conversas_novas_24h", r, novas},
	}
}
