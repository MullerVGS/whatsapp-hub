// Package cofre tranca a chave privada de cada conta. Cada conta tem um par
// X25519: a pública fica no hub.db e basta para guardar dados; a privada só
// existe no disco trancada, uma cópia por token OAuth vigente (Trancar) e uma
// para a pessoa dona da conta no provedor de login (Selar).
package cofre

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
)

// Tamanho de uma chave X25519, pública ou privada.
const Tamanho = 32

const (
	nonce       = 12
	rotuloToken = "whatsapp-hub token v1"
	rotuloSelo  = "whatsapp-hub selo v1"
)

// ErrNaoAbre: a chave não é a desta caixa, ou a caixa foi alterada.
var ErrNaoAbre = errors.New("cofre: não abre com esta chave")

// Par é o par de chaves de uma conta.
type Par struct{ Publica, Privada []byte }

// Novo sorteia um par.
func Novo() (Par, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Par{}, err
	}
	return Par{Publica: k.PublicKey().Bytes(), Privada: k.Bytes()}, nil
}

// Publica devolve a chave pública de uma privada.
func Publica(privada []byte) ([]byte, error) {
	k, err := ecdh.X25519().NewPrivateKey(privada)
	if err != nil {
		return nil, fmt.Errorf("cofre: chave privada: %w", err)
	}
	return k.PublicKey().Bytes(), nil
}

// Trancar fecha a privada da conta com um token. O token é a única chave: o
// hash dele, que o hub.db guarda, não abre a caixa.
func Trancar(token, contaID string, privada []byte) ([]byte, error) {
	g, err := gcm([]byte(token), []byte(contaID), rotuloToken)
	if err != nil {
		return nil, err
	}
	n := make([]byte, nonce, nonce+len(privada)+g.Overhead())
	if _, err := rand.Read(n); err != nil {
		return nil, err
	}
	return g.Seal(n, n, privada, []byte(contaID)), nil
}

// Destrancar abre uma caixa de Trancar.
func Destrancar(token, contaID string, caixa []byte) ([]byte, error) {
	if len(caixa) < nonce {
		return nil, ErrNaoAbre
	}
	g, err := gcm([]byte(token), []byte(contaID), rotuloToken)
	if err != nil {
		return nil, err
	}
	return abrir(g, caixa[:nonce], caixa[nonce:], contaID)
}

// Selar fecha a privada da conta para a chave pública de uma pessoa, sem
// precisar dela. Só a privada da pessoa abre.
func Selar(pessoa []byte, contaID string, privada []byte) ([]byte, error) {
	destino, err := ecdh.X25519().NewPublicKey(pessoa)
	if err != nil {
		return nil, fmt.Errorf("cofre: chave pública: %w", err)
	}
	efemera, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	g, err := gcmDoSelo(efemera, destino, efemera.PublicKey(), destino)
	if err != nil {
		return nil, err
	}
	// A chave efêmera é de uso único: o nonce fixo nunca se repete com ela.
	return g.Seal(efemera.PublicKey().Bytes(), make([]byte, nonce), privada, []byte(contaID)), nil
}

// AbrirSelo abre um selo de Selar com a privada da pessoa.
func AbrirSelo(pessoa []byte, contaID string, selo []byte) ([]byte, error) {
	if len(selo) < Tamanho {
		return nil, ErrNaoAbre
	}
	k, err := ecdh.X25519().NewPrivateKey(pessoa)
	if err != nil {
		return nil, fmt.Errorf("cofre: chave privada: %w", err)
	}
	efemera, err := ecdh.X25519().NewPublicKey(selo[:Tamanho])
	if err != nil {
		return nil, ErrNaoAbre
	}
	g, err := gcmDoSelo(k, efemera, efemera, k.PublicKey())
	if err != nil {
		return nil, ErrNaoAbre
	}
	return abrir(g, make([]byte, nonce), selo[Tamanho:], contaID)
}

func gcmDoSelo(minha *ecdh.PrivateKey, outra, efemera, destino *ecdh.PublicKey) (cipher.AEAD, error) {
	segredo, err := minha.ECDH(outra)
	if err != nil {
		return nil, err
	}
	return gcm(segredo, append(efemera.Bytes(), destino.Bytes()...), rotuloSelo)
}

func gcm(segredo, sal []byte, rotulo string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, segredo, sal, rotulo, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func abrir(g cipher.AEAD, n, fechado []byte, contaID string) ([]byte, error) {
	claro, err := g.Open(nil, n, fechado, []byte(contaID))
	if err != nil {
		return nil, ErrNaoAbre
	}
	return claro, nil
}
