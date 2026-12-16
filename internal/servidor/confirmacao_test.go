package servidor_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func marcarForm(chat types.JID, ligado bool) url.Values {
	f := url.Values{"chat": {chat.String()}}
	if ligado {
		f.Set("ligado", "1")
	}
	return f
}

// toggleDe recorta a linha do chat (o <form> do toggle) da página.
func toggleDe(t *testing.T, corpo string, chat types.JID) string {
	t.Helper()
	i := strings.Index(corpo, `value="`+chat.String()+`"`)
	if i < 0 {
		t.Fatalf("sem a linha de %s:\n%s", chat, corpo)
	}
	ini := strings.LastIndex(corpo[:i], "<form")
	fim := strings.Index(corpo[i:], "</form>")
	return corpo[ini : i+fim]
}

// bloco recorta o cartão "Confirmação automática" de Ajustes (o de tokens
// também lista as conversas).
func bloco(t *testing.T, corpo string) string {
	t.Helper()
	i := strings.Index(corpo, `id="bloco-confirmacao"`)
	if i < 0 {
		t.Fatalf("sem o bloco de confirmação:\n%s", corpo)
	}
	fim := strings.Index(corpo[i:], `<div id="tokens-stream">`)
	if fim < 0 {
		t.Fatalf("bloco de confirmação sem o de tokens depois:\n%s", corpo)
	}
	return corpo[i : i+fim]
}

func TestConfirmacaoSemConversasDizQueNaoHa(t *testing.T) {
	a := subir(t)
	_, corpo := a.get(t, "/ajustes", "dono@x.com")
	corpo = bloco(t, corpo)
	deve(t, corpo, "Confirmação automática", "Ainda não há conversas")
	naoDeve(t, corpo, `role="switch"`)
}

func TestConfirmacaoMarcarEDesmarcarPeloPainel(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirGrupo(jFamilia, "Família")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	f.Emitir(evTexto("A2", jFamilia, jMaria, false, "Maria", "bom dia", tBase.Add(time.Hour)))

	p := bloco(t, h.pagina(t, "/ajustes", "dono@x.com"))
	deve(t, p, "Confirmação automática", "Bruno Arruda", "Família", `aria-label="Conversas recentes"`,
		`hx-post="/ajustes/confirmacao"`, `name="ligado"`, `role="switch"`)
	naoDeve(t, p, "Ainda não há conversas", `aria-label="Conversas marcadas"`, " checked")

	// Liga Família pelo toggle (htmx): volta a linha ligada.
	st, linha := h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jFamilia, true), htmx)
	if st != http.StatusOK || !strings.Contains(linha, " checked") || !strings.Contains(linha, "Família") || strings.Contains(linha, "<nav") {
		t.Fatalf("ligar: %d %s", st, linha)
	}
	// Marcados primeiro, fora das recentes.
	p = bloco(t, h.pagina(t, "/ajustes", "dono@x.com"))
	marcados, recentes := strings.Index(p, `aria-label="Conversas marcadas"`), strings.Index(p, `aria-label="Conversas recentes"`)
	if marcados < 0 || recentes < marcados {
		t.Fatalf("marcados não vêm primeiro:\n%s", p)
	}
	if tg := toggleDe(t, p, jFamilia); !strings.Contains(tg, " checked") || strings.Index(p, tg) > recentes {
		t.Fatalf("Família não está entre os marcados: %s", tg)
	}
	if tg := toggleDe(t, p, jBruno); strings.Contains(tg, " checked") || strings.Index(p, tg) < recentes {
		t.Fatalf("Bruno devia estar desligado nas recentes: %s", tg)
	}

	// Desliga; sem htmx, o redirecionamento volta para Ajustes inteira.
	st, p = h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jFamilia, false), nil)
	if st != http.StatusOK || !strings.Contains(p, "<h1>Ajustes</h1>") {
		t.Fatalf("desligar sem htmx = %d:\n%s", st, p)
	}
	naoDeve(t, bloco(t, p), `aria-label="Conversas marcadas"`, " checked")

	// Outra conta não vê a marca nem pode marcar conversa que não tem.
	h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jBruno, true), htmx)
	if st, _ := h.req(t, "POST", "/ajustes/confirmacao", "outra@x.com", marcarForm(jBruno, true), htmx); st != http.StatusNotFound {
		t.Fatalf("marcar conversa alheia = %d, quero 404", st)
	}
	_, outra := h.req(t, "GET", "/ajustes", "outra@x.com", nil, nil)
	naoDeve(t, bloco(t, outra), "Bruno Arruda", " checked")
	// Desmarcar o que não existe não é erro.
	if st, _ := h.req(t, "POST", "/ajustes/confirmacao", "outra@x.com", marcarForm(jBruno, false), htmx); st != http.StatusOK {
		t.Fatalf("desmarcar inexistente = %d", st)
	}
}

