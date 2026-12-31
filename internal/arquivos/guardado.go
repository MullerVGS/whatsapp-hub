package arquivos

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// nomeCifrado é o nome em disco de um arquivo de upload em conta cifrada: o de
// verdade vai dentro do arquivo.
const nomeCifrado = "arquivo"

// Conteudo é um arquivo do store aberto para leitura, já em claro.
type Conteudo interface{ io.ReadSeekCloser }

// Guardado é um arquivo do store da conta.
type Guardado struct {
	// Rel é o caminho relativo à pasta da conta.
	Rel string
	// Tamanho é o do conteúdo em claro.
	Tamanho int64
	// Nome é o que veio guardado com o arquivo cifrado ("" em arquivo aberto).
	Nome string

	abs string
	// chave abre só este arquivo; nil se ele está aberto.
	chave []byte
}

type cifrado struct {
	*cofre.LeitorArquivo
	f *os.File
}

func (c cifrado) Close() error { return c.f.Close() }

func abrirCaminho(abs string, chave []byte) (Conteudo, error) {
	f, err := os.Open(abs)
	if err != nil || chave == nil {
		return f, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	l, err := cofre.AbrirArquivo(f, info.Size(), chave)
	if err != nil {
		f.Close()
		return nil, err
	}
	return cifrado{l, f}, nil
}

// Abrir abre o conteúdo. Feche depois.
func (g Guardado) Abrir() (Conteudo, error) { return abrirCaminho(g.abs, g.chave) }

// Ler devolve o conteúdo inteiro.
func (g Guardado) Ler() ([]byte, error) {
	c, err := g.Abrir()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return io.ReadAll(c)
}

// guardado descreve um arquivo do store, com a chave dele se está cifrado.
func guardado(abs, rel string, k mensagens.Chave) (Guardado, error) {
	g := Guardado{abs: abs, Rel: rel}
	f, err := os.Open(abs)
	if err != nil {
		return g, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return g, err
	}
	g.Tamanho = info.Size()
	if k.Publica == nil {
		return g, nil
	}
	if k.Privada == nil {
		return g, mensagens.ErrTrancado
	}
	chave, err := cofre.ChaveDoArquivo(f, k.Privada, k.Conta)
	if errors.Is(err, cofre.ErrNaoCifrado) {
		return g, nil // de antes de a conta ser cifrada
	}
	if err != nil {
		return g, err
	}
	l, err := cofre.AbrirArquivo(f, info.Size(), chave)
	if err != nil {
		return g, err
	}
	g.chave, g.Tamanho, g.Nome = chave, l.Tamanho(), l.Nome()
	return g, nil
}

// escrever cria o arquivo com o conteúdo de r, cifrado se a conta é, e devolve
// quantos bytes vieram. Em erro o arquivo pode ficar pela metade: apague-o.
func escrever(caminho string, k mensagens.Chave, nome string, r io.Reader) (n int64, chave []byte, err error) {
	f, err := os.OpenFile(caminho, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, nil, fmt.Errorf("criar arquivo: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if k.Publica == nil {
		n, err = io.Copy(f, r)
		return n, nil, err
	}
	e, err := cofre.NovoEscritorArquivo(f, k.Publica, k.Conta, nome)
	if err != nil {
		return 0, nil, err
	}
	if n, err = io.Copy(e, r); err != nil {
		return n, nil, err
	}
	return n, e.Chave(), e.Close()
}
