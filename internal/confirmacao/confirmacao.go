// Package confirmacao guarda os chats de confirmação automática de cada
// conta: aqueles em que o dono deixou o read_and_confirm ler as novas e
// reagir ✅ sem pedir.
//
// A lista fica no mensagens.db da conta (tabela confirmacao_chats), ao lado
// das posições do log de eventos: é dado da conta, vai junto no backup e sai
// quando a pasta da conta sai. O painel escreve (Marcar/Desmarcar) e a tool
// consulta a cada chamada (Liberado), então mudar no painel vale na hora.
package confirmacao

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

const schema = `
CREATE TABLE IF NOT EXISTS confirmacao_chats (
	chat_jid TEXT PRIMARY KEY,
	em INTEGER NOT NULL
);
`

// preparados lembra os bancos que já têm a tabela.
var preparados sync.Map // *sql.DB → struct{}

func preparar(ctx context.Context, b *mensagens.Banco) (*sql.DB, error) {
	db := b.DB()
	if _, ok := preparados.Load(db); ok {
		return db, nil
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("schema de confirmacao_chats: %w", err)
	}
	preparados.Store(db, struct{}{})
	return db, nil
}

// Liberado diz se o chat está marcado para confirmação automática.
func Liberado(ctx context.Context, b *mensagens.Banco, chatJID string) (bool, error) {
	db, err := preparar(ctx, b)
	if err != nil {
		return false, err
	}
	var x int
	err = db.QueryRowContext(ctx, `SELECT 1 FROM confirmacao_chats WHERE chat_jid = ?`, chatJID).Scan(&x)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Definir marca (ligado) ou desmarca o chat. Marcar de novo não muda nada.
func Definir(ctx context.Context, b *mensagens.Banco, chatJID string, ligado bool) error {
	db, err := preparar(ctx, b)
	if err != nil {
		return err
	}
	if ligado {
		_, err = db.ExecContext(ctx, `INSERT INTO confirmacao_chats (chat_jid, em) VALUES (?, ?) ON CONFLICT(chat_jid) DO NOTHING`,
			chatJID, time.Now().UnixMilli())
	} else {
		_, err = db.ExecContext(ctx, `DELETE FROM confirmacao_chats WHERE chat_jid = ?`, chatJID)
	}
	return err
}

// Listar devolve os chats marcados.
func Listar(ctx context.Context, b *mensagens.Banco) ([]string, error) {
	db, err := preparar(ctx, b)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT chat_jid FROM confirmacao_chats ORDER BY chat_jid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var l []string
	for rows.Next() {
		var j string
		if err := rows.Scan(&j); err != nil {
			return nil, err
		}
		l = append(l, j)
	}
	return l, rows.Err()
}
