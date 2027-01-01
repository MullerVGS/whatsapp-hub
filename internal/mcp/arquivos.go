package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Arquivos: get_media, send_file e create_upload_url, com os nomes e
// parâmetros do fork. A mídia fica no store da conta (pacote arquivos) e os
// links saem pelo endereço por onde o pedido chegou.

// maxImagemNaMemoria: imagem maior que isso volta como arquivo, sem decodificar.
const maxImagemNaMemoria = 64 << 20

func registrarArquivos(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsGetMedia]{
		Nome: "get_media",
		Descricao: "Download the media of a WhatsApp message. Images come back as image content (reduced to " +
			"1568 px / 1 MB when larger); documents, audio and video (or the original image with as_file=true) " +
			"as JSON with filename, mimetype, size_bytes, path, download_url (temporary HTTPS link, 30 min, no " +
			"login: curl -o name '<download_url>') and content_base64 up to 15 MB. Audio also brings transcription, " +
			"the spoken text; when it is not ready in time, note says so and a later call has it. path can be passed to " +
			"send_file(file_path=...) to forward the file.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: verdade(false), IdempotentHint: true, OpenWorldHint: verdade(true)},
		Padroes:   map[string]any{"as_file": false, "include_content": true},
		Rodar:     s.getMedia,
	})
	adicionar(s, srv, Ferramenta[argsSendFile]{
		Nome: "send_file",
		Descricao: "Send a file to a person or group. Give exactly one of: file_base64 (up to 25 MB), url " +
			"(public http(s), up to 2 GB) or file_path (the path from get_media or the file_path of an upload " +
			"to create_upload_url, up to 2 GB). JPEG/PNG/WebP/GIF go as photos, MP4 as video, Ogg Opus as a " +
			"voice note (up to 16 MB); the rest, and anything bigger, as a document. Returns message_id and chat_jid.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(false), IdempotentHint: false, OpenWorldHint: verdade(true)},
		Padroes:   map[string]any{"as_document": false},
		Rodar:     s.sendFile,
	})
	adicionar(s, srv, Ferramenta[argsCreateUpload]{
		Nome: "create_upload_url",
		Descricao: "Create a temporary single-use HTTPS link to upload a file (up to 2 GB) too big for " +
			"send_file's file_base64. Upload the raw file with curl -sS --fail-with-body -T ./file.pdf " +
			"'<upload_url>' (PUT; POST with the raw body also works). The JSON answer has file_path: pass it to " +
			"send_file(recipient, file_path=...). The link expires in 30 minutes; uploads are kept for 6 hours.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(false), IdempotentHint: false, OpenWorldHint: verdade(false)},
		Rodar:     s.createUploadURL,
	})
}

type argsGetMedia struct {
	MessageID      string `json:"message_id" jsonschema:"ID of the message (shown as [id …] by list_messages)"`
	ChatJID        string `json:"chat_jid,omitempty" jsonschema:"JID of the conversation; optional, found from the message_id when omitted"`
	AsFile         bool   `json:"as_file,omitempty" jsonschema:"Return images as the original file (JSON with base64 and download_url) instead of image content"`
	IncludeContent bool   `json:"include_content,omitempty" jsonschema:"Include content_base64; false returns only metadata and download_url"`
}

type argsSendFile struct {
	Recipient  string `json:"recipient" jsonschema:"Phone number with country code (no + or symbols) or a JID (person, or group ...@g.us)"`
	FileBase64 string `json:"file_base64,omitempty" jsonschema:"The file content in base64 (a data:...;base64, prefix is accepted)"`
	URL        string `json:"url,omitempty" jsonschema:"Public http(s) URL of the file"`
	FilePath   string `json:"file_path,omitempty" jsonschema:"Path of a file on the server (from get_media or create_upload_url)"`
	Filename   string `json:"filename,omitempty" jsonschema:"Name shown to the recipient, e.g. contrato.pdf; defaults to the URL/path name. The type comes from its extension, else from the content"`
	Caption    string `json:"caption,omitempty" jsonschema:"Optional text sent with the file"`
	AsDocument bool   `json:"as_document,omitempty" jsonschema:"Send images, videos and audio as a document (original file, no compression)"`
}

