package arquivos

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Converter copia midia/ e uploads/ de uma pasta de conta para outra, trocando
// de aberto para cifrado ou o contrário (chave zerada = aberto), com os nomes que
// cada modo usa. ehMensagem diz se um ID existe: separa "<id>_<nome>".
func Converter(origem, destino string, de, para mensagens.Chave, ehMensagem func(id string) bool) (n int, err error) {
	for _, raiz := range []string{PastaMidia, PastaUploads} {
		err := filepath.WalkDir(filepath.Join(origem, raiz), func(c string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			// Os que começam com ponto são downloads interrompidos.
			if err != nil || !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
				return err
			}
			if err := converterUm(origem, destino, raiz, c, de, para, ehMensagem); err != nil {
				return err
			}
			n++
			return nil
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func converterUm(origem, destino, raiz, caminho string, de, para mensagens.Chave, ehMensagem func(string) bool) error {
	g, err := guardado(caminho, "", de)
	if err != nil {
		return err
	}
	base := filepath.Base(caminho)
	id, nome := "", base
	if raiz == PastaMidia {
		id, nome = separarID(base, ehMensagem)
	}
	if g.Nome != "" {
		id, nome = base, g.Nome
	}
	novo := nome
	switch {
	case raiz == PastaMidia && para.Publica != nil:
		novo = id
	case raiz == PastaMidia:
		novo = id + "_" + nome
	case para.Publica != nil:
		novo = nomeCifrado
	}
	rel, err := filepath.Rel(origem, filepath.Dir(caminho))
	if err != nil {
		return err
	}
	pasta := filepath.Join(destino, rel)
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		return err
	}
	c, err := g.Abrir()
	if err != nil {
		return err
	}
	defer c.Close()
	alvo := filepath.Join(pasta, novo)
	if _, _, err := escrever(alvo, para, nome, c); err != nil {
		return err
	}
	// A validade dos uploads conta pela data da pasta.
	for de, para := range map[string]string{caminho: alvo, filepath.Dir(caminho): pasta} {
		if i, err := os.Stat(de); err == nil {
			_ = os.Chtimes(para, i.ModTime(), i.ModTime())
		}
	}
	return nil
}

// separarID acha em "<id>_<nome>" o ID que é de uma mensagem; um ID pode ter
// "_". Sem nenhum conhecido, vale o primeiro corte.
func separarID(base string, ehMensagem func(string) bool) (id, nome string) {
	for i, r := range base {
		if r == '_' && i > 0 && ehMensagem(base[:i]) {
			return base[:i], base[i+1:]
		}
	}
	id, nome, _ = strings.Cut(base, "_")
	return id, nome
}

// comoCifrado leva um caminho de antes da conversão aos que ele pode ter agora:
// um agente pode ter guardado o path que o get_media ou o upload devolveu.
func comoCifrado(caminho string) (l []string) {
	dir, base := filepath.Split(caminho)
	switch {
	case strings.Contains(filepath.ToSlash(dir), PastaUploads+"/"):
		return []string{dir + nomeCifrado}
	case strings.Contains(filepath.ToSlash(dir), PastaMidia+"/"):
		for i, r := range base {
			if r == '_' && i > 0 {
				l = append(l, dir+base[:i])
			}
		}
	}
	return l
}
