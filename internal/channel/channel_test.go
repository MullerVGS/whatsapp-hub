package channel_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/channel"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
)

var brasilia = time.FixedZone("-03", -3*3600)

const tokenTeste = "tok-stream-teste"

// ---------------------------------------------------------------------------
// Hub falso: um /stream que segue o contrato do ticket 20.

type conexao struct {
	auth        string
	lastEventID string
}

type hubFalso struct {
	mu       sync.Mutex
	conexoes []conexao
	novaConn chan struct{}
}

// subirHub liga um servidor SSE de teste. atender recebe o número da conexão
// (0, 1, ...) e o Last-Event-ID pedido.
func subirHub(t *testing.T, atender func(n int, desde int64, w http.ResponseWriter, r *http.Request)) (*hubFalso, *httptest.Server) {
	t.Helper()
	h := &hubFalso{novaConn: make(chan struct{}, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		n := len(h.conexoes)
		h.conexoes = append(h.conexoes, conexao{auth: r.Header.Get("Authorization"), lastEventID: r.Header.Get("Last-Event-ID")})
		h.mu.Unlock()
		h.novaConn <- struct{}{}
		if r.Header.Get("Authorization") != "Bearer "+tokenTeste {
			http.Error(w, "token inválido", http.StatusUnauthorized)
			return
		}
		var desde int64
		fmt.Sscan(r.Header.Get("Last-Event-ID"), &desde)
		atender(n, desde, w, r)
	}))
	t.Cleanup(srv.Close)
	return h, srv
}

func (h *hubFalso) lista() []conexao {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]conexao(nil), h.conexoes...)
}

func (h *hubFalso) esperarConexao(t *testing.T) {
	t.Helper()
	select {
	case <-h.novaConn:
	case <-time.After(3 * time.Second):
		t.Fatal("o channel não conectou ao /stream")
	}
}

func abrirSSE(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	f := w.(http.Flusher)
	f.Flush()
	return f
}

func escrever(t *testing.T, w http.ResponseWriter, evs ...eventos.Evento) {
	for _, ev := range evs {
		q, err := eventos.Quadro(ev)
		if err != nil {
			t.Error(err)
			return
		}
		w.Write(q)
	}
	w.(http.Flusher).Flush()
}

func segurar(r *http.Request) { <-r.Context().Done() }

func msg(cursor int64, texto string) *eventos.Mensagem {
	return &eventos.Mensagem{
		Base: eventos.Base{Cursor: cursor, Tipo: eventos.TipoMensagem},
		Conversa: eventos.Conversa{
			ChatJID: "120363000000000000@g.us", ChatNome: "Tarefas", Grupo: true,
			MessageID: fmt.Sprintf("ID%d", cursor), Remetente: "Arthur", DeMim: true,
			Horario: time.Date(2026, 12, 16, 0, 22, 40, 0, brasilia),
		},
		Texto: texto,
	}
}

// ---------------------------------------------------------------------------
// Sessão falsa do Claude Code: stdin e stdout por pipes.

type bufSeguro struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *bufSeguro) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *bufSeguro) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type mensagemRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type notif struct {
	Content string            `json:"content"`
	Meta    map[string]string `json:"meta"`
}

type sessao struct {
	t      *testing.T
	stdin  *io.PipeWriter
	saida  chan mensagemRPC
	stderr *bufSeguro
	fim    chan error
	cancel context.CancelFunc
}

