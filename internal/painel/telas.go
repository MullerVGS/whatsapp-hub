package painel

import (
	"bytes"
	"embed"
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
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/painel/estaticos"
)

//go:embed modelos
var arquivos embed.FS

// Seções da barra de baixo. Uma tela fora da barra usa Secao vazia.
const (
	SecaoInicio    = "inicio"
	SecaoConversas = "conversas"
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

var funcoes = template.FuncMap{
	"dict":      dict,
	"estatico":  estaticos.URL,
	"inicial":   inicial,
	"acao":      nomeDaAcao,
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

// inicial é a primeira letra ou número do nome: "🎉 Festa" dá "F".
func inicial(nome string) string {
	r, _ := utf8.DecodeRuneInString(nome)
	for _, x := range nome {
		if unicode.IsLetter(x) || unicode.IsDigit(x) {
			r = x
			break
		}
	}
	if r == utf8.RuneError {
		return "?"
	}
	return string(unicode.ToUpper(r))
}

var diasCurtos = [...]string{"dom", "seg", "ter", "qua", "qui", "sex", "sáb"}

// horaCurta é a hora da lista: "18:30" hoje, "ontem", o dia da semana nos
// últimos 7 dias e a data antes disso. Horário de Brasília.
func horaCurta(t, agora time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, agora = t.In(mensagens.Brasilia), agora.In(mensagens.Brasilia)
	hoje := time.Date(agora.Year(), agora.Month(), agora.Day(), 0, 0, 0, 0, mensagens.Brasilia)
	dia := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, mensagens.Brasilia)
	switch dias := int(hoje.Sub(dia).Hours() / 24); {
	case dias <= 0:
		return t.Format("15:04")
	case dias == 1:
		return "ontem"
	case dias < 7:
		return diasCurtos[t.Weekday()]
	case t.Year() == agora.Year():
		return t.Format("02/01")
	default:
		return t.Format("02/01/06")
	}
}
