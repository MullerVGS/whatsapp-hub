package cofre

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
)

// Epoca é uma chave de conteúdo da conta. O hub sorteia uma por dia (e a cada
// reinício), usa enquanto ela está na memória e guarda só o selo dela para a
// chave pública da conta: consegue gravar e não consegue reler.
type Epoca struct {
	ID uint32
	g  cipher.AEAD
}

const (
	cabecalhoCaixa = 4 + nonce
	rotuloEpoca    = "whatsapp-hub epoca v1"
)

// NovaChaveDeEpoca sorteia a chave de uma época e a sela para a conta.
func NovaChaveDeEpoca(publica []byte, contaID string) (chave, selo []byte, err error) {
	chave = make([]byte, 32)
	if _, err := rand.Read(chave); err != nil {
		return nil, nil, err
	}
	selo, err = Selar(publica, "epoca:"+contaID, chave)
	return chave, selo, err
}

// AbrirChaveDeEpoca abre o selo de uma época com a privada da conta.
func AbrirChaveDeEpoca(privada []byte, contaID string, selo []byte) ([]byte, error) {
	return AbrirSelo(privada, "epoca:"+contaID, selo)
}

// NovaEpoca monta a época id com a chave dela.
func NovaEpoca(id uint32, chave []byte) (Epoca, error) {
	if len(chave) != 32 {
		return Epoca{}, errors.New("cofre: chave de época inválida")
	}
	g, err := gcm(chave, nil, rotuloEpoca)
	return Epoca{ID: id, g: g}, err
}

// Fechar devolve a caixa: época, nonce e conteúdo cifrado. O rótulo diz o que
// é e de quem é (tipo e ID da mensagem): a caixa não abre em outro lugar.
func (e Epoca) Fechar(rotulo string, claro []byte) ([]byte, error) {
	c := make([]byte, cabecalhoCaixa, cabecalhoCaixa+len(claro)+e.g.Overhead())
	binary.BigEndian.PutUint32(c, e.ID)
	if _, err := rand.Read(c[4:]); err != nil {
		return nil, err
	}
	return e.g.Seal(c, c[4:cabecalhoCaixa], claro, []byte(rotulo)), nil
}

// Abrir abre uma caixa desta época.
func (e Epoca) Abrir(rotulo string, caixa []byte) ([]byte, error) {
	id, ok := EpocaDaCaixa(caixa)
	if !ok || id != e.ID {
		return nil, ErrNaoAbre
	}
	claro, err := e.g.Open(nil, caixa[4:cabecalhoCaixa], caixa[cabecalhoCaixa:], []byte(rotulo))
	if err != nil {
		return nil, ErrNaoAbre
	}
	return claro, nil
}

// EpocaDaCaixa diz com que época a caixa foi fechada.
func EpocaDaCaixa(caixa []byte) (uint32, bool) {
	if len(caixa) < cabecalhoCaixa {
		return 0, false
	}
	return binary.BigEndian.Uint32(caixa), true
}
