package painel

import (
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/painel/estaticos"
)

// A base visual tem uma fonte só, estaticos/tokens.css: fora dela, nenhum
// template, CSS ou JS do painel tem cor literal, e nenhum CSS tem tamanho de
// fonte literal. Quem precisa de um valor novo cria o token em tokens.css.

var (
	corLiteral   = regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|(?:^|[^\w-])(?:white|black|red|green|blue|gray|grey|yellow|orange|purple|pink|silver)(?:$|[^\w-])`)
	fonteLiteral = regexp.MustCompile(`(?i)\bfont(?:-size)?\s*:[^;}]*?(?:^|[^\w.-])(?:\d*\.)?\d+(?:px|rem|em|pt|%)`)
	semVar       = regexp.MustCompile(`(?:var|env|calc)\((?:[^()]|\([^()]*\))*\)`)
	comentarioJS = regexp.MustCompile(`(?m)^\s*//.*$`)
)

// Fora da regra: os tokens e o htmx, que é código de terceiros.
var foraDaRegra = map[string]bool{"estaticos/tokens.css": true, "estaticos/htmx.min.js": true, "estaticos/htmx.LICENSE": true}

// fontes são os arquivos varridos: os modelos do painel, os estáticos e a
// página de consentimento do OAuth, que usa a mesma base.
var fontes = map[string]fs.FS{"": arquivos, "estaticos/": estaticos.FS, "oauth/": oauth.Modelos}

func TestEstiloSemLiterais(t *testing.T) {
	var culpados []string
	for prefixo, fsys := range fontes {
		varrer(fsys, prefixo, &culpados)
	}
	if len(culpados) > 0 {
		t.Fatalf("literais fora de tokens.css:\n%s", strings.Join(culpados, "\n"))
	}
}

func varrer(fsys fs.FS, prefixo string, culpados *[]string) {
	_ = fs.WalkDir(fsys, ".", func(nome string, d fs.DirEntry, err error) error {
		p := prefixo + nome
		if err != nil || d.IsDir() || foraDaRegra[p] || strings.HasSuffix(p, ".go") {
			return err
		}
		b, _ := fs.ReadFile(fsys, nome)
		texto := string(b)
		if strings.HasSuffix(p, ".js") {
			texto = comentarioJS.ReplaceAllString(texto, "")
		}
		for i, linha := range strings.Split(texto, "\n") {
			if c := corLiteral.FindString(linha); c != "" {
				*culpados = append(*culpados, p+":"+strconv.Itoa(i+1)+" cor "+c)
			}
			if strings.HasSuffix(p, ".css") {
				if f := fonteLiteral.FindString(semVar.ReplaceAllString(linha, "")); f != "" {
					*culpados = append(*culpados, p+":"+strconv.Itoa(i+1)+" fonte "+f)
				}
			}
		}
		return nil
	})
}

// O teste pega mesmo uma cor ou fonte solta.
func TestEstiloSemLiteraisPegaOSolto(t *testing.T) {
	for _, s := range []string{"color: #fff;", "background: rgba(0,0,0,.5)", `<span style="color: red">`, "border: 1px solid white"} {
		if !corLiteral.MatchString(s) {
			t.Errorf("não pegou a cor em %q", s)
		}
	}
	for _, s := range []string{"font-size: 13px;", "font: 600 1.2rem Inter"} {
		if !fonteLiteral.MatchString(semVar.ReplaceAllString(s, "")) {
			t.Errorf("não pegou a fonte em %q", s)
		}
	}
	for _, s := range []string{"color: var(--texto);", "font-size: var(--tipo-14);", `stroke="currentColor"`, `href="#conteudo"`, "white-space: nowrap;"} {
		if corLiteral.MatchString(s) || fonteLiteral.MatchString(semVar.ReplaceAllString(s, "")) {
			t.Errorf("acusou literal em %q", s)
		}
	}
}
