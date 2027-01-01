package mcp_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// marcar liga ou desliga a confirmação automática do chat pelo painel, como
// o toggle faz (POST com htmx e Remote-Email).
func (a *ambiente) marcar(t *testing.T, email string, chat types.JID, ligado bool) {
	t.Helper()
	form := url.Values{"chat": {chat.String()}}
	if ligado {
		form.Set("ligado", "1")
	}
	req, _ := http.NewRequest("POST", a.srv.URL+"/conversas/confirmacao", strings.NewReader(form.Encode()))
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
		t.Fatalf("marcar %s=%v: %d %s", chat, ligado, resp.StatusCode, corpo)
	}
}

// reacoes conta as reações que chegaram ao WhatsApp falso.
func reacoes(f *sessoes.Falso) int {
	n := 0
	for _, e := range f.Envios() {
		if e.Tipo == "reacao" {
			n++
		}
	}
	return n
}

func TestReadAndConfirmChatNaoMarcadoRecusaSemReagir(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("Comprar café"), seg(-time.Hour)))
	tok, cliente := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	if s := erroDe(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Este chat não está liberado para confirmação automática." {
		t.Fatalf("recusa: %q", s)
	}
	if n := reacoes(f); n != 0 || f.Reacao(jTarefas, "T1") != "" {
		t.Fatalf("recusa reagiu (%d)", n)
	}
	b := mustBanco(t, e, "a@x.com")
	if ac := ultimaAcao(t, b); ac.Tool != "read_and_confirm" || ac.Sucesso || ac.Chat != tarefas || ac.ClienteID != cliente {
		t.Fatalf("ação = %+v", ac)
	}
	// Marcado por outra conta não libera para esta.
	fb := e.parear(t, "b@x.com")
	fb.Emitir(evento("TB", jTarefas, jAna, "Ana", txt("no B"), seg(-time.Hour)))
	e.marcar(t, "b@x.com", jTarefas, true)
	erroDe(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if reacoes(f) != 0 {
		t.Fatal("a marca de B liberou o chat de A")
	}
	erroDe(t, cs, "read_and_confirm", map[string]any{})
}

