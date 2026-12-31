package mensagens

import (
	"testing"
	"time"
)

func TestTrocarSoSeguraAPropriaConta(t *testing.T) {
	raiz := t.TempDir()
	bs := NovosBancos(func(id string) string { return raiz + "/" + id })
	defer bs.Fechar()
	velho, err := bs.Da("aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	chegou := make(chan *Banco, 1)
	if err := bs.Trocar("aaaaaaaaaaaaaaaa", func() error {
		go func() {
			b, _ := bs.Da("aaaaaaaaaaaaaaaa")
			chegou <- b
		}()
		outra := make(chan error, 1)
		go func() { _, err := bs.Da("bbbbbbbbbbbbbbbb"); outra <- err }()
		select {
		case err := <-outra:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("a outra conta ficou esperando")
		}
		select {
		case <-chegou:
			t.Error("abriu o banco no meio da troca")
		case <-time.After(50 * time.Millisecond):
		}
		if err := bs.Trocar("aaaaaaaaaaaaaaaa", func() error { return nil }); err == nil {
			t.Error("duas trocas ao mesmo tempo")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-chegou:
		if b == nil || b == velho {
			t.Error("não reabriu o banco")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("quem esperava não foi solto")
	}
}

func TestTrocarEsperaQuemEstaUsando(t *testing.T) {
	raiz := t.TempDir()
	bs := NovosBancos(func(id string) string { return raiz + "/" + id })
	defer bs.Fechar()
	const conta = "aaaaaaaaaaaaaaaa"
	usando, solta, trocou := make(chan struct{}), make(chan struct{}), make(chan struct{})
	uso := make(chan error, 1)
	go func() {
		uso <- bs.Usar(conta, func(b *Banco) error {
			close(usando)
			<-solta
			// Da não pode travar dentro de um uso, e o banco ainda está aberto.
			if d, err := bs.Da(conta); err != nil || d != b {
				t.Errorf("Da no meio do uso: %v", err)
			}
			return b.GravarChat(t.Context(), "1@s.whatsapp.net", "x", time.Now())
		})
	}()
	<-usando
	go func() {
		defer close(trocou)
		if err := bs.Trocar(conta, func() error { return nil }); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-trocou:
		t.Error("trocou com o banco em uso")
	case <-time.After(50 * time.Millisecond):
	}
	close(solta)
	if err := <-uso; err != nil {
		t.Error(err)
	}
	<-trocou
	if err := bs.Usar(conta, func(b *Banco) error { _, _, err := b.Contagens(t.Context()); return err }); err != nil {
		t.Error(err)
	}
}
