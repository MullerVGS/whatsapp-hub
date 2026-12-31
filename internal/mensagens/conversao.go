package mensagens

// Conversão de um banco entre aberto e cifrado: o conteúdo passa para um banco
// novo, linha a linha, com o antigo no ar. Anotar registra o que muda no meio,
// CopiarMudancas aplica, e Comparar confere os dois inteiros antes da troca.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const lotePorVez = 5000

const schemaAnotar = `
DROP TABLE IF EXISTS conversao_mudou;
CREATE TABLE conversao_mudou (pk INTEGER PRIMARY KEY);
CREATE TRIGGER conversao_ai AFTER INSERT ON messages BEGIN INSERT OR IGNORE INTO conversao_mudou VALUES (new.pk); END;
CREATE TRIGGER conversao_au AFTER UPDATE ON messages BEGIN INSERT OR IGNORE INTO conversao_mudou VALUES (new.pk); END;
CREATE TRIGGER conversao_ad AFTER DELETE ON messages BEGIN INSERT OR IGNORE INTO conversao_mudou VALUES (old.pk); END;
`

const semAnotar = `
DROP TRIGGER IF EXISTS conversao_ai; DROP TRIGGER IF EXISTS conversao_au; DROP TRIGGER IF EXISTS conversao_ad;
DROP TABLE IF EXISTS conversao_mudou;
`

// Anotar passa a registrar que mensagens mudam. Chame antes da primeira cópia.
func (b *Banco) Anotar(ctx context.Context) error {
	return b.EmTransacao(ctx, func(tx *Banco) error {
		_, err := tx.q.ExecContext(ctx, semAnotar+schemaAnotar)
		return err
	})
}

// PararDeAnotar desfaz Anotar.
func (b *Banco) PararDeAnotar(ctx context.Context) error {
	_, err := b.db.ExecContext(ctx, semAnotar)
	return err
}

// crua é uma linha inteira de messages, já em claro.
type crua struct {
	pk                                                      int64
	id, chat, remetente, nome, texto, tipo, mimetype        string
	em, tamanho, segundos                                   int64
	deMim, viaAPI, voz                                      bool
	arquivo, url, caminho, mediaKey, fileSHA256, encSHA256  string
	estado, transcrito, modelo                              string
	automatica, pedida, tentativas, proximaEm, transcritaEm int64
}

