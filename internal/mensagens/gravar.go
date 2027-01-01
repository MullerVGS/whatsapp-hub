package mensagens

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
)

// Midia são os dados de uma mídia, com o que o download precisa (ticket 08).
type Midia struct {
	// Tipo: image, video, audio, document ou sticker.
	Tipo     string
	Arquivo  string
	Mimetype string
	URL      string
	// DirectPath leva a query (oh, oe, _nc_sid), que assina o caminho na CDN.
	DirectPath    string
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	Tamanho       uint64
	// Voz: áudio gravado na hora, não música nem arquivo encaminhado.
	Voz bool
	// Segundos é a duração do áudio (0 = desconhecida).
	Segundos uint32
}

// Mensagem é uma mensagem gravada. Na gravação só valem os campos de origem;
// ChatNome, ChatGrupo e RemetenteNome são preenchidos na leitura.
type Mensagem struct {
	ID      string
	ChatJID string
	// Remetente é o JID sem dispositivo (telefone quando conhecido, senão LID).
	Remetente string
	// NomeEnviado é o nome com que o remetente apareceu ao gravar (agenda ou PushName).
	NomeEnviado string
	Texto       string
	Em          time.Time
	DeMim       bool
	// ViaAPI: enviada por um agente pelo hub, não pelo celular.
	ViaAPI bool
	Midia  *Midia

	// Preenchidos na leitura.
	ChatNome      string
	ChatGrupo     bool
	RemetenteNome string
	// Transcricao do áudio, se ele tem uma ou está na fila.
	Transcricao *Transcricao
}

// GravarChat cria ou atualiza o chat: nome vazio não apaga o guardado e a data
// da última mensagem nunca regride.
func (b *Banco) GravarChat(ctx context.Context, jid, nome string, ultima time.Time) error {
	_, err := b.q.ExecContext(ctx, `INSERT INTO chats (jid, name, last_message_time) VALUES (?, NULLIF(?, ''), ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = COALESCE(excluded.name, chats.name),
			last_message_time = MAX(COALESCE(chats.last_message_time, 0), COALESCE(excluded.last_message_time, 0))`,
		jid, nome, unix(ultima))
	return err
}

// NomeDoChat devolve o nome guardado do chat ("" se não há chat ou nome).
func (b *Banco) NomeDoChat(ctx context.Context, jid string) (string, error) {
	var nome sql.NullString
	err := b.q.QueryRowContext(ctx, `SELECT name FROM chats WHERE jid = ?`, jid).Scan(&nome)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return nome.String, err
}

// DefinirArquivada grava se o chat está arquivado no celular (criando o chat se preciso).
func (b *Banco) DefinirArquivada(ctx context.Context, jid string, arquivada bool) error {
	_, err := b.q.ExecContext(ctx, `INSERT INTO chats (jid, archived) VALUES (?, ?)
		ON CONFLICT(jid) DO UPDATE SET archived = excluded.archived`, jid, arquivada)
	return err
}

