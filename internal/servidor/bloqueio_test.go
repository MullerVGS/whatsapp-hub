package servidor_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func blocoBloqueio(t *testing.T, corpo string) string {
	t.Helper()
	i, fim := strings.Index(corpo, `id="bloco-bloqueio"`), strings.Index(corpo, `id="bloco-confirmacao"`)
	if i < 0 || fim < i {
		t.Fatalf("sem o bloco de conversas bloqueadas:\n%s", corpo)
	}
	return corpo[i:fim]
}

func TestBloquearConversaPeloPainel(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirGrupo(jFamilia, "Família")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	f.Emitir(evTexto("A2", jFamilia, jMaria, false, "Maria", "bom dia", tBase.Add(time.Hour)))

	p := blocoBloqueio(t, h.pagina(t, "/ajustes", "dono@x.com"))
	deve(t, p, "Conversas bloqueadas", "Bruno Arruda", `hx-post="/ajustes/bloqueio"`, `hx-target="#bloqueio-outros"`)
	naoDeve(t, p, " checked", `aria-label="Conversas bloqueadas"`)

	st, linha := h.req(t, "POST", "/ajustes/bloqueio", "dono@x.com", marcarForm(jBruno, true), htmx)
	if st != http.StatusOK || !strings.Contains(linha, " checked") || !strings.Contains(linha, `action="/ajustes/bloqueio"`) {
		t.Fatalf("bloquear: %d %s", st, linha)
	}
	pagina := h.pagina(t, "/ajustes", "dono@x.com")
	p = blocoBloqueio(t, pagina)
	deve(t, p, `aria-label="Conversas bloqueadas"`)
	if !strings.Contains(toggleDe(t, p, jBruno), " checked") || strings.Contains(toggleDe(t, p, jFamilia), " checked") {
		t.Fatalf("marcas erradas:\n%s", p)
	}
	// Um bloco não mexe no outro, nem na busca sem JS.
	naoDeve(t, bloco(t, pagina), " checked")
	pagina = h.pagina(t, "/ajustes?bloquear=fam", "dono@x.com")
	deve(t, blocoBloqueio(t, pagina), "Família", `aria-label="Resultado da busca"`)
	naoDeve(t, bloco(t, pagina), `aria-label="Resultado da busca"`)
	deve(t, h.pagina(t, "/ajustes/bloqueio?bloquear=ninguem", "dono@x.com"), "Nada encontrado para “ninguem”")

	if st, _ := h.req(t, "POST", "/ajustes/bloqueio", "dono@x.com", marcarForm(jBruno, false), nil); st != http.StatusOK {
		t.Fatalf("desbloquear = %d", st)
	}
	naoDeve(t, blocoBloqueio(t, h.pagina(t, "/ajustes", "dono@x.com")), " checked")

	if st, _ := h.req(t, "POST", "/ajustes/bloqueio", "outra@x.com", marcarForm(jBruno, true), htmx); st != http.StatusNotFound {
		t.Fatalf("bloquear conversa alheia = %d", st)
	}
	if st, _ := h.req(t, "POST", "/ajustes/bloqueio", "dono@x.com", marcarForm(jBruno, true), map[string]string{"Origin": "https://outro.exemplo.com"}); st != http.StatusForbidden {
		t.Fatalf("outra origem = %d", st)
	}
	if st, _ := h.req(t, "POST", "/ajustes/bloqueio", "", marcarForm(jBruno, true), nil); st != http.StatusUnauthorized {
		t.Fatalf("sem login = %d", st)
	}
}

// O /stream também alimenta agentes: nem ao vivo nem na retomada.
func TestStreamPulaConversaBloqueada(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC", jTarefas, jOutro)
	c := conectar(t, h, tok, "", nil)
	h.req(t, "POST", "/ajustes/bloqueio", "a@x.com", marcarForm(jOutro, true), htmx)
	f.Emitir(evTexto("O1", jOutro, jBruno, false, "Bruno", "bloqueada", time.Now()))
	f.Emitir(evTexto("A1", jTarefas, jBruno, false, "Bruno", "um", time.Now()))
	if _, m := c.proximoEvento(t); m["message_id"] != "A1" {
		t.Fatalf("ao vivo: %v", m)
	}
	c2 := conectar(t, h, tok, "0", nil)
	for _, id := range []string{"T0", "A1"} {
		if _, m := c2.proximoEvento(t); m["message_id"] != id {
			t.Fatalf("retomada: %v, quero %s", m, id)
		}
	}
	c2.nadaMais(t, 100*time.Millisecond)
	h.req(t, "POST", "/ajustes/bloqueio", "a@x.com", marcarForm(jOutro, false), htmx)
	f.Emitir(evTexto("O2", jOutro, jBruno, false, "Bruno", "de volta", time.Now()))
	if _, m := c2.proximoEvento(t); m["message_id"] != "O2" {
		t.Fatalf("desbloqueada: %v", m)
	}
}