// cruas lê as linhas que passam em filtro, em ordem de pk.
func (b *Banco) cruas(ctx context.Context, filtro string, args ...any) ([]crua, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT m.pk, m.id, m.chat_jid, m.sender, COALESCE(m.sender_name, ''), m.content, m.media_type, m.mimetype,
			m.timestamp, m.file_length, m.seconds, m.is_from_me, m.via_api, m.voice,
			m.filename, m.url, m.direct_path, m.media_key, m.file_sha256, m.file_enc_sha256,
			COALESCE(t.estado, ''), COALESCE(t.texto, ''), COALESCE(t.modelo, ''), COALESCE(t.automatica, 0), COALESCE(t.pedida, 0),
			COALESCE(t.tentativas, 0), COALESCE(t.proxima_em, 0), COALESCE(t.criada_em, 0),
			m.caixa_texto, m.caixa_midia, t.caixa
		FROM messages m LEFT JOIN transcricoes t ON t.message_pk = m.pk WHERE `+filtro, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type linha struct {
		crua
		k  [3][]byte
		cx caixas
	}
	var ls []linha
	for rows.Next() {
		var l linha
		if err := rows.Scan(&l.pk, &l.id, &l.chat, &l.remetente, &l.nome, &l.texto, &l.tipo, &l.mimetype,
			&l.em, &l.tamanho, &l.segundos, &l.deMim, &l.viaAPI, &l.voz,
			&l.arquivo, &l.url, &l.caminho, &l.k[0], &l.k[1], &l.k[2],
			&l.estado, &l.transcrito, &l.modelo, &l.automatica, &l.pedida, &l.tentativas, &l.proximaEm, &l.transcritaEm,
			&l.cx.texto, &l.cx.midia, &l.cx.transcricao); err != nil {
			return nil, err
		}
		ls = append(ls, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := make([]crua, len(ls))
	for i := range ls {
		l := &ls[i]
		md := Midia{Arquivo: l.arquivo, URL: l.url, DirectPath: l.caminho, MediaKey: l.k[0], FileSHA256: l.k[1], FileEncSHA256: l.k[2]}
		if err := b.abrirLinha(ctx, l.id, l.cx, &l.texto, &md, &l.transcrito); err != nil {
			return nil, err
		}
		l.arquivo, l.url, l.caminho = md.Arquivo, md.URL, md.DirectPath
		l.mediaKey, l.fileSHA256, l.encSHA256 = string(md.MediaKey), string(md.FileSHA256), string(md.FileEncSHA256)
		out[i] = l.crua
	}
	return out, nil
}

func ouNulo(s string) any {
	if s == "" {
		return nil
	}
	return []byte(s)
}

// porCrua grava a linha com o mesmo pk, trancada se o banco é cifrado.
func (b *Banco) porCrua(ctx context.Context, l crua) error {
	var cx caixas
	buscavel := false
	id := l.id
	if b.cifra != nil {
		var err error
		buscavel = l.texto != "" || l.arquivo != ""
		if l.texto != "" {
			if cx.texto, err = b.fechar(ctx, rotuloTexto(id), []byte(l.texto)); err != nil {
				return err
			}
		}
		if l.tipo != "" {
			if cx.midia, err = b.fecharMidia(ctx, id, Midia{Arquivo: l.arquivo, URL: l.url, DirectPath: l.caminho,
				MediaKey: []byte(l.mediaKey), FileSHA256: []byte(l.fileSHA256), FileEncSHA256: []byte(l.encSHA256)}); err != nil {
				return err
			}
		}
		if l.estado == string(TranscricaoPronta) {
			if cx.transcricao, err = b.fechar(ctx, rotuloTranscricao(id), []byte(l.transcrito)); err != nil {
				return err
			}
		}
		l.texto, l.transcrito, l.arquivo, l.url, l.caminho, l.mediaKey, l.fileSHA256, l.encSHA256 = "", "", "", "", "", "", "", ""
	}
	if _, err := b.q.ExecContext(ctx, `INSERT OR IGNORE INTO chats (jid) VALUES (?)`, l.chat); err != nil {
		return err
	}
	if _, err := b.q.ExecContext(ctx, `INSERT INTO messages (pk, id, chat_jid, sender, sender_name, content, media_type, mimetype,
			timestamp, file_length, seconds, is_from_me, via_api, voice, filename, url, direct_path, media_key, file_sha256, file_enc_sha256,
			caixa_texto, caixa_midia, buscavel)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.pk, id, l.chat, l.remetente, l.nome, l.texto, l.tipo, l.mimetype, l.em, l.tamanho, l.segundos, l.deMim, l.viaAPI, l.voz,
		l.arquivo, l.url, l.caminho, ouNulo(l.mediaKey), ouNulo(l.fileSHA256), ouNulo(l.encSHA256), cx.texto, cx.midia, buscavel); err != nil {
		return fmt.Errorf("gravar pk %d: %w", l.pk, err)
	}
	if l.estado == "" {
		return nil
	}
	_, err := b.q.ExecContext(ctx, `INSERT INTO transcricoes (message_pk, estado, texto, caixa, modelo, automatica, pedida, tentativas, proxima_em, criada_em)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.pk, l.estado, l.transcrito, cx.transcricao, l.modelo, l.automatica, l.pedida, l.tentativas, l.proximaEm, l.transcritaEm)
	return err
}

// CopiarMensagens leva todas as mensagens para um banco novo, vazio.
func (b *Banco) CopiarMensagens(ctx context.Context, novo *Banco) error {
	ultimo := int64(-1 << 62)
	for {
		ls, err := b.cruas(ctx, `m.pk > ? ORDER BY m.pk LIMIT ?`, ultimo, lotePorVez)
		if err != nil || len(ls) == 0 {
			return err
		}
		if err := novo.EmTransacao(ctx, func(tx *Banco) error {
			for _, l := range ls {
				if err := tx.porCrua(ctx, l); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		ultimo = ls[len(ls)-1].pk
	}
}

// CopiarMudancas refaz no banco novo o que mudou desde Anotar e copia as outras
// tabelas. Ninguém pode estar escrevendo em b.
func (b *Banco) CopiarMudancas(ctx context.Context, novo *Banco) error {
	pks, err := inteiros(ctx, b.q, `SELECT pk FROM conversao_mudou UNION SELECT message_pk FROM transcricoes ORDER BY 1`)
	if err != nil {
		return err
	}
	// A transcrição que saiu da fila no meio não deixa rastro em b.
	doNovo, err := inteiros(ctx, novo.q, `SELECT message_pk FROM transcricoes`)
	if err != nil {
		return err
	}
	pks = append(pks, doNovo...)
	slices.Sort(pks)
	pks = slices.Compact(pks)
	return novo.EmTransacao(ctx, func(tx *Banco) error {
		// Tudo sai antes de algo entrar: uma mensagem pode ter tomado o lugar
		// (chat e ID) de outra.
		for _, pk := range pks {
			if _, err := tx.q.ExecContext(ctx, `DELETE FROM messages WHERE pk = ?`, pk); err != nil {
				return err
			}
		}
		for _, pk := range pks {
			ls, err := b.cruas(ctx, `m.pk = ?`, pk)
			if err != nil {
				return err
			}
			for _, l := range ls {
				if err := tx.porCrua(ctx, l); err != nil {
					return err
				}
			}
		}
		return b.copiarOutras(ctx, tx)
	})
}

func inteiros(ctx context.Context, q consultas, sql string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var l []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		l = append(l, n)
	}
	return l, rows.Err()
}

// proprias são as tabelas que a conversão trata à parte ou que só fazem sentido
// num dos lados.
var proprias = []string{"messages", "transcricoes", "cofre", "epocas", "blocos", "busca", "conversao_mudou"}

// outras lista as demais tabelas, inclusive as que outros pacotes criam.
func (b *Banco) outras(ctx context.Context) (map[string]string, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'table'
		AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT LIKE '%\_fts%' ESCAPE '\'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var nome, sql string
		if err := rows.Scan(&nome, &sql); err != nil {
			return nil, err
		}
		if !slices.Contains(proprias, nome) {
			m[nome] = sql
		}
	}
	return m, rows.Err()
}

func (b *Banco) copiarOutras(ctx context.Context, tx *Banco) error {
	ts, err := b.outras(ctx)
	if err != nil {
		return err
	}
	for nome, ddl := range ts {
		var existe bool
		if err := tx.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, nome).Scan(&existe); err != nil {
			return err
		}
		if !existe {
			if _, err := tx.q.ExecContext(ctx, ddl); err != nil {
				return fmt.Errorf("criar %s: %w", nome, err)
			}
		}
		if err := b.copiarTabela(ctx, tx, nome); err != nil {
			return fmt.Errorf("copiar %s: %w", nome, err)
		}
	}
	// O cursor dos eventos nunca é reaproveitado, nem com a tabela já limpa.
	var seq sql.NullInt64
	if err := b.q.QueryRowContext(ctx, `SELECT MAX(seq) FROM sqlite_sequence WHERE name = 'eventos'`).Scan(&seq); err != nil {
		return err
	}
	if seq.Valid {
		if _, err := tx.q.ExecContext(ctx, `DELETE FROM sqlite_sequence WHERE name = 'eventos'`); err != nil {
			return err
		}
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO sqlite_sequence (name, seq) VALUES ('eventos', ?)`, seq.Int64); err != nil {
			return err
		}
	}
	return nil
}

