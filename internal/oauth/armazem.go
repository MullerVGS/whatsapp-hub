package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Tokens e segredos de cliente só como hash. O hash é o do fork:
// sha256(token em UTF-8) em hex minúsculo.
const schema = `
CREATE TABLE IF NOT EXISTS oauth_clientes (
	client_id TEXT PRIMARY KEY,
	segredo_hash TEXT,
	metadados TEXT NOT NULL,
	criado_em INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_tokens (
	hash TEXT PRIMARY KEY,
	tipo TEXT NOT NULL CHECK (tipo IN ('access', 'refresh')),
	conta_id TEXT NOT NULL REFERENCES contas(id) ON DELETE CASCADE,
	client_id TEXT NOT NULL,
	escopos TEXT NOT NULL,
	resource TEXT,
	expira_em INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_tokens_conta ON oauth_tokens (conta_id, client_id);
CREATE TABLE IF NOT EXISTS oauth_importacoes (
	conta_id TEXT PRIMARY KEY REFERENCES contas(id) ON DELETE CASCADE,
	em INTEGER NOT NULL
);
`

// Hash é o hash com que tokens e segredos ficam guardados (o mesmo do fork).
func Hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Cliente é um cliente registrado (RFC 7591), no formato JSON do SDK MCP
// Python que o fork guarda no oauth.json.
type Cliente struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAt   int64    `json:"client_secret_expires_at,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	ClientURI               string   `json:"client_uri,omitempty"`
	LogoURI                 string   `json:"logo_uri,omitempty"`
	Contacts                []string `json:"contacts,omitempty"`
	TosURI                  string   `json:"tos_uri,omitempty"`
	PolicyURI               string   `json:"policy_uri,omitempty"`
	SoftwareID              string   `json:"software_id,omitempty"`
	SoftwareVersion         string   `json:"software_version,omitempty"`

	segredoHash string
}

// GravarCliente guarda (ou substitui) um cliente. O segredo vai como hash.
func (s *Servico) GravarCliente(ctx context.Context, c Cliente) error {
	if c.ClientID == "" {
		return errors.New("client_id vazio")
	}
	segredo := ""
	if c.ClientSecret != "" {
		segredo = Hash(c.ClientSecret)
	}
	c.ClientSecret = ""
	meta, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO oauth_clientes (client_id, segredo_hash, metadados, criado_em)
		VALUES (?, NULLIF(?, ''), ?, ?)
		ON CONFLICT(client_id) DO UPDATE SET segredo_hash = excluded.segredo_hash, metadados = excluded.metadados`,
		c.ClientID, segredo, string(meta), time.Now().Unix())
	return err
}

func (s *Servico) cliente(ctx context.Context, id string) (*Cliente, error) {
	var meta string
	var segredo sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT metadados, segredo_hash FROM oauth_clientes WHERE client_id = ?`, id).
		Scan(&meta, &segredo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Cliente
	if err := json.Unmarshal([]byte(meta), &c); err != nil {
		return nil, fmt.Errorf("metadados do cliente: %w", err)
	}
	c.ClientID = id
	c.segredoHash = segredo.String
	return &c, nil
}

// Token é uma linha de token guardada: quem, para quem e até quando.
type Token struct {
	Hash     string
	Tipo     string // "access" ou "refresh"
	ContaID  string
	ClientID string
	Escopos  []string
	Resource string
	ExpiraEm time.Time
}

// GravarToken guarda um token pelo hash (usado na emissão e na importação).
func (s *Servico) GravarToken(ctx context.Context, t Token) error {
	if t.Tipo != "access" && t.Tipo != "refresh" {
		return fmt.Errorf("tipo de token inválido: %q", t.Tipo)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_tokens (hash, tipo, conta_id, client_id, escopos, resource, expira_em)
		VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?)
		ON CONFLICT(hash) DO UPDATE SET tipo = excluded.tipo, conta_id = excluded.conta_id,
			client_id = excluded.client_id, escopos = excluded.escopos, resource = excluded.resource,
			expira_em = excluded.expira_em`,
		t.Hash, t.Tipo, t.ContaID, t.ClientID, strings.Join(t.Escopos, " "), t.Resource, t.ExpiraEm.Unix())
	return err
}

// tokenValido busca um token vigente do tipo pedido.
func (s *Servico) tokenValido(ctx context.Context, tipo, token string) (*Token, error) {
	t := Token{Hash: Hash(token), Tipo: tipo}
	var escopos string
	var resource sql.NullString
	var expira int64
	err := s.db.QueryRowContext(ctx, `SELECT conta_id, client_id, escopos, resource, expira_em
		FROM oauth_tokens WHERE hash = ? AND tipo = ?`, t.Hash, tipo).
		Scan(&t.ContaID, &t.ClientID, &escopos, &resource, &expira)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.Escopos = strings.Fields(escopos)
	t.Resource = resource.String
	t.ExpiraEm = time.Unix(expira, 0)
	if !t.ExpiraEm.After(time.Now()) {
		return nil, nil
	}
	return &t, nil
}

func (s *Servico) apagarToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE hash = ?`, hash)
	return err
}

// emitir cria o par acesso + refresh, como o _issue do fork.
func (s *Servico) emitir(ctx context.Context, contaID, clientID string, escopos []string, resource string) (respostaToken, error) {
	agora := time.Now()
	acesso, refresh := aleatorio(32), aleatorio(32)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE expira_em <= ?`, agora.Unix()); err != nil {
		return respostaToken{}, err
	}
	base := Token{ContaID: contaID, ClientID: clientID, Escopos: escopos, Resource: resource}
	a, r := base, base
	a.Hash, a.Tipo, a.ExpiraEm = Hash(acesso), "access", agora.Add(s.acesso)
	r.Hash, r.Tipo, r.ExpiraEm = Hash(refresh), "refresh", agora.Add(s.refresh)
	for _, t := range []Token{a, r} {
		if err := s.GravarToken(ctx, t); err != nil {
			return respostaToken{}, err
		}
	}
	s.log.Info("oauth: token emitido", "conta", contaID, "client_id", clientID)
	return respostaToken{
		AccessToken:  acesso,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.acesso / time.Second),
		RefreshToken: refresh,
		Scope:        strings.Join(escopos, " "),
	}, nil
}

// aleatorio imita secrets.token_urlsafe(n): n bytes em base64url sem padding.
func aleatorio(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// uuid4 gera o client_id como o SDK (str(uuid4())).
func uuid4() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// NomeDoCliente devolve o client_name com que o conector se registrou ("" se
// não houver ou o cliente não existir). O painel usa no log de ações.
func (s *Servico) NomeDoCliente(ctx context.Context, id string) string {
	c, err := s.cliente(ctx, id)
	if err != nil || c == nil {
		return ""
	}
	return c.ClientName
}
