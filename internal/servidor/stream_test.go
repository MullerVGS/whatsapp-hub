package servidor_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/channel"
	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
)

var (
	jTarefas = types.NewJID("120363000000000099", types.GroupServer)
	jOutro   = types.NewJID("120363000000000098", types.GroupServer)
)

// subirHubComStream liga o serviço como o main: ingestão e gerente gravando
// no log de eventos, e /stream com o ping dado.
func subirHubComStream(t *testing.T, ping time.Duration) *hub {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := stream.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tokens.Fechar() })
	falsos := sessoes.NovosFalsos()
	g := sessoes.NovoGerente(store, falsos.Fabrica(), nil)
	g.BackoffMin, g.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	g.EsperaConexao, g.EsperaCodigo, g.VerificarACada = time.Second, time.Second, 20*time.Millisecond
	bancos := mensagens.NovosBancos(store.Pasta)
	chaves := cifrateste.Cifrar(t, store, bancos)
	log := registro.Novo(bancos, registro.Opcoes{})
	ing := ingestao.Novo(bancos, nil)
	ing.Registro = log
	ing.Ligar(g)
	log.Ligar(g)
	if err := g.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := &hub{
		srv: httptest.NewServer(servidor.Novo(servidor.Opcoes{
			Contas: store, Gerente: g, Mensagens: bancos, Eventos: log, Stream: tokens, PingStream: ping,
		})),
		dataDir: dir, store: store, falsos: falsos, gerente: g, bancos: bancos, ing: ing, chaves: chaves,
	}
	t.Cleanup(h.parar)
	return h
}

// comConversas pareia a conta e cria as conversas Tarefas e Outro, com uma
// mensagem em cada (para aparecerem na escolha do token).
func comConversas(t *testing.T, h *hub, email string) *sessoes.Falso {
	t.Helper()
	f := h.pareada(t, email)
	f.DefinirGrupo(jTarefas, "Tarefas")
	f.DefinirGrupo(jOutro, "Outro grupo")
	f.Emitir(evTexto("T0", jTarefas, jBruno, false, "Bruno", "primeira de Tarefas", time.Now().Add(-time.Hour)))
	f.Emitir(evTexto("O0", jOutro, jBruno, false, "Bruno", "primeira de Outro", time.Now().Add(-time.Hour)))
	esperar(t, "as conversas entrarem", func() bool {
		b, err := h.bancos.Da(h.contaID(t, email))
		if err != nil {
			return false
		}
		l, err := b.ListarChats(context.Background(), mensagens.FiltroChats{})
		return err == nil && len(l) >= 2
	})
	return f
}

