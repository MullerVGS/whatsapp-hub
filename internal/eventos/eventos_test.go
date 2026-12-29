package eventos_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
)

var brasilia = time.FixedZone("-03", -3*3600)

// O JSON de mensagem e sessão é o do contrato do ticket 20.
func TestJSONDoContrato(t *testing.T) {
	m := &eventos.Mensagem{
		Base: eventos.Base{Cursor: 123, Tipo: eventos.TipoMensagem},
		Conversa: eventos.Conversa{
			ChatJID: "120363000000000000@g.us", ChatNome: "Tarefas", Grupo: true,
			MessageID: "3EB0ABC", Remetente: "Arthur", DeMim: true,
			Horario: time.Date(2026, 12, 16, 0, 22, 40, 0, brasilia),
		},
		Texto: "Migrar do Bitbucket",
	}
	quadro, err := eventos.Quadro(m)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"cursor":123,"tipo":"mensagem","chat_jid":"120363000000000000@g.us","chat_nome":"Tarefas","grupo":true,"message_id":"3EB0ABC","remetente":"Arthur","de_mim":true,"via_api":false,"horario":"2026-12-16T00:22:40-03:00","texto":"Migrar do Bitbucket","midia":null}`
	want := "id: 123\nevent: mensagem\ndata: " + wantJSON + "\n\n"
	if string(quadro) != want {
		t.Fatalf("quadro:\n%s\nquero:\n%s", quadro, want)
	}

	s := &eventos.Sessao{Base: eventos.Base{Cursor: 124, Tipo: eventos.TipoSessao}, Estado: eventos.Limite463, Horario: time.Date(2026, 12, 16, 1, 0, 0, 0, brasilia)}
	b, _ := json.Marshal(s)
	if got := string(b); got != `{"cursor":124,"tipo":"sessao","estado":"limite_463","horario":"2026-12-16T01:00:00-03:00"}` {
		t.Fatalf("sessão: %s", got)
	}
}

func TestLerVoltaOTipoCerto(t *testing.T) {
	originais := []eventos.Evento{
		&eventos.Mensagem{Base: eventos.Base{Cursor: 1, Tipo: eventos.TipoMensagem}, Texto: "oi", Midia: &eventos.Midia{Tipo: "imagem", Nome: "a.jpg"}},
		&eventos.Reacao{Base: eventos.Base{Cursor: 2, Tipo: eventos.TipoReacao}, Emoji: "👍"},
		&eventos.Edicao{Base: eventos.Base{Cursor: 3, Tipo: eventos.TipoEdicao}, Texto: "novo"},
		&eventos.Apagada{Base: eventos.Base{Cursor: 4, Tipo: eventos.TipoApagada}},
		&eventos.Sessao{Base: eventos.Base{Cursor: 5, Tipo: eventos.TipoSessao}, Estado: eventos.Conectado},
		&eventos.Transcricao{Base: eventos.Base{Cursor: 6, Tipo: eventos.TipoTranscricao}, Texto: "fala"},
	}
	for _, orig := range originais {
		b, _ := json.Marshal(orig)
		lido, err := eventos.Ler(b)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lido, orig) {
			t.Fatalf("lido %#v, quero %#v", lido, orig)
		}
	}
	if _, err := eventos.Ler([]byte(`{"cursor":9,"tipo":"enquete"}`)); !errors.Is(err, eventos.ErrTipoDesconhecido) {
		t.Fatalf("tipo desconhecido: %v", err)
	}
}

func TestCortar(t *testing.T) {
	curto, cortou := eventos.Cortar("abc")
	if curto != "abc" || cortou {
		t.Fatal("texto curto não deve ser cortado")
	}
	longo := strings.Repeat("ç", eventos.LimiteTexto+10)
	c, cortou := eventos.Cortar(longo)
	if !cortou || utf8.RuneCountInString(c) != eventos.LimiteTexto {
		t.Fatalf("cortou=%v, %d caracteres", cortou, utf8.RuneCountInString(c))
	}
}
