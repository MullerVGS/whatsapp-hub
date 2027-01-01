package mcp_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

const recusaBloqueada = "bloqueou esta conversa para agentes"

// bloquear liga ou desliga o bloqueio da conversa pelo painel.
func (a *ambiente) bloquear(t *testing.T, email, chat string, ligado bool) {
	t.Helper()
	form := url.Values{"chat": {chat}}
	if ligado {
		form.Set("ligado", "1")
	}
	req, _ := http.NewRequest("POST", a.srv.URL+"/conversas/bloqueio", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-Email", email)
	req.Header.Set("HX-Request", "true")
	resp, err := a.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	corpo, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(corpo), " checked") != ligado {
		t.Fatalf("bloquear %s=%v: %d %s", chat, ligado, resp.StatusCode, corpo)
	}
}

// Toda tool do tools/list precisa de um caso aqui: uma tool nova que leia ou
// escreva numa conversa entra com o que tentaria na bloqueada.
func TestConversaBloqueadaNenhumaToolLeNemEnvia(t *testing.T) {
	const grupoB, segredo = "120363000000000077@g.us", "abacaxi"
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	b, _ := e.banco(t, "a@x.com")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	jGrupoB := jid(t, grupoB)
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirGrupo(jTarefas, "Tarefas")
	f.DefinirGrupo(jGrupoB, "Família")
	e.encher(t, f, jBruno, jGrupoB, jTarefas, segredo)
	gravarMidia(t, f, b, jBruno.String(), "D1", "document", segredo+".pdf", "application/pdf", pdf)
	path := jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1"})["path"].(string)
	e.marcar(t, "a@x.com", jBruno, true)
	enviadas := len(f.Envios())

	e.bloquear(t, "a@x.com", jBruno.String(), true)
	e.bloquear(t, "a@x.com", grupoB, true)
	// Continua chegando depois do bloqueio.
	f.Emitir(evento("P9", jBruno, jBruno, "Bruno", txt(segredo+" depois"), seg(0)))
	if m, err := b.Mensagem(context.Background(), jBruno.String(), "P9"); err != nil || m.Texto != segredo+" depois" {
		t.Fatalf("a mensagem não foi guardada: %+v %v", m, err)
	}

	br := jBruno.String()
	semErro, recusa := false, true
	casos := map[string][]struct {
		args   map[string]any
		recusa bool
	}{
		"list_chats": {{map[string]any{}, semErro}, {map[string]any{"query": "Bruno"}, semErro}},
		"list_messages": {{map[string]any{"limit": 100}, semErro}, {map[string]any{"query": segredo}, semErro},
			{map[string]any{"chat_jid": br}, recusa}, {map[string]any{"chat_jid": grupoB}, recusa},
			{map[string]any{"chat_jid": br, "query": segredo}, recusa}, {map[string]any{"sender_phone_number": jBruno.User}, recusa}},
		"search_contacts":            {{map[string]any{"query": "Bruno"}, semErro}},
		"get_chat":                   {{map[string]any{"chat_jid": br}, semErro}},
		"get_direct_chat_by_contact": {{map[string]any{"sender_phone_number": jBruno.User}, semErro}},
		"get_contact_chats":          {{map[string]any{"jid": br}, recusa}, {map[string]any{"jid": jAna.String()}, semErro}},
		"get_last_interaction":       {{map[string]any{"jid": br}, recusa}, {map[string]any{"jid": jAna.String()}, semErro}},
		"get_message_context": {{map[string]any{"message_id": "P1"}, recusa}, {map[string]any{"message_id": "F1", "chat_jid": grupoB}, recusa},
			{map[string]any{"message_id": "T1", "before": 5, "after": 5}, semErro}},
		"get_chats_activity": {{map[string]any{"max_messages_per_chat": 50, "with_ids": true}, semErro}},
		"find_mentions":      {{map[string]any{"terms": []string{segredo}}, semErro}},
		"get_new_messages":   {{map[string]any{}, semErro}, {map[string]any{"since": seg(-3 * time.Hour).Format(time.RFC3339)}, semErro}, {map[string]any{"chat_jid": br}, recusa}},
		"read_and_confirm":   {{map[string]any{"chat_jid": br}, recusa}},
		"get_media":          {{map[string]any{"message_id": "D1"}, recusa}},
		"create_upload_url":  {{map[string]any{}, semErro}},
		"send_message":       {{map[string]any{"recipient": br, "message": "oi"}, recusa}, {map[string]any{"recipient": "+" + jBruno.User, "message": "oi"}, recusa}, {map[string]any{"recipient": grupoB, "message": "oi"}, recusa}},
		"send_file": {{map[string]any{"recipient": br, "file_base64": "b2k="}, recusa},
			{map[string]any{"recipient": jAna.String(), "file_path": path}, recusa},
			{map[string]any{"recipient": jAna.String(), "file_path": "midia/x/../" + strings.TrimPrefix(path, "midia/")}, recusa}},
		"react_to_message": {{map[string]any{"message_id": "P1"}, recusa}},
		"edit_message":     {{map[string]any{"message_id": "P2", "message": "x"}, recusa}},
		"delete_message":   {{map[string]any{"message_id": "P2"}, recusa}},
		"update_group":     {{map[string]any{"chat_jid": grupoB, "name": "Outro"}, recusa}, {map[string]any{"chat_jid": jTarefas.String(), "file_path": path}, recusa}},
	}
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		cc := casos[tool.Name]
		if len(cc) == 0 {
			t.Errorf("%s: sem caso para a conversa bloqueada", tool.Name)
		}
		for _, c := range cc {
			s, erro := chamar(t, cs, tool.Name, c.args)
			// A busca repete o termo pedido: só o resto conta.
			if strings.Contains(strings.ReplaceAll(s, `"`+segredo+`"`, ""), segredo) {
				t.Errorf("%s %v mostrou a conversa bloqueada:\n%s", tool.Name, c.args, s)
			}
			if erro != c.recusa || c.recusa && !strings.Contains(s, recusaBloqueada) {
				t.Errorf("%s %v: erro=%v, quero %v:\n%s", tool.Name, c.args, erro, c.recusa, s)
			}
		}
	}
	if n := len(f.Envios()); n != enviadas {
		t.Errorf("foi ao WhatsApp: %+v", f.Envios()[enviadas:])
	}

	// O nome aparece, com a marca; o resto das conversas segue igual.
	for _, s := range []string{texto(t, cs, "list_chats", nil), texto(t, cs, "search_contacts", map[string]any{"query": "Bruno"}), texto(t, cs, "get_chat", map[string]any{"chat_jid": br})} {
		if !strings.Contains(s, "Bruno Arruda") || !strings.Contains(s, "bloqueada para agentes") {
			t.Errorf("sem a marca: %s", s)
		}
	}
	if s := texto(t, cs, "list_messages", map[string]any{"chat_jid": jTarefas.String()}); !strings.Contains(s, "Comprar café") || !strings.Contains(s, "Bruno Arruda: no grupo") {
		t.Errorf("grupo não bloqueado: %s", s)
	}
	if s := texto(t, cs, "find_mentions", map[string]any{"terms": []string{segredo}}); !strings.Contains(s, "0 mensagens") {
		t.Errorf("a contagem incluiu a bloqueada: %s", s)
	}

	// Desbloqueada, tudo volta, inclusive o que chegou no meio.
	e.bloquear(t, "a@x.com", br, false)
	if s := texto(t, cs, "list_messages", map[string]any{"chat_jid": br}); !strings.Contains(s, segredo+" depois") {
		t.Errorf("depois de desbloquear: %s", s)
	}
	texto(t, cs, "send_message", map[string]any{"recipient": br, "message": "oi"})
}

