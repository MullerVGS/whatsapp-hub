// Package stream serve o log de eventos de uma conta em SSE (GET /stream) para
// quem tem um token de stream: o channel do Claude Code ou um script do dono.
//
// O token é criado no painel, com nome e a lista de chats que ele recebe; o
// filtro vale no servidor, então um token vazado só expõe aqueles chats. O
// valor aparece uma vez só, na criação, e fica no hub.db como hash SHA-256
// (hex). Revogar apaga o token e derruba na hora as conexões abertas com ele.
//
// /stream passa pela borda sem o SSO: a conta sai do token, e o cabeçalho
// Remote-Email nunca é lido aqui.
package stream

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
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Prefixo marca o valor de um token de stream, para reconhecê-lo num
// arquivo de configuração ou num vazamento.
const Prefixo = "hub_st_"

// Limites de criação.
const (
	MaxNome  = 60
	MaxChats = 200
)

const schema = `
CREATE TABLE IF NOT EXISTS stream_tokens (
	id TEXT PRIMARY KEY,
	conta_id TEXT NOT NULL REFERENCES contas(id) ON DELETE CASCADE,
	nome TEXT NOT NULL,
	hash TEXT NOT NULL UNIQUE,
	chats TEXT NOT NULL,
	criado_em INTEGER NOT NULL,
	usado_em INTEGER
);
CREATE INDEX IF NOT EXISTS stream_tokens_conta ON stream_tokens (conta_id, criado_em);
`

// Erros de criação, com texto para o dono.
var (
	ErrNomeVazio = errors.New("dê um nome ao token")
	ErrSemChats  = errors.New("escolha ao menos uma conversa")
	ErrMuitos    = fmt.Errorf("escolha no máximo %d conversas", MaxChats)
)

// Token é um token de stream guardado (sem o valor).
type Token struct {
	ID       string
	ContaID  string
	Nome     string
	Chats    []string
	CriadoEm time.Time
	// UsadoEm é a última conexão aberta ou fechada (zero se nunca usado).
	UsadoEm time.Time
	// Conexoes é quantos /stream estão abertos agora com o token.
	Conexoes int
}

// Tokens guarda os tokens de stream no hub.db e sabe quais conexões estão
// abertas com cada um, para cortá-las ao revogar.
type Tokens struct {
	db *sql.DB

	mu       sync.Mutex
	conexoes map[string]map[*conexao]struct{} // por ID do token
}

type conexao struct{ cancelar context.CancelFunc }

// Abrir abre o hub.db de dataDir (a tabela contas já precisa existir) e
// aplica o schema dos tokens de stream.
func Abrir(dataDir string) (*Tokens, error) {
	dsn := "file:" + filepath.Join(dataDir, "hub.db") +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema dos tokens de stream: %w", err)
	}
	return &Tokens{db: db, conexoes: map[string]map[*conexao]struct{}{}}, nil
}

// Fechar fecha a conexão com o hub.db.
func (t *Tokens) Fechar() error { return t.db.Close() }

// Hash é como o valor fica guardado: sha256 em hex minúsculo.
func Hash(valor string) string {
	h := sha256.Sum256([]byte(valor))
	return hex.EncodeToString(h[:])
}

// Criar guarda um token novo da conta e devolve o valor, que não é guardado
// e não aparece de novo. Chats repetidos ou vazios saem.
func (t *Tokens) Criar(ctx context.Context, contaID, nome string, chats []string) (Token, string, error) {
	nome = strings.TrimSpace(nome)
	if nome == "" {
		return Token{}, "", ErrNomeVazio
	}
	if r := []rune(nome); len(r) > MaxNome {
		nome = string(r[:MaxNome])
	}
	var lista []string
	vistos := map[string]bool{}
	for _, c := range chats {
		c = strings.TrimSpace(c)
		if c == "" || vistos[c] {
			continue
		}
		vistos[c] = true
		lista = append(lista, c)
	}
	if len(lista) == 0 {
		return Token{}, "", ErrSemChats
	}
	if len(lista) > MaxChats {
		return Token{}, "", ErrMuitos
	}
	js, err := json.Marshal(lista)
	if err != nil {
		return Token{}, "", err
	}
	valor := Prefixo + aleatorio(32)
	tk := Token{ID: aleatorio(9), ContaID: contaID, Nome: nome, Chats: lista, CriadoEm: time.Now()}
	if _, err := t.db.ExecContext(ctx, `INSERT INTO stream_tokens (id, conta_id, nome, hash, chats, criado_em)
		VALUES (?, ?, ?, ?, ?, ?)`, tk.ID, contaID, nome, Hash(valor), string(js), tk.CriadoEm.UnixMilli()); err != nil {
		return Token{}, "", fmt.Errorf("gravar token de stream: %w", err)
	}
	return tk, valor, nil
}

