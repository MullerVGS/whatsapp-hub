package mensagens

// Conta cifrada: o texto, os dados de download da mídia e as transcrições vão
// para caixas do pacote cofre, e a tabela cofre guarda a chave pública. O hub
// grava com ela e só relê com a privada, que chega no token do agente e vive
// numa cópia do Banco feita por ComChave, durante a chamada. Nomes, números,
// horários e contagens ficam abertos.

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
)

const schemaCifra = `
CREATE TABLE IF NOT EXISTS cofre (
	um INTEGER PRIMARY KEY CHECK (um = 1),
	conta TEXT NOT NULL,
	publica BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS epocas (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	selo BLOB NOT NULL,
	em INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS blocos (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	de INTEGER NOT NULL,
	ate INTEGER NOT NULL,
	sujo INTEGER NOT NULL DEFAULT 0,
	caixa BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS busca (
	pk INTEGER PRIMARY KEY,
	bloco INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_busca_fora ON busca(pk) WHERE bloco = 0;
CREATE TRIGGER IF NOT EXISTS busca_ai AFTER INSERT ON messages WHEN new.buscavel = 1 BEGIN
	INSERT OR REPLACE INTO busca (pk, bloco) VALUES (new.pk, 0);
END;
CREATE TRIGGER IF NOT EXISTS busca_ad AFTER DELETE ON messages BEGIN
	UPDATE blocos SET sujo = 1 WHERE id = (SELECT bloco FROM busca WHERE pk = old.pk);
	DELETE FROM busca WHERE pk = old.pk;
END;
CREATE TRIGGER IF NOT EXISTS busca_au AFTER UPDATE OF caixa_texto, caixa_midia, buscavel ON messages BEGIN
	UPDATE blocos SET sujo = 1 WHERE id = (SELECT bloco FROM busca WHERE pk = new.pk);
	DELETE FROM busca WHERE pk = new.pk;
	INSERT INTO busca (pk, bloco) SELECT new.pk, 0 WHERE new.buscavel = 1;
END;
`

// semFTS desliga o índice de busca aberto: em conta cifrada ele só ganharia
// linhas vazias.
const semFTS = `
DROP TRIGGER IF EXISTS messages_fts_ai; DROP TRIGGER IF EXISTS messages_fts_ad; DROP TRIGGER IF EXISTS messages_fts_au;
DROP TRIGGER IF EXISTS transcricoes_fts_ai; DROP TRIGGER IF EXISTS transcricoes_fts_ad; DROP TRIGGER IF EXISTS transcricoes_fts_au;
`

var (
	// ErrTrancado: a conta é cifrada e a leitura veio sem a chave dela.
	ErrTrancado = errors.New("conteúdo da conta trancado")
	// ErrNaoVazio: só um banco vazio passa a cifrado direto.
	ErrNaoVazio = errors.New("o banco já tem mensagens")
)

// cifra é o estado de um banco cifrado, comum a todas as cópias dele.
type cifra struct {
	conta   string
	publica []byte

	mu    sync.Mutex
	epoca *cofre.Epoca
	dia   int64
}

func carregarCifra(db *sql.DB) (*cifra, error) {
	var c cifra
	err := db.QueryRow(`SELECT conta, publica FROM cofre`).Scan(&c.conta, &c.publica)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		// O schema os recria a cada abertura.
		_, err = db.Exec(semFTS)
	}
	return &c, err
}

// Cifrado diz se a conta guarda o conteúdo cifrado.
func (b *Banco) Cifrado() bool { return b.cifra != nil }

// Cifrar passa um banco ainda sem mensagens a cifrado, para a chave pública da
// conta. Não tem volta.
func (b *Banco) Cifrar(ctx context.Context, contaID string, publica []byte) error {
	if b.cifra != nil {
		return nil
	}
	if len(publica) != cofre.Tamanho {
		return errors.New("chave pública inválida")
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tem bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM messages)`).Scan(&tem); err != nil {
		return err
	}
	if tem {
		return ErrNaoVazio
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cofre (um, conta, publica) VALUES (1, ?, ?)`, contaID, publica); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, semFTS); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	b.cifra = &cifra{conta: contaID, publica: bytes.Clone(publica)}
	return nil
}

