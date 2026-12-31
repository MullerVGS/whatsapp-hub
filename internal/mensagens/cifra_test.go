package mensagens

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
)

var agoraTeste = time.Unix(1_798_650_000, 0)

func bancoCifrado(t *testing.T, pasta string) (*Banco, cofre.Par) {
	t.Helper()
	par, err := cofre.Novo()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Abrir(pasta)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Cifrar(t.Context(), "c1", par.Publica); err != nil {
		t.Fatal(err)
	}
	return b, par
}

// vocabulario tem o que complica a normalização: acento composto e solto,
// caixa, emoji, outros alfabetos, sinais que o FTS5 separa e os que não separa.
func vocabulario(r *rand.Rand) []string {
	v := []string{"de", "que", "não", "NÃO", "nao", "reunião", "Reuniao", "café", "cafe\u0301", "João", "AÇÃO", "ação", "boleto", "Boletos",
		"nº", "1º", "2ª", "m²", "½", "R$", "1.234,56", "e-mail", "d'água", "a_b", "👍", "❤️", "👨‍👩‍👧", "Привет", "ёлка", "日本", "straße", "ñandú", "ﬁm", "Ø", "ok", "OK"}
	silabas := strings.Fields("ca sa ção pa lo ma né ré te ti do da vó mu quê xi ní zes lha nho bra tro gua pên sí")
	for len(v) < 400 {
		w := ""
		for range 2 + r.IntN(2) {
			w += silabas[r.IntN(len(silabas))]
		}
		v = append(v, w)
	}
	return v
}

type parDeBancos struct {
	aberto, cifrado *Banco
	chave           cofre.Par
	r               *rand.Rand
	voc             []string
	ids             []string
	n               int
}

var chatsTeste = []string{"120363000000000001@g.us", "5527900000001@s.whatsapp.net", "5527900000002@s.whatsapp.net", Status}

func (p *parDeBancos) frase() string {
	var ps []string
	for range 1 + p.r.IntN(12) {
		ps = append(ps, p.voc[min(p.r.IntN(len(p.voc)), p.r.IntN(len(p.voc)))])
	}
	return strings.Join(ps, []string{" ", ", ", "\n", " - "}[p.r.IntN(4)])
}

