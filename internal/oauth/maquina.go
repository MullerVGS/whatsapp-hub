package oauth

// Rotas de máquina: chamadas pela nuvem do Claude e do ChatGPT, sem SSO.
// Nenhuma delas lê Remote-Email. A validação segue a do SDK MCP Python 1.x
// que o fork usava (handlers register, token e revoke).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const limiteCorpo = 1 << 20

func cors(h http.HandlerFunc, metodos string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", metodos)
			w.Header().Set("Access-Control-Allow-Headers", "mcp-protocol-version")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusOK)
			return
		}
		if !strings.Contains(metodos, r.Method) {
			w.Header().Set("Allow", metodos)
			http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limiteCorpo)
		h(w, r)
	})
}

func escreverJSON(w http.ResponseWriter, status int, v any, cabecalhos ...string) {
	for i := 0; i+1 < len(cabecalhos); i += 2 {
		w.Header().Set(cabecalhos[i], cabecalhos[i+1])
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type erroOAuth struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// --- metadados ---------------------------------------------------------------

type metadadosAS struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	RevocationAuthMethodsSupported    []string `json:"revocation_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
}

type metadadosRecurso struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// O issuer leva a barra final, como o AnyHttpUrl do fork serializava: assim
// clientes que guardaram o issuer não enxergam troca de servidor na virada.
func (s *Servico) metadadosServidor(w http.ResponseWriter, r *http.Request) {
	b := s.base(r)
	metodos := []string{"client_secret_post", "client_secret_basic"}
	escreverJSON(w, http.StatusOK, metadadosAS{
		Issuer:                            b + "/",
		AuthorizationEndpoint:             b + "/authorize",
		TokenEndpoint:                     b + "/token",
		RegistrationEndpoint:              b + "/register",
		ScopesSupported:                   []string{Escopo},
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: metodos,
		RevocationEndpoint:                b + "/revoke",
		RevocationAuthMethodsSupported:    metodos,
		CodeChallengeMethodsSupported:     []string{"S256"},
	}, "Cache-Control", "public, max-age=3600")
}

func (s *Servico) metadadosRecurso(w http.ResponseWriter, r *http.Request) {
	b := s.base(r)
	escreverJSON(w, http.StatusOK, metadadosRecurso{
		Resource:               b + CaminhoRecurso,
		AuthorizationServers:   []string{b + "/"},
		ScopesSupported:        []string{Escopo},
		BearerMethodsSupported: []string{"header"},
	}, "Cache-Control", "public, max-age=3600")
}

// --- registro (RFC 7591) -----------------------------------------------------

func (s *Servico) registrar(w http.ResponseWriter, r *http.Request) {
	recusar := func(codigo, desc string) {
		escreverJSON(w, http.StatusBadRequest, erroOAuth{codigo, desc})
	}
	var c Cliente
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		recusar("invalid_client_metadata", "corpo JSON inválido")
		return
	}
	if len(c.RedirectURIs) == 0 {
		recusar("invalid_client_metadata", "redirect_uris é obrigatório")
		return
	}
	for _, u := range c.RedirectURIs {
		if p, err := url.Parse(u); err != nil || p.Scheme == "" || p.Host == "" {
			recusar("invalid_client_metadata", "redirect_uri inválido")
			return
		}
	}
	switch c.TokenEndpointAuthMethod {
	case "":
		c.TokenEndpointAuthMethod = "client_secret_post"
	case "none", "client_secret_post", "client_secret_basic":
	default:
		recusar("invalid_client_metadata", "token_endpoint_auth_method não suportado")
		return
	}
	if c.Scope == "" {
		c.Scope = Escopo
	} else {
		for _, e := range strings.Fields(c.Scope) {
			if e != Escopo {
				recusar("invalid_client_metadata", "escopo não suportado: "+e)
				return
			}
		}
	}
	if len(c.GrantTypes) == 0 {
		c.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if !slices.Contains(c.GrantTypes, "authorization_code") || !slices.Contains(c.GrantTypes, "refresh_token") {
		recusar("invalid_client_metadata", "grant_types must be authorization_code and refresh_token")
		return
	}
	if len(c.ResponseTypes) == 0 {
		c.ResponseTypes = []string{"code"}
	}
	if !slices.Contains(c.ResponseTypes, "code") {
		recusar("invalid_client_metadata", "response_types must include 'code' for authorization_code grant")
		return
	}
	for _, u := range c.RedirectURIs {
		if !s.callbackAceito(u) {
			recusar("invalid_redirect_uri", "redirect_uri não permitido neste servidor")
			return
		}
	}
	c.ClientID = uuid4()
	c.ClientIDIssuedAt = time.Now().Unix()
	c.ClientSecret, c.ClientSecretExpiresAt = "", 0
	if c.TokenEndpointAuthMethod != "none" {
		c.ClientSecret = segredoHex()
	}
	if err := s.GravarCliente(r.Context(), c); err != nil {
		s.log.Error("oauth: gravar cliente", "erro", err)
		escreverJSON(w, http.StatusInternalServerError, erroOAuth{"server_error", ""})
		return
	}
	s.log.Info("oauth: cliente registrado", "client_id", c.ClientID, "nome", c.ClientName)
	escreverJSON(w, http.StatusCreated, c)
}

// segredoHex imita secrets.token_hex(32).
func segredoHex() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// --- autenticação do cliente (ClientAuthenticator do SDK) --------------------

// autenticarCliente confere client_id e segredo conforme o método registrado.
func (s *Servico) autenticarCliente(r *http.Request) (*Cliente, string) {
	id := r.PostForm.Get("client_id")
	if id == "" {
		return nil, "Missing client_id"
	}
	c, err := s.cliente(r.Context(), id)
	if err != nil || c == nil {
		return nil, "Invalid client_id"
	}
	var segredo string
	switch c.TokenEndpointAuthMethod {
	case "client_secret_basic":
		u, p, ok := r.BasicAuth()
		if !ok {
			return nil, "Missing or invalid Basic authentication in Authorization header"
		}
		uu, err1 := url.QueryUnescape(u)
		pp, err2 := url.QueryUnescape(p)
		if err1 != nil || err2 != nil || uu != id {
			return nil, "Client ID mismatch in Basic auth"
		}
		segredo = pp
	case "client_secret_post", "":
		segredo = r.PostForm.Get("client_secret")
	case "none":
	default:
		return nil, "Unsupported auth method"
	}
	if c.segredoHash != "" {
		if segredo == "" {
			return nil, "Client secret is required"
		}
		if subtle.ConstantTimeCompare([]byte(Hash(segredo)), []byte(c.segredoHash)) != 1 {
			return nil, "Invalid client_secret"
		}
		if c.ClientSecretExpiresAt != 0 && c.ClientSecretExpiresAt < time.Now().Unix() {
			return nil, "Client secret has expired"
		}
	}
	return c, ""
}

// --- /token ------------------------------------------------------------------

type respostaToken struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func (s *Servico) token(w http.ResponseWriter, r *http.Request) {
	semCache := []string{"Cache-Control", "no-store", "Pragma", "no-cache"}
	responder := func(status int, v any) { escreverJSON(w, status, v, semCache...) }
	falha := func(codigo, desc string) { responder(http.StatusBadRequest, erroOAuth{codigo, desc}) }

	if err := r.ParseForm(); err != nil {
		falha("invalid_request", "formulário inválido")
		return
	}
	cli, motivo := s.autenticarCliente(r)
	if cli == nil {
		responder(http.StatusUnauthorized, erroOAuth{"unauthorized_client", motivo})
		return
	}
	f := r.PostForm
	tipo := f.Get("grant_type")
	if tipo != "authorization_code" && tipo != "refresh_token" {
		falha("invalid_request", "grant_type inválido")
		return
	}
	if !slices.Contains(cli.GrantTypes, tipo) {
		falha("unsupported_grant_type", "grant_type não registrado para o cliente")
		return
	}

	switch tipo {
	case "authorization_code":
		if f.Get("code") == "" || f.Get("code_verifier") == "" {
			falha("invalid_request", "code e code_verifier são obrigatórios")
			return
		}
		cod, ok := s.pegarCodigo(f.Get("code"), cli.ClientID)
		if !ok {
			falha("invalid_grant", "authorization code does not exist")
			return
		}
		esperado := ""
		if cod.redirectExplicito {
			esperado = cod.redirectURI
		}
		if f.Get("redirect_uri") != esperado {
			falha("invalid_request", "redirect_uri did not match the one used when creating auth code")
			return
		}
		soma := sha256.Sum256([]byte(f.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(soma[:]) != cod.desafio {
			falha("invalid_grant", "incorrect code_verifier")
			return
		}
		if !s.consumirCodigo(f.Get("code")) {
			falha("invalid_grant", "código já usado")
			return
		}
		resp, err := s.emitirDoCodigo(r.Context(), cod, cli.ClientID)
		if err != nil {
			s.log.Error("oauth: emitir token", "erro", err)
			responder(http.StatusInternalServerError, erroOAuth{"server_error", ""})
			return
		}
		responder(http.StatusOK, resp)

	case "refresh_token":
		antigo, err := s.tokenValido(r.Context(), "refresh", f.Get("refresh_token"))
		if err != nil {
			s.log.Error("oauth: ler refresh", "erro", err)
			responder(http.StatusInternalServerError, erroOAuth{"server_error", ""})
			return
		}
		if antigo == nil || antigo.ClientID != cli.ClientID {
			falha("invalid_grant", "refresh token does not exist")
			return
		}
		escopos := antigo.Escopos
		if sc := f.Get("scope"); sc != "" {
			escopos = strings.Split(sc, " ")
			for _, e := range escopos {
				if !slices.Contains(antigo.Escopos, e) {
					falha("invalid_scope", "cannot request scope `"+e+"` not provided by refresh token")
					return
				}
			}
		}
		privada, err := s.privadaDoToken(r.Context(), antigo, f.Get("refresh_token"))
		if errors.Is(err, ErrSemChave) {
			// Conector que não renovou durante a transição: a pessoa reconecta.
			s.log.Info("oauth: conector sem a chave da conta", "conta", antigo.ContaID, "client_id", cli.ClientID)
			falha("invalid_grant", "refresh token does not exist")
			return
		}
		if err == nil {
			err = s.primeiroUso(r.Context(), antigo)
		}
		if err != nil {
			s.log.Error("oauth: abrir a chave da conta", "erro", err)
			responder(http.StatusInternalServerError, erroOAuth{"server_error", ""})
			return
		}
		resp, err := s.emitir(r.Context(), antigo.ContaID, cli.ClientID, escopos, antigo.Resource, privada, antigo)
		if errors.Is(err, errRefreshUsado) {
			falha("invalid_grant", "refresh token does not exist")
			return
		}
		if err != nil {
			s.log.Error("oauth: emitir token", "erro", err)
			responder(http.StatusInternalServerError, erroOAuth{"server_error", ""})
			return
		}
		responder(http.StatusOK, resp)
	}
}

// emitirDoCodigo emite o primeiro par de um consentimento. Sem a privada no
// código (autorizado antes de a conta ter chave), usa a da transição.
func (s *Servico) emitirDoCodigo(ctx context.Context, c codigo, clientID string) (respostaToken, error) {
	privada := c.privada
	if privada == nil {
		k, err := s.chave(ctx, c.contaID)
		if err != nil {
			return respostaToken{}, err
		}
		if k != nil {
			if len(k.privada) == 0 {
				return respostaToken{}, ErrSemChave
			}
			privada = k.privada
		}
	}
	return s.emitir(ctx, c.contaID, clientID, c.escopos, c.resource, privada, nil)
}

// --- /revoke (RFC 7009) ------------------------------------------------------

func (s *Servico) revogar(w http.ResponseWriter, r *http.Request) {
	semCache := []string{"Cache-Control", "no-store", "Pragma", "no-cache"}
	if err := r.ParseForm(); err != nil {
		escreverJSON(w, http.StatusBadRequest, erroOAuth{"invalid_request", "formulário inválido"})
		return
	}
	cli, motivo := s.autenticarCliente(r)
	if cli == nil {
		escreverJSON(w, http.StatusUnauthorized, erroOAuth{"unauthorized_client", motivo})
		return
	}
	tok := r.PostForm.Get("token")
	if tok == "" {
		escreverJSON(w, http.StatusBadRequest, erroOAuth{"invalid_request", "token é obrigatório"})
		return
	}
	tipos := []string{"access", "refresh"}
	if r.PostForm.Get("token_type_hint") == "refresh_token" {
		tipos = []string{"refresh", "access"}
	}
	for _, tipo := range tipos {
		t, err := s.tokenValido(r.Context(), tipo, tok)
		if err != nil {
			s.log.Error("oauth: ler token", "erro", err)
			break
		}
		if t == nil {
			continue
		}
		// Token de outro cliente: responde 200 sem revogar, como o SDK.
		if t.ClientID == cli.ClientID {
			err := s.primeiroUso(r.Context(), t)
			if err == nil {
				err = s.apagarToken(r.Context(), t.Hash)
			}
			if err != nil {
				s.log.Error("oauth: revogar", "erro", err)
			} else {
				s.log.Info("oauth: token revogado", "conta", t.ContaID, "client_id", t.ClientID, "tipo", tipo)
			}
		}
		break
	}
	for i := 0; i < len(semCache); i += 2 {
		w.Header().Set(semCache[i], semCache[i+1])
	}
	w.WriteHeader(http.StatusOK)
}
