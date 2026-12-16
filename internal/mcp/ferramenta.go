package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Chamada é o que a tool recebe além dos argumentos.
type Chamada struct {
	Conta     contas.Conta
	ClienteID string
	// Banco é o mensagens.db da conta do token.
	Banco *mensagens.Banco
	// Chat é o chat sobre o qual a tool agiu, para o log de ações; a tool
	// preenche quando houver um.
	Chat string
	// Base é o endereço público por onde o pedido chegou, para os links.
	Base string
}

// Ferramenta descreve uma tool. In é a struct dos argumentos: o esquema sai
// das tags json (omitempty = opcional) e jsonschema (descrição).
type Ferramenta[In any] struct {
	Nome string
	// Descricao em inglês, curta: o Claude Code corta em 2.048 caracteres.
	Descricao string
	Anotacoes *sdk.ToolAnnotations
	// Padroes são os valores dos argumentos omitidos, anunciados no esquema
	// e aplicados pelo SDK antes de Rodar.
	Padroes map[string]any
	// Opcoes restringe argumentos de texto a uma lista (enum no esquema).
	Opcoes map[string][]any
	// Rodar devolve o resultado; um erro vira resultado com isError, e o
	// texto dele vai para o agente e para o log de ações: nunca ponha
	// conteúdo de mensagem nem argumentos nele.
	Rodar func(ctx context.Context, c *Chamada, in In) (*sdk.CallToolResult, error)
}

// Texto é o resultado de uma tool que responde em texto.
func Texto(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

func verdade(b bool) *bool { return &b }

// Leitura é a anotação das tools que só leem o banco da conta.
func Leitura() *sdk.ToolAnnotations {
	return &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: verdade(false), OpenWorldHint: verdade(false)}
}

// adicionar registra a tool com a conta do token, o log de ações e a
// recuperação de pânico.
func adicionar[In any](s *Servico, srv *sdk.Server, f Ferramenta[In]) {
	esquema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("tool %s: esquema: %v", f.Nome, err))
	}
	for nome, v := range f.Padroes {
		p := esquema.Properties[nome]
		if p == nil {
			panic(fmt.Sprintf("tool %s: padrão de argumento inexistente %q", f.Nome, nome))
		}
		p.Default, _ = json.Marshal(v)
	}
	for nome, l := range f.Opcoes {
		p := esquema.Properties[nome]
		if p == nil {
			panic(fmt.Sprintf("tool %s: opções de argumento inexistente %q", f.Nome, nome))
		}
		p.Enum = l
	}
	s.o.Metricas.PrepararTool(f.Nome)
	tool := &sdk.Tool{Name: f.Nome, Description: f.Descricao, Annotations: f.Anotacoes, InputSchema: esquema}
	sdk.AddTool(srv, tool, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		res, err := s.rodar(ctx, req, f.Nome, func(c *Chamada) (*sdk.CallToolResult, error) { return f.Rodar(ctx, c, in) })
		return res, nil, err
	})
}

var errSemConta = errors.New("sem conta no token")

func (s *Servico) rodar(ctx context.Context, req *sdk.CallToolRequest, nome string, f func(*Chamada) (*sdk.CallToolResult, error)) (res *sdk.CallToolResult, err error) {
	inicio := time.Now()
	a, ok := acessoDe(req)
	if !ok {
		return nil, errSemConta
	}
	b, err := s.o.Mensagens.Da(a.Conta.ID)
	if err != nil {
		s.o.Log.Error("mcp: abrir mensagens.db", "conta", a.Conta.ID, "erro", err)
		return nil, errors.New("erro interno ao abrir as conversas da conta")
	}
	c := &Chamada{Conta: a.Conta, ClienteID: a.ClienteID, Banco: b, Base: baseDe(req)}
	defer func() {
		if p := recover(); p != nil {
			s.o.Log.Error("mcp: pânico na tool", "tool", nome, "conta", a.Conta.ID, "panico", fmt.Sprint(p))
			res, err = nil, errors.New("erro interno na tool")
		}
		d := time.Since(inicio)
		acao := acoes.Acao{Em: inicio, Tool: nome, Chat: c.Chat, Duracao: d, Sucesso: err == nil, ClienteID: c.ClienteID}
		if err != nil {
			acao.Erro = err.Error()
		}
		// O registro não depende de o cliente ainda estar esperando.
		if e := acoes.Registrar(context.WithoutCancel(ctx), b, acao); e != nil {
			s.o.Log.Error("mcp: log de ações", "conta", a.Conta.ID, "erro", e)
		}
		s.o.Metricas.Tool(a.Conta.ID, nome, err == nil, d, caracteres(res))
		s.o.Log.Info("mcp: tool", "tool", nome, "conta", a.Conta.ID, "cliente", c.ClienteID,
			"ms", d.Milliseconds(), "sucesso", err == nil)
	}()
	return f(c)
}

// caracteres é o tamanho do texto da resposta.
func caracteres(res *sdk.CallToolResult) int {
	if res == nil {
		return 0
	}
	n := 0
	for _, c := range res.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			n += utf8.RuneCountInString(t.Text)
		}
	}
	return n
}
