package cofre

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// Arquivo cifrado: marca, chave do arquivo selada para a conta, nome (cifrado)
// e o conteúdo em pedaços de 64 KiB, cada um com a própria autenticação. Assim
// se lê qualquer trecho sem abrir o resto, e corte ou troca de pedaço aparece.
const (
	marcaArquivo   = "WHARQ1\x00\x00"
	pedaco         = 64 << 10
	tamanhoSelo    = Tamanho + Tamanho + 16
	maxNome        = 1024
	rotuloArquivo  = "whatsapp-hub arquivo v1"
	inicioArquivo  = len(marcaArquivo) + tamanhoSelo + 2
	nonceConteudo  = 0
	nonceUltimo    = 1
	nonceNome      = 2
	sobraPorPedaco = 16
)

// ErrNaoCifrado: o arquivo não está neste formato.
var ErrNaoCifrado = errors.New("cofre: arquivo não cifrado")

func nonceDoArquivo(tipo byte, n uint64) []byte {
	b := make([]byte, nonce)
	b[0] = tipo
	binary.BigEndian.PutUint64(b[4:], n)
	return b
}

// EscritorArquivo cifra um arquivo em streaming. Sem Close o arquivo fica
// incompleto e não abre.
type EscritorArquivo struct {
	w       io.Writer
	g       cipher.AEAD
	chave   []byte
	buf     []byte
	n       uint64
	total   int64
	fechado bool
}

// NovoEscritorArquivo começa um arquivo para a conta; só precisa da pública.
func NovoEscritorArquivo(w io.Writer, publica []byte, contaID, nome string) (*EscritorArquivo, error) {
	if len(nome) > maxNome {
		return nil, errors.New("cofre: nome de arquivo grande demais")
	}
	chave := make([]byte, 32)
	if _, err := rand.Read(chave); err != nil {
		return nil, err
	}
	selo, err := Selar(publica, "arquivo:"+contaID, chave)
	if err != nil {
		return nil, err
	}
	g, err := gcm(chave, nil, rotuloArquivo)
	if err != nil {
		return nil, err
	}
	fechado := g.Seal(nil, nonceDoArquivo(nonceNome, 0), []byte(nome), nil)
	cab := append([]byte(marcaArquivo), selo...)
	cab = binary.BigEndian.AppendUint16(cab, uint16(len(fechado)))
	if _, err := w.Write(append(cab, fechado...)); err != nil {
		return nil, err
	}
	return &EscritorArquivo{w: w, g: g, chave: chave, buf: make([]byte, 0, pedaco)}, nil
}

// Chave abre este arquivo, e só ele, em AbrirArquivo.
func (e *EscritorArquivo) Chave() []byte { return e.chave }

// Tamanho é quanto já se escreveu, em claro.
func (e *EscritorArquivo) Tamanho() int64 { return e.total }

func (e *EscritorArquivo) Write(p []byte) (int, error) {
	if e.fechado {
		return 0, os.ErrClosed
	}
	escrito := 0
	for len(p) > 0 {
		// O pedaço cheio só sai quando vem mais: o último leva outra marca.
		if len(e.buf) == pedaco {
			if err := e.soltar(nonceConteudo); err != nil {
				return escrito, err
			}
		}
		n := min(len(p), pedaco-len(e.buf))
		e.buf = append(e.buf, p[:n]...)
		p = p[n:]
		escrito += n
		e.total += int64(n)
	}
	return escrito, nil
}

func (e *EscritorArquivo) soltar(tipo byte) error {
	_, err := e.w.Write(e.g.Seal(nil, nonceDoArquivo(tipo, e.n), e.buf, nil))
	e.n++
	e.buf = e.buf[:0]
	return err
}

// Close escreve o último pedaço. Não fecha o destino.
func (e *EscritorArquivo) Close() error {
	if e.fechado {
		return nil
	}
	e.fechado = true
	return e.soltar(nonceUltimo)
}