func TestReadAndConfirmLeReageENaoRepete(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	t1, t2 := seg(-50*time.Minute), seg(-40*time.Minute)
	f.Emitir(evento("VELHA", jTarefas, jAna, "Ana", txt("de anteontem"), seg(-30*time.Hour)))
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("Comprar café"), t1))
	f.Emitir(evento("S1", jBruno, jBruno, "Bruno", txt("outro chat"), t2))
	f.Emitir(evento("T2", jTarefas, jEu, "", txt("Pagar a luz"), t2))
	// Entregue atrasada: horário mais velho que T2, mas chegou depois.
	f.Emitir(evento("T3", jTarefas, jAna, "Ana", txt("Ligar para o banco"), t1.Add(-time.Minute)))
	if s := texto(t, cs, "send_message", map[string]any{"recipient": tarefas, "message": "enviada pelo agente"}); !strings.Contains(s, "message_id=") {
		t.Fatalf("send_message: %s", s)
	}

	e.marcar(t, "a@x.com", jTarefas, true)
	r := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	quero := "3 nova(s), ✅ em 3:\n" +
		"[" + h(t1) + "] Ana Lima: Comprar café\n" +
		"[" + h(t2) + "] Eu: Pagar a luz\n" +
		"[" + h(t1.Add(-time.Minute)) + "] Ana Lima: Ligar para o banco"
	if r != quero {
		t.Fatalf("primeira chamada:\n%s\nquero:\n%s", r, quero)
	}
	for _, id := range []string{"T1", "T2", "T3"} {
		if f.Reacao(jTarefas, id) != "✅" {
			t.Errorf("%s sem ✅", id)
		}
	}
	if f.Reacao(jTarefas, "VELHA") != "" || f.Reacao(jBruno, "S1") != "" || reacoes(f) != 3 {
		t.Fatalf("reagiu a mais: %+v", f.Envios())
	}
	// A reação própria vai com remetente vazio; a de Ana, com o JID dela.
	for _, ev := range f.Envios() {
		if ev.Tipo == "reacao" && (ev.ID == "T2" && !ev.Remetente.IsEmpty() || ev.ID == "T1" && ev.Remetente != jAna) {
			t.Errorf("chave da reação: %+v", ev)
		}
	}

	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("segunda chamada: %q", s)
	}
	if reacoes(f) != 3 {
		t.Fatal("a segunda chamada reagiu de novo")
	}
	// A reação de alguém e a edição não são mensagem nova.
	f.Emitir(evento("R1", jTarefas, jAna, "Ana", reacao("T1", "👍"), seg(0)))
	f.Emitir(evento("T4", jTarefas, jAna, "Ana", txt("rascunho"), seg(0)))
	f.Emitir(evento("E4", jTarefas, jAna, "Ana", edicao("T4", "Comprar pão"), seg(0)))
	r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if !strings.HasPrefix(r, "1 nova(s), ✅ em 1:\n[") || !strings.HasSuffix(r, "] Ana Lima: Comprar pão") || f.Reacao(jTarefas, "T4") != "✅" {
		t.Fatalf("nova editada:\n%s", r)
	}

	// Na lista de ações e como escrita, apesar da anotação de leitura.
	b := mustBanco(t, e, "a@x.com")
	if ac := ultimaAcao(t, b); ac.Tool != "read_and_confirm" || !ac.Sucesso || ac.Chat != tarefas {
		t.Fatalf("ação = %+v", ac)
	}
	if l, _ := acoes.ListarEscritas(context.Background(), b, 1); len(l) != 1 || l[0].Tool != "read_and_confirm" {
		t.Fatalf("read_and_confirm fora das escritas: %+v", l)
	}
	if strings.Contains(e.logs.String(), "Comprar") {
		t.Fatal("conteúdo no log do processo")
	}
	// As reações contam nas métricas como as do react_to_message.
	m := e.metricas(t)
	A := `conta="` + e.contaID(t, "a@x.com") + `"`
	serie(t, m, `wa_envios_api_total{`+A+`,acao="reacao",destino="grupo",resultado="ok"} 4`)
	serie(t, m, `mcp_tool_chamadas_total{`+A+`,tool="read_and_confirm",resultado="ok"} 3`)
}

func TestReadAndConfirmPainelMudaNaHora(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("primeira"), seg(-time.Minute)))

	e.marcar(t, "a@x.com", jTarefas, true)
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(s, "1 nova(s)") {
		t.Fatalf("marcado: %q", s)
	}
	e.marcar(t, "a@x.com", jTarefas, false)
	f.Emitir(evento("T2", jTarefas, jAna, "Ana", txt("segunda"), seg(0)))
	if s := erroDe(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.Contains(s, "não está liberado") {
		t.Fatalf("desmarcado: %q", s)
	}
	if f.Reacao(jTarefas, "T2") != "" {
		t.Fatal("desmarcado reagiu")
	}
	// Marcar de novo, sem reiniciar: a posição continua de onde parou.
	e.marcar(t, "a@x.com", jTarefas, true)
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(s, "1 nova(s), ✅ em 1:") || !strings.HasSuffix(s, "segunda") {
		t.Fatalf("marcado de novo: %q", s)
	}
}