// ComChave devolve uma cópia do banco que lê o conteúdo com a privada da
// conta. Use só durante a chamada que trouxe a chave. Em conta aberta devolve
// o próprio banco.
func (b *Banco) ComChave(privada []byte) *Banco {
	if b.cifra == nil || len(privada) == 0 {
		return b
	}
	c := *b
	c.leitor = &leitor{conta: b.cifra.conta, privada: privada, epocas: map[uint32]cofre.Epoca{}}
	return &c
}

// Chave é o que os outros pacotes precisam para guardar e abrir arquivos da
// conta. Zerada em conta aberta; Privada só com ComChave.
type Chave struct {
	Conta            string
	Publica, Privada []byte
}

// Chave devolve a da conta.
func (b *Banco) Chave() Chave {
	if b.cifra == nil {
		return Chave{}
	}
	k := Chave{Conta: b.cifra.conta, Publica: b.cifra.publica}
	if b.leitor != nil {
		k.Privada = b.leitor.privada
	}
	return k
}

// Envelope devolve a mensagem sem o que a conta cifrada tranca: serve a quem
// só precisa de nomes, horário e tipo. Em conta aberta vem inteira.
func (b *Banco) Envelope(ctx context.Context, chatJID, id string) (Mensagem, error) {
	c := *b
	c.soEnvelope = true
	return c.Mensagem(ctx, chatJID, id)
}

// prepararEpoca garante uma época de hoje na memória. Chame fora de transação:
// a época precisa estar gravada mesmo que a transação que a usa seja desfeita.
func (b *Banco) prepararEpoca(ctx context.Context) error {
	c := b.cifra
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	hoje := time.Now().Unix() / 86400
	if c.epoca != nil && c.dia == hoje {
		return nil
	}
	chave, selo, err := cofre.NovaChaveDeEpoca(c.publica, c.conta)
	if err != nil {
		return err
	}
	r, err := b.db.ExecContext(ctx, `INSERT INTO epocas (selo, em) VALUES (?, ?)`, selo, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("guardar a época: %w", err)
	}
	id, err := r.LastInsertId()
	if err != nil {
		return err
	}
	e, err := cofre.NovaEpoca(uint32(id), chave)
	if err != nil {
		return err
	}
	c.epoca, c.dia = &e, hoje
	return nil
}

// fechar tranca um conteúdo na época atual.
func (b *Banco) fechar(ctx context.Context, rotulo string, claro []byte) ([]byte, error) {
	if b.q == b.db {
		if err := b.prepararEpoca(ctx); err != nil {
			return nil, err
		}
	}
	b.cifra.mu.Lock()
	e := b.cifra.epoca
	b.cifra.mu.Unlock()
	if e == nil {
		return nil, errors.New("sem época para gravar")
	}
	return e.Fechar(rotulo, claro)
}

func rotuloTexto(id string) string       { return "texto:" + id }
func rotuloMidia(id string) string       { return "midia:" + id }
func rotuloTranscricao(id string) string { return "transcricao:" + id }

const rotuloBloco = "bloco"

// fecharMidia tranca o que dá para baixar a mídia, os hashes dela e o nome.
func (b *Banco) fecharMidia(ctx context.Context, id string, m Midia) ([]byte, error) {
	var c []byte
	for _, f := range [][]byte{[]byte(m.Arquivo), []byte(m.URL), []byte(m.DirectPath), m.MediaKey, m.FileSHA256, m.FileEncSHA256} {
		c = append(binary.AppendUvarint(c, uint64(len(f))), f...)
	}
	return b.fechar(ctx, rotuloMidia(id), c)
}