type argsCreateUpload struct {
	Filename string `json:"filename,omitempty" jsonschema:"Name of the file, e.g. relatorio.pdf (shown to the recipient; can be changed in send_file)"`
}

var (
	errSemArquivos   = errors.New("arquivos indisponíveis neste servidor")
	errSemMidia      = errors.New("a mensagem não tem mídia")
	errSemDownload   = errors.New("a mensagem não guardou os dados de download da mídia")
	errGuardarMidia  = errors.New("erro ao guardar a mídia no servidor")
	errMidiaExpirada = errors.New("a mídia não está mais nos servidores do WhatsApp")
)

// respostaMidia é o JSON do get_media para arquivo (as chaves do fork).
type respostaMidia struct {
	Success              bool   `json:"success"`
	MessageID            string `json:"message_id"`
	ChatJID              string `json:"chat_jid"`
	Type                 string `json:"type"`
	Filename             string `json:"filename"`
	Mimetype             string `json:"mimetype"`
	SizeBytes            int64  `json:"size_bytes"`
	Path                 string `json:"path"`
	DownloadURL          string `json:"download_url,omitempty"`
	DownloadURLExpiresAt string `json:"download_url_expires_at,omitempty"`
	ContentBase64        string `json:"content_base64,omitempty"`
	ContentOmitted       string `json:"content_omitted,omitempty"`
	Note                 string `json:"note,omitempty"`
	Transcription        string `json:"transcription,omitempty"`
}

func jsonTexto(v any) (*sdk.CallToolResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, errors.New("erro interno ao montar a resposta")
	}
	return Texto(string(b)), nil
}

// esperaTranscricao é quanto o get_media segura a resposta pelo texto do áudio.
const esperaTranscricao = 25 * time.Second

func (s *Servico) transcricao(ctx context.Context, c *Chamada, m mensagens.Mensagem, g arquivos.Guardado) (texto, nota string) {
	m, err := s.o.Transcricao.Pedir(ctx, c.Conta.ID, c.Banco, m, esperaTranscricao,
		func() (io.ReadCloser, error) { return g.Abrir() })
	t := m.Transcricao
	switch {
	case err != nil || t == nil || t.Estado == mensagens.TranscricaoFalhou:
		if err != nil {
			s.o.Log.Warn("mcp: pedir transcrição", "conta", c.Conta.ID, "erro", err)
		}
		return "", "não foi possível transcrever este áudio"
	case t.Estado == mensagens.TranscricaoPendente:
		return "", "a transcrição ainda não está pronta; chame get_media de novo daqui a pouco"
	case t.Texto == "":
		return "", "o áudio não tem fala"
	}
	return t.Texto, ""
}

