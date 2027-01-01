package mensagens

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A transcrição de um áudio fica à parte do texto da mensagem (content é a
// legenda) e sai com ela: a apagada para todos leva a transcrição pela chave
// estrangeira. A linha pendente é também a fila de trabalho (pacote
// transcricao). O índice de busca é próprio, para não refazer o messages_fts.
const schemaTranscricoes = `
CREATE TABLE IF NOT EXISTS transcricoes (
	message_pk INTEGER PRIMARY KEY REFERENCES messages(pk) ON DELETE CASCADE,
	estado TEXT NOT NULL,
	texto TEXT NOT NULL DEFAULT '',
	modelo TEXT NOT NULL DEFAULT '',
	automatica INTEGER NOT NULL DEFAULT 0,
	pedida INTEGER NOT NULL DEFAULT 0,
	tentativas INTEGER NOT NULL DEFAULT 0,
	proxima_em INTEGER NOT NULL DEFAULT 0,
	criada_em INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_transcricoes_fila ON transcricoes(criada_em) WHERE estado = 'pendente';

CREATE VIRTUAL TABLE IF NOT EXISTS transcricoes_fts USING fts5(
	texto,
	content='transcricoes', content_rowid='message_pk',
	tokenize='unicode61 remove_diacritics 2'
);
CREATE TRIGGER IF NOT EXISTS transcricoes_fts_ai AFTER INSERT ON transcricoes BEGIN
	INSERT INTO transcricoes_fts(rowid, texto) VALUES (new.message_pk, new.texto);
END;
CREATE TRIGGER IF NOT EXISTS transcricoes_fts_ad AFTER DELETE ON transcricoes BEGIN
	INSERT INTO transcricoes_fts(transcricoes_fts, rowid, texto) VALUES ('delete', old.message_pk, old.texto);
END;
CREATE TRIGGER IF NOT EXISTS transcricoes_fts_au AFTER UPDATE OF texto ON transcricoes BEGIN
	INSERT INTO transcricoes_fts(transcricoes_fts, rowid, texto) VALUES ('delete', old.message_pk, old.texto);
	INSERT INTO transcricoes_fts(rowid, texto) VALUES (new.message_pk, new.texto);
END;

CREATE TABLE IF NOT EXISTS preferencias (
	chave TEXT PRIMARY KEY,
	valor TEXT NOT NULL
);
`

// colunasNovas entraram em messages depois da primeira versão.
var colunasNovas = [][2]string{
	{"voice", "INTEGER NOT NULL DEFAULT 0"},
	{"seconds", "INTEGER NOT NULL DEFAULT 0"},
	{"caixa_texto", "BLOB"},
	{"caixa_midia", "BLOB"},
	{"buscavel", "INTEGER NOT NULL DEFAULT 0"},
}

func migrar(db *sql.DB) error {
	for _, c := range colunasNovas {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name = ?`, c[0]).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN ` + c[0] + ` ` + c[1]); err != nil {
				return err
			}
		}
	}
	if err := migrarBloqueio(db); err != nil {
		return err
	}
	if _, err := db.Exec(schemaTranscricoes); err != nil {
		return err
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('transcricoes') WHERE name = 'caixa'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE transcricoes ADD COLUMN caixa BLOB`); err != nil {
			return err
		}
	}
	_, err := db.Exec(schemaCifra)
	return err
}

// EstadoTranscricao de um áudio.
type EstadoTranscricao string

const (
	TranscricaoPendente EstadoTranscricao = "pendente"
	TranscricaoPronta   EstadoTranscricao = "pronta"
	TranscricaoFalhou   EstadoTranscricao = "falhou"
)

// Transcricao é o texto de um áudio. Pronta com Texto vazio: ninguém fala nele.
type Transcricao struct {
	Estado EstadoTranscricao
	Texto  string
}

// ItemTranscricao é um áudio na fila.
type ItemTranscricao struct {
	PK         int64
	ChatJID    string
	MessageID  string
	Tentativas int
	CriadaEm   time.Time
	// Automatica: entrou ao chegar. Pedida: alguém pediu, e passa na frente.
	Automatica, Pedida bool
}

// EnfileirarTranscricao põe um áudio recém-chegado na fila; o que já tem
// transcrição (reentrega) fica como está.
func (b *Banco) EnfileirarTranscricao(ctx context.Context, chatJID, id string) error {
	_, err := b.q.ExecContext(ctx, `INSERT INTO transcricoes (message_pk, estado, automatica, criada_em)
		SELECT pk, 'pendente', 1, ? FROM messages WHERE chat_jid = ? AND id = ?
		ON CONFLICT(message_pk) DO NOTHING`, time.Now().UnixMilli(), chatJID, id)
	return err
}

// PedirTranscricao põe o áudio na frente da fila. O que falhou antes ganha
// mais uma tentativa; o que está pronto não muda.
func (b *Banco) PedirTranscricao(ctx context.Context, chatJID, id string, tentativas int) error {
	r, err := b.q.ExecContext(ctx, `INSERT INTO transcricoes (message_pk, estado, pedida, criada_em)
		SELECT pk, 'pendente', 1, ? FROM messages WHERE chat_jid = ? AND id = ?
		ON CONFLICT(message_pk) DO UPDATE SET
			pedida = 1, proxima_em = 0,
			tentativas = CASE estado WHEN 'falhou' THEN ? ELSE tentativas END,
			criada_em = CASE estado WHEN 'falhou' THEN excluded.criada_em ELSE criada_em END,
			estado = 'pendente'
		WHERE estado <> 'pronta'`, time.Now().UnixMilli(), chatJID, id, tentativas)
	if err != nil {
		return err
	}
	_, err = r.RowsAffected()
	return err
}

// ProximaTranscricao devolve o item da vez: os pedidos antes dos automáticos
// e, entre iguais, o mais novo. ErrNaoEncontrado se não há nenhum para agora.
func (b *Banco) ProximaTranscricao(ctx context.Context, agora time.Time) (ItemTranscricao, error) {
	var it ItemTranscricao
	var criada int64
	err := b.q.QueryRowContext(ctx, `SELECT t.message_pk, m.chat_jid, m.id, t.tentativas, t.criada_em, t.automatica, t.pedida
		FROM transcricoes t JOIN messages m ON m.pk = t.message_pk
		WHERE t.estado = 'pendente' AND t.proxima_em <= ?
		ORDER BY t.pedida DESC, t.criada_em DESC, t.message_pk DESC LIMIT 1`, agora.UnixMilli()).
		Scan(&it.PK, &it.ChatJID, &it.MessageID, &it.Tentativas, &criada, &it.Automatica, &it.Pedida)
	if errors.Is(err, sql.ErrNoRows) {
		return it, ErrNaoEncontrado
	}
	it.CriadaEm = time.UnixMilli(criada)
	return it, err
}

// ConcluirTranscricao guarda o texto e a duração medida. ErrNaoEncontrado se
// a mensagem foi apagada enquanto isso.
func (b *Banco) ConcluirTranscricao(ctx context.Context, pk int64, texto, modelo string, segundos int) error {
	return b.EmTransacao(ctx, func(tx *Banco) error {
		var caixa []byte
		if b.Cifrado() {
			var id string
			err := tx.q.QueryRowContext(ctx, `SELECT id FROM messages WHERE pk = ?`, pk).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNaoEncontrado
			}
			if err != nil {
				return err
			}
			if caixa, err = tx.fechar(ctx, rotuloTranscricao(id), []byte(texto)); err != nil {
				return err
			}
			texto = ""
		}
		r, err := tx.q.ExecContext(ctx, `UPDATE transcricoes SET estado = 'pronta', texto = ?, caixa = ?, modelo = ? WHERE message_pk = ?`, texto, caixa, modelo, pk)
		if err := conferirAfetadas(r, err); err != nil {
			return err
		}
		_, err = tx.q.ExecContext(ctx, `UPDATE messages SET seconds = ? WHERE pk = ? AND seconds = 0`, segundos, pk)
		return err
	})
}

// AdiarTranscricao marca a próxima tentativa.
func (b *Banco) AdiarTranscricao(ctx context.Context, pk int64, tentativas int, proxima time.Time) error {
	_, err := b.q.ExecContext(ctx, `UPDATE transcricoes SET tentativas = ?, proxima_em = ? WHERE message_pk = ? AND estado = 'pendente'`,
		tentativas, proxima.UnixMilli(), pk)
	return err
}

// FalharTranscricao tira o áudio da fila de vez.
func (b *Banco) FalharTranscricao(ctx context.Context, pk int64) error {
	_, err := b.q.ExecContext(ctx, `UPDATE transcricoes SET estado = 'falhou' WHERE message_pk = ? AND estado = 'pendente'`, pk)
	return err
}

// EsquecerTranscricao tira da fila um áudio que não dá mais para baixar sem a
// chave da conta. Não é falha: um pedido novo o põe de volta.
func (b *Banco) EsquecerTranscricao(ctx context.Context, pk int64) error {
	_, err := b.q.ExecContext(ctx, `DELETE FROM transcricoes WHERE message_pk = ? AND estado = 'pendente'`, pk)
	return err
}

// EsvaziarTranscricoes tira da fila o que entrou sozinho e ninguém pediu.
func (b *Banco) EsvaziarTranscricoes(ctx context.Context) error {
	_, err := b.q.ExecContext(ctx, `DELETE FROM transcricoes WHERE estado = 'pendente' AND pedida = 0`)
	return err
}

// FilaTranscricoes conta os áudios esperando.
func (b *Banco) FilaTranscricoes(ctx context.Context) (int, error) {
	var n int
	err := b.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM transcricoes WHERE estado = 'pendente'`).Scan(&n)
	return n, err
}

// Preferencia devolve um ajuste da conta ("" se nunca foi mudado).
func (b *Banco) Preferencia(ctx context.Context, chave string) (string, error) {
	var v string
	err := b.q.QueryRowContext(ctx, `SELECT valor FROM preferencias WHERE chave = ?`, chave).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// DefinirPreferencia guarda um ajuste da conta.
func (b *Banco) DefinirPreferencia(ctx context.Context, chave, valor string) error {
	_, err := b.q.ExecContext(ctx, `INSERT INTO preferencias (chave, valor) VALUES (?, ?)
		ON CONFLICT(chave) DO UPDATE SET valor = excluded.valor`, chave, valor)
	return err
}
