package servidor_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestBloquearConversaPeloPainel(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirGrupo(jFamilia, "Família")
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "oi", tBase))
	f.Emitir(evTexto("A2", jFamilia, jMaria, false, "Maria", "bom dia", tBase.Add(time.Hour)))

	p := h.pagina(t, "/conversas", "dono@x.com")
	deve(t, p, "Bruno Arruda", `hx-post="/conversas/bloqueio"`, `id="total-bloqueio">0<`)
	naoDeve(t, p, " checked", `id="marcadas"`)

	st, linha := h.req(t, "POST", "/conversas/bloqueio", "dono@x.com", marcarForm(jBruno, true), htmx)
	if st != http.StatusOK || !strings.Contains(linha, " checked") || !strings.Contains(linha, `id="total-bloqueio" hx-swap-oob="true">1</span>`) {
		t.Fatalf("bloquear: %d %s", st, linha)
	}
	p = h.pagina(t, "/conversas", "dono@x.com")
	deve(t, p, `id="marcadas"`, `id="total-bloqueio">1<`)
	if !strings.Contains(toggleDe(t, p, jBruno), " checked") || strings.Contains(toggleDe(t, p, jFamilia), " checked") {
		t.Fatalf("marcas erradas:\n%s", p)
	}
	// Uma aba não mexe na outra, mas a outra avisa que a conversa está bloqueada.
	p = h.pagina(t, abaConf, "dono@x.com")
	naoDeve(t, p, " checked")
	deve(t, toggleDe(t, p, jBruno), "Bloqueada")
	naoDeve(t, toggleDe(t, p, jFamilia), "Bloqueada")

	if st, _ := h.req(t, "POST", "/conversas/bloqueio", "dono@x.com", marcarForm(jBruno, false), nil); st != http.StatusOK {
		t.Fatalf("desbloquear = %d", st)
	}
	naoDeve(t, h.pagina(t, "/conversas", "dono@x.com"), " checked")

	if st, _ := h.req(t, "POST", "/conversas/bloqueio", "outra@x.com", marcarForm(jBruno, true), htmx); st != http.StatusNotFound {
		t.Fatalf("bloquear conversa alheia = %d", st)
	}
	if st, _ := h.req(t, "POST", "/conversas/bloqueio", "dono@x.com", marcarForm(jBruno, true), map[string]string{"Origin": "https://outro.exemplo.com"}); st != http.StatusForbidden {
		t.Fatalf("outra origem = %d", st)
	}
	if st, _ := h.req(t, "POST", "/conversas/bloqueio", "", marcarForm(jBruno, true), nil); st != http.StatusUnauthorized {
		t.Fatalf("sem login = %d", st)
	}
}

// O /stream também alimenta agentes: nem ao vivo nem na retomada.
func TestStreamPulaConversaBloqueada(t *testing.T) {
	h := subirHubComStream(t, 0)
	f := comConversas(t, h, "a@x.com")
	tok := criarToken(t, h, "a@x.com", "PC", jTarefas, jOutro)
	c := conectar(t, h, tok, "", nil)
	h.req(t, "POST", "/conversas/bloqueio", "a@x.com", marcarForm(jOutro, true), htmx)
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
	h.req(t, "POST", "/conversas/bloqueio", "a@x.com", marcarForm(jOutro, false), htmx)
	f.Emitir(evTexto("O2", jOutro, jBruno, false, "Bruno", "de volta", time.Now()))
	if _, m := c2.proximoEvento(t); m["message_id"] != "O2" {
		t.Fatalf("desbloqueada: %v", m)
	}
}
