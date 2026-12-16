package mensagens

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// Contexto devolve a mensagem id do chat e até antes mensagens anteriores e
// depois posteriores a ela no mesmo chat, todas em ordem cronológica.
func (b *Banco) Contexto(ctx context.Context, chatJID, id string, antes, depois int) (anteriores []Mensagem, alvo Mensagem, posteriores []Mensagem, err error) {
	var pk, em int64
	err = b.q.QueryRowContext(ctx, `SELECT pk, timestamp FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, id).Scan(&pk, &em)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Mensagem{}, nil, ErrNaoEncontrado
	}
	if err != nil {
		return nil, Mensagem{}, nil, err
	}
	if alvo, err = b.Mensagem(ctx, chatJID, id); err != nil {
		return nil, Mensagem{}, nil, err
	}
	// O empate no segundo se desfaz pela ordem de gravação (pk).
	if antes > 0 {
		anteriores, err = b.mensagens(ctx, selecaoMensagem+`
			WHERE m.chat_jid = ? AND (m.timestamp < ? OR (m.timestamp = ? AND m.pk < ?))
			ORDER BY m.timestamp DESC, m.pk DESC LIMIT ?`, chatJID, em, em, pk, min(antes, 500))
		if err != nil {
			return nil, Mensagem{}, nil, err
		}
	}
	if depois > 0 {
		posteriores, err = b.mensagens(ctx, selecaoMensagem+`
			WHERE m.chat_jid = ? AND (m.timestamp > ? OR (m.timestamp = ? AND m.pk > ?))
			ORDER BY m.timestamp ASC, m.pk ASC LIMIT ?`, chatJID, em, em, pk, min(depois, 500))
		if err != nil {
			return nil, Mensagem{}, nil, err
		}
		// mensagens inverte a ordem da consulta, pensada para DESC.
		slices.Reverse(posteriores)
	}
	return anteriores, alvo, posteriores, nil
}
