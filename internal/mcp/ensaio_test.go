package mcp_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/conversao"
)

// TestEnsaio converte a cópia de uma conta de verdade e compara o que os agentes
// recebem antes e depois. ENSAIO_CONTA é uma pasta com o mensagens.db e, se
// houver, midia/ e uploads/, que o teste altera: dê uma cópia, sem a sessão.db.
// Não fala com o WhatsApp e só imprime contagens e tempos.
func TestEnsaio(t *testing.T) {
	origem := os.Getenv("ENSAIO_CONTA")
	if origem == "" || cifrateste.Ligado() {
		t.Skip("sem ENSAIO_CONTA")
	}
	a := subir(t)
	c, err := a.contas.ObterOuCriar(t.Context(), "ensaio@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.contas.Pasta(c.ID)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(origem, a.contas.Pasta(c.ID)); err != nil {
		t.Fatal(err)
	}
	par, err := cofre.Novo()
	if err != nil {
		t.Fatal(err)
	}
	if err := cifrateste.PorChave(a.contas, c.ID, par); err != nil {
		t.Fatal(err)
	}
	cs := a.conectar(t, a.tokenDireto(t, "ensaio@exemplo.com", "ensaio"), "")
	conv := &conversao.Servico{Contas: a.contas, Bancos: a.bancos, Gerente: a.ger, OAuth: a.auth,
		Log: slog.New(slog.DiscardHandler), Pausa: time.Millisecond}

	perguntas := perguntasDoEnsaio(t, cs)
	antes, tAntes := responder(cs, perguntas)
	comparar := func(nome string) {
		depois, tDepois := responder(cs, perguntas)
		diferentes := map[string]int{}
		for i, p := range perguntas {
			if antes[i] != depois[i] {
				diferentes[p.Name]++
			}
		}
		t.Logf("%s: %d perguntas, diferentes %v; mediana %v → %v, p95 %v → %v", nome, len(perguntas), diferentes,
			quantil(tAntes, .5), quantil(tDepois, .5), quantil(tAntes, .95), quantil(tDepois, .95))
		if len(diferentes) > 0 {
			t.Errorf("%s: respostas mudaram", nome)
		}
	}
	comparar("sem converter")
	for _, p := range []struct {
		nome string
		f    func(context.Context, string) (conversao.Resultado, error)
	}{{"cifrada", conv.Cifrar}, {"desfeita", conv.Desfazer}} {
		r, err := p.f(t.Context(), c.ID)
		if err != nil {
			t.Fatalf("%s: %v", p.nome, err)
		}
		t.Logf("%s: %d mensagens, %d conversas, %d arquivos; %v no ar, %v fora", p.nome, r.Mensagens, r.Conversas, r.Arquivos,
			r.Copia.Round(time.Millisecond), r.Fora.Round(time.Millisecond))
		comparar(p.nome)
	}
}

// perguntasDoEnsaio tira das próprias conversas o que perguntar.
func perguntasDoEnsaio(t *testing.T, cs *sdk.ClientSession) (l []*sdk.CallToolParams) {
	t.Helper()
	mais := func(tool string, args map[string]any) {
		l = append(l, &sdk.CallToolParams{Name: tool, Arguments: args})
	}
	lista := texto(t, cs, "list_chats", map[string]any{"limit": 25})
	var tudo strings.Builder
	for _, m := range regexp.MustCompile(`chat_jid=(\S+)`).FindAllStringSubmatch(lista, -1) {
		args := map[string]any{"chat_jid": m[1], "limit": 60, "with_ids": true}
		tudo.WriteString(texto(t, cs, "list_messages", args))
		mais("list_messages", args)
		mais("get_chat", map[string]any{"chat_jid": m[1], "include_last_message": true})
	}
	ids := regexp.MustCompile(`id=(\w+)\]`).FindAllStringSubmatch(tudo.String(), -1)
	for i := 0; i < len(ids); i += max(len(ids)/25, 1) {
		mais("get_message_context", map[string]any{"message_id": ids[i][1], "with_ids": true})
	}
	palavras := regexp.MustCompile(`\p{L}{3,}`).FindAllString(tudo.String(), -1)
	slices.Sort(palavras)
	palavras = slices.Compact(palavras)
	for i := 0; i < len(palavras); i += max(len(palavras)/60, 1) {
		p := []rune(palavras[i])
		mais("list_messages", map[string]any{"query": string(p), "limit": 20})
		mais("list_messages", map[string]any{"query": string(p[:3]), "limit": 20, "include_context": true})
		mais("find_mentions", map[string]any{"terms": []string{string(p)}, "after": "2020-01-01", "before": "2026-12-31"})
	}
	mais("list_chats", map[string]any{"limit": 200, "include_last_message": true})
	mais("get_chats_activity", map[string]any{"after": "2026-12-01", "before": "2026-12-31"})
	return l
}

func responder(cs *sdk.ClientSession, perguntas []*sdk.CallToolParams) (respostas []string, tempos []time.Duration) {
	for _, p := range perguntas {
		inicio := time.Now()
		r, err := cs.CallTool(context.Background(), p)
		tempos = append(tempos, time.Since(inicio))
		s := fmt.Sprint(err)
		if err == nil {
			s = fmt.Sprint(r.IsError)
			for _, c := range r.Content {
				if tc, ok := c.(*sdk.TextContent); ok {
					s += tc.Text
				}
			}
		}
		respostas = append(respostas, s)
	}
	return respostas, tempos
}

func quantil(l []time.Duration, q float64) time.Duration {
	l = slices.Clone(l)
	slices.Sort(l)
	return l[int(float64(len(l)-1)*q)].Round(100 * time.Microsecond)
}
