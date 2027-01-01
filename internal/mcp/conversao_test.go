package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/conversao"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
)

// convertida é uma conta com um pouco de tudo, a chave em transição, e o
// conversor ligado como no main.
type convertida struct {
	*ambienteEventos
	conv         *conversao.Servico
	conta        string
	antigo, novo *sdk.ClientSession // conector sem a chave e com ela
	tokenAntigo  string
	doc          []byte
	pathMidia    string
	pathUpload   string
}

var segredosDaConta = []string{"incrementar", "Zapizi-EAP", "falatranscrita", "conteudododocumento", "nomedodocumento",
	"conteudodoupload", "nomedoupload", "textoenviado"}

func contaParaConverter(t *testing.T) *convertida {
	t.Helper()
	if cifrateste.Ligado() {
		t.Skip("parte de conta aberta")
	}
	e := subirComTranscricao(t, &motorFalso{})
	e.povoarPelaIngestao(t)
	c := &convertida{ambienteEventos: e, conta: e.contaID(t, "a@x.com")}
	c.tokenAntigo = e.tokenDireto(t, "a@x.com", "antigo")
	c.antigo = e.conectar(t, c.tokenAntigo, "")
	f := e.falsos.Da(c.conta)
	f.Emitir(evento("VOZ", jBruno, jBruno, "Bruno", audio(f, "falatranscrita", true, 4), seg(-time.Minute)))
	f.Emitir(evento("ED", jBruno, jBruno, "Bruno", txt("antes da correção"), seg(-time.Minute)))
	f.Emitir(evento("ED2", jBruno, jBruno, "Bruno", edicao("ED", "depois da correção"), seg(-time.Minute)))
	f.Emitir(evento("RE", jBruno, jBruno, "Bruno", reacao("ED", "👍"), seg(-time.Minute)))
	ate(t, "a transcrição", func() bool {
		return strings.Contains(texto(t, c.antigo, "list_messages", map[string]any{"chat_jid": jBruno.String()}), "falatranscrita")
	})
	c.doc = append([]byte("%PDF-1.4 conteudododocumento "), bytes.Repeat([]byte("x"), 200_000)...)
	gravarMidia(t, f, mustBanco(t, e, "a@x.com"), jBruno.String(), "D_1", "document", "nomedo_documento nomedodocumento.pdf", "application/pdf", c.doc)
	c.pathMidia = jsonDe(t, c.antigo, "get_media", map[string]any{"message_id": "D_1"})["path"].(string)
	up := jsonDe(t, c.antigo, "create_upload_url", map[string]any{"filename": "nomedoupload.txt"})
	resp, corpo := e.get(t, "PUT", up["upload_url"].(string), nil, strings.NewReader("conteudodoupload"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload = %d %s", resp.StatusCode, corpo)
	}
	c.pathUpload = regexp.MustCompile(`uploads/[^"]+`).FindString(string(corpo))
	if c.pathUpload == "" {
		t.Fatalf("sem path no upload: %s", corpo)
	}
	texto(t, c.antigo, "send_message", map[string]any{"recipient": jBruno.String(), "message": "textoenviado"})
	texto(t, c.antigo, "get_new_messages", nil)

	par, err := cofre.Novo()
	if err != nil {
		t.Fatal(err)
	}
	if err := cifrateste.PorChave(e.contas, c.conta, par); err != nil {
		t.Fatal(err)
	}
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	c.novo = e.conectar(t, tok, "")
	c.conv = &conversao.Servico{Contas: e.contas, Bancos: e.bancos, Gerente: e.g, OAuth: e.auth,
		Log: slog.New(slog.NewTextHandler(e.logs, nil)), Pausa: 50 * time.Millisecond}
	return c
}

func (c *convertida) banco(t *testing.T) *mensagens.Banco {
	t.Helper()
	b, err := c.bancos.Da(c.conta)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// respostas é o que os agentes recebem das conversas que não mudam no teste.
func (c *convertida) respostas(t *testing.T, cs *sdk.ClientSession) string {
	t.Helper()
	var s strings.Builder
	chat := jBruno.String()
	for _, x := range []struct {
		tool string
		args map[string]any
	}{
		{"list_messages", map[string]any{"chat_jid": chat, "limit": 50, "with_ids": true}},
		{"list_messages", map[string]any{"chat_jid": jFamilia.String(), "with_ids": true}},
		{"list_messages", map[string]any{"query": "incrementar"}},
		{"list_messages", map[string]any{"query": "falatranscrita"}},
		{"list_messages", map[string]any{"query": "EAP"}},
		{"list_messages", map[string]any{"query": "correção", "include_context": true}},
		{"list_messages", map[string]any{"query": "antes"}},
		{"find_mentions", map[string]any{"terms": []string{"zapizi"}, "after": "2026-11-01"}},
		{"get_message_context", map[string]any{"message_id": "S2", "with_ids": true}},
		{"get_chat", map[string]any{"chat_jid": chat, "include_last_message": true}},
		{"get_last_interaction", map[string]any{"jid": chat, "with_ids": true}},
		{"list_chats", map[string]any{"query": "r", "include_last_message": true, "sort_by": "name"}},
		{"list_chats", map[string]any{"archived": true}},
		{"search_contacts", map[string]any{"query": "Bruno"}},
		{"get_new_messages", map[string]any{"chat_jid": chat, "since": "2026-12-01", "with_ids": true}},
	} {
		r, erro := chamar(t, cs, x.tool, x.args)
		fmt.Fprintf(&s, "== %s %v (erro %v)\n%s\n", x.tool, x.args, erro, r)
	}
	// O fim do período é a hora da chamada.
	return regexp.MustCompile(`Período: .*? → [^(]*`).ReplaceAllString(s.String(), "")
}

// midias confere documento e áudio guardados e os paths que um agente anotou
// antes da conversão.
func (c *convertida) midias(t *testing.T, cs *sdk.ClientSession) {
	t.Helper()
	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "D_1"})
	got, _ := base64.StdEncoding.DecodeString(r["content_base64"].(string))
	if !bytes.Equal(got, c.doc) || r["filename"] != "nomedo_documento nomedodocumento.pdf" {
		t.Errorf("get_media: %d bytes, nome %v", len(got), r["filename"])
	}
	for path, quer := range map[string]string{c.pathMidia: string(c.doc), c.pathUpload: "conteudodoupload"} {
		texto(t, cs, "send_file", map[string]any{"recipient": jBruno.String(), "file_path": path})
		if e := ultimoEnvio(t, c.falsos.Da(c.conta)); string(e.Midia.Dados) != quer {
			t.Errorf("send_file de %s mandou %d bytes", path, len(e.Midia.Dados))
		}
	}
}

