package cofre

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	mr "math/rand/v2"
	"os"
	"testing"
	"testing/iotest"
)

func cifrar(t *testing.T, conta Par, claro []byte, nome string) ([]byte, []byte) {
	t.Helper()
	var b bytes.Buffer
	e, err := NovoEscritorArquivo(&b, conta.Publica, "c1", nome)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(e, iotest.HalfReader(bytes.NewReader(claro))); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil || e.Tamanho() != int64(len(claro)) {
		t.Fatal(err, e.Tamanho())
	}
	return b.Bytes(), e.Chave()
}

func TestArquivoVaiEVolta(t *testing.T) {
	conta := par(t)
	for _, n := range []int{0, 1, 15, pedaco - 1, pedaco, pedaco + 1, 2 * pedaco, 3*pedaco + 7} {
		claro := make([]byte, n)
		rand.Read(claro)
		cif, chave := cifrar(t, conta, claro, "contrato final.pdf")
		if bytes.Contains(cif, []byte("contrato")) || n > 14 && bytes.Contains(cif, claro[:15]) {
			t.Fatalf("%d: nome ou conteúdo em claro", n)
		}
		k, err := ChaveDoArquivo(bytes.NewReader(cif), conta.Privada, "c1")
		if err != nil || !bytes.Equal(k, chave) {
			t.Fatalf("%d: chave: %v", n, err)
		}
		l, err := AbrirArquivo(bytes.NewReader(cif), int64(len(cif)), k)
		if err != nil || l.Nome() != "contrato final.pdf" || l.Tamanho() != int64(n) {
			t.Fatalf("%d: abrir: %v", n, err)
		}
		if lido, err := io.ReadAll(l); err != nil || !bytes.Equal(lido, claro) {
			t.Fatalf("%d: conteúdo diferente: %v", n, err)
		}
		if err := iotest.TestReader(mustAbrir(t, cif, k), claro); err != nil {
			t.Fatalf("%d: %v", n, err)
		}
		for range 20 {
			if n == 0 {
				break
			}
			de := mr.IntN(n)
			ate := de + mr.IntN(n-de+1)
			l.Seek(int64(de), io.SeekStart)
			b := make([]byte, ate-de)
			if _, err := io.ReadFull(l, b); err != nil || !bytes.Equal(b, claro[de:ate]) {
				t.Fatalf("%d: trecho %d-%d: %v", n, de, ate, err)
			}
		}
	}
}

func mustAbrir(t *testing.T, cif, k []byte) *LeitorArquivo {
	t.Helper()
	l, err := AbrirArquivo(bytes.NewReader(cif), int64(len(cif)), k)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestArquivoMexidoOuDeOutraContaNaoAbre(t *testing.T) {
	conta, outra := par(t), par(t)
	claro := bytes.Repeat([]byte("segredo "), 3*pedaco/8)
	cif, k := cifrar(t, conta, claro, "a.txt")
	if _, err := ChaveDoArquivo(bytes.NewReader(cif), outra.Privada, "c1"); !errors.Is(err, ErrNaoAbre) {
		t.Errorf("outra conta: %v", err)
	}
	if _, err := ChaveDoArquivo(bytes.NewReader(cif), conta.Privada, "c2"); !errors.Is(err, ErrNaoAbre) {
		t.Errorf("outro ID: %v", err)
	}
	if _, err := ChaveDoArquivo(bytes.NewReader([]byte("%PDF-1.4 arquivo comum")), conta.Privada, "c1"); !errors.Is(err, ErrNaoCifrado) {
		t.Errorf("arquivo comum: %v", err)
	}
	ler := func(b []byte) error {
		l, err := AbrirArquivo(bytes.NewReader(b), int64(len(b)), k)
		if err == nil {
			_, err = io.Copy(io.Discard, l)
		}
		return err
	}
	const cheio = pedaco + sobraPorPedaco
	ini := inicioArquivo + len("a.txt") + 16
	mexido := bytes.Clone(cif)
	mexido[ini+100] ^= 1
	trocado := bytes.Clone(cif)
	copy(trocado[ini:], cif[ini+cheio:ini+2*cheio])
	copy(trocado[ini+cheio:], cif[ini:ini+cheio])
	for nome, b := range map[string][]byte{
		"byte trocado": mexido, "pedaços trocados": trocado, "cortado no pedaço": cif[:ini+cheio],
		"cortado no meio": cif[:len(cif)-5], "sem corpo": cif[:ini], "com sobra": append(bytes.Clone(cif), 'x'),
	} {
		if ler(b) == nil {
			t.Errorf("%s: abriu", nome)
		}
	}
}

func TestEpocaSoAbreComAContaEORotulo(t *testing.T) {
	conta, outra := par(t), par(t)
	chave, selo, err := NovaChaveDeEpoca(conta.Publica, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if k, err := AbrirChaveDeEpoca(conta.Privada, "c1", selo); err != nil || !bytes.Equal(k, chave) {
		t.Fatal(err)
	}
	if _, err := AbrirChaveDeEpoca(outra.Privada, "c1", selo); !errors.Is(err, ErrNaoAbre) {
		t.Fatal(err)
	}
	e, _ := NovaEpoca(3, chave)
	cx, err := e.Fechar("texto:M1", []byte("oi"))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := e.Abrir("texto:M1", cx); err != nil || string(b) != "oi" {
		t.Fatal(err)
	}
	e4, _ := NovaEpoca(4, chave)
	for nome, f := range map[string]func() ([]byte, error){
		"outra mensagem": func() ([]byte, error) { return e.Abrir("texto:M2", cx) },
		"outra época":    func() ([]byte, error) { return e4.Abrir("texto:M1", cx) },
		"curta":          func() ([]byte, error) { return e.Abrir("texto:M1", cx[:7]) },
	} {
		if _, err := f(); !errors.Is(err, ErrNaoAbre) {
			t.Errorf("%s: %v", nome, err)
		}
	}
}

func TestRascunho(t *testing.T) {
	pasta := t.TempDir()
	r, err := NovoRascunho(pasta)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if l, _ := os.ReadDir(pasta); len(l) != 0 {
		t.Fatal("o rascunho aparece na pasta")
	}
	espelho := make([]byte, 5000)
	rand.Read(espelho)
	if _, err := r.Write(espelho); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		de := mr.IntN(4900)
		b := make([]byte, 1+mr.IntN(99))
		rand.Read(b)
		copy(espelho[de:], b)
		if _, err := r.WriteAt(b, int64(de)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Truncate(4321); err != nil {
		t.Fatal(err)
	}
	r.Seek(0, io.SeekStart)
	if b, err := io.ReadAll(r); err != nil || !bytes.Equal(b, espelho[:4321]) {
		t.Fatal("conteúdo diferente", err)
	}
	cru := make([]byte, 4321)
	r.f.ReadAt(cru, 0)
	if bytes.Contains(cru, espelho[100:116]) {
		t.Fatal("conteúdo em claro no disco")
	}
}
