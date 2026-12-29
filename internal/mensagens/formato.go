package mensagens

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Brasilia é o fuso de todas as horas mostradas (sem horário de verão desde 2019).
var Brasilia = time.FixedZone("BRT", -3*60*60)

// CorteAgentes é o tamanho a partir do qual a mensagem vem cortada para agentes.
const CorteAgentes = 500

// Formato ajusta a formatação única de mensagens.
type Formato struct {
	// ComIDs põe o ID de cada mensagem na linha (para agir sobre ela).
	ComIDs bool
	// Cortar corta o texto com mais que esse número de caracteres; 0 = inteiro.
	Cortar int
	// Desde e Ate dão o período do cabeçalho; zero = o das próprias mensagens.
	Desde, Ate time.Time
	// Agora decide quando a data precisa do ano; zero = time.Now().
	Agora time.Time
}

// Hora mostra t no horário de Brasília: "15/12 18:30", com o ano quando não é
// o ano de agora.
func Hora(t, agora time.Time) string {
	if agora.IsZero() {
		agora = time.Now()
	}
	t = t.In(Brasilia)
	if t.Year() != agora.In(Brasilia).Year() {
		return t.Format("02/01/2006 15:04")
	}
	return t.Format("02/01 15:04")
}

// TipoLegivel dá o nome do tipo de mídia em português.
func TipoLegivel(tipo string) string {
	switch tipo {
	case "image":
		return "imagem"
	case "video":
		return "vídeo"
	case "audio":
		return "áudio"
	case "document":
		return "documento"
	case "sticker":
		return "figurinha"
	}
	return tipo
}

// Duracao mostra os segundos como 0:07 ou 1:02:03.
func Duracao(segundos uint32) string {
	h, m, s := segundos/3600, segundos/60%60, segundos%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// marcaMidia é a mídia entre colchetes: "[documento: nome.pdf]" ou, num
// áudio, a duração e o estado da transcrição ("[áudio 0:07, transcrito]").
func marcaMidia(m Mensagem) string {
	s := TipoLegivel(m.Midia.Tipo)
	if m.Midia.Tipo == "audio" && m.Midia.Segundos > 0 {
		s += " " + Duracao(m.Midia.Segundos)
	}
	if m.Midia.Arquivo != "" {
		s += ": " + m.Midia.Arquivo
	}
	if t := m.Transcricao; t != nil {
		switch {
		case t.Estado == TranscricaoPendente:
			s += ", transcrevendo"
		case t.Estado == TranscricaoPronta && t.Texto == "":
			s += ", sem fala"
		case t.Estado == TranscricaoPronta:
			s += ", transcrito"
		}
	}
	return "[" + s + "]"
}

// Corpo é o conteúdo da mensagem numa linha: a mídia como "[documento:
// nome.pdf]" seguida da legenda, do texto ou da transcrição. Com cortar > 0, o texto maior que
// isso vem cortado com o aviso de como ler inteiro.
func Corpo(m Mensagem, cortar int) string {
	texto := strings.TrimSpace(m.Texto)
	if m.Transcricao != nil && m.Transcricao.Estado == TranscricaoPronta {
		texto = strings.TrimSpace(texto + " " + m.Transcricao.Texto)
	}
	aviso := ""
	if n := utf8.RuneCountInString(texto); cortar > 0 && n > cortar {
		texto = strings.TrimSpace(string([]rune(texto)[:cortar])) + "…"
		aviso = fmt.Sprintf(" (cortada: %s caracteres; get_message_context com o id para ler inteira)", milhar(n))
	}
	if m.Midia != nil {
		midia := marcaMidia(m)
		if texto == "" {
			return midia + aviso
		}
		texto = midia + " " + texto
	}
	return texto + aviso
}

// Linha é a mensagem no formato único: "[15/12 18:30] Bruno Arruda: texto".
func Linha(m Mensagem, f Formato) string {
	var b strings.Builder
	b.WriteString("[")
	b.WriteString(Hora(m.Em, f.Agora))
	if f.ComIDs {
		b.WriteString(" id=")
		b.WriteString(m.ID)
	}
	b.WriteString("] ")
	b.WriteString(m.RemetenteNome)
	b.WriteString(": ")
	b.WriteString(Corpo(m, f.Cortar))
	return b.String()
}

// Formatar monta a resposta no formato único: cabeçalho com o período em
// horário de Brasília e as contagens, e as mensagens agrupadas por conversa
// ("## Nome (individual)" ou "(grupo)"), em ordem cronológica.
func Formatar(msgs []Mensagem, f Formato) string {
	desde, ate := f.Desde, f.Ate
	if len(msgs) > 0 {
		if desde.IsZero() {
			desde = msgs[0].Em
		}
		if ate.IsZero() {
			ate = msgs[len(msgs)-1].Em
		}
	}
	var ordem []string
	porChat := map[string][]Mensagem{}
	for _, m := range msgs {
		if _, ok := porChat[m.ChatJID]; !ok {
			ordem = append(ordem, m.ChatJID)
		}
		porChat[m.ChatJID] = append(porChat[m.ChatJID], m)
	}

	var b strings.Builder
	if !desde.IsZero() || !ate.IsZero() {
		fmt.Fprintf(&b, "Período: %s → %s (horário de Brasília) · ", horaOuAberto(desde, f.Agora), horaOuAberto(ate, f.Agora))
	} else {
		b.WriteString("Horário de Brasília · ")
	}
	b.WriteString(plural(len(ordem), "conversa", "conversas"))
	b.WriteString(" · ")
	b.WriteString(plural(len(msgs), "mensagem", "mensagens"))
	b.WriteString("\n")
	for _, jid := range ordem {
		l := porChat[jid]
		tipo := "individual"
		if l[0].ChatGrupo {
			tipo = "grupo"
		}
		fmt.Fprintf(&b, "## %s (%s)\n", l[0].ChatNome, tipo)
		for _, m := range l {
			b.WriteString(Linha(m, f))
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func horaOuAberto(t, agora time.Time) string {
	if t.IsZero() {
		return "…"
	}
	return Hora(t, agora)
}

func plural(n int, um, varios string) string {
	if n == 1 {
		return "1 " + um
	}
	return milhar(n) + " " + varios
}

// milhar escreve n com ponto nos milhares: 1.240.
func milhar(n int) string {
	s := strconv.Itoa(n)
	if n < 0 {
		return "-" + milhar(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}
