package conversao

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Uma queda em qualquer passo da troca deixa a conta inteira de um lado só.
func TestRecuperarDeQuedaNoMeioDaTroca(t *testing.T) {
	por := func(t *testing.T, caminho, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(caminho), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(caminho, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const lado = "aberto-20260101-000000"
	for queda := range 9 {
		cs, err := contas.Abrir(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Fechar()
		c, err := cs.ObterOuCriar(t.Context(), "a@x.com")
		if err != nil {
			t.Fatal(err)
		}
		pasta := cs.Pasta(c.ID)
		nova := filepath.Join(pasta, pastaNova)
		por(t, filepath.Join(pasta, mensagens.Arquivo), "velho")
		por(t, filepath.Join(pasta, "midia", "c", "m"), "velho")
		por(t, filepath.Join(nova, mensagens.Arquivo), "novo")
		por(t, filepath.Join(nova, "midia", "c", "m"), "novo")
		mv := func(de, para, n string) func() {
			return func() {
				if err := os.MkdirAll(para, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(de, n), filepath.Join(para, n)); err != nil {
					t.Fatal(err)
				}
			}
		}
		passos := []func(){
			func() { por(t, filepath.Join(nova, marcaSaindo), lado) },
			mv(pasta, filepath.Join(pasta, lado), mensagens.Arquivo),
			mv(pasta, filepath.Join(pasta, lado), "midia"),
			func() { por(t, filepath.Join(nova, marcaEntrando), "") },
			mv(nova, pasta, mensagens.Arquivo),
			mv(nova, pasta, "midia"),
			func() { os.Remove(filepath.Join(nova, marcaSaindo)) },
			func() { os.RemoveAll(nova) },
		}
		for _, p := range passos[:queda] {
			p()
		}
		if err := Recuperar(t.Context(), cs, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("queda depois do passo %d: %v", queda, err)
		}
		quer := "velho"
		if queda >= 4 {
			quer = "novo"
		}
		for _, n := range []string{mensagens.Arquivo, "midia/c/m"} {
			if b, err := os.ReadFile(filepath.Join(pasta, n)); string(b) != quer {
				t.Errorf("queda depois do passo %d: %s = %q (%v), quero %q", queda, n, b, err, quer)
			}
		}
		if _, err := os.Stat(nova); !os.IsNotExist(err) {
			t.Errorf("queda depois do passo %d: sobrou a pasta da conversão", queda)
		}
		b, _ := os.ReadFile(filepath.Join(pasta, lado, mensagens.Arquivo))
		if quer == "novo" && string(b) != "velho" || quer == "velho" && b != nil {
			t.Errorf("queda depois do passo %d: ao lado há %q", queda, b)
		}
	}
}
