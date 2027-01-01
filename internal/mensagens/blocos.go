package mensagens

// Busca em conta cifrada. Um índice como o FTS5 no disco mostraria as palavras
// das mensagens; no lugar dele, o texto já normalizado fica em blocos cifrados
// (tabela blocos) que a chamada abre e varre na memória. busca diz em que bloco
// cada mensagem está; 0 = em nenhum, ainda se lê a linha. Mensagem nova ou
// editada começa fora, e a que foi apagada ou editada deixa o bloco antigo sujo.
// Compactar, que precisa da chave, põe as de fora em blocos e refaz os sujos.
// O resultado tem de ser o mesmo do FTS5 com unicode61 e remove_diacritics 2, com
// uma exceção: a tabela Unicode do FTS5 é antiga e toma emoji novo por letra, e
// lá uma palavra colada nele não é achada. Aqui é.

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
)

const (
	mensagensPorBloco = 512
	// Uma busca que encontra isto fora dos blocos, ou estes blocos sujos,
	// compacta antes de responder. Os tetos limitam o que uma chamada paga.
	foraParaCompactar  = 1000
	sujosParaCompactar = 16
	maxForaPorVez      = 20_000
	maxSujosPorVez     = 64
)

// --- normalização igual à do unicode61 ---

func ehDeToken(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r) || unicode.Is(unicode.Mn, r)
}

func palavras(s string) []string {
	return strings.FieldsFunc(semAcento(s), func(r rune) bool { return !ehDeToken(r) })
}

// palavrasDaBusca separa o termo como consultaFTS e fraseFTS (só letras e
// dígitos) antes de normalizar.
func palavrasDaBusca(s string) (l []string) {
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		l = append(l, palavras(p)...)
	}
	return l
}

// comEspacos junta as palavras com espaço também nas pontas: uma palavra
// inteira vira " x " e um prefixo, " x".
func comEspacos(ps []string) string { return " " + strings.Join(ps, " ") + " " }

// --- varredura ---

type candidato struct {
	pk, em, bloco int64
	termos        uint64
	tipo          tipoChat
	// certo: veio de um bloco limpo. Apagar ou editar suja o bloco, então a
	// mensagem está lá e é essa.
	certo bool
}

// tipoChat vai em cada entrada para filtrar sem consultar messages. Não muda
// com a mensagem gravada: a reconciliação de LID troca uma conversa individual
// por outra individual.
type tipoChat byte

const (
	chatIndividual tipoChat = iota
	chatGrupo
	chatStatus
)

func tipoDoChat(jid string) tipoChat {
	switch {
	case jid == Status:
		return chatStatus
	case EhGrupo(jid):
		return chatGrupo
	}
	return chatIndividual
}

// casar diz que termos (um bit cada) aparecem; recebe texto e nome do arquivo
// normalizados. Pode rodar em várias goroutines.
type casar func(texto, arquivo string) uint64

func emParalelo(n int, f func(i int)) {
	partes := min(4, runtime.GOMAXPROCS(0), max(n, 1))
	var wg sync.WaitGroup
	for p := range partes {
		wg.Go(func() {
			for i := p; i < n; i += partes {
				f(i)
			}
		})
	}
	wg.Wait()
}

