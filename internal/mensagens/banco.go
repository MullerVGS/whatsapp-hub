// Package mensagens guarda e consulta as conversas de uma conta no
// mensagens.db da pasta dela: chats, mensagens e o índice FTS5 da busca.
//
// A ingestão grava por Banco.GravarChat, GravarMensagem e afins; o painel e as
// tools MCP leem por ListarChats, Mensagens, Buscar e Mensagem, e mostram tudo
// pela formatação única de formato.go.
package mensagens

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
)

// sem_acento(texto) serve à busca de conversas pelo nome: o LOWER do SQLite só
// conhece ASCII.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("sem_acento", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		s, _ := args[0].(string)
		return semAcento(s), nil
	})
}

// Arquivo é o banco de mensagens dentro da pasta da conta.
const Arquivo = "mensagens.db"

// ErrNaoEncontrado: chat ou mensagem que não existe nesta conta.
var ErrNaoEncontrado = errors.New("não encontrado")

// O tokenizer tira acentos e caixa: "cafe" acha "Café".
const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid TEXT PRIMARY KEY,
	name TEXT,
	last_message_time INTEGER,
	archived INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS messages (
	pk INTEGER PRIMARY KEY,
	id TEXT NOT NULL,
	chat_jid TEXT NOT NULL REFERENCES chats(jid),
	sender TEXT NOT NULL DEFAULT '',
	sender_name TEXT,
	content TEXT NOT NULL DEFAULT '',
	timestamp INTEGER NOT NULL,
	is_from_me INTEGER NOT NULL DEFAULT 0,
	via_api INTEGER NOT NULL DEFAULT 0,
	media_type TEXT NOT NULL DEFAULT '',
	filename TEXT NOT NULL DEFAULT '',
	mimetype TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	direct_path TEXT NOT NULL DEFAULT '',
	media_key BLOB,
	file_sha256 BLOB,
	file_enc_sha256 BLOB,
	file_length INTEGER NOT NULL DEFAULT 0,
	UNIQUE (id, chat_jid)
);

CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp);
CREATE INDEX IF NOT EXISTS idx_messages_ts ON messages(timestamp);
CREATE INDEX IF NOT EXISTS idx_messages_sender ON messages(sender);

CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	content, filename,
	content='messages', content_rowid='pk',
	tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts(rowid, content, filename) VALUES (new.pk, new.content, new.filename);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, content, filename) VALUES ('delete', old.pk, old.content, old.filename);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE OF content, filename ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, content, filename) VALUES ('delete', old.pk, old.content, old.filename);
	INSERT INTO messages_fts(rowid, content, filename) VALUES (new.pk, new.content, new.filename);
