package mcp_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"go.mau.fi/whatsmeow/types"
)

// Passa pelas ferramentas que guardam algo e procura o conteúdo em todos os
// arquivos do serviço, nome incluído.
func TestUsoInteiroNaoDeixaConteudoNoDisco(t *testing.T) {
	if !cifrateste.Ligado() {
		t.Skip("só com as contas cifradas (TestTudoComContasCifradas)")
	}
	e := subirComTranscricao(t, &motorFalso{})
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	f.Emitir(evento("T1", jBruno, jBruno, "Bruno", txt("textorecebido"), seg(-time.Minute)))
	f.Emitir(evento("T1e", jBruno, jBruno, "Bruno", edicao("T1", "textocorrigido"), seg(-time.Minute)))
	f.Emitir(evento("V1", jBruno, jBruno, "Bruno", audio(f, "falatranscrita", true, 4), seg(-time.Minute)))
	ate(t, "a transcrição", func() bool {
		return strings.Contains(texto(t, cs, "list_messages", map[string]any{"chat_jid": jBruno.String()}), "falatranscrita")
	})
	b := mustBanco(t, e, "a@x.com")
	doc := append([]byte("%PDF-1.4 conteudododocumento "), bytes.Repeat([]byte("x"), 200_000)...)
	gravarMidia(t, f, b, jBruno.String(), "D1", "document", "nomedodocumento.pdf", "application/pdf", doc)
	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1"})
	if got, _ := base64.StdEncoding.DecodeString(r["content_base64"].(string)); !bytes.Equal(got, doc) {
		t.Fatal("o documento não voltou inteiro")
	}
	jsonDe(t, cs, "get_media", map[string]any{"message_id": "V1"})
	up := jsonDe(t, cs, "create_upload_url", map[string]any{"filename": "nomedoupload.txt"})
	resp, corpo := e.get(t, "PUT", up["upload_url"].(string), nil, strings.NewReader("conteudodoupload"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload = %d %s", resp.StatusCode, corpo)
	}
	texto(t, cs, "send_message", map[string]any{"recipient": jBruno.String(), "message": "textoenviado"})
	texto(t, cs, "send_file", map[string]any{"recipient": jBruno.String(), "file_base64": base64.StdEncoding.EncodeToString([]byte("conteudoenviado")), "filename": "nomeenviado.txt", "caption": "legendaenviada"})
	for _, q := range []string{"textocorrigido", "falatranscrita", "textoenviado", "legendaenviada", "nomedodocumento"} {
		if s := texto(t, cs, "list_messages", map[string]any{"query": q}); !strings.Contains(s, "Bruno Arruda") {
			t.Errorf("a busca não achou %q: %s", q, s)
		}
	}
	texto(t, cs, "get_new_messages", nil)

	segredos := []string{"textorecebido", "textocorrigido", "falatranscrita", "conteudododocumento", "nomedodocumento", "conteudodoupload",
		"nomedoupload", "textoenviado", "conteudoenviado", "nomeenviado", "legendaenviada"}
	arquivos := 0
	err := filepath.WalkDir(e.contas.Dir(), func(c string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		arquivos++
		b, err := os.ReadFile(c)
		for _, s := range segredos {
			if bytes.Contains(b, []byte(s)) || strings.Contains(c, s) {
				t.Errorf("%q legível em %s", s, filepath.Base(c))
			}
		}
		return err
	})
	if err != nil || arquivos < 5 {
		t.Fatalf("%d arquivos, %v", arquivos, err)
	}
	for _, s := range segredos {
		if strings.Contains(e.logs.String(), s) {
			t.Errorf("%q no log do serviço", s)
		}
	}
}

// Depois de um reinício o log só sabe qual mensagem chegou: o get_new_messages
// não perde nada, e o /stream pula o que não tem inteiro.
func TestEventosDepoisDoReinicio(t *testing.T) {
	if !cifrateste.Ligado() {
		t.Skip("só com as contas cifradas (TestTudoComContasCifradas)")
	}
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	conta := e.contaID(t, "a@x.com")
	f.Emitir(evento("T1", jBruno, jBruno, "Bruno", txt("antes do reinício"), seg(-time.Minute)))
	inteiros := func(l *registro.Log) (n int) {
		evs, err := l.Depois(t.Context(), conta, 0, registro.Filtro{SoInteiros: true, Tipos: []eventos.Tipo{eventos.TipoMensagem}})
		if err != nil {
			t.Fatal(err)
		}
		return len(evs)
	}
	if inteiros(e.log) != 1 {
		t.Fatal("o evento devia estar inteiro na memória")
	}
	novo := registro.Novo(e.bancos, registro.Opcoes{})
	if inteiros(novo) != 0 {
		t.Fatal("o log no disco guardou o conteúdo do evento")
	}
	evs, err := novo.Depois(t.Context(), conta, 0, registro.Filtro{Tipos: []eventos.Tipo{eventos.TipoMensagem}})
	if err != nil || len(evs) != 1 {
		t.Fatal(evs, err)
	}
	if m := evs[0].(*eventos.Mensagem); m.MessageID != "T1" || m.ChatJID != jBruno.String() || m.Texto != "" || m.Horario.IsZero() {
		t.Fatalf("%+v", m)
	}
	// Passada uma hora, também sai da memória.
	e.desvio.Store(int64(2 * time.Hour))
	f.Emitir(evento("T2", jBruno, jBruno, "Bruno", txt("depois"), seg(0)))
	if n := inteiros(e.log); n != 1 {
		t.Fatalf("%d eventos inteiros na memória, quero só o novo", n)
	}
}
