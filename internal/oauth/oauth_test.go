package oauth_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const (
	callbackClaude = "https://claude.ai/api/mcp/auth_callback"
	apelido        = "https://apelido.exemplo.dev"
)

type ambiente struct {
	srv    *httptest.Server
	auth   *oauth.Servico
	contas *contas.Store
	logs   *bytes.Buffer
	http   *http.Client
	falsos *sessoes.Falsos
}

// subir liga o serviço como em produção (servidor.Novo com OAuth), num
// diretório temporário. /teste-mcp é uma rota de teste protegida pelo
// middleware, que devolve o que ele pôs no contexto.
func subir(t *testing.T) *ambiente { return subirCom(t, nil) }

// subirCom liga também o provedor de login; nil = contas sem chave.
func subirCom(t *testing.T, provedor *identidade.Provedor) *ambiente {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })

	a := &ambiente{contas: store, logs: &bytes.Buffer{}, falsos: sessoes.NovosFalsos()}
	a.srv = httptest.NewUnstartedServer(nil)
	a.srv.Start()
	t.Cleanup(a.srv.Close)

	log := slog.New(slog.NewTextHandler(a.logs, nil))
	a.auth, err = oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: a.srv.URL, Apelidos: []string{apelido}, Log: log, Identidade: provedor})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.auth.Fechar() })

	mux := http.NewServeMux()
	mux.Handle("/teste-mcp", a.auth.Exigir(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ac, _ := oauth.AcessoDe(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]string{"conta": ac.Conta.ID, "email": ac.Conta.Email, "cliente": ac.ClienteID})
	})))
	mux.Handle("/", servidor.Novo(servidor.Opcoes{Contas: store, Sessoes: a.falsos.Fabrica(), Log: log, OAuth: a.auth}))
	a.srv.Config.Handler = mux

	a.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return a
}

type resposta struct {
	status int
	corpo  string
	h      http.Header
	resp   *http.Response
}

func (r resposta) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.corpo), &m); err != nil {
		t.Fatalf("JSON inválido (%d): %q", r.status, r.corpo)
	}
	return m
}

func (a *ambiente) fazer(t *testing.T, req *http.Request) resposta {
	t.Helper()
	resp, err := a.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resposta{resp.StatusCode, string(b), resp.Header, resp}
}

func (a *ambiente) get(t *testing.T, caminho string, cab ...string) resposta {
	t.Helper()
	req, _ := http.NewRequest("GET", a.srv.URL+caminho, nil)
	for i := 0; i+1 < len(cab); i += 2 {
		req.Header.Set(cab[i], cab[i+1])
	}
	return a.fazer(t, req)
}