// ChaveDoArquivo tira do começo do arquivo a chave dele, com a privada da
// conta. ErrNaoCifrado se o arquivo é comum.
func ChaveDoArquivo(r io.ReaderAt, privada []byte, contaID string) ([]byte, error) {
	b := make([]byte, inicioArquivo)
	if _, err := r.ReadAt(b, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if !bytes.HasPrefix(b, []byte(marcaArquivo)) {
		return nil, ErrNaoCifrado
	}
	return AbrirSelo(privada, "arquivo:"+contaID, b[len(marcaArquivo):len(marcaArquivo)+tamanhoSelo])
}

// LeitorArquivo lê um arquivo cifrado em qualquer posição. Não aceita uso
// simultâneo.
type LeitorArquivo struct {
	r       io.ReaderAt
	g       cipher.AEAD
	nome    string
	inicio  int64
	pedacos int64
	tamanho int64
	pos     int64

	atual int64 // pedaço em claro, -1 se nenhum
	claro []byte
}

// AbrirArquivo abre o arquivo de tamanho bytes em disco com a chave dele.
func AbrirArquivo(r io.ReaderAt, tamanho int64, chave []byte) (*LeitorArquivo, error) {
	cab := make([]byte, inicioArquivo)
	if _, err := r.ReadAt(cab, 0); err != nil || !bytes.HasPrefix(cab, []byte(marcaArquivo)) {
		return nil, ErrNaoCifrado
	}
	g, err := gcm(chave, nil, rotuloArquivo)
	if err != nil {
		return nil, err
	}
	fechado := make([]byte, binary.BigEndian.Uint16(cab[inicioArquivo-2:]))
	if _, err := r.ReadAt(fechado, int64(inicioArquivo)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	nome, err := g.Open(nil, nonceDoArquivo(nonceNome, 0), fechado, nil)
	if err != nil {
		return nil, ErrNaoAbre
	}
	l := &LeitorArquivo{r: r, g: g, nome: string(nome), inicio: int64(inicioArquivo + len(fechado)), atual: -1}
	corpo := tamanho - l.inicio
	const cheio = pedaco + sobraPorPedaco
	l.pedacos = (corpo + cheio - 1) / cheio
	l.tamanho = corpo - l.pedacos*sobraPorPedaco
	if l.pedacos < 1 || l.tamanho < 0 {
		return nil, ErrNaoAbre
	}
	// O último pedaço confirma que o arquivo está inteiro.
	if err := l.carregar(l.pedacos - 1); err != nil {
		return nil, err
	}
	return l, nil
}

// Nome é o nome guardado com o arquivo.
func (l *LeitorArquivo) Nome() string { return l.nome }

// Tamanho é o do conteúdo em claro.
func (l *LeitorArquivo) Tamanho() int64 { return l.tamanho }

func (l *LeitorArquivo) carregar(n int64) error {
	if l.atual == n {
		return nil
	}
	b := make([]byte, pedaco+sobraPorPedaco)
	lidos, err := l.r.ReadAt(b, l.inicio+n*int64(len(b)))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	tipo := byte(nonceConteudo)
	if n == l.pedacos-1 {
		tipo = nonceUltimo
	}
	claro, err := l.g.Open(b[:0], nonceDoArquivo(tipo, uint64(n)), b[:lidos], nil)
	if err != nil {
		l.atual = -1
		return ErrNaoAbre
	}
	l.atual, l.claro = n, claro
	return nil
}

func (l *LeitorArquivo) Read(p []byte) (int, error) {
	if l.pos >= l.tamanho {
		return 0, io.EOF
	}
	if err := l.carregar(l.pos / pedaco); err != nil {
		return 0, err
	}
	n := copy(p, l.claro[l.pos%pedaco:])
	l.pos += int64(n)
	return n, nil
}

func (l *LeitorArquivo) Seek(desvio int64, de int) (int64, error) {
	switch de {
	case io.SeekCurrent:
		desvio += l.pos
	case io.SeekEnd:
		desvio += l.tamanho
	}
	if desvio < 0 {
		return 0, fmt.Errorf("cofre: posição inválida")
	}
	l.pos = desvio
	return desvio, nil
}

// Rascunho é um arquivo temporário que já nasce apagado do disco e só tem
// conteúdo cifrado com uma chave que morre com ele. Serve a quem precisa
// escrever e reler em qualquer posição, como o download da mídia.
//
// O modo é AES-CTR pela posição: reescrever um trecho repete a cifra dele. No
// download isso acontece uma vez, do conteúdo ainda cifrado pelo WhatsApp para
// o claro; quem copiasse o disco nos dois momentos teria um misturado com o
// outro, sem nenhum dos dois.
type Rascunho struct {
	f   *os.File
	b   cipher.Block
	pos int64
}

// NovoRascunho cria o rascunho na pasta.
func NovoRascunho(pasta string) (*Rascunho, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(pasta, ".rascunho-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return &Rascunho{f: f, b: b}, nil
}

func (r *Rascunho) misturar(p []byte, pos int64) {
	iv := make([]byte, aes.BlockSize)
	binary.BigEndian.PutUint64(iv[8:], uint64(pos/aes.BlockSize))
	c := cipher.NewCTR(r.b, iv)
	if resto := pos % aes.BlockSize; resto > 0 {
		pular := make([]byte, resto)
		c.XORKeyStream(pular, pular)
	}
	c.XORKeyStream(p, p)
}

func (r *Rascunho) ReadAt(p []byte, pos int64) (int, error) {
	n, err := r.f.ReadAt(p, pos)
	r.misturar(p[:n], pos)
	return n, err
}

func (r *Rascunho) WriteAt(p []byte, pos int64) (int, error) {
	c := bytes.Clone(p)
	r.misturar(c, pos)
	return r.f.WriteAt(c, pos)
}

func (r *Rascunho) Read(p []byte) (int, error) {
	n, err := r.ReadAt(p, r.pos)
	r.pos += int64(n)
	if n > 0 && errors.Is(err, io.EOF) {
		err = nil
	}
	return n, err
}

func (r *Rascunho) Write(p []byte) (int, error) {
	n, err := r.WriteAt(p, r.pos)
	r.pos += int64(n)
	return n, err
}

func (r *Rascunho) Seek(desvio int64, de int) (int64, error) {
	switch de {
	case io.SeekCurrent:
		desvio += r.pos
	case io.SeekEnd:
		i, err := r.f.Stat()
		if err != nil {
			return 0, err
		}
		desvio += i.Size()
	}
	if desvio < 0 {
		return 0, errors.New("cofre: posição inválida")
	}
	r.pos = desvio
	return desvio, nil
}

func (r *Rascunho) Truncate(n int64) error     { return r.f.Truncate(n) }
func (r *Rascunho) Stat() (os.FileInfo, error) { return r.f.Stat() }
func (r *Rascunho) Close() error               { return r.f.Close() }
