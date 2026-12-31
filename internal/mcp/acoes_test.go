package mcp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const (
	eu      = "5527999990000@s.whatsapp.net"
	lidAna  = "88000000000002@lid"
	lidNovo = "88000000000077@lid"
	telNovo = "5527900000077@s.whatsapp.net"
)

func jid(t *testing.T, s string) types.JID {
	t.Helper()
	j, err := types.ParseJID(s)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// parear deixa a conta pareada e conectada pelo cliente falso, como depois de
// um reinício: sessão.db na pasta e o gerente subindo as contas pareadas.
func (a *ambiente) parear(t *testing.T, email string) *sessoes.Falso {
	t.Helper()
	_, c := a.banco(t, email)
	pasta := a.contas.Pasta(c.ID)
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pasta, sessoes.ArquivoSessao), []byte("falso"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.ger.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	limite := time.Now().Add(5 * time.Second)
	for !a.ger.Situacao(c.ID).Conectado {
		if time.Now().After(limite) {
			t.Fatal("a conta não conectou")
		}
		time.Sleep(5 * time.Millisecond)
	}
	f := a.falsos.Da(c.ID)
	f.DefinirProprio(jid(t, eu))
	return f
}

// gravar põe uma mensagem no banco da conta.
func gravar(t *testing.T, b *mensagens.Banco, m mensagens.Mensagem) {
	t.Helper()
	ctx := context.Background()
	if err := b.GravarChat(ctx, m.ChatJID, "", m.Em); err != nil {
		t.Fatal(err)
	}
	if err := b.GravarMensagem(ctx, m); err != nil {
		t.Fatal(err)
	}
}

func erroDe(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	s, erro := chamar(t, cs, tool, args)
	if !erro {
		t.Fatalf("%s(%v) devia falhar e deu: %s", tool, args, s)
	}
	return s
}

func ultimaAcao(t *testing.T, b *mensagens.Banco) acoes.Acao {
	t.Helper()
	l, err := acoes.Listar(context.Background(), b, 1)
	if err != nil || len(l) == 0 {
		t.Fatalf("log de ações vazio (%v)", err)
	}
	return l[0]
}

func TestSendMessageGravaViaAPIERegistraSemConteudo(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	token, clienteID := a.tokenPeloFluxo(t, "a@x.com")
	cs := a.conectar(t, token, "")

	const segredo = "Olá Bruno, o relatório confidencial segue amanhã"
	res := texto(t, cs, "send_message", map[string]any{"recipient": "+55 (27) 90000-0001", "message": segredo})
	env := f.Envios()
	if len(env) != 1 || env[0].Tipo != "texto" || env[0].Chat.String() != bruno || env[0].Texto != segredo {
		t.Fatalf("o falso recebeu %+v", env)
	}
	id := env[0].ID
	if res != "Mensagem enviada · message_id="+id+" · chat_jid="+bruno {
		t.Fatalf("resposta = %q", res)
	}
	m, err := b.Mensagem(context.Background(), bruno, id)
	if err != nil {
		t.Fatal(err)
	}
	if !m.ViaAPI || !m.DeMim || m.Texto != segredo || m.Remetente != eu || time.Since(m.Em) > time.Minute {
		t.Fatalf("gravada = %+v", m)
	}
	if ch, _ := b.Chat(context.Background(), bruno); ch.Nome != "Bruno Arruda" {
		t.Fatalf("o nome do chat mudou: %q", ch.Nome)
	}
	// Aparece na leitura como enviada pela conta.
	if out := texto(t, cs, "list_messages", map[string]any{"chat_jid": bruno, "limit": 1}); !strings.Contains(out, "Eu: "+segredo) {
		t.Fatalf("list_messages não mostra a enviada:\n%s", out)
	}

	acs, _ := acoes.Listar(context.Background(), b, 10)
	var ac acoes.Acao
	for _, x := range acs {
		if x.Tool == "send_message" {
			ac = x
		}
	}
	if !ac.Sucesso || ac.Chat != bruno || ac.ClienteID != clienteID || ac.Erro != "" {
		t.Fatalf("ação = %+v", ac)
	}
	if strings.Contains(a.logs.String(), "confidencial") || strings.Contains(a.logs.String(), "90000-0001") {
		t.Fatal("o log do processo tem conteúdo ou telefone")
	}

	// Grupo por JID; LID conhecido grava no chat do telefone, com o nome da agenda.
	f.MapearLID(jid(t, lidNovo), jid(t, telNovo))
	f.DefinirContato(jid(t, telNovo), types.ContactInfo{FullName: "Novo Contato"})
	texto(t, cs, "send_message", map[string]any{"recipient": tarefas, "message": "bom dia"})
	res = texto(t, cs, "send_message", map[string]any{"recipient": lidNovo, "message": "oi"})
	env = f.Envios()
	if env[1].Chat.String() != tarefas || env[2].Chat.String() != lidNovo {
		t.Fatalf("destinos = %v, %v", env[1].Chat, env[2].Chat)
	}
	if !strings.HasSuffix(res, "chat_jid="+telNovo) {
		t.Fatalf("resposta do LID = %q", res)
	}
	if ch, err := b.Chat(context.Background(), telNovo); err != nil || ch.Nome != "Novo Contato" {
		t.Fatalf("chat do LID = %+v, %v", ch, err)
	}
}

func TestSendMessageRecusas(t *testing.T) {
	a := subir(t)
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	// Sem conexão: nada sai e o erro diz por quê.
	if e := erroDe(t, cs, "send_message", map[string]any{"recipient": "5527900000001", "message": "x"}); !strings.Contains(e, "não está conectada") {
		t.Fatalf("sem conexão: %q", e)
	}
	f := a.parear(t, "a@x.com")
	for _, rec := range []string{"123", "abc@broadcast", "@s.whatsapp.net"} {
		if e := erroDe(t, cs, "send_message", map[string]any{"recipient": rec, "message": "x"}); !strings.Contains(e, "recipient inválido") {
			t.Fatalf("recipient %q: %q", rec, e)
		}
	}
	if e := erroDe(t, cs, "send_message", map[string]any{"recipient": bruno, "message": "  "}); !strings.Contains(e, "message é obrigatório") {
		t.Fatalf("texto vazio: %q", e)
	}
	// Falha do WhatsApp: nada gravado, erro sem o texto.
	f.FalharEnvios(1)
	e := erroDe(t, cs, "send_message", map[string]any{"recipient": bruno, "message": "texto secreto"})
	if !strings.Contains(e, "não completou o envio") || strings.Contains(e, "secreto") {
		t.Fatalf("falha: %q", e)
	}
	if ms, _ := b.Mensagens(context.Background(), mensagens.FiltroMensagens{ChatJID: bruno}); len(ms) != 0 || len(f.Envios()) != 0 {
		t.Fatalf("falha deixou rastro: %v %v", ms, f.Envios())
	}
	if ac := ultimaAcao(t, b); ac.Sucesso || strings.Contains(ac.Erro, "secreto") {
		t.Fatalf("ação da falha = %+v", ac)
	}
}

func TestReactToMessage(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	grupo := jid(t, tarefas)

	// Padrão ✅, chat achado pelo ID, remetente de outra pessoa no grupo.
	if r := texto(t, cs, "react_to_message", map[string]any{"message_id": "G1"}); r != "Reação ✅ enviada" {
		t.Fatalf("resposta = %q", r)
	}
	env := f.Envios()
	if len(env) != 1 || env[0].Tipo != "reacao" || env[0].Chat != grupo || env[0].Remetente.String() != ana || env[0].ID != "G1" || env[0].Texto != "✅" {
		t.Fatalf("o falso recebeu %+v", env)
	}
	if f.Reacao(grupo, "G1") != "✅" {
		t.Fatal("reação não ficou")
	}
	// Reagir de novo substitui; vazio remove.
	texto(t, cs, "react_to_message", map[string]any{"message_id": "G1", "reaction": "👍", "chat_jid": tarefas})
	if f.Reacao(grupo, "G1") != "👍" {
		t.Fatalf("não substituiu: %q", f.Reacao(grupo, "G1"))
	}
	if r := texto(t, cs, "react_to_message", map[string]any{"message_id": "G1", "reaction": ""}); r != "Reação removida" {
		t.Fatalf("remover = %q", r)
	}
	if f.Reacao(grupo, "G1") != "" || f.Envios()[2].Texto != "" {
		t.Fatal("reação vazia não removeu")
	}
	if ac := ultimaAcao(t, b); ac.Tool != "react_to_message" || ac.Chat != tarefas || !ac.Sucesso {
		t.Fatalf("ação = %+v", ac)
	}

	// Grupo endereçado por LID: a chave leva o LID de quem mandou.
	f.DefinirGrupoLID(grupo)
	f.MapearLID(jid(t, lidAna), jid(t, ana))
	texto(t, cs, "react_to_message", map[string]any{"message_id": "G1"})
	if r := f.Envios()[3].Remetente.String(); r != lidAna {
		t.Fatalf("remetente em grupo LID = %s, quero %s", r, lidAna)
	}
	// Mensagem própria: remetente vazio. Individual de outra pessoa: o remetente gravado.
	texto(t, cs, "react_to_message", map[string]any{"message_id": "M2"})
	texto(t, cs, "react_to_message", map[string]any{"message_id": "M1b"})
	env = f.Envios()
	if !env[4].Remetente.IsEmpty() || env[5].Remetente.String() != bruno || env[5].Chat.String() != bruno {
		t.Fatalf("própria = %+v, individual = %+v", env[4], env[5])
	}

	// Não encontrada e ambígua.
	if e := erroDe(t, cs, "react_to_message", map[string]any{"message_id": "NAOEXISTE"}); !strings.Contains(e, "não encontrada") {
		t.Fatalf("não encontrada: %q", e)
	}
	gravar(t, b, mensagens.Mensagem{ID: "G1", ChatJID: velho, Remetente: velho, Em: brt(2, 9, 0), Texto: "mesmo id"})
	if e := erroDe(t, cs, "react_to_message", map[string]any{"message_id": "G1"}); !strings.Contains(e, "2 conversas; passe chat_jid") {
		t.Fatalf("ambígua: %q", e)
	}
	texto(t, cs, "react_to_message", map[string]any{"message_id": "G1", "chat_jid": velho})
	if env := f.Envios(); env[len(env)-1].Chat.String() != velho {
		t.Fatalf("com chat_jid foi para %v", env[len(env)-1].Chat)
	}
	// Mensagem de B não é achada pelo token de A.
	if e := erroDe(t, cs, "react_to_message", map[string]any{"message_id": "B1"}); !strings.Contains(e, "não encontrada") {
		t.Fatalf("mensagem de B: %q", e)
	}
}

func TestEditMessage(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	ctx := context.Background()

	id := strings.TrimPrefix(strings.Split(texto(t, cs, "send_message", map[string]any{"recipient": bruno, "message": "versão um"}), " · ")[1], "message_id=")
	if r := texto(t, cs, "edit_message", map[string]any{"message_id": id, "message": "versão dois"}); r != "Mensagem editada" {
		t.Fatalf("resposta = %q", r)
	}
	env := f.Envios()
	if e := env[len(env)-1]; e.Tipo != "edicao" || e.Chat.String() != bruno || e.ID != id || e.Texto != "versão dois" {
		t.Fatalf("o falso recebeu %+v", e)
	}
	if m, _ := b.Mensagem(ctx, bruno, id); m.Texto != "versão dois" || !m.ViaAPI {
		t.Fatalf("banco = %+v", m)
	}
	if r, _ := b.Buscar(ctx, "dois", mensagens.FiltroMensagens{}); len(r) != 1 {
		t.Fatalf("a busca não acha o texto novo: %v", r)
	}

	antes := len(f.Envios())
	// Fora dos 15 minutos.
	gravar(t, b, mensagens.Mensagem{ID: "VELHA", ChatJID: bruno, Remetente: eu, DeMim: true, Em: time.Now().Add(-20 * time.Minute), Texto: "antiga"})
	e := erroDe(t, cs, "edit_message", map[string]any{"message_id": "VELHA", "message": "novo texto secreto"})
	if !strings.Contains(e, "só permite editar nos primeiros 15 minutos (enviada há 20 min)") {
		t.Fatalf("fora da janela: %q", e)
	}
	// De outra pessoa.
	if e := erroDe(t, cs, "edit_message", map[string]any{"message_id": "M1b", "message": "x"}); e != "só dá para editar mensagem enviada por esta conta" {
		t.Fatalf("alheia: %q", e)
	}
	if e := erroDe(t, cs, "edit_message", map[string]any{"message_id": id, "message": " "}); !strings.Contains(e, "message é obrigatório") {
		t.Fatalf("vazia: %q", e)
	}
	if len(f.Envios()) != antes {
		t.Fatal("recusa chegou ao WhatsApp")
	}
	if m, _ := b.Mensagem(ctx, bruno, "VELHA"); m.Texto != "antiga" {
		t.Fatal("recusa mudou o banco")
	}
	acs, _ := acoes.Listar(ctx, b, 10)
	for _, ac := range acs {
		if strings.Contains(ac.Erro, "secreto") || strings.Contains(ac.Erro, "VELHA") {
			t.Fatalf("o log de ações tem argumento: %+v", ac)
		}
	}
}

func TestDeleteMessage(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	ctx := context.Background()

	gravar(t, b, mensagens.Mensagem{ID: "MINHA", ChatJID: tarefas, Remetente: eu, DeMim: true, Em: time.Now().Add(-30 * time.Hour), Texto: "apagar isto"})
	if r := texto(t, cs, "delete_message", map[string]any{"message_id": "MINHA"}); r != "Mensagem apagada para todos" {
		t.Fatalf("resposta = %q", r)
	}
	env := f.Envios()
	if len(env) != 1 || env[0].Tipo != "apagar" || env[0].Chat.String() != tarefas || env[0].ID != "MINHA" {
		t.Fatalf("o falso recebeu %+v", env)
	}
	if _, err := b.Mensagem(ctx, tarefas, "MINHA"); !errors.Is(err, mensagens.ErrNaoEncontrado) {
		t.Fatalf("continua no banco: %v", err)
	}
	if r, _ := b.Buscar(ctx, "apagar isto", mensagens.FiltroMensagens{}); len(r) != 0 {
		t.Fatal("continua na busca")
	}

	// Alheia e velha são recusadas sem chegar ao WhatsApp.
	if e := erroDe(t, cs, "delete_message", map[string]any{"message_id": "G1"}); e != "só dá para apagar para todos mensagem enviada por esta conta" {
		t.Fatalf("alheia: %q", e)
	}
	gravar(t, b, mensagens.Mensagem{ID: "ANTIGA", ChatJID: tarefas, Remetente: eu, DeMim: true, Em: time.Now().Add(-72 * time.Hour), Texto: "x"})
	if e := erroDe(t, cs, "delete_message", map[string]any{"message_id": "ANTIGA"}); !strings.Contains(e, "cerca de 2 dias (enviada há 3 dias)") {
		t.Fatalf("velha: %q", e)
	}
	if len(f.Envios()) != 1 {
		t.Fatal("recusa chegou ao WhatsApp")
	}
	if _, err := b.Mensagem(ctx, tarefas, "G1"); err != nil {
		t.Fatal("recusa apagou do banco")
	}
	if ac := ultimaAcao(t, b); ac.Tool != "delete_message" || ac.Sucesso || ac.Chat != tarefas {
		t.Fatalf("ação = %+v", ac)
	}
}

func TestAnotacoesDasAcoes(t *testing.T) {
	a := subir(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	quero := map[string]struct {
		destrutiva, idempotente bool
		obrigatorios            []string
	}{
		"send_message":     {false, false, []string{"recipient", "message"}},
		"react_to_message": {false, true, []string{"message_id"}},
		"edit_message":     {true, true, []string{"message_id", "message"}},
		"delete_message":   {true, true, []string{"message_id"}},
		"update_group":     {true, true, []string{"chat_jid"}},
	}
	achadas := 0
	for _, tool := range res.Tools {
		an := tool.Annotations
		if an == nil || an.DestructiveHint == nil || an.OpenWorldHint == nil {
			t.Fatalf("%s sem anotações declaradas", tool.Name)
		}
		if !an.ReadOnlyHint && !acoes.Escrita(tool.Name) {
			t.Errorf("%s não é leitura e falta em acoes.Escrita", tool.Name)
		}
		// O sentido inverso: escrita anunciada como leitura só a exceção do PRD.
		if an.ReadOnlyHint && acoes.Escrita(tool.Name) && tool.Name != acoes.LeituraQueReage {
			t.Errorf("%s está em acoes.Escrita mas é anunciada como leitura", tool.Name)
		}
		q, ok := quero[tool.Name]
		if !ok {
			continue
		}
		achadas++
		if an.ReadOnlyHint || *an.DestructiveHint != q.destrutiva || an.IdempotentHint != q.idempotente || !*an.OpenWorldHint {
			t.Errorf("%s: anotações %+v", tool.Name, an)
		}
		esq, _ := tool.InputSchema.(map[string]any)
		var obrig []string
		if l, ok := esq["required"].([]any); ok {
			for _, x := range l {
				obrig = append(obrig, x.(string))
			}
		}
		if strings.Join(obrig, ",") != strings.Join(q.obrigatorios, ",") {
			t.Errorf("%s: obrigatórios %v, quero %v", tool.Name, obrig, q.obrigatorios)
		}
		if tool.Name == "react_to_message" {
			props := esq["properties"].(map[string]any)
			if props["reaction"].(map[string]any)["default"] != "✅" {
				t.Errorf("reaction sem padrão ✅: %v", props["reaction"])
			}
		}
	}
	if achadas != len(quero) {
		t.Fatalf("achei %d das %d tools de ação", achadas, len(quero))
	}
}

func (a *ambiente) painel(t *testing.T, caminho, email string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", a.srv.URL+caminho, nil)
	req.Header.Set("Remote-Email", email)
	resp, err := a.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s = %d", caminho, resp.StatusCode)
	}
	return string(b)
}

func TestPainelMostraAsAcoes(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	a.parear(t, "a@x.com")
	token, _ := a.tokenPeloFluxo(t, "a@x.com")
	cs := a.conectar(t, token, "")

	if p := a.painel(t, "/agentes", "a@x.com"); !strings.Contains(p, "Nenhuma ação registrada") {
		t.Fatal("sem ações, o bloco devia estar vazio")
	}
	texto(t, cs, "list_chats", nil)
	texto(t, cs, "send_message", map[string]any{"recipient": bruno, "message": "conteúdo que não pode aparecer"})
	erroDe(t, cs, "delete_message", map[string]any{"message_id": "G1"})

	p := a.painel(t, "/agentes", "a@x.com")
	for _, trecho := range []string{
		`data-tool="send_message"`, `data-tool="list_chats"`, `data-tool="delete_message"`,
		`acao-tool acao-escrita">send_message</code>`, `acao-tool">list_chats</code>`,
		`Claude · Bruno Arruda`, `Claude · Tarefas`, `acao-ok">ok<`, `acao-erro">erro<`,
		`hx-get="/agentes/acoes?so=escritas"`,
	} {
		if !strings.Contains(p, trecho) {
			t.Fatalf("/agentes sem %q:\n%s", trecho, p)
		}
	}
	if strings.Contains(p, "conteúdo que não pode") || strings.Contains(p, "Nenhuma ação registrada") {
		t.Fatal("o painel mostra conteúdo ou o vazio")
	}
	// A mais recente primeiro.
	if strings.Index(p, `data-tool="delete_message"`) > strings.Index(p, `data-tool="send_message"`) {
		t.Fatal("ordem errada")
	}

	// Filtro: só escritas (fragmento do htmx e página inteira).
	for _, caminho := range []string{"/agentes/acoes?so=escritas", "/agentes?so=escritas"} {
		f := a.painel(t, caminho, "a@x.com")
		if strings.Contains(f, `data-tool="list_chats"`) || !strings.Contains(f, `data-tool="send_message"`) ||
			!strings.Contains(f, `aria-pressed="true" hx-get="/agentes/acoes?so=escritas"`) {
			t.Fatalf("%s sem o filtro:\n%s", caminho, f)
		}
	}
	if f := a.painel(t, "/agentes/acoes", "a@x.com"); strings.Contains(f, "<nav") || !strings.Contains(f, `data-tool="list_chats"`) {
		t.Fatalf("fragmento de todas:\n%s", f)
	}
	// B não vê as ações de A.
	if p := a.painel(t, "/agentes", "b@x.com"); strings.Contains(p, "data-tool=") {
		t.Fatal("B vê ações de A")
	}
}