func TestReadAndConfirmFalhaDeReacaoVoltaNaProxima(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("VELHA", jTarefas, jAna, "Ana", txt("de anteontem"), seg(-30*time.Hour)))
	f.Emitir(evento("T4", jTarefas, jAna, "Ana", txt("quatro"), seg(-3*time.Minute)))
	e.marcar(t, "a@x.com", jTarefas, true)
	f.Emitir(evento("T5", jTarefas, jAna, "Ana", txt("cinco"), seg(-2*time.Minute)))
	f.Emitir(evento("T6", jTarefas, jAna, "Ana", txt("seis"), seg(-time.Minute)))

	// A primeira reação falha: as outras recebem ✅, mas a posição fica antes de T4.
	f.FalharEnvios(1)
	r := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	l := linhasDe(r)
	if len(l) != 4 || l[0] != "3 nova(s), ✅ em 2; 1 sem reação, voltam na próxima chamada:" ||
		!strings.HasSuffix(l[1], "Ana: quatro (sem ✅)") || !strings.HasSuffix(l[2], "Ana: cinco") || !strings.HasSuffix(l[3], "Ana: seis") {
		t.Fatalf("com falha:\n%s", r)
	}
	if f.Reacao(jTarefas, "T4") != "" || f.Reacao(jTarefas, "T5") != "✅" {
		t.Fatal("reações erradas")
	}
	// A que falhou volta, com as seguintes (✅ de novo não muda nada).
	r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if !strings.HasPrefix(r, "3 nova(s), ✅ em 3:\n") || !strings.Contains(r, "quatro") || strings.Contains(r, "sem ✅") || strings.Contains(r, "anteontem") {
		t.Fatalf("depois da falha:\n%s", r)
	}
	if f.Reacao(jTarefas, "T4") != "✅" {
		t.Fatal("T4 continua sem ✅")
	}
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("terceira: %q", s)
	}

	// Sem conexão: na primeira falha desiste das outras (falhariam igual),
	// nada avança e o motivo aparece.
	f.Emitir(evento("T7", jTarefas, jAna, "Ana", txt("sete"), seg(0)))
	f.Emitir(evento("T8", jTarefas, jAna, "Ana", txt("oito"), seg(0)))
	f.FalharEnviosCom(1, sessoes.ErrNaoConectado)
	r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if !strings.HasPrefix(r, "2 nova(s), ✅ em 0; 2 sem reação, voltam na próxima chamada (a conta não está conectada ao WhatsApp agora):") ||
		f.Reacao(jTarefas, "T8") != "" {
		t.Fatalf("desconectada:\n%s", r)
	}
	if r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(r, "2 nova(s), ✅ em 2:") {
		t.Fatalf("reconectada:\n%s", r)
	}
}

func TestReadAndConfirmPrimeiraChamadaVazia(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("VELHA", jTarefas, jAna, "Ana", txt("de anteontem"), seg(-30*time.Hour)))
	e.marcar(t, "a@x.com", jTarefas, true)
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("primeira: %q", s)
	}
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("nova"), seg(0)))
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(s, "1 nova(s)") || strings.Contains(s, "anteontem") {
		t.Fatalf("segunda: %q", s)
	}
}

func TestReadAndConfirmSinceReleSemVoltarAPosicao(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("de duas horas"), seg(-2*time.Hour)))
	e.marcar(t, "a@x.com", jTarefas, true)
	f.Emitir(evento("T2", jTarefas, jAna, "Ana", txt("de uma hora"), seg(-time.Hour)))
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(s, "2 nova(s), ✅ em 2:") {
		t.Fatalf("primeira: %q", s)
	}

	desde := seg(-90 * time.Minute).In(mensagens.Brasilia).Format("2006-01-02T15:04:05")
	r := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas, "since": desde})
	if !strings.HasPrefix(r, "1 nova(s), ✅ em 1:") || !strings.Contains(r, "de uma hora") || strings.Contains(r, "de duas horas") {
		t.Fatalf("since:\n%s", r)
	}
	// A posição não voltou: a chamada normal não traz nada.
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("depois do since: %q", s)
	}
	// Uma nova chega; since relê as antigas e a nova, e a chamada normal não repete a nova.
	f.Emitir(evento("T3", jTarefas, jAna, "Ana", txt("agora"), seg(0)))
	r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas, "since": seg(-3 * time.Hour).Format(time.RFC3339)})
	if !strings.HasPrefix(r, "3 nova(s), ✅ em 3:") {
		t.Fatalf("since com a nova:\n%s", r)
	}
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("depois do since com a nova: %q", s)
	}
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas, "since": time.Now().Add(time.Minute).Format(time.RFC3339)}); s != "Nenhuma mensagem nova." {
		t.Fatalf("since no futuro: %q", s)
	}
	if s := erroDe(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas, "since": "ontem"}); !strings.Contains(s, "since inválido") {
		t.Fatalf("since inválido: %q", s)
	}
}

