// Package eventos define o formato dos eventos do log como saem no stream SSE
// (/stream): os tipos, o JSON de cada um e o quadro SSE. O servidor escreve com
// Quadro e o channel lê com Ler; os dois lados dependem só deste pacote.
//
// Contrato do quadro: "id: <cursor>", "event: <tipo>" e uma linha "data:" com o
// JSON do evento. O cursor é inteiro, crescente por conta, e volta no
// Last-Event-ID para retomar.
package eventos

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
)

// Tipo é o campo "tipo" do JSON e o "event:" do quadro SSE.
type Tipo string

const (
	TipoMensagem Tipo = "mensagem"
	TipoReacao   Tipo = "reacao"
	TipoEdicao   Tipo = "edicao"
	TipoApagada  Tipo = "apagada"
	TipoSessao   Tipo = "sessao"
	// TipoTranscricao vem depois do evento da mensagem, quando o texto do
	// áudio fica pronto.
	TipoTranscricao Tipo = "transcricao"
)

// EstadoSessao é o estado da conexão do WhatsApp num evento de sessão.
type EstadoSessao string

const (
	Conectado     EstadoSessao = "conectado"
	Desconectado  EstadoSessao = "desconectado"
	BanTemporario EstadoSessao = "ban_temporario"
	Limite463     EstadoSessao = "limite_463"
)

// LimiteTexto é o máximo de caracteres de texto num evento; acima disso o
// texto vai cortado e com "cortado": true.
const LimiteTexto = 500

// Evento é qualquer um dos tipos abaixo.
type Evento interface {
	Cabecalho() Base
}

// Base são os campos que todo evento tem.
type Base struct {
	Cursor int64 `json:"cursor"`
	Tipo   Tipo  `json:"tipo"`
}

// Cabecalho devolve o cursor e o tipo.
func (b Base) Cabecalho() Base { return b }

// Conversa são os campos de um evento que acontece numa conversa. Em reação,
// edição e apagada, MessageID é a mensagem afetada e Remetente é quem agiu.
type Conversa struct {
	ChatJID   string    `json:"chat_jid"`
	ChatNome  string    `json:"chat_nome"`
	Grupo     bool      `json:"grupo"`
	MessageID string    `json:"message_id"`
	Remetente string    `json:"remetente"`
	DeMim     bool      `json:"de_mim"`
	ViaAPI    bool      `json:"via_api"`
	Horario   time.Time `json:"horario"`
}

// Midia descreve o anexo de uma mensagem. Tipo: imagem, video, audio,
// documento ou figurinha.
type Midia struct {
	Tipo    string `json:"tipo"`
	Nome    string `json:"nome,omitempty"`
	Mime    string `json:"mime,omitempty"`
	Tamanho int64  `json:"tamanho,omitempty"`
}

// Mensagem é uma mensagem recebida ou enviada. Texto é a legenda quando há
// mídia.
type Mensagem struct {
	Base
	Conversa
	Texto   string `json:"texto"`
	Cortado bool   `json:"cortado,omitempty"`
	Midia   *Midia `json:"midia"`
}

// Reacao é uma reação a MessageID. Emoji vazio é reação removida.
type Reacao struct {
	Base
	Conversa
	Emoji string `json:"emoji"`
}

// Edicao é o novo texto de MessageID.
type Edicao struct {
	Base
	Conversa
	Texto   string `json:"texto"`
	Cortado bool   `json:"cortado,omitempty"`
}

// Apagada diz que MessageID foi apagada para todos.
type Apagada struct {
	Base
	Conversa
}

// Transcricao é o texto do áudio MessageID. Remetente e Horario são os do
// áudio. Texto vazio: ninguém fala nele.
type Transcricao struct {
	Base
	Conversa
	Texto   string `json:"texto"`
	Cortado bool   `json:"cortado,omitempty"`
}

// Sessao é uma mudança no estado da conexão do WhatsApp.
type Sessao struct {
	Base
	Estado  EstadoSessao `json:"estado"`
	Horario time.Time    `json:"horario"`
}

// ErrTipoDesconhecido vem de Ler quando o tipo não é um dos conhecidos; quem lê
// deve pular o evento, não parar.
var ErrTipoDesconhecido = errors.New("tipo de evento desconhecido")

// Ler decodifica o JSON de um evento pelo campo "tipo".
func Ler(data []byte) (Evento, error) {
	var b Base
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	var ev Evento
	switch b.Tipo {
	case TipoMensagem:
		ev = &Mensagem{}
	case TipoReacao:
		ev = &Reacao{}
	case TipoEdicao:
		ev = &Edicao{}
	case TipoApagada:
		ev = &Apagada{}
	case TipoSessao:
		ev = &Sessao{}
	case TipoTranscricao:
		ev = &Transcricao{}
	default:
		return nil, fmt.Errorf("%w: %q", ErrTipoDesconhecido, b.Tipo)
	}
	if err := json.Unmarshal(data, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// Quadro monta o quadro SSE de um evento, terminado pela linha em branco.
func Quadro(ev Evento) ([]byte, error) {
	data, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	c := ev.Cabecalho()
	var buf bytes.Buffer
	buf.WriteString("id: ")
	buf.WriteString(strconv.FormatInt(c.Cursor, 10))
	buf.WriteString("\nevent: ")
	buf.WriteString(string(c.Tipo))
	buf.WriteString("\ndata: ")
	buf.Write(data)
	buf.WriteString("\n\n")
	return buf.Bytes(), nil
}

// Cortar limita o texto a LimiteTexto caracteres e diz se cortou.
func Cortar(texto string) (string, bool) {
	if utf8.RuneCountInString(texto) <= LimiteTexto {
		return texto, false
	}
	n := 0
	for i := range texto {
		if n == LimiteTexto {
			return texto[:i], true
		}
		n++
	}
	return texto, false
}
