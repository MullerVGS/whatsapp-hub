package sessoes

import (
	"context"
	"sync"
)

// Falso é um Cliente em memória para testes.
type Falso struct {
	mu     sync.Mutex
	estado Estado
}

// FabricaFalsa devolve uma Fabrica que cria clientes Falso.
func FabricaFalsa() Fabrica {
	return func(string, string) (Cliente, error) { return &Falso{}, nil }
}

func (f *Falso) Estado() Estado {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.estado
}

func (f *Falso) Conectar(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.estado.Conectado = f.estado.Pareado
	return nil
}

func (f *Falso) Desconectar() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.estado.Conectado = false
}
