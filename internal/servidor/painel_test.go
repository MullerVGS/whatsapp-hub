package servidor_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var secoes = []struct{ caminho, nome string }{
	{"/", "Início"},
	{"/mensagens", "Mensagens"},
	{"/agentes", "Agentes"},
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

func TestInicioSemNumeroChamaParaParear(t *testing.T) {
	a := subir(t)
	_, corpo := a.get(t, "/", "dono@x.com")
	for _, quero := range []string{"dono@x.com", "Nenhum número pareado", `href="/parear"`} {
		if !strings.Contains(corpo, quero) {
			t.Fatalf("Início sem %q", quero)
		}
	}
}

func TestSecoesVaziasDizemQueNaoHaDados(t *testing.T) {
	a := subir(t)
	casos := map[string][]string{
		"/mensagens": {"Ainda não há conversas"},
		"/agentes":   {"Nenhum agente conectado ainda", "Nenhuma ação registrada"},
		"/ajustes":   {"Nenhum token criado", "Nenhum número pareado", "dono@x.com"},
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
