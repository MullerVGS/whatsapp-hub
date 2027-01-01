package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/icone"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// update_group: nome, descrição e ícone de um grupo. Só vai ao WhatsApp o que
// mudou de fato, porque cada troca deixa um aviso na conversa.

// Limites do WhatsApp, em caracteres.
const (
	maxNomeGrupo      = 100
	maxDescricaoGrupo = 2048
)

func registrarGrupo(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsUpdateGroup]{
		Nome: "update_group",
		Descricao: "Change the name, description and/or icon of a WhatsApp group. Only the given fields change. " +
			"The icon is either an emoji drawn on a colored background (icon_emoji, icon_color) or an image, cropped to a " +
			"centered square: exactly one of file_base64, url or file_path (the path from get_media or create_upload_url). " +
			"Everyone in the group sees a notice in the chat for each change; values equal to the current ones are skipped " +
			"and leave no notice. Groups that restrict editing accept changes only from admins.",
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: verdade(true), IdempotentHint: true, OpenWorldHint: verdade(true)},
		Rodar:     s.updateGroup,
	})
}

type argsUpdateGroup struct {
	ChatJID     string  `json:"chat_jid" jsonschema:"JID of the group, e.g. 123456789@g.us (from list_chats)"`
	Name        string  `json:"name,omitempty" jsonschema:"New group name, up to 100 characters; emojis are allowed"`
	Description *string `json:"description,omitempty" jsonschema:"New group description, up to 2048 characters; an empty string removes it"`
	IconEmoji   string  `json:"icon_emoji,omitempty" jsonschema:"A single emoji to draw as the group icon, e.g. 🚨"`
	IconColor   string  `json:"icon_color,omitempty" jsonschema:"Background color for icon_emoji: #RRGGBB or red, orange, yellow, green, teal, blue, purple, pink, brown, gray, black, white. Defaults to gray"`
	FileBase64  string  `json:"file_base64,omitempty" jsonschema:"Icon image in base64 (JPEG, PNG, WebP or GIF)"`
	URL         string  `json:"url,omitempty" jsonschema:"Public http(s) URL of the icon image"`
	FilePath    string  `json:"file_path,omitempty" jsonschema:"Path of the icon image on the server (from get_media or create_upload_url)"`
}

var (
	errNaoGrupo       = errors.New("chat_jid precisa ser o JID de um grupo (termina em @g.us)")
	errNadaAMudar     = errors.New("passe ao menos um: name, description, icon_emoji ou uma imagem (file_base64, url ou file_path)")
	errNomeLongo      = fmt.Errorf("name passa de %d caracteres", maxNomeGrupo)
	errNomeLinha      = errors.New("name precisa ter uma linha só")
	errDescricaoLonga = fmt.Errorf("description passa de %d caracteres", maxDescricaoGrupo)
	errDoisIcones     = errors.New("passe icon_emoji ou uma imagem, não os dois")
	errCorSemEmoji    = errors.New("icon_color vale com icon_emoji: passe os dois")
)