// encher enche as conversas do teste acima.
func (e *ambienteEventos) encher(t *testing.T, f interface{ Emitir(any) }, pessoa, grupoB, aberto types.JID, segredo string) {
	t.Helper()
	f.Emitir(evento("P1", pessoa, pessoa, "Bruno", txt(segredo+" um"), seg(-50*time.Minute)))
	f.Emitir(evento("P2", pessoa, jEu, "", txt(segredo+" meu"), seg(-time.Minute)))
	f.Emitir(evento("F1", grupoB, jAna, "Ana", txt(segredo+" no grupo"), seg(-30*time.Minute)))
	f.Emitir(evento("T1", aberto, jAna, "Ana", txt("Comprar café"), seg(-40*time.Minute)))
	f.Emitir(evento("T2", aberto, pessoa, "Bruno", txt("no grupo"), seg(-35*time.Minute)))
}

func TestConversaBloqueadaPorOutroEndereco(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	ctx := context.Background()
	com, sem, lid, soLID := "5527900000011@s.whatsapp.net", "552700000011", jid(t, "990000000000011@lid"), jid(t, "990000000000022@lid")
	tel := jid(t, "5527900000022@s.whatsapp.net")
	for _, j := range []string{com, soLID.String()} {
		gravar(t, b, mensagens.Mensagem{ID: "M" + j[:6], ChatJID: j, Remetente: j, Em: time.Now(), Texto: "oi"})
		a.bloquear(t, "a@x.com", j, true)
	}
	f.MapearLID(lid, jid(t, com))
	f.MapearLID(soLID, tel)
	for _, para := range []string{com, "+55 27 90000-0011", sem, lid.String(), soLID.String(), tel.String()} {
		if s := erroDe(t, cs, "send_message", map[string]any{"recipient": para, "message": "oi"}); !strings.Contains(s, recusaBloqueada) {
			t.Errorf("%s: %s", para, s)
		}
	}
	if len(f.Envios()) != 0 {
		t.Fatalf("enviou: %+v", f.Envios())
	}
	// A junção do LID com o telefone leva o bloqueio junto.
	if _, err := b.Reconciliar(ctx, map[string]string{soLID.User: tel.User}, nil); err != nil {
		t.Fatal(err)
	}
	if ch, err := b.Chat(ctx, tel.String()); err != nil || !ch.Bloqueada {
		t.Fatalf("depois da junção: %+v %v", ch, err)
	}
	// Outra conta com o mesmo contato não é afetada.
	fb := a.parear(t, "b@x.com")
	csB := a.conectar(t, a.tokenDireto(t, "b@x.com", "cli"), "")
	texto(t, csB, "send_message", map[string]any{"recipient": com, "message": "oi"})
	if len(fb.Envios()) != 1 {
		t.Fatal("o bloqueio de A valeu para B")
	}
}

func TestBloquearInvalidaOsLinksDaConversa(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	gravarMidia(t, f, b, bruno, "D1", "document", "a.pdf", "application/pdf", pdf)
	gravarMidia(t, f, b, ana, "D2", "document", "b.pdf", "application/pdf", pdf)
	link := func(id string) string {
		return jsonDe(t, cs, "get_media", map[string]any{"message_id": id})["download_url"].(string)
	}
	u1, u2 := link("D1"), link("D2")
	a.bloquear(t, "a@x.com", bruno, true)
	for u, quero := range map[string]int{u1: http.StatusNotFound, u2: http.StatusOK} {
		if r, _ := a.get(t, "GET", u, nil, nil); r.StatusCode != quero {
			t.Errorf("link = %d, quero %d", r.StatusCode, quero)
		}
	}
}