func (a *ambiente) form(t *testing.T, caminho string, v url.Values, cab ...string) resposta {
	t.Helper()
	req, _ := http.NewRequest("POST", a.srv.URL+caminho, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i+1 < len(cab); i += 2 {
		req.Header.Set(cab[i], cab[i+1])
	}
	return a.fazer(t, req)
}

type cliente struct{ id, segredo string }

func (a *ambiente) registrar(t *testing.T, corpo map[string]any) (resposta, cliente) {
	t.Helper()
	b, _ := json.Marshal(corpo)
	req, _ := http.NewRequest("POST", a.srv.URL+"/register", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r := a.fazer(t, req)
	if r.status != http.StatusCreated {
		return r, cliente{}
	}
	m := r.json(t)
	seg, _ := m["client_secret"].(string)
	return r, cliente{m["client_id"].(string), seg}
}

func (a *ambiente) clienteClaude(t *testing.T) cliente {
	t.Helper()
	r, c := a.registrar(t, map[string]any{
		"redirect_uris": []string{callbackClaude}, "token_endpoint_auth_method": "none", "client_name": "Claude",
	})
	if r.status != http.StatusCreated {
		t.Fatalf("registro: %d %s", r.status, r.corpo)
	}
	return c
}

func desafio(verificador string) string {
	s := sha256.Sum256([]byte(verificador))
	return base64.RawURLEncoding.EncodeToString(s[:])
}

var (
	reTxn  = regexp.MustCompile(`name="txn" value="([^"]+)"`)
	reCSRF = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
)

type consentimento struct{ txn, csrf, cookie string }

// parear dá um número à conta, que o consentimento exige.
func (a *ambiente) parear(t *testing.T, email string) {
	t.Helper()
	conta, err := a.contas.ObterOuCriar(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	if a.falsos.Da(conta.ID) != nil {
		return
	}
	if r := a.form(t, "/parear", url.Values{"telefone": {"5511912345678"}}, "Remote-Email", email); r.status != http.StatusOK {
		t.Fatalf("/parear = %d %s", r.status, r.corpo)
	}
	if err := a.falsos.Da(conta.ID).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
}

// abrirConsentimento faz /authorize e GET /login como a pessoa, atrás do SSO.
func (a *ambiente) abrirConsentimento(t *testing.T, c cliente, email, verificador string) consentimento {
	t.Helper()
	a.parear(t, email)
	q := url.Values{
		"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {callbackClaude},
		"code_challenge": {desafio(verificador)}, "code_challenge_method": {"S256"},
		"state": {"estado-123"}, "scope": {"mcp"}, "resource": {a.srv.URL + "/mcp"},
	}
	r := a.get(t, "/authorize?"+q.Encode(), "Remote-Email", email)
	loc := r.h.Get("Location")
	if r.status != http.StatusFound || !strings.HasPrefix(loc, a.srv.URL+"/login?txn=") {
		t.Fatalf("/authorize = %d %q %s", r.status, loc, r.corpo)
	}
	r = a.get(t, strings.TrimPrefix(loc, a.srv.URL), "Remote-Email", email)
	if r.status != http.StatusOK {
		t.Fatalf("GET /login = %d %s", r.status, r.corpo)
	}
	for k, v := range map[string]string{"Cache-Control": "no-store", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
		if r.h.Get(k) != v {
			t.Errorf("/login: %s = %q, quero %q", k, r.h.Get(k), v)
		}
	}
	var ck *http.Cookie
	for _, x := range r.resp.Cookies() {
		if x.Name == "consentimento" {
			ck = x
		}
	}
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/login" {
		t.Fatalf("cookie CSRF ausente ou frouxo: %+v", ck)
	}
	txn, csrf := reTxn.FindStringSubmatch(r.corpo), reCSRF.FindStringSubmatch(r.corpo)
	if txn == nil || csrf == nil || csrf[1] != ck.Value {
		t.Fatalf("formulário sem txn/csrf: %s", r.corpo)
	}
	return consentimento{txn[1], csrf[1], ck.Value}
}

func (a *ambiente) aprovar(t *testing.T, c consentimento, email string) resposta {
	t.Helper()
	cab := []string{"Remote-Email", email}
	if c.cookie != "" {
		cab = append(cab, "Cookie", "consentimento="+c.cookie)
	}
	return a.form(t, "/login", url.Values{"txn": {c.txn}, "csrf": {c.csrf}}, cab...)
}

// codigo leva a pessoa do /authorize até o callback e devolve o código.
func (a *ambiente) codigo(t *testing.T, c cliente, email, verificador string) string {
	t.Helper()
	r := a.aprovar(t, a.abrirConsentimento(t, c, email, verificador), email)
	loc, _ := url.Parse(r.h.Get("Location"))
	if r.status != http.StatusFound || loc == nil || !strings.HasPrefix(loc.String(), callbackClaude+"?") {
		t.Fatalf("POST /login = %d %q", r.status, r.h.Get("Location"))
	}
	if loc.Query().Get("state") != "estado-123" || loc.Query().Get("code") == "" {
		t.Fatalf("callback sem code/state: %s", loc)
	}
	return loc.Query().Get("code")
}

func (a *ambiente) trocar(t *testing.T, c cliente, cod, verificador string) resposta {
	t.Helper()
	return a.form(t, "/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {cod}, "redirect_uri": {callbackClaude},
		"client_id": {c.id}, "code_verifier": {verificador},
	})
}

func (a *ambiente) tokens(t *testing.T, c cliente, email string) (acesso, refresh string) {
	t.Helper()
	v := "verificador-" + strings.Repeat("x", 40)
	r := a.trocar(t, c, a.codigo(t, c, email, v), v)
	if r.status != http.StatusOK {
		t.Fatalf("/token = %d %s", r.status, r.corpo)
	}
	m := r.json(t)
	return m["access_token"].(string), m["refresh_token"].(string)
}

func (a *ambiente) mcp(t *testing.T, token string) resposta {
	t.Helper()
	return a.get(t, "/teste-mcp", "Authorization", "Bearer "+token)
}

func TestMetadados(t *testing.T) {
	a := subir(t)
	m := a.get(t, "/.well-known/oauth-authorization-server").json(t)
	if m["issuer"] != a.srv.URL+"/" || m["token_endpoint"] != a.srv.URL+"/token" ||
		m["registration_endpoint"] != a.srv.URL+"/register" || m["revocation_endpoint"] != a.srv.URL+"/revoke" {
		t.Fatalf("metadados do servidor: %v", m)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		m = a.get(t, p).json(t)
		if m["resource"] != a.srv.URL+"/mcp" {
			t.Fatalf("%s: %v", p, m)
		}
	}
	// Quem chega pelo apelido vê o apelido.
	req, _ := http.NewRequest("GET", a.srv.URL+"/.well-known/oauth-protected-resource/mcp", nil)
	req.Host = "apelido.exemplo.dev"
	if m = a.fazer(t, req).json(t); m["resource"] != apelido+"/mcp" {
		t.Fatalf("apelido: %v", m)
	}
}

func TestFluxoCompleto(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	acesso, refresh := a.tokens(t, c, "a@x.com")

	r := a.mcp(t, acesso)
	if m := r.json(t); r.status != http.StatusOK || m["email"] != "a@x.com" || m["cliente"] != c.id {
		t.Fatalf("middleware: %d %s", r.status, r.corpo)
	}

	// refresh: novo par; o refresh antigo deixa de valer.
	r = a.form(t, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {c.id}})
	if r.status != http.StatusOK || r.h.Get("Cache-Control") != "no-store" {
		t.Fatalf("refresh: %d %s", r.status, r.corpo)
	}
	m := r.json(t)
	acesso2 := m["access_token"].(string)
	if m["refresh_token"] == refresh || m["expires_in"].(float64) != 3600 || m["scope"] != "mcp" || m["token_type"] != "Bearer" {
		t.Fatalf("resposta do refresh: %v", m)
	}
	if r := a.form(t, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {c.id}}); r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_grant" {
		t.Fatalf("refresh reusado: %d %s", r.status, r.corpo)
	}
	if r := a.mcp(t, acesso2); r.status != http.StatusOK {
		t.Fatalf("acesso novo: %d", r.status)
	}

	// revoke: o token revogado não passa mais no middleware.
	if r := a.form(t, "/revoke", url.Values{"token": {acesso2}, "client_id": {c.id}}); r.status != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.status, r.corpo)
	}
	r = a.mcp(t, acesso2)
	www := r.h.Get("WWW-Authenticate")
	if r.status != http.StatusUnauthorized || !strings.Contains(www, `resource_metadata="`+a.srv.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("token revogado: %d %q", r.status, www)
	}

	// Logs sem tokens.
	for _, tok := range []string{acesso, refresh, acesso2} {
		if strings.Contains(a.logs.String(), tok) {
			t.Fatal("log contém token")
		}
	}
}

