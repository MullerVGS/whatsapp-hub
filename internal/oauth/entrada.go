package oauth

// Login no provedor (OIDC) depois do Autorizar: é o que traz a chave da
// pessoa e reabre a da conta. O Remote-Email do SSO não basta para isso.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
)

const (
	// caminhoRetorno fica atrás do SSO, como o resto de /login.
	caminhoRetorno = "/login/retorno"
	cookieEntrada  = "entrada"
	duracaoEntrada = 10 * time.Minute
)

// entrada é um login no provedor em andamento, de um pedido já autorizado.
type entrada struct {
	expira             time.Time
	pedido             pedido
	contaID            string
	nonce, verificador string
}

// baseDoLogin é o endereço das páginas de login. Com o provedor é sempre o
// principal: é o único endereço de volta cadastrado lá, e o cookie precisa
// ser do mesmo.
func (s *Servico) baseDoLogin(r *http.Request) string {
	if s.identidade != nil {
		return s.bases[0].String()
	}
	return s.base(r)
}

func (s *Servico) enderecoRetorno() string { return s.bases[0].String() + caminhoRetorno }

// irAoProvedor manda a pessoa entrar no provedor. O pedido só é consumido
// quando há para onde ir, para ela poder tentar de novo.
func (s *Servico) irAoProvedor(w http.ResponseWriter, r *http.Request, contaID, txn string, p pedido) {
	state, nonce, verificador := aleatorio(24), aleatorio(24), aleatorio(48)
	d := sha256.Sum256([]byte(verificador))
	destino, err := s.identidade.URLAutorizar(r.Context(), s.enderecoRetorno(), state, nonce, base64.RawURLEncoding.EncodeToString(d[:]))
	if err != nil {
		s.log.Error("oauth: provedor de login", "erro", err)
		s.pagina(w, http.StatusServiceUnavailable, dadosPagina{Titulo: "Login indisponível",
			Mensagem: "O login não respondeu. Volte e tente de novo em alguns minutos. Os aplicativos já conectados seguem funcionando."})
		return
	}
	s.mu.Lock()
	if _, ok := s.pedidos[txn]; !ok {
		s.mu.Unlock()
		s.expirado(w)
		return
	}
	delete(s.pedidos, txn)
	s.limpar()
	s.entradas[state] = entrada{expira: time.Now().Add(duracaoEntrada), pedido: p, contaID: contaID, nonce: nonce, verificador: verificador}
	s.mu.Unlock()
	apagarCookie(w, cookieCSRF, http.SameSiteStrictMode)
	// Lax: a volta é uma navegação que começa no site do provedor.
	http.SetCookie(w, &http.Cookie{Name: cookieEntrada, Value: state, Path: "/login", MaxAge: int(duracaoEntrada / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	cabecalhosPagina(w)
	http.Redirect(w, r, destino, http.StatusFound)
}

// retorno recebe a pessoa de volta do provedor, abre a chave da conta e
// conclui o pedido.
func (s *Servico) retorno(w http.ResponseWriter, r *http.Request) {
	email := emailDo(r)
	if email == "" {
		s.semLogin(w)
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	ck, _ := r.Cookie(cookieEntrada)
	s.mu.Lock()
	e, ok := s.entradas[state]
	valida := ok && e.expira.After(time.Now()) && e.pedido.email == email &&
		ck != nil && subtle.ConstantTimeCompare([]byte(ck.Value), []byte(state)) == 1
	if valida {
		delete(s.entradas, state)
	}
	s.mu.Unlock()
	if !valida {
		s.expirado(w)
		return
	}
	apagarCookie(w, cookieEntrada, http.SameSiteLaxMode)
	if q.Get("error") != "" || q.Get("code") == "" {
		s.log.Info("oauth: login recusado no provedor", "conta", e.contaID)
		redirecionar(w, r, e.pedido.redirectURI, map[string]string{"error": "access_denied", "state": e.pedido.state})
		return
	}
	conta, err := s.contas.ObterOuCriar(r.Context(), email)
	if err != nil {
		s.falhaNaEntrada(w, e.contaID, err)
		return
	}
	if conta.ID != e.contaID {
		s.expirado(w)
		return
	}
	pessoa, err := s.identidade.Entrar(r.Context(), q.Get("code"), s.enderecoRetorno(), e.verificador, e.nonce)
	if err != nil {
		s.falhaNaEntrada(w, conta.ID, err)
		return
	}
	privada, err := s.abrirComPessoa(r.Context(), conta, pessoa)
	if err != nil {
		s.falhaNaEntrada(w, conta.ID, err)
		return
	}
	if s.Restauro != nil {
		s.Restauro.Chave(r.Context(), conta.ID, privada)
	}
	s.concluir(w, r, conta.ID, e.pedido, privada)
}

func (s *Servico) falhaNaEntrada(w http.ResponseWriter, contaID string, err error) {
	s.log.Warn("oauth: login no provedor", "conta", contaID, "erro", semURL(err))
	switch {
	case errors.Is(err, ErrOutraPessoa):
		s.pagina(w, http.StatusForbidden, dadosPagina{Titulo: "Outra pessoa",
			Mensagem: "O login foi feito com uma conta diferente da sua neste servidor. Saia dela, entre com a sua e conecte de novo pelo aplicativo."})
	case errors.Is(err, identidade.ErrRecusado):
		s.expirado(w)
	default:
		s.pagina(w, http.StatusBadGateway, dadosPagina{Titulo: "Não foi possível conectar",
			Mensagem: "O login não foi concluído. Volte ao aplicativo e conecte de novo."})
	}
}

// semURL tira do erro de rede o endereço chamado.
func semURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}
