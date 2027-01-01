package servidor_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// TestDemoPainel sobe o painel com dados montados pelo cliente falso, para
// conferir o visual no navegador e tirar prints. Só roda com
// PAINEL_DEMO=<porta base>: a porta base atende como dono@exemplo.com (pareado,
// com conversas, agentes e o aviso do 463), a seguinte como novo@exemplo.com
// (sem número) e a outra como apagar@exemplo.com (para o fluxo de apagar).
// PAINEL_DEMO_SEGUNDOS limita quanto tempo fica no ar (padrão 600).
//
//	PAINEL_DEMO=8099 go test ./internal/servidor -run TestDemoPainel -timeout 0 -v
func TestDemoPainel(t *testing.T) {
	base := os.Getenv("PAINEL_DEMO")
	if base == "" {
		t.Skip("só com PAINEL_DEMO=<porta base>")
	}
	porta, err := strconv.Atoi(base)
	if err != nil {
		t.Fatal(err)
	}
	c := subirCompleto(t)

	f := c.pareada(t, "dono@exemplo.com")
	f.DefinirProprio(jNumeroDono)
	grupos := map[types.JID]string{jTarefas: "Tarefas", jOutro: "Equipe Dev", jFamilia: "Família"}
	for j, n := range grupos {
		f.DefinirGrupo(j, n)
	}
	ana := types.NewJID("5527900000003", types.DefaultUserServer)
	f.DefinirContato(ana, types.ContactInfo{FullName: "Ana Ribeiro", PushName: "Ana"})
	hoje := inicioDoDia(time.Now())
	chats := []types.JID{jTarefas, jOutro, jFamilia, ana}
	n := 0
	for dia := 7; dia >= 0; dia-- {
		for i := range 6 + (dia*5)%9 {
			chat := chats[(i+dia)%len(chats)]
			em := hoje.AddDate(0, 0, -dia).Add(time.Duration(8*60+i*37) * time.Minute)
			if em.After(time.Now()) {
				em = time.Now().Add(-time.Duration(i) * time.Minute)
			}
			n++
			f.Emitir(evTexto(fmt.Sprintf("D%d", n), chat, jBruno, i%3 == 0, "Bruno", fmt.Sprintf("mensagem %d de demonstração", n), em))
		}
	}
	f.Emitir(evTexto("VELHA", jFamilia, jBruno, false, "Bruno", "a mais antiga", hoje.AddDate(-2, 0, 0)))
	esperar(t, "as mensagens entrarem", func() bool {
		b, _ := c.bancos.Da(c.contaID(t, "dono@exemplo.com"))
		m, _ := b.Contar(context.Background(), hoje.AddDate(-3, 0, 0), hoje.AddDate(0, 0, 1))
		return m == n+1
	})
	b, _ := c.bancos.Da(c.contaID(t, "dono@exemplo.com"))
	for i, fala := range []string{"Deu certo, o relatório saiu. Obrigado!", ""} {
		m := mensagens.Mensagem{ID: fmt.Sprintf("VOZ%d", i), ChatJID: ana.String(), Remetente: ana.String(), Em: time.Now(),
			Midia: &mensagens.Midia{Tipo: "audio", Voz: true, Segundos: 7}}
		if err := errors.Join(b.GravarMensagem(context.Background(), m), b.EnfileirarTranscricao(context.Background(), m.ChatJID, m.ID)); err != nil {
			t.Fatal(err)
		}
		if it, err := b.ProximaTranscricao(context.Background(), time.Now()); fala != "" && err == nil {
			_ = b.ConcluirTranscricao(context.Background(), it.PK, fala, "demo", 7)
		}
	}
	acesso, _, _ := c.conectorPeloFluxo(t, "dono@exemplo.com", "Claude")
	c.conectorPeloFluxo(t, "dono@exemplo.com", "ChatGPT")
	cs := c.clienteMCP(t, acesso)
	for _, tool := range []string{"list_chats", "get_chats_activity"} {
		_, _ = cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool})
	}
	f.FalharEnviosCom(1, fmt.Errorf("%w 463", whatsmeow.ErrServerReturnedError))
	_, _ = cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "send_message", Arguments: map[string]any{"recipient": "5527900000077", "message": "oi"}})
	_, _ = cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "send_message", Arguments: map[string]any{"recipient": jTarefas.String(), "message": "ok"}})
	criarToken(t, c.hub, "dono@exemplo.com", "PC do Arthur", jTarefas, jFamilia)
	c.req(t, "POST", "/conversas/confirmacao", "dono@exemplo.com", marcarForm(jTarefas, true), htmx)
	// Contatos de sobra, com alguns bloqueados: a lista de Conversas cheia.
	for i, nome := range []string{"Adriana Prado", "Beatriz Nunes (dentista)", "Caio Siqueira", "Dona Lurdes", "Eduardo da Mecânica do Bairro de Baixo", "Fábio Teles",
		"Gisele", "Heitor e Marta", "Ícaro 🎸", "Júlia Campos", "Karina Lopes", "Leandro", "Mônica Reis", "Nádia", "Otávio Brum", "Patrícia Vidal", "Renato", "Sônia Matos"} {
		j := types.NewJID(fmt.Sprintf("55279000001%02d", i), types.DefaultUserServer)
		f.DefinirContato(j, types.ContactInfo{FullName: nome})
		f.Emitir(evTexto(fmt.Sprintf("X%d", i), j, j, false, nome, "oi", hoje.AddDate(0, 0, -8).Add(time.Duration(i)*time.Minute)))
		if i%2 == 0 {
			c.req(t, "POST", "/conversas/bloqueio", "dono@exemplo.com", marcarForm(j, true), htmx)
		}
	}
	c.req(t, "POST", "/conversas/bloqueio", "dono@exemplo.com", marcarForm(jFamilia, true), htmx)

	c.req(t, "GET", "/", "novo@exemplo.com", nil, nil)
	c.pareada(t, "apagar@exemplo.com")

	alvo, _ := url.Parse(c.srv.URL)
	for i, email := range []string{"dono@exemplo.com", "novo@exemplo.com", "apagar@exemplo.com"} {
		px := httputil.NewSingleHostReverseProxy(alvo)
		dir := px.Director
		px.Director = func(r *http.Request) {
			dir(r)
			r.Header.Set("Remote-Email", email)
			r.Header.Del("Origin")
		}
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(porta+i))
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: px}
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
		t.Logf("%s em http://%s/", email, ln.Addr())
	}
	t.Logf("consentimento em %s", c.pedidoDeConsentimento(t, "dono@exemplo.com"))
	t.Logf("consentimento sem número em %s", c.pedidoDeConsentimento(t, "novo@exemplo.com"))
	t.Logf("mensagens.Brasilia: %s; pronto", mensagens.Brasilia)
	segundos, _ := strconv.Atoi(os.Getenv("PAINEL_DEMO_SEGUNDOS"))
	if segundos <= 0 {
		segundos = 600
	}
	time.Sleep(time.Duration(segundos) * time.Second)
}
