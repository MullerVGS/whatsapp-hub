// Package sessoes mantém um cliente de WhatsApp por conta pareada.
//
// O cliente fica atrás da interface Cliente para que os testes troquem o
// whatsmeow por um falso (ver Falso). O gerente, o pareamento e a reconexão
// chegam no ticket 03.
package sessoes

import "context"

// Estado resume a sessão de uma conta para o painel.
type Estado struct {
	Pareado   bool
	Conectado bool
}

// Cliente é a conexão de uma conta com o WhatsApp.
type Cliente interface {
	Estado() Estado
	Conectar(ctx context.Context) error
	Desconectar()
}

// Fabrica cria o cliente de uma conta a partir da pasta dela.
type Fabrica func(contaID, pasta string) (Cliente, error)
