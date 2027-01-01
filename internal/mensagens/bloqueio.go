package mensagens

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Conversas bloqueadas para agentes: o dono marca no painel (chats.bloqueada).
// Elas continuam recebendo mensagens; só o que passa por ParaAgentes não as lê.

// ErrBloqueada: o dono bloqueou a conversa para agentes.
var ErrBloqueada = errors.New("conversa bloqueada para agentes")

// semBloqueadas é o filtro das consultas sobre messages m. mensagens ainda
// recusa a linha que escapar dele.
const semBloqueadas = "m.chat_jid NOT IN (SELECT jid FROM chats WHERE bloqueada = 1)"

// ParaAgentes devolve uma cópia do banco que não lê conversa bloqueada: listas
// e buscas as pulam, e pedir uma mensagem delas dá ErrBloqueada.
func (b *Banco) ParaAgentes() *Banco {
	c := *b
	c.paraAgentes = true
	return &c
}

// visiveis junta semBloqueadas ao filtro quando quem lê é um agente.
func (b *Banco) visiveis(where []string) []string {
	if b.paraAgentes {
		return append(where, semBloqueadas)
	}
	return where
}

// DefinirBloqueada bloqueia ou desbloqueia a conversa para agentes;
// ErrNaoEncontrado se a conta não a tem.
func (b *Banco) DefinirBloqueada(ctx context.Context, chatJID string, bloqueada bool) error {
	r, err := b.q.ExecContext(ctx, `UPDATE chats SET bloqueada = ? WHERE jid = ?`, bloqueada, chatJID)
	return conferirAfetadas(r, err)
}

// Bloqueada diz se a conversa está bloqueada para agentes. Um telefone do
// Brasil vale com e sem o nono dígito: o WhatsApp guarda um dos dois.
func (b *Banco) Bloqueada(ctx context.Context, chatJID string) (bool, error) {
	outro := chatJID
	if u, ok := strings.CutSuffix(chatJID, "@s.whatsapp.net"); ok && strings.HasPrefix(u, "55") {
		switch {
		case len(u) == 12:
			outro = u[:4] + "9" + u[4:] + "@s.whatsapp.net"
		case len(u) == 13 && u[4] == '9':
			outro = u[:4] + u[5:] + "@s.whatsapp.net"
		}
	}
	var sim bool
	err := b.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chats WHERE bloqueada = 1 AND jid IN (?, ?))`, chatJID, outro).Scan(&sim)
	return sim, err
}

// Bloqueadas devolve os JIDs das conversas bloqueadas.
func (b *Banco) Bloqueadas(ctx context.Context) ([]string, error) {
	rows, err := b.q.QueryContext(ctx, `SELECT jid FROM chats WHERE bloqueada = 1 ORDER BY jid`)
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

func migrarBloqueio(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('chats') WHERE name = 'bloqueada'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := db.Exec(`ALTER TABLE chats ADD COLUMN bloqueada INTEGER NOT NULL DEFAULT 0`)
	return err
}
