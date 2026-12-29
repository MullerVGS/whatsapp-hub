package ingestao

import (
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// desembrulhar tira os envelopes que escondem o conteúdo: enviada por outro
// aparelho, efêmera, view once, documento com legenda e edição. As mensagens
// ao vivo já chegam quase todas abertas pelo whatsmeow; as do histórico, não.
func desembrulhar(msg *waE2E.Message) *waE2E.Message {
	for range 8 {
		var dentro *waE2E.Message
		switch {
		case msg.GetDeviceSentMessage().GetMessage() != nil:
			dentro = msg.GetDeviceSentMessage().GetMessage()
		case msg.GetEphemeralMessage().GetMessage() != nil:
			dentro = msg.GetEphemeralMessage().GetMessage()
		case msg.GetViewOnceMessage().GetMessage() != nil:
			dentro = msg.GetViewOnceMessage().GetMessage()
		case msg.GetViewOnceMessageV2().GetMessage() != nil:
			dentro = msg.GetViewOnceMessageV2().GetMessage()
		case msg.GetViewOnceMessageV2Extension().GetMessage() != nil:
			dentro = msg.GetViewOnceMessageV2Extension().GetMessage()
		case msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
			dentro = msg.GetDocumentWithCaptionMessage().GetMessage()
		case msg.GetEditedMessage().GetMessage() != nil:
			dentro = msg.GetEditedMessage().GetMessage()
		default:
			return msg
		}
		msg = dentro
	}
	return msg
}

// midiaBaixavel são os campos comuns às mensagens de mídia do waE2E.
type midiaBaixavel interface {
	GetURL() string
	GetDirectPath() string
	GetMediaKey() []byte
	GetFileSHA256() []byte
	GetFileEncSHA256() []byte
	GetFileLength() uint64
	GetMimetype() string
}

func novaMidia(tipo, arquivo string, m midiaBaixavel) *mensagens.Midia {
	dp := m.GetDirectPath()
	if dp == "" {
		dp = caminhoDaURL(m.GetURL())
	}
	return &mensagens.Midia{
		Tipo: tipo, Arquivo: arquivo, Mimetype: m.GetMimetype(),
		URL: m.GetURL(), DirectPath: dp, MediaKey: m.GetMediaKey(),
		FileSHA256: m.GetFileSHA256(), FileEncSHA256: m.GetFileEncSHA256(), Tamanho: m.GetFileLength(),
	}
}

// extrair devolve o texto (ou a legenda) e a mídia da mensagem.
func extrair(msg *waE2E.Message) (string, *mensagens.Midia) {
	if msg == nil {
		return "", nil
	}
	msg = desembrulhar(msg)
	switch {
	case msg.GetConversation() != "":
		return msg.GetConversation(), nil
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetText(), nil
	case msg.GetImageMessage() != nil:
		m := msg.GetImageMessage()
		return m.GetCaption(), novaMidia("image", "", m)
	case msg.GetVideoMessage() != nil:
		m := msg.GetVideoMessage()
		return m.GetCaption(), novaMidia("video", "", m)
	case msg.GetPtvMessage() != nil:
		m := msg.GetPtvMessage()
		return m.GetCaption(), novaMidia("video", "", m)
	case msg.GetAudioMessage() != nil:
		m := msg.GetAudioMessage()
		md := novaMidia("audio", "", m)
		md.Voz, md.Segundos = m.GetPTT(), m.GetSeconds()
		return "", md
	case msg.GetDocumentMessage() != nil:
		m := msg.GetDocumentMessage()
		nome := m.GetFileName()
		if nome == "" {
			nome = m.GetTitle()
		}
		return m.GetCaption(), novaMidia("document", nome, m)
	case msg.GetStickerMessage() != nil:
		return "", novaMidia("sticker", "", msg.GetStickerMessage())
	}
	return "", nil
}

// caminhoDaURL tira o caminho de uma URL da CDN do WhatsApp quando a mensagem
// não trouxe o DirectPath. A query (oh, oe, _nc_sid) assina o caminho e fica.
func caminhoDaURL(url string) string {
	_, depois, ok := strings.Cut(url, ".net/")
	if !ok {
		return ""
	}
	return "/" + depois
}
