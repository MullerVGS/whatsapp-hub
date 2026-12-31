// Package oauth é o authorization server e o resource server do serviço:
// porta do oauth.py do fork, com o token preso à conta.
//
// Quem autoriza é o SSO do Pangolin: /authorize e /login ficam atrás dele e
// leem Remote-Email. As rotas de máquina (/token, /register, /revoke,
// /.well-known/*) passam pela borda sem SSO e nunca leem esse cabeçalho.
// Tokens e segredos de cliente ficam no hub.db só como hash SHA-256 (hex), o
// mesmo cálculo do fork, para os tokens importados continuarem valendo.
//
// Com o provedor de login ligado, o Autorizar passa por ele e cada token leva a
// chave da conta trancada (chaves.go).
package oauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
)

// Escopo é o único escopo do serviço.
const Escopo = "mcp"

// CabecalhoEmail é o cabeçalho que o SSO preenche; só /authorize e /login o leem.
const CabecalhoEmail = "Remote-Email"

// CaminhoRecurso é o recurso protegido anunciado nos metadados.
const CaminhoRecurso = "/mcp"

// Durações do fork.
const (
	DuracaoAcessoPadrao  = time.Hour
	DuracaoRefreshPadrao = 90 * 24 * time.Hour
	duracaoCodigo        = 5 * time.Minute
	// O pedido espera também o pareamento, quando a conta ainda não tem número.
	duracaoPedido = 30 * time.Minute
)

// CallbacksPadrao são os redirect URIs aceitos no fork. Entrada terminada em
// `*` vale como prefixo (callback por conector do ChatGPT).
var CallbacksPadrao = []string{
	"https://claude.ai/api/mcp/auth_callback",
	"https://claude.com/api/mcp/auth_callback",
	"https://chatgpt.com/connector_platform_oauth_redirect",
	"https://chatgpt.com/connector/oauth/*",
}

// Opcoes configuram o serviço OAuth.
type Opcoes struct {
	// DataDir é onde está o hub.db; as tabelas de contas já precisam existir.
	DataDir string
	Contas  *contas.Store
	// URLPublica é o endereço principal, ex.: https://hub.exemplo.dev.
	URLPublica string
	// Apelidos são outros endereços do mesmo serviço. Quem chega por um deles
	// recebe metadados com o próprio endereço, como se fosse o principal.
	Apelidos []string
	// Callbacks aceitos no registro e no /authorize; vazio = CallbacksPadrao.
	Callbacks      []string
	DuracaoAcesso  time.Duration
	DuracaoRefresh time.Duration
	Log            *slog.Logger
	// Identidade é o provedor de login das pessoas, que guarda a chave de cada
	// uma; nil deixa as contas sem chave e autoriza só pelo SSO.
	Identidade *identidade.Provedor
}

// Pareamento liga o consentimento ao número da conta: sem número pareado, o
// /login mostra a página de pareamento no lugar do botão Autorizar.
type Pareamento interface {
	Pareada(contaID string) bool
	// PaginaParear escreve a página; quando o pareamento conclui, ela recarrega
	// o /login, que então mostra o consentimento.
	PaginaParear(w http.ResponseWriter, r *http.Request, c contas.Conta, cliente string)
}

// Restauro recebe a chave de cada conta que alguém abre.
type Restauro interface {
	// Falta diz se a conta espera a chave: ela já teve número, e não pareia de novo.
	Falta(contaID string) bool
	Chave(ctx context.Context, contaID string, privada []byte)
}

// Servico atende as rotas OAuth e verifica tokens.
type Servico struct {
	db        *sql.DB
	contas    *contas.Store
	bases     []*url.URL // a primeira é a principal
	callbacks []string
	acesso    time.Duration
	refresh   time.Duration
	log       *slog.Logger

	identidade *identidade.Provedor

	// Pareamento é posto pelo servidor antes de atender; nil não exige número.
	Pareamento Pareamento
	// Restauro, também posto antes de atender, devolve a uma conta o backup que
	// espera a chave do dono; nil = nada a restaurar.
	Restauro Restauro

	mu      sync.Mutex
	pedidos map[string]pedido
	codigos map[string]codigo
	// entradas são os logins no provedor em andamento, pelo state.
	entradas map[string]entrada
	// usos é a última gravação de "usado em" por conta e cliente.
	usos map[chaveUso]time.Time
}

