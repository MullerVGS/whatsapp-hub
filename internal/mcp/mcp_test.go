package mcp_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const callbackClaude = "https://claude.ai/api/mcp/auth_callback"

const (
	bruno   = "5527900000001@s.whatsapp.net"
	ana     = "5527900000002@s.whatsapp.net"
	tarefas = "120363000000000001@g.us"
	velho   = "5527900000003@s.whatsapp.net"
	vazio   = "5527900000004@s.whatsapp.net"
	deB     = "5527900000009@s.whatsapp.net"
)

// logSeguro é um buffer de log que aguenta escrita concorrente.
type logSeguro struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logSeguro) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logSeguro) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type ambiente struct {
	srv    *httptest.Server
	auth   *oauth.Servico
	contas *contas.Store
	bancos *mensagens.Bancos
	chaves *cifrateste.Chaves // nil fora da rodada cifrada
	logs   *logSeguro
	http   *http.Client
	falsos *sessoes.Falsos
	ger    *sessoes.Gerente
	// relogio e rede comandam o pacote arquivos (links e send_file por URL).
	relogio *relogio
	rede    *redeTeste
}

// subir liga o serviço como em produção (servidor.Novo com OAuth e
// mensagens), num diretório temporário.
func subir(t *testing.T) *ambiente { return subirCom(t, nil) }

// subirCom é subir com os limites do pacote arquivos ajustados por ajustar.
func subirCom(t *testing.T, ajustar func(*arquivos.Opcoes)) *ambiente {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	a := &ambiente{contas: store, logs: &logSeguro{}, bancos: mensagens.NovosBancos(store.Pasta)}
	a.chaves = cifrateste.Cifrar(t, store, a.bancos)
	t.Cleanup(func() { a.bancos.Fechar() })

	a.srv = httptest.NewUnstartedServer(nil)
	a.srv.Start()
	t.Cleanup(a.srv.Close)

	log := slog.New(slog.NewTextHandler(a.logs, nil))
	a.auth, err = oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: a.srv.URL, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.auth.Fechar() })
	a.falsos = sessoes.NovosFalsos()
	a.ger = sessoes.NovoGerente(store, a.falsos.Fabrica(), log)
	a.ger.BackoffMin, a.ger.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	a.ger.EsperaConexao, a.ger.VerificarACada = time.Second, 20*time.Millisecond
	t.Cleanup(a.ger.Parar)
	a.relogio, a.rede = &relogio{}, &redeTeste{}
	oa := arquivos.Opcoes{Pasta: store.Pasta, Log: log, Agora: a.relogio.agora,
		IPPermitido: a.rede.permitido, Resolver: a.rede.resolver}
	if ajustar != nil {
		ajustar(&oa)
	}
	a.srv.Config.Handler = servidor.Novo(servidor.Opcoes{
		Contas: store, Gerente: a.ger, Log: log, OAuth: a.auth, Mensagens: a.bancos, Versao: "teste",
		Arquivos: arquivos.Novo(oa),
	})
	a.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return a
}

