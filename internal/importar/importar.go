// Package importar traz uma instância do fork (whatsapp-mcp) para uma conta do
// hub: a sessão do whatsmeow (sem reparear), as conversas no schema novo do
// mensagens.db e os clientes e tokens OAuth. Os arquivos de origem só são
// lidos (o SQLite trabalha sobre cópias), e rodar de novo não duplica nada.
//
// O serviço precisa estar parado durante a importação: a sessão é trocada no
// disco e o hub só a carrega ao subir.
package importar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
)

// Opcoes diz de onde vem a instância e para qual conta ela vai. Arquivo de
// origem vazio pula aquela parte.
type Opcoes struct {
	Contas *contas.Store
	// OAuth recebe os clientes e tokens do oauth.json; obrigatório se OAuthJSON vier.
	OAuth *oauth.Servico
	Email string

	// WhatsappDB é o store do whatsmeow do fork (whatsapp.db).
	WhatsappDB string
	// MessagesDB é o banco de conversas do fork (messages.db).
	MessagesDB string
	// OAuthJSON é o oauth.json do servidor MCP do fork.
	OAuthJSON string

	Log *slog.Logger
}

// Relatorio conta o que a importação leu e gravou.
type Relatorio struct {
	Conta contas.Conta

	// Sessao: "copiada", "já estava" (mesmo dispositivo) ou "" (não pedida).
	Sessao      string
	Dispositivo string

	Chats, ChatsNovos           int
	Mensagens, MensagensNovas   int
	Ignoradas                   int
	ChatsLIDParaTelefone        int
	RemetentesLIDParaTelefone   int
	RemetentesPorTamanho        int
	OAuth                       oauth.Importados
	TempoSessao, TempoMensagens time.Duration
	TempoOAuth, Duracao         time.Duration
}

// String é o relatório para pessoas, sem conteúdo de mensagem.
func (r Relatorio) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "conta %s (%s)\n", r.Conta.ID, r.Conta.Email)
	if r.Sessao != "" {
		fmt.Fprintf(&b, "sessão: %s, dispositivo %s (%s)\n", r.Sessao, mascarar(r.Dispositivo), r.TempoSessao.Round(time.Millisecond))
	}
	fmt.Fprintf(&b, "chats: %d lidos, %d novos (%d do LID para o telefone)\n", r.Chats, r.ChatsNovos, r.ChatsLIDParaTelefone)
	fmt.Fprintf(&b, "mensagens: %d lidas, %d novas, %d ignoradas (%s)\n", r.Mensagens, r.MensagensNovas, r.Ignoradas, r.TempoMensagens.Round(time.Millisecond))
	fmt.Fprintf(&b, "remetentes: %d do LID para o telefone, %d com servidor deduzido pelo tamanho\n", r.RemetentesLIDParaTelefone, r.RemetentesPorTamanho)
	if r.OAuth.JaImportado {
		fmt.Fprintf(&b, "oauth: já estava (conta com OAuth), nada gravado (%s)\n", r.TempoOAuth.Round(time.Millisecond))
	} else {
		fmt.Fprintf(&b, "oauth: %d clientes, %d acessos, %d refreshes, %d vencidos (%s)\n",
			r.OAuth.Clientes, r.OAuth.Acessos, r.OAuth.Refreshes, r.OAuth.Vencidos, r.TempoOAuth.Round(time.Millisecond))
	}
	fmt.Fprintf(&b, "tempo total: %s\n", r.Duracao.Round(time.Millisecond))
	return b.String()
}

