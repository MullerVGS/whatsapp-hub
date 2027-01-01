package mensagens

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Leituras das tools de contato, atividade e citações (ticket 06).

// ChatsDoContato devolve os chats que envolvem o contato: o chat individual
// dele e os grupos onde ele escreveu, do mais recente ao mais antigo.
func (b *Banco) ChatsDoContato(ctx context.Context, jid string, lim, deslocamento int) ([]Chat, error) {
	return b.chats(ctx, `c.jid <> ? AND (c.jid = ? OR c.jid IN (SELECT DISTINCT chat_jid FROM messages WHERE sender = ?))`,
		ordemRecentes, Status, jid, jid, limite(lim, 20), max(deslocamento, 0))
}

// UltimaComContato devolve a mensagem mais recente do contato ou do chat
// individual com ele (ErrNaoEncontrado se não houver).
func (b *Banco) UltimaComContato(ctx context.Context, jid string) (Mensagem, error) {
	where := strings.Join(b.visiveis([]string{"m.chat_jid <> ?", "(m.chat_jid = ? OR m.sender = ?)"}), " AND ")
	l, err := b.mensagens(ctx, selecaoMensagem+`
		WHERE `+where+`
		ORDER BY m.timestamp DESC, m.pk DESC LIMIT 1`, Status, jid, jid)
	if err != nil {
		return Mensagem{}, err
	}
	if len(l) == 0 {
		return Mensagem{}, ErrNaoEncontrado
	}
	return l[0], nil
}

// ChatsDaMensagem devolve os chats que têm uma mensagem com esse ID, o da
// mensagem mais recente primeiro (o ID só é único dentro do chat).
func (b *Banco) ChatsDaMensagem(ctx context.Context, id string) ([]string, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT chat_jid FROM messages WHERE id = ? ORDER BY timestamp DESC, pk DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var l []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, err
		}
		l = append(l, jid)
	}
	return l, rows.Err()
}

// FiltroAtividade escolhe o período e as conversas de Atividade.
type FiltroAtividade struct {
	// Desde (inclusive) e Ate (exclusive).
	Desde, Ate time.Time
	// Tipo: "grupo", "individual" ou "" (os dois).
	Tipo string
	// Busca filtra por trecho do nome ou do JID do chat, sem diferenciar caixa e acento.
	Busca             string
	OcultarArquivadas bool
	// MaxPorChat é quantas das mensagens mais recentes de cada conversa vêm
	// junto (máximo 500); 0 = só as contagens.
	MaxPorChat int
}

// AtividadeChat é uma conversa com movimento no período.
type AtividadeChat struct {
	Chat Chat
	// Total e Pessoas (remetentes além de mim) contam o período inteiro.
	Total, Pessoas int
	// Mensagens são as MaxPorChat mais recentes do período, em ordem cronológica.
	Mensagens []Mensagem
}

