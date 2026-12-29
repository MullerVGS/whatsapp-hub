package mcp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/transcritor"
)

// motorFalso faz o papel do transcritor: "ouve" o próprio conteúdo do
// arquivo. Com portao, cada áudio espera um sinal.
type motorFalso struct {
	portao chan struct{}

	mu       sync.Mutex
	erros    []error // um por chamada, na ordem
	chamadas int
}

func (m *motorFalso) Transcrever(ctx context.Context, audio io.Reader) (transcritor.Resposta, error) {
	b, err := io.ReadAll(audio)
	if err != nil {
		return transcritor.Resposta{}, err
	}
	m.mu.Lock()
	m.chamadas++
	if len(m.erros) > 0 {
		err, m.erros = m.erros[0], m.erros[1:]
	}
	m.mu.Unlock()
	if err != nil {
		return transcritor.Resposta{}, err
	}
	if m.portao != nil {
		select {
		case <-m.portao:
		case <-ctx.Done():
			return transcritor.Resposta{}, ctx.Err()
		}
	}
	return transcritor.Resposta{Texto: string(b), Segundos: 7, Modelo: "falso"}, nil
}

func (m *motorFalso) total() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chamadas
}

func audio(f *sessoes.Falso, fala string, voz bool, segundos uint32) *waE2E.Message {
	md := f.PublicarMidia("audio", []byte(fala))
	return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		URL: proto.String(md.URL), DirectPath: proto.String(md.DirectPath), MediaKey: md.MediaKey,
		FileSHA256: md.FileSHA256, FileEncSHA256: md.FileEncSHA256, FileLength: proto.Uint64(md.Tamanho),
		Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(voz), Seconds: proto.Uint32(segundos),
	}}
}

func ate(t *testing.T, oque string, ok func() bool) {
	t.Helper()
	for fim := time.Now().Add(5 * time.Second); time.Now().Before(fim); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("não aconteceu: %s", oque)
}

func (e *ambienteEventos) fila(t *testing.T, email string) int {
	t.Helper()
	n, err := mustBanco(t, e, email).FilaTranscricoes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *ambienteEventos) semSobras(t *testing.T) {
	t.Helper()
	l, err := os.ReadDir(e.temp)
	if err != nil || len(l) != 0 {
		t.Errorf("sobrou áudio temporário: %v %v", l, err)
	}
}

func (e *ambienteEventos) chaveTranscricao(t *testing.T, email string, ligada bool) {
	t.Helper()
	form := url.Values{}
	if ligada {
		form.Set("ligado", "1")
	}
	req, _ := http.NewRequest("POST", e.srv.URL+"/ajustes/transcricao", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("HX-Request", "true")
	resp, err := e.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	corpo, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(corpo), " checked") != ligada {
		t.Fatalf("chave=%v: %d %s", ligada, resp.StatusCode, corpo)
	}
}