func TestReadAndConfirmLoteDe50(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	for i := range 52 {
		f.Emitir(evento(fmt.Sprintf("L%02d", i), jTarefas, jAna, "Ana", txt(fmt.Sprintf("item %02d", i)), seg(time.Duration(i-60)*time.Minute)))
	}
	e.marcar(t, "a@x.com", jTarefas, true)
	r := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if l := linhasDe(r); len(l) != 51 || l[0] != "50 nova(s), ✅ em 50; há mais, chame de novo:" || !strings.HasSuffix(l[50], "item 49") {
		t.Fatalf("primeiro lote: %d linhas, %q … %q", len(l), l[0], l[len(l)-1])
	}
	r = texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas})
	if l := linhasDe(r); len(l) != 3 || l[0] != "2 nova(s), ✅ em 2:" || !strings.HasSuffix(l[1], "item 50") {
		t.Fatalf("segundo lote:\n%s", r)
	}
}

func TestReadAndConfirmAnotacoes(t *testing.T) {
	a := subir(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if tl.Name != "read_and_confirm" {
			continue
		}
		an := tl.Annotations
		if an == nil || !an.ReadOnlyHint || an.DestructiveHint == nil || *an.DestructiveHint || !an.IdempotentHint ||
			an.OpenWorldHint == nil || *an.OpenWorldHint {
			t.Fatalf("anotações %+v", an)
		}
		if !strings.Contains(tl.Description, "✅") || len(tl.Description) > 2048 {
			t.Fatalf("descrição (%d bytes): %s", len(tl.Description), tl.Description)
		}
		esq := tl.InputSchema.(map[string]any)
		if r, _ := esq["required"].([]any); len(r) != 1 || r[0] != "chat_jid" {
			t.Fatalf("obrigatórios: %v", esq["required"])
		}
		if _, ok := esq["properties"].(map[string]any)["since"]; !ok {
			t.Fatal("sem since")
		}
		return
	}
	t.Fatal("falta read_and_confirm")
}

// Cliente com a lista de tools do fork em cache chama ler_e_confirmar com
// desde; o hub atende como read_and_confirm, sem anunciar o nome antigo.
func TestReadAndConfirmPeloNomeDoFork(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")
	f.Emitir(evento("T1", jTarefas, jAna, "Ana", txt("de duas horas"), seg(-2*time.Hour)))
	e.marcar(t, "a@x.com", jTarefas, true)
	f.Emitir(evento("T2", jTarefas, jAna, "Ana", txt("de uma hora"), seg(-time.Hour)))

	if s := texto(t, cs, "ler_e_confirmar", map[string]any{"chat_jid": tarefas}); !strings.HasPrefix(s, "2 nova(s), ✅ em 2:") {
		t.Fatalf("pelo nome do fork: %q", s)
	}
	if s := texto(t, cs, "read_and_confirm", map[string]any{"chat_jid": tarefas}); s != "Nenhuma mensagem nova." {
		t.Fatalf("a posição é a mesma do read_and_confirm: %q", s)
	}
	desde := seg(-90 * time.Minute).In(mensagens.Brasilia).Format("2006-01-02T15:04:05")
	r := texto(t, cs, "ler_e_confirmar", map[string]any{"chat_jid": tarefas, "desde": desde})
	if !strings.HasPrefix(r, "1 nova(s), ✅ em 1:") || !strings.Contains(r, "de uma hora") {
		t.Fatalf("desde vira since:\n%s", r)
	}
	if s := erroDe(t, cs, "ler_e_confirmar", map[string]any{"chat_jid": tarefas, "desde": "ontem"}); !strings.Contains(s, "since inválido") {
		t.Fatalf("desde inválido: %q", s)
	}
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if tl.Name == "ler_e_confirmar" {
			t.Fatal("ler_e_confirmar apareceu no tools/list")
		}
	}
}
