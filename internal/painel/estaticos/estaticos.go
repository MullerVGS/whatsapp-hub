// Package estaticos guarda o CSS, o JS e o htmx do painel, embutidos no
// binário, e os serve em /estaticos/<arquivo>?v=<hash>. Fica num pacote à
// parte para a página de consentimento do OAuth usar a mesma base visual sem
// depender do painel.
package estaticos

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
)

// FS são os arquivos servidos (o teste de estilo varre o CSS e o JS daqui).
//
//go:embed *.css *.js htmx.LICENSE
var FS embed.FS

// versoes guarda o hash curto de cada arquivo, que vai na URL (?v=) para o
// cache da borda nunca servir um CSS velho.
var versoes = calcularVersoes()

func calcularVersoes() map[string]string {
	m := map[string]string{}
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		m[p] = hex.EncodeToString(h[:])[:12]
		return nil
	})
	if err != nil {
		panic(err)
	}
	return m
}

// URL devolve o endereço versionado do arquivo: /estaticos/painel.css?v=….
func URL(nome string) (string, error) {
	v, ok := versoes[nome]
	if !ok {
		return "", fmt.Errorf("estático inexistente: %s", nome)
	}
	return "/estaticos/" + nome + "?v=" + v, nil
}

// Handler serve os arquivos em /estaticos/. Com ?v= (a URL que URL gera) o
// cache é longo; sem, o navegador revalida. Listagem e nome desconhecido dão 404.
func Handler() http.Handler {
	arquivosHTTP := http.StripPrefix("/estaticos/", http.FileServerFS(FS))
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