// GravarMensagem grava ou substitui a mensagem (mesmo id no mesmo chat). O
// chat precisa existir (GravarChat antes). Mensagem sem texto e sem mídia é ignorada.
func (b *Banco) GravarMensagem(ctx context.Context, m Mensagem) error {
	if m.Texto == "" && m.Midia == nil {
		return nil
	}
	md := m.Midia
	if md == nil {
		md = &Midia{}
	}
	var cx caixas
	buscavel := false
	if b.cifra != nil {
		var err error
		buscavel = m.Texto != "" || md.Arquivo != ""
		if m.Texto != "" {
			if cx.texto, err = b.fechar(ctx, rotuloTexto(m.ID), []byte(m.Texto)); err != nil {
				return err
			}
		}
		if m.Midia != nil {
			if cx.midia, err = b.fecharMidia(ctx, m.ID, *md); err != nil {
				return err
			}
		}
		m.Texto = ""
		md = &Midia{Tipo: md.Tipo, Mimetype: md.Mimetype, Tamanho: md.Tamanho, Voz: md.Voz, Segundos: md.Segundos}
	}
	_, err := b.q.ExecContext(ctx, `INSERT INTO messages
		(id, chat_jid, sender, sender_name, content, timestamp, is_from_me, via_api,
		 media_type, filename, mimetype, url, direct_path, media_key, file_sha256, file_enc_sha256, file_length, voice, seconds,
		 caixa_texto, caixa_midia, buscavel)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, chat_jid) DO UPDATE SET
			sender = excluded.sender,
			sender_name = COALESCE(excluded.sender_name, messages.sender_name),
			content = excluded.content,
			timestamp = excluded.timestamp,
			is_from_me = excluded.is_from_me,
			via_api = MAX(messages.via_api, excluded.via_api),
			media_type = excluded.media_type,
			filename = excluded.filename,
			mimetype = excluded.mimetype,
			url = excluded.url,
			direct_path = excluded.direct_path,
			media_key = excluded.media_key,
			file_sha256 = excluded.file_sha256,
			file_enc_sha256 = excluded.file_enc_sha256,
			file_length = excluded.file_length,
			voice = excluded.voice,
			seconds = MAX(messages.seconds, excluded.seconds),
			caixa_texto = excluded.caixa_texto,
			caixa_midia = excluded.caixa_midia,
			buscavel = excluded.buscavel`,
		m.ID, m.ChatJID, m.Remetente, m.NomeEnviado, m.Texto, m.Em.Unix(), m.DeMim, m.ViaAPI,
		md.Tipo, md.Arquivo, md.Mimetype, md.URL, md.DirectPath, md.MediaKey, md.FileSHA256, md.FileEncSHA256, md.Tamanho, md.Voz, md.Segundos,
		cx.texto, cx.midia, buscavel)
	return err
}

// MarcarViaAPI marca a mensagem como enviada por um agente pelo hub.
func (b *Banco) MarcarViaAPI(ctx context.Context, chatJID, id string) error {
	_, err := b.q.ExecContext(ctx, `UPDATE messages SET via_api = 1 WHERE id = ? AND chat_jid = ?`, id, chatJID)
	return err
}

// NomeProvisorio diz se o nome guardado é só um número (telefone, LID ou ID
// de grupo) ou vazio, isto é, se vale trocar por um nome melhor.
func NomeProvisorio(nome string) bool {
	nome = strings.TrimPrefix(strings.TrimSpace(nome), "Group ")
	nome = strings.TrimPrefix(nome, "+")
	if nome == "" {
		return true
	}
	for _, r := range nome {
		if !unicode.IsDigit(r) && r != ' ' && r != '-' {
			return false
		}
	}
	return true
}

// ResultadoReconciliacao conta o que Reconciliar mudou.
type ResultadoReconciliacao struct {
	ChatsMovidos, Remetentes, Renomeados int64
}