func (b *Banco) copiarTabela(ctx context.Context, tx *Banco, nome string) error {
	if nome != "chats" {
		if _, err := tx.q.ExecContext(ctx, `DELETE FROM `+nome); err != nil {
			return err
		}
	}
	rows, err := b.q.QueryContext(ctx, `SELECT * FROM `+nome)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	ins := `INSERT INTO ` + nome + ` (` + strings.Join(cols, ", ") + `) VALUES (` + strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + `)`
	if nome == "chats" {
		// As mensagens já copiadas apontam para eles: atualiza em vez de refazer.
		var troca []string
		for _, c := range cols {
			if c != "jid" {
				troca = append(troca, c+" = excluded."+c)
			}
		}
		ins += ` ON CONFLICT(jid) DO UPDATE SET ` + strings.Join(troca, ", ")
	}
	iDados, iTipo := slices.Index(cols, "dados"), slices.Index(cols, "tipo")
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	jids := map[string]bool{}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		// Em conta cifrada o log de eventos não guarda conteúdo (pacote registro).
		if nome == "eventos" && tx.cifra != nil && fmt.Sprint(vals[iTipo]) != "sessao" {
			vals[iDados] = ""
		}
		if nome == "chats" {
			jids[fmt.Sprint(vals[slices.Index(cols, "jid")])] = true
		}
		if _, err := tx.q.ExecContext(ctx, ins, vals...); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil || nome != "chats" {
		return err
	}
	return tx.tirarChats(ctx, jids)
}

