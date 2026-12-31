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
	"slices"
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
	// PareadaEm é quando o número atual foi pareado pelo painel (zero se não
	// há número pareado ou se o pareamento veio de fora, como a importação do fork).
	PareadaEm time.Time
}

// Store é o registro das contas em <DataDir>/hub.db.
type Store struct {
	db      *sql.DB
	dataDir string
	// apelidos leva um e-mail do SSO à conta de outro (UsarApelidos).
	apelidos map[string]string

	// Identificar acha a conta de um e-mail que o registro não conhece, antes
	// de criar uma ("" = nenhuma): a mesma pessoa com o e-mail trocado no
	// provedor de login. nil = todo e-mail novo é conta nova.
	Identificar func(ctx context.Context, email string) (contaID string, err error)
}

// UsarApelidos faz ObterOuCriar levar cada e-mail de origem à conta do
// e-mail de destino (a mesma pessoa entrando por outra borda). Chame antes
// de servir; devolve os e-mails de origem que já têm conta própria, que
// deixam de ser alcançáveis pelo SSO.
func (s *Store) UsarApelidos(ctx context.Context, m map[string]string) ([]string, error) {
	s.apelidos = map[string]string{}
	var sombra []string
	for de, para := range m {
		de, para = strings.ToLower(strings.TrimSpace(de)), strings.ToLower(strings.TrimSpace(para))
		s.apelidos[de] = para
		if _, err := s.porEmail(ctx, de); err == nil {
			sombra = append(sombra, de)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return sombra, nil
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
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS contas_emails (
		email TEXT PRIMARY KEY,
		conta_id TEXT NOT NULL REFERENCES contas(id) ON DELETE CASCADE,
		em INTEGER NOT NULL
	)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema de contas: %w", err)
	}
	if err := colunaPareadaEm(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema de contas: %w", err)
	}
	return &Store{db: db, dataDir: dataDir}, nil
}

// colunaPareadaEm acrescenta contas.pareada_em (unix) a um hub.db de antes dela.
func colunaPareadaEm(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('contas') WHERE name = 'pareada_em'`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE contas ADD COLUMN pareada_em INTEGER`)
	return err
}

// Fechar fecha o banco.
func (s *Store) Fechar() error { return s.db.Close() }

// Dir devolve o diretório de dados, onde fica o hub.db.
func (s *Store) Dir() string { return s.dataDir }

// Pasta devolve a pasta da conta: <DataDir>/contas/<id>.
func (s *Store) Pasta(id string) string { return filepath.Join(s.dataDir, "contas", id) }

// ObterOuCriar devolve a conta do e-mail, criando-a (e a pasta) no primeiro acesso.
// O e-mail é comparado sem diferenciar maiúsculas; um e-mail com apelido vai
// para a conta do destino.
func (s *Store) ObterOuCriar(ctx context.Context, email string) (Conta, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return Conta{}, errors.New("e-mail vazio")
	}
	if destino, ok := s.apelidos[email]; ok {
		email = destino
	}
	c, err := s.porEmail(ctx, email)
	if err == nil {
		return c, os.MkdirAll(s.Pasta(c.ID), 0o700)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Conta{}, err
	}
	c, err = s.porOutroEmail(ctx, email)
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

// porOutroEmail acha a conta por um e-mail que não é o dela: um já visto da
// mesma pessoa ou, na primeira vez, o que Identificar disser. sql.ErrNoRows se
// não é de ninguém.
func (s *Store) porOutroEmail(ctx context.Context, email string) (Conta, error) {
	const porID = `SELECT id, email, criada_em, pareada_em FROM contas WHERE id = `
	c, err := lerConta(s.db.QueryRowContext(ctx, porID+`(SELECT conta_id FROM contas_emails WHERE email = ?)`, email))
	if err == nil || !errors.Is(err, sql.ErrNoRows) || s.Identificar == nil {
		return c, err
	}
	id, err := s.Identificar(ctx, email)
	if err != nil {
		return Conta{}, fmt.Errorf("identificar a pessoa: %w", err)
	}
	if id == "" {
		return Conta{}, sql.ErrNoRows
	}
	if c, err = lerConta(s.db.QueryRowContext(ctx, porID+`?`, id)); err != nil {
		return Conta{}, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO contas_emails (email, conta_id, em) VALUES (?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET conta_id = excluded.conta_id, em = excluded.em`, email, id, time.Now().Unix())
	return c, err
}

// Emails devolve os e-mails que levam à conta: o dela, os apelidos e os já
// vistos da mesma pessoa. Vazio para a conta que um apelido deixou
// inalcançável.
func (s *Store) Emails(ctx context.Context, c Conta) ([]string, error) {
	if _, ok := s.apelidos[c.Email]; ok {
		return nil, nil
	}
	lista := []string{c.Email}
	for de, para := range s.apelidos {
		if para == c.Email {
			lista = append(lista, de)
		}
	}
	slices.Sort(lista[1:])
	rows, err := s.db.QueryContext(ctx, `SELECT email FROM contas_emails WHERE conta_id = ? ORDER BY em DESC, email`, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		lista = append(lista, e)
	}
	return lista, rows.Err()
}

// Listar devolve todas as contas, das mais antigas para as mais novas.
func (s *Store) Listar(ctx context.Context) ([]Conta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email, criada_em, pareada_em FROM contas ORDER BY criada_em, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Conta
	for rows.Next() {
		var c Conta
		var pareada sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Email, &c.CriadaEm, &pareada); err != nil {
			return nil, err
		}
		c.PareadaEm = deUnix(pareada)
		lista = append(lista, c)
	}
	return lista, rows.Err()
}

func (s *Store) porEmail(ctx context.Context, email string) (Conta, error) {
	return lerConta(s.db.QueryRowContext(ctx, `SELECT id, email, criada_em, pareada_em FROM contas WHERE email = ?`, email))
}

func lerConta(r *sql.Row) (Conta, error) {
	var c Conta
	var pareada sql.NullInt64
	err := r.Scan(&c.ID, &c.Email, &c.CriadaEm, &pareada)
	c.PareadaEm = deUnix(pareada)
	return c, err
}

func deUnix(n sql.NullInt64) time.Time {
	if !n.Valid || n.Int64 == 0 {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}

// MarcarPareada guarda quando a conta pareou o número atual; zero apaga
// (ao desparear).
func (s *Store) MarcarPareada(ctx context.Context, id string, em time.Time) error {
	var v any
	if !em.IsZero() {
		v = em.Unix()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE contas SET pareada_em = ? WHERE id = ?`, v, id)
	return err
}

// Apagar tira a conta do hub.db (os tokens OAuth e de stream presos a ela
// saem junto, pela chave estrangeira) e apaga a pasta dela com a sessão e as
// mensagens. Quem chama fecha antes o que estiver aberto na pasta. O próximo
// acesso com o mesmo e-mail cria uma conta nova, com outro ID.
func (s *Store) Apagar(ctx context.Context, id string) error {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return fmt.Errorf("conta inválida: %q", id)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM contas WHERE id = ?`, id); err != nil {
		return fmt.Errorf("apagar conta: %w", err)
	}
	if err := os.RemoveAll(s.Pasta(id)); err != nil {
		return fmt.Errorf("apagar pasta da conta: %w", err)
	}
	return nil
}

func novoID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