func TestSemTokenResponde401ComRecurso(t *testing.T) {
	a := subir(t)
	for _, cab := range [][]string{nil, {"Authorization", "Bearer inexistente"}, {"Authorization", "Basic abc"}} {
		r := a.get(t, "/teste-mcp", cab...)
		if r.status != http.StatusUnauthorized || !strings.Contains(r.h.Get("WWW-Authenticate"), "resource_metadata=") {
			t.Fatalf("%v: %d %q", cab, r.status, r.h.Get("WWW-Authenticate"))
		}
	}
}

func TestCodigoSoValeUmaVez(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	v := strings.Repeat("v", 43)
	cod := a.codigo(t, c, "a@x.com", v)
	if r := a.trocar(t, c, cod, v); r.status != http.StatusOK {
		t.Fatalf("primeira troca: %d %s", r.status, r.corpo)
	}
	if r := a.trocar(t, c, cod, v); r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_grant" {
		t.Fatalf("segunda troca: %d %s", r.status, r.corpo)
	}
}

func TestCallbackForaDaListaERecusado(t *testing.T) {
	a := subir(t)
	for _, uri := range []string{"https://evil.example/cb", "https://claude.ai/api/mcp/auth_callback/x", "https://chatgpt.com/outra"} {
		r, _ := a.registrar(t, map[string]any{"redirect_uris": []string{uri}, "token_endpoint_auth_method": "none"})
		if r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_redirect_uri" {
			t.Fatalf("%s: %d %s", uri, r.status, r.corpo)
		}
	}
	for _, uri := range []string{"https://claude.com/api/mcp/auth_callback", "https://chatgpt.com/connector_platform_oauth_redirect", "https://chatgpt.com/connector/oauth/abc123"} {
		if r, _ := a.registrar(t, map[string]any{"redirect_uris": []string{uri}}); r.status != http.StatusCreated {
			t.Fatalf("%s recusado: %d %s", uri, r.status, r.corpo)
		}
	}
	// /authorize com callback que o cliente não registrou: erro direto, sem redirecionar.
	c := a.clienteClaude(t)
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {"https://evil.example/cb"}, "code_challenge": {desafio("x")}}
	r := a.get(t, "/authorize?"+q.Encode(), "Remote-Email", "a@x.com")
	if r.status != http.StatusBadRequest || r.h.Get("Location") != "" {
		t.Fatalf("/authorize com callback estranho: %d %q", r.status, r.h.Get("Location"))
	}
}

