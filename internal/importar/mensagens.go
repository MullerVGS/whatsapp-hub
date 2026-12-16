package importar

import (
	"context"
	"database/sql"
	"fmt"
	"mime"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// loteMensagens é quantas mensagens entram por transação.
const loteMensagens = 5000

// formatosData são os que o go-sqlite3 do fork grava e lê (time.Time vira o
// primeiro, com o fuso do container: -03:00).
var formatosData = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

// paraHora lê a data do fork. Sem fuso, vale UTC (como o go-sqlite3); número
// é unix. A hora zero do Go e o vazio não são datas.
func paraHora(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n <= 0 {
			return time.Time{}, false
		}
		return time.Unix(n, 0), true
	}
	for _, f := range formatosData {
		if t, err := time.Parse(f, s); err == nil {
			if t.Year() <= 1970 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// nomeGerado é o nome que o fork inventava para mídia sem nome, com a hora da
// gravação (não da mensagem); o hub deixa vazio.
var nomeGerado = regexp.MustCompile(`^(image|video|audio|document)_\d{8}_\d{6}(\.[a-z0-9]+)?$`)

// tamanhoLID: usuários com 14 dígitos ou mais são LID quando nada mais diz.
// Telefones E.164 vão até 15, mas no WhatsApp quase todos têm até 13.
const tamanhoLID = 14

// conversor transforma as linhas do fork nas do hub.
type conversor struct {
	id identidade
	r  *Relatorio
}

// chat devolve o JID do chat no hub: LID conhecido vira o telefone.
func (c *conversor) chat(jid string) (string, bool) {
	j, err := types.ParseJID(jid)
	if err != nil || j.User == "" && j.Server == "" {
		return jid, false
	}
	j = j.ToNonAD()
	if j.Server == types.HiddenUserServer {
		if pn, ok := c.id.lidParaPN[j.User]; ok {
			return types.NewJID(pn, types.DefaultUserServer).String(), true
		}
	}
	return j.String(), false
}

func individual(j types.JID) bool {
	return j.Server == types.DefaultUserServer || j.Server == types.HiddenUserServer
}

// remetente completa o remetente do fork, que só guardava o usuário (número
// ou LID). Ordem: dono (as próprias vão com o número do dispositivo, como na
// ingestão), mapa LID, dono do chat individual, contatos, tamanho.
func (c *conversor) remetente(usuario, chatOrig, chatNovo string, deMim bool) string {
	usuario = strings.TrimSpace(usuario)
	if deMim && !c.id.dispositivo.IsEmpty() {
		return c.id.dispositivo.ToNonAD().String()
	}
	orig, _ := types.ParseJID(chatOrig)
	novo, _ := types.ParseJID(chatNovo)
	if strings.Contains(usuario, "@") {
		j, err := types.ParseJID(usuario)
		if err != nil {
			return usuario
		}
		usuario = j.User
		if j.Server != types.HiddenUserServer {
			return j.ToNonAD().String()
		}
	}
	if usuario == "" {
		if individual(novo) && !deMim {
			return novo.String()
		}
		return ""
	}
	if pn, ok := c.id.lidParaPN[usuario]; ok {
		c.r.RemetentesLIDParaTelefone++
		return types.NewJID(pn, types.DefaultUserServer).String()
	}
	if c.id.telefones[usuario] {
		return types.NewJID(usuario, types.DefaultUserServer).String()
	}
	if individual(orig) && usuario == orig.User {
		return novo.ToNonAD().String()
	}
	if individual(novo) && usuario == novo.User {
		return novo.ToNonAD().String()
	}
	if !c.id.dispositivo.IsEmpty() && usuario == c.id.dispositivo.User {
		return c.id.dispositivo.ToNonAD().String()
	}
	if !c.id.lid.IsEmpty() && usuario == c.id.lid.User {
		return c.id.lid.ToNonAD().String()
	}
	if s, ok := c.id.servidorDoContato[usuario]; ok && (s == types.DefaultUserServer || s == types.HiddenUserServer) {
		return types.NewJID(usuario, s).String()
	}
	c.r.RemetentesPorTamanho++
	if len(usuario) >= tamanhoLID {
		return types.NewJID(usuario, types.HiddenUserServer).String()
	}
	return types.NewJID(usuario, types.DefaultUserServer).String()
}

// midia converte os campos de mídia: a url do fork vai inteira para url e o
// caminho com a query (que assina na CDN) para direct_path; o nome inventado
// sai; o mimetype, que o fork não guardava, sai do tipo e da extensão.
func midia(tipo, arquivo, url string) (nome, mimetype, urlNova, directPath string) {
	if tipo == "" {
		return "", "", "", ""
	}
	nome = arquivo
	if tipo != "document" || nomeGerado.MatchString(nome) {
		nome = ""
	}
	switch tipo {
	case "image":
		mimetype = "image/jpeg"
	case "video":
		mimetype = "video/mp4"
	case "audio":
		mimetype = "audio/ogg; codecs=opus"
	case "sticker":
		mimetype = "image/webp"
	case "document":
		if ext := strings.ToLower(filepath.Ext(nome)); ext != "" {
			mimetype = mime.TypeByExtension(ext)
		}
	}
	switch {
	case strings.HasPrefix(url, "/"):
		directPath = url
	case url != "":
		urlNova = url
		if _, depois, ok := strings.Cut(url, ".net/"); ok {
			directPath = "/" + depois
		}
	}
	return nome, mimetype, urlNova, directPath
}

// colunas devolve as colunas da tabela (as do fork mudaram com o tempo).
func colunas(ctx context.Context, db *sql.DB, tabela string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, tabela)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cs := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		cs[n] = true
	}
	return cs, rows.Err()
}

func colunaOu(cs map[string]bool, nome, padrao string) string {
	if cs[nome] {
		return nome
	}
	return padrao
}

// importarMensagens copia chats e mensagens do messages.db do fork para o
// banco da conta. Nunca sobrescreve o que já está no hub: mensagem repetida
// (mesmo id no mesmo chat) fica como está, e o chat só ganha nome se o dele
// for provisório.
func importarMensagens(ctx context.Context, arquivo string, b *mensagens.Banco, id identidade, r *Relatorio) error {
	src, err := abrir(arquivo)
	if err != nil {
		return err
	}
	defer src.Close()
	cv := &conversor{id: id, r: r}

	csChats, err := colunas(ctx, src, "chats")
	if err != nil {
		return err
	}
	csMsgs, err := colunas(ctx, src, "messages")
	if err != nil {
		return err
	}
	if len(csChats) == 0 || len(csMsgs) == 0 {
		return fmt.Errorf("%s não tem as tabelas do fork", filepath.Base(arquivo))
	}

	dst := b.DB()
	conhecidos := map[string]bool{}
	if err := importarChats(ctx, src, dst, cv, csChats, conhecidos); err != nil {
		return err
	}

	q := fmt.Sprintf(`SELECT id, chat_jid, COALESCE(sender, ''), COALESCE(%s, ''), COALESCE(content, ''),
		COALESCE(CAST(timestamp AS TEXT), ''), COALESCE(CAST(is_from_me AS INTEGER), 0),
		COALESCE(CAST(%s AS INTEGER), 0), COALESCE(media_type, ''), COALESCE(filename, ''), COALESCE(url, ''),
		media_key, file_sha256, file_enc_sha256, COALESCE(file_length, 0)
		FROM messages`,
		colunaOu(csMsgs, "sender_name", "NULL"), colunaOu(csMsgs, "via_api", "0"))
	rows, err := src.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()

	var tx *sql.Tx
	var ins, chatIns *sql.Stmt
	abrir := func() error {
		var err error
		if tx, err = dst.BeginTx(ctx, nil); err != nil {
			return err
		}
		if ins, err = tx.PrepareContext(ctx, `INSERT INTO messages
			(id, chat_jid, sender, sender_name, content, timestamp, is_from_me, via_api,
			 media_type, filename, mimetype, url, direct_path, media_key, file_sha256, file_enc_sha256, file_length)
			VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id, chat_jid) DO NOTHING`); err != nil {
			return err
		}
		chatIns, err = tx.PrepareContext(ctx, `INSERT INTO chats (jid) VALUES (?) ON CONFLICT(jid) DO NOTHING`)
		return err
	}
	fechar := func() error {
		ins.Close()
		chatIns.Close()
		return tx.Commit()
	}
	if err := abrir(); err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()

	noLote := 0
	for rows.Next() {
		var (
			idMsg, chatJID, sender, senderName, content, ts, tipo, arquivoMidia, url string
			deMim, viaAPI, tamanho                                                   int64
			mediaKey, sha, encSha                                                    []byte
		)
		if err := rows.Scan(&idMsg, &chatJID, &sender, &senderName, &content, &ts, &deMim, &viaAPI,
			&tipo, &arquivoMidia, &url, &mediaKey, &sha, &encSha, &tamanho); err != nil {
			return err
		}
		r.Mensagens++
		em, ok := paraHora(ts)
		if !ok || idMsg == "" || chatJID == "" || (content == "" && tipo == "") {
			r.Ignoradas++
			continue
		}
		chat, _ := cv.chat(chatJID)
		rem := cv.remetente(sender, chatJID, chat, deMim != 0)
		nome, mimetype, urlNova, dp := midia(tipo, arquivoMidia, url)
		if !conhecidos[chat] {
			if _, err := chatIns.ExecContext(ctx, chat); err != nil {
				return err
			}
			conhecidos[chat] = true
		}
		res, err := ins.ExecContext(ctx, idMsg, chat, rem, senderName, content, em.Unix(), deMim != 0, viaAPI != 0,
			tipo, nome, mimetype, urlNova, dp, mediaKey, sha, encSha, max(tamanho, 0))
		if err != nil {
			return fmt.Errorf("gravar mensagem: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			r.MensagensNovas++
		}
		if noLote++; noLote >= loteMensagens {
			if err := fechar(); err != nil {
				return err
			}
			tx = nil
			if err := abrir(); err != nil {
				return err
			}
			noLote = 0
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	err = fechar()
	tx = nil
	return err
}

// importarChats copia a tabela de chats, juntando o chat LID ao do telefone
// quando o mapa é conhecido.
func importarChats(ctx context.Context, src, dst *sql.DB, cv *conversor, cs map[string]bool, conhecidos map[string]bool) error {
	q := fmt.Sprintf(`SELECT jid, COALESCE(name, ''), COALESCE(CAST(last_message_time AS TEXT), ''),
		COALESCE(CAST(%s AS INTEGER), 0) FROM chats`, colunaOu(cs, "archived", "0"))
	rows, err := src.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	type linha struct {
		jid, nome string
		ultima    time.Time
		arquivada bool
	}
	var lista []linha
	for rows.Next() {
		var jid, nome, ultima string
		var arq int64
		if err := rows.Scan(&jid, &nome, &ultima, &arq); err != nil {
			rows.Close()
			return err
		}
		cv.r.Chats++
		novo, doLID := cv.chat(jid)
		if doLID {
			cv.r.ChatsLIDParaTelefone++
		}
		t, _ := paraHora(ultima)
		lista = append(lista, linha{jid: novo, nome: nome, ultima: t, arquivada: arq != 0})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	tx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, l := range lista {
		var ultima any
		if !l.ultima.IsZero() {
			ultima = l.ultima.Unix()
		}
		var atual sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT name FROM chats WHERE jid = ?`, l.jid).Scan(&atual)
		switch {
		case err == sql.ErrNoRows:
			if _, err := tx.ExecContext(ctx, `INSERT INTO chats (jid, name, last_message_time, archived)
				VALUES (?, NULLIF(?, ''), ?, ?)`, l.jid, l.nome, ultima, l.arquivada); err != nil {
				return err
			}
			cv.r.ChatsNovos++
		case err != nil:
			return err
		default:
			trocar := l.nome != "" && mensagens.NomeProvisorio(atual.String) && !mensagens.NomeProvisorio(l.nome)
			if atual.String == "" && l.nome != "" {
				trocar = true
			}
			if _, err := tx.ExecContext(ctx, `UPDATE chats SET
					name = CASE WHEN ? THEN ? ELSE name END,
					last_message_time = MAX(COALESCE(last_message_time, 0), COALESCE(?, 0)),
					archived = MAX(archived, ?)
				WHERE jid = ?`, trocar, l.nome, ultima, l.arquivada, l.jid); err != nil {
				return err
			}
		}
		conhecidos[l.jid] = true
	}
	return tx.Commit()
}
