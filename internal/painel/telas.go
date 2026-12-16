package painel

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

//go:embed modelos estaticos
var arquivos embed.FS

// Seções da barra de baixo. Uma tela fora da barra usa Secao vazia.
const (
	SecaoInicio    = "inicio"
	SecaoMensagens = "mensagens"
	SecaoAgentes   = "agentes"
	SecaoAjustes   = "ajustes"
)

// Pagina é o que o layout base recebe. Cada tela lê os próprios dados em Dados.
type Pagina struct {
	Titulo string
	Secao  string
	Conta  contas.Conta
	Dados  any
}

// versoes guarda o hash curto de cada estático, que vai na URL (?v=) para o
// cache da borda nunca servir um CSS velho.
var versoes = calcularVersoes()

var funcoes = template.FuncMap{
	"dict":      dict,
	"estatico":  estatico,
	"inicial":   inicial,
	"data":      func(t time.Time) string { return t.Local().Format("02/01/2006") },
	"quebravel": quebravel,
}

// telas tem um conjunto de templates por tela: layout + parciais + a tela.
var telas = carregarTelas()

func carregarTelas() map[string]*template.Template {
	base := template.Must(template.New("base.html").Funcs(funcoes).ParseFS(arquivos, "modelos/base.html", "modelos/parciais/*.html"))
	nomes, err := fs.Glob(arquivos, "modelos/telas/*.html")
	if err != nil {
		panic(err)
	}
	m := make(map[string]*template.Template, len(nomes))
	for _, n := range nomes {
		t := template.Must(template.Must(base.Clone()).ParseFS(arquivos, n))
		m[strings.TrimSuffix(path.Base(n), ".html")] = t
	}
	return m
}

// renderizar escreve a tela (modelos/telas/<tela>.html) dentro do layout.
func (p *Painel) renderizar(w http.ResponseWriter, tela string, pg Pagina) {
	p.escrever(w, http.StatusOK, tela, "base", pg)
}

// renderizarStatus é renderizar com outro status HTTP (404 de conversa que a conta não tem).
func (p *Painel) renderizarStatus(w http.ResponseWriter, status int, tela string, pg Pagina) {
	p.escrever(w, status, tela, "base", pg)
}

// fragmento escreve só um bloco nomeado de uma tela, para respostas do htmx.
func (p *Painel) fragmento(w http.ResponseWriter, tela, bloco string, dados any) {
	p.escrever(w, http.StatusOK, tela, bloco, dados)
}

func (p *Painel) escrever(w http.ResponseWriter, status int, tela, bloco string, dados any) {
	t, ok := telas[tela]
	if !ok {
		p.Log.Error("tela inexistente", "tela", tela)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, bloco, dados); err != nil {
		p.Log.Error("renderizar", "tela", tela, "bloco", bloco, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// dict monta o argumento de um parcial: {{template "botao" (dict "Texto" "Parear" "Tipo" "primario")}}.
func dict(pares ...any) (map[string]any, error) {
	if len(pares)%2 != 0 {
		return nil, errors.New("dict: número ímpar de argumentos")
	}
	m := make(map[string]any, len(pares)/2)
	for i := 0; i < len(pares); i += 2 {
		k, ok := pares[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: chave %v não é texto", pares[i])
		}
		m[k] = pares[i+1]
	}
	return m, nil
}

// quebravel escapa o texto e oferece quebra de linha depois de "/" e ".",
// para URL e token longos quebrarem num ponto que se lê.
func quebravel(s string) template.HTML {
	e := template.HTMLEscapeString(s)
	e = strings.ReplaceAll(e, "/", "/<wbr>")
	e = strings.ReplaceAll(e, ".", ".<wbr>")
	return template.HTML(e)
}

func inicial(email string) string {
	r, _ := utf8.DecodeRuneInString(email)
	if r == utf8.RuneError {
		return "?"
	}
	return string(unicode.ToUpper(r))
}

func calcularVersoes() map[string]string {
	m := map[string]string{}
	err := fs.WalkDir(arquivos, "estaticos", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := arquivos.ReadFile(p)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		m[strings.TrimPrefix(p, "estaticos/")] = hex.EncodeToString(h[:])[:12]
		return nil
	})
	if err != nil {
		panic(err)
	}
	return m
}

func estatico(nome string) (string, error) {
	v, ok := versoes[nome]
	if !ok {
		return "", fmt.Errorf("estático inexistente: %s", nome)
	}
	return "/estaticos/" + nome + "?v=" + v, nil
}

// Estaticos serve CSS, JS e o htmx embutidos no binário. Com ?v= (a URL que o
// template gera) o cache é longo; sem, o navegador revalida.
func Estaticos() http.Handler {
	sub, err := fs.Sub(arquivos, "estaticos")
	if err != nil {
		panic(err)
	}
	arquivosHTTP := http.StripPrefix("/estaticos/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nome := strings.TrimPrefix(r.URL.Path, "/estaticos/")
		if _, ok := versoes[nome]; !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		arquivosHTTP.ServeHTTP(w, r)
	})
}
