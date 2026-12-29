package channel

import (
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
)

// formatar transforma um evento na notificação do channel. ok=false: o evento
// não vai para a sessão (mensagem via API, sem IncluirViaAPI).
func formatar(ev eventos.Evento, cfg Config) (paramsCanal, bool) {
	switch e := ev.(type) {
	case *eventos.Mensagem:
		if e.ViaAPI && !cfg.IncluirViaAPI {
			return paramsCanal{}, false
		}
		corpo := textoComCorte(e.Texto, e.Cortado)
		if e.Midia != nil {
			corpo = strings.TrimSpace(descreverMidia(e.Midia) + " " + corpo)
		}
		n := paramsCanal{
			Content: cabecalho(e.Conversa, "") + ": " + corpo,
			Meta:    metaConversa(e.Base, e.Conversa),
		}
		if e.Cortado {
			n.Meta["cortado"] = "true"
		}
		return n, true
	case *eventos.Reacao:
		if e.ViaAPI && !cfg.IncluirViaAPI {
			return paramsCanal{}, false
		}
		acao := "reagiu " + e.Emoji
		if e.Emoji == "" {
			acao = "removeu a reação"
		}
		n := paramsCanal{Content: cabecalho(e.Conversa, acao), Meta: metaConversa(e.Base, e.Conversa)}
		if e.Emoji != "" {
			n.Meta["emoji"] = e.Emoji
		}
		return n, true
	case *eventos.Edicao:
		if e.ViaAPI && !cfg.IncluirViaAPI {
			return paramsCanal{}, false
		}
		n := paramsCanal{
			Content: cabecalho(e.Conversa, "editou") + ": " + textoComCorte(e.Texto, e.Cortado),
			Meta:    metaConversa(e.Base, e.Conversa),
		}
		if e.Cortado {
			n.Meta["cortado"] = "true"
		}
		return n, true
	case *eventos.Apagada:
		if e.ViaAPI && !cfg.IncluirViaAPI {
			return paramsCanal{}, false
		}
		return paramsCanal{Content: cabecalho(e.Conversa, "apagou uma mensagem"), Meta: metaConversa(e.Base, e.Conversa)}, true
	case *eventos.Transcricao:
		if e.ViaAPI && !cfg.IncluirViaAPI {
			return paramsCanal{}, false
		}
		corpo := "[áudio sem fala]"
		if e.Texto != "" {
			corpo = "[áudio transcrito] " + textoComCorte(e.Texto, e.Cortado)
		}
		n := paramsCanal{Content: cabecalho(e.Conversa, "") + ": " + corpo, Meta: metaConversa(e.Base, e.Conversa)}
		if e.Cortado {
			n.Meta["cortado"] = "true"
		}
		return n, true
	case *eventos.Sessao:
		conteudo := "Aviso do whatsapp-hub: " + descreverSessao(e.Estado)
		if h := hora(e.Horario); h != "" {
			conteudo += ", " + h
		}
		meta := map[string]string{"tipo": string(e.Tipo), "estado": string(e.Estado)}
		if !e.Horario.IsZero() {
			meta["horario"] = e.Horario.Format(time.RFC3339)
		}
		return paramsCanal{Content: conteudo, Meta: meta}, true
	}
	return paramsCanal{}, false
}

// cabecalho monta "[Chat] Remetente acao, HH:MM". Em conversa individual com a
// outra pessoa, o remetente é o próprio chat e não se repete.
func cabecalho(c eventos.Conversa, acao string) string {
	chat := c.ChatNome
	if chat == "" {
		chat = c.ChatJID
	}
	quem := c.Remetente
	if quem == "" {
		if c.DeMim {
			quem = "Eu"
		} else {
			quem = "alguém"
		}
	}
	partes := []string{"[" + chat + "]"}
	if c.Grupo || c.DeMim || quem != chat || acao != "" {
		if acao != "" {
			quem += " " + acao
		}
		partes = append(partes, quem)
	}
	s := strings.Join(partes, " ")
	if h := hora(c.Horario); h != "" {
		if len(partes) > 1 {
			s += ","
		}
		s += " " + h
	}
	return s
}

func metaConversa(b eventos.Base, c eventos.Conversa) map[string]string {
	m := map[string]string{"tipo": string(b.Tipo)}
	por := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	por("chat_jid", c.ChatJID)
	por("chat_nome", c.ChatNome)
	por("message_id", c.MessageID)
	por("remetente", c.Remetente)
	if !c.Horario.IsZero() {
		m["horario"] = c.Horario.Format(time.RFC3339)
	}
	return m
}

// textoComCorte corta de novo por segurança e marca o fim com reticências.
func textoComCorte(texto string, cortado bool) string {
	texto, cortouAqui := eventos.Cortar(texto)
	if (cortado || cortouAqui) && !strings.HasSuffix(texto, "…") {
		texto += "…"
	}
	return texto
}

func descreverMidia(m *eventos.Midia) string {
	tipo := m.Tipo
	if tipo == "" {
		tipo = "mídia"
	}
	if m.Nome != "" {
		return "[" + tipo + ": " + m.Nome + "]"
	}
	return "[" + tipo + "]"
}

func descreverSessao(e eventos.EstadoSessao) string {
	switch e {
	case eventos.Conectado:
		return "WhatsApp conectado"
	case eventos.Desconectado:
		return "WhatsApp desconectado"
	case eventos.BanTemporario:
		return "WhatsApp em ban temporário"
	case eventos.Limite463:
		return "WhatsApp recusando envios (erro 463)"
	}
	return "sessão do WhatsApp mudou para " + string(e)
}

// hora mostra HH:MM no fuso que veio no evento.
func hora(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("15:04")
}