func TestPKCEErradoERecusado(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	v := strings.Repeat("a", 43)
	cod := a.codigo(t, c, "a@x.com", v)
	r := a.trocar(t, c, cod, strings.Repeat("b", 43))
	if r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_grant" {
		t.Fatalf("PKCE errado: %d %s", r.status, r.corpo)
	}
	// Sem code_challenge, o pedido volta ao callback com erro.
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {callbackClaude}, "state": {"s"}}
	r = a.get(t, "/authorize?"+q.Encode(), "Remote-Email", "a@x.com")
	loc, _ := url.Parse(r.h.Get("Location"))
	if r.status != http.StatusFound || loc.Query().Get("error") != "invalid_request" || loc.Query().Get("state") != "s" {
		t.Fatalf("sem code_challenge: %d %q", r.status, r.h.Get("Location"))
	}
	// Método plain é recusado.
	q.Set("code_challenge", "abc")
	q.Set("code_challenge_method", "plain")
	if r = a.get(t, "/authorize?"+q.Encode(), "Remote-Email", "a@x.com"); !strings.Contains(r.h.Get("Location"), "error=invalid_request") {
		t.Fatalf("plain aceito: %d %q", r.status, r.h.Get("Location"))
	}
}

func TestCSRFErradoERecusado(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	con := a.abrirConsentimento(t, c, "a@x.com", strings.Repeat("v", 43))

	errado := con
	errado.csrf = "outro"
	semCookie := con
	semCookie.cookie = ""
	for nome, x := range map[string]consentimento{"csrf errado": errado, "sem cookie": semCookie} {
		r := a.aprovar(t, x, "a@x.com")
		if r.status != http.StatusBadRequest || r.h.Get("Location") != "" {
			t.Fatalf("%s: %d %q", nome, r.status, r.h.Get("Location"))
		}
	}
	// Outra pessoa não aprova o pedido aberto por a@x.com.
	if r := a.aprovar(t, con, "b@x.com"); r.status != http.StatusBadRequest {
		t.Fatalf("aprovado por outra conta: %d", r.status)
	}
	if r := a.aprovar(t, con, "a@x.com"); r.status != http.StatusFound {
		t.Fatalf("aprovação certa depois das erradas: %d %s", r.status, r.corpo)
	}
}

func TestAuthorizeELoginExigemRemoteEmail(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {callbackClaude}, "code_challenge": {desafio("x")}}
	casos := []resposta{
		a.get(t, "/authorize?"+q.Encode()),
		a.get(t, "/login?txn=qualquer"),
		a.form(t, "/login", url.Values{"txn": {"qualquer"}, "csrf": {"x"}}, "Cookie", "consentimento=x"),
	}
	for i, r := range casos {
		if r.status != http.StatusUnauthorized || r.h.Get("Location") != "" {
			t.Fatalf("caso %d sem Remote-Email: %d %q", i, r.status, r.h.Get("Location"))
		}
		if strings.Contains(strings.ToLower(r.corpo), "whatsapp") {
			t.Fatalf("página sem login cita o produto: %s", r.corpo)
		}
	}
}

