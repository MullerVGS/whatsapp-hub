// Package acoes guarda o log de ações dos agentes: uma linha por chamada de
// tool MCP, no mensagens.db da conta (tabela acoes_mcp), guardada 30 dias.
//
// Cada linha leva tool, chat, duração, sucesso, erro e cliente OAuth, nunca
// conteúdo de mensagem: as tools não repetem argumentos nem texto nos erros.
// O painel (bloco Agentes) lê por Listar.
package acoes

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Guarda é por quanto tempo uma ação fica no log.
const Guarda = 30 * 24 * time.Hour

const schema = `
CREATE TABLE IF NOT EXISTS acoes_mcp (
	id INTEGER PRIMARY KEY,
	em INTEGER NOT NULL,
	tool TEXT NOT NULL,
	chat_jid TEXT NOT NULL DEFAULT '',
	duracao_ms INTEGER NOT NULL,
	sucesso INTEGER NOT NULL,
	erro TEXT NOT NULL DEFAULT '',
	cliente_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_acoes_mcp_em ON acoes_mcp(em);
`

// Acao é uma chamada de tool.
type Acao struct {
	Em   time.Time
	Tool string
	// Chat é o chat sobre o qual a tool agiu ("" se nenhum).
	Chat      string
	Duracao   time.Duration
	Sucesso   bool
	Erro      string
	ClienteID string
}

// preparados lembra os bancos que já têm a tabela.
var preparados sync.Map // *sql.DB → struct{}

func preparar(ctx context.Context, db *sql.DB) error {
	if _, ok := preparados.Load(db); ok {
		return nil
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("schema de acoes_mcp: %w", err)
	}
	preparados.Store(db, struct{}{})
	return nil
}

// Registrar grava a ação e descarta as mais velhas que Guarda.
func Registrar(ctx context.Context, b *mensagens.Banco, a Acao) error {
	db := b.DB()
	if err := preparar(ctx, db); err != nil {
		return err
	}
	if a.Em.IsZero() {
		a.Em = time.Now()
	}
	if utf8.RuneCountInString(a.Erro) > 200 {
		a.Erro = string([]rune(a.Erro)[:200])
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO acoes_mcp (em, tool, chat_jid, duracao_ms, sucesso, erro, cliente_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.Em.UnixMilli(), a.Tool, a.Chat, a.Duracao.Milliseconds(), a.Sucesso, a.Erro, a.ClienteID); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM acoes_mcp WHERE em < ?`, a.Em.Add(-Guarda).UnixMilli())
	return err
}

// LeituraQueReage é a única escrita anunciada como leitura: read_and_confirm
// reage ✅, então entra em Escrita (log de ações, filtro do painel), mas leva
// readOnlyHint=true por decisão do dono no PRD, porque o servidor só a
// executa nos chats que ele marcou no painel. O teste de anotações do MCP
// exige que toda escrita tenha readOnlyHint=false, salvo esta.
const LeituraQueReage = "read_and_confirm"

// escritas são as tools que não só leem: as que mudam algo no WhatsApp
// (enviam, reagem, editam ou apagam) e create_upload_url, que abre um link
// para gravar arquivo no servidor. Tool nova com readOnlyHint=false entra
// aqui (o teste do MCP confere, nos dois sentidos).
var escritas = []string{
	"send_message", "send_file", "react_to_message", "edit_message", "delete_message", LeituraQueReage,
	"update_group",
	"create_upload_url",
}

// Escrita diz se a tool não é só leitura (filtro "Escritas" do painel).
func Escrita(tool string) bool { return slices.Contains(escritas, tool) }

// Listar devolve as ações mais recentes primeiro (limite padrão 100, máximo 1000).
func Listar(ctx context.Context, b *mensagens.Banco, limite int) ([]Acao, error) {
	return listar(ctx, b, limite, false)
}

// ListarEscritas é Listar só com as tools de escrita (ver Escrita).
func ListarEscritas(ctx context.Context, b *mensagens.Banco, limite int) ([]Acao, error) {
	return listar(ctx, b, limite, true)
}

func listar(ctx context.Context, b *mensagens.Banco, limite int, soEscritas bool) ([]Acao, error) {
	db := b.DB()
	if err := preparar(ctx, db); err != nil {
		return nil, err
	}
	if limite <= 0 {
		limite = 100
	}
	where, args := "", []any{}
	if soEscritas {
		where = "WHERE tool IN (?" + strings.Repeat(", ?", len(escritas)-1) + ")"
		for _, t := range escritas {
			args = append(args, t)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT em, tool, chat_jid, duracao_ms, sucesso, erro, cliente_id
		FROM acoes_mcp `+where+` ORDER BY em DESC, id DESC LIMIT ?`, append(args, min(limite, 1000))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Acao
	for rows.Next() {
		var a Acao
		var em, ms int64
		if err := rows.Scan(&em, &a.Tool, &a.Chat, &ms, &a.Sucesso, &a.Erro, &a.ClienteID); err != nil {
			return nil, err
		}
		a.Em, a.Duracao = time.UnixMilli(em), time.Duration(ms)*time.Millisecond
		lista = append(lista, a)
	}
	return lista, rows.Err()
}