func TestConfirmacaoBuscaAchaOutrasConversas(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	for i := range 12 {
		jid := types.NewJID(fmt.Sprintf("55279000001%02d", i), types.DefaultUserServer)
		f.DefinirContato(jid, types.ContactInfo{FullName: fmt.Sprintf("Contato %02d", i)})
		f.Emitir(evTexto(fmt.Sprintf("C%02d", i), jid, jid, false, "", "oi", tBase.Add(time.Duration(i)*time.Minute)))
	}
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.Emitir(evTexto("S1", jBruno, jBruno, false, "Bruno", "antiga", tBase.Add(-24*time.Hour)))

	// Sem busca, só as mais recentes: Bruno (a mais velha) fica de fora.
	p := bloco(t, h.pagina(t, "/ajustes", "dono@x.com"))
	deve(t, p, "Contato 11", `id="busca-confirmacao"`, `hx-get="/ajustes/confirmacao"`)
	naoDeve(t, p, "Bruno Arruda")

	// A busca (fragmento do htmx e página inteira) acha pelo nome, sem caixa.
	for _, caminho := range []string{"/ajustes/confirmacao?q=bruno", "/ajustes?q=BRUNO"} {
		r := h.pagina(t, caminho, "dono@x.com")
		if strings.HasPrefix(caminho, "/ajustes?") {
			r = bloco(t, r)
		}
		deve(t, r, "Bruno Arruda", `aria-label="Resultado da busca"`)
		naoDeve(t, r, "Contato 11")
	}
	if r := h.pagina(t, "/ajustes/confirmacao?q=bruno", "dono@x.com"); strings.Contains(r, "<nav") || !strings.HasPrefix(r, `<div id="confirmacao-outros"`) {
		t.Fatalf("fragmento da busca:\n%s", r)
	}
	deve(t, h.pagina(t, "/ajustes/confirmacao?q=ninguem", "dono@x.com"), "Nada encontrado para “ninguem”")

	// Marcada pela busca, aparece entre os marcados na página sem busca.
	h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jBruno, true), htmx)
	p = bloco(t, h.pagina(t, "/ajustes", "dono@x.com"))
	if tg := toggleDe(t, p, jBruno); !strings.Contains(tg, " checked") {
		t.Fatalf("Bruno marcada não aparece ligada: %s", tg)
	}
}

func TestConfirmacaoPostConfereOrigemELogin(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	for _, cab := range []map[string]string{
		{"Origin": "https://mal.example"},
		{"Sec-Fetch-Site": "cross-site"},
	} {
		if st, _ := h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jBruno, true), cab); st != http.StatusForbidden {
			t.Fatalf("POST com %v = %d, quero 403", cab, st)
		}
	}
	if st, _ := h.req(t, "POST", "/ajustes/confirmacao", "", marcarForm(jBruno, true), nil); st != http.StatusUnauthorized {
		t.Fatalf("sem login = %d", st)
	}
	if st, _ := h.req(t, "GET", "/ajustes/confirmacao", "", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("busca sem login = %d", st)
	}
	naoDeve(t, bloco(t, h.pagina(t, "/ajustes", "dono@x.com")), " checked")
	if st, _ := h.req(t, "POST", "/ajustes/confirmacao", "dono@x.com", marcarForm(jBruno, true), map[string]string{"Origin": h.srv.URL, "HX-Request": "true"}); st != http.StatusOK {
		t.Fatalf("mesma origem = %d", st)
	}
}