// Novo abre o hub.db e aplica o schema das tabelas OAuth.
func Novo(o Opcoes) (*Servico, error) {
	if o.Contas == nil {
		return nil, errors.New("oauth: Contas é obrigatório")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if len(o.Callbacks) == 0 {
		o.Callbacks = CallbacksPadrao
	}
	if o.DuracaoAcesso <= 0 {
		o.DuracaoAcesso = DuracaoAcessoPadrao
	}
	if o.DuracaoRefresh <= 0 {
		o.DuracaoRefresh = DuracaoRefreshPadrao
	}
	var bases []*url.URL
	for _, s := range append([]string{o.URLPublica}, o.Apelidos...) {
		s = strings.TrimRight(strings.TrimSpace(s), "/")
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("oauth: URL pública inválida: %q", s)
		}
		bases = append(bases, u)
	}
	if len(bases) == 0 || strings.TrimSpace(o.URLPublica) == "" {
		return nil, errors.New("oauth: URLPublica é obrigatória")
	}

	dsn := "file:" + filepath.Join(o.DataDir, "hub.db") +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + schemaAutorizacoes + schemaChaves); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema oauth: %w", err)
	}
	if err := migrarTokens(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema oauth: %w", err)
	}
	s := &Servico{
		db: db, contas: o.Contas, bases: bases, callbacks: o.Callbacks,
		acesso: o.DuracaoAcesso, refresh: o.DuracaoRefresh, log: o.Log,
		pedidos: map[string]pedido{}, codigos: map[string]codigo{}, usos: map[chaveUso]time.Time{},
		entradas: map[string]entrada{}, identidade: o.Identidade,
	}
	if s.identidade != nil {
		o.Contas.Identificar = s.contaDaPessoa
	}
	return s, nil
}

// Fechar fecha a conexão com o hub.db.
func (s *Servico) Fechar() error { return s.db.Close() }

// Registrar põe as rotas OAuth no mux.
func (s *Servico) Registrar(mux *http.ServeMux) {
	mux.Handle("/.well-known/oauth-authorization-server", cors(s.metadadosServidor, "GET, OPTIONS"))
	mux.Handle("/.well-known/oauth-protected-resource", cors(s.metadadosRecurso, "GET, OPTIONS"))
	mux.Handle("/.well-known/oauth-protected-resource"+CaminhoRecurso, cors(s.metadadosRecurso, "GET, OPTIONS"))
	mux.Handle("/register", cors(s.registrar, "POST, OPTIONS"))
	mux.Handle("/token", cors(s.token, "POST, OPTIONS"))
	mux.Handle("/revoke", cors(s.revogar, "POST, OPTIONS"))
	mux.HandleFunc("/authorize", s.autorizar)
	mux.HandleFunc("/login", s.login)
	mux.HandleFunc("GET "+caminhoRetorno, s.retorno)
}

// base devolve o endereço público por onde o pedido chegou (principal ou
// apelido); host desconhecido cai no principal.
func (s *Servico) base(r *http.Request) string {
	for _, b := range s.bases {
		if strings.EqualFold(b.Host, r.Host) {
			return b.String()
		}
	}
	return s.bases[0].String()
}

// Base é o endereço público por onde o pedido chegou (principal ou apelido),
// para montar links absolutos como os de /arquivos.
func (s *Servico) Base(r *http.Request) string { return s.base(r) }

// callbackAceito diz se o redirect URI está na lista (com prefixo para `*`).
func (s *Servico) callbackAceito(uri string) bool {
	for _, a := range s.callbacks {
		if p, ok := strings.CutSuffix(a, "*"); ok {
			if strings.HasPrefix(uri, p) {
				return true
			}
		} else if uri == a {
			return true
		}
	}
	return false
}
