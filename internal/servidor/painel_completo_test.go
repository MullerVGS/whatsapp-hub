package servidor_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
	"github.com/MullerVGS/whatsapp-hub/internal/transcricao"
)

// principal é o PUBLIC_URL dos testes deste arquivo: diferente do host do
// httptest, para conferir que o painel mostra o endereço principal.
const principal = "https://principal.exemplo.com"

const callbackClaude = "https://claude.ai/api/mcp/auth_callback"

// completo é o serviço como no main: OAuth, MCP, log de eventos e stream.
type completo struct {
	*hub
	auth   *oauth.Servico
	log    *registro.Log
	tokens *stream.Tokens
	semRed *http.Client
}

func subirCompleto(t *testing.T) *completo {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: principal})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := stream.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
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
	// A fila sem Rodar: basta para o painel mostrar a chave.
	transc, err := transcricao.Novo(transcricao.Opcoes{Bancos: bancos, Temp: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	c := &completo{
		hub: &hub{
			srv: httptest.NewServer(servidor.Novo(servidor.Opcoes{
				Contas: store, Gerente: g, Mensagens: bancos, Eventos: log, Stream: tokens, OAuth: auth, Versao: "teste",
				Transcricao: transc,
			})),
			dataDir: dir, store: store, falsos: falsos, gerente: g, bancos: bancos, ing: ing, chaves: chaves,
		},
		auth: auth, log: log, tokens: tokens,
		semRed: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	t.Cleanup(func() {
		c.parar()
		auth.Fechar()
		tokens.Fechar()
	})
	return c
}

var (
	reTxn  = regexp.MustCompile(`name="txn" value="([^"]+)"`)
	reCSRF = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
)

// noServidor troca o endereço principal (para onde o OAuth redireciona) pelo
// do httptest.
func (c *completo) noServidor(loc string) string {
	return c.srv.URL + strings.TrimPrefix(loc, principal)
}

func (c *completo) fazer(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.semRed.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// conectorPeloFluxo faz register → authorize → login (atrás do SSO) → token,
// como o conector do Claude, e devolve os tokens e o client_id.
func (c *completo) conectorPeloFluxo(t *testing.T, email, nome string) (acesso, refresh, cliente string) {
	t.Helper()
	if !c.gerente.Situacao(c.contaID(t, email)).Pareado {
		c.pareada(t, email) // o consentimento exige número
	}
	callback := callbackClaude
	if nome == "ChatGPT" {
		callback = "https://chatgpt.com/connector_platform_oauth_redirect"
	}
	corpo, _ := json.Marshal(map[string]any{"redirect_uris": []string{callback}, "token_endpoint_auth_method": "none", "client_name": nome})
	req, _ := http.NewRequest("POST", c.srv.URL+"/register", strings.NewReader(string(corpo)))
	req.Header.Set("Content-Type", "application/json")
	resp, txt := c.fazer(t, req)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("/register = %d %s", resp.StatusCode, txt)
	}
	var reg map[string]any
	_ = json.Unmarshal([]byte(txt), &reg)
	cliente = reg["client_id"].(string)

	verificador := "verificador-" + strings.Repeat("v", 40)
	s := sha256.Sum256([]byte(verificador))
	q := url.Values{
		"response_type": {"code"}, "client_id": {cliente}, "redirect_uri": {callback},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(s[:])}, "code_challenge_method": {"S256"},
		"state": {"e"}, "scope": {"mcp"},
	}
	req, _ = http.NewRequest("GET", c.srv.URL+"/authorize?"+q.Encode(), nil)
	req.Header.Set("Remote-Email", email)
	resp, _ = c.fazer(t, req)
	req, _ = http.NewRequest("GET", c.noServidor(resp.Header.Get("Location")), nil)
	req.Header.Set("Remote-Email", email)
	resp, txt = c.fazer(t, req)
	txn, csrf := reTxn.FindStringSubmatch(txt), reCSRF.FindStringSubmatch(txt)
	if resp.StatusCode != http.StatusOK || txn == nil || csrf == nil {
		t.Fatalf("/login = %d %s", resp.StatusCode, txt)
	}
	req, _ = http.NewRequest("POST", c.srv.URL+"/login", strings.NewReader(url.Values{"txn": {txn[1]}, "csrf": {csrf[1]}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("Cookie", "consentimento="+csrf[1])
	resp, _ = c.fazer(t, req)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc == nil || loc.Query().Get("code") == "" {
		t.Fatalf("POST /login = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	tok := c.trocar(t, url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {callback},
		"client_id": {cliente}, "code_verifier": {verificador},
	})
	if tok["access_token"] == nil {
		t.Fatalf("/token sem access_token: %v", tok)
	}
	return tok["access_token"].(string), tok["refresh_token"].(string), cliente
}

// pedidoDeConsentimento registra um cliente e abre o /authorize, devolvendo o
// caminho da página de consentimento (/login?txn=…).
func (c *completo) pedidoDeConsentimento(t *testing.T, email string) string {
	t.Helper()
	corpo, _ := json.Marshal(map[string]any{"redirect_uris": []string{callbackClaude}, "token_endpoint_auth_method": "none", "client_name": "Claude"})
	req, _ := http.NewRequest("POST", c.srv.URL+"/register", strings.NewReader(string(corpo)))
	req.Header.Set("Content-Type", "application/json")
	_, txt := c.fazer(t, req)
	var reg map[string]any
	_ = json.Unmarshal([]byte(txt), &reg)
	q := url.Values{"response_type": {"code"}, "client_id": {reg["client_id"].(string)}, "redirect_uri": {callbackClaude},
		"code_challenge": {"x"}, "code_challenge_method": {"S256"}, "scope": {"mcp"}}
	req, _ = http.NewRequest("GET", c.srv.URL+"/authorize?"+q.Encode(), nil)
	req.Header.Set("Remote-Email", email)
	resp, _ := c.fazer(t, req)
	return strings.TrimPrefix(resp.Header.Get("Location"), principal)
}

func (c *completo) trocar(t *testing.T, form url.Values) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("POST", c.srv.URL+"/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, txt := c.fazer(t, req)
	var tok map[string]any
	_ = json.Unmarshal([]byte(txt), &tok)
	return tok
}

// statusMCP manda um initialize cru ao /mcp com o token e devolve o status.
func (c *completo) statusMCP(t *testing.T, token string) int {
	t.Helper()
	corpo := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teste","version":"1"}}}`
	req, _ := http.NewRequest("POST", c.srv.URL+"/mcp", strings.NewReader(corpo))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, _ := c.fazer(t, req)
	return resp.StatusCode
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (c *completo) clienteMCP(t *testing.T, token string) *sdk.ClientSession {
	t.Helper()
	cli := sdk.NewClient(&sdk.Implementation{Name: "teste", Version: "1"}, nil)
	cs, err := cli.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: c.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// linhasDaConta conta as linhas da conta nas tabelas do hub.db.
func (c *completo) linhasDaConta(t *testing.T, contaID string) map[string]int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(c.dataDir, "hub.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string]int{}
	for tabela, coluna := range map[string]string{"contas": "id", "oauth_tokens": "conta_id", "oauth_autorizacoes": "conta_id", "stream_tokens": "conta_id"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+tabela+` WHERE `+coluna+` = ?`, contaID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[tabela] = n
	}
	return out
}

func inicioDoDia(t time.Time) time.Time {
	t = t.In(mensagens.Brasilia)
	a, m, d := t.Date()
	return time.Date(a, m, d, 0, 0, 0, 0, mensagens.Brasilia)
}

var jNumeroDono = types.NewJID("5527900001856", types.DefaultUserServer)

// ---------------------------------------------------------------------------

func TestInicioMostraEstadoEAtividadeDosDadosMontados(t *testing.T) {
	c := subirCompleto(t)
	f := c.pareada(t, "a@x.com")
	f.DefinirProprio(jNumeroDono)
	f.DefinirGrupo(jTarefas, "Tarefas")
	f.DefinirGrupo(jOutro, "Outro grupo")
	hoje := inicioDoDia(time.Now())
	antiga := hoje.AddDate(0, 0, -10).Add(12 * time.Hour)
	// Hoje: 3 em Tarefas e 1 com Bruno; anteontem: 2 no Outro; há 10 dias
	// (fora dos 7 dias): 1 no Outro, a mais antiga.
	evs := []*events.Message{
		evTexto("T1", jTarefas, jBruno, false, "Bruno", "um", hoje.Add(time.Minute)),
		evTexto("T2", jTarefas, jBruno, false, "Bruno", "dois", hoje.Add(2*time.Minute)),
		evTexto("T3", jTarefas, jEu, true, "", "três", hoje.Add(3*time.Minute)),
		evTexto("S1", jBruno, jBruno, false, "Bruno", "oi", hoje.Add(4*time.Minute)),
		evTexto("O1", jOutro, jBruno, false, "Bruno", "a", hoje.AddDate(0, 0, -2).Add(12*time.Hour)),
		evTexto("O2", jOutro, jBruno, false, "Bruno", "b", hoje.AddDate(0, 0, -2).Add(13*time.Hour)),
		evTexto("O0", jOutro, jBruno, false, "Bruno", "velha", antiga),
	}
	for _, e := range evs {
		f.Emitir(e)
	}
	esperar(t, "as mensagens entrarem", func() bool {
		b, _ := c.bancos.Da(c.contaID(t, "a@x.com"))
		n, err := b.Contar(context.Background(), antiga.Add(-time.Hour), hoje.AddDate(0, 0, 1))
		return err == nil && n == len(evs)
	})

	_, pagina := c.req(t, "GET", "/", "a@x.com", nil, nil)
	deve(t, pagina,
		`data-estado="conectado"`, "&#43;55 27 9••••-1856", "<dt>Último evento</dt><dd>agora</dd>",
		"<dt>Pareado desde</dt><dd>"+time.Now().In(mensagens.Brasilia).Format("02/01/2006")+"</dd>",
		"<dt>Histórico</dt><dd>desde "+antiga.Format("02/01/2006")+"</dd>",
		`<span class="atividade-numero">6</span>`, "mensagens · 3 conversas",
		"(hoje): 4</span>", `data-copiar="`+principal+`/mcp"`,
	)
	naoDeve(t, pagina, "5527900001856", "Limite de contato novo", "Ban temporário")
	// Mais ativas hoje: Tarefas (3) antes de Bruno (1).
	_, ativas, _ := strings.Cut(pagina, "Mais ativas hoje")
	i, j := strings.Index(ativas, "Tarefas"), strings.Index(ativas, "Bruno")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("Mais ativas hoje fora de ordem (Tarefas %d, Bruno %d):\n%s", i, j, pagina)
	}
	if strings.Contains(ativas, "Outro grupo") {
		t.Fatal("conversa sem mensagem hoje entrou em Mais ativas hoje")
	}

	// Agentes e o HUB_URL do token de stream também usam o PUBLIC_URL.
	_, agentes := c.req(t, "GET", "/agentes", "a@x.com", nil, nil)
	deve(t, agentes, `data-copiar="`+principal+`/mcp"`)
	_, novo := c.req(t, "POST", "/ajustes/tokens", "a@x.com", url.Values{"nome": {"pc"}, "chat": {jTarefas.String()}}, htmx)
	deve(t, novo, "HUB_URL="+principal)
}

func TestInicioSemPublicURLUsaOHost(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.parear(t, "a@x.com")
	_, pagina := h.req(t, "GET", "/", "a@x.com", nil, nil)
	deve(t, pagina, `data-copiar="`+h.srv.URL+`/mcp"`, "<dt>Histórico</dt><dd>nenhuma mensagem ainda</dd>")
}

func TestAvisosDeBanEDe463QuandoOEstadoPede(t *testing.T) {
	c := subirCompleto(t)
	f := c.pareada(t, "a@x.com")
	acesso, _, _ := c.conectorPeloFluxo(t, "a@x.com", "Claude")

	// Um envio a contato novo recusado com 463 acende o aviso.
	f.FalharEnviosCom(1, fmt.Errorf("%w 463", whatsmeow.ErrServerReturnedError))
	cs := c.clienteMCP(t, acesso)
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "send_message", Arguments: map[string]any{"recipient": "5527900000077", "message": "contato novo"}})
	if err != nil || !res.IsError {
		t.Fatalf("send_message com 463 deveria falhar: %v %+v", err, res)
	}
	_, pagina := c.req(t, "GET", "/", "a@x.com", nil, nil)
	deve(t, pagina, "Limite de contato novo (463)", "Converse só com contatos conhecidos")
	naoDeve(t, pagina, "Ban temporário")
	// O aviso é da conta: B não vê.
	c.pareada(t, "b@x.com")
	_, deB := c.req(t, "GET", "/", "b@x.com", nil, nil)
	naoDeve(t, deB, "Limite de contato novo")

	// Ban temporário com prazo: aviso com o motivo e até quando.
	f.Emitir(&events.TemporaryBan{Code: events.TempBanSentToTooManyPeople, Expire: 2 * time.Hour})
	esperar(t, "o aviso de ban", func() bool {
		return strings.Contains(c.sessao(t, "a@x.com"), "Ban temporário do WhatsApp")
	})
	_, pagina = c.req(t, "GET", "/", "a@x.com", nil, nil)
	ate := time.Now().Add(2 * time.Hour).In(mensagens.Brasilia).Format("02/01")
	deve(t, pagina, "Ban temporário do WhatsApp", "muitas pessoas que não têm o seu número", "até "+ate)

	// Reconectou: o ban acabou.
	f.Emitir(&events.Connected{})
	esperar(t, "o aviso de ban sumir", func() bool {
		return !strings.Contains(c.sessao(t, "a@x.com"), "Ban temporário")
	})
}

func TestPareamentoConcluidoRecarregaAPagina(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"5511912345678"}}, htmx)
	if err := h.falsos.Da(h.contaID(t, "a@x.com")).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	limite := time.Now().Add(3 * time.Second)
	for {
		req, _ := http.NewRequest("GET", h.srv.URL+"/sessao?versao=x&estado=pareando", nil)
		req.Header.Set("Remote-Email", "a@x.com")
		req.Header.Set("HX-Request", "true")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("HX-Refresh") == "true" {
			break
		}
		if time.Now().After(limite) {
			t.Fatal("pareamento concluído não pediu para recarregar a página")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Quem já estava conectado não recarrega.
	req, _ := http.NewRequest("GET", h.srv.URL+"/sessao?versao=x&estado=conectado", nil)
	req.Header.Set("Remote-Email", "a@x.com")
	req.Header.Set("HX-Request", "true")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.Header.Get("HX-Refresh") != "" {
		t.Fatal("polling de quem já estava conectado pediu recarga")
	}
}

// Quem conecta um agente sem ter número pareia na própria página de
// autorização e segue para o consentimento.
func TestConsentimentoSemNumeroPareiaNaMesmaPagina(t *testing.T) {
	c := subirCompleto(t)
	const email = "nova@x.com"
	login := c.pedidoDeConsentimento(t, email)
	abrir := func() string {
		t.Helper()
		req, _ := http.NewRequest("GET", c.srv.URL+login, nil)
		req.Header.Set("Remote-Email", email)
		resp, corpo := c.fazer(t, req)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Frame-Options") != "DENY" {
			t.Fatalf("GET /login = %d %v", resp.StatusCode, resp.Header)
		}
		return corpo
	}

	pagina := abrir()
	deve(t, pagina, "Conecte seu número", ">Claude</strong> pediu acesso à conta de nova@x.com", `action="/parear"`, "htmx.min.js")
	naoDeve(t, pagina, `name="txn"`, "Como funciona", `class="barra"`)

	// O bloco trocado pelo htmx continua no modo da conexão.
	cab := map[string]string{"HX-Request": "true", "HX-Current-URL": c.srv.URL + login}
	_, corpo := c.req(t, "POST", "/parear", email, url.Values{"telefone": {"123"}}, cab)
	deve(t, corpo, "Número inválido")
	naoDeve(t, corpo, "Como funciona")
	_, corpo = c.req(t, "POST", "/parear", email, url.Values{"telefone": {"5511912345678"}}, cab)
	deve(t, corpo, sessoes.CodigoFalso)
	if err := c.falsos.Da(c.contaID(t, email)).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	esperar(t, "a página recarregar", func() bool {
		req, _ := http.NewRequest("GET", c.srv.URL+"/sessao?versao=x&estado=pareando", nil)
		req.Header.Set("Remote-Email", email)
		req.Header.Set("HX-Request", "true")
		resp, _ := c.fazer(t, req)
		return resp.Header.Get("HX-Refresh") == "true"
	})

	pagina = abrir()
	deve(t, pagina, "Autorizar", `name="txn"`)
	naoDeve(t, pagina, `action="/parear"`)

	// Parear de novo (outra aba) também recarrega em vez de parar em "Conectado".
	req, _ := http.NewRequest("POST", c.srv.URL+"/parear", strings.NewReader("telefone=5511912345678"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("HX-Request", "true")
	if resp, _ := c.fazer(t, req); resp.Header.Get("HX-Refresh") != "true" {
		t.Fatal("parear com número já pareado não recarregou")
	}

	// Desparear com o consentimento aberto: aprovar volta ao pareamento, sem gastar o pedido.
	txn, csrf := reTxn.FindStringSubmatch(pagina)[1], reCSRF.FindStringSubmatch(pagina)[1]
	c.req(t, "POST", "/desparear", email, url.Values{}, nil)
	req, _ = http.NewRequest("POST", c.srv.URL+"/login", strings.NewReader(url.Values{"txn": {txn}, "csrf": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("Cookie", "consentimento="+csrf)
	if resp, _ := c.fazer(t, req); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != principal+login {
		t.Fatalf("POST sem número = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	deve(t, abrir(), "Conecte seu número")
}

func TestRevogarConectorInvalidaNaHora(t *testing.T) {
	c := subirCompleto(t)
	c.pareada(t, "a@x.com")
	acesso, refresh, cliente := c.conectorPeloFluxo(t, "a@x.com", "Claude")
	if st := c.statusMCP(t, acesso); st != http.StatusOK {
		t.Fatalf("MCP com token novo = %d", st)
	}
	_, deB, clienteB := c.conectorPeloFluxo(t, "b@x.com", "ChatGPT")
	_ = deB

	_, pagina := c.req(t, "GET", "/agentes", "a@x.com", nil, nil)
	hoje := time.Now().In(mensagens.Brasilia).Format("02/01")
	deve(t, pagina, `data-cliente="`+cliente+`"`, ">Claude<", "claude.ai · autorizado em "+hoje+" · usado agora")
	naoDeve(t, pagina, ">ChatGPT<", clienteB)

	// POST de outro site não revoga.
	st, _ := c.req(t, "POST", "/agentes/revogar", "a@x.com", url.Values{"cliente": {cliente}}, map[string]string{"Origin": "https://malicioso.exemplo"})
	if st != http.StatusForbidden || c.statusMCP(t, acesso) != http.StatusOK {
		t.Fatalf("revogar de outra origem = %d (token ainda deveria valer)", st)
	}
	// B não revoga o conector de A.
	c.req(t, "POST", "/agentes/revogar", "b@x.com", url.Values{"cliente": {cliente}}, htmx)
	if st := c.statusMCP(t, acesso); st != http.StatusOK {
		t.Fatalf("B revogou o conector de A: MCP = %d", st)
	}

	st, bloco := c.req(t, "POST", "/agentes/revogar", "a@x.com", url.Values{"cliente": {cliente}}, map[string]string{"HX-Request": "true", "HX-Target": "com-acesso"})
	if st != http.StatusOK || strings.Contains(bloco, "<html") || strings.Contains(bloco, `data-cliente="`+cliente+`"`) {
		t.Fatalf("revogar = %d, bloco:\n%s", st, bloco)
	}
	deve(t, bloco, "Nenhum agente conectado ainda")
	if st := c.statusMCP(t, acesso); st != http.StatusUnauthorized {
		t.Fatalf("MCP com o token revogado = %d, quero 401", st)
	}
	if tok := c.trocar(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {cliente}}); tok["access_token"] != nil {
		t.Fatalf("refresh do conector revogado ainda emite token: %v", tok)
	}
	// O conector de B continua.
	_, agB := c.req(t, "GET", "/agentes", "b@x.com", nil, nil)
	deve(t, agB, `data-cliente="`+clienteB+`"`)
}

func TestComAcessoListaConectoresETokensDeStream(t *testing.T) {
	c := subirCompleto(t)
	comConversas(t, c.hub, "a@x.com")
	c.conectorPeloFluxo(t, "a@x.com", "Claude")
	valor := criarToken(t, c.hub, "a@x.com", "PC do Arthur", jTarefas)
	_ = valor
	_, pagina := c.req(t, "GET", "/agentes", "a@x.com", nil, nil)
	deve(t, pagina, ">Claude<", ">PC do Arthur<", "Token de stream · Tarefas")
	naoDeve(t, pagina, "Nenhum agente conectado ainda")
}

func TestApagarContaRemoveTudoEFazLogout(t *testing.T) {
	c := subirCompleto(t)
	f := comConversas(t, c.hub, "a@x.com")
	conta := c.contaID(t, "a@x.com")
	acesso, refresh, cliente := c.conectorPeloFluxo(t, "a@x.com", "Claude")
	cs := c.clienteMCP(t, acesso)
	if _, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "list_chats"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.req(t, "POST", "/conversas/confirmacao", "a@x.com", marcarForm(jTarefas, true), htmx); st != http.StatusOK {
		t.Fatalf("marcar confirmação = %d", st)
	}
	valor := criarToken(t, c.hub, "a@x.com", "pc", jTarefas)
	sse := conectar(t, c.hub, valor, "", nil)
	c.pareada(t, "b@x.com")
	acessoB, _, _ := c.conectorPeloFluxo(t, "b@x.com", "Claude")

	_, ajustes := c.req(t, "GET", "/ajustes", "a@x.com", nil, nil)
	deve(t, ajustes, "Apagar conta", `data-copiar="apagar a@x.com"`, `data-frase="apagar a@x.com"`, `action="/ajustes/apagar"`)

	// Frase errada não apaga nada.
	for _, errada := range []string{"", "apagar b@x.com", "Apagar a@x.com", "apagar a@x.com."} {
		st, corpo := c.req(t, "POST", "/ajustes/apagar", "a@x.com", url.Values{"frase": {errada}}, nil)
		if st != http.StatusBadRequest || !strings.Contains(corpo, "A frase não confere") {
			t.Fatalf("frase %q = %d:\n%s", errada, st, corpo)
		}
	}
	// POST de outro site também não.
	if st, _ := c.req(t, "POST", "/ajustes/apagar", "a@x.com", url.Values{"frase": {"apagar a@x.com"}}, map[string]string{"Sec-Fetch-Site": "cross-site"}); st != http.StatusForbidden {
		t.Fatalf("apagar de outro site = %d, quero 403", st)
	}
	if _, err := os.Stat(c.store.Pasta(conta)); err != nil || c.statusMCP(t, acesso) != http.StatusOK || f.Despareadas() != 0 {
		t.Fatalf("frase errada mexeu na conta: pasta %v", err)
	}

	st, corpo := c.req(t, "POST", "/ajustes/apagar", "a@x.com", url.Values{"frase": {"  apagar a@x.com "}}, nil)
	if st != http.StatusOK {
		t.Fatalf("apagar = %d:\n%s", st, corpo)
	}
	deve(t, corpo, "Conta apagada", "a@x.com", "saiu da lista de aparelhos conectados", `href="/"`)
	naoDeve(t, corpo, `class="barra"`)

	if n := f.Despareadas(); n != 1 {
		t.Fatalf("logout no WhatsApp chamado %d vezes, quero 1", n)
	}
	if _, err := os.Stat(c.store.Pasta(conta)); !os.IsNotExist(err) {
		t.Fatalf("pasta da conta ficou: %v", err)
	}
	for tabela, n := range c.linhasDaConta(t, conta) {
		if n != 0 {
			t.Errorf("%s ainda tem %d linhas da conta", tabela, n)
		}
	}
	if st := c.statusMCP(t, acesso); st != http.StatusUnauthorized {
		t.Fatalf("MCP com token da conta apagada = %d, quero 401", st)
	}
	if tok := c.trocar(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {cliente}}); tok["access_token"] != nil {
		t.Fatalf("refresh da conta apagada ainda emite token: %v", tok)
	}
	select {
	case <-sse.fim:
	case <-time.After(3 * time.Second):
		t.Fatal("o /stream aberto não caiu ao apagar a conta")
	}
	if _, st, _ := tentarConectar(t, c.hub, valor, "", nil); st != http.StatusUnauthorized {
		t.Fatalf("/stream com token da conta apagada = %d, quero 401", st)
	}

	// O próximo acesso cria uma conta nova, vazia.
	_, inicio := c.req(t, "GET", "/", "a@x.com", nil, nil)
	deve(t, inicio, `data-estado="sem-numero"`)
	if nova := c.contaID(t, "a@x.com"); nova == conta {
		t.Fatal("o próximo acesso reaproveitou o ID da conta apagada")
	}
	naoDeve(t, inicio, "Tarefas")
	_, ag := c.req(t, "GET", "/agentes", "a@x.com", nil, nil)
	deve(t, ag, "Nenhum agente conectado ainda", "Nenhuma ação registrada")

	// B não foi tocada.
	if st := c.statusMCP(t, acessoB); st != http.StatusOK {
		t.Fatalf("MCP de B depois de apagar A = %d", st)
	}
	deve(t, c.sessao(t, "b@x.com"), `data-estado="conectado"`)
}

func TestApagarContaSemNumeroPareado(t *testing.T) {
	c := subirCompleto(t)
	c.req(t, "GET", "/", "a@x.com", nil, nil)
	conta := c.contaID(t, "a@x.com")
	st, corpo := c.req(t, "POST", "/ajustes/apagar", "a@x.com", url.Values{"frase": {"apagar a@x.com"}}, nil)
	if st != http.StatusOK {
		t.Fatalf("apagar = %d:\n%s", st, corpo)
	}
	deve(t, corpo, "Conta apagada")
	naoDeve(t, corpo, "saiu da lista de aparelhos conectados")
	if _, err := os.Stat(c.store.Pasta(conta)); !os.IsNotExist(err) {
		t.Fatalf("pasta da conta ficou: %v", err)
	}
}

func TestLoginDoOAuthUsaABaseVisual(t *testing.T) {
	c := subirCompleto(t)
	req, _ := http.NewRequest("GET", c.srv.URL+"/login?txn=nada", nil)
	req.Header.Set("Remote-Email", "a@x.com")
	_, pagina := c.fazer(t, req)
	deve(t, pagina, "/estaticos/tokens.css?v=", "/estaticos/painel.css?v=", `class="cartao"`)
	naoDeve(t, pagina, "<style")
	css := estaticoDe(t, pagina, "painel.css")
	if st, _ := c.req(t, "GET", css, "", nil, nil); st != http.StatusOK {
		t.Fatalf("CSS do login = %d", st)
	}
}