func (p *parDeBancos) nosDois(t *testing.T, f func(b *Banco) error) {
	t.Helper()
	for _, b := range []*Banco{p.aberto, p.cifrado} {
		if err := b.EmTransacao(t.Context(), f); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *parDeBancos) gravar(t *testing.T, quantas int) {
	t.Helper()
	var ms []Mensagem
	for range quantas {
		p.n++
		m := Mensagem{ID: fmt.Sprintf("M%d", p.n), ChatJID: chatsTeste[p.r.IntN(len(chatsTeste))], Remetente: chatsTeste[1+p.r.IntN(2)],
			Em: agoraTeste.Add(-time.Duration(p.r.IntN(200*86400)) * time.Second), DeMim: p.r.IntN(3) == 0}
		if p.r.IntN(4) > 0 {
			m.Texto = p.frase()
		}
		if m.Texto == "" || p.r.IntN(6) == 0 {
			m.Midia = &Midia{Tipo: "document", Mimetype: "a/b", URL: "https://x/" + m.ID, DirectPath: "/v/" + m.ID, MediaKey: []byte("chave" + m.ID),
				FileSHA256: []byte("h1"), FileEncSHA256: []byte("h2"), Tamanho: 7}
			if p.r.IntN(2) == 0 {
				m.Midia.Arquivo = strings.ReplaceAll(p.frase(), "\n", " ") + ".pdf"
			}
		}
		ms = append(ms, m)
		p.ids = append(p.ids, m.ChatJID+"|"+m.ID)
	}
	p.nosDois(t, func(b *Banco) error {
		for _, m := range ms {
			if err := errors.Join(b.GravarChat(t.Context(), m.ChatJID, "", m.Em), b.GravarMensagem(t.Context(), m)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *parDeBancos) mexer(t *testing.T, quantas int) {
	t.Helper()
	for range quantas {
		i := p.r.IntN(len(p.ids))
		chat, id, _ := strings.Cut(p.ids[i], "|")
		novo := ""
		switch p.r.IntN(3) {
		case 0:
			p.nosDois(t, func(b *Banco) error { return b.ApagarMensagem(t.Context(), chat, id) })
			p.ids = append(p.ids[:i], p.ids[i+1:]...)
		case 1:
			novo = p.frase()
			p.nosDois(t, func(b *Banco) error { return b.AtualizarTexto(t.Context(), chat, id, novo) })
		case 2: // reentrega do WhatsApp com outro conteúdo
			m := Mensagem{ID: id, ChatJID: chat, Remetente: chatsTeste[1], Em: agoraTeste.Add(-time.Hour), Texto: p.frase()}
			p.nosDois(t, func(b *Banco) error { return b.GravarMensagem(t.Context(), m) })
		}
	}
}

func (p *parDeBancos) comparar(t *testing.T, vezes int) (comResultado int) {
	t.Helper()
	ctx := t.Context()
	termo := func() string {
		w := p.voc[p.r.IntN(len(p.voc))]
		if p.r.IntN(2) == 0 {
			w = p.voc[p.r.IntN(40)]
		}
		switch p.r.IntN(6) {
		case 0:
			w = strings.ToUpper(w)
		case 1:
			rs := []rune(w)
			w = string(rs[:1+p.r.IntN(len(rs))])
		case 2:
			w += " " + p.voc[p.r.IntN(40)]
		}
		return w
	}
	for i := range vezes {
		c := p.cifrado.ComChave(p.chave.Privada)
		f := FiltroMensagens{Limite: 1 + p.r.IntN(60), Deslocamento: p.r.IntN(3) * 5, IncluirStatus: p.r.IntN(2) == 0}
		if p.r.IntN(3) == 0 {
			f.ChatJID = chatsTeste[p.r.IntN(len(chatsTeste))]
		}
		if p.r.IntN(3) == 0 {
			f.Desde = agoraTeste.Add(-time.Duration(p.r.IntN(200*24)) * time.Hour)
			f.Ate = f.Desde.Add(time.Duration(p.r.IntN(90*24)) * time.Hour)
		}
		var x, y any
		var ex, ey error
		var pedido any
		switch i % 4 {
		case 0, 1:
			w := termo()
			pedido = w
			var l, m []Mensagem
			l, ex = p.aberto.Buscar(ctx, w, f)
			m, ey = c.Buscar(ctx, w, f)
			x, y = l, m
			if len(l) > 0 {
				comResultado++
			}
		case 2:
			ts := []string{termo(), termo(), termo()}[:1+p.r.IntN(3)]
			pedido = ts
			g := FiltroCitacoes{Desde: f.Desde, Ate: f.Ate, Limite: f.Limite, Tipo: []string{"", "grupo", "individual"}[p.r.IntN(3)]}
			var u, v Citacoes
			u, ex = p.aberto.Citacoes(ctx, ts, g)
			v, ey = c.Citacoes(ctx, ts, g)
			x, y = u, v
			if u.Total > 0 {
				comResultado++
			}
		case 3:
			x, ex = p.aberto.Mensagens(ctx, f)
			y, ey = c.Mensagens(ctx, f)
		}
		if fmt.Sprint(ex) != fmt.Sprint(ey) || !reflect.DeepEqual(x, y) {
			t.Fatalf("resultado diferente para %q %+v\nerros: %v / %v\naberto:  %+v\ncifrado: %+v", pedido, f, ex, ey, x, y)
		}
	}
	return
}

func TestCifradoRespondeIgualAoAberto(t *testing.T) {
	semente := uint64(time.Now().UnixNano())
	t.Logf("semente %d", semente)
	r := rand.New(rand.NewPCG(semente, 1))
	p := &parDeBancos{r: r, voc: vocabulario(r)}
	var err error
	if p.aberto, err = Abrir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer p.aberto.Fechar()
	pasta := t.TempDir()
	p.cifrado, p.chave = bancoCifrado(t, pasta)
	defer func() { p.cifrado.Fechar() }()

	achou := 0
	for rodada := range 5 {
		p.gravar(t, 700)
		p.mexer(t, 120)
		achou += p.comparar(t, 150)
		if rodada%2 == 0 {
			for falta := true; falta; {
				if falta, err = p.cifrado.ComChave(p.chave.Privada).Compactar(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			var fora, sujos, blocos int
			p.cifrado.db.QueryRow(`SELECT (SELECT COUNT(*) FROM busca WHERE bloco = 0), (SELECT COUNT(*) FROM blocos WHERE sujo = 1), (SELECT COUNT(*) FROM blocos)`).Scan(&fora, &sujos, &blocos)
			if fora != 0 || sujos != 0 || blocos == 0 {
				t.Fatalf("depois de compactar: %d fora, %d sujos, %d blocos", fora, sujos, blocos)
			}
		}
		if rodada == 2 { // reinício: épocas novas, as antigas seguem abrindo
			if err := p.cifrado.Fechar(); err != nil {
				t.Fatal(err)
			}
			if p.cifrado, err = Abrir(pasta); err != nil || !p.cifrado.Cifrado() {
				t.Fatal("reabriu sem a cifra", err)
			}
		}
	}
	p.mexer(t, 200)
	achou += p.comparar(t, 200)
	if achou < 200 {
		t.Fatalf("só %d buscas acharam algo: o teste não compara nada", achou)
	}
}

// legivel procura os trechos em todos os arquivos da pasta, WAL incluído.
func legivel(t *testing.T, pasta string, trechos ...string) (achados []string) {
	t.Helper()
	err := filepath.WalkDir(pasta, func(c string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(c)
		if err != nil {
			return err
		}
		for _, x := range trechos {
			if bytes.Contains(bytes.ToLower(b), bytes.ToLower([]byte(x))) || strings.Contains(strings.ToLower(c), strings.ToLower(x)) {
				achados = append(achados, x+" em "+filepath.Base(c))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestNadaLegivelNoDisco(t *testing.T) {
	ctx := t.Context()
	segredos := []string{"abacaxizal", "orçamentário", "orcamentario", "planilhaconfidencial", "urlsecreta", "caminhosecreto", "chavedamidia", "hashdamidia", "falasecreta", "textoeditado", "textoapagado"}
	encher := func(b *Banco) {
		t.Helper()
		chat := chatsTeste[1]
		md := &Midia{Tipo: "audio", Arquivo: "planilhaconfidencial.ogg", URL: "https://x/urlsecreta", DirectPath: "/caminhosecreto", MediaKey: []byte("chavedamidia"), FileSHA256: []byte("hashdamidia"), FileEncSHA256: []byte("hashdamidia")}
		err := errors.Join(b.GravarChat(ctx, chat, "Bruno", agoraTeste),
			b.GravarMensagem(ctx, Mensagem{ID: "1", ChatJID: chat, Em: agoraTeste, Texto: "abacaxizal orçamentário"}),
			b.GravarMensagem(ctx, Mensagem{ID: "2", ChatJID: chat, Em: agoraTeste, Midia: md}),
			b.GravarMensagem(ctx, Mensagem{ID: "3", ChatJID: chat, Em: agoraTeste, Texto: "antes"}),
			b.AtualizarTexto(ctx, chat, "3", "textoeditado"),
			b.GravarMensagem(ctx, Mensagem{ID: "4", ChatJID: chat, Em: agoraTeste, Texto: "textoapagado"}),
			b.ApagarMensagem(ctx, chat, "4"),
			b.EnfileirarTranscricao(ctx, chat, "2"))
		it, err2 := b.ProximaTranscricao(ctx, time.Now())
		if err := errors.Join(err, err2, b.ConcluirTranscricao(ctx, it.PK, "falasecreta", "m", 3)); err != nil {
			t.Fatal(err)
		}
	}
	aberta := t.TempDir()
	a, err := Abrir(aberta)
	if err != nil {
		t.Fatal(err)
	}
	encher(a)
	if n := legivel(t, aberta, segredos...); len(n) < len(segredos)-1 {
		t.Fatalf("o teste não enxerga o que está aberto: %v", n)
	}
	a.Fechar()

	pasta := t.TempDir()
	b, par := bancoCifrado(t, pasta)
	encher(b)
	c := b.ComChave(par.Privada)
	if _, err := c.Compactar(ctx); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Buscar(ctx, "falasecreta", FiltroMensagens{}); err != nil || len(r) != 1 || r[0].Midia.Arquivo != "planilhaconfidencial.ogg" || string(r[0].Midia.MediaKey) != "chavedamidia" {
		t.Fatalf("a chave não abriu: %+v %v", r, err)
	}
	if n := legivel(t, pasta, segredos...); len(n) > 0 {
		t.Fatalf("legível: %v", n)
	}
	b.Fechar()
	if n := legivel(t, pasta, segredos...); len(n) > 0 {
		t.Fatalf("legível depois de fechar: %v", n)
	}
}

func TestSemAChaveSoSaiOEnvelope(t *testing.T) {
	ctx := t.Context()
	b, par := bancoCifrado(t, t.TempDir())
	defer b.Fechar()
	chat := chatsTeste[1]
	if err := errors.Join(b.GravarChat(ctx, chat, "Bruno", agoraTeste),
		b.GravarMensagem(ctx, Mensagem{ID: "1", ChatJID: chat, Remetente: chat, Em: agoraTeste, Texto: "segredo", Midia: &Midia{Tipo: "image", Arquivo: "foto.jpg"}})); err != nil {
		t.Fatal(err)
	}
	outra, _ := cofre.Novo()
	for nome, x := range map[string]*Banco{"sem chave": b, "chave de outra conta": b.ComChave(outra.Privada)} {
		if _, err := x.Mensagem(ctx, chat, "1"); !errors.Is(err, ErrTrancado) {
			t.Errorf("%s: Mensagem: %v", nome, err)
		}
		if _, err := x.Mensagens(ctx, FiltroMensagens{}); !errors.Is(err, ErrTrancado) {
			t.Errorf("%s: Mensagens: %v", nome, err)
		}
		if _, err := x.Buscar(ctx, "segredo", FiltroMensagens{}); !errors.Is(err, ErrTrancado) {
			t.Errorf("%s: Buscar: %v", nome, err)
		}
		if _, err := x.Citacoes(ctx, []string{"segredo"}, FiltroCitacoes{}); !errors.Is(err, ErrTrancado) {
			t.Errorf("%s: Citacoes: %v", nome, err)
		}
	}
	if _, err := b.Compactar(ctx); !errors.Is(err, ErrTrancado) {
		t.Errorf("Compactar: %v", err)
	}
	if l, err := b.ListarChats(ctx, FiltroChats{}); err != nil || len(l) != 1 || l[0].Nome != "Bruno" || l[0].Previa != "" {
		t.Errorf("chats sem chave: %+v %v", l, err)
	}
	e, err := b.Envelope(ctx, chat, "1")
	if err != nil || e.Texto != "" || e.Midia.Arquivo != "" || e.Midia.Tipo != "image" || e.RemetenteNome != "Bruno" {
		t.Errorf("envelope: %+v %v", e, err)
	}
	if k := b.Chave(); k.Privada != nil || !bytes.Equal(k.Publica, par.Publica) {
		t.Errorf("chave: %+v", k)
	}
}

// Quatro conexões e muitas chamadas: abrir a época não pode pedir uma segunda
// conexão enquanto segura a primeira.
func TestLeiturasSimultaneasNaoTravam(t *testing.T) {
	b, par := bancoCifrado(t, t.TempDir())
	defer b.Fechar()
	chat := chatsTeste[1]
	ctx, parar := context.WithTimeout(t.Context(), 30*time.Second)
	defer parar()
	if err := b.EmTransacao(ctx, func(tx *Banco) error {
		err := tx.GravarChat(ctx, chat, "Bruno", agoraTeste)
		for i := range 1500 {
			err = errors.Join(err, tx.GravarMensagem(ctx, Mensagem{ID: fmt.Sprint(i), ChatJID: chat, Em: agoraTeste.Add(time.Duration(i) * time.Second), Texto: fmt.Sprintf("texto %d boleto", i)}))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 24 {
		wg.Go(func() {
			for i := range 6 {
				c := b.ComChave(par.Privada)
				l, err := c.Buscar(ctx, "boleto", FiltroMensagens{Limite: 30})
				if err != nil || len(l) != 30 {
					t.Errorf("busca: %d %v", len(l), err)
					return
				}
				if _, err := c.ListarChats(ctx, FiltroChats{}); err != nil {
					t.Error(err)
				}
				if err := b.GravarMensagem(ctx, Mensagem{ID: fmt.Sprintf("g%d-%d", g, i), ChatJID: chat, Em: agoraTeste, Texto: "nova"}); err != nil {
					t.Errorf("gravar: %v", err)
				}
			}
		})
	}
	wg.Wait()
}

// Uma transação desfeita não pode levar junto a época que outras gravações
// vão usar: seria perder o conteúdo delas.
func TestTransacaoDesfeitaNaoPerdeAEpoca(t *testing.T) {
	ctx, pasta := t.Context(), t.TempDir()
	b, par := bancoCifrado(t, pasta)
	chat := chatsTeste[1]
	falha := errors.New("desfaz")
	if err := b.EmTransacao(ctx, func(tx *Banco) error {
		return errors.Join(tx.GravarChat(ctx, chat, "", agoraTeste), tx.GravarMensagem(ctx, Mensagem{ID: "x", ChatJID: chat, Em: agoraTeste, Texto: "x"}), falha)
	}); !errors.Is(err, falha) {
		t.Fatal(err)
	}
	if err := errors.Join(b.GravarChat(ctx, chat, "", agoraTeste), b.GravarMensagem(ctx, Mensagem{ID: "y", ChatJID: chat, Em: agoraTeste, Texto: "sobrevive"}), b.Fechar()); err != nil {
		t.Fatal(err)
	}
	b, err := Abrir(pasta)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Fechar()
	if m, err := b.ComChave(par.Privada).Mensagem(ctx, chat, "y"); err != nil || m.Texto != "sobrevive" {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestCifrarSoBancoVazio(t *testing.T) {
	ctx := t.Context()
	b, err := Abrir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Fechar()
	par, _ := cofre.Novo()
	if err := errors.Join(b.GravarChat(ctx, chatsTeste[1], "", agoraTeste), b.GravarMensagem(ctx, Mensagem{ID: "1", ChatJID: chatsTeste[1], Em: agoraTeste, Texto: "a"})); err != nil {
		t.Fatal(err)
	}
	if err := b.Cifrar(ctx, "c1", par.Publica); !errors.Is(err, ErrNaoVazio) || b.Cifrado() {
		t.Fatalf("%v, cifrado %v", err, b.Cifrado())
	}
}