// Reconciliar conserta o que foi gravado antes de o mapeamento LID→telefone
// ser conhecido: move conversas @lid para o chat do número, troca remetentes
// LID pelo telefone e dá nome aos chats individuais que só tinham número.
// mapaLID vai do usuário LID ao usuário telefone (só dígitos); nomes vai do
// JID ao melhor nome da agenda. Idempotente.
func (b *Banco) Reconciliar(ctx context.Context, mapaLID, nomes map[string]string) (ResultadoReconciliacao, error) {
	var res ResultadoReconciliacao
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	for lid, pn := range mapaLID {
		if lid == "" || pn == "" {
			continue
		}
		lidJID, pnJID := lid+"@lid", pn+"@s.whatsapp.net"

		var nome sql.NullString
		var ultima sql.NullInt64
		var arquivada, bloqueada bool
		err := tx.QueryRowContext(ctx, `SELECT name, last_message_time, archived, bloqueada FROM chats WHERE jid = ?`, lidJID).
			Scan(&nome, &ultima, &arquivada, &bloqueada)
		switch {
		case err == nil:
			if _, err := tx.ExecContext(ctx, `INSERT INTO chats (jid, name, last_message_time, archived, bloqueada) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(jid) DO UPDATE SET
					name = CASE WHEN COALESCE(chats.name, '') = '' THEN excluded.name ELSE chats.name END,
					last_message_time = MAX(COALESCE(chats.last_message_time, 0), COALESCE(excluded.last_message_time, 0)),
					archived = MAX(chats.archived, excluded.archived),
					bloqueada = MAX(chats.bloqueada, excluded.bloqueada)`,
				pnJID, nome, ultima, arquivada, bloqueada); err != nil {
				return res, err
			}
			// A mesma mensagem pode estar nos dois chats: fica a do número, com o nome do lado LID se faltava.
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET sender_name = (
					SELECT l.sender_name FROM messages l WHERE l.chat_jid = ? AND l.id = messages.id)
				WHERE chat_jid = ? AND sender_name IS NULL
					AND id IN (SELECT id FROM messages WHERE chat_jid = ? AND sender_name IS NOT NULL)`,
				lidJID, pnJID, lidJID); err != nil {
				return res, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE messages SET chat_jid = ? WHERE chat_jid = ?`, pnJID, lidJID); err != nil {
				return res, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE chat_jid = ?`, lidJID); err != nil {
				return res, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM chats WHERE jid = ?`, lidJID); err != nil {
				return res, err
			}
			res.ChatsMovidos++
		case !errors.Is(err, sql.ErrNoRows):
			return res, err
		}

		r, err := tx.ExecContext(ctx, `UPDATE messages SET sender = ? WHERE sender = ?`, pnJID, lidJID)
		if err != nil {
			return res, err
		}
		n, _ := r.RowsAffected()
		res.Remetentes += n
	}

	rows, err := tx.QueryContext(ctx, `SELECT jid, COALESCE(name, '') FROM chats
		WHERE jid LIKE '%@s.whatsapp.net' OR jid LIKE '%@lid'`)
	if err != nil {
		return res, err
	}
	var trocas [][2]string
	for rows.Next() {
		var jid, nome string
		if err := rows.Scan(&jid, &nome); err != nil {
			rows.Close()
			return res, err
		}
		if !NomeProvisorio(nome) {
			continue
		}
		trocas = append(trocas, [2]string{jid, nome})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	for _, t := range trocas {
		novo := nomes[t[0]]
		if novo == "" {
			novo = ultimoNomeEnviado(ctx, tx, t[0])
		}
		if novo == "" || novo == t[1] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET name = ? WHERE jid = ?`, novo, t[0]); err != nil {
			return res, err
		}
		res.Renomeados++
	}
	return res, tx.Commit()
}

// ultimoNomeEnviado é o nome mais recente com que o dono do chat individual
// assinou uma mensagem.
func ultimoNomeEnviado(ctx context.Context, tx *sql.Tx, chatJID string) string {
	var nome string
	_ = tx.QueryRowContext(ctx, `SELECT sender_name FROM messages
		WHERE chat_jid = ? AND sender = ? AND is_from_me = 0 AND COALESCE(sender_name, '') <> ''
		ORDER BY timestamp DESC LIMIT 1`, chatJID, chatJID).Scan(&nome)
	return nome
}

// AtualizarTexto troca o texto de uma mensagem (edição); ErrNaoEncontrado se não existe.
func (b *Banco) AtualizarTexto(ctx context.Context, chatJID, id, texto string) error {
	if b.cifra != nil {
		caixa, err := b.fechar(ctx, rotuloTexto(id), []byte(texto))
		if err != nil {
			return err
		}
		r, err := b.q.ExecContext(ctx, `UPDATE messages SET caixa_texto = ?, buscavel = 1 WHERE chat_jid = ? AND id = ?`, caixa, chatJID, id)
		return conferirAfetadas(r, err)
	}
	r, err := b.q.ExecContext(ctx, `UPDATE messages SET content = ? WHERE chat_jid = ? AND id = ?`, texto, chatJID, id)
	return conferirAfetadas(r, err)
}

// ApagarMensagem remove a mensagem (apagada para todos); ErrNaoEncontrado se não existe.
func (b *Banco) ApagarMensagem(ctx context.Context, chatJID, id string) error {
	r, err := b.q.ExecContext(ctx, `DELETE FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, id)
	return conferirAfetadas(r, err)
}

func conferirAfetadas(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNaoEncontrado
	}
	return nil
}
