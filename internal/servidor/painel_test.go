package servidor_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

var secoes = []struct{ caminho, nome string }{
	{"/", "Início"},
	{"/agentes", "Agentes"},
	{"/conversas", "Conversas"},
	{"/ajustes", "Ajustes"},
}

func TestSecoesAbremComABarraEASecaoAtualMarcada(t *testing.T) {
	a := subir(t)
	for _, s := range secoes {
		st, corpo := a.get(t, s.caminho, "dono@x.com")
		if st != http.StatusOK {
			t.Fatalf("%s = %d, quero 200", s.caminho, st)
		}
		if !strings.Contains(corpo, `<nav class="barra" aria-label="Seções">`) {
			t.Fatalf("%s sem a barra de baixo", s.caminho)
		}
		for _, outra := range secoes {
			if !strings.Contains(corpo, `href="`+outra.caminho+`"`) {
				t.Fatalf("%s: barra sem link para %s", s.caminho, outra.caminho)
			}
		}
		if n := strings.Count(corpo, `aria-current="page"`); n != 1 {
			t.Fatalf("%s: %d itens marcados, quero 1", s.caminho, n)
		}
		atual := regexp.MustCompile(`href="([^"]*)" aria-current="page">.*?</svg>([^<]+)</a>`).FindStringSubmatch(corpo)
		if atual == nil || atual[1] != s.caminho || atual[2] != s.nome {
			t.Fatalf("%s: item marcado = %v, quero %s (%s)", s.caminho, atual, s.caminho, s.nome)
		}
	}
}

func TestSecoesSemLoginRecusamSemCitarOProduto(t *testing.T) {
	a := subir(t)
	for _, s := range secoes {
		st, corpo := a.get(t, s.caminho, "")
		if st != http.StatusUnauthorized || strings.Contains(strings.ToLower(corpo), "whatsapp") {
			t.Fatalf("%s sem Remote-Email = %d %q", s.caminho, st, corpo)
		}
	}
}

// O painel abre só com o login, que não é a chave da conta: conteúdo de
// mensagem só sai para agente.
func TestPainelNaoMostraMensagens(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("P1", jBruno, jBruno, false, "Bruno", "texto que não aparece", time.Now()))
	for _, caminho := range []string{"/mensagens", "/mensagens/conversa?jid=" + url.QueryEscape(jBruno.String()), "/mensagens?q=texto"} {
		if st, corpo := h.req(t, "GET", caminho, "dono@x.com", nil, nil); st != http.StatusNotFound || strings.Contains(corpo, "aparece") {
			t.Errorf("%s = %d", caminho, st)
		}
	}
	for _, s := range secoes {
		naoDeve(t, h.pagina(t, s.caminho, "dono@x.com"), "texto que não aparece", "/mensagens")
	}
}

func TestInicioSemNumeroChamaParaParear(t *testing.T) {
	a := subir(t)
	_, corpo := a.get(t, "/", "dono@x.com")
	for _, quero := range []string{"dono@x.com", "Conecte seu número", `data-estado="sem-numero"`, `action="/parear"`, `<label class="campo-rotulo" for="telefone">`} {
		if !strings.Contains(corpo, quero) {
			t.Fatalf("Início sem %q", quero)
		}
	}
}

func TestSecoesVaziasDizemQueNaoHaDados(t *testing.T) {
	a := subir(t)
	casos := map[string][]string{
		"/agentes": {"Nenhum agente conectado ainda", "Nenhuma ação registrada"},
		"/ajustes": {"Nenhum token criado", "Nenhum número pareado", "dono@x.com"},
	}
	for caminho, frases := range casos {
		_, corpo := a.get(t, caminho, "dono@x.com")
		for _, f := range frases {
			if !strings.Contains(corpo, f) {
				t.Fatalf("%s sem %q", caminho, f)
			}
		}
	}
}

