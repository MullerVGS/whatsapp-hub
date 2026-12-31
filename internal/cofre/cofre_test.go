package cofre

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

func par(t *testing.T) Par {
	t.Helper()
	p, err := Novo()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTrancarSoAbreComOTokenEAConta(t *testing.T) {
	conta := par(t)
	caixa, err := Trancar("token-cru", "conta1", conta.Privada)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(caixa, conta.Privada) {
		t.Fatal("a caixa leva a privada aberta")
	}
	if p, err := Destrancar("token-cru", "conta1", caixa); err != nil || !bytes.Equal(p, conta.Privada) {
		t.Fatalf("não abriu com o token certo: %v", err)
	}
	h := sha256.Sum256([]byte("token-cru"))
	mexida := bytes.Clone(caixa)
	mexida[len(mexida)-1] ^= 1
	for nome, f := range map[string]func() ([]byte, error){
		"outro token":       func() ([]byte, error) { return Destrancar("outro", "conta1", caixa) },
		"hash do token":     func() ([]byte, error) { return Destrancar(hex.EncodeToString(h[:]), "conta1", caixa) },
		"hash cru do token": func() ([]byte, error) { return Destrancar(string(h[:]), "conta1", caixa) },
		"outra conta":       func() ([]byte, error) { return Destrancar("token-cru", "conta2", caixa) },
		"caixa alterada":    func() ([]byte, error) { return Destrancar("token-cru", "conta1", mexida) },
		"caixa curta":       func() ([]byte, error) { return Destrancar("token-cru", "conta1", caixa[:5]) },
		"caixa vazia":       func() ([]byte, error) { return Destrancar("token-cru", "conta1", nil) },
	} {
		if p, err := f(); !errors.Is(err, ErrNaoAbre) || p != nil {
			t.Errorf("%s: %x %v", nome, p, err)
		}
	}
}

func TestSeloSoAbreComAPessoaEAConta(t *testing.T) {
	conta, pessoa, outra := par(t), par(t), par(t)
	selo, err := Selar(pessoa.Publica, "conta1", conta.Privada)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := AbrirSelo(pessoa.Privada, "conta1", selo); err != nil || !bytes.Equal(p, conta.Privada) {
		t.Fatalf("não abriu com a pessoa certa: %v", err)
	}
	mexido := bytes.Clone(selo)
	mexido[Tamanho] ^= 1
	for nome, f := range map[string]func() ([]byte, error){
		"outra pessoa":      func() ([]byte, error) { return AbrirSelo(outra.Privada, "conta1", selo) },
		"pública da pessoa": func() ([]byte, error) { return AbrirSelo(pessoa.Publica, "conta1", selo) },
		"outra conta":       func() ([]byte, error) { return AbrirSelo(pessoa.Privada, "conta2", selo) },
		"selo alterado":     func() ([]byte, error) { return AbrirSelo(pessoa.Privada, "conta1", mexido) },
		"selo curto":        func() ([]byte, error) { return AbrirSelo(pessoa.Privada, "conta1", selo[:9]) },
	} {
		if p, err := f(); !errors.Is(err, ErrNaoAbre) || p != nil {
			t.Errorf("%s: %x %v", nome, p, err)
		}
	}
	if _, err := Selar([]byte("curta"), "conta1", conta.Privada); err == nil {
		t.Error("selou para uma chave inválida")
	}
}
