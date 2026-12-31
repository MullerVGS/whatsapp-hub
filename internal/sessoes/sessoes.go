// Package sessoes mantém um cliente de WhatsApp por conta pareada.
//
// O cliente fica atrás da interface Cliente para que os testes troquem o
// whatsmeow (ver FabricaWhatsmeow) por um falso (ver Falso). O Gerente cuida do
// pareamento, da reconexão com backoff e do isolamento entre contas.
package sessoes

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Estado resume a sessão de uma conta para o painel.
type Estado struct {
	Pareado   bool
	Conectado bool
}

// Cliente é a conexão de uma conta com o WhatsApp.
//
// Os eventos chegam pelo handler de AoEvento com os tipos de
// go.mau.fi/whatsmeow/types/events (*events.Connected, *events.Disconnected,
// *events.LoggedOut…); o falso emite os mesmos tipos. Só Estado pode ser
// chamado com travas do chamador seguras: os outros métodos podem emitir
// eventos de forma síncrona.
type Cliente interface {
	Estado() Estado
	// Conectar abre a conexão de uma conta já pareada. Conexão já aberta não é erro.
	Conectar(ctx context.Context) error
	// Parear abre uma conexão nova de pareamento para o telefone (só dígitos,
	// com DDI) e devolve o andamento: QRs, o código de 8 caracteres e o fim.
	// O canal é fechado depois do evento com Fim. Cancelar ctx encerra o pareamento.
	Parear(ctx context.Context, telefone string) (<-chan EventoPareamento, error)
	// Desparear desliga o aparelho da conta (logout) e apaga a sessão guardada.
	// A pasta da conta e as mensagens ficam.
	Desparear(ctx context.Context) error
	Desconectar()
	// Fechar desconecta e libera o sessão.db.
	Fechar()
	// AoEvento registra o handler de eventos; chamado uma vez, logo depois de criar.
	AoEvento(func(evt any))
	// Agenda dá o que o store da conta sabe de identidades e nomes.
	Agenda() Agenda

	// Ações de envio. Use pelo Gerente.Usar, que só entrega o cliente
	// conectado. O WhatsApp não devolve evento do próprio envio: quem chama
	// grava o resultado no mensagens.db.

	// EnviarTexto manda um texto ao chat (pessoa por telefone ou LID, ou
	// grupo) e devolve o ID e o horário do servidor.
	EnviarTexto(ctx context.Context, para types.JID, texto string) (Enviada, error)
	// Reagir põe a reação na mensagem id do chat. Reagir de novo substitui e
	// "" remove a reação da conta. remetente é quem mandou a mensagem (vazio
	// = a própria conta); num grupo endereçado por LID precisa ser o LID.
	Reagir(ctx context.Context, chat, remetente types.JID, id, reacao string) error
	// Editar troca o texto de uma mensagem enviada pela conta.
	Editar(ctx context.Context, chat types.JID, id, texto string) error
	// Apagar apaga para todos uma mensagem enviada pela conta.
	Apagar(ctx context.Context, chat types.JID, id string) error
	// GrupoPorLID pergunta ao WhatsApp se o grupo endereça os participantes
	// por LID (então a chave de uma reação leva o LID do remetente).
	GrupoPorLID(ctx context.Context, grupo types.JID) (bool, error)
	// Grupo pergunta ao WhatsApp o nome e a descrição atuais do grupo.
	Grupo(ctx context.Context, grupo types.JID) (DadosGrupo, error)
	// MudarNomeGrupo troca o nome do grupo.
	MudarNomeGrupo(ctx context.Context, grupo types.JID, nome string) error
	// MudarDescricaoGrupo troca a descrição do grupo ("" apaga). atual é o que
	// Grupo devolveu: o WhatsApp exige o ID da descrição anterior.
	MudarDescricaoGrupo(ctx context.Context, grupo types.JID, atual DadosGrupo, descricao string) error
	// MudarFotoGrupo troca a foto do grupo por um JPEG quadrado e devolve o
	// ID da foto nova.
	MudarFotoGrupo(ctx context.Context, grupo types.JID, jpeg []byte) (string, error)
	// FotoGrupoIgual diz se a foto do grupo ainda é a do ID dado.
	FotoGrupoIgual(ctx context.Context, grupo types.JID, id string) (bool, error)
	// EnviarMidia sobe o arquivo (lido em streaming de m.Conteudo) e manda a
	// mensagem de mídia ao chat. Devolve o envio e o que foi subido, para
	// quem chama gravar a mídia no mensagens.db.
	EnviarMidia(ctx context.Context, para types.JID, m MidiaEnvio) (Enviada, Midia, error)
	// BaixarMidia baixa e decifra a mídia de uma mensagem direto no arquivo
	// destino, sem passar o arquivo inteiro pela memória.
	BaixarMidia(ctx context.Context, m Midia, destino Destino) error
}

// DadosGrupo são os dados de um grupo que um membro pode mudar, fora a foto.
type DadosGrupo struct {
	Nome        string
	Descricao   string
	DescricaoID string
}

