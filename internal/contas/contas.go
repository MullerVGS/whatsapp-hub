// Package contas guarda as contas do serviço: uma por e-mail do SSO, cada uma
// com um ID interno e uma pasta própria para a sessão e as mensagens.
package contas

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Conta é uma pessoa que passou pelo SSO. O e-mail é o login; o ID é o que
// nomeia a pasta, os rótulos de métrica e as referências internas.
type Conta struct {
	ID       string
	Email    string
	CriadaEm time.Time
}

// Store é o registro das contas em <DataDir>/hub.db.
type Store struct {
	db      *sql.DB
	dataDir string
}

// Abrir cria o diretório de dados, abre o hub.db (WAL) e aplica o schema.
func Abrir(dataDir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "contas"), 0o700); err != nil {
		return nil, fmt.Errorf("criar diretório de dados: %w", err)
	}
	dsn := "file:" + filepath.Join(dataDir, "hub.db") +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS contas (
		id TEXT PRIMARY KEY,
		email TEXT NOT NULL UNIQUE,
		criada_em TIMESTAMP NOT NULL
	)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema de contas: %w", err)
	}
	return &Store{db: db, dataDir: dataDir}, nil
}

// Fechar fecha o banco.
func (s *Store) Fechar() error { return s.db.Close() }

// Dir devolve o diretório de dados, onde fica o hub.db.
func (s *Store) Dir() string { return s.dataDir }

// Pasta devolve a pasta da conta: <DataDir>/contas/<id>.
func (s *Store) Pasta(id string) string { return filepath.Join(s.dataDir, "contas", id) }

// ObterOuCriar devolve a conta do e-mail, criando-a (e a pasta) no primeiro acesso.
// O e-mail é comparado sem diferenciar maiúsculas.
func (s *Store) ObterOuCriar(ctx context.Context, email string) (Conta, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return Conta{}, errors.New("e-mail vazio")
	}
	c, err := s.porEmail(ctx, email)
	if err == nil {
		return c, os.MkdirAll(s.Pasta(c.ID), 0o700)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Conta{}, err
	}
	c = Conta{ID: novoID(), Email: email, CriadaEm: time.Now().UTC()}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO contas (id, email, criada_em) VALUES (?, ?, ?) ON CONFLICT(email) DO NOTHING`,
		c.ID, c.Email, c.CriadaEm); err != nil {
		return Conta{}, fmt.Errorf("criar conta: %w", err)
	}
	c, err = s.porEmail(ctx, email)
	if err != nil {
		return Conta{}, err
	}
	return c, os.MkdirAll(s.Pasta(c.ID), 0o700)
}

// Listar devolve todas as contas, das mais antigas para as mais novas.
func (s *Store) Listar(ctx context.Context) ([]Conta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email, criada_em FROM contas ORDER BY criada_em, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Conta
	for rows.Next() {
		var c Conta
		if err := rows.Scan(&c.ID, &c.Email, &c.CriadaEm); err != nil {
			return nil, err
		}
		lista = append(lista, c)
	}
	return lista, rows.Err()
}

func (s *Store) porEmail(ctx context.Context, email string) (Conta, error) {
	var c Conta
	err := s.db.QueryRowContext(ctx, `SELECT id, email, criada_em FROM contas WHERE email = ?`, email).
		Scan(&c.ID, &c.Email, &c.CriadaEm)
	return c, err
}

func novoID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
