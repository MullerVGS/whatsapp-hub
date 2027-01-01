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

const abaConf = "/conversas?ver=confirmacao"

func TestConversasSemConversasDizQueNaoHa(t *testing.T) {
	a := subir(t)
	for _, caminho := range []string{"/conversas", abaConf} {
		_, corpo := a.get(t, caminho, "dono@x.com")
		deve(t, corpo, "<h1>Conversas</h1>", "Ainda não há conversas")
		naoDeve(t, corpo, `role="switch"`, `type="search"`)
	}
}

func TestConfirmacaoMarcarEDesmarcarPeloPainel(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirGrupo(jFamilia, "Família")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	f.Emitir(evTexto("A2", jFamilia, jMaria, false, "Maria", "bom dia", tBase.Add(time.Hour)))

	p := h.pagina(t, abaConf, "dono@x.com")
	deve(t, p, "Bruno Arruda", "Família", `id="recentes"`, `hx-post="/conversas/confirmacao"`, `name="ligado"`, `role="switch"`)
	naoDeve(t, p, "Ainda não há conversas", `id="marcadas"`, " checked")

	// Liga Família pelo toggle (htmx): volta a linha ligada e o total da aba.
	st, linha := h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jFamilia, true), htmx)
	if st != http.StatusOK || !strings.Contains(linha, " checked") || !strings.Contains(linha, "Família") || strings.Contains(linha, "<nav") ||
		!strings.Contains(linha, `id="total-confirmacao" hx-swap-oob="true">1</span>`) {
		t.Fatalf("ligar: %d %s", st, linha)
	}
	// Marcadas primeiro, fora das recentes.
	p = h.pagina(t, abaConf, "dono@x.com")
	marcadas, recentes := strings.Index(p, `id="marcadas"`), strings.Index(p, `id="recentes"`)
	if marcadas < 0 || recentes < marcadas {
		t.Fatalf("marcadas não vêm primeiro:\n%s", p)
	}
	if tg := toggleDe(t, p, jFamilia); !strings.Contains(tg, " checked") || strings.Index(p, tg) > recentes {
		t.Fatalf("Família não está entre as marcadas: %s", tg)
	}
	if tg := toggleDe(t, p, jBruno); strings.Contains(tg, " checked") || strings.Index(p, tg) < recentes {
		t.Fatalf("Bruno devia estar desligado nas recentes: %s", tg)
	}

	// Desliga; sem htmx, o redirecionamento volta para a mesma aba.
	st, p = h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jFamilia, false), nil)
	if st != http.StatusOK || !strings.Contains(p, `data-aba="confirmacao"`) {
		t.Fatalf("desligar sem htmx = %d:\n%s", st, p)
	}
	naoDeve(t, p, `id="marcadas"`, " checked")

	// Outra conta não vê a marca nem pode marcar conversa que não tem.
	h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jBruno, true), htmx)
	if st, _ := h.req(t, "POST", "/conversas/confirmacao", "outra@x.com", marcarForm(jBruno, true), htmx); st != http.StatusNotFound {
		t.Fatalf("marcar conversa alheia = %d, quero 404", st)
	}
	naoDeve(t, h.pagina(t, abaConf, "outra@x.com"), "Bruno Arruda", " checked")
	// Desmarcar o que não existe não é erro.
	if st, _ := h.req(t, "POST", "/conversas/confirmacao", "outra@x.com", marcarForm(jBruno, false), htmx); st != http.StatusOK {
		t.Fatalf("desmarcar inexistente = %d", st)
	}
}

func TestConversasBuscaAchaTodasComOEstado(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	for i := range 35 {
		jid := types.NewJID(fmt.Sprintf("55279000001%02d", i), types.DefaultUserServer)
		f.DefinirContato(jid, types.ContactInfo{FullName: fmt.Sprintf("Contato %02d", i)})
		f.Emitir(evTexto(fmt.Sprintf("C%02d", i), jid, jid, false, "", "oi", tBase.Add(time.Duration(i)*time.Minute)))
	}
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.Emitir(evTexto("S1", jBruno, jBruno, false, "Bruno", "antiga", tBase.Add(-24*time.Hour)))

	// Sem busca, só as mais recentes: Bruno (a mais velha) fica de fora.
	p := h.pagina(t, abaConf, "dono@x.com")
	deve(t, p, "Contato 34", `hx-get="/conversas/lista?ver=confirmacao"`)
	naoDeve(t, p, "Bruno Arruda")

	// A busca (fragmento do htmx e página inteira) acha pelo nome, sem caixa.
	for _, caminho := range []string{"/conversas/lista?ver=confirmacao&q=bruno", abaConf + "&q=BRUNO"} {
		r := h.pagina(t, caminho, "dono@x.com")
		deve(t, r, "Bruno Arruda", `aria-label="Resultado da busca"`, `data-aba="confirmacao"`)
		naoDeve(t, r, "Contato 34", " checked")
	}
	if r := h.pagina(t, "/conversas/lista?ver=confirmacao&q=bruno", "dono@x.com"); strings.Contains(r, "<nav") || !strings.HasPrefix(r, `<div id="lista"`) {
		t.Fatalf("fragmento da busca:\n%s", r)
	}
	// Sem acento e em qualquer caixa.
	f.DefinirContato(jMaria, types.ContactInfo{FullName: "Mônica Érica"})
	f.Emitir(evTexto("M1", jMaria, jMaria, false, "Mônica", "oi", tBase))
	for _, q := range []string{"monica", "M%C3%94NICA", "erica"} {
		deve(t, h.pagina(t, "/conversas/lista?q="+q, "dono@x.com"), "Mônica Érica")
	}
	deve(t, h.pagina(t, "/conversas/lista?q=ninguem", "dono@x.com"), "Nada encontrado para “ninguem”")

	// Marcada, a busca a mostra ligada; as outras marcadas não empurram o resultado.
	h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jBruno, true), htmx)
	r := h.pagina(t, "/conversas/lista?ver=confirmacao&q=bruno", "dono@x.com")
	if !strings.Contains(toggleDe(t, r, jBruno), " checked") {
		t.Fatalf("a busca não mostra a marca:\n%s", r)
	}
	naoDeve(t, h.pagina(t, "/conversas/lista?ver=confirmacao&q=contato", "dono@x.com"), "Bruno Arruda")
}

func TestConfirmacaoPostConfereOrigemELogin(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	for _, cab := range []map[string]string{
		{"Origin": "https://mal.example"},
		{"Sec-Fetch-Site": "cross-site"},
	} {
		if st, _ := h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jBruno, true), cab); st != http.StatusForbidden {
			t.Fatalf("POST com %v = %d, quero 403", cab, st)
		}
	}
	if st, _ := h.req(t, "POST", "/conversas/confirmacao", "", marcarForm(jBruno, true), nil); st != http.StatusUnauthorized {
		t.Fatalf("sem login = %d", st)
	}
	if st, _ := h.req(t, "GET", "/conversas/lista", "", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("busca sem login = %d", st)
	}
	naoDeve(t, h.pagina(t, abaConf, "dono@x.com"), " checked")
	if st, _ := h.req(t, "POST", "/conversas/confirmacao", "dono@x.com", marcarForm(jBruno, true), map[string]string{"Origin": h.srv.URL, "HX-Request": "true"}); st != http.StatusOK {
		t.Fatalf("mesma origem = %d", st)
	}
}