func (s *Servico) getMedia(ctx context.Context, c *Chamada, in argsGetMedia) (*sdk.CallToolResult, error) {
	if s.o.Arquivos == nil {
		return nil, errSemArquivos
	}
	m, _, err := alvo(ctx, c, in.MessageID, in.ChatJID)
	if err != nil {
		return nil, err
	}
	if m.Midia == nil || m.Midia.Tipo == "" {
		return nil, errSemMidia
	}
	md := *m.Midia
	nome := arquivos.NomeDaMidia(md.Tipo, md.Arquivo, md.Mimetype)
	var errBaixar error
	g, err := s.o.Arquivos.Midia(c.Conta.ID, c.Banco.Chave(), m.ChatJID, m.ID, nome, func(f sessoes.Destino) error {
		if (md.DirectPath == "" && md.URL == "") || len(md.MediaKey) == 0 || len(md.FileSHA256) == 0 || len(md.FileEncSHA256) == 0 {
			errBaixar = errSemDownload
			return errBaixar
		}
		errBaixar = s.usar(ctx, c, "download da mídia", func(cli sessoes.Cliente) error {
			err := cli.BaixarMidia(ctx, sessoes.Midia{
				Tipo: md.Tipo, URL: md.URL, DirectPath: md.DirectPath, MediaKey: md.MediaKey,
				FileSHA256: md.FileSHA256, FileEncSHA256: md.FileEncSHA256, Tamanho: md.Tamanho,
			}, f)
			if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
				return erroAcao{errMidiaExpirada}
			}
			return err
		})
		return errBaixar
	})
	if err != nil {
		if errBaixar != nil {
			return nil, errBaixar
		}
		// Erro de disco: o caminho leva o chat, que não vai para o agente.
		s.o.Log.Error("mcp: guardar mídia", "conta", c.Conta.ID, "tipo_erro", fmt.Sprintf("%T", err))
		return nil, errGuardarMidia
	}
	var nota string
	if (md.Tipo == "image" || md.Tipo == "sticker") && !in.AsFile && g.Tamanho <= maxImagemNaMemoria {
		dados, err := g.Ler()
		if err != nil {
			return nil, errGuardarMidia
		}
		img, err := arquivos.ReduzirImagem(dados)
		if err == nil {
			legenda := fmt.Sprintf("imagem %s (%d bytes) da mensagem %s em %s; path %s (as_file=true devolve o arquivo original, base64 e download_url)",
				nome, len(dados), m.ID, m.ChatJID, g.Rel)
			if img.Nota != "" {
				legenda += "; " + img.Nota
			}
			return &sdk.CallToolResult{Content: []sdk.Content{
				&sdk.TextContent{Text: legenda},
				&sdk.ImageContent{Data: img.Dados, MIMEType: img.Mime},
			}}, nil
		}
		nota = "a imagem não pôde ser aberta para mostrar; segue como arquivo"
	}

	mime := strings.TrimSpace(md.Mimetype)
	if mime == "" {
		inicio := make([]byte, 512)
		if f, err := g.Abrir(); err == nil {
			n, _ := io.ReadFull(f, inicio)
			inicio = inicio[:n]
			f.Close()
		}
		mime = arquivos.MimeDe(nome, inicio)
	}
	r := respostaMidia{
		Success: true, MessageID: m.ID, ChatJID: m.ChatJID, Type: md.Tipo, Filename: nome,
		Mimetype: mime, SizeBytes: g.Tamanho, Path: g.Rel, Note: nota,
	}
	if md.Tipo == "audio" && s.o.Transcricao != nil {
		r.Transcription, r.Note = s.transcricao(ctx, c, m, g)
	}
	if c.Base != "" {
		if u, exp, err := s.o.Arquivos.LinkDownload(c.Base, c.Conta.ID, g, nome); err == nil {
			r.DownloadURL, r.DownloadURLExpiresAt = u, exp
		}
	}
	if in.IncludeContent {
		if g.Tamanho > s.o.Arquivos.MaxConteudo() {
			r.ContentOmitted = fmt.Sprintf("o arquivo tem %d bytes, acima do limite de %d para conteúdo em base64; "+
				"baixe pelo download_url (curl -o arquivo '<download_url>') ou encaminhe com send_file(file_path=path)",
				g.Tamanho, s.o.Arquivos.MaxConteudo())
		} else {
			dados, err := g.Ler()
			if err != nil {
				return nil, errGuardarMidia
			}
			r.ContentBase64 = base64.StdEncoding.EncodeToString(dados)
		}
	}
	return jsonTexto(r)
}

var nomesDoTipo = map[string]string{
	sessoes.EnvioImagem: "foto", sessoes.EnvioVideo: "vídeo", sessoes.EnvioVoz: "nota de voz", sessoes.EnvioDocumento: "documento",
}

