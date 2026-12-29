package mensagens

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
)

// Status é o chat dos status do WhatsApp, fora das listas salvo pedido.
const Status = "status@broadcast"

// Chat é uma conversa da conta.
type Chat struct {
	JID string
	// Nome é o melhor nome conhecido; sem nome, o número.
	Nome      string
	Grupo     bool
	Arquivada bool
	// UltimaEm é a hora da última mensagem (zero se nenhuma).
	UltimaEm time.Time
	// Previa é a última mensagem numa linha, já no formato único (sem corte).
	Previa string
	// PreviaAutor é quem mandou a última mensagem: "Eu" nas minhas, o nome
	// da pessoa num grupo, vazio numa conversa individual recebida.
	PreviaAutor string
}

// FiltroChats escolhe chats em ListarChats.
type FiltroChats struct {
	// Busca filtra por trecho do nome ou do JID, sem diferenciar caixa.
	Busca             string
	IncluirStatus     bool
	OcultarArquivadas bool
	SoArquivadas      bool
	// Tipo: "grupo", "individual" ou "" (os dois).
	Tipo string
	// PorNome ordena pelo nome em vez da última mensagem.
	PorNome bool
	// Limite padrão 50, máximo 500.
	Limite, Deslocamento int
}

// FiltroMensagens escolhe mensagens em Mensagens e Buscar.
type FiltroMensagens struct {
	ChatJID string
	// Remetente é o JID de quem enviou.
	Remetente string
	// Desde (inclusive) e Ate (exclusive); zero = sem limite.
	Desde, Ate    time.Time
	IncluirStatus bool
	// Limite padrão 20, máximo 500: as mais recentes, devolvidas em ordem cronológica.
	Limite, Deslocamento int
	// MaisAntigas pega as primeiras do intervalo em vez das últimas (para
	// ler a partir de Desde); a saída continua cronológica.
	MaisAntigas bool
}

// ErrBuscaVazia: o texto da busca não tem nenhuma palavra.
var ErrBuscaVazia = errors.New("busca sem palavras")

func limite(n, padrao int) int {
	if n <= 0 {
		return padrao
	}
	return min(n, 500)
}

// ListarChats devolve os chats da conta, do mais recente ao mais antigo.
// Chats sem mensagem também aparecem, no fim.
func (b *Banco) ListarChats(ctx context.Context, f FiltroChats) ([]Chat, error) {
	where := []string{"1=1"}
	var args []any
	if !f.IncluirStatus {
		where = append(where, "c.jid <> ?")
		args = append(args, Status)
	}
	if f.OcultarArquivadas {
		where = append(where, "c.archived = 0")
	}
	if f.SoArquivadas {
		where = append(where, "c.archived = 1")
	}
	switch f.Tipo {
	case "grupo":
		where = append(where, "c.jid LIKE '%@g.us'")
	case "individual":
		where = append(where, "c.jid NOT LIKE '%@g.us'")
	}
	if s := strings.TrimSpace(f.Busca); s != "" {
		where = append(where, "(LOWER(COALESCE(c.name, '')) LIKE ? ESCAPE '\\' OR c.jid LIKE ? ESCAPE '\\')")
		p := "%" + escaparLike(strings.ToLower(s)) + "%"
		args = append(args, p, p)
	}
	ordem := ordemRecentes
	if f.PorNome {
		ordem = "LOWER(COALESCE(NULLIF(c.name, ''), c.jid)), c.jid"
	}
	args = append(args, limite(f.Limite, 50), max(f.Deslocamento, 0))
	return b.chats(ctx, strings.Join(where, " AND "), ordem, args...)
}

// Chat devolve um chat pelo JID (ErrNaoEncontrado se a conta não o tem).
func (b *Banco) Chat(ctx context.Context, jid string) (Chat, error) {
	l, err := b.chats(ctx, "c.jid = ?", ordemRecentes, jid, 1, 0)
	if err != nil {
		return Chat{}, err
	}
	if len(l) == 0 {
		return Chat{}, ErrNaoEncontrado
	}
	return l[0], nil
}

const ordemRecentes = "c.last_message_time IS NULL, c.last_message_time DESC, c.jid"

