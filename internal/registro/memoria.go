package registro

import (
	"slices"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
)

// Em conta cifrada, o evento inteiro (com texto e nomes) só existe na memória,
// e só por este tempo e até esta quantidade por conta. É o que o /stream manda;
// quem reconecta depois disso ou de um reinício perde os do intervalo.
const (
	lembrarPor = time.Hour
	lembrarAte = 500
)

type lembrado struct {
	ev eventos.Evento
	em time.Time
}

func (l *Log) lembrar(contaID string, ev eventos.Evento, agora time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := append(l.memoria[contaID], lembrado{ev, agora})
	fora := max(len(m)-lembrarAte, 0)
	for fora < len(m) && agora.Sub(m[fora].em) > lembrarPor {
		fora++
	}
	l.memoria[contaID] = slices.Delete(m, 0, fora)
}

func (l *Log) lembrado(contaID string, cursor int64) eventos.Evento {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, x := range l.memoria[contaID] {
		if x.ev.Cabecalho().Cursor == cursor {
			return x.ev
		}
	}
	return nil
}

// esquecerVelhos solta da memória o que passou do tempo, também de conta que
// parou de receber.
func (l *Log) esquecerVelhos(agora time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for conta, m := range l.memoria {
		m = slices.DeleteFunc(m, func(x lembrado) bool { return agora.Sub(x.em) > lembrarPor })
		if len(m) == 0 {
			delete(l.memoria, conta)
			continue
		}
		l.memoria[conta] = m
	}
}

// soConversa é o evento de um tipo sem o conteúdo (nil para tipo sem conversa).
func soConversa(t eventos.Tipo, c eventos.Conversa) eventos.Evento {
	switch t {
	case eventos.TipoMensagem:
		return &eventos.Mensagem{Conversa: c}
	case eventos.TipoReacao:
		return &eventos.Reacao{Conversa: c}
	case eventos.TipoEdicao:
		return &eventos.Edicao{Conversa: c}
	case eventos.TipoApagada:
		return &eventos.Apagada{Conversa: c}
	case eventos.TipoTranscricao:
		return &eventos.Transcricao{Conversa: c}
	}
	return nil
}
