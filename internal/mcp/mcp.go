// Package mcp serve as tools do hub por MCP em /mcp: Streamable HTTP pelo
// go-sdk oficial, sem estado de sessão (cada POST vale sozinho, como o
// ChatGPT usa, abrindo sessão nova e mandando server/discover antes).
//
// A conta vem do token OAuth (ticket 18), nunca do endereço nem do
// Remote-Email. Cada chamada de tool fica no log de ações da conta (pacote
// acoes).
//
// O banco que elas recebem não lê as conversas que o dono bloqueou
// (mensagens.Banco.ParaAgentes).
//
// Tools ficam num arquivo por grupo (conversas.go: list_chats e
// list_messages; leitura.go: contatos, um chat, contexto, atividade e
// citações; acoes.go: send_message, react_to_message, edit_message e
// delete_message; novas.go: get_new_messages; arquivos.go: get_media,
// send_file e create_upload_url; confirmar.go: read_and_confirm; grupo.go:
// update_group). Um grupo novo é um arquivo com uma função
// registrar<Grupo>(s *Servico, srv *sdk.Server) que chama adicionar para
// cada tool, mais uma linha em grupos.
package mcp

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/transcricao"
)

// grupos são os arquivos de tools, na ordem em que aparecem em tools/list.
var grupos = []func(*Servico, *sdk.Server){
	registrarConversas,
	registrarLeitura,
	registrarAcoes,
	registrarNovas,
	registrarArquivos,
	registrarConfirmar,
	registrarGrupo,
}

// Opcoes são as dependências do MCP.
type Opcoes struct {
	Mensagens *mensagens.Bancos
	OAuth     *oauth.Servico
	// Sessoes dá o cliente conectado de cada conta às tools que enviam.
	Sessoes *sessoes.Gerente
	// Eventos é o log de eventos: as ações gravam nele e get_new_messages
	// lê dele. Se nil, o MCP abre um sobre Mensagens.
	Eventos *registro.Log
	// Metricas conta as chamadas de tool e os envios; nil não conta.
	Metricas *metricas.Metricas
	// Arquivos guarda a mídia das contas e cria os links de /arquivos.
	Arquivos *arquivos.Servico
	// Transcricao dá o texto dos áudios no get_media; nil não transcreve.
	Transcricao *transcricao.Servico
	Log         *slog.Logger
	// Versao vai no serverInfo.
	Versao string
}

// Servico é o servidor MCP do hub.
type Servico struct {
	o   Opcoes
	srv *sdk.Server
	// travas serializa o read_and_confirm por conta+chat.
	travas sync.Map // string → *sync.Mutex
}

// Novo monta o servidor com todas as tools.
func Novo(o Opcoes) *Servico {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Eventos == nil {
		o.Eventos = registro.Novo(o.Mensagens, registro.Opcoes{Log: o.Log})
	}
	if o.Versao == "" {
		o.Versao = "desconhecida"
	}
	s := &Servico{o: o}
	s.srv = sdk.NewServer(&sdk.Implementation{Name: "whatsapp", Version: o.Versao}, nil)
	for _, registrar := range grupos {
		registrar(s, s.srv)
	}
	return s
}

// Handler atende /mcp: exige o token OAuth (401 com WWW-Authenticate sem ele)
// e passa a conta às tools.
func (s *Servico) Handler() http.Handler {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.srv }, &sdk.StreamableHTTPOptions{
		Stateless: true,
		// A proteção contra DNS rebinding barra pedidos que chegam por
		// 127.0.0.1 com outro Host, que é o caso de um newt no mesmo
		// host. Aqui ela não protege nada: sem o token Bearer, que o
		// navegador não manda sozinho, o pedido nem chega ao MCP.
		DisableLocalhostProtection: true,
		// O send_file aceita o arquivo inteiro em base64 (até 25 MB, um terço
		// a mais em base64); o padrão do SDK (4 MiB) cortaria antes.
		MaxRequestBodyBytes: s.maxCorpo(),
	})
	return s.o.OAuth.Exigir(ponte(s.o.OAuth, h))
}

// maxCorpo é o maior POST aceito em /mcp: o base64 do maior arquivo do
// send_file mais folga para o resto do JSON.
func (s *Servico) maxCorpo() int64 {
	if s.o.Arquivos == nil {
		return sdk.DefaultMaxRequestBodyBytes
	}
	return max(sdk.DefaultMaxRequestBodyBytes, s.o.Arquivos.MaxBase64()/3*4+1<<20)
}

// chaveAcesso guarda o oauth.Acesso no TokenInfo que o SDK entrega às tools;
// chaveBase, o endereço público por onde o pedido chegou (para os links).
const (
	chaveAcesso = "acesso"
	chaveBase   = "base"
)

// ponte leva o Acesso que oauth.Exigir validou para o contexto do SDK: o
// handler das tools não recebe o contexto da requisição HTTP, só o
// auth.TokenInfo (em CallToolRequest.Extra).
func ponte(o *oauth.Servico, h http.Handler) http.Handler {
	return auth.RequireBearerToken(func(_ context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
		a, ok := oauth.AcessoDe(r.Context())
		if !ok {
			return nil, auth.ErrInvalidToken
		}
		metricas.MarcarConta(r.Context(), a.Conta.ID)
		return &auth.TokenInfo{
			UserID: a.Conta.ID, Scopes: a.Escopos, Expiration: a.ExpiraEm,
			Extra: map[string]any{chaveAcesso: a, chaveBase: o.Base(r)},
		}, nil
	}, nil)(h)
}

func baseDe(req *sdk.CallToolRequest) string {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return ""
	}
	b, _ := req.Extra.TokenInfo.Extra[chaveBase].(string)
	return b
}

func acessoDe(req *sdk.CallToolRequest) (oauth.Acesso, bool) {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return oauth.Acesso{}, false
	}
	a, ok := req.Extra.TokenInfo.Extra[chaveAcesso].(oauth.Acesso)
	return a, ok
}