// legiveis procura o conteúdo da conta em todos os arquivos do serviço.
func (c *convertida) legiveis(t *testing.T) map[string]bool {
	t.Helper()
	onde := map[string]bool{}
	raiz := c.contas.Pasta(c.conta)
	err := filepath.WalkDir(raiz, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, s := range segredosDaConta {
			if bytes.Contains(b, []byte(s)) || strings.Contains(p, s) {
				rel, _ := filepath.Rel(raiz, p)
				onde[strings.Split(rel, string(filepath.Separator))[0]] = true
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return onde
}

func diferenca(a, b string) string {
	x, y := linhasDe(a), linhasDe(b)
	for i := range x {
		if i >= len(y) || x[i] != y[i] {
			return fmt.Sprintf("linha %d:\n%s\n---\n%s", i, x[i], strings.Join(y[i:min(i+2, len(y))], "\n"))
		}
	}
	return "sobra no fim"
}

// Cifra, desfaz e cifra de novo com mensagens chegando o tempo todo.
func TestConverterNoArNaoPerdeNemMudaNada(t *testing.T) {
	c := contaParaConverter(t)
	const bloqueada = "5527900000088@s.whatsapp.net"
	if err := errors.Join(c.banco(t).GravarChat(t.Context(), bloqueada, "Yara", seg(0)), c.banco(t).DefinirBloqueada(t.Context(), bloqueada, true)); err != nil {
		t.Fatal(err)
	}
	antes := c.respostas(t, c.antigo)
	if n := len(c.legiveis(t)); n < 3 {
		t.Fatalf("a conta aberta devia ter conteúdo legível no banco e nos arquivos: %d lugares", n)
	}

	// A família não para: chega, corrige e apaga.
	const chat = "5527900000077"
	jChat := types.NewJID(chat, types.DefaultUserServer)
	parar := make(chan struct{})
	var wg sync.WaitGroup
	total := 0
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-parar:
				total = i
				return
			case <-time.After(time.Millisecond):
			}
			f := c.falsos.Da(c.conta)
			f.Emitir(evento(fmt.Sprintf("N%d", i), jChat, jChat, "Zoe", txt(fmt.Sprintf("chegada%d", i)), seg(0)))
			switch i % 5 {
			case 1:
				f.Emitir(evento(fmt.Sprintf("NE%d", i), jChat, jChat, "Zoe", edicao(fmt.Sprintf("N%d", i-1), fmt.Sprintf("corrigida%d", i-1)), seg(0)))
			case 3:
				f.Emitir(evento(fmt.Sprintf("NR%d", i), jChat, jChat, "Zoe", revogacao(fmt.Sprintf("N%d", i-1)), seg(0)))
			}
		}
	})
	time.Sleep(100 * time.Millisecond)
	passos := []struct {
		nome    string
		f       func(context.Context, string) (conversao.Resultado, error)
		cifrada bool
	}{{"cifrar", c.conv.Cifrar, true}, {"desfazer", c.conv.Desfazer, false}, {"cifrar de novo", c.conv.Cifrar, true}}
	for _, p := range passos {
		r, err := p.f(t.Context(), c.conta)
		if err != nil {
			t.Fatalf("%s: %v", p.nome, err)
		}
		if r.Mensagens < 15 || r.Conversas < 6 || r.Arquivos < 2 {
			t.Errorf("%s: %+v", p.nome, r)
		}
		if l, err := c.banco(t).Bloqueadas(t.Context()); err != nil || len(l) != 1 || l[0] != bloqueada {
			t.Fatalf("%s: bloqueadas = %v %v", p.nome, l, err)
		}
		if c.banco(t).Cifrado() != p.cifrada {
			t.Fatalf("%s: cifrado = %v", p.nome, !p.cifrada)
		}
		for nome, cs := range map[string]*sdk.ClientSession{"sem chave": c.antigo, "com chave": c.novo} {
			if s := c.respostas(t, cs); s != antes {
				t.Fatalf("%s, conector %s: resposta mudou em %s", p.nome, nome, diferenca(antes, s))
			}
		}
		if p.cifrada {
			for onde := range c.legiveis(t) {
				if !strings.HasPrefix(onde, "aberto-") {
					t.Errorf("%s: conteúdo legível em %s", p.nome, onde)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(parar)
	wg.Wait()
	if total < 50 {
		t.Fatalf("só %d mensagens chegaram no meio", total)
	}

	// Tudo o que chegou está lá, uma vez, no estado certo.
	linhas := map[string]int{}
	for pag := 0; ; pag++ {
		s := texto(t, c.novo, "list_messages", map[string]any{"chat_jid": jChat.String(), "limit": 100, "page": pag})
		achadas := regexp.MustCompile(`(chegada|corrigida)\d+`).FindAllString(s, -1)
		if len(achadas) == 0 {
			break
		}
		for _, a := range achadas {
			linhas[a]++
		}
	}
	for i := range total {
		quer := fmt.Sprintf("chegada%d", i)
		switch {
		case i%5 == 0 && i+1 < total:
			quer = fmt.Sprintf("corrigida%d", i)
		case i%5 == 2 && i+1 < total:
			if linhas[quer] != 0 {
				t.Errorf("%s foi apagada e voltou", quer)
			}
			continue
		}
		if linhas[quer] != 1 {
			t.Errorf("%s aparece %d vezes", quer, linhas[quer])
		}
	}
	if s := texto(t, c.novo, "list_messages", map[string]any{"query": fmt.Sprintf("chegada%d", total-1)}); !strings.Contains(s, "Zoe") {
		t.Errorf("a busca não acha a última: %s", s)
	}
	// O log não repete cursor nem perde evento de mensagem.
	evs, err := c.log.Depois(t.Context(), c.conta, 0, registro.Filtro{Tipos: []eventos.Tipo{eventos.TipoMensagem}, Chats: []string{jChat.String()}})
	if err != nil || len(evs) == 0 {
		t.Fatal(len(evs), err)
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Cabecalho().Cursor <= evs[i-1].Cabecalho().Cursor {
			t.Fatal("cursor fora de ordem")
		}
	}
	c.midias(t, c.novo)
	for _, s := range append(segredosDaConta, "chegada", "corrigida") {
		if strings.Contains(c.logs.String(), s) {
			t.Errorf("%q no log do serviço", s)
		}
	}
}

func TestEncerrarFechaDeVez(t *testing.T) {
	c := contaParaConverter(t)
	if _, err := c.conv.Encerrar(t.Context(), c.conta); err == nil {
		t.Fatal("encerrou uma conta ainda aberta")
	}
	antes := texto(t, c.novo, "list_messages", map[string]any{"query": "incrementar"})
	if _, err := c.conv.Cifrar(t.Context(), c.conta); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conv.Cifrar(t.Context(), c.conta); err == nil {
		t.Fatal("cifrou duas vezes")
	}
	c.midias(t, c.antigo)
	est, err := c.conv.Estado(t.Context())
	if err != nil || !strings.Contains(est, "cifrada, em transição") || !strings.Contains(est, "1 conector(es) sem a chave") || !strings.Contains(est, "aberto-") {
		t.Fatalf("%v\n%s", err, est)
	}
	n, err := c.conv.Encerrar(t.Context(), c.conta)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if onde := c.legiveis(t); len(onde) > 0 {
		t.Errorf("sobrou conteúdo legível: %v", onde)
	}
	req, _ := http.NewRequest("POST", c.srv.URL+"/mcp", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+c.tokenAntigo)
	if resp, _ := c.fazer(t, req); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("conector sem a chave = %d", resp.StatusCode)
	}
	c.falsos.Da(c.conta).Emitir(evento("DEPOIS", jMaria, jMaria, "Maria", txt("depois de encerrar"), seg(0)))
	if s := texto(t, c.novo, "list_messages", map[string]any{"query": "encerrar"}); !strings.Contains(s, "depois de encerrar") {
		t.Error("a mensagem nova não apareceu")
	}
	if _, err := c.conv.Desfazer(t.Context(), c.conta); err == nil {
		t.Error("desfez depois de encerrada")
	}
	if s := texto(t, c.novo, "list_messages", map[string]any{"query": "incrementar"}); s != antes {
		t.Errorf("a resposta mudou: %s", s)
	}
}

func TestConversaoQueFalhaDeixaAContaComoEstava(t *testing.T) {
	c := contaParaConverter(t)
	if _, err := c.conv.Cifrar(t.Context(), c.conta); err != nil {
		t.Fatal(err)
	}
	antes := c.respostas(t, c.novo)
	// Um arquivo estragado só aparece na última etapa, com a conta fora do ar.
	ruim := filepath.Join(c.contas.Pasta(c.conta), "midia", "estragado@s.whatsapp.net", "X1")
	if err := os.MkdirAll(filepath.Dir(ruim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ruim, []byte("WHARQ1\x00\x00 e o resto estragado"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conv.Desfazer(t.Context(), c.conta); err == nil {
		t.Fatal("o arquivo estragado passou")
	}
	if !c.banco(t).Cifrado() {
		t.Fatal("a conta mudou")
	}
	if s := c.respostas(t, c.novo); s != antes {
		t.Fatal(diferenca(antes, s))
	}
	if l, _ := filepath.Glob(filepath.Join(c.contas.Pasta(c.conta), ".convertendo*")); len(l) > 0 {
		t.Error("sobrou a pasta da conversão")
	}
	ate(t, "a sessão voltar", func() bool { return c.g.Situacao(c.conta).Conectado })
	c.falsos.Da(c.conta).Emitir(evento("POS", jMaria, jMaria, "Maria", txt("segue recebendo"), seg(0)))
	if s := texto(t, c.novo, "list_messages", map[string]any{"query": "recebendo"}); !strings.Contains(s, "segue recebendo") {
		t.Error("a conta parou de receber")
	}
	if err := os.Remove(ruim); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conv.Desfazer(t.Context(), c.conta); err != nil {
		t.Fatalf("a segunda tentativa: %v", err)
	}
}

// O comando roda em outro processo e fala com o serviço por arquivos.
func TestPedidosDoComando(t *testing.T) {
	c := contaParaConverter(t)
	ctx, parar := context.WithCancel(t.Context())
	fim := make(chan struct{})
	go func() { c.conv.Atender(ctx); close(fim) }()
	defer func() { parar(); <-fim }()
	pedir := func(p conversao.Pedido) (string, error) { return conversao.Pedir(t.Context(), c.contas.Dir(), p) }
	s, err := pedir(conversao.Pedido{Acao: "estado"})
	if err != nil || strings.Count(s, "aberta") != 2 {
		t.Fatal(s, err)
	}
	if _, err := pedir(conversao.Pedido{Acao: "cifrar", Conta: "../x"}); err == nil {
		t.Error("aceitou conta desconhecida")
	}
	if _, err := pedir(conversao.Pedido{Acao: "cifrar", Conta: c.contaID(t, "b@x.com")}); err == nil || !strings.Contains(err.Error(), "não tem chave") {
		t.Errorf("conta sem chave: %v", err)
	}
	s, err = pedir(conversao.Pedido{Acao: "cifrar", Conta: c.conta})
	if err != nil || !strings.Contains(s, "conferidas uma a uma") || !c.banco(t).Cifrado() {
		t.Fatal(s, err)
	}
	if l, _ := os.ReadDir(filepath.Join(c.contas.Dir(), "pedidos")); len(l) > 0 {
		t.Errorf("sobraram %d arquivos de pedido", len(l))
	}
}

// O FTS5 toma emoji novo por letra e perde a palavra colada nele.
func TestBuscaAchaPalavraColadaEmEmoji(t *testing.T) {
	c := contaParaConverter(t)
	c.falsos.Da(c.conta).Emitir(evento("EMO", jMaria, jMaria, "Maria", txt("🤣boletim 🥰chegou"), seg(-time.Minute)))
	if _, err := c.conv.Cifrar(t.Context(), c.conta); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"boletim", "chegou"} {
		if s := texto(t, c.novo, "list_messages", map[string]any{"query": q}); !strings.Contains(s, "🤣boletim") {
			t.Errorf("%q: %s", q, s)
		}
	}
}