func (b *Banco) chats(ctx context.Context, where, ordem string, args ...any) ([]Chat, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT c.jid, COALESCE(c.name, ''), c.archived, c.last_message_time,
			u.content, u.media_type, u.filename, u.sender, u.sender_name, u.is_from_me, s.name,
			COALESCE(u.seconds, 0), COALESCE(t.estado, ''), COALESCE(t.texto, '')
		FROM chats c
		LEFT JOIN messages u ON u.pk = (
			SELECT pk FROM messages WHERE chat_jid = c.jid ORDER BY timestamp DESC, pk DESC LIMIT 1)
		LEFT JOIN chats s ON s.jid = u.sender
		LEFT JOIN transcricoes t ON t.message_pk = u.pk
		WHERE `+where+`
		ORDER BY `+ordem+`
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Chat
	for rows.Next() {
		var c Chat
		var ultima sql.NullInt64
		var texto, tipo, arquivo, rem, nomeEnviado, nomeChatRem sql.NullString
		var deMim sql.NullBool
		var segundos uint32
		var estado EstadoTranscricao
		var transcrito string
		if err := rows.Scan(&c.JID, &c.Nome, &c.Arquivada, &ultima, &texto, &tipo, &arquivo,
			&rem, &nomeEnviado, &deMim, &nomeChatRem, &segundos, &estado, &transcrito); err != nil {
			return nil, err
		}
		c.UltimaEm = deUnix(ultima)
		c.Grupo = EhGrupo(c.JID)
		if NomeProvisorio(c.Nome) {
			c.Nome = NumeroLegivel(c.JID)
		}
		if texto.Valid {
			var md *Midia
			if tipo.String != "" {
				md = &Midia{Tipo: tipo.String, Arquivo: arquivo.String, Segundos: segundos}
			}
			m := Mensagem{ChatJID: c.JID, Remetente: rem.String, NomeEnviado: nomeEnviado.String,
				DeMim: deMim.Bool, Texto: texto.String, Midia: md, Transcricao: novaTranscricao(estado, transcrito)}
			c.Previa = Corpo(m, 0)
			if m.DeMim || c.Grupo {
				c.PreviaAutor = nomeRemetente(m, nomeChatRem.String)
			}
		}
		lista = append(lista, c)
	}
	return lista, rows.Err()
}

const selecaoMensagem = `SELECT m.id, m.chat_jid, m.sender, COALESCE(m.sender_name, ''), m.content, m.timestamp,
		m.is_from_me, m.via_api, m.media_type, m.filename, m.mimetype, m.url, m.direct_path,
		m.media_key, m.file_sha256, m.file_enc_sha256, m.file_length,
		m.voice, m.seconds, COALESCE(t.estado, ''), COALESCE(t.texto, ''),
		COALESCE(c.name, ''), COALESCE(s.name, '')
	FROM messages m
	JOIN chats c ON c.jid = m.chat_jid
	LEFT JOIN chats s ON s.jid = m.sender
	LEFT JOIN transcricoes t ON t.message_pk = m.pk`

// achadosFTS são as mensagens cujo texto ou transcrição casa com a consulta;
// leva dois argumentos.
const achadosFTS = `SELECT rowid AS r FROM messages_fts WHERE messages_fts MATCH ?
	UNION SELECT rowid FROM transcricoes_fts WHERE transcricoes_fts MATCH ?`

func novaTranscricao(estado EstadoTranscricao, texto string) *Transcricao {
	if estado == "" {
		return nil
	}
	return &Transcricao{Estado: estado, Texto: texto}
}

// Mensagens devolve as mensagens mais recentes do filtro, em ordem cronológica.
func (b *Banco) Mensagens(ctx context.Context, f FiltroMensagens) ([]Mensagem, error) {
	where, args := filtroSQL(f)
	args = append(args, limite(f.Limite, 20), max(f.Deslocamento, 0))
	if f.MaisAntigas {
		l, err := b.mensagens(ctx, selecaoMensagem+` WHERE `+where+`
			ORDER BY m.timestamp, m.pk LIMIT ? OFFSET ?`, args...)
		// mensagens inverte achando que veio da mais nova; aqui já veio cronológica.
		for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
			l[i], l[j] = l[j], l[i]
		}
		return l, err
	}
	return b.mensagens(ctx, selecaoMensagem+` WHERE `+where+`
		ORDER BY m.timestamp DESC, m.pk DESC LIMIT ? OFFSET ?`, args...)
}

// Buscar acha mensagens pelo texto (e pelo nome do arquivo ou pela
// transcrição do áudio) no índice FTS5,
// sem diferenciar acento e caixa; cada palavra vale também como prefixo e
// todas precisam aparecer. Devolve as mais recentes, em ordem cronológica.
func (b *Banco) Buscar(ctx context.Context, texto string, f FiltroMensagens) ([]Mensagem, error) {
	q := consultaFTS(texto)
	if q == "" {
		return nil, ErrBuscaVazia
	}
	where, args := filtroSQL(f)
	args = append([]any{q, q}, args...)
	args = append(args, limite(f.Limite, 20), max(f.Deslocamento, 0))
	return b.mensagens(ctx, selecaoMensagem+`
		JOIN (`+achadosFTS+`) busca ON busca.r = m.pk
		WHERE `+where+`
		ORDER BY m.timestamp DESC, m.pk DESC LIMIT ? OFFSET ?`, args...)
}

