package ingestao

import (
	"context"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// GravarEnvio grava no mensagens.db um texto que a conta enviou pelo hub (o
// WhatsApp não devolve evento do próprio envio), marcado via_api. O chat fica
// pelo telefone quando para é um LID conhecido, com o nome que a ingestão
// daria. Devolve o chat_jid gravado.
func GravarEnvio(ctx context.Context, b *mensagens.Banco, ag sessoes.Agenda, para types.JID, e sessoes.Enviada, texto string) (string, error) {
	chat := telefone(ctx, ag, para)
	// O nome pode perguntar ao WhatsApp (grupo): fora da transação.
	nome, err := nomeDoChat(ctx, b, ag, chat, "", "")
	if err != nil {
		return "", err
	}
	m := mensagens.Mensagem{
		ID: e.ID, ChatJID: chat.String(), Texto: texto, Em: e.Em, DeMim: true, ViaAPI: true,
	}
	if p := ag.Proprio(); !p.IsEmpty() {
		m.Remetente = p.String()
	}
	err = b.EmTransacao(ctx, func(tx *mensagens.Banco) error {
		if err := tx.GravarChat(ctx, m.ChatJID, nome, e.Em); err != nil {
			return err
		}
		return tx.GravarMensagem(ctx, m)
	})
	return m.ChatJID, err
}
