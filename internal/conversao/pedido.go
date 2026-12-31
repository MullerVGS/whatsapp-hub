package conversao

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// O comando `whatsapp-hub cifrar` roda em outro processo, no mesmo container, e
// a conversão precisa do serviço: os dois conversam por arquivos em
// DATA_DIR/pedidos, que só o usuário do serviço lê.
const (
	pastaPedidos   = "pedidos"
	validadePedido = 30 * time.Second
)

// Pedido é o que o comando pede.
type Pedido struct {
	Acao  string `json:"acao"` // estado, cifrar, desfazer ou encerrar
	Conta string `json:"conta,omitempty"`
}

type resposta struct {
	Texto string `json:"texto"`
	Erro  string `json:"erro,omitempty"`
}

// Pedir manda o pedido ao serviço no ar e espera a resposta.
func Pedir(ctx context.Context, dataDir string, p Pedido) (string, error) {
	pasta := filepath.Join(dataDir, pastaPedidos)
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	base := filepath.Join(pasta, rand.Text())
	pedido, resp := base+".pedido", base+".resposta"
	defer os.Remove(pedido)
	defer os.Remove(resp)
	if err := gravar(pedido, b); err != nil {
		return "", err
	}
	aceite := time.After(validadePedido)
	for {
		if b, err := os.ReadFile(resp); err == nil {
			var r resposta
			if err := json.Unmarshal(b, &r); err != nil {
				return "", err
			}
			if r.Erro != "" {
				return r.Texto, errors.New(r.Erro)
			}
			return r.Texto, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-aceite:
			if _, err := os.Stat(pedido); err == nil {
				return "", errors.New("o serviço não pegou o pedido: ele está no ar?")
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func gravar(caminho string, b []byte) error {
	if err := os.WriteFile(caminho+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(caminho+".tmp", caminho)
}

// velho diz se quem pediu já desistiu: o pedido é de antes de o serviço subir.
func velho(caminho string) bool {
	i, err := os.Stat(caminho)
	return err == nil && time.Since(i.ModTime()) > validadePedido
}

// Atender executa os pedidos, um por vez, até ctx acabar.
func (s *Servico) Atender(ctx context.Context) {
	pasta := filepath.Join(s.Contas.Dir(), pastaPedidos)
	sobras, _ := filepath.Glob(filepath.Join(pasta, "*"))
	for _, c := range sobras {
		if velho(c) {
			_ = os.Remove(c)
		}
	}
	for {
		l, _ := filepath.Glob(filepath.Join(pasta, "*.pedido"))
		for _, c := range l {
			b, err := os.ReadFile(c)
			_ = os.Remove(c)
			if err != nil {
				continue
			}
			var p Pedido
			var r resposta
			if err := json.Unmarshal(b, &p); err != nil {
				r.Erro = "pedido inválido"
			} else if r.Texto, err = s.executar(ctx, p); err != nil {
				r.Erro = err.Error()
			}
			b, _ = json.Marshal(r)
			if err := gravar(strings.TrimSuffix(c, ".pedido")+".resposta", b); err != nil {
				s.Log.Error("responder ao pedido", "erro", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Servico) executar(ctx context.Context, p Pedido) (string, error) {
	if p.Acao == "estado" {
		return s.Estado(ctx)
	}
	lista, err := s.Contas.Listar(ctx)
	if err != nil {
		return "", err
	}
	existe := false
	for _, c := range lista {
		existe = existe || c.ID == p.Conta
	}
	if !existe {
		return "", errors.New("conta desconhecida")
	}
	switch p.Acao {
	case "cifrar", "desfazer":
		f := s.Cifrar
		if p.Acao == "desfazer" {
			f = s.Desfazer
		}
		r, err := f(ctx, p.Conta)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%d mensagens conferidas uma a uma, %d conversas, %d arquivos. Cópia em %s com a conta no ar; %s fora do ar.",
			r.Mensagens, r.Conversas, r.Arquivos, r.Copia.Round(time.Second), r.Fora.Round(100*time.Millisecond)), nil
	case "encerrar":
		n, err := s.Encerrar(ctx, p.Conta)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Transição encerrada; %d conector(es) sem a chave precisam reconectar.", n), nil
	}
	return "", errors.New("ação desconhecida")
}