func (a *ambiente) banco(t *testing.T, email string) (*mensagens.Banco, contas.Conta) {
	t.Helper()
	c, err := a.contas.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	b, err := a.bancos.Da(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a.chaves.Banco(c.ID, b), c
}

func brt(dia, hora, min int) time.Time {
	return time.Date(2026, 12, dia, hora, min, 0, 0, mensagens.Brasilia)
}

var longa = "Boa noite, Bruno, vou incrementar " + strings.Repeat("á", 1240)

// povoar monta as conversas de A e de B.
func (a *ambiente) povoar(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	b, _ := a.banco(t, "a@x.com")
	grava := func(jid, nome string, msgs ...mensagens.Mensagem) {
		t.Helper()
		var ultima time.Time
		for _, m := range msgs {
			if m.Em.After(ultima) {
				ultima = m.Em
			}
		}
		if err := b.GravarChat(ctx, jid, nome, ultima); err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			m.ChatJID = jid
			if err := b.GravarMensagem(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Duas mensagens no mesmo segundo: o fork mostrava o Bruno duas vezes.
	grava(bruno, "Bruno Arruda",
		mensagens.Mensagem{ID: "M1", Remetente: bruno, Em: brt(15, 18, 30), Midia: &mensagens.Midia{Tipo: "document", Arquivo: "EAP.pdf"}},
		mensagens.Mensagem{ID: "M1b", Remetente: bruno, Em: brt(15, 18, 30), Texto: "Favor olhar e incrementar"},
		mensagens.Mensagem{ID: "M2", Remetente: "", DeMim: true, Em: brt(15, 23, 57), Texto: longa},
	)
	grava(tarefas, "Tarefas",
		mensagens.Mensagem{ID: "G1", Remetente: ana, NomeEnviado: "Ana", Em: brt(16, 9, 0), Texto: "Comprar café"},
	)
	grava(mensagens.Status, "",
		mensagens.Mensagem{ID: "S1", Remetente: ana, Em: brt(16, 10, 0), Texto: "status secreto"},
	)
	grava(velho, "Velho Amigo",
		mensagens.Mensagem{ID: "V1", Remetente: velho, Em: brt(1, 12, 0), Texto: "quanto tempo"},
	)
	if err := b.DefinirArquivada(ctx, velho, true); err != nil {
		t.Fatal(err)
	}
	grava(vazio, "Zé Sem Mensagem")

	bb, _ := a.banco(t, "b@x.com")
	if err := bb.GravarChat(ctx, deB, "Segredo de B", brt(16, 11, 0)); err != nil {
		t.Fatal(err)
	}
	if err := bb.GravarMensagem(ctx, mensagens.Mensagem{ID: "B1", ChatJID: deB, Remetente: deB, Em: brt(16, 11, 0), Texto: "texto de B"}); err != nil {
		t.Fatal(err)
	}
}

// --- OAuth pelo fluxo do ticket 18 ---

func (a *ambiente) fazer(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := a.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var (
	reTxn  = regexp.MustCompile(`name="txn" value="([^"]+)"`)
	reCSRF = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
)

// tokenPeloFluxo faz register → authorize → login (atrás do SSO) → token,
// como o conector do Claude.
func (a *ambiente) tokenPeloFluxo(t *testing.T, email string) (token, clienteID string) {
	t.Helper()
	// O consentimento só aparece para conta com número pareado.
	if _, c := a.banco(t, email); a.ger != nil && !a.ger.Situacao(c.ID).Pareado {
		a.parear(t, email)
	}
	corpo, _ := json.Marshal(map[string]any{
		"redirect_uris": []string{callbackClaude}, "token_endpoint_auth_method": "none", "client_name": "Claude",
	})
	req, _ := http.NewRequest("POST", a.srv.URL+"/register", bytes.NewReader(corpo))
	req.Header.Set("Content-Type", "application/json")
	resp, txt := a.fazer(t, req)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("/register = %d %s", resp.StatusCode, txt)
	}
	var reg map[string]any
	_ = json.Unmarshal([]byte(txt), &reg)
	clienteID = reg["client_id"].(string)

	verificador := "verificador-" + strings.Repeat("v", 40)
	s := sha256.Sum256([]byte(verificador))
	q := url.Values{
		"response_type": {"code"}, "client_id": {clienteID}, "redirect_uri": {callbackClaude},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(s[:])}, "code_challenge_method": {"S256"},
		"state": {"e"}, "scope": {"mcp"}, "resource": {a.srv.URL + "/mcp"},
	}
	req, _ = http.NewRequest("GET", a.srv.URL+"/authorize?"+q.Encode(), nil)
	req.Header.Set("Remote-Email", email)
	resp, _ = a.fazer(t, req)
	req, _ = http.NewRequest("GET", resp.Header.Get("Location"), nil)
	req.Header.Set("Remote-Email", email)
	resp, txt = a.fazer(t, req)
	txn, csrf := reTxn.FindStringSubmatch(txt), reCSRF.FindStringSubmatch(txt)
	if resp.StatusCode != http.StatusOK || txn == nil || csrf == nil {
		t.Fatalf("/login = %d %s", resp.StatusCode, txt)
	}
	req, _ = http.NewRequest("POST", a.srv.URL+"/login", strings.NewReader(url.Values{"txn": {txn[1]}, "csrf": {csrf[1]}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("Cookie", "consentimento="+csrf[1])
	resp, _ = a.fazer(t, req)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc == nil || loc.Query().Get("code") == "" {
		t.Fatalf("POST /login = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	req, _ = http.NewRequest("POST", a.srv.URL+"/token", strings.NewReader(url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {callbackClaude},
		"client_id": {clienteID}, "code_verifier": {verificador},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, txt = a.fazer(t, req)
	var tok map[string]any
	_ = json.Unmarshal([]byte(txt), &tok)
	if resp.StatusCode != http.StatusOK || tok["access_token"] == nil {
		t.Fatalf("/token = %d %s", resp.StatusCode, txt)
	}
	return tok["access_token"].(string), clienteID
}

// tokenDireto grava um token de acesso no armazém do OAuth (atalho para os
// testes que não exercitam o fluxo).
func (a *ambiente) tokenDireto(t *testing.T, email, clienteID string) string {
	t.Helper()
	_, c := a.banco(t, email)
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	if err := a.auth.GravarToken(context.Background(), oauth.Token{
		Hash: oauth.Hash(tok), Tipo: "access", ContaID: c.ID, ClientID: clienteID,
		Escopos: []string{oauth.Escopo}, ExpiraEm: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return tok
}

// --- cliente MCP do go-sdk ---

type comBearer struct{ token string }

func (c comBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+c.token)
	return http.DefaultTransport.RoundTrip(r)
}

// conectar abre uma sessão MCP; versao "" usa a mais nova (server/discover).
func (a *ambiente) conectar(t *testing.T, token, versao string) *sdk.ClientSession {
	t.Helper()
	cli := sdk.NewClient(&sdk.Implementation{Name: "teste", Version: "1"}, nil)
	tr := &sdk.StreamableClientTransport{
		Endpoint: a.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: comBearer{token}}, DisableStandaloneSSE: true,
	}
	cs, err := cli.Connect(context.Background(), tr, &sdk.ClientSessionOptions{ProtocolVersion: versao})
	if err != nil {
		t.Fatalf("conectar (%q): %v", versao, err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func chamar(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func texto(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	s, erro := chamar(t, cs, tool, args)
	if erro {
		t.Fatalf("%s(%v) deu erro: %s", tool, args, s)
	}
	return s
}

// --- testes ---

// As ferramentas respondem o mesmo com a conta aberta e com ela cifrada.
func TestTudoComContasCifradas(t *testing.T) { cifrateste.Repetir(t) }

func TestSemTokenRecusa(t *testing.T) {
	a := subir(t)
	for _, caminho := range []string{"/mcp", "/mcp/"} {
		for _, aut := range []string{"", "Bearer inventado"} {
			req, _ := http.NewRequest("POST", a.srv.URL+caminho, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if aut != "" {
				req.Header.Set("Authorization", aut)
			}
			resp, corpo := a.fazer(t, req)
			www := resp.Header.Get("WWW-Authenticate")
			if resp.StatusCode != http.StatusUnauthorized ||
				!strings.Contains(www, `resource_metadata="`+a.srv.URL+`/.well-known/oauth-protected-resource/mcp"`) ||
				!strings.Contains(www, "invalid_token") {
				t.Errorf("%s com %q: %d %q %s", caminho, aut, resp.StatusCode, www, corpo)
			}
		}
	}
	// O Remote-Email não abre o MCP.
	req, _ := http.NewRequest("POST", a.srv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Remote-Email", "a@x.com")
	if resp, _ := a.fazer(t, req); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("Remote-Email abriu o /mcp: %d", resp.StatusCode)
	}
}

func TestFluxoOAuthIsolaContas(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	tokA, _ := a.tokenPeloFluxo(t, "a@x.com")
	tokB, _ := a.tokenPeloFluxo(t, "b@x.com")

	csA := a.conectar(t, tokA, "")
	chatsA := texto(t, csA, "list_chats", nil)
	if !strings.Contains(chatsA, "Bruno Arruda") || strings.Contains(chatsA, "Segredo de B") {
		t.Fatalf("A vê:\n%s", chatsA)
	}
	if msgs := texto(t, csA, "list_messages", map[string]any{"chat_jid": deB}); strings.Contains(msgs, "texto de B") ||
		!strings.Contains(msgs, "0 mensagens") {
		t.Fatalf("A leu o chat de B:\n%s", msgs)
	}
	if busca := texto(t, csA, "list_messages", map[string]any{"query": "texto"}); strings.Contains(busca, "texto de B") {
		t.Fatalf("a busca de A achou B:\n%s", busca)
	}

	csB := a.conectar(t, tokB, "")
	chatsB := texto(t, csB, "list_chats", nil)
	if !strings.Contains(chatsB, "Segredo de B") || strings.Contains(chatsB, "Bruno") {
		t.Fatalf("B vê:\n%s", chatsB)
	}
}

// semAno tira o ano que o formato mostra nas datas do povoar quando já é outro ano.
func semAno(s string) string { return strings.ReplaceAll(s, "/2026 ", " ") }

func TestListMessagesFormato(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	a.parear(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	got := semAno(texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno}))
	linhas := strings.Split(got, "\n")
	quer := []string{
		"Período: 15/12 18:30 → 15/12 23:57 (horário de Brasília) · 1 conversa · 3 mensagens",
		"## Bruno Arruda (individual)",
		"[15/12 18:30 id=M1] Bruno Arruda: [documento: EAP.pdf]",
		"[15/12 18:30 id=M1b] Bruno Arruda: Favor olhar e incrementar",
	}
	if len(linhas) != 5 {
		t.Fatalf("linhas: %d\n%s", len(linhas), got)
	}
	for i, q := range quer {
		if linhas[i] != q {
			t.Errorf("linha %d = %q, queria %q", i, linhas[i], q)
		}
	}
	corte := linhas[4]
	if !strings.HasPrefix(corte, "[15/12 23:57 id=M2] Eu: Boa noite, Bruno") ||
		!strings.HasSuffix(corte, "… (cortada: 1.274 caracteres; get_message_context com o id para ler inteira)") ||
		strings.Count(corte, "á") != 500-len([]rune("Boa noite, Bruno, vou incrementar ")) {
		t.Errorf("corte: %q", corte)
	}

	// with_ids=false tira os IDs; nenhum JID aparece nas linhas.
	sem := texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "with_ids": false})
	if strings.Contains(sem, "id=") || strings.Contains(sem, "@s.whatsapp.net") {
		t.Errorf("sem IDs:\n%s", sem)
	}

	// after sem fuso é horário de Brasília e exclusivo: 18:30 fica de fora.
	depois := semAno(texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "after": "2026-12-15T18:30:00"}))
	if strings.Contains(depois, "id=M1") || !strings.Contains(depois, "id=M2") ||
		!strings.HasPrefix(depois, "Período: 15/12 18:30 → 15/12 23:57 (horário de Brasília) · 1 conversa · 1 mensagem") {
		t.Errorf("after em Brasília:\n%s", depois)
	}
	// O mesmo instante em UTC dá o mesmo resultado.
	if utc := texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "after": "2026-12-15T21:30:00Z"}); strings.Contains(utc, "id=M1") || !strings.Contains(utc, "id=M2") {
		t.Errorf("after em UTC:\n%s", utc)
	}
	if s, erro := chamar(t, cs, "list_messages", map[string]any{"after": "ontem"}); !erro || strings.Contains(s, "ontem") {
		t.Errorf("after inválido: erro=%v %q", erro, s)
	}

	// Sem chat: status fica de fora; conversas em ordem, cada uma uma vez.
	todas := semAno(texto(t, cs, "list_messages", map[string]any{"limit": 50}))
	if strings.Contains(todas, "status secreto") || strings.Count(todas, "## Bruno Arruda") != 1 ||
		!strings.Contains(todas, "[16/12 09:00 id=G1] Ana: Comprar café") {
		t.Errorf("todas:\n%s", todas)
	}
	if strings.Index(todas, "## Velho Amigo") > strings.Index(todas, "## Bruno Arruda") ||
		strings.Index(todas, "## Bruno Arruda") > strings.Index(todas, "## Tarefas") {
		t.Errorf("ordem das conversas:\n%s", todas)
	}
	// Pedindo o chat de status, ele vem.
	if st := texto(t, cs, "list_messages", map[string]any{"chat_jid": mensagens.Status}); !strings.Contains(st, "status secreto") {
		t.Errorf("status pedido:\n%s", st)
	}

	// Busca sem acento e caixa, com contexto que se sobrepõe: nada repete.
	busca := texto(t, cs, "list_messages", map[string]any{"query": "INCREMENTAR"})
	for _, id := range []string{"id=M1]", "id=M1b]", "id=M2]"} {
		if strings.Count(busca, id) != 1 {
			t.Errorf("%s aparece %d vezes:\n%s", id, strings.Count(busca, id), busca)
		}
	}
	if cafe := texto(t, cs, "list_messages", map[string]any{"query": "cafe", "include_context": false}); !strings.Contains(cafe, "Comprar café") ||
		strings.Contains(cafe, "Bruno") {
		t.Errorf("busca sem acento:\n%s", cafe)
	}
	// Remetente por telefone formatado.
	if r := texto(t, cs, "list_messages", map[string]any{"sender_phone_number": "+55 27 90000-0002", "include_context": false}); !strings.Contains(r, "Comprar café") ||
		strings.Contains(r, "Bruno") {
		t.Errorf("remetente:\n%s", r)
	}
	// Paginação avisa que há mais.
	pag := texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "limit": 2})
	if !strings.Contains(pag, "id=M1b") || strings.Contains(pag, "id=M1]") || !strings.HasSuffix(pag, "Há mais mensagens antes: page=1") {
		t.Errorf("paginação:\n%s", pag)
	}
	if p1 := texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "limit": 2, "page": 1}); !strings.Contains(p1, "id=M1]") || strings.Contains(p1, "id=M2") {
		t.Errorf("página 1:\n%s", p1)
	}
}

func TestListChats(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	a.parear(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	got := semAno(texto(t, cs, "list_chats", nil))
	quer := []string{
		"Horário de Brasília · 4 conversas",
		"- Tarefas (grupo) · chat_jid=" + tarefas + " · última 16/12 09:00: Comprar café",
		"- Bruno Arruda (individual) · chat_jid=" + bruno + " · última 15/12 23:57: Boa noite, Bruno",
		"- Velho Amigo (individual, arquivada) · chat_jid=" + velho + " · última 01/12 12:00: quanto tempo",
		"- Zé Sem Mensagem (individual) · chat_jid=" + vazio + " · sem mensagens",
	}
	linhas := strings.Split(got, "\n")
	if len(linhas) != len(quer) {
		t.Fatalf("list_chats:\n%s", got)
	}
	for i, q := range quer {
		if !strings.HasPrefix(linhas[i], q) {
			t.Errorf("linha %d = %q, queria começo %q", i, linhas[i], q)
		}
	}
	if !strings.HasSuffix(linhas[2], "… (cortada: 1.274 caracteres)") || strings.Contains(got, "status") {
		t.Errorf("prévia cortada ou status:\n%s", got)
	}

	casos := []struct {
		args        map[string]any
		tem, naoTem []string
	}{
		{map[string]any{"archived": true}, []string{"Velho Amigo"}, []string{"Bruno", "Tarefas"}},
		{map[string]any{"archived": false}, []string{"Bruno", "Tarefas"}, []string{"Velho"}},
		{map[string]any{"kind": "group"}, []string{"Tarefas"}, []string{"Bruno", "Velho"}},
		{map[string]any{"kind": "direct"}, []string{"Bruno", "Velho"}, []string{"Tarefas"}},
		{map[string]any{"query": "brun"}, []string{"Bruno"}, []string{"Tarefas"}},
		{map[string]any{"include_last_message": false}, []string{"última 15/12 23:57\n"}, []string{"Boa noite"}},
		{map[string]any{"limit": 1}, []string{"Tarefas", "Há mais conversas: page=1"}, []string{"Bruno"}},
		{map[string]any{"limit": 1, "page": 1}, []string{"Bruno", "página 1"}, []string{"Tarefas"}},
	}
	for _, c := range casos {
		s := semAno(texto(t, cs, "list_chats", c.args))
		for _, x := range c.tem {
			if !strings.Contains(s, x) {
				t.Errorf("%v: falta %q:\n%s", c.args, x, s)
			}
		}
		for _, x := range c.naoTem {
			if strings.Contains(s, x) {
				t.Errorf("%v: sobra %q:\n%s", c.args, x, s)
			}
		}
	}
	nome := texto(t, cs, "list_chats", map[string]any{"sort_by": "name"})
	ordem := []string{"Bruno", "Tarefas", "Velho", "Zé"}
	for i := 1; i < len(ordem); i++ {
		if strings.Index(nome, ordem[i-1]) > strings.Index(nome, ordem[i]) {
			t.Errorf("sort_by=name:\n%s", nome)
		}
	}
	if s, erro := chamar(t, cs, "list_chats", map[string]any{"kind": "canal"}); !erro {
		t.Errorf("kind fora da lista aceito: %s", s)
	}
}

func TestDiscoverInitializeEAnotacoes(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	tok := a.tokenDireto(t, "a@x.com", "cli")

	// "" = protocolo novo, que começa por server/discover; os outros, initialize.
	for _, v := range []string{"", "2025-11-25", "2025-06-18", "2025-03-26"} {
		cs := a.conectar(t, tok, v)
		if v == "" {
			if _, err := cs.Discover(context.Background(), nil); err != nil {
				t.Fatalf("server/discover: %v", err)
			}
		}
		lt, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("%q tools/list: %v", v, err)
		}
		nomes := map[string]*sdk.Tool{}
		for _, tl := range lt.Tools {
			nomes[tl.Name] = tl
		}
		for _, n := range []string{"list_chats", "list_messages"} {
			tl := nomes[n]
			if tl == nil {
				t.Fatalf("%q: falta %s", v, n)
			}
			an := tl.Annotations
			if an == nil || !an.ReadOnlyHint || an.DestructiveHint == nil || *an.DestructiveHint ||
				an.OpenWorldHint == nil || *an.OpenWorldHint {
				t.Errorf("%s: anotações %+v", n, an)
			}
			if len(tl.Description) == 0 || len(tl.Description) > 2048 {
				t.Errorf("%s: descrição com %d bytes", n, len(tl.Description))
			}
		}
		esq, _ := json.Marshal(nomes["list_messages"].InputSchema)
		for _, p := range []string{"after", "before", "sender_phone_number", "chat_jid", "query", "limit", "page",
			"include_context", "context_before", "context_after", "with_ids"} {
			if !strings.Contains(string(esq), `"`+p+`"`) {
				t.Errorf("list_messages sem %s: %s", p, esq)
			}
		}
		if !regexp.MustCompile(`"with_ids":\{[^}]*"default":true`).Match(esq) || strings.Contains(string(esq), `"required"`) {
			t.Errorf("esquema de list_messages: %s", esq)
		}
		if s := texto(t, cs, "list_chats", map[string]any{"limit": 1}); !strings.Contains(s, "Tarefas") {
			t.Errorf("%q list_chats: %s", v, s)
		}
	}

	// Como o ChatGPT: cada POST sozinho, sem Mcp-Session-Id e sem initialize antes.
	for _, corpo := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"x","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_chats","arguments":{"limit":1}}}`,
	} {
		req, _ := http.NewRequest("POST", a.srv.URL+"/mcp", strings.NewReader(corpo))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		if strings.Contains(corpo, "discover") {
			req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
			req.Header.Set("Mcp-Method", "server/discover")
		} else {
			req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		}
		resp, txt := a.fazer(t, req)
		if resp.StatusCode != http.StatusOK || strings.Contains(txt, `"error"`) || resp.Header.Get("Mcp-Session-Id") != "" {
			t.Errorf("POST avulso %s: %d %s", corpo[:60], resp.StatusCode, txt)
		}
		if strings.Contains(corpo, "tools/call") && !strings.Contains(txt, "Tarefas") {
			t.Errorf("tools/call avulso: %s", txt)
		}
	}
}

func TestLeituraAvisaQuandoFaltaONumero(t *testing.T) {
	a := subir(t)

	// Sem número e sem conversas: erro com o endereço do painel, não lista vazia.
	nova := a.conectar(t, a.tokenDireto(t, "nova@x.com", "cli"), "")
	for _, tool := range []string{"list_chats", "get_chats_activity", "get_new_messages"} {
		s, erro := chamar(t, nova, tool, nil)
		if !erro || !strings.Contains(s, "nenhum número de WhatsApp está pareado") || !strings.Contains(s, a.srv.URL+"/") {
			t.Errorf("%s sem número = (erro %v) %q", tool, erro, s)
		}
	}

	// Pareada, com o histórico ainda entrando: resposta normal com aviso.
	a.parear(t, "nova@x.com")
	if s := texto(t, nova, "list_chats", nil); !strings.Contains(s, "o histórico leva alguns minutos") {
		t.Errorf("sem histórico ainda: %q", s)
	}

	// Sem número, com histórico guardado: as conversas vêm, com aviso.
	a.povoar(t)
	velha := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	if s := texto(t, velha, "list_chats", nil); !strings.Contains(s, "Bruno Arruda") || !strings.Contains(s, "as conversas param na data") {
		t.Errorf("despareada com histórico: %q", s)
	}
	// Pareada e com conversas: sem aviso.
	a.parear(t, "a@x.com")
	if s := texto(t, velha, "list_chats", nil); strings.Contains(s, "Aviso:") {
		t.Errorf("aviso em conta normal: %q", s)
	}
}

func TestLogDeAcoes(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	tok, cliente := a.tokenPeloFluxo(t, "a@x.com")
	cs := a.conectar(t, tok, "")
	texto(t, cs, "list_chats", nil)
	texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno})
	chamar(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "before": "Favor olhar"})

	b, _ := a.banco(t, "a@x.com")
	l, err := acoes.Listar(context.Background(), b, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 3 {
		t.Fatalf("ações: %+v", l)
	}
	falha, leu, listou := l[0], l[1], l[2]
	if listou.Tool != "list_chats" || !listou.Sucesso || listou.Chat != "" || listou.ClienteID != cliente {
		t.Errorf("list_chats: %+v", listou)
	}
	if leu.Tool != "list_messages" || !leu.Sucesso || leu.Chat != bruno || leu.ClienteID != cliente || leu.Duracao < 0 {
		t.Errorf("list_messages: %+v", leu)
	}
	if falha.Sucesso || falha.Erro == "" || strings.Contains(falha.Erro, "Favor") || falha.Chat != bruno {
		t.Errorf("falha: %+v", falha)
	}
	// B não tem as ações de A.
	bb, _ := a.banco(t, "b@x.com")
	if lb, _ := acoes.Listar(context.Background(), bb, 10); len(lb) != 0 {
		t.Errorf("ações de A em B: %+v", lb)
	}
	// O log do processo registra a chamada sem conteúdo nem telefone.
	logs := a.logs.String()
	if !strings.Contains(logs, "tool=list_messages") {
		t.Errorf("log sem a chamada:\n%s", logs)
	}
	for _, proibido := range []string{"Favor olhar", "Boa noite", "5527900000001", "EAP.pdf", tok} {
		if strings.Contains(logs, proibido) {
			t.Errorf("log com %q:\n%s", proibido, logs)
		}
	}
}