func esperar(t *testing.T, oque string, ok func() bool) {
	t.Helper()
	limite := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(limite) {
			t.Fatalf("esperei %s e não aconteceu", oque)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var reToken = regexp.MustCompile(`hub_st_[A-Za-z0-9_-]{20,}`)

// criarToken cria pelo painel um token com as conversas dadas e devolve o
// valor mostrado uma vez.
func criarToken(t *testing.T, h *hub, email, nome string, chats ...types.JID) string {
	t.Helper()
	form := url.Values{"nome": {nome}}
	for _, c := range chats {
		form.Add("chat", c.String())
	}
	st, corpo := h.req(t, "POST", "/ajustes/tokens", email, form, htmx)
	if st != http.StatusOK {
		t.Fatalf("criar token = %d: %s", st, corpo)
	}
	if !strings.Contains(corpo, "copie agora, ele não aparece de novo") {
		t.Fatalf("o token novo não veio com o aviso:\n%s", corpo)
	}
	valor := reToken.FindString(corpo)
	if valor == "" {
		t.Fatalf("o valor do token não apareceu:\n%s", corpo)
	}
	if !strings.Contains(corpo, `data-copiar="`+valor+`"`) {
		t.Fatalf("o valor do token não tem botão de copiar:\n%s", corpo)
	}
	return valor
}

// ---------------------------------------------------------------------------
// Cliente SSE de teste.

type quadro struct {
	ID, Event, Data string
	Comentario      string
}

type conexaoSSE struct {
	resp    *http.Response
	quadros chan quadro
	fim     chan struct{}
}

func conectar(t *testing.T, h *hub, token, lastEventID string, cab map[string]string) *conexaoSSE {
	t.Helper()
	c, st, corpo := tentarConectar(t, h, token, lastEventID, cab)
	if c == nil {
		t.Fatalf("/stream = %d: %s", st, corpo)
	}
	return c
}

func tentarConectar(t *testing.T, h *hub, token, lastEventID string, cab map[string]string) (*conexaoSSE, int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", h.srv.URL+"/stream", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		return nil, resp.StatusCode, string(b)
	}
	c := &conexaoSSE{resp: resp, quadros: make(chan quadro, 100), fim: make(chan struct{})}
	go func() {
		defer close(c.fim)
		sc := bufio.NewScanner(resp.Body)
		var q quadro
		for sc.Scan() {
			l := sc.Text()
			switch {
			case l == "":
				if q != (quadro{}) {
					c.quadros <- q
				}
				q = quadro{}
			case strings.HasPrefix(l, ":"):
				q.Comentario = strings.TrimSpace(strings.TrimPrefix(l, ":"))
			default:
				k, v, _ := strings.Cut(l, ": ")
				switch k {
				case "id":
					q.ID = v
				case "event":
					q.Event = v
				case "data":
					q.Data = v
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
	})
	return c, resp.StatusCode, ""
}

// proximoEvento devolve o próximo quadro com dados, pulando comentários e os
// eventos de sessão (que passam por qualquer filtro de chats).
func (c *conexaoSSE) proximoEvento(t *testing.T) (quadro, map[string]any) {
	t.Helper()
	for {
		select {
		case q := <-c.quadros:
			if q.Data == "" || q.Event == string(eventos.TipoSessao) {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(q.Data), &m); err != nil {
				t.Fatalf("data não é JSON: %q", q.Data)
			}
			if fmt.Sprint(m["cursor"]) != q.ID {
				t.Fatalf("id %s diferente do cursor %v", q.ID, m["cursor"])
			}
			return q, m
		case <-c.fim:
			t.Fatal("o stream fechou")
		case <-time.After(3 * time.Second):
			t.Fatal("nenhum evento chegou")
		}
	}
}

func (c *conexaoSSE) nadaMais(t *testing.T, d time.Duration) {
	t.Helper()
	limite := time.After(d)
	for {
		select {
		case q := <-c.quadros:
			if q.Data != "" && q.Event != string(eventos.TipoSessao) {
				t.Fatalf("evento a mais: %+v", q)
			}
		case <-limite:
			return
		}
	}
}

// ---------------------------------------------------------------------------

func TestStreamCabecalhosEFiltroDeChats(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC do Arthur", jTarefas)

	c := conectar(t, h, tok, "", nil)
	cab := c.resp.Header
	if cab.Get("Content-Type") != "text/event-stream" || !strings.Contains(cab.Get("Cache-Control"), "no-cache") ||
		!strings.Contains(cab.Get("Cache-Control"), "no-transform") || cab.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("cabeçalhos: %v", cab)
	}

	f.Emitir(evTexto("B1", jOutro, jBruno, false, "Bruno", "fora do token", time.Now()))
	f.Emitir(evTexto("A1", jTarefas, jBruno, false, "Bruno", "Migrar do Bitbucket", time.Now()))
	q, m := c.proximoEvento(t)
	if q.Event != "mensagem" || m["chat_jid"] != jTarefas.String() || m["chat_nome"] != "Tarefas" ||
		m["message_id"] != "A1" || m["texto"] != "Migrar do Bitbucket" {
		t.Fatalf("evento: %+v %v", q, m)
	}
	c.nadaMais(t, 150*time.Millisecond)
}

func TestStreamSemLastEventIDSoNovosEComRetomada(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC", jTarefas)

	// T0 é de antes da conexão: sem Last-Event-ID não volta.
	c := conectar(t, h, tok, "", nil)
	f.Emitir(evTexto("A1", jTarefas, jBruno, false, "Bruno", "um", time.Now()))
	f.Emitir(evTexto("A2", jTarefas, jBruno, false, "Bruno", "dois", time.Now()))
	q1, m1 := c.proximoEvento(t)
	q2, m2 := c.proximoEvento(t)
	if m1["message_id"] != "A1" || m2["message_id"] != "A2" {
		t.Fatalf("esperava só A1 e A2: %v %v", m1, m2)
	}
	c.nadaMais(t, 100*time.Millisecond)
	c.resp.Body.Close()

	// Caído: chega a 3 (e uma de fora do token, que vira buraco no cursor).
	f.Emitir(evTexto("A3", jTarefas, jBruno, false, "Bruno", "três", time.Now()))
	f.Emitir(evTexto("B1", jOutro, jBruno, false, "Bruno", "fora", time.Now()))
	f.Emitir(evTexto("A4", jTarefas, jBruno, false, "Bruno", "quatro", time.Now()))
	esperar(t, "A4 no log", func() bool {
		_, err := h.banco(t, "a@x.com").Mensagem(context.Background(), jTarefas.String(), "A4")
		return err == nil
	})

	c2 := conectar(t, h, tok, q2.ID, nil)
	q3, m3 := c2.proximoEvento(t)
	q4, m4 := c2.proximoEvento(t)
	if m3["message_id"] != "A3" || m4["message_id"] != "A4" {
		t.Fatalf("retomada: %v %v", m3, m4)
	}
	var n1, n2, n3, n4 int
	fmt.Sscan(q1.ID, &n1)
	fmt.Sscan(q2.ID, &n2)
	fmt.Sscan(q3.ID, &n3)
	fmt.Sscan(q4.ID, &n4)
	if !(n1 < n2 && n2 < n3 && n3 < n4) {
		t.Fatalf("cursores fora de ordem: %d %d %d %d", n1, n2, n3, n4)
	}
	if n4-n3 < 2 {
		t.Fatalf("o evento de fora do token devia deixar um buraco: %d → %d", n3, n4)
	}
	c2.nadaMais(t, 100*time.Millisecond)

	// Last-Event-ID 0 (mais velho que tudo): começa do mais antigo que houver.
	c3 := conectar(t, h, tok, "0", nil)
	if _, m := c3.proximoEvento(t); m["message_id"] != "T0" {
		t.Fatalf("do começo devia vir T0: %v", m)
	}

	// Last-Event-ID que não é cursor: 400.
	if c, st, _ := tentarConectar(t, h, tok, "abc", nil); c != nil || st != http.StatusBadRequest {
		t.Fatalf("Last-Event-ID inválido = %d", st)
	}
}

func TestStreamPing(t *testing.T) {
	h := subirHubComStream(t, 40*time.Millisecond)
	comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC", jTarefas)
	c := conectar(t, h, tok, "", nil)
	limite := time.After(2 * time.Second)
	for {
		select {
		case q := <-c.quadros:
			if q.Comentario == "ping" && q.Data == "" {
				return
			}
		case <-limite:
			t.Fatal("nenhum : ping")
		}
	}
}

func TestStreamRevogadoECortadoNaHora(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC do Arthur", jTarefas)
	c := conectar(t, h, tok, "", nil)

	// Em uso agora, nos dois lugares do painel.
	esperar(t, "em uso agora", func() bool {
		return strings.Contains(h.pagina(t, "/ajustes", "a@x.com"), "em uso agora")
	})
	agentes := h.pagina(t, "/agentes", "a@x.com")
	deve(t, agentes, "PC do Arthur", "Token de stream · Tarefas", "em uso agora")
	id := regexp.MustCompile(`data-token="([^"]+)"`).FindStringSubmatch(agentes)[1]

	// Outra conta não revoga.
	if st, _ := h.req(t, "POST", "/ajustes/tokens/revogar", "b@x.com", url.Values{"id": {id}}, htmx); st != http.StatusOK {
		t.Fatalf("revogar de outra conta = %d", st)
	}
	f.Emitir(evTexto("A1", jTarefas, jBruno, false, "Bruno", "ainda vale", time.Now()))
	c.proximoEvento(t)

	st, corpo := h.req(t, "POST", "/ajustes/tokens/revogar", "a@x.com", url.Values{"id": {id}},
		map[string]string{"HX-Request": "true", "HX-Target": "com-acesso"})
	if st != http.StatusOK || !strings.Contains(corpo, "Com acesso") || strings.Contains(corpo, "PC do Arthur") {
		t.Fatalf("revogar por Agentes = %d:\n%s", st, corpo)
	}
	select {
	case <-c.fim:
	case <-time.After(time.Second):
		t.Fatal("a conexão aberta não caiu ao revogar")
	}
	if c, st, _ := tentarConectar(t, h, tok, "", nil); c != nil || st != http.StatusUnauthorized {
		t.Fatalf("token revogado = %d", st)
	}
	naoDeve(t, h.pagina(t, "/ajustes", "a@x.com"), "PC do Arthur")
}

func TestStreamIgnoraRemoteEmail(t *testing.T) {
	h := subirHubComStream(t, 0)
	fa := comConversas(t, h, "a@x.com")
	tokA := criarToken(t, h, "a@x.com", "PC", jTarefas)
	comConversas(t, h, "b@x.com")

	// Sem token, o Remote-Email não abre nada.
	if c, st, _ := tentarConectar(t, h, "", "", map[string]string{"Remote-Email": "a@x.com"}); c != nil || st != http.StatusUnauthorized {
		t.Fatalf("só com Remote-Email = %d", st)
	}
	// Token que não é de stream (sem o prefixo) e lixo: 401.
	for _, ruim := range []string{"abc", "hub_st_naoexiste"} {
		if c, st, _ := tentarConectar(t, h, ruim, "", nil); c != nil || st != http.StatusUnauthorized {
			t.Fatalf("token %q = %d", ruim, st)
		}
	}
	// Token de A com o Remote-Email de B: vale a conta do token.
	c := conectar(t, h, tokA, "", map[string]string{"Remote-Email": "b@x.com"})
	h.falsos.Da(h.contaID(t, "b@x.com")).Emitir(evTexto("BB", jTarefas, jBruno, false, "Bruno", "de B", time.Now()))
	fa.Emitir(evTexto("AA", jTarefas, jBruno, false, "Bruno", "de A", time.Now()))
	if _, m := c.proximoEvento(t); m["message_id"] != "AA" {
		t.Fatalf("veio evento de outra conta: %v", m)
	}
	c.nadaMais(t, 100*time.Millisecond)
}

func TestTokensDeStreamNoPainel(t *testing.T) {
	h := subirHubComStream(t, 0)
	comConversas(t, h, "a@x.com")

	ajustes := h.pagina(t, "/ajustes", "a@x.com")
	deve(t, ajustes, "Tokens de stream", "Nenhum token criado", "Novo token", `value="`+jTarefas.String()+`"`, "Outro grupo")

	// Sem conversa e sem nome: recusa com o motivo e mantém o formulário.
	_, corpo := h.req(t, "POST", "/ajustes/tokens", "a@x.com", url.Values{"nome": {"PC"}}, htmx)
	deve(t, html.UnescapeString(corpo), "Escolha ao menos uma conversa.")
	_, corpo = h.req(t, "POST", "/ajustes/tokens", "a@x.com", url.Values{"chat": {jTarefas.String()}}, htmx)
	deve(t, html.UnescapeString(corpo), "Dê um nome ao token")
	// Conversa que a conta não tem não conta.
	_, corpo = h.req(t, "POST", "/ajustes/tokens", "a@x.com", url.Values{"nome": {"PC"}, "chat": {"999@g.us"}}, htmx)
	deve(t, html.UnescapeString(corpo), "Escolha ao menos uma conversa.")
	// POST de outro site é recusado.
	if st, _ := h.req(t, "POST", "/ajustes/tokens", "a@x.com", url.Values{"nome": {"PC"}, "chat": {jTarefas.String()}},
		map[string]string{"Origin": "https://malicioso.exemplo"}); st != http.StatusForbidden {
		t.Fatalf("POST de outra origem = %d", st)
	}

	valor := criarToken(t, h, "a@x.com", "PC do Arthur", jTarefas, jOutro)
	if !strings.HasPrefix(valor, stream.Prefixo) {
		t.Fatalf("valor sem prefixo: %s", valor)
	}
	// Depois da criação o valor não aparece mais; a lista mostra nome, chats e uso.
	ajustes = h.pagina(t, "/ajustes", "a@x.com")
	naoDeve(t, ajustes, valor, "Nenhum token criado")
	deve(t, ajustes, "PC do Arthur", "Tarefas, Outro grupo", "criado em", "nunca usado", "Revogar")
	// Outra conta não vê.
	naoDeve(t, h.pagina(t, "/ajustes", "b@x.com"), "PC do Arthur")

	// No hub.db só o hash.
	db, err := os.ReadFile(filepath.Join(h.dataDir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := os.ReadFile(filepath.Join(h.dataDir, "hub.db-wal"))
	if bytes.Contains(db, []byte(valor)) || bytes.Contains(wal, []byte(valor)) {
		t.Fatal("o valor do token está no hub.db")
	}
	if !bytes.Contains(append(db, wal...), []byte(stream.Hash(valor))) {
		t.Fatal("o hash do token não está no hub.db")
	}

	// Revogar por Ajustes sem htmx volta para Ajustes.
	id := regexp.MustCompile(`data-token="([^"]+)"`).FindStringSubmatch(ajustes)[1]
	req, _ := http.NewRequest("POST", h.srv.URL+"/ajustes/tokens/revogar", strings.NewReader(url.Values{"id": {id}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", "a@x.com")
	cli := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/ajustes") {
		t.Fatalf("revogar sem htmx = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	deve(t, h.pagina(t, "/ajustes", "a@x.com"), "Nenhum token criado")
}

// ---------------------------------------------------------------------------
// Ponta a ponta: o channel de verdade ligado ao /stream deste hub.

type linhaRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type bufTrava struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *bufTrava) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *bufTrava) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestChannelPontaAPontaComOStream(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "Claude Code", jTarefas)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	stderr := &bufTrava{}
	ctx, cancel := context.WithCancel(context.Background())
	fim := make(chan error, 1)
	go func() {
		err := channel.Rodar(ctx, channel.Config{
			URL: h.srv.URL, Token: tok, EsperaInicial: 20 * time.Millisecond, EsperaMaxima: 100 * time.Millisecond,
		}, inR, outW, stderr)
		outW.Close()
		fim <- err
	}()
	saida := make(chan linhaRPC, 100)
	go func() {
		defer close(saida)
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m linhaRPC
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil || m.JSONRPC != "2.0" {
				t.Errorf("stdout com algo que não é JSON-RPC: %q", sc.Bytes())
				continue
			}
			saida <- m
		}
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		outR.Close()
	})
	mandar := func(s string) {
		if _, err := io.WriteString(inW, s+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	ler := func() linhaRPC {
		t.Helper()
		select {
		case m, ok := <-saida:
			if !ok {
				t.Fatalf("stdout fechou; stderr:\n%s", stderr)
			}
			return m
		case <-time.After(3 * time.Second):
			t.Fatalf("nada no stdout; stderr:\n%s", stderr)
		}
		return linhaRPC{}
	}
	type notif struct {
		Content string            `json:"content"`
		Meta    map[string]string `json:"meta"`
	}
	notificacao := func() notif {
		t.Helper()
		m := ler()
		if m.Method != "notifications/claude/channel" {
			t.Fatalf("esperava notifications/claude/channel: %+v", m)
		}
		var n notif
		if err := json.Unmarshal(m.Params, &n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	mandar(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`)
	if r := ler(); string(r.ID) != "1" || !strings.Contains(string(r.Result), `"claude/channel"`) {
		t.Fatalf("initialize: %+v", r)
	}
	mandar(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// Sem Last-Event-ID, o stream só manda o que chega depois da conexão.
	esperar(t, "o stream conectar", func() bool { return strings.Contains(stderr.String(), "stream conectado") })

	// O channel conecta (o painel mostra "em uso agora") e só depois a mensagem chega.
	esperar(t, "o channel conectar", func() bool {
		return strings.Contains(h.pagina(t, "/ajustes", "a@x.com"), "em uso agora")
	})
	quando := time.Date(2026, 12, 16, 3, 22, 40, 0, time.UTC) // 00:22 em Brasília
	f.Emitir(evTexto("OUT", jOutro, jBruno, false, "Bruno", "não é do token", quando))
	f.Emitir(evTexto("TAR1", jTarefas, jBruno, false, "Bruno", "Migrar do Bitbucket", quando))

	n := notificacao()
	if n.Content != "[Tarefas] Bruno, 00:22: Migrar do Bitbucket" {
		t.Fatalf("content = %q", n.Content)
	}
	quero := map[string]string{"tipo": "mensagem", "chat_jid": jTarefas.String(), "chat_nome": "Tarefas", "message_id": "TAR1", "remetente": "Bruno"}
	for k, v := range quero {
		if n.Meta[k] != v {
			t.Fatalf("meta[%s] = %q, quero %q (%v)", k, n.Meta[k], v, n.Meta)
		}
	}
	if !strings.HasPrefix(n.Meta["horario"], "2026-12-16T00:22:40-03:00") {
		t.Fatalf("horario = %q", n.Meta["horario"])
	}

	// Revogado no painel: o channel cai, recebe 401 na volta e para com aviso.
	ajustes := h.pagina(t, "/ajustes", "a@x.com")
	id := regexp.MustCompile(`data-token="([^"]+)"`).FindStringSubmatch(ajustes)[1]
	if st, _ := h.req(t, "POST", "/ajustes/tokens/revogar", "a@x.com", url.Values{"id": {id}}, htmx); st != http.StatusOK {
		t.Fatalf("revogar = %d", st)
	}
	if n := notificacao(); n.Meta["tipo"] != "channel" || n.Meta["estado"] != "parado" {
		t.Fatalf("esperava o aviso de channel parado: %+v", n)
	}
	select {
	case err := <-fim:
		if err == nil {
			t.Fatal("o channel devia encerrar com erro")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("o channel não parou; stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr.String(), "recusou") {
		t.Fatalf("stderr sem a explicação:\n%s", stderr)
	}
	if strings.Contains(stderr.String(), "Migrar do Bitbucket") || strings.Contains(stderr.String(), tok) {
		t.Fatalf("stderr com conteúdo ou token:\n%s", stderr)
	}
}