// Mensagem devolve uma mensagem pelo chat e ID, com os dados da mídia.
func (b *Banco) Mensagem(ctx context.Context, chatJID, id string) (Mensagem, error) {
	l, err := b.mensagens(ctx, selecaoMensagem+` WHERE m.chat_jid = ? AND m.id = ? LIMIT 1`, chatJID, id)
	if err != nil {
		return Mensagem{}, err
	}
	if len(l) == 0 {
		return Mensagem{}, ErrNaoEncontrado
	}
	return l[0], nil
}

func filtroSQL(f FiltroMensagens) (string, []any) {
	where := []string{"1=1"}
	var args []any
	if f.ChatJID != "" {
		where = append(where, "m.chat_jid = ?")
		args = append(args, f.ChatJID)
	} else if !f.IncluirStatus {
		where = append(where, "m.chat_jid <> ?")
		args = append(args, Status)
	}
	if f.Remetente != "" {
		where = append(where, "m.sender = ?")
		args = append(args, f.Remetente)
	}
	if !f.Desde.IsZero() {
		where = append(where, "m.timestamp >= ?")
		args = append(args, f.Desde.Unix())
	}
	if !f.Ate.IsZero() {
		where = append(where, "m.timestamp < ?")
		args = append(args, f.Ate.Unix())
	}
	return strings.Join(where, " AND "), args
}

func (b *Banco) mensagens(ctx context.Context, q string, args ...any) ([]Mensagem, error) {
	rows, err := b.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Mensagem
	for rows.Next() {
		var m Mensagem
		var md Midia
		var em int64
		var nomeChatRemetente string
		var estado EstadoTranscricao
		var transcrito string
		if err := rows.Scan(&m.ID, &m.ChatJID, &m.Remetente, &m.NomeEnviado, &m.Texto, &em,
			&m.DeMim, &m.ViaAPI, &md.Tipo, &md.Arquivo, &md.Mimetype, &md.URL, &md.DirectPath,
			&md.MediaKey, &md.FileSHA256, &md.FileEncSHA256, &md.Tamanho,
			&md.Voz, &md.Segundos, &estado, &transcrito, &m.ChatNome, &nomeChatRemetente); err != nil {
			return nil, err
		}
		m.Em = time.Unix(em, 0)
		if md.Tipo != "" {
			m.Midia = &md
		}
		m.Transcricao = novaTranscricao(estado, transcrito)
		m.ChatGrupo = EhGrupo(m.ChatJID)
		if NomeProvisorio(m.ChatNome) {
			m.ChatNome = NumeroLegivel(m.ChatJID)
		}
		m.RemetenteNome = nomeRemetente(m, nomeChatRemetente)
		lista = append(lista, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Consultas vêm da mais nova para a mais antiga; a saída é cronológica.
	for i, j := 0, len(lista)-1; i < j; i, j = i+1, j-1 {
		lista[i], lista[j] = lista[j], lista[i]
	}
	return lista, nil
}

// nomeRemetente: "Eu" para as minhas; senão o nome do chat individual da
// pessoa, o nome com que ela assinou e, por último, o número.
func nomeRemetente(m Mensagem, nomeChat string) string {
	switch {
	case m.DeMim:
		return "Eu"
	case !NomeProvisorio(nomeChat):
		return nomeChat
	case strings.TrimSpace(m.NomeEnviado) != "":
		return m.NomeEnviado
	case m.Remetente != "":
		return NumeroLegivel(m.Remetente)
	default:
		return NumeroLegivel(m.ChatJID)
	}
}

// EhGrupo diz se o JID é de um grupo.
func EhGrupo(jid string) bool { return strings.HasSuffix(jid, "@g.us") }

// NumeroLegivel mostra o JID sem o servidor: telefone com "+", o resto como veio.
func NumeroLegivel(jid string) string {
	user, server, _ := strings.Cut(jid, "@")
	if server == "s.whatsapp.net" {
		return "+" + user
	}
	return user
}

// consultaFTS transforma o texto livre numa consulta FTS5 segura: cada
// palavra entre aspas, como prefixo, todas obrigatórias.
func consultaFTS(texto string) string {
	palavras := strings.FieldsFunc(texto, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	partes := make([]string, 0, len(palavras))
	for _, p := range palavras {
		partes = append(partes, `"`+p+`"*`)
	}
	return strings.Join(partes, " ")
}

func escaparLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