func TestTokenDaContaANuncaDevolveB(t *testing.T) {
	a := subir(t)
	c := a.clienteClaude(t)
	tokA, _ := a.tokens(t, c, "a@x.com")
	tokB, _ := a.tokens(t, c, "b@x.com")
	ma, mb := a.mcp(t, tokA).json(t), a.mcp(t, tokB).json(t)
	if ma["email"] != "a@x.com" || mb["email"] != "b@x.com" || ma["conta"] == mb["conta"] {
		t.Fatalf("A=%v B=%v", ma, mb)
	}
	contaA, err := a.contas.ObterOuCriar(t.Context(), "a@x.com")
	if err != nil || ma["conta"] != contaA.ID {
		t.Fatalf("conta do token A = %v, quero %s", ma["conta"], contaA.ID)
	}
}

func TestClienteComSegredo(t *testing.T) {
	a := subir(t)
	r, c := a.registrar(t, map[string]any{"redirect_uris": []string{callbackClaude}, "client_name": "ChatGPT"})
	if r.status != http.StatusCreated || len(c.segredo) != 64 || r.json(t)["token_endpoint_auth_method"] != "client_secret_post" {
		t.Fatalf("registro com segredo: %d %s", r.status, r.corpo)
	}
	v := strings.Repeat("s", 43)
	cod := a.codigo(t, c, "a@x.com", v)
	base := url.Values{"grant_type": {"authorization_code"}, "code": {cod}, "redirect_uri": {callbackClaude}, "client_id": {c.id}, "code_verifier": {v}}
	if r := a.form(t, "/token", base); r.status != http.StatusUnauthorized {
		t.Fatalf("sem segredo: %d %s", r.status, r.corpo)
	}
	base.Set("client_secret", "errado")
	if r := a.form(t, "/token", base); r.status != http.StatusUnauthorized {
		t.Fatalf("segredo errado: %d", r.status)
	}
	base.Set("client_secret", c.segredo)
	if r := a.form(t, "/token", base); r.status != http.StatusOK {
		t.Fatalf("segredo certo: %d %s", r.status, r.corpo)
	}
}

// O fixture foi gravado pelo próprio oauth.py do fork (Store.save e _hash).
func TestTokenNoFormatoDoForkEAceito(t *testing.T) {
	a := subir(t)
	conta, err := a.contas.ObterOuCriar(t.Context(), "arthur@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/oauth-fork.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n, err := a.auth.ImportarOAuthJSON(t.Context(), conta.ID, f)
	if err != nil || n.Clientes != 2 || n.Acessos != 1 || n.Refreshes != 1 || n.Vencidos != 1 {
		t.Fatalf("importação: %+v %v", n, err)
	}

	claude := "0b6f1c1e-7a52-4d0e-9c0b-1f7e5a3d2c10"
	r := a.mcp(t, "acesso-do-fork-fixture")
	if m := r.json(t); r.status != http.StatusOK || m["conta"] != conta.ID || m["cliente"] != claude {
		t.Fatalf("token do fork: %d %s", r.status, r.corpo)
	}
	if r := a.mcp(t, "acesso-vencido-do-fork"); r.status != http.StatusUnauthorized {
		t.Fatalf("token vencido do fork: %d", r.status)
	}
	r = a.form(t, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"refresh-do-fork-fixture"}, "client_id": {claude}})
	if r.status != http.StatusOK {
		t.Fatalf("refresh do fork: %d %s", r.status, r.corpo)
	}
	if m := a.mcp(t, r.json(t)["access_token"].(string)).json(t); m["conta"] != conta.ID {
		t.Fatalf("acesso renovado: %v", m)
	}
	// O segredo do cliente do fork continua valendo.
	chatgpt := "5d1e8b0a-3c4f-4a6b-8e2d-9f0a1b2c3d4e"
	if r := a.form(t, "/revoke", url.Values{"token": {"x"}, "client_id": {chatgpt}, "client_secret": {"segredo-do-chatgpt-no-fork"}}); r.status != http.StatusOK {
		t.Fatalf("segredo do fork: %d %s", r.status, r.corpo)
	}
	if r := a.form(t, "/revoke", url.Values{"token": {"x"}, "client_id": {chatgpt}, "client_secret": {"outro"}}); r.status != http.StatusUnauthorized {
		t.Fatalf("segredo errado aceito: %d", r.status)
	}
}