// abrir roda o channel como o Claude Code roda. Toda linha do stdout precisa
// ser uma mensagem JSON-RPC 2.0; qualquer outra coisa reprova o teste.
func abrir(t *testing.T, cfg channel.Config) *sessao {
	t.Helper()
	if cfg.Token == "" {
		cfg.Token = tokenTeste
	}
	if cfg.EsperaInicial == 0 {
		cfg.EsperaInicial = 20 * time.Millisecond
	}
	if cfg.EsperaMaxima == 0 {
		cfg.EsperaMaxima = 100 * time.Millisecond
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	s := &sessao{t: t, stdin: inW, saida: make(chan mensagemRPC, 100), stderr: &bufSeguro{}, fim: make(chan error, 1), cancel: cancel}
	go func() {
		err := channel.Rodar(ctx, cfg, inR, outW, s.stderr)
		outW.Close()
		s.fim <- err
	}()
	go func() {
		defer close(s.saida)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			linha := sc.Bytes()
			var m mensagemRPC
			dec := json.NewDecoder(bytes.NewReader(linha))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&m); err != nil || m.JSONRPC != "2.0" || (m.Method == "" && len(m.ID) == 0) {
				t.Errorf("stdout com algo que não é JSON-RPC: %q", linha)
				continue
			}
			s.saida <- m
		}
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		outR.Close()
	})
	return s
}