func (s *Servico) updateGroup(ctx context.Context, c *Chamada, in argsUpdateGroup) (*sdk.CallToolResult, error) {
	grupo, err := types.ParseJID(strings.TrimSpace(in.ChatJID))
	if err != nil || grupo.User == "" || grupo.Server != types.GroupServer {
		return nil, errNaoGrupo
	}
	grupo = grupo.ToNonAD()
	c.Chat = grupo.String()
	nome := strings.TrimSpace(in.Name)
	temImagem := strings.TrimSpace(in.FileBase64+in.URL+in.FilePath) != ""
	temEmoji := strings.TrimSpace(in.IconEmoji) != ""
	switch {
	case utf8.RuneCountInString(nome) > maxNomeGrupo:
		return nil, errNomeLongo
	case strings.ContainsAny(nome, "\r\n"):
		return nil, errNomeLinha
	case in.Description != nil && utf8.RuneCountInString(*in.Description) > maxDescricaoGrupo:
		return nil, errDescricaoLonga
	case temEmoji && temImagem:
		return nil, errDoisIcones
	case strings.TrimSpace(in.IconColor) != "" && !temEmoji:
		return nil, errCorSemEmoji
	case nome == "" && in.Description == nil && !temEmoji && !temImagem:
		return nil, errNadaAMudar
	}

	// O ícone fica pronto antes da primeira mudança: um emoji ou arquivo ruim
	// não deixa o grupo pela metade.
	var foto []byte
	switch {
	case temEmoji:
		foto, err = icone.DeEmoji(in.IconEmoji, in.IconColor)
	case temImagem:
		foto, err = s.iconeDeArquivo(ctx, c, grupo, in)
	}
	if err != nil {
		return nil, err
	}

	var mudou, igual []string
	err = s.usarNoChat(ctx, c, "ajuste do grupo", grupo, func(cli sessoes.Cliente) error {
		atual, err := cli.Grupo(ctx, grupo)
		if err != nil {
			return erroGrupo(err)
		}
		// mudar aplica um campo, conta nas métricas e, se falhar, diz o que já mudou.
		mudar := func(campo string, f func() error) error {
			err := f()
			s.contarEnvio(ctx, c, cli, "grupo", grupo, err)
			if err == nil {
				mudou = append(mudou, campo)
				return nil
			}
			err = erroGrupo(err)
			if len(mudou) == 0 {
				return err
			}
			// O erro do whatsmeow pode trazer JID: só os nossos textos saem daqui.
			motivo := "o WhatsApp não completou a troca; tente de novo"
			if errFixo(err) {
				motivo = err.Error()
			}
			return erroAcao{fmt.Errorf("mudou %s, mas não %s: %s", strings.Join(mudou, " e "), campo, motivo)}
		}
		nomeAtual := atual.Nome
		if nome != "" {
			if nome == atual.Nome {
				igual = append(igual, "nome")
			} else if err := mudar("nome", func() error { return cli.MudarNomeGrupo(ctx, grupo, nome) }); err != nil {
				return err
			} else {
				nomeAtual = nome
			}
		}
		// O WhatsApp não devolve evento da própria troca, e a ingestão não troca
		// nome que já tem: sem isto, list_chats ficaria no nome antigo.
		if nomeAtual != "" {
			if err := c.Banco.GravarChat(context.WithoutCancel(ctx), grupo.String(), nomeAtual, time.Time{}); err != nil {
				s.o.Log.Error("mcp: gravar nome do grupo", "conta", c.Conta.ID, "erro", err)
			}
		}
		if in.Description != nil {
			if *in.Description == atual.Descricao {
				igual = append(igual, "descrição")
			} else if err := mudar("descrição", func() error { return cli.MudarDescricaoGrupo(ctx, grupo, atual, *in.Description) }); err != nil {
				return err
			}
		}
		if foto == nil {
			return nil
		}
		if s.mesmoIcone(ctx, c, cli, grupo, foto) {
			igual = append(igual, "ícone")
			return nil
		}
		return mudar("ícone", func() error {
			id, err := cli.MudarFotoGrupo(ctx, grupo, foto)
			if err == nil {
				s.lembrarIcone(ctx, c, grupo, foto, id)
			}
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	txt := "Nada a mudar"
	if len(mudou) > 0 {
		txt = "Grupo atualizado: " + strings.Join(mudou, ", ")
	}
	if len(igual) > 0 {
		txt += " · já estava igual: " + strings.Join(igual, ", ")
	}
	return Texto(txt + " · chat_jid=" + grupo.String()), nil
}

func (s *Servico) iconeDeArquivo(ctx context.Context, c *Chamada, grupo types.JID, in argsUpdateGroup) ([]byte, error) {
	if s.o.Arquivos == nil {
		return nil, errSemArquivos
	}
	// Sem conexão, nem baixa a URL.
	if err := s.usarNoChat(ctx, c, "ajuste do grupo", grupo, func(sessoes.Cliente) error { return nil }); err != nil {
		return nil, err
	}
	a, err := s.o.Arquivos.Abrir(ctx, c.Conta.ID, arquivos.Fonte{
		Base64: in.FileBase64, URL: in.URL, Caminho: in.FilePath, Chave: c.Banco.Chave(),
	})
	if err != nil {
		return nil, err
	}
	defer a.Fechar()
	if err := s.usar(ctx, c, "ajuste do grupo", func(cli sessoes.Cliente) error { return barrarArquivo(ctx, c, cli, a) }); err != nil {
		return nil, err
	}
	return a.Icone()
}

// O último ícone posto pelo hub fica nas preferências da conta como
// "<sha256 do JPEG> <ID da foto no WhatsApp>".
func chaveIcone(grupo types.JID) string { return "icone_grupo:" + grupo.String() }

func marcaIcone(foto []byte) string {
	h := sha256.Sum256(foto)
	return hex.EncodeToString(h[:])
}

// mesmoIcone diz se o grupo ainda está com esta foto. Na dúvida, não: trocar
// de novo só custa um aviso a mais na conversa.
func (s *Servico) mesmoIcone(ctx context.Context, c *Chamada, cli sessoes.Cliente, grupo types.JID, foto []byte) bool {
	v, err := c.Banco.Preferencia(ctx, chaveIcone(grupo))
	if err != nil {
		return false
	}
	marca, id, ok := strings.Cut(v, " ")
	if !ok || id == "" || marca != marcaIcone(foto) {
		return false
	}
	igual, err := cli.FotoGrupoIgual(ctx, grupo, id)
	return err == nil && igual
}

func (s *Servico) lembrarIcone(ctx context.Context, c *Chamada, grupo types.JID, foto []byte, id string) {
	if err := c.Banco.DefinirPreferencia(context.WithoutCancel(ctx), chaveIcone(grupo), marcaIcone(foto)+" "+id); err != nil {
		s.o.Log.Error("mcp: lembrar ícone do grupo", "conta", c.Conta.ID, "erro", err)
	}
}

// erroGrupo traduz as recusas do WhatsApp que o agente pode resolver; as
// outras seguem para usar.
func erroGrupo(err error) error {
	switch {
	case errors.Is(err, whatsmeow.ErrGroupNotFound):
		return erroAcao{errors.New("o WhatsApp não achou esse grupo")}
	case errors.Is(err, whatsmeow.ErrNotInGroup):
		return erroAcao{errors.New("a conta não participa desse grupo")}
	case errors.Is(err, whatsmeow.ErrInvalidImageFormat):
		return erroAcao{errors.New("o WhatsApp recusou a imagem")}
	case errors.Is(err, whatsmeow.ErrIQForbidden), errors.Is(err, whatsmeow.ErrIQNotAuthorized), errors.Is(err, whatsmeow.ErrIQNotAllowed):
		return erroAcao{errors.New("o WhatsApp não deixou: nesse grupo só administradores mudam os dados")}
	case errors.Is(err, whatsmeow.ErrIQNotAcceptable):
		return erroAcao{errors.New("o WhatsApp recusou o valor")}
	case errors.Is(err, whatsmeow.ErrIQRateOverLimit), errors.Is(err, whatsmeow.ErrIQResourceLimit):
		return erroAcao{errors.New("o WhatsApp limitou as mudanças neste momento; espere alguns minutos antes de tentar de novo")}
	}
	return err
}