// leitor abre caixas durante uma chamada, guardando as épocas já abertas. Não
// aceita uso simultâneo.
type leitor struct {
	conta   string
	privada []byte
	epocas  map[uint32]cofre.Epoca
}

// epoca lê o selo pela conexão de quem chama (q): pedir outra ao pool, com
// linhas ainda abertas nesta, trava quando várias chamadas fazem o mesmo.
func (l *leitor) epoca(ctx context.Context, q consultas, id uint32) (cofre.Epoca, error) {
	if e, ok := l.epocas[id]; ok {
		return e, nil
	}
	var selo []byte
	if err := q.QueryRowContext(ctx, `SELECT selo FROM epocas WHERE id = ?`, id).Scan(&selo); err != nil {
		return cofre.Epoca{}, fmt.Errorf("época %d: %w", id, err)
	}
	chave, err := cofre.AbrirChaveDeEpoca(l.privada, l.conta, selo)
	if err != nil {
		return cofre.Epoca{}, ErrTrancado
	}
	e, err := cofre.NovaEpoca(id, chave)
	if err != nil {
		return cofre.Epoca{}, err
	}
	l.epocas[id] = e
	return e, nil
}

func (l *leitor) abrir(ctx context.Context, q consultas, rotulo string, caixa []byte) ([]byte, error) {
	if l == nil {
		return nil, ErrTrancado
	}
	id, ok := cofre.EpocaDaCaixa(caixa)
	if !ok {
		return nil, cofre.ErrNaoAbre
	}
	e, err := l.epoca(ctx, q, id)
	if err != nil {
		return nil, err
	}
	return e.Abrir(rotulo, caixa)
}

func (l *leitor) abrirMidia(ctx context.Context, q consultas, id string, caixa []byte, m *Midia) error {
	c, err := l.abrir(ctx, q, rotuloMidia(id), caixa)
	if err != nil {
		return err
	}
	var campos [6][]byte
	for i := range campos {
		n, k := binary.Uvarint(c)
		if k <= 0 || uint64(len(c)-k) < n {
			return cofre.ErrNaoAbre
		}
		if n > 0 {
			campos[i] = bytes.Clone(c[k : k+int(n)])
		}
		c = c[k+int(n):]
	}
	m.Arquivo, m.URL, m.DirectPath = string(campos[0]), string(campos[1]), string(campos[2])
	m.MediaKey, m.FileSHA256, m.FileEncSHA256 = campos[3], campos[4], campos[5]
	return nil
}

// caixas são as de uma linha de messages, com a da transcrição.
type caixas struct{ texto, midia, transcricao []byte }

// abrirLinha preenche o que estava trancado. Sem a chave é ErrTrancado, salvo
// numa leitura só de envelope. Chame depois de fechar as linhas da consulta.
func (b *Banco) abrirLinha(ctx context.Context, id string, c caixas, texto *string, md *Midia, transcrito *string) error {
	if b.soEnvelope || len(c.texto)+len(c.midia)+len(c.transcricao) == 0 {
		return nil
	}
	if len(c.texto) > 0 {
		t, err := b.leitor.abrir(ctx, b.q, rotuloTexto(id), c.texto)
		if err != nil {
			return err
		}
		*texto = string(t)
	}
	if len(c.midia) > 0 {
		if err := b.leitor.abrirMidia(ctx, b.q, id, c.midia, md); err != nil {
			return err
		}
	}
	if len(c.transcricao) > 0 {
		t, err := b.leitor.abrir(ctx, b.q, rotuloTranscricao(id), c.transcricao)
		if err != nil {
			return err
		}
		*transcrito = string(t)
	}
	return nil
}

// MesmaChave diz se o banco foi cifrado para esta chave pública.
func (b *Banco) MesmaChave(publica []byte) bool {
	return b.cifra != nil && subtle.ConstantTimeCompare(b.cifra.publica, publica) == 1
}
