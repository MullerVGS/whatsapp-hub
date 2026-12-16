package backup

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Horario é a hora do dia em que o agendador roda.
type Horario struct{ Hora, Minuto int }

// LerHorario lê "HH:MM" (24 h).
func LerHorario(s string) (Horario, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return Horario{}, fmt.Errorf("horário de backup inválido %q: use HH:MM", s)
	}
	return Horario{hh, mm}, nil
}

func (h Horario) String() string { return fmt.Sprintf("%02d:%02d", h.Hora, h.Minuto) }

// Proxima devolve o próximo instante, estritamente depois de agora, em que o
// relógio do fuso marca o horário. Num dia em que o horário não existe (troca
// de horário de verão), time.Date normaliza para o instante seguinte.
func Proxima(agora time.Time, h Horario, fuso *time.Location) time.Time {
	a := agora.In(fuso)
	p := time.Date(a.Year(), a.Month(), a.Day(), h.Hora, h.Minuto, 0, 0, fuso)
	if !p.After(agora) {
		p = time.Date(a.Year(), a.Month(), a.Day()+1, h.Hora, h.Minuto, 0, 0, fuso)
	}
	return p
}

// Agendar roda o backup uma vez por dia no horário, até o contexto acabar.
// Falha fica no log e no Estado; a próxima tentativa é na noite seguinte.
func (b *Backup) Agendar(ctx context.Context, h Horario) {
	for {
		proxima := Proxima(b.o.Agora(), h, b.o.Fuso)
		b.log.Info("próximo backup agendado", "em", proxima.Format(time.RFC3339))
		t := time.NewTimer(time.Until(proxima))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		_, _ = b.Rodar(ctx)
	}
}