func importarFixture(t *testing.T, a *ambiente, contaID string) (oauth.Importados, error) {
	t.Helper()
	f, err := os.Open("testdata/oauth-fork.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return a.auth.ImportarOAuthJSON(t.Context(), contaID, f)
}

// Um refresh renovado (ou um acesso revogado) depois da virada não volta
// quando o importar roda de novo: o OAuth entra uma vez por conta.
func TestImportarOAuthNaoRessuscitaToken(t *testing.T) {
	a := subir(t)
	conta, err := a.contas.ObterOuCriar(t.Context(), "arthur@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importarFixture(t, a, conta.ID); err != nil {
		t.Fatal(err)
	}
	claude := "0b6f1c1e-7a52-4d0e-9c0b-1f7e5a3d2c10"
	velho := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"refresh-do-fork-fixture"}, "client_id": {claude}}
	if r := a.form(t, "/token", velho); r.status != http.StatusOK {
		t.Fatalf("refresh do fork: %d %s", r.status, r.corpo)
	}
	n, err := importarFixture(t, a, conta.ID)
	if err != nil || !n.JaImportado || n.Acessos+n.Refreshes+n.Clientes != 0 {
		t.Fatalf("segunda importação: %+v %v", n, err)
	}
	if r := a.form(t, "/token", velho); r.status == http.StatusOK {
		t.Fatalf("refresh renovado voltou a valer depois da segunda importação")
	}
}

// O oauth.json de uma conta importado com o e-mail de outra é recusado e não
// muda o dono dos tokens.
func TestImportarOAuthRecusaTokenDeOutraConta(t *testing.T) {
	a := subir(t)
	arthur, _ := a.contas.ObterOuCriar(t.Context(), "arthur@exemplo.com")
	pai, err := a.contas.ObterOuCriar(t.Context(), "pai@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importarFixture(t, a, arthur.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := importarFixture(t, a, pai.ID); !errors.Is(err, oauth.ErrTokenDeOutraConta) {
		t.Fatalf("importação na conta errada: %v", err)
	}
	if m := a.mcp(t, "acesso-do-fork-fixture").json(t); m["conta"] != arthur.ID {
		t.Fatalf("token mudou de dono: %v", m)
	}
	// Nada ficou marcado: a conta do pai ainda recebe o oauth.json dela.
	doPai := `{"clients":{},"access":{"` + oauth.Hash("acesso-do-pai") + `":{"client_id":"c","scopes":[],"expires_at":null}},"refresh":{}}`
	n, err := a.auth.ImportarOAuthJSON(t.Context(), pai.ID, strings.NewReader(doPai))
	if err != nil || n.JaImportado || n.Acessos != 1 {
		t.Fatalf("oauth.json do pai depois da recusa: %+v %v", n, err)
	}
	if m := a.mcp(t, "acesso-do-pai").json(t); m["conta"] != pai.ID {
		t.Fatalf("token do pai: %v", m)
	}
}

// Conta que já tem token emitido pelo hub não recebe o oauth.json.
func TestImportarOAuthPulaContaComToken(t *testing.T) {
	a := subir(t)
	conta, _ := a.contas.ObterOuCriar(t.Context(), "arthur@exemplo.com")
	if err := a.auth.GravarToken(t.Context(), oauth.Token{Hash: oauth.Hash("do-hub"), Tipo: "access", ContaID: conta.ID,
		ClientID: "c", Escopos: []string{oauth.Escopo}, ExpiraEm: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	n, err := importarFixture(t, a, conta.ID)
	if err != nil || !n.JaImportado {
		t.Fatalf("importação em conta com token: %+v %v", n, err)
	}
	if r := a.mcp(t, "acesso-do-fork-fixture"); r.status != http.StatusUnauthorized {
		t.Fatalf("token do fork entrou numa conta que já tinha OAuth: %d", r.status)
	}
}

func TestHashIgualAoDoFork(t *testing.T) {
	// sha256("acesso-do-fork-fixture") em hex, calculado fora (sha256sum).
	if h := oauth.Hash("acesso-do-fork-fixture"); h != "fb1164267f7acbbb30168e877cc6e5cdfa348f64524f1fff3135b98be2186d88" {
		t.Fatalf("hash = %s", h)
	}
}
