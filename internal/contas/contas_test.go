package contas

import (
	"context"
	"testing"
)

func TestApelidoLevaAContaDoDestino(t *testing.T) {
	ctx := context.Background()
	s, err := Abrir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Fechar()
	dono, err := s.ObterOuCriar(ctx, "arthur@pessoal.dev")
	if err != nil {
		t.Fatal(err)
	}
	sombra, err := s.UsarApelidos(ctx, map[string]string{"Arthur@Zapizi.com.br": "arthur@pessoal.dev"})
	if err != nil || len(sombra) != 0 {
		t.Fatalf("apelidos: %v %v", sombra, err)
	}
	for _, e := range []string{"arthur@zapizi.com.br", " ARTHUR@zapizi.com.br "} {
		c, err := s.ObterOuCriar(ctx, e)
		if err != nil || c.ID != dono.ID || c.Email != "arthur@pessoal.dev" {
			t.Fatalf("%q foi para %+v (%v), esperava a conta %s", e, c, err, dono.ID)
		}
	}
	if l, _ := s.Listar(ctx); len(l) != 1 {
		t.Fatalf("o apelido criou conta: %+v", l)
	}
	// Outro e-mail segue com a própria conta.
	if c, _ := s.ObterOuCriar(ctx, "pai@exemplo.com"); c.ID == dono.ID {
		t.Fatal("e-mail sem apelido caiu na conta do dono")
	}
}

func TestApelidoAvisaContaPropriaDaOrigem(t *testing.T) {
	ctx := context.Background()
	s, err := Abrir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Fechar()
	if _, err := s.ObterOuCriar(ctx, "arthur@zapizi.com.br"); err != nil {
		t.Fatal(err)
	}
	sombra, err := s.UsarApelidos(ctx, map[string]string{"arthur@zapizi.com.br": "arthur@pessoal.dev"})
	if err != nil || len(sombra) != 1 || sombra[0] != "arthur@zapizi.com.br" {
		t.Fatalf("sombra: %v %v", sombra, err)
	}
}