// Listar devolve os tokens da conta, dos mais novos para os mais antigos,
// com as conexões abertas agora.
func (t *Tokens) Listar(ctx context.Context, contaID string) ([]Token, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT id, conta_id, nome, chats, criado_em, usado_em
		FROM stream_tokens WHERE conta_id = ? ORDER BY criado_em DESC, id`, contaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Token
	for rows.Next() {
		tk, err := lerToken(rows)
		if err != nil {
			return nil, err
		}
		lista = append(lista, tk)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	for i := range lista {
		lista[i].Conexoes = len(t.conexoes[lista[i].ID])
	}
	t.mu.Unlock()
	return lista, nil
}

// Verificar devolve o token do valor (nil se não existe ou foi revogado).
func (t *Tokens) Verificar(ctx context.Context, valor string) (*Token, error) {
	if !strings.HasPrefix(valor, Prefixo) {
		return nil, nil
	}
	row := t.db.QueryRowContext(ctx, `SELECT id, conta_id, nome, chats, criado_em, usado_em
		FROM stream_tokens WHERE hash = ?`, Hash(valor))
	tk, err := lerToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &tk, nil
}

// Revogar apaga o token da conta e derruba as conexões abertas com ele.
// Devolve false se a conta não tem esse token.
func (t *Tokens) Revogar(ctx context.Context, contaID, id string) (bool, error) {
	r, err := t.db.ExecContext(ctx, `DELETE FROM stream_tokens WHERE id = ? AND conta_id = ?`, id, contaID)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	t.mu.Lock()
	for c := range t.conexoes[id] {
		c.cancelar()
	}
	t.mu.Unlock()
	return true, nil
}

// RevogarDaConta apaga todos os tokens da conta e derruba as conexões
// abertas com eles (ao apagar a conta).
func (t *Tokens) RevogarDaConta(ctx context.Context, contaID string) error {
	lista, err := t.Listar(ctx, contaID)
	if err != nil {
		return err
	}
	if _, err := t.db.ExecContext(ctx, `DELETE FROM stream_tokens WHERE conta_id = ?`, contaID); err != nil {
		return err
	}
	t.mu.Lock()
	for _, tk := range lista {
		for c := range t.conexoes[tk.ID] {
			c.cancelar()
		}
	}
	t.mu.Unlock()
	return nil
}

// EncerrarConexoes derruba todos os /stream abertos (no desligamento do
// serviço; o channel reconecta quando ele voltar).
func (t *Tokens) EncerrarConexoes() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range t.conexoes {
		for c := range m {
			c.cancelar()
		}
	}
}

// abrirConexao registra uma conexão aberta com o token; cancelar é chamado se
// ele for revogado. Depois de registrar, confere que o token ainda existe
// (uma revogação entre a verificação e o registro não deixa a conexão viva).
func (t *Tokens) abrirConexao(ctx context.Context, id string, cancelar context.CancelFunc) (fechar func(), ok bool, err error) {
	c := &conexao{cancelar: cancelar}
	t.mu.Lock()
	m := t.conexoes[id]
	if m == nil {
		m = map[*conexao]struct{}{}
		t.conexoes[id] = m
	}
	m[c] = struct{}{}
	t.mu.Unlock()
	fechar = func() {
		t.mu.Lock()
		if m := t.conexoes[id]; m != nil {
			delete(m, c)
			if len(m) == 0 {
				delete(t.conexoes, id)
			}
		}
		t.mu.Unlock()
		t.marcarUso(context.WithoutCancel(ctx), id)
	}
	r, err := t.db.ExecContext(ctx, `UPDATE stream_tokens SET usado_em = ? WHERE id = ?`, time.Now().UnixMilli(), id)
	if err == nil {
		var n int64
		n, err = r.RowsAffected()
		ok = n > 0
	}
	if err != nil || !ok {
		fechar()
		return nil, false, err
	}
	return fechar, true, nil
}

func (t *Tokens) marcarUso(ctx context.Context, id string) {
	_, _ = t.db.ExecContext(ctx, `UPDATE stream_tokens SET usado_em = ? WHERE id = ?`, time.Now().UnixMilli(), id)
}

type linha interface{ Scan(...any) error }

func lerToken(r linha) (Token, error) {
	var tk Token
	var chats string
	var criado int64
	var usado sql.NullInt64
	if err := r.Scan(&tk.ID, &tk.ContaID, &tk.Nome, &chats, &criado, &usado); err != nil {
		return Token{}, err
	}
	if err := json.Unmarshal([]byte(chats), &tk.Chats); err != nil {
		return Token{}, fmt.Errorf("chats do token: %w", err)
	}
	tk.CriadoEm = time.UnixMilli(criado)
	if usado.Valid {
		tk.UsadoEm = time.UnixMilli(usado.Int64)
	}
	return tk, nil
}

func aleatorio(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