func (s *sessao) mandar(v string) {
	s.t.Helper()
	if _, err := io.WriteString(s.stdin, v+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sessao) ler() mensagemRPC {
	s.t.Helper()
	select {
	case m, ok := <-s.saida:
		if !ok {
			s.t.Fatalf("stdout fechou; stderr:\n%s", s.stderr)
		}
		return m
	case <-time.After(3 * time.Second):
		s.t.Fatalf("nada no stdout; stderr:\n%s", s.stderr)
	}
	return mensagemRPC{}
}

// iniciar faz o handshake como o Claude Code.
func (s *sessao) iniciar() {
	s.t.Helper()
	s.mandar(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`)
	if r := s.ler(); string(r.ID) != "1" || r.Error != nil {
		s.t.Fatalf("initialize: %+v", r)
	}
	s.mandar(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
}

func (s *sessao) notificacao() notif {
	s.t.Helper()
	m := s.ler()
	if m.Method != "notifications/claude/channel" {
		s.t.Fatalf("esperava notifications/claude/channel, veio %+v", m)
	}
	var n notif
	if err := json.Unmarshal(m.Params, &n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *sessao) nadaMais(d time.Duration) {
	s.t.Helper()
	select {
	case m, ok := <-s.saida:
		if ok {
			s.t.Fatalf("mensagem a mais: %+v (%s)", m, m.Params)
		}
	case <-time.After(d):
	}
}

func (s *sessao) esperarFim() error {
	s.t.Helper()
	select {
	case err := <-s.fim:
		return err
	case <-time.After(3 * time.Second):
		s.t.Fatalf("o channel não encerrou; stderr:\n%s", s.stderr)
	}
	return nil
}

// ---------------------------------------------------------------------------

func TestHandshakeDeChannel(t *testing.T) {
	hub, srv := subirHub(t, func(_ int, _ int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		segurar(r)
	})
	s := abrir(t, channel.Config{URL: srv.URL})

	// O Claude Code no runtime v2 sonda server/discover antes: tem de ser
	// recusado para cair no initialize.
	s.mandar(`{"jsonrpc":"2.0","id":0,"method":"server/discover","params":{}}`)
	if r := s.ler(); r.Error == nil || r.Error.Code != -32601 || string(r.ID) != "0" {
		t.Fatalf("server/discover: %+v", r)
	}

	// Pedindo 2026-07-28, o channel responde uma revisão anterior.
	s.mandar(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`)
	r := s.ler()
	var res struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
		ServerInfo      struct{ Name string }      `json:"serverInfo"`
		Instructions    string                     `json:"instructions"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.ProtocolVersion != "2025-11-25" {
		t.Fatalf("protocolVersion = %q", res.ProtocolVersion)
	}
	if got := string(res.Capabilities["experimental"]); got != `{"claude/channel":{}}` {
		t.Fatalf("experimental = %s", got)
	}
	if _, temTools := res.Capabilities["tools"]; temTools {
		t.Fatal("channel de mão única não declara tools")
	}
	if res.ServerInfo.Name != "whatsapp-hub" || !strings.Contains(res.Instructions, "chat_jid") {
		t.Fatalf("serverInfo/instructions: %+v", res)
	}

	// Versão conhecida é devolvida como veio.
	s.mandar(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if r := s.ler(); !strings.Contains(string(r.Result), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize 2025-06-18: %s", r.Result)
	}

	s.mandar(`{"jsonrpc":"2.0","id":"p","method":"ping"}`)
	if r := s.ler(); string(r.Result) != "{}" || string(r.ID) != `"p"` {
		t.Fatalf("ping: %+v", r)
	}
	s.mandar(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if r := s.ler(); r.Error == nil || r.Error.Code != -32601 {
		t.Fatalf("tools/list: %+v", r)
	}
	s.mandar(`isto não é json`)
	if r := s.ler(); r.Error == nil || r.Error.Code != -32700 {
		t.Fatalf("JSON inválido: %+v", r)
	}

	// Só assina o stream depois do notifications/initialized.
	time.Sleep(50 * time.Millisecond)
	if n := len(hub.lista()); n != 0 {
		t.Fatalf("conectou %d vezes antes do initialized", n)
	}
	s.mandar(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	hub.esperarConexao(t)
	if c := hub.lista()[0]; c.auth != "Bearer "+tokenTeste || c.lastEventID != "" {
		t.Fatalf("primeira conexão: %+v", c)
	}

	// stdin fechado: o channel encerra sem erro.
	s.stdin.Close()
	if err := s.esperarFim(); err != nil {
		t.Fatal(err)
	}
}

func TestEventosViramNotificacoes(t *testing.T) {
	midia := msg(2, "")
	midia.Midia = &eventos.Midia{Tipo: "documento", Nome: "EAP.pdf", Mime: "application/pdf"}
	midia.Texto = "segue"
	viaAPI := msg(3, "resposta do agente")
	viaAPI.ViaAPI = true
	individual := msg(4, strings.Repeat("a", 500))
	individual.Cortado = true
	individual.ChatJID, individual.ChatNome, individual.Grupo = "5511999999999@s.whatsapp.net", "Bruno Arruda", false
	individual.Remetente, individual.DeMim = "Bruno Arruda", false
	conv := msg(0, "").Conversa

	hub, srv := subirHub(t, func(_ int, _ int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		w.Write([]byte(": ping\n\n"))
		escrever(t, w,
			msg(1, "Migrar do Bitbucket"),
			midia,
			viaAPI,
			individual,
			&eventos.Reacao{Base: eventos.Base{Cursor: 5, Tipo: eventos.TipoReacao}, Conversa: conv, Emoji: "👍"},
			&eventos.Edicao{Base: eventos.Base{Cursor: 6, Tipo: eventos.TipoEdicao}, Conversa: conv, Texto: "Migrar do GitHub"},
			&eventos.Apagada{Base: eventos.Base{Cursor: 7, Tipo: eventos.TipoApagada}, Conversa: conv},
		)
		w.Write([]byte("id: 8\nevent: enquete\ndata: {\"cursor\":8,\"tipo\":\"enquete\"}\n\n"))
		w.Write([]byte("id: 9\nevent: mensagem\ndata: {quebrado\n\n"))
		escrever(t, w, &eventos.Sessao{Base: eventos.Base{Cursor: 10, Tipo: eventos.TipoSessao}, Estado: eventos.Desconectado, Horario: time.Date(2026, 12, 16, 1, 5, 0, 0, brasilia)},
			&eventos.Transcricao{Base: eventos.Base{Cursor: 11, Tipo: eventos.TipoTranscricao}, Conversa: conv, Texto: "compra café"},
			&eventos.Transcricao{Base: eventos.Base{Cursor: 12, Tipo: eventos.TipoTranscricao}, Conversa: conv})
		segurar(r)
	})
	s := abrir(t, channel.Config{URL: srv.URL})
	s.iniciar()
	hub.esperarConexao(t)

	metaGrupo := func(id, tipo string) map[string]string {
		return map[string]string{
			"tipo": tipo, "chat_jid": "120363000000000000@g.us", "chat_nome": "Tarefas",
			"message_id": id, "remetente": "Arthur", "horario": "2026-12-16T00:22:40-03:00",
		}
	}
	metaCortada := map[string]string{
		"tipo": "mensagem", "chat_jid": "5511999999999@s.whatsapp.net", "chat_nome": "Bruno Arruda",
		"message_id": "ID4", "remetente": "Bruno Arruda", "horario": "2026-12-16T00:22:40-03:00", "cortado": "true",
	}
	reacao := metaGrupo("ID0", "reacao")
	reacao["emoji"] = "👍"
	want := []notif{
		{"[Tarefas] Arthur, 00:22: Migrar do Bitbucket", metaGrupo("ID1", "mensagem")},
		{"[Tarefas] Arthur, 00:22: [documento: EAP.pdf] segue", metaGrupo("ID2", "mensagem")},
		// cursor 3 é via_api: não aparece.
		{"[Bruno Arruda] 00:22: " + strings.Repeat("a", 500) + "…", metaCortada},
		{"[Tarefas] Arthur reagiu 👍, 00:22", reacao},
		{"[Tarefas] Arthur editou, 00:22: Migrar do GitHub", metaGrupo("ID0", "edicao")},
		{"[Tarefas] Arthur apagou uma mensagem, 00:22", metaGrupo("ID0", "apagada")},
		// 8 (tipo desconhecido) e 9 (JSON quebrado) são pulados.
		{"Aviso do whatsapp-hub: WhatsApp desconectado, 01:05", map[string]string{"tipo": "sessao", "estado": "desconectado", "horario": "2026-12-16T01:05:00-03:00"}},
		{"[Tarefas] Arthur, 00:22: [áudio transcrito] compra café", metaGrupo("ID0", "transcricao")},
		{"[Tarefas] Arthur, 00:22: [áudio sem fala]", metaGrupo("ID0", "transcricao")},
	}
	for i, w := range want {
		if got := s.notificacao(); !reflect.DeepEqual(got, w) {
			t.Fatalf("notificação %d:\n%#v\nquero:\n%#v", i, got, w)
		}
	}
	s.nadaMais(100 * time.Millisecond)

	// Logs sem conteúdo de mensagem nem identificação de chat ou pessoa.
	logs := s.stderr.String()
	for _, proibido := range []string{"Migrar", "Bitbucket", "Arthur", "Tarefas", "Bruno", "120363", "5511", "EAP.pdf", "segue", "agente", tokenTeste} {
		if strings.Contains(logs, proibido) {
			t.Fatalf("stderr contém %q:\n%s", proibido, logs)
		}
	}
	if !strings.Contains(logs, "evento entregue") {
		t.Fatalf("stderr sem os logs esperados:\n%s", logs)
	}
}

func TestViaAPIIncluidoQuandoPedido(t *testing.T) {
	ev := msg(1, "resposta do agente")
	ev.ViaAPI = true
	hub, srv := subirHub(t, func(_ int, _ int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		escrever(t, w, ev)
		segurar(r)
	})
	s := abrir(t, channel.Config{URL: srv.URL, IncluirViaAPI: true})
	s.iniciar()
	hub.esperarConexao(t)
	if n := s.notificacao(); n.Content != "[Tarefas] Arthur, 00:22: resposta do agente" {
		t.Fatalf("via_api incluído: %+v", n)
	}
}

// O stream cai no meio de um quadro; o channel reconecta com Last-Event-ID e
// entrega cada evento uma vez, mesmo com o hub reenviando o último.
func TestRetomadaSemPerderNemRepetir(t *testing.T) {
	hub, srv := subirHub(t, func(n int, desde int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		switch n {
		case 0:
			escrever(t, w, msg(1, "um"), msg(2, "dois"), msg(3, "três"))
			// Metade do quadro 4 e a conexão cai sem fechar direito.
			q, _ := eventos.Quadro(msg(4, "quatro"))
			w.Write(q[:len(q)-10])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		default:
			// Hub desleixado: reenvia a partir do cursor pedido, inclusive.
			for c := desde; c <= 5; c++ {
				escrever(t, w, msg(c, fmt.Sprint("evento ", c)))
			}
			segurar(r)
		}
	})
	s := abrir(t, channel.Config{URL: srv.URL})
	s.iniciar()

	var vistos []string
	for range 5 {
		vistos = append(vistos, s.notificacao().Meta["message_id"])
	}
	if want := []string{"ID1", "ID2", "ID3", "ID4", "ID5"}; !reflect.DeepEqual(vistos, want) {
		t.Fatalf("entregues %v, quero %v", vistos, want)
	}
	s.nadaMais(150 * time.Millisecond)

	conns := hub.lista()
	if len(conns) != 2 {
		t.Fatalf("%d conexões, quero 2", len(conns))
	}
	if conns[1].lastEventID != "3" {
		t.Fatalf("Last-Event-ID na retomada = %q, quero 3", conns[1].lastEventID)
	}
}

// Sem nenhuma linha (nem ping) dentro do limite, a conexão é dada por morta.
func TestSilencioReconecta(t *testing.T) {
	hub, srv := subirHub(t, func(n int, _ int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		if n == 0 {
			segurar(r) // nem ping
			return
		}
		escrever(t, w, msg(1, "depois do silêncio"))
		segurar(r)
	})
	s := abrir(t, channel.Config{URL: srv.URL, Silencio: 150 * time.Millisecond})
	s.iniciar()
	if n := s.notificacao(); n.Meta["message_id"] != "ID1" {
		t.Fatalf("depois do silêncio: %+v", n)
	}
	if len(hub.lista()) != 2 {
		t.Fatalf("conexões: %d", len(hub.lista()))
	}
	if !strings.Contains(s.stderr.String(), "nem ping") {
		t.Fatalf("stderr não explica a queda:\n%s", s.stderr)
	}
}

func TestErroPassageiroTentaDeNovo(t *testing.T) {
	hub, srv := subirHub(t, func(n int, _ int64, w http.ResponseWriter, r *http.Request) {
		if n < 2 {
			http.Error(w, "fora", http.StatusBadGateway)
			return
		}
		abrirSSE(w)
		escrever(t, w, msg(1, "voltou"))
		segurar(r)
	})
	s := abrir(t, channel.Config{URL: srv.URL})
	s.iniciar()
	if n := s.notificacao(); n.Meta["message_id"] != "ID1" {
		t.Fatalf("%+v", n)
	}
	if len(hub.lista()) != 3 {
		t.Fatalf("conexões: %d", len(hub.lista()))
	}
}

func TestTokenRecusadoEncerra(t *testing.T) {
	hub, srv := subirHub(t, func(int, int64, http.ResponseWriter, *http.Request) {})
	s := abrir(t, channel.Config{URL: srv.URL, Token: "revogado"})
	s.iniciar()

	n := s.notificacao()
	if n.Meta["tipo"] != "channel" || !strings.Contains(n.Content, "recusou o token") {
		t.Fatalf("aviso na sessão: %+v", n)
	}
	err := s.esperarFim()
	if !errors.Is(err, channel.ErrTokenRecusado) {
		t.Fatalf("erro = %v", err)
	}
	logs := s.stderr.String()
	if !strings.Contains(logs, "whatsapp-hub channel: o hub recusou o token de stream (HTTP 401)") || !strings.Contains(logs, "HUB_STREAM_TOKEN") {
		t.Fatalf("stderr sem mensagem clara:\n%s", logs)
	}
	if strings.Contains(logs, "revogado") {
		t.Fatal("stderr vazou o token")
	}
	time.Sleep(100 * time.Millisecond)
	if c := len(hub.lista()); c != 1 {
		t.Fatalf("tentou %d vezes; 401 não se tenta de novo", c)
	}
}

func TestRedirecionamentoDoSSOEncerra(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>login</html>"))
	}))
	t.Cleanup(srv.Close)
	s := abrir(t, channel.Config{URL: srv.URL})
	s.iniciar()
	s.notificacao()
	if err := s.esperarFim(); err == nil {
		t.Fatal("redirecionamento deveria encerrar")
	}
	if !strings.Contains(s.stderr.String(), "redirecionou (HTTP 302)") {
		t.Fatalf("stderr:\n%s", s.stderr)
	}
}

func TestRespostaQueNaoESSEEncerra(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>outra coisa</html>"))
	}))
	t.Cleanup(srv.Close)
	s := abrir(t, channel.Config{URL: srv.URL})
	s.iniciar()
	s.notificacao()
	if err := s.esperarFim(); err == nil {
		t.Fatal("resposta que não é SSE deveria encerrar")
	}
	if !strings.Contains(s.stderr.String(), "text/event-stream") {
		t.Fatalf("stderr:\n%s", s.stderr)
	}
}

// Com HUB_CURSOR_FILE, o cursor sobrevive a reiniciar o channel.
func TestCursorEmArquivoRetomaDepoisDeReiniciar(t *testing.T) {
	arquivo := filepath.Join(t.TempDir(), "estado", "cursor") // diretório ainda não existe
	hub, srv := subirHub(t, func(_ int, desde int64, w http.ResponseWriter, r *http.Request) {
		abrirSSE(w)
		for c := desde + 1; c <= desde+2; c++ {
			escrever(t, w, msg(c, "x"))
		}
		segurar(r)
	})

	s := abrir(t, channel.Config{URL: srv.URL, ArquivoCursor: arquivo})
	s.iniciar()
	s.notificacao()
	s.notificacao()
	s.cancel()
	s.esperarFim()
	b, err := os.ReadFile(arquivo)
	if err != nil || strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("arquivo do cursor: %q, %v", b, err)
	}

	s2 := abrir(t, channel.Config{URL: srv.URL, ArquivoCursor: arquivo})
	s2.iniciar()
	if n := s2.notificacao(); n.Meta["message_id"] != "ID3" {
		t.Fatalf("depois de reiniciar: %+v", n)
	}
	conns := hub.lista()
	if conns[len(conns)-1].lastEventID != "2" {
		t.Fatalf("Last-Event-ID ao reiniciar = %q", conns[len(conns)-1].lastEventID)
	}
}

func TestConfigDoAmbiente(t *testing.T) {
	amb := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if _, err := channel.DoAmbiente(amb(nil)); err == nil || !strings.Contains(err.Error(), "HUB_URL, HUB_STREAM_TOKEN") {
		t.Fatalf("sem variáveis: %v", err)
	}
	if _, err := channel.DoAmbiente(amb(map[string]string{"HUB_URL": "http://hub.exemplo.com", "HUB_STREAM_TOKEN": "t"})); err == nil {
		t.Fatal("http fora do localhost deveria ser recusado")
	}
	cfg, err := channel.DoAmbiente(amb(map[string]string{
		"HUB_URL": "https://hub.exemplo.com/", "HUB_STREAM_TOKEN": " t ", "HUB_CURSOR_FILE": "/tmp/c", "HUB_INCLUIR_VIA_API": "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "https://hub.exemplo.com" || cfg.Token != "t" || cfg.ArquivoCursor != "/tmp/c" || !cfg.IncluirViaAPI {
		t.Fatalf("%+v", cfg)
	}
	if _, err := channel.DoAmbiente(amb(map[string]string{"HUB_URL": "http://127.0.0.1:8080", "HUB_STREAM_TOKEN": "t"})); err != nil {
		t.Fatalf("http local: %v", err)
	}
}