// Importar cria (ou reusa) a conta do e-mail e traz a sessão, as conversas e o
// OAuth da instância do fork, nessa ordem. Para no primeiro erro; o relatório
// diz o que já foi feito.
func Importar(ctx context.Context, o Opcoes) (r Relatorio, err error) {
	inicio := time.Now()
	if o.Contas == nil {
		return r, errors.New("importar: Contas é obrigatório")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.WhatsappDB == "" && o.MessagesDB == "" && o.OAuthJSON == "" {
		return r, errors.New("importar: nenhum arquivo de origem")
	}
	if o.OAuthJSON != "" && o.OAuth == nil {
		return r, errors.New("importar: oauth.json sem o serviço OAuth")
	}
	for _, f := range []string{o.WhatsappDB, o.MessagesDB, o.OAuthJSON} {
		if f == "" {
			continue
		}
		if st, err := os.Stat(f); err != nil {
			return r, fmt.Errorf("origem: %w", err)
		} else if !st.Mode().IsRegular() {
			return r, fmt.Errorf("origem: %s não é um arquivo", f)
		}
	}
	defer func() { r.Duracao = time.Since(inicio) }()

	var conta contas.Conta
	conta, err = o.Contas.ObterOuCriar(ctx, o.Email)
	if err != nil {
		return r, fmt.Errorf("conta: %w", err)
	}
	r.Conta = conta
	pasta := o.Contas.Pasta(conta.ID)
	log := o.Log.With("conta", conta.ID)

	// Cópias de trabalho na pasta da conta (mesmo volume, com espaço): a
	// origem só é lida byte a byte.
	trabalho, err := os.MkdirTemp(pasta, ".importando-")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(trabalho)
	whatsappDB, messagesDB := "", ""
	if o.WhatsappDB != "" {
		if whatsappDB, err = instantaneo(o.WhatsappDB, trabalho); err != nil {
			return r, fmt.Errorf("copiar whatsapp.db: %w", err)
		}
	}
	if o.MessagesDB != "" {
		if messagesDB, err = instantaneo(o.MessagesDB, trabalho); err != nil {
			return r, fmt.Errorf("copiar messages.db: %w", err)
		}
	}

	// A identidade do fork (número próprio, mapa LID e contatos) também ajuda a
	// completar os remetentes, que o fork guardava sem servidor.
	id := identidade{}
	if whatsappDB != "" {
		t := time.Now()
		id, err = lerIdentidade(ctx, whatsappDB)
		if err != nil {
			return r, fmt.Errorf("sessão: %w", err)
		}
		r.Dispositivo = id.dispositivo.String()
		r.Sessao, err = copiarSessao(ctx, whatsappDB, pasta, id)
		r.TempoSessao = time.Since(t)
		if err != nil {
			return r, fmt.Errorf("sessão: %w", err)
		}
		log.Info("sessão importada", "situacao", r.Sessao, "ms", r.TempoSessao.Milliseconds())
	}

	if messagesDB != "" {
		t := time.Now()
		b, err := mensagens.Abrir(pasta)
		if err == nil && b.Cifrado() {
			b.Fechar()
			err = errors.New("a conta é cifrada: a importação do fork não grava nela")
		}
		if err != nil {
			return r, fmt.Errorf("mensagens: %w", err)
		}
		err = importarMensagens(ctx, messagesDB, b, id, &r)
		r.TempoMensagens = time.Since(t)
		if cerr := b.Fechar(); err == nil {
			err = cerr
		}
		if err != nil {
			return r, fmt.Errorf("mensagens: %w", err)
		}
		log.Info("mensagens importadas", "chats", r.Chats, "chats_novos", r.ChatsNovos,
			"mensagens", r.Mensagens, "novas", r.MensagensNovas, "ignoradas", r.Ignoradas,
			"ms", r.TempoMensagens.Milliseconds())
	}

	if o.OAuthJSON != "" {
		t := time.Now()
		f, err := os.Open(o.OAuthJSON)
		if err != nil {
			return r, fmt.Errorf("oauth: %w", err)
		}
		r.OAuth, err = o.OAuth.ImportarOAuthJSON(ctx, conta.ID, f)
		f.Close()
		r.TempoOAuth = time.Since(t)
		if err != nil {
			return r, fmt.Errorf("oauth: %w", err)
		}
		log.Info("oauth importado", "clientes", r.OAuth.Clientes, "acessos", r.OAuth.Acessos,
			"refreshes", r.OAuth.Refreshes, "vencidos", r.OAuth.Vencidos, "ja_estava", r.OAuth.JaImportado)
	}
	return r, nil
}

// mascarar esconde o número do dispositivo, menos os 4 últimos dígitos.
func mascarar(jid string) string {
	user, resto, _ := strings.Cut(jid, "@")
	num, disp, temDisp := strings.Cut(user, ":")
	if len(num) > 4 {
		num = "…" + num[len(num)-4:]
	}
	if temDisp {
		num += ":" + disp
	}
	if resto != "" {
		num += "@" + resto
	}
	return num
}
