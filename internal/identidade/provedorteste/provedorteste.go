// Package provedorteste é um provedor de login (OIDC) de mentira, com a chave
// da pessoa, para os testes.
package provedorteste

import (
	"crypto"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
)

const (
	ClienteID = "hub"
	Segredo   = "segredo do hub+/"
)

type entrada struct{ sub, nonce, desafio, retorno string }

// Provedor é o provedor de mentira. Pessoas vai do ID ao e-mail.
type Provedor struct {
	*httptest.Server

	mu      sync.Mutex
	Pessoas map[string]string
	codigos map[string]entrada
	// Mexer altera as claims antes de assinar.
	Mexer func(claims map[string]any)
	// Fora faz tudo responder 503.
	Fora bool
	// Consultas conta os pedidos de chave pública.
	Consultas int
	chave     *rsa.PrivateKey
}

var chaveRSA = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// Subir liga o provedor com essas pessoas (ID → e-mail).
func Subir(t testing.TB, pessoas map[string]string) *Provedor {
	t.Helper()
	p := &Provedor{Pessoas: pessoas, codigos: map[string]entrada{}, chave: chaveRSA()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		responder(w, map[string]string{"issuer": p.URL, "authorization_endpoint": p.URL + "/autorizar", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/jwks", "person_key_endpoint": p.URL + "/chave"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		responder(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "kid": "k1", "n": b64(p.chave.N.Bytes()), "e": "AQAB"}}})
	})
	mux.HandleFunc("POST /chave", p.publica)
	mux.HandleFunc("POST /token", p.token)
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		fora := p.Fora
		p.mu.Unlock()
		if fora {
			http.Error(w, "fora", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

// Cliente é o cliente do hub neste provedor.
func (p *Provedor) Cliente(t testing.TB) *identidade.Provedor {
	t.Helper()
	c, err := identidade.Novo(identidade.Opcoes{Emissor: p.URL, ClienteID: ClienteID, Segredo: Segredo})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Mudar roda f com o provedor travado.
func (p *Provedor) Mudar(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

// Entrar faz o papel do navegador: a pessoa entra e o provedor a devolve ao
// endereço de volta, com o código.
func (p *Provedor) Entrar(t testing.TB, autorizar, sub string) *url.URL {
	t.Helper()
	u, err := url.Parse(autorizar)
	if err != nil || !strings.HasPrefix(autorizar, p.URL+"/autorizar?") {
		t.Fatalf("não é o endereço de login do provedor: %q", autorizar)
	}
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != ClienteID || q.Get("code_challenge_method") != "S256" ||
		!strings.Contains(q.Get("scope"), "openid") || q.Get("nonce") == "" || q.Get("state") == "" {
		t.Fatalf("pedido de login incompleto: %v", q)
	}
	cod := rand.Text()
	p.Mudar(func() { p.codigos[cod] = entrada{sub, q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")} })
	volta, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	volta.RawQuery = url.Values{"code": {cod}, "state": {q.Get("state")}, "iss": {p.URL}}.Encode()
	return volta
}

// Privada é a chave privada da pessoa, sempre a mesma para o mesmo ID.
func Privada(sub string) []byte {
	k, err := hkdf.Key(sha256.New, []byte("segredo do provedor de teste"), nil, sub, cofre.Tamanho)
	if err != nil {
		panic(err)
	}
	return k
}

func autenticado(r *http.Request) bool {
	u, s, ok := r.BasicAuth()
	u, err1 := url.QueryUnescape(u)
	s, err2 := url.QueryUnescape(s)
	return ok && err1 == nil && err2 == nil && u == ClienteID && s == Segredo
}

func (p *Provedor) publica(w http.ResponseWriter, r *http.Request) {
	var c struct{ Email string }
	if !autenticado(r) || json.NewDecoder(r.Body).Decode(&c) != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Consultas++
	for sub, email := range p.Pessoas {
		if strings.EqualFold(email, c.Email) {
			k, _ := cofre.Publica(Privada(sub))
			responder(w, map[string]string{"sub": sub, "public_key": b64(k)})
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func (p *Provedor) token(w http.ResponseWriter, r *http.Request) {
	if !autenticado(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.codigos[r.PostFormValue("code")]
	delete(p.codigos, r.PostFormValue("code"))
	v := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !ok || b64(v[:]) != e.desafio || r.PostFormValue("redirect_uri") != e.retorno {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c := map[string]any{"iss": p.URL, "aud": ClienteID, "sub": e.sub, "email": p.Pessoas[e.sub], "nonce": e.nonce,
		"exp": time.Now().Add(5 * time.Minute).Unix(), "person_key": b64(Privada(e.sub))}
	if p.Mexer != nil {
		p.Mexer(c)
	}
	cab, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	corpo, _ := json.Marshal(c)
	assinar := b64(cab) + "." + b64(corpo)
	h := sha256.Sum256([]byte(assinar))
	s, err := rsa.SignPKCS1v15(rand.Reader, p.chave, crypto.SHA256, h[:])
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	responder(w, map[string]string{"id_token": assinar + "." + b64(s), "token_type": "Bearer", "access_token": "x"})
}

func responder(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