func TestBotaoDeCopiarLevaOEnderecoDoMCP(t *testing.T) {
	a := subir(t)
	req, _ := http.NewRequest("GET", a.srv.URL+"/agentes", nil)
	req.Host = "hub.exemplo.dev"
	req.Header.Set("Remote-Email", "dono@x.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	corpo := string(b)
	if !strings.Contains(corpo, `data-copiar="https://hub.exemplo.dev/mcp"`) {
		t.Fatalf("botão de copiar sem o endereço do MCP:\n%s", corpo)
	}
	if !regexp.MustCompile(`<button[^>]*type="button"[^>]*data-copiar=`).MatchString(corpo) {
		t.Fatal("o copiar não é um <button type=\"button\">")
	}

	_, js := a.get(t, estaticoDe(t, corpo, "painel.js"), "")
	for _, quero := range []string{"data-copiar", "navigator.clipboard", "Copiado"} {
		if !strings.Contains(js, quero) {
			t.Fatalf("painel.js sem %q", quero)
		}
	}
}

// htmx 2.0.11 do npm (htmx.org, licença 0BSD), conferido com o integrity do registro.
const sha256Htmx = "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717"

func TestEstaticosVemDoBinario(t *testing.T) {
	a := subir(t)
	_, pagina := a.get(t, "/", "dono@x.com")
	tipos := map[string]string{
		"tokens.css":  "text/css",
		"painel.css":  "text/css",
		"htmx.min.js": "javascript",
		"painel.js":   "javascript",
	}
	for nome, tipo := range tipos {
		url := estaticoDe(t, pagina, nome)
		resp, err := http.Get(a.srv.URL + url)
		if err != nil {
			t.Fatal(err)
		}
		corpo, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), tipo) {
			t.Fatalf("%s = %d %q", url, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
			t.Fatalf("%s sem cache longo: %q", url, resp.Header.Get("Cache-Control"))
		}
		if nome == "htmx.min.js" {
			h := sha256.Sum256(corpo)
			if hex.EncodeToString(h[:]) != sha256Htmx {
				t.Fatalf("htmx embutido mudou: %x", h)
			}
		}
	}
	if st, _ := a.get(t, "/estaticos/", ""); st != http.StatusNotFound {
		t.Fatalf("listagem de /estaticos/ = %d, quero 404", st)
	}
	if st, _ := a.get(t, "/estaticos/nada.css", ""); st != http.StatusNotFound {
		t.Fatalf("estático inexistente = %d, quero 404", st)
	}
}

func estaticoDe(t *testing.T, pagina, nome string) string {
	t.Helper()
	m := regexp.MustCompile(`"(/estaticos/` + regexp.QuoteMeta(nome) + `\?v=[0-9a-f]+)"`).FindStringSubmatch(pagina)
	if m == nil {
		t.Fatalf("página não referencia %s", nome)
	}
	return m[1]
}

func TestPollingSemMudancaNaoRedesenha(t *testing.T) {
	h := subirHub(t, t.TempDir())
	_, corpo := h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"5511912345678"}}, htmx)
	m := regexp.MustCompile(`hx-vals='\{"versao": "([0-9a-f]+)", "estado": "pareando"\}'`).FindStringSubmatch(corpo)
	if m == nil {
		t.Fatalf("bloco pareando sem a versão para o polling:\n%s", corpo)
	}
	if st, resto := h.req(t, "GET", "/sessao?versao="+m[1], "a@x.com", nil, htmx); st != http.StatusNoContent || resto != "" {
		t.Fatalf("polling sem mudança = %d %q, quero 204 vazio", st, resto)
	}
	if err := h.falsos.Da(h.contaID(t, "a@x.com")).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	limite := time.Now().Add(3 * time.Second)
	for {
		st, novo := h.req(t, "GET", "/sessao?versao="+m[1], "a@x.com", nil, htmx)
		if st == http.StatusOK && strings.Contains(novo, `data-estado="conectado"`) {
			break
		}
		if time.Now().After(limite) {
			t.Fatalf("polling não trouxe o Conectado: %d %s", st, novo)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInicioConectadoMostraEstadoEEnderecoSemDadoInventado(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.parear(t, "a@x.com")
	_, pagina := h.req(t, "GET", "/", "a@x.com", nil, nil)
	for _, quero := range []string{`data-estado="conectado"`, "Conectado", `data-copiar="http://` + strings.TrimPrefix(h.srv.URL, "http://") + `/mcp"`} {
		if !strings.Contains(pagina, quero) {
			t.Fatalf("Início conectado sem %q:\n%s", quero, pagina)
		}
	}
	for _, nao := range []string{sessoes.CodigoFalso, `action="/parear"`, `action="/desparear"`} {
		if strings.Contains(pagina, nao) {
			t.Fatalf("Início conectado não deveria ter %q", nao)
		}
	}
}

func TestDesparearPeloCartaoDeAjustes(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.parear(t, "a@x.com")
	st, corpo := h.req(t, "POST", "/desparear", "a@x.com", nil, map[string]string{"HX-Request": "true", "HX-Target": "sessao-ajustes"})
	if st != http.StatusOK || !strings.Contains(corpo, `id="sessao-ajustes"`) || !strings.Contains(corpo, `data-estado="sem-numero"`) || strings.Contains(corpo, "<html") {
		t.Fatalf("desparear em Ajustes: %d %s", st, corpo)
	}
	if !strings.Contains(corpo, "Nenhum número pareado") || strings.Contains(corpo, `action="/desparear"`) {
		t.Fatalf("cartão depois de desparear deveria chamar para parear:\n%s", corpo)
	}
	if n := h.falsos.Da(h.contaID(t, "a@x.com")).Despareadas(); n != 1 {
		t.Fatalf("logout chamado %d vezes, quero 1", n)
	}
}