// tirarChats apaga os chats que só o banco novo tem (reconciliados no meio).
func (b *Banco) tirarChats(ctx context.Context, ficam map[string]bool) error {
	rows, err := b.q.QueryContext(ctx, `SELECT jid FROM chats`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var fora []string
	for rows.Next() {
		var j string
		if err := rows.Scan(&j); err != nil {
			return err
		}
		if !ficam[j] {
			fora = append(fora, j)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, j := range fora {
		if _, err := b.q.ExecContext(ctx, `DELETE FROM chats WHERE jid = ?`, j); err != nil {
			return err
		}
	}
	return nil
}

// ErrDiferente: os bancos não têm o mesmo conteúdo.
var ErrDiferente = errors.New("os bancos têm conteúdo diferente")

// Comparar confere mensagem a mensagem, em claro, e a contagem das outras
// tabelas. Devolve quantas mensagens conferiu.
func (b *Banco) Comparar(ctx context.Context, outro *Banco) (int, error) {
	ultimo, n := int64(-1<<62), 0
	for {
		x, err := b.cruas(ctx, `m.pk > ? ORDER BY m.pk LIMIT ?`, ultimo, lotePorVez)
		if err != nil {
			return n, err
		}
		y, err := outro.cruas(ctx, `m.pk > ? ORDER BY m.pk LIMIT ?`, ultimo, lotePorVez)
		if err != nil {
			return n, err
		}
		if !slices.Equal(x, y) {
			return n, fmt.Errorf("%w: mensagens depois do pk %d", ErrDiferente, ultimo)
		}
		if len(x) == 0 {
			break
		}
		n += len(x)
		ultimo = x[len(x)-1].pk
	}
	ts, err := b.outras(ctx)
	if err != nil {
		return n, err
	}
	for nome := range ts {
		var x, y int
		if err := errors.Join(b.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+nome).Scan(&x), outro.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+nome).Scan(&y)); err != nil {
			return n, err
		}
		if x != y {
			return n, fmt.Errorf("%w: %s tem %d e %d linhas", ErrDiferente, nome, x, y)
		}
	}
	return n, nil
}

// Contagens são os totais que o dono da operação confere.
func (b *Banco) Contagens(ctx context.Context) (mensagens, conversas int, err error) {
	err = b.q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM messages), (SELECT COUNT(*) FROM chats)`).Scan(&mensagens, &conversas)
	return
}

// TemMensagem diz se existe mensagem com esse ID em algum chat.
func (b *Banco) TemMensagem(ctx context.Context, id string) (tem bool, err error) {
	err = b.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE id = ?)`, id).Scan(&tem)
	return
}