func (s *Servico) sendFile(ctx context.Context, c *Chamada, in argsSendFile) (*sdk.CallToolResult, error) {
	if s.o.Arquivos == nil {
		return nil, errSemArquivos
	}
	para, err := destinatario(in.Recipient)
	if err != nil {
		return nil, err
	}
	c.Chat = para.String()
	// Sem conexão, nem baixa a URL.
	if err := s.usarNoChat(ctx, c, "envio do arquivo", para, func(sessoes.Cliente) error { return nil }); err != nil {
		return nil, err
	}
	a, err := s.o.Arquivos.Abrir(ctx, c.Conta.ID, arquivos.Fonte{
		Base64: in.FileBase64, URL: in.URL, Caminho: in.FilePath, Nome: in.Filename,
		Chave: c.Banco.Chave(),
	})
	if err != nil {
		return nil, err
	}
	defer a.Fechar()
	env, conteudo, err := a.Envio(in.AsDocument, in.Caption)
	if err != nil {
		return nil, err
	}
	defer conteudo.Close()

	var enviada sessoes.Enviada
	var chat string
	var errGravar error
	var md *mensagens.Midia
	err = s.usarNoChat(ctx, c, "envio do arquivo", para, func(cli sessoes.Cliente) error {
		if err := barrarArquivo(ctx, c, cli, a); err != nil {
			return err
		}
		e, sub, err := cli.EnviarMidia(ctx, para, env)
		s.contarEnvio(ctx, c, cli, "midia", para, err)
		if err != nil {
			return err
		}
		enviada = e
		md = &mensagens.Midia{
			Tipo: env.Tipo, Mimetype: env.Mimetype, URL: sub.URL, DirectPath: sub.DirectPath, MediaKey: sub.MediaKey,
			FileSHA256: sub.FileSHA256, FileEncSHA256: sub.FileEncSHA256, Tamanho: uint64(env.Tamanho),
		}
		if env.Tipo == sessoes.EnvioDocumento {
			md.Arquivo = env.Nome
		}
		chat, errGravar = ingestao.GravarEnvioMidia(context.WithoutCancel(ctx), c.Banco, cli.Agenda(), para, e, env.Legenda, md)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if errGravar != nil {
		s.o.Log.Error("mcp: gravar envio de arquivo", "conta", c.Conta.ID, "erro", errGravar)
		chat = para.String()
	} else {
		s.o.Eventos.MensagemAoVivo(ctx, c.Conta.ID, mensagens.Mensagem{ChatJID: chat, ID: enviada.ID, Texto: env.Legenda, Midia: md})
	}
	c.Chat = chat
	txt := fmt.Sprintf("Arquivo enviado como %s · message_id=%s · chat_jid=%s · filename=%s · mimetype=%s · size_bytes=%d",
		nomesDoTipo[env.Tipo], enviada.ID, chat, env.Nome, env.Mimetype, env.Tamanho)
	if env.Tipo == sessoes.EnvioVoz && strings.TrimSpace(in.Caption) != "" {
		txt += " (a nota de voz não leva legenda: a caption não foi enviada)"
	}
	if errGravar != nil {
		txt += " (não ficou gravado no histórico local)"
	}
	return Texto(txt), nil
}

func (s *Servico) createUploadURL(ctx context.Context, c *Chamada, in argsCreateUpload) (*sdk.CallToolResult, error) {
	if s.o.Arquivos == nil || c.Base == "" {
		return nil, errSemArquivos
	}
	up, err := s.o.Arquivos.LinkUpload(c.Base, c.Conta.ID, c.Banco.Chave(), in.Filename)
	if err != nil {
		return nil, err
	}
	return jsonTexto(map[string]any{
		"success":    true,
		"upload_url": up.URL,
		"method":     "PUT",
		"expires_at": up.Expira,
		"max_bytes":  up.MaxBytes,
		"how_to": fmt.Sprintf("curl -sS --fail-with-body -T <arquivo local> '<upload_url>' (corpo cru, uso único). "+
			"A resposta JSON traz file_path; depois chame send_file(recipient, file_path=...). "+
			"O arquivo recebido fica guardado por %d h.", int(up.Guarda.Hours())),
	})
}
