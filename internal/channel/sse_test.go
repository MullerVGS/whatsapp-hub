package channel

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestLerSSE(t *testing.T) {
	stream := ": ping\n\n" +
		"id: 1\nevent: mensagem\ndata: {\"a\":1}\n\n" +
		"id: 2\r\nevent: sessao\r\ndata: linha1\r\ndata: linha2\r\n\r\n" +
		"retry: 3000\n\n" + // sem data: não despacha
		"id:3\rdata:sem-espaco\r\r" +
		"id: 4\ndata: incompleto" // sem a linha em branco: não despacha

	var quadros []quadroSSE
	linhas := 0
	// OneByteReader força o \r\n a chegar partido entre leituras.
	err := lerSSE(iotest.OneByteReader(strings.NewReader(stream)), func() { linhas++ }, func(q quadroSSE) error {
		quadros = append(quadros, q)
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("fim do stream: %v", err)
	}
	want := []quadroSSE{
		{ID: "1", Event: "mensagem", Data: `{"a":1}`},
		{ID: "2", Event: "sessao", Data: "linha1\nlinha2"},
		{ID: "3", Data: "sem-espaco"},
	}
	if !reflect.DeepEqual(quadros, want) {
		t.Fatalf("quadros:\n%#v\nquero:\n%#v", quadros, want)
	}
	if linhas == 0 {
		t.Fatal("aoLer nunca foi chamado")
	}
}