// Atividade devolve as conversas com mensagens no período, das mais
// movimentadas às menos. status@broadcast fica de fora.
func (b *Banco) Atividade(ctx context.Context, f FiltroAtividade) ([]AtividadeChat, error) {
	where := b.visiveis([]string{"m.chat_jid <> ?"})
	args := []any{Status}
	if !f.Desde.IsZero() {
		where = append(where, "m.timestamp >= ?")
		args = append(args, f.Desde.Unix())
	}
	if !f.Ate.IsZero() {
		where = append(where, "m.timestamp < ?")
		args = append(args, f.Ate.Unix())
	}
	where = append(where, filtroTipo(f.Tipo, "c.jid")...)
	if f.OcultarArquivadas {
		where = append(where, "c.archived = 0")
	}
	if s := strings.TrimSpace(f.Busca); s != "" {
		where = append(where, "(sem_acento(COALESCE(c.name, '')) LIKE ? ESCAPE '\\' OR c.jid LIKE ? ESCAPE '\\')")
		p := "%" + escaparLike(semAcento(s)) + "%"
		args = append(args, p, p)
	}
	rows, err := b.q.QueryContext(ctx, `SELECT c.jid, COUNT(*), COUNT(DISTINCT CASE WHEN m.is_from_me = 0 THEN m.sender END)
		FROM messages m JOIN chats c ON c.jid = m.chat_jid
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY c.jid
		ORDER BY COUNT(*) DESC, MAX(m.timestamp) DESC, c.jid`, args...)
	if err != nil {
		return nil, err
	}
	var lista []AtividadeChat
	for rows.Next() {
		var a AtividadeChat
		if err := rows.Scan(&a.Chat.JID, &a.Total, &a.Pessoas); err != nil {
			rows.Close()
			return nil, err
		}
		lista = append(lista, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range lista {
		a := &lista[i]
		if a.Chat, err = b.Chat(ctx, a.Chat.JID); err != nil {
			return nil, err
		}
		if f.MaxPorChat > 0 {
			a.Mensagens, err = b.Mensagens(ctx, FiltroMensagens{
				ChatJID: a.Chat.JID, Desde: f.Desde, Ate: f.Ate, Limite: f.MaxPorChat,
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return lista, nil
}

// FiltroCitacoes escolhe o período e as conversas de Citacoes.
type FiltroCitacoes struct {
	// Desde (inclusive) e Ate (exclusive).
	Desde, Ate time.Time
	// Tipo: "grupo", "individual" ou "" (os dois).
	Tipo string
	// Limite padrão 100, máximo 500: as citações mais recentes que vêm inteiras.
	Limite int
}

// Citacoes é o resultado de Banco.Citacoes.
type Citacoes struct {
	// Total conta todas as mensagens do período com algum termo.
	Total int
	// PorTermo conta as mensagens de cada termo, na ordem dos termos pedidos.
	PorTermo []int
	// Mensagens são as Limite mais recentes, em ordem cronológica.
	Mensagens []Mensagem
}

// Citacoes acha as mensagens que citam algum dos termos no texto ou na
// transcrição do áudio, pelo índice
// FTS5: palavra inteira (sem prefixo), sem diferenciar acento e caixa; um
// termo de várias palavras vale como frase. O nome do arquivo de uma mídia
// não conta, só o texto. status@broadcast fica de fora. Sem nenhum termo
// com letra ou dígito, ErrBuscaVazia.
func (b *Banco) Citacoes(ctx context.Context, termos []string, f FiltroCitacoes) (Citacoes, error) {
	frases := make([]string, len(termos))
	alguma := false
	for i, t := range termos {
		frases[i] = fraseFTS(t)
		alguma = alguma || frases[i] != ""
	}
	if !alguma {
		return Citacoes{}, ErrBuscaVazia
	}
	if b.cifra != nil {
		return b.citacoesCifrado(ctx, termos, f)
	}
	where := b.visiveis([]string{"m.chat_jid <> ?"})
	args := []any{Status}
	if !f.Desde.IsZero() {
		where = append(where, "m.timestamp >= ?")
		args = append(args, f.Desde.Unix())
	}
	if !f.Ate.IsZero() {
		where = append(where, "m.timestamp < ?")
		args = append(args, f.Ate.Unix())
	}
	where = append(where, filtroTipo(f.Tipo, "m.chat_jid")...)

	type achado struct{ pk, em int64 }
	achados := map[int64]achado{}
	res := Citacoes{PorTermo: make([]int, len(termos))}
	for i, frase := range frases {
		if frase == "" {
			continue
		}
		rows, err := b.q.QueryContext(ctx, `SELECT m.pk, m.timestamp FROM messages m
			WHERE m.pk IN (`+achadosFTS+`) AND `+strings.Join(where, " AND "),
			append([]any{"content : " + frase, frase}, args...)...)
		if err != nil {
			return Citacoes{}, err
		}
		for rows.Next() {
			var a achado
			if err := rows.Scan(&a.pk, &a.em); err != nil {
				rows.Close()
				return Citacoes{}, err
			}
			achados[a.pk] = a
			res.PorTermo[i]++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Citacoes{}, err
		}
	}
	res.Total = len(achados)
	if res.Total == 0 {
		return res, nil
	}
	l := make([]achado, 0, len(achados))
	for _, a := range achados {
		l = append(l, a)
	}
	slices.SortFunc(l, func(x, y achado) int {
		return cmp.Or(cmp.Compare(y.em, x.em), cmp.Compare(y.pk, x.pk))
	})
	l = l[:min(len(l), limite(f.Limite, 100))]
	marcas := make([]string, len(l))
	pks := make([]any, len(l))
	for i, a := range l {
		marcas[i], pks[i] = "?", a.pk
	}
	var err error
	res.Mensagens, err = b.mensagens(ctx, selecaoMensagem+` WHERE m.pk IN (`+strings.Join(marcas, ",")+`)
		ORDER BY m.timestamp DESC, m.pk DESC`, pks...)
	return res, err
}

// fraseFTS transforma um termo numa frase FTS5 exata (sem prefixo): as
// palavras entre aspas, na ordem; "" se o termo não tem palavra.
func fraseFTS(termo string) string {
	palavras := strings.FieldsFunc(termo, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(palavras) == 0 {
		return ""
	}
	return `"` + strings.Join(palavras, " ") + `"`
}

func filtroTipo(tipo, coluna string) []string {
	switch tipo {
	case "grupo":
		return []string{coluna + " LIKE '%@g.us'"}
	case "individual":
		return []string{coluna + " NOT LIKE '%@g.us'"}
	}
	return nil
}

// Contar devolve quantas mensagens a conta tem no período [desde, ate),
// fora status@broadcast.
func (b *Banco) Contar(ctx context.Context, desde, ate time.Time) (int, error) {
	var n int
	err := b.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages
		WHERE chat_jid <> ? AND timestamp >= ? AND timestamp < ?`, Status, desde.Unix(), ate.Unix()).Scan(&n)
	return n, err
}

// MaisAntiga devolve o horário da mensagem mais antiga guardada, fora
// status@broadcast (zero se não há nenhuma).
func (b *Banco) MaisAntiga(ctx context.Context) (time.Time, error) {
	var ts sql.NullInt64
	err := b.q.QueryRowContext(ctx, `SELECT MIN(timestamp) FROM messages WHERE chat_jid <> ?`, Status).Scan(&ts)
	if err != nil {
		return time.Time{}, err
	}
	return deUnix(ts), nil
}