// Midia é o que o WhatsApp precisa para baixar a mídia de uma mensagem (os
// campos de download guardados no mensagens.db).
type Midia struct {
	// Tipo: image, video, audio, document ou sticker.
	Tipo string
	URL  string
	// DirectPath leva a query (oh, oe, _nc_sid), que assina o caminho na CDN.
	DirectPath    string
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	Tamanho       uint64
}

// Tipos de envio de mídia: como o WhatsApp mostra o arquivo.
const (
	EnvioImagem    = "image"
	EnvioVideo     = "video"
	EnvioVoz       = "audio" // nota de voz (Ogg Opus)
	EnvioDocumento = "document"
)

// MidiaEnvio é um arquivo a enviar.
type MidiaEnvio struct {
	// Tipo: EnvioImagem, EnvioVideo, EnvioVoz ou EnvioDocumento.
	Tipo     string
	Conteudo io.Reader
	Tamanho  int64
	Nome     string
	Mimetype string
	// Legenda vai com imagem, vídeo e documento; a nota de voz não tem.
	Legenda string
	// Segundos e Onda só valem para a nota de voz.
	Segundos uint32
	Onda     []byte
}

// Enviada é o que o WhatsApp devolve de um envio.
type Enviada struct {
	ID string
	// Em é o horário do servidor (o de agora, se ele não informou).
	Em time.Time
}

// Agenda é o que o store da conta sabe de identidades: o próprio número, o
// mapa LID→telefone, os nomes da agenda e os nomes de grupo. A ingestão usa
// para gravar pelo telefone e com nome, e não pelo LID ou só pelo número.
// Os métodos podem ser chamados de dentro do handler de eventos.
type Agenda interface {
	// Proprio é o JID de telefone da conta, sem dispositivo; vazio se não pareada.
	Proprio() types.JID
	// TelefoneDoLID devolve o JID de telefone de um LID, se o mapa já o conhece.
	TelefoneDoLID(ctx context.Context, lid types.JID) (types.JID, bool)
	// LIDDoTelefone devolve o LID de um JID de telefone, se o mapa já o conhece.
	LIDDoTelefone(ctx context.Context, telefone types.JID) (types.JID, bool)
	// MapaLID devolve o mapa inteiro, do usuário LID ao usuário telefone (só dígitos).
	MapaLID(ctx context.Context) (map[string]string, error)
	// Contato devolve os nomes conhecidos de um JID (agenda, comercial, PushName).
	Contato(ctx context.Context, jid types.JID) (types.ContactInfo, bool)
	// Contatos devolve todos os contatos conhecidos.
	Contatos(ctx context.Context) (map[types.JID]types.ContactInfo, error)
	// NomeGrupo pergunta o nome do grupo; vazio se não souber (sem conexão, por exemplo).
	NomeGrupo(ctx context.Context, grupo types.JID) string
}

// Fabrica cria o cliente de uma conta a partir da pasta dela.
type Fabrica func(contaID, pasta string) (Cliente, error)

// FimPareamento diz como um pareamento terminou.
type FimPareamento int

const (
	// FimNenhum: o pareamento continua.
	FimNenhum FimPareamento = iota
	FimSucesso
	// FimExpirou: os QRs acabaram ou o código venceu sem uso.
	FimExpirou
	FimErro
)

// EventoPareamento é um passo do pareamento. Só os campos preenchidos mudam.
type EventoPareamento struct {
	// QR é o texto do QR novo (troca a cada ~20 s).
	QR string
	// Codigo é o código de 8 caracteres para "Conectar com número de telefone".
	Codigo string
	// ErroCodigo diz que o código não saiu; o QR continua valendo.
	ErroCodigo error
	Fim        FimPareamento
	// Erro detalha FimErro.
	Erro error
}

var (
	ErrJaPareado        = errors.New("a conta já está pareada")
	ErrNaoPareado       = errors.New("a conta não está pareada")
	ErrNaoConectado     = errors.New("a conta não está conectada ao WhatsApp")
	ErrTelefoneInvalido = errors.New("telefone inválido: use DDI + DDD + número, só dígitos")
)

// NormalizarTelefone tira tudo que não é dígito e confere o tamanho de um
// número internacional (DDI + número, sem zero na frente).
func NormalizarTelefone(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	t := b.String()
	if len(t) < 10 || len(t) > 15 || strings.HasPrefix(t, "0") {
		return "", ErrTelefoneInvalido
	}
	return t, nil
}

// Erro463 diz se o envio falhou com o erro 463 do WhatsApp: recusa por
// limite de contatos novos, aviso de que a conta está perto de ser barrada.
func Erro463(err error) bool {
	return errors.Is(err, whatsmeow.ErrServerReturnedError) && strings.HasSuffix(err.Error(), " 463")
}

// Destino é onde BaixarMidia escreve e confere a mídia: um *os.File ou um
// cofre.Rascunho, que não deixa o conteúdo em claro no disco.
type Destino interface {
	io.Reader
	io.Writer
	io.Seeker
	io.ReaderAt
	io.WriterAt
	Truncate(tamanho int64) error
	Stat() (os.FileInfo, error)
}