// candidatos junta o que casa nos blocos, nas linhas fora deles e nas
// transcrições, da mensagem mais nova à mais velha. Quem está num bloco ainda
// precisa de conferir.
func (b *Banco) candidatos(ctx context.Context, desde, ate time.Time, casa casar) ([]candidato, error) {
	if b.leitor == nil {
		return nil, ErrTrancado
	}
	if err := b.compactarSePreciso(ctx); err != nil {
		return nil, err
	}
	de, a := int64(-1<<62), int64(1<<62)
	if !desde.IsZero() {
		de = desde.Unix()
	}
	if !ate.IsZero() {
		a = ate.Unix()
	}
	// CROSS JOIN fixa a ordem nas consultas daqui: sem ele o SQLite pode partir
	// de um índice de messages e percorrer a conta inteira.
	soltas, err := b.linhasSoltas(ctx, `SELECT m.pk, m.timestamp, m.id, m.caixa_texto, m.caixa_midia, NULL, m.chat_jid
		FROM busca x CROSS JOIN messages m ON m.pk = x.pk WHERE x.bloco = 0 AND m.timestamp >= ? AND m.timestamp < ?`, de, a)
	if err != nil {
		return nil, err
	}
	transcritas, err := b.linhasSoltas(ctx, `SELECT m.pk, m.timestamp, m.id, NULL, NULL, t.caixa, m.chat_jid
		FROM transcricoes t CROSS JOIN messages m ON m.pk = t.message_pk
		WHERE t.caixa IS NOT NULL AND m.timestamp >= ? AND m.timestamp < ?`, de, a)
	if err != nil {
		return nil, err
	}
	var res []candidato
	for _, l := range append(soltas, transcritas...) {
		if t := casa(comEspacos(palavras(l.texto)), comEspacos(palavras(l.arquivo))); t != 0 {
			res = append(res, candidato{pk: l.pk, em: l.em, bloco: -1, termos: t, tipo: l.tipo, certo: true})
		}
	}

	rows, err := b.q.QueryContext(ctx, `SELECT id, sujo, caixa FROM blocos WHERE ate >= ? AND de < ?`, de, a)
	if err != nil {
		return nil, err
	}
	type bloco struct {
		id     int64
		sujo   bool
		caixa  []byte
		epoca  cofre.Epoca
		casou  []candidato
		quebra error
	}
	var bs []bloco
	for rows.Next() {
		var x bloco
		if err := rows.Scan(&x.id, &x.sujo, &x.caixa); err != nil {
			rows.Close()
			return nil, err
		}
		bs = append(bs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range bs {
		id, _ := cofre.EpocaDaCaixa(bs[i].caixa)
		if bs[i].epoca, err = b.leitor.epoca(ctx, b.q, id); err != nil {
			return nil, err
		}
	}
	emParalelo(len(bs), func(i int) {
		x := &bs[i]
		claro, err := x.epoca.Abrir(rotuloBloco, x.caixa)
		if err != nil {
			x.quebra = err
			return
		}
		x.caixa = nil
		x.quebra = lerBloco(claro, func(e entrada) {
			if e.em < de || e.em >= a {
				return
			}
			if t := casa(e.texto, e.arquivo); t != 0 {
				x.casou = append(x.casou, candidato{pk: e.pk, em: e.em, bloco: x.id, termos: t, tipo: e.tipo, certo: !x.sujo})
			}
		})
	})
	for i := range bs {
		if bs[i].quebra != nil {
			return nil, bs[i].quebra
		}
		res = append(res, bs[i].casou...)
	}
	slices.SortFunc(res, func(x, y candidato) int { return cmp.Or(cmp.Compare(y.em, x.em), cmp.Compare(y.pk, x.pk)) })
	return res, nil
}

type linhaSolta struct {
	pk, em         int64
	texto, arquivo string
	tipo           tipoChat
}

func (b *Banco) linhasSoltas(ctx context.Context, q string, args ...any) ([]linhaSolta, error) {
	rows, err := b.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type crua struct {
		linhaSolta
		id, chat string
		c        caixas
	}
	var cruas []crua
	for rows.Next() {
		var l crua
		if err := rows.Scan(&l.pk, &l.em, &l.id, &l.c.texto, &l.c.midia, &l.c.transcricao, &l.chat); err != nil {
			return nil, err
		}
		cruas = append(cruas, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := make([]linhaSolta, len(cruas))
	for i, l := range cruas {
		var md Midia
		var transcrito string
		if err := b.abrirLinha(ctx, l.id, l.c, &l.texto, &md, &transcrito); err != nil {
			return nil, err
		}
		out[i] = linhaSolta{pk: l.pk, em: l.em, texto: l.texto + transcrito, arquivo: md.Arquivo, tipo: tipoDoChat(l.chat)}
	}
	return out, nil
}

// conferir tira os candidatos fora do filtro (where), apagados ou que já não
// estão no bloco em que casaram, e junta os repetidos (texto e transcrição).
// where vazio dispensa a consulta para os que são certos.
func (b *Banco) conferir(ctx context.Context, cs []candidato, where string, args []any) ([]candidato, error) {
	var pks []int64
	for _, c := range cs {
		if where != "" || !c.certo {
			pks = append(pks, c.pk)
		}
	}
	bloco, err := b.blocosDe(ctx, pks, where, args)
	if err != nil {
		return nil, err
	}
	var ok []candidato
	for _, c := range cs {
		if where != "" || !c.certo {
			if n, existe := bloco[c.pk]; !existe || c.bloco >= 0 && c.bloco != n {
				continue
			}
		}
		if k := len(ok); k > 0 && ok[k-1].pk == c.pk {
			ok[k-1].termos |= c.termos
			continue
		}
		ok = append(ok, c)
	}
	return ok, nil
}

// blocosDe diz em que bloco está cada mensagem que existe e passa em where.
func (b *Banco) blocosDe(ctx context.Context, pks []int64, where string, args []any) (map[int64]int64, error) {
	if len(pks) == 0 {
		return nil, nil
	}
	if where == "" {
		where = "1=1"
	}
	slices.Sort(pks)
	lista, err := json.Marshal(slices.Compact(pks))
	if err != nil {
		return nil, err
	}
	rows, err := b.q.QueryContext(ctx, `SELECT m.pk, COALESCE(x.bloco, 0) FROM json_each(?) j
		CROSS JOIN messages m ON m.pk = j.value LEFT JOIN busca x ON x.pk = m.pk WHERE `+where, append([]any{string(lista)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bloco := make(map[int64]int64, len(pks))
	for rows.Next() {
		var pk, n int64
		if err := rows.Scan(&pk, &n); err != nil {
			return nil, err
		}
		bloco[pk] = n
	}
	return bloco, rows.Err()
}

// filtroDosBlocos é vazio se não há o que esconder: as entradas bastam, e
// conferir pula a consulta.
func (b *Banco) filtroDosBlocos(ctx context.Context) (string, error) {
	if !b.paraAgentes {
		return "", nil
	}
	l, err := b.Bloqueadas(ctx)
	if err != nil || len(l) == 0 {
		return "", err
	}
	return semBloqueadas, nil
}

func (b *Banco) buscarCifrado(ctx context.Context, texto, where string, args []any, f FiltroMensagens) ([]Mensagem, error) {
	qs := palavrasDaBusca(texto)
	for i := range qs {
		qs[i] = " " + qs[i]
	}
	cs, err := b.candidatos(ctx, f.Desde, f.Ate, func(t, a string) uint64 {
		for _, q := range qs {
			if !strings.Contains(t, q) && !strings.Contains(a, q) {
				return 0
			}
		}
		return 1
	})
	if err != nil {
		return nil, err
	}
	if f.ChatJID == "" && f.Remetente == "" {
		// Só período e status, que as entradas já dizem.
		if where, err = b.filtroDosBlocos(ctx); err != nil {
			return nil, err
		}
		args = nil
		if !f.IncluirStatus {
			cs = slices.DeleteFunc(cs, func(c candidato) bool { return c.tipo == chatStatus })
		}
	}
	lim, pular := limite(f.Limite, 20), max(f.Deslocamento, 0)
	var ok []candidato
	for passo := 256; len(cs) > 0 && len(ok) < lim+pular; passo *= 4 {
		n := min(passo, len(cs))
		// A mesma mensagem por texto e por transcrição fica no mesmo passo.
		for n < len(cs) && cs[n].pk == cs[n-1].pk {
			n++
		}
		bons, err := b.conferir(ctx, cs[:n], where, args)
		if err != nil {
			return nil, err
		}
		ok, cs = append(ok, bons...), cs[n:]
	}
	return b.porPK(ctx, ok[min(pular, len(ok)):min(pular+lim, len(ok))])
}

func (b *Banco) citacoesCifrado(ctx context.Context, termos []string, f FiltroCitacoes) (Citacoes, error) {
	res := Citacoes{PorTermo: make([]int, len(termos))}
	total := map[int64]candidato{}
	where, err := b.filtroDosBlocos(ctx)
	if err != nil {
		return res, err
	}
	// Os termos vão numa máscara de 64 bits.
	for ini := 0; ini < len(termos); ini += 64 {
		grupo := termos[ini:min(ini+64, len(termos))]
		frases := make([]string, len(grupo))
		for i, t := range grupo {
			if p := palavrasDaBusca(t); len(p) > 0 {
				frases[i] = comEspacos(p)
			}
		}
		cs, err := b.candidatos(ctx, f.Desde, f.Ate, func(t, _ string) (achou uint64) {
			for i, fr := range frases {
				if fr != "" && strings.Contains(t, fr) {
					achou |= 1 << i
				}
			}
			return achou
		})
		if err != nil {
			return Citacoes{}, err
		}
		cs = slices.DeleteFunc(cs, func(c candidato) bool {
			return c.tipo == chatStatus || f.Tipo == "grupo" && c.tipo != chatGrupo || f.Tipo == "individual" && c.tipo == chatGrupo
		})
		if cs, err = b.conferir(ctx, cs, where, nil); err != nil {
			return Citacoes{}, err
		}
		for _, c := range cs {
			total[c.pk] = c
			for i := range frases {
				if c.termos&(1<<i) != 0 {
					res.PorTermo[ini+i]++
				}
			}
		}
	}
	res.Total = len(total)
	if res.Total == 0 {
		return res, nil
	}
	l := make([]candidato, 0, len(total))
	for _, c := range total {
		l = append(l, c)
	}
	slices.SortFunc(l, func(x, y candidato) int { return cmp.Or(cmp.Compare(y.em, x.em), cmp.Compare(y.pk, x.pk)) })
	res.Mensagens, err = b.porPK(ctx, l[:min(len(l), limite(f.Limite, 100))])
	return res, err
}

func (b *Banco) porPK(ctx context.Context, l []candidato) ([]Mensagem, error) {
	if len(l) == 0 {
		return nil, nil
	}
	marcas, pks := make([]string, len(l)), make([]any, len(l))
	for i, c := range l {
		marcas[i], pks[i] = "?", c.pk
	}
	return b.mensagens(ctx, selecaoMensagem+` WHERE m.pk IN (`+strings.Join(marcas, ",")+`)
		ORDER BY m.timestamp DESC, m.pk DESC`, pks...)
}

// --- blocos ---

type entrada struct {
	pk, em         int64
	tipo           tipoChat
	texto, arquivo string
}

func escreverEntrada(b []byte, e entrada) []byte {
	b = append(binary.AppendVarint(binary.AppendVarint(b, e.pk), e.em), byte(e.tipo))
	for _, s := range []string{e.texto, e.arquivo} {
		b = append(binary.AppendUvarint(b, uint64(len(s))), s...)
	}
	return b
}

func lerBloco(b []byte, f func(entrada)) error {
	// Uma string só para o bloco inteiro: os textos são fatias dela.
	s := string(b)
	p := 0
	numero := func() (int64, bool) {
		v, n := binary.Varint(b[p:])
		p += max(n, 0)
		return v, n > 0
	}
	trecho := func() (string, bool) {
		v, n := binary.Uvarint(b[p:])
		if n <= 0 || uint64(len(b)-p-n) < v {
			return "", false
		}
		ini := p + n
		p = ini + int(v)
		return s[ini:p], true
	}
	for p < len(b) {
		var e entrada
		var ok [4]bool
		e.pk, ok[0] = numero()
		e.em, ok[1] = numero()
		if p >= len(b) {
			return cofre.ErrNaoAbre
		}
		e.tipo = tipoChat(b[p])
		p++
		e.texto, ok[2] = trecho()
		e.arquivo, ok[3] = trecho()
		if ok != [4]bool{true, true, true, true} {
			return cofre.ErrNaoAbre
		}
		f(e)
	}
	return nil
}

func (b *Banco) compactarSePreciso(ctx context.Context) error {
	var fora, sujos int
	if err := b.q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM busca WHERE bloco = 0),
		(SELECT COUNT(*) FROM blocos WHERE sujo = 1)`).Scan(&fora, &sujos); err != nil {
		return err
	}
	if fora < foraParaCompactar && sujos < sujosParaCompactar {
		return nil
	}
	_, err := b.Compactar(ctx)
	return err
}

// Compactar põe em blocos as mensagens que estão fora deles e refaz os blocos
// sujos, sem o que foi apagado ou editado. Precisa da chave (ComChave). Devolve
// se ainda ficou trabalho.
func (b *Banco) Compactar(ctx context.Context) (falta bool, err error) {
	if b.cifra == nil {
		return false, nil
	}
	if b.leitor == nil {
		return false, ErrTrancado
	}
	err = b.EmTransacao(ctx, func(tx *Banco) error {
		var es []entrada
		sujos, err := tx.blocosSujos(ctx)
		if err != nil {
			return err
		}
		for _, id := range sujos {
			vivas, err := tx.vivasDoBloco(ctx, id)
			if err != nil {
				return err
			}
			es = append(es, vivas...)
			if _, err := tx.q.ExecContext(ctx, `DELETE FROM blocos WHERE id = ?`, id); err != nil {
				return err
			}
		}
		soltas, err := tx.linhasSoltas(ctx, `SELECT m.pk, m.timestamp, m.id, m.caixa_texto, m.caixa_midia, NULL, m.chat_jid
			FROM busca x CROSS JOIN messages m ON m.pk = x.pk WHERE x.bloco = 0 ORDER BY x.pk LIMIT ?`, maxForaPorVez)
		if err != nil {
			return err
		}
		for _, l := range soltas {
			es = append(es, entrada{l.pk, l.em, l.tipo, comEspacos(palavras(l.texto)), comEspacos(palavras(l.arquivo))})
		}
		falta = len(soltas) == maxForaPorVez || len(sujos) == maxSujosPorVez
		// Por horário: uma busca por período abre só os blocos dele.
		slices.SortFunc(es, func(x, y entrada) int { return cmp.Or(cmp.Compare(x.em, y.em), cmp.Compare(x.pk, y.pk)) })
		for grupo := range slices.Chunk(es, mensagensPorBloco) {
			if err := tx.gravarBloco(ctx, grupo); err != nil {
				return err
			}
		}
		return nil
	})
	return falta, err
}

func (b *Banco) blocosSujos(ctx context.Context) ([]int64, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT id FROM blocos WHERE sujo = 1 ORDER BY id LIMIT ?`, maxSujosPorVez)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var l []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		l = append(l, id)
	}
	return l, rows.Err()
}

func (b *Banco) vivasDoBloco(ctx context.Context, id int64) ([]entrada, error) {
	var caixa []byte
	if err := b.q.QueryRowContext(ctx, `SELECT caixa FROM blocos WHERE id = ?`, id).Scan(&caixa); err != nil {
		return nil, err
	}
	claro, err := b.leitor.abrir(ctx, b.q, rotuloBloco, caixa)
	if err != nil {
		return nil, err
	}
	rows, err := b.q.QueryContext(ctx, `SELECT pk FROM busca WHERE bloco = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	viva := map[int64]bool{}
	for rows.Next() {
		var pk int64
		if err := rows.Scan(&pk); err != nil {
			return nil, err
		}
		viva[pk] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var es []entrada
	err = lerBloco(claro, func(e entrada) {
		if viva[e.pk] {
			es = append(es, e)
		}
	})
	return es, err
}

func (b *Banco) gravarBloco(ctx context.Context, es []entrada) error {
	var claro []byte
	for _, e := range es {
		claro = escreverEntrada(claro, e)
	}
	caixa, err := b.fechar(ctx, rotuloBloco, claro)
	if err != nil {
		return err
	}
	r, err := b.q.ExecContext(ctx, `INSERT INTO blocos (de, ate, caixa) VALUES (?, ?, ?)`, es[0].em, es[len(es)-1].em, caixa)
	if err != nil {
		return err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return err
	}
	pks := make([]int64, len(es))
	for i, e := range es {
		pks[i] = e.pk
	}
	lista, err := json.Marshal(pks)
	if err != nil {
		return err
	}
	_, err = b.q.ExecContext(ctx, `UPDATE busca SET bloco = ? WHERE pk IN (SELECT value FROM json_each(?))`, id, string(lista))
	return err
}

// semAcento põe o texto em minúsculas e sem acentos.
func semAcento(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			s = strings.Map(func(r rune) rune {
				if unicode.Is(unicode.Mn, r) {
					return -1
				}
				return r
			}, norm.NFD.String(s))
			break
		}
	}
	return strings.ToLower(s)
}
