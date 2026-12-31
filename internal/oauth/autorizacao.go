package oauth

// /authorize e /login: as únicas rotas OAuth atrás do SSO. As duas recusam
// pedido sem Remote-Email; o pedido fica preso ao e-mail de quem o abriu.

import (
	"crypto/subtle"
	"embed"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/painel/estaticos"
)

// Modelos é a página de consentimento, montada com o CSS do painel (o teste
// de estilo do painel também a varre).
//
//go:embed modelos/*.html
var Modelos embed.FS

var modelos = template.Must(template.New("").Funcs(template.FuncMap{"estatico": estaticos.URL}).ParseFS(Modelos, "modelos/*.html"))

const cookieCSRF = "consentimento"

type pedido struct {
	expira            time.Time
	email             string
	clientID          string
	escopos           []string
	desafio           string
	redirectURI       string
	redirectExplicito bool
	state             string
	resource          string
}

type codigo struct {
	expira            time.Time
	contaID           string
	clientID          string
	escopos           []string
	desafio           string
	redirectURI       string
	redirectExplicito bool
	resource          string
	// privada é a chave da conta, aberta no login da pessoa. Só em memória.
	privada []byte
}

func cabecalhosPagina(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

type dadosPagina struct {
	Titulo   string
	Mensagem string
	Cliente  string
	Email    string
	Pedido   string
	CSRF     string
}

func (s *Servico) pagina(w http.ResponseWriter, status int, d dadosPagina) {
	cabecalhosPagina(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := modelos.ExecuteTemplate(w, "login.html", d); err != nil {
		s.log.Error("oauth: renderizar página", "erro", err)
	}
}

func (s *Servico) semLogin(w http.ResponseWriter) {
	s.pagina(w, http.StatusUnauthorized, dadosPagina{Titulo: "Acesso restrito", Mensagem: "Entre pelo endereço do serviço para continuar."})
}

func (s *Servico) expirado(w http.ResponseWriter) {
	s.pagina(w, http.StatusBadRequest, dadosPagina{Titulo: "Pedido expirado",
		Mensagem: "Pedido de autorização expirado. Volte ao aplicativo e conecte de novo."})
}

func emailDo(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(r.Header.Get(CabecalhoEmail)))
}

// redirecionar monta o callback com os parâmetros, como construct_redirect_uri.
func redirecionar(w http.ResponseWriter, r *http.Request, base string, params map[string]string) {
	u, err := url.Parse(base)
	if err != nil {
		http.Error(w, "redirect_uri inválido", http.StatusBadRequest)
		return
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	cabecalhosPagina(w)
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// autorizar valida o pedido como o AuthorizationHandler do SDK e manda para
// a página de consentimento.
func (s *Servico) autorizar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
		return
	}
	email := emailDo(r)
	if email == "" {
		s.semLogin(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limiteCorpo)
	if err := r.ParseForm(); err != nil {
		escreverJSON(w, http.StatusBadRequest, erroOAuth{"invalid_request", "pedido inválido"}, "Cache-Control", "no-store")
		return
	}
	p := r.Form
	if r.Method == http.MethodPost {
		p = r.PostForm
	}
	state := p.Get("state")

	// Erro antes de ter cliente e callback confiáveis: JSON direto para a pessoa.
	direto := func(codigo, desc string) {
		escreverJSON(w, http.StatusBadRequest, struct {
			erroOAuth
			State string `json:"state,omitempty"`
		}{erroOAuth{codigo, desc}, state}, "Cache-Control", "no-store")
	}

	cli, err := s.cliente(r.Context(), p.Get("client_id"))
	if err != nil {
		s.log.Error("oauth: ler cliente", "erro", err)
		direto("server_error", "")
		return
	}
	if cli == nil {
		direto("invalid_request", "Client ID não encontrado")
		return
	}
	redirect := p.Get("redirect_uri")
	explicito := p.Has("redirect_uri")
	switch {
	case explicito && !slices.Contains(cli.RedirectURIs, redirect):
		direto("invalid_request", "redirect_uri não registrado para o cliente")
		return
	case !explicito && len(cli.RedirectURIs) == 1:
		redirect = cli.RedirectURIs[0]
	case !explicito:
		direto("invalid_request", "redirect_uri é obrigatório quando o cliente tem vários registrados")
		return
	}
	if !s.callbackAceito(redirect) {
		direto("invalid_request", "redirect_uri não permitido")
		return
	}

	// Daqui em diante o erro volta para o callback, com o state.
	devolver := func(codigo, desc string) {
		redirecionar(w, r, redirect, map[string]string{"error": codigo, "error_description": desc, "state": state})
	}
	if rt := p.Get("response_type"); rt != "code" {
		if rt == "" {
			devolver("invalid_request", "response_type é obrigatório")
		} else {
			devolver("unsupported_response_type", "só response_type=code")
		}
		return
	}
	if p.Get("code_challenge") == "" {
		devolver("invalid_request", "code_challenge é obrigatório")
		return
	}
	if m := p.Get("code_challenge_method"); m != "" && m != "S256" {
		devolver("invalid_request", "code_challenge_method precisa ser S256")
		return
	}
	escopos := []string{Escopo}
	if p.Has("scope") {
		escopos = strings.Split(p.Get("scope"), " ")
		registrados := strings.Fields(cli.Scope)
		for _, e := range escopos {
			if !slices.Contains(registrados, e) {
				devolver("invalid_scope", "Client was not registered with scope "+e)
				return
			}
		}
	}

	txn := aleatorio(24)
	s.mu.Lock()
	s.limpar()
	s.pedidos[txn] = pedido{
		expira: time.Now().Add(duracaoPedido), email: email, clientID: cli.ClientID,
		escopos: escopos, desafio: p.Get("code_challenge"), redirectURI: redirect,
		redirectExplicito: explicito, state: state, resource: p.Get("resource"),
	}
	s.mu.Unlock()
	cabecalhosPagina(w)
	http.Redirect(w, r, s.baseDoLogin(r)+"/login?txn="+url.QueryEscape(txn), http.StatusFound)
}

func (s *Servico) faltaParear(contaID string) bool {
	if s.Restauro != nil && s.Restauro.Falta(contaID) {
		return false
	}
	return s.Pareamento != nil && !s.Pareamento.Pareada(contaID)
}

// login é a página de consentimento: GET mostra, POST aprova e emite o código.
// Conta sem número pareado pareia antes, na mesma página.
func (s *Servico) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
		return
	}
	email := emailDo(r)
	if email == "" {
		s.semLogin(w)
		return
	}
	conta, err := s.contas.ObterOuCriar(r.Context(), email)
	if err != nil {
		s.log.Error("oauth: obter conta", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}

	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, limiteCorpo)
		if err := r.ParseForm(); err != nil {
			s.expirado(w)
			return
		}
		txn, csrf := r.PostForm.Get("txn"), r.PostForm.Get("csrf")
		ck, _ := r.Cookie(cookieCSRF)
		faltaParear := s.faltaParear(conta.ID)
		s.mu.Lock()
		p, ok := s.pedidos[txn]
		valido := ok && p.expira.After(time.Now()) && p.email == email &&
			ck != nil && ck.Value != "" && subtle.ConstantTimeCompare([]byte(csrf), []byte(ck.Value)) == 1
		if !valido {
			s.mu.Unlock()
			s.expirado(w)
			return
		}
		if faltaParear {
			// Desparearam com a página aberta: o GET mostra o pareamento.
			s.mu.Unlock()
			cabecalhosPagina(w)
			http.Redirect(w, r, s.base(r)+"/login?txn="+url.QueryEscape(txn), http.StatusSeeOther)
			return
		}
		if s.identidade != nil {
			s.mu.Unlock()
			s.irAoProvedor(w, r, conta.ID, txn, p)
			return
		}
		delete(s.pedidos, txn)
		s.mu.Unlock()
		apagarCookie(w, cookieCSRF, http.SameSiteStrictMode)
		s.concluir(w, r, conta.ID, p, nil)
		return
	}

	txn := r.URL.Query().Get("txn")
	s.mu.Lock()
	p, ok := s.pedidos[txn]
	s.mu.Unlock()
	if !ok || !p.expira.After(time.Now()) || p.email != email {
		s.expirado(w)
		return
	}
	nome := "Um aplicativo"
	if cli, err := s.cliente(r.Context(), p.clientID); err == nil && cli != nil && cli.ClientName != "" {
		nome = cli.ClientName
	}
	if s.faltaParear(conta.ID) {
		cabecalhosPagina(w)
		s.Pareamento.PaginaParear(w, r, conta, nome)
		return
	}
	csrf := aleatorio(24)
	http.SetCookie(w, &http.Cookie{Name: cookieCSRF, Value: csrf, Path: "/login", MaxAge: int(duracaoPedido / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	s.pagina(w, http.StatusOK, dadosPagina{Titulo: "Autorizar acesso", Cliente: nome, Email: conta.Email, Pedido: txn, CSRF: csrf})
}

// concluir dá o código ao aplicativo: a pessoa autorizou.
func (s *Servico) concluir(w http.ResponseWriter, r *http.Request, contaID string, p pedido, privada []byte) {
	cod := aleatorio(32)
	s.mu.Lock()
	s.codigos[cod] = codigo{
		expira: time.Now().Add(duracaoCodigo), contaID: contaID, clientID: p.clientID,
		escopos: p.escopos, desafio: p.desafio, redirectURI: p.redirectURI,
		redirectExplicito: p.redirectExplicito, resource: p.resource, privada: privada,
	}
	s.mu.Unlock()
	s.log.Info("oauth: acesso autorizado", "conta", contaID, "client_id", p.clientID)
	if err := s.marcarAutorizado(r.Context(), contaID, p.clientID); err != nil {
		s.log.Warn("oauth: guardar data da autorização", "conta", contaID, "erro", err)
	}
	redirecionar(w, r, p.redirectURI, map[string]string{"code": cod, "state": p.state})
}

func apagarCookie(w http.ResponseWriter, nome string, mesmoSite http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: nome, Value: "", Path: "/login", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: mesmoSite})
}

// limpar descarta pedidos, logins e códigos vencidos; chame com s.mu travado.
func (s *Servico) limpar() {
	agora := time.Now()
	for k, v := range s.pedidos {
		if !v.expira.After(agora) {
			delete(s.pedidos, k)
		}
	}
	for k, v := range s.codigos {
		if !v.expira.After(agora) {
			delete(s.codigos, k)
		}
	}
	for k, v := range s.entradas {
		if !v.expira.After(agora) {
			delete(s.entradas, k)
		}
	}
}

// pegarCodigo devolve o código vigente do cliente, sem consumi-lo.
func (s *Servico) pegarCodigo(cod, clientID string) (codigo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.codigos[cod]
	if !ok || c.clientID != clientID || !c.expira.After(time.Now()) {
		return codigo{}, false
	}
	return c, true
}

// consumirCodigo apaga o código; falso se outro pedido já o usou.
func (s *Servico) consumirCodigo(cod string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.codigos[cod]; !ok {
		return false
	}
	delete(s.codigos, cod)
	return true
}