END;
`

// Banco é o mensagens.db de uma conta.
type Banco struct {
	db *sql.DB
	// cifra é nil em conta aberta; leitor, sem a chave da conta (ComChave).
	cifra  *cifra
	leitor *leitor
	// soEnvelope deixa o que está trancado de fora, em vez de falhar.
	soEnvelope bool
	// paraAgentes esconde as conversas bloqueadas (ParaAgentes).
	paraAgentes bool
	// q é o banco ou, dentro de EmTransacao, a transação.
	q consultas
}

type consultas interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// EmTransacao roda f numa transação: as gravações feitas pelo Banco que f
// recebe entram juntas ou nenhuma entra. Não aninha.
func (b *Banco) EmTransacao(ctx context.Context, f func(tx *Banco) error) error {
	if err := b.prepararEpoca(ctx); err != nil {
		return err
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c := *b
	c.q = tx
	if err := f(&c); err != nil {
		return err
	}
	return tx.Commit()
}

// Abrir abre (ou cria) o mensagens.db da pasta e aplica o schema.
func Abrir(pasta string) (*Banco, error) {
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		return nil, err
	}
	// _txlock=immediate: transações de escrita pegam a trava logo, sem impasse
	// entre a ingestão e a reconciliação.
	dsn := "file:" + filepath.Join(pasta, Arquivo) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(15000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema de %s: %w", Arquivo, err)
	}
	if err := migrar(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrar %s: %w", Arquivo, err)
	}
	c, err := carregarCifra(db)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("chave de %s: %w", Arquivo, err)
	}
	return &Banco{db: db, q: db, cifra: c}, nil
}

// Fechar fecha o banco.
func (b *Banco) Fechar() error { return b.db.Close() }

// DB expõe o banco para módulos que guardam tabelas próprias no mensagens.db
// (o log de eventos do ticket 09).
func (b *Banco) DB() *sql.DB { return b.db }

// Bancos abre e guarda o mensagens.db de cada conta.
type Bancos struct {
	pasta func(contaID string) string
	// ChaveNova dá a chave pública com que o banco de uma conta ainda sem
	// mensagens passa a cifrado ao ser aberto; nil dela = continua aberto.
	ChaveNova func(contaID string) ([]byte, error)

	mu      sync.Mutex
	abertos map[string]*Banco
	// Um Trocar passa por duas fases: em saindo, só quem chama Usar espera, para
	// os que já estão usando terminarem; em trocando, Da também espera.
	saindo, trocando map[string]chan struct{}
	// usando conta os Usar em curso; livre avisa quando chega a zero.
	usando  map[string]int
	livre   map[string]chan struct{}
	fechado bool
}

// NovosBancos usa pasta para achar a pasta de cada conta (contas.Store.Pasta).
func NovosBancos(pasta func(contaID string) string) *Bancos {
	return &Bancos{pasta: pasta, abertos: map[string]*Banco{}, saindo: map[string]chan struct{}{},
		trocando: map[string]chan struct{}{}, usando: map[string]int{}, livre: map[string]chan struct{}{}}
}

// Da devolve o banco da conta, abrindo na primeira vez.
func (bs *Bancos) Da(contaID string) (*Banco, error) {
	if contaID == "" || strings.ContainsAny(contaID, `/\`) || contaID == "." || contaID == ".." {
		return nil, fmt.Errorf("conta inválida: %q", contaID)
	}
	bs.mu.Lock()
	bs.esperar(bs.trocando, contaID)
	defer bs.mu.Unlock()
	if bs.fechado {
		return nil, errors.New("bancos fechados")
	}
	if b, ok := bs.abertos[contaID]; ok {
		return b, nil
	}
	b, err := Abrir(bs.pasta(contaID))
	if err != nil {
		return nil, err
	}
	if err := bs.cifrarNovo(contaID, b); err != nil {
		b.Fechar()
		return nil, err
	}
	bs.abertos[contaID] = b
	return b, nil
}

func (bs *Bancos) cifrarNovo(contaID string, b *Banco) error {
	if bs.ChaveNova == nil || b.Cifrado() {
		return nil
	}
	k, err := bs.ChaveNova(contaID)
	if err != nil || k == nil {
		return err
	}
	if err := b.Cifrar(context.Background(), contaID, k); !errors.Is(err, ErrNaoVazio) {
		return err
	}
	return nil
}

// FecharConta fecha o banco de uma conta (antes de apagar a pasta, por exemplo).
func (bs *Bancos) FecharConta(contaID string) error {
	bs.mu.Lock()
	b, ok := bs.abertos[contaID]
	delete(bs.abertos, contaID)
	bs.mu.Unlock()
	if !ok {
		return nil
	}
	return b.Fechar()
}

// esperar segura quem chama até a conta sair de fase. Com mu travado.
func (bs *Bancos) esperar(fase map[string]chan struct{}, contaID string) {
	for fase[contaID] != nil {
		c := fase[contaID]
		bs.mu.Unlock()
		<-c
		bs.mu.Lock()
	}
}

// Usar roda f com o banco da conta e a garantia de que um Trocar não o fecha no
// meio. É para quem grava ou lê em mais de um passo. Não aninha; dentro de f,
// Da continua valendo.
func (bs *Bancos) Usar(contaID string, f func(*Banco) error) error {
	bs.mu.Lock()
	bs.esperar(bs.saindo, contaID)
	bs.usando[contaID]++
	bs.mu.Unlock()
	defer func() {
		bs.mu.Lock()
		defer bs.mu.Unlock()
		if bs.usando[contaID]--; bs.usando[contaID] > 0 {
			return
		}
		delete(bs.usando, contaID)
		if c := bs.livre[contaID]; c != nil {
			close(c)
			delete(bs.livre, contaID)
		}
	}()
	b, err := bs.Da(contaID)
	if err != nil {
		return err
	}
	return f(b)
}

// esperaUso é quanto Trocar espera quem está usando o banco.
const esperaUso = time.Minute

// Trocar espera quem está usando o banco da conta, fecha-o e roda f sem que
// ninguém o reabra no meio, para trocar o arquivo por outro. Só quem pede o
// banco desta conta espera.
func (bs *Bancos) Trocar(contaID string, f func() error) error {
	c := make(chan struct{})
	bs.mu.Lock()
	if bs.saindo[contaID] != nil {
		bs.mu.Unlock()
		return errors.New("o banco da conta já está sendo trocado")
	}
	bs.saindo[contaID] = c
	var livre chan struct{}
	if bs.usando[contaID] > 0 {
		livre = make(chan struct{})
		bs.livre[contaID] = livre
	}
	bs.mu.Unlock()
	defer func() {
		bs.mu.Lock()
		delete(bs.saindo, contaID)
		delete(bs.trocando, contaID)
		delete(bs.livre, contaID)
		bs.mu.Unlock()
		close(c)
	}()
	if livre != nil {
		select {
		case <-livre:
		case <-time.After(esperaUso):
			return errors.New("a conta está em uso há mais de um minuto: tente de novo")
		}
	}
	bs.mu.Lock()
	bs.trocando[contaID] = c
	b := bs.abertos[contaID]
	delete(bs.abertos, contaID)
	bs.mu.Unlock()
	if b != nil {
		if err := b.Fechar(); err != nil {
			return err
		}
	}
	return f()
}

// Fechar fecha todos os bancos; Da passa a falhar.
func (bs *Bancos) Fechar() error {
	bs.mu.Lock()
	lista := bs.abertos
	bs.abertos, bs.fechado = map[string]*Banco{}, true
	bs.mu.Unlock()
	var errs []error
	for _, b := range lista {
		errs = append(errs, b.Fechar())
	}
	return errors.Join(errs...)
}

// unix converte para a coluna inteira (segundos, UTC); zero vira NULL.
func unix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func deUnix(n sql.NullInt64) time.Time {
	if !n.Valid || n.Int64 == 0 {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}