func TestNotaDeVozViraTexto(t *testing.T) {
	m := &motorFalso{portao: make(chan struct{})}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	em := seg(-time.Minute)
	f.Emitir(evento("A1", jBruno, jBruno, "Bruno", audio(f, "Funcionou aqui o orçamento", true, 7), em))

	esperando := "[" + h(em) + "] Bruno Arruda: [áudio 0:07, transcrevendo]"
	pronto := "[" + h(em) + "] Bruno Arruda: [áudio 0:07, transcrito] Funcionou aqui o orçamento"
	exigir(t, "antes", texto(t, cs, "get_new_messages", nil), []string{esperando}, nil)
	m.portao <- struct{}{}
	ate(t, "transcrição", func() bool { return e.fila(t, "a@x.com") == 0 })
	ate(t, "evento", func() bool { return len(e.todos(t, e.contaID(t, "a@x.com"))) >= 3 })

	exigir(t, "depois", texto(t, cs, "get_new_messages", nil), []string{pronto}, nil)
	if s := texto(t, cs, "get_new_messages", nil); s != "Nenhuma mensagem nova." {
		t.Fatalf("voltou de novo: %s", s)
	}
	exigir(t, "lista", texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "with_ids": false}), []string{pronto}, nil)
	exigir(t, "busca", texto(t, cs, "list_messages", map[string]any{"query": "orcamento"}), []string{"Funcionou aqui o orçamento"}, nil)
	exigir(t, "chats", texto(t, cs, "list_chats", nil), []string{"[áudio 0:07, transcrito] Funcionou"}, nil)

	conta := e.contaID(t, "a@x.com")
	var tipos []string
	for _, ev := range e.todos(t, conta) {
		if ev.Cabecalho().Tipo != eventos.TipoSessao {
			tipos = append(tipos, string(ev.Cabecalho().Tipo))
			if tr, ok := ev.(*eventos.Transcricao); ok && (tr.MessageID != "A1" || tr.Texto != "Funcionou aqui o orçamento") {
				t.Errorf("evento = %+v", tr)
			}
		}
	}
	if strings.Join(tipos, ",") != "mensagem,transcricao" {
		t.Fatalf("eventos = %v", tipos)
	}
	outro, err := e.log.Depois(context.Background(), conta, 0, registro.Filtro{Chats: []string{ana}, Tipos: []eventos.Tipo{eventos.TipoTranscricao}})
	if err != nil || len(outro) != 0 {
		t.Fatalf("transcrição vazou para outro chat: %v %v", outro, err)
	}
	e.semSobras(t)

	// Apagada para todos: o texto e o índice saem junto.
	f.Emitir(evento("R1", jBruno, jBruno, "Bruno", revogacao("A1"), seg(0)))
	exigir(t, "busca da apagada", texto(t, cs, "list_messages", map[string]any{"query": "orcamento"}), nil, []string{"Funcionou"})
	var n int
	if err := mustBanco(t, e, "a@x.com").DB().QueryRow(`SELECT (SELECT COUNT(*) FROM transcricoes) + (SELECT COUNT(*) FROM transcricoes_fts WHERE transcricoes_fts MATCH 'orcamento')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sobrou transcrição da apagada: %d %v", n, err)
	}
	if strings.Contains(e.logs.String(), "Funcionou") {
		t.Error("conteúdo no log")
	}
}

func TestReadAndConfirmTrazATranscricaoSemReagirDeNovo(t *testing.T) {
	m := &motorFalso{portao: make(chan struct{})}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("T0", jTarefas, jAna, "Ana", txt("lista"), seg(-2*time.Minute)))
	e.marcar(t, "a@x.com", jTarefas, true)
	texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	em := seg(-time.Minute)
	f.Emitir(evento("A1", jTarefas, jAna, "Ana", audio(f, "comprar café", true, 3), em))
	exigir(t, "antes", texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}), []string{"1 nova(s), ✅ em 1", "transcrevendo"}, nil)
	m.portao <- struct{}{}
	conta := e.contaID(t, "a@x.com")
	ate(t, "evento da transcrição", func() bool {
		l, _ := e.log.Depois(context.Background(), conta, 0, registro.Filtro{Tipos: []eventos.Tipo{eventos.TipoTranscricao}})
		return len(l) >= 1
	})
	r := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	quero := "0 nova(s), ✅ em 0; 1 transcrição(ões) de áudio já confirmado:\n[" + h(em) + "] Ana Lima: [áudio 0:03, transcrito] comprar café (transcrição de áudio já confirmado)"
	if r != quero {
		t.Fatalf("depois:\n%s\nquero:\n%s", r, quero)
	}
	if n := reacoes(f); n != 2 {
		t.Fatalf("reagiu %d vezes", n)
	}
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("voltou de novo: %s", s)
	}
}

func TestSoNotaDeVozAoVivoEntraSozinha(t *testing.T) {
	m := &motorFalso{}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	f.Emitir(evento("M1", jBruno, jBruno, "Bruno", audio(f, "música", false, 200), seg(-time.Minute)))
	f.Emitir(evento("S1", types.StatusBroadcastJID, jBruno, "Bruno", audio(f, "status", true, 5), seg(-time.Minute)))
	f.Emitir(&events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{{
		ID: proto.String(bruno), Messages: []*waHistorySync.HistorySyncMsg{{Message: &waWeb.WebMessageInfo{
			Key: &waCommon.MessageKey{ID: proto.String("H1"), FromMe: proto.Bool(false)}, MessageTimestamp: proto.Uint64(uint64(seg(-time.Hour).Unix())),
			Message: audio(f, "histórico", true, 5)}}}}}}})
	e.chaveTranscricao(t, "a@x.com", false)
	f.Emitir(evento("D1", jBruno, jBruno, "Bruno", audio(f, "desligada", true, 5), seg(-time.Minute)))
	time.Sleep(100 * time.Millisecond)
	if n := m.total(); n != 0 || e.fila(t, "a@x.com") != 0 {
		t.Fatalf("transcreveu %d, fila %d", n, e.fila(t, "a@x.com"))
	}
	e.chaveTranscricao(t, "a@x.com", true)
	f.Emitir(evento("L1", jBruno, jBruno, "Bruno", audio(f, "ligada", true, 5), seg(-time.Minute)))
	ate(t, "transcrição com a chave ligada", func() bool { return m.total() == 1 })
}

func TestDesligarEsvaziaAFila(t *testing.T) {
	m := &motorFalso{portao: make(chan struct{})}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	for _, id := range []string{"A1", "A2", "A3"} {
		f.Emitir(evento(id, jBruno, jBruno, "Bruno", audio(f, id, true, 5), seg(-time.Minute)))
	}
	ate(t, "primeiro áudio no motor", func() bool { return m.total() == 1 })
	e.chaveTranscricao(t, "a@x.com", false)
	m.portao <- struct{}{} // o que já estava no motor termina e não é guardado
	time.Sleep(50 * time.Millisecond)
	if n := m.total(); n != 1 || e.fila(t, "a@x.com") != 0 {
		t.Fatalf("seguiu transcrevendo: %d, fila %d", n, e.fila(t, "a@x.com"))
	}
}

func TestGetMediaTranscreveQualquerAudio(t *testing.T) {
	m := &motorFalso{}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("M1", jBruno, jBruno, "Bruno", audio(f, "letra da música", false, 200), seg(-time.Minute)))
	for range 2 {
		r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "M1", "include_content": false})
		if r["transcription"] != "letra da música" || r["success"] != true || r["note"] != nil {
			t.Fatalf("get_media = %v", r)
		}
	}
	if m.total() != 1 || f.Baixadas() != 1 {
		t.Fatalf("motor chamado %d vezes, %d downloads", m.total(), f.Baixadas())
	}
	// Pedido não vira evento: quem pediu já recebeu.
	l, _ := e.log.Depois(context.Background(), e.contaID(t, "a@x.com"), 0, registro.Filtro{Tipos: []eventos.Tipo{eventos.TipoTranscricao}})
	if len(l) != 0 {
		t.Fatalf("eventos = %v", l)
	}
	e.semSobras(t)
}

func TestGetMediaComTranscritorForaDevolveOArquivo(t *testing.T) {
	m := &motorFalso{erros: []error{transcritor.ErrIndisponivel}}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("M1", jBruno, jBruno, "Bruno", audio(f, "depois volta", false, 5), seg(-time.Minute)))
	inicio := time.Now()
	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "M1"})
	if r["success"] != true || r["content_base64"] == nil || r["transcription"] != nil || !strings.Contains(r["note"].(string), "ainda não está pronta") {
		t.Fatalf("get_media = %v", r)
	}
	if time.Since(inicio) > 5*time.Second {
		t.Fatal("segurou a resposta com o transcritor fora")
	}
	// Voltou: a fora do ar não gastou tentativa.
	ate(t, "transcrição na volta", func() bool { return e.fila(t, "a@x.com") == 0 })
	if r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "M1"}); r["transcription"] != "depois volta" {
		t.Fatalf("depois = %v", r)
	}
}

func TestTresFalhasEncerram(t *testing.T) {
	erro := errors.New("quebrou")
	m := &motorFalso{erros: []error{erro, erro, erro}}
	e := subirComTranscricao(t, m)
	f := e.parear(t, "a@x.com")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("A1", jBruno, jBruno, "Bruno", audio(f, "difícil", true, 9), seg(-time.Minute)))
	ate(t, "desistência", func() bool { return m.total() == 3 && e.fila(t, "a@x.com") == 0 })
	time.Sleep(60 * time.Millisecond)
	if m.total() != 3 {
		t.Fatalf("tentou %d vezes", m.total())
	}
	exigir(t, "falhou", texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno}), []string{"[áudio 0:09]"}, nil)
	e.semSobras(t)
	// Pedido explícito dá mais uma chance.
	if r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "A1"}); r["transcription"] != "difícil" {
		t.Fatalf("pedido depois da falha = %v", r)
	}
}
