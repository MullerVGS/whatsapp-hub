package pacote

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPacoteSoExisteNaJanelaDoEnvio(t *testing.T) {
	d, agora := t.TempDir(), time.Now()
	pronto := filepath.Join(d, Pronto)
	if venceu, err := Vencer(d, time.Hour, agora); venceu || err != nil {
		t.Fatal(venceu, err)
	}
	if err := Limpar(d); err != nil {
		t.Fatal(err)
	}
	antes, _ := os.Stat(pronto)
	por := func(nome string, idade time.Duration) {
		c := filepath.Join(pronto, nome)
		if err := os.WriteFile(c, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(c, agora.Add(-idade), agora.Add(-idade)); err != nil {
			t.Fatal(err)
		}
	}
	por("a.pacote", 2*time.Hour)
	por("hub.db", 30*time.Minute)
	if venceu, err := Vencer(d, time.Hour, agora); venceu || err != nil {
		t.Fatal("apagou um pacote ainda na janela", err)
	}
	por("hub.db", 2*time.Hour)
	if err := os.Mkdir(filepath.Join(d, montando+"x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if venceu, err := Vencer(d, time.Hour, agora); !venceu || err != nil {
		t.Fatal(venceu, err)
	}
	l, _ := os.ReadDir(pronto)
	fora, _ := os.ReadDir(d)
	depois, _ := os.Stat(pronto)
	if len(l) != 0 || len(fora) != 1 || !os.SameFile(antes, depois) {
		t.Fatalf("sobrou %v em pronto e %v fora, mesma pasta: %v", l, fora, os.SameFile(antes, depois))
	}
}

func TestMontagemQueFalhaNaoDeixaOAnterior(t *testing.T) {
	d := t.TempDir()
	if err := Limpar(d); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, Pronto, "ontem.pacote"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Montar(t.Context(), t.TempDir(), d); err == nil {
		t.Fatal("montou sem hub.db")
	}
	if l, _ := os.ReadDir(filepath.Join(d, Pronto)); len(l) != 0 {
		t.Fatalf("o de ontem ficou: %v", l)
	}
}
