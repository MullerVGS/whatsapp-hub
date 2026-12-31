package mcp_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Os dados destes testes entram pelo cliente falso e pela ingestão, como as
// mensagens de um número pareado.

var (
	jEu      = types.NewJID("5527900000000", types.DefaultUserServer)
	jBruno   = types.NewJID("5527900000001", types.DefaultUserServer)
	jAna     = types.NewJID("5527900000002", types.DefaultUserServer)
	jVelho   = types.NewJID("5527900000003", types.DefaultUserServer)
	jMaria   = types.NewJID("5527900000005", types.DefaultUserServer)
	jTarefas = types.NewJID("120363000000000001", types.GroupServer)
	jFamilia = types.NewJID("120363000000000002", types.GroupServer)
	jDeB     = types.NewJID("5527900000009", types.DefaultUserServer)
)

// longaZapizi tem 1.274 caracteres.
var longaZapizi = "Boa noite, Bruno, sobre a Zapizi " + strings.Repeat("á", 1241)

type ambienteIngestao struct {
	*ambiente
	falsos *sessoes.Falsos
	g      *sessoes.Gerente
}

// subirComIngestao liga o serviço com um gerente de sessões sobre o cliente
// falso e a ingestão ouvindo esse gerente, como o main faz.
func subirComIngestao(t *testing.T) *ambienteIngestao {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	a := &ambiente{contas: store, logs: &logSeguro{}, bancos: mensagens.NovosBancos(store.Pasta)}
	a.chaves = cifrateste.Cifrar(t, store, a.bancos)
	log := slog.New(slog.NewTextHandler(a.logs, nil))

	falsos := sessoes.NovosFalsos()
	g := sessoes.NovoGerente(store, falsos.Fabrica(), log)
	g.BackoffMin, g.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	g.EsperaConexao, g.EsperaCodigo, g.VerificarACada = time.Second, time.Second, 20*time.Millisecond
	ing := ingestao.Novo(a.bancos, log)
	ing.Ligar(g)
	if err := g.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.Parar()
		ing.Parar()
		a.bancos.Fechar()
	})

	a.srv = httptest.NewUnstartedServer(nil)
	a.srv.Start()
	t.Cleanup(a.srv.Close)
	a.auth, err = oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: a.srv.URL, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.auth.Fechar() })
	a.srv.Config.Handler = servidor.Novo(servidor.Opcoes{
		Contas: store, Gerente: g, Log: log, OAuth: a.auth, Mensagens: a.bancos, Versao: "teste",
	})
	a.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &ambienteIngestao{ambiente: a, falsos: falsos, g: g}
}

// parear cria a conta e conclui o pareamento pelo falso.
func (a *ambienteIngestao) parear(t *testing.T, email string) *sessoes.Falso {
	t.Helper()
	c, err := a.contas.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.g.Parear(context.Background(), c.ID, "5527900000000"); err != nil {
		t.Fatal(err)
	}
	f := a.falsos.Da(c.ID)
	f.DefinirProprio(jEu)
	if err := f.ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	return f
}

func evento(id string, chat, de types.JID, push string, m *waE2E.Message, em time.Time) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: de, IsFromMe: de == jEu, IsGroup: chat.Server == types.GroupServer},
			ID:            id, PushName: push, Timestamp: em,
		},
		Message: m,
	}
}

func txt(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }

// povoarPelaIngestao monta as conversas de A e de B pelo cliente falso.
func (a *ambienteIngestao) povoarPelaIngestao(t *testing.T) {
	t.Helper()
	f := a.parear(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirContato(jVelho, types.ContactInfo{FullName: "Velho Amigo"})
	f.DefinirGrupo(jTarefas, "Tarefas")
	f.DefinirGrupo(jFamilia, "Família")
	for _, e := range []*events.Message{
		evento("S1", jBruno, jBruno, "Bruno", txt("Favor olhar e incrementar"), brt(15, 18, 30)),
		evento("S2", jBruno, jBruno, "Bruno", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			FileName: proto.String("Zapizi-EAP.pdf"), Mimetype: proto.String("application/pdf")}}, brt(15, 18, 31)),
		evento("S3", jBruno, jEu, "", txt(longaZapizi), brt(15, 23, 57)),
		evento("DUP", jBruno, jBruno, "Bruno", txt("id repetido no Bruno"), brt(14, 8, 0)),
		evento("G1", jTarefas, jAna, "Ana", txt("Comprar café para a ZAPIZI"), brt(16, 9, 0)),
		evento("G2", jTarefas, jBruno, "Bruno", txt("zapizinho não conta"), brt(16, 9, 5)),
		evento("G3", jTarefas, jEu, "", txt("Francisco Muñoz chegou"), brt(16, 9, 10)),
		evento("G4", jTarefas, jAna, "Ana", txt("ok"), brt(16, 9, 20)),
		evento("F1", jFamilia, jMaria, "Maria", txt("Zapizi-POS e (zapizi)."), brt(16, 10, 0)),
		evento("DUP", jFamilia, jMaria, "Maria", txt("id repetido na Família"), brt(16, 10, 30)),
		evento("V1", jVelho, jVelho, "Velho", txt("quanto tempo, zapizi"), brt(1, 12, 0)),
		evento("ST", types.StatusBroadcastJID, jAna, "Ana", txt("zapizi no status"), brt(16, 8, 0)),
	} {
		f.Emitir(e)
	}
	f.Emitir(&events.Archive{JID: jVelho, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}})

	fb := a.parear(t, "b@x.com")
	fb.Emitir(evento("B1", jDeB, jDeB, "B", txt("zapizi de B"), brt(16, 9, 30)))
}

// h é a hora como o formato único mostra (com o ano quando não é o atual).
func h(t time.Time) string { return mensagens.Hora(t, time.Time{}) }

func linhasDe(s string) []string { return strings.Split(s, "\n") }

func exigir(t *testing.T, nome, saida string, tem, naoTem []string) {
	t.Helper()
	for _, x := range tem {
		if !strings.Contains(saida, x) {
			t.Errorf("%s: falta %q:\n%s", nome, x, saida)
		}
	}
	for _, x := range naoTem {
		if strings.Contains(saida, x) {
			t.Errorf("%s: sobra %q:\n%s", nome, x, saida)
		}
	}
}

func TestSearchContacts(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	if got := texto(t, cs, "search_contacts", map[string]any{"query": "brun"}); got != "1 contato\n- Bruno Arruda · +5527900000001" {
		t.Errorf("por nome:\n%s", got)
	}
	// Telefone formatado busca pelos dígitos; grupos e status ficam de fora.
	exigir(t, "telefone", texto(t, cs, "search_contacts", map[string]any{"query": "+55 27 90000-0001"}),
		[]string{"1 contato", "Bruno Arruda · +5527900000001"}, []string{"@"})
	// Como no fork, contato é quem tem chat individual: a Ana só escreveu no grupo.
	exigir(t, "todos", texto(t, cs, "search_contacts", map[string]any{"query": "55279"}),
		[]string{"2 contatos", "Bruno Arruda", "Velho Amigo"}, []string{"Ana", "Tarefas", "Família", "status", "@", "5527900000009"})
	if got := texto(t, cs, "search_contacts", map[string]any{"query": "ninguém"}); got != "0 contatos" {
		t.Errorf("sem achados: %q", got)
	}
}

func TestGetChat(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	got := linhasDe(texto(t, cs, "get_chat", map[string]any{"chat_jid": jBruno.String()}))
	if len(got) != 2 || got[0] != "Horário de Brasília" ||
		!strings.HasPrefix(got[1], "- Bruno Arruda (individual) · última "+h(brt(15, 23, 57))+": Boa noite, Bruno, sobre a Zapizi") ||
		!strings.HasSuffix(got[1], "… (cortada: 1.274 caracteres)") {
		t.Errorf("get_chat:\n%s", strings.Join(got, "\n"))
	}
	exigir(t, "sem última", texto(t, cs, "get_chat", map[string]any{"chat_jid": jVelho.String(), "include_last_message": false}),
		[]string{"- Velho Amigo (individual, arquivada) · última " + h(brt(1, 12, 0))}, []string{"quanto tempo"})
	exigir(t, "grupo", texto(t, cs, "get_chat", map[string]any{"chat_jid": jTarefas.String()}),
		[]string{"- Tarefas (grupo) · última " + h(brt(16, 9, 20)) + ": ok"}, nil)
	// O chat de B não existe para A.
	if got := texto(t, cs, "get_chat", map[string]any{"chat_jid": jDeB.String()}); got != "Nenhuma conversa com esse chat_jid." {
		t.Errorf("chat de B: %q", got)
	}
}

func TestGetDirectChatByContact(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	for _, numero := range []string{"+55 (27) 90000-0001", "5527900000001", "27900000001", jBruno.String()} {
		exigir(t, numero, texto(t, cs, "get_direct_chat_by_contact", map[string]any{"sender_phone_number": numero}),
			[]string{"Horário de Brasília\n- Bruno Arruda (individual) · chat_jid=" + jBruno.String() + " · última " + h(brt(15, 23, 57))},
			[]string{"Ana", "Tarefas"})
	}
	for _, numero := range []string{jTarefas.String(), "5527900000009", "12"} {
		if got := texto(t, cs, "get_direct_chat_by_contact", map[string]any{"sender_phone_number": numero}); got != "Nenhuma conversa individual com esse número." {
			t.Errorf("%s: %q", numero, got)
		}
	}
}

func TestGetContactChats(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	for _, jid := range []string{jBruno.String(), "+55 27 90000-0001"} {
		got := linhasDe(texto(t, cs, "get_contact_chats", map[string]any{"jid": jid}))
		quer := []string{
			"Horário de Brasília · 2 conversas",
			"- Tarefas (grupo) · chat_jid=" + jTarefas.String() + " · última " + h(brt(16, 9, 20)) + ": ok",
			"- Bruno Arruda (individual) · chat_jid=" + jBruno.String() + " · última " + h(brt(15, 23, 57)) + ": Boa noite",
		}
		if len(got) != len(quer) {
			t.Fatalf("%s:\n%s", jid, strings.Join(got, "\n"))
		}
		for i, q := range quer {
			if !strings.HasPrefix(got[i], q) {
				t.Errorf("%s linha %d = %q, queria começo %q", jid, i, got[i], q)
			}
		}
	}
	exigir(t, "paginado", texto(t, cs, "get_contact_chats", map[string]any{"jid": jBruno.String(), "limit": 1}),
		[]string{"Tarefas", "Há mais conversas: page=1"}, []string{"Bruno Arruda"})
	exigir(t, "página 1", texto(t, cs, "get_contact_chats", map[string]any{"jid": jBruno.String(), "limit": 1, "page": 1}),
		[]string{"página 1", "Bruno Arruda"}, []string{"Tarefas"})
	// Maria só escreveu na Família; o status da Ana não conta.
	exigir(t, "ana", texto(t, cs, "get_contact_chats", map[string]any{"jid": jAna.String()}),
		[]string{"1 conversa", "Tarefas"}, []string{"status", "Família"})
}

func TestGetLastInteraction(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	got := texto(t, cs, "get_last_interaction", map[string]any{"jid": jAna.String()})
	quer := "Período: " + h(brt(16, 9, 20)) + " → " + h(brt(16, 9, 20)) + " (horário de Brasília) · 1 conversa · 1 mensagem\n" +
		"## Tarefas (grupo)\n" +
		"[" + h(brt(16, 9, 20)) + " id=G4] Ana Lima: ok"
	if got != quer {
		t.Errorf("get_last_interaction:\n%s\nqueria:\n%s", got, quer)
	}
	// Pelo telefone, e sem ID; a mensagem do status não é interação.
	sem := texto(t, cs, "get_last_interaction", map[string]any{"jid": "+55 27 90000-0002", "with_ids": false})
	exigir(t, "sem ids", sem, []string{"] Ana Lima: ok"}, []string{"id=", "status"})
	// A do Bruno mais recente é a do grupo, depois da minha no chat dele.
	exigir(t, "bruno", texto(t, cs, "get_last_interaction", map[string]any{"jid": jBruno.String()}),
		[]string{"## Tarefas (grupo)", "id=G2] Bruno Arruda: zapizinho"}, nil)
	if got := texto(t, cs, "get_last_interaction", map[string]any{"jid": jDeB.String()}); got != "Nenhuma mensagem com esse contato." {
		t.Errorf("contato de B: %q", got)
	}
}

func TestGetMessageContext(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	// O alvo cortado em toda outra tool vem inteiro aqui.
	got := linhasDe(texto(t, cs, "get_message_context", map[string]any{"message_id": "S3", "before": 1}))
	if len(got) != 4 ||
		got[0] != "Período: "+h(brt(15, 18, 31))+" → "+h(brt(15, 23, 57))+" (horário de Brasília) · 1 conversa · 2 mensagens" ||
		got[1] != "## Bruno Arruda (individual)" ||
		got[2] != "["+h(brt(15, 18, 31))+" id=S2] Bruno Arruda: [documento: Zapizi-EAP.pdf]" ||
		got[3] != "» ["+h(brt(15, 23, 57))+" id=S3] Eu: "+longaZapizi {
		t.Errorf("alvo inteiro:\n%s", strings.Join(got, "\n"))
	}

	// Como vizinha, a mesma mensagem vem cortada; o alvo é marcado.
	viz := texto(t, cs, "get_message_context", map[string]any{"message_id": "S2", "before": 1, "after": 1})
	l := linhasDe(viz)
	if len(l) != 5 || !strings.HasPrefix(l[2], "["+h(brt(15, 18, 30))+" id=S1]") || !strings.HasPrefix(l[3], "» ") ||
		!strings.HasSuffix(l[4], "… (cortada: 1.274 caracteres; get_message_context com o id para ler inteira)") {
		t.Errorf("vizinhas:\n%s", viz)
	}

	// Padrão: 5 antes e 5 depois, no mesmo chat.
	exigir(t, "padrão", texto(t, cs, "get_message_context", map[string]any{"message_id": "G2"}),
		[]string{"## Tarefas (grupo)", "id=G1] Ana Lima: Comprar café", "» [" + h(brt(16, 9, 5)) + " id=G2] Bruno Arruda: zapizinho",
			"id=G4] Ana Lima: ok", "1 conversa · 4 mensagens"},
		[]string{"Família", "Bruno Arruda (individual)"})

	// ID repetido em dois chats: sem chat_jid, o mais recente; com chat_jid, o pedido.
	exigir(t, "dup", texto(t, cs, "get_message_context", map[string]any{"message_id": "DUP", "before": 0, "after": 0}),
		[]string{"## Família (grupo)", "» [" + h(brt(16, 10, 30)) + " id=DUP] Maria: id repetido na Família"}, []string{"Bruno"})
	exigir(t, "dup no bruno", texto(t, cs, "get_message_context", map[string]any{"message_id": "DUP", "chat_jid": jBruno.String(), "before": 0, "after": 1}),
		[]string{"## Bruno Arruda (individual)", "id repetido no Bruno", "id=S1]"}, []string{"Família"})

	exigir(t, "sem ids", texto(t, cs, "get_message_context", map[string]any{"message_id": "S3", "with_ids": false}),
		[]string{"» [" + h(brt(15, 23, 57)) + "] Eu: " + longaZapizi}, []string{"id=", "@"})
	if got := texto(t, cs, "get_message_context", map[string]any{"message_id": "B1"}); got != "Nenhuma mensagem com esse message_id." {
		t.Errorf("mensagem de B: %q", got)
	}
}

func TestGetChatsActivity(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	got := texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-12-16T00:00", "before": "2026-12-16T12:00"})
	quer := []string{
		"Período: " + h(brt(16, 0, 0)) + " → " + h(brt(16, 12, 0)) + " (horário de Brasília) · 2 conversas · 6 mensagens",
		"## Tarefas (grupo) · 4 mensagens de 2 pessoas",
		"[" + h(brt(16, 9, 0)) + "] Ana Lima: Comprar café para a ZAPIZI",
		"[" + h(brt(16, 9, 5)) + "] Bruno Arruda: zapizinho não conta",
		"[" + h(brt(16, 9, 10)) + "] Eu: Francisco Muñoz chegou",
		"[" + h(brt(16, 9, 20)) + "] Ana Lima: ok",
		"## Família (grupo) · 2 mensagens de 1 pessoa",
		"[" + h(brt(16, 10, 0)) + "] Maria: Zapizi-POS e (zapizi).",
		"[" + h(brt(16, 10, 30)) + "] Maria: id repetido na Família",
	}
	if g := linhasDe(got); strings.Join(g, "\n") != strings.Join(quer, "\n") {
		t.Errorf("get_chats_activity:\n%s\nqueria:\n%s", got, strings.Join(quer, "\n"))
	}

	// O mesmo período em UTC dá o mesmo resultado.
	if utc := texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-12-16T03:00:00Z", "before": "2026-12-16T15:00:00Z"}); utc != got {
		t.Errorf("em UTC:\n%s", utc)
	}
	// Sem fuso é horário de Brasília: 09:01 deixa a das 09:00 de fora (em UTC
	// seria 06:01 e ela entraria).
	exigir(t, "brasília", texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-12-16T09:01", "before": "2026-12-16T12:00"}),
		[]string{"5 mensagens", "Tarefas (grupo) · 3 mensagens de 2 pessoas"}, []string{"Comprar café"})

	// As contagens valem para o período inteiro; só as mais recentes aparecem.
	exigir(t, "max", texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-12-16T00:00", "before": "2026-12-16T12:00", "max_messages_per_chat": 1}),
		[]string{"## Tarefas (grupo) · 4 mensagens de 2 pessoas\n(3 mensagens anteriores omitidas)\n[" + h(brt(16, 9, 20)) + "] Ana Lima: ok",
			"(1 mensagem anterior omitida)"}, []string{"Comprar café"})
	exigir(t, "só contagens", texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-12-16T00:00", "before": "2026-12-16T12:00", "max_messages_per_chat": 0}),
		[]string{"## Tarefas (grupo) · 4 mensagens de 2 pessoas\n## Família"}, []string{"omitida", "Ana Lima"})

	// kind, chat_query, arquivadas e status.
	semana := map[string]any{"after": "2026-12-01T00:00", "before": "2026-12-16T12:00"}
	com := func(extra map[string]any) map[string]any {
		m := map[string]any{}
		for k, v := range semana {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	exigir(t, "direct", texto(t, cs, "get_chats_activity", com(map[string]any{"kind": "direct"})),
		[]string{"## Bruno Arruda (individual) · 4 mensagens de 1 pessoa", "## Velho Amigo (individual, arquivada) · 1 mensagem de 1 pessoa"},
		[]string{"Tarefas", "status", "zapizi no status"})
	exigir(t, "sem arquivadas", texto(t, cs, "get_chats_activity", com(map[string]any{"kind": "all", "include_archived": false})),
		[]string{"3 conversas", "Bruno", "Tarefas", "Família"}, []string{"Velho", "status"})
	exigir(t, "chat_query", texto(t, cs, "get_chats_activity", com(map[string]any{"chat_query": "FAMÍ"})),
		[]string{"1 conversa · 2 mensagens", "## Família"}, []string{"Tarefas"})

	// with_ids põe o chat_jid no cabeçalho de cada conversa e o id nas linhas.
	exigir(t, "with_ids", texto(t, cs, "get_chats_activity", com(map[string]any{"with_ids": true})),
		[]string{"## Tarefas (grupo) · 4 mensagens de 2 pessoas · chat_jid=" + jTarefas.String(), "[" + h(brt(16, 9, 20)) + " id=G4] Ana Lima: ok"}, nil)

	exigir(t, "vazio", texto(t, cs, "get_chats_activity", map[string]any{"after": "2026-11-01T00:00", "before": "2026-11-02T00:00"}),
		[]string{"0 conversas · 0 mensagens\nNenhuma mensagem no período."}, nil)
	for _, args := range []map[string]any{{"after": "ontem"}, {"after": "2026-12-16T12:00", "before": "2026-12-16T00:00"}, {"kind": "canal"}} {
		if s, erro := chamar(t, cs, "get_chats_activity", args); !erro {
			t.Errorf("%v aceito: %s", args, s)
		}
	}
}

func TestFindMentions(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	periodo := map[string]any{"after": "2026-12-09T12:00", "before": "2026-12-16T12:00"}
	com := func(extra map[string]any) map[string]any {
		m := map[string]any{}
		for k, v := range periodo {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	// Palavra inteira, sem caixa e acento, só no texto: fica de fora o
	// "zapizinho", o arquivo Zapizi-EAP.pdf sem legenda, o status, a de B e a
	// do Velho, de antes do período. É o que o fork acha com a regex dele.
	got := texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"Zápizi"}}))
	l := linhasDe(got)
	quer := []string{
		`Citações de "Zápizi" (palavra inteira, sem diferenciar caixa e acento): 3 mensagens`,
		"Período: " + h(brt(9, 12, 0)) + " → " + h(brt(16, 12, 0)) + " (horário de Brasília) · 3 conversas · 3 mensagens",
		"## Bruno Arruda (individual)",
		"[" + h(brt(15, 23, 57)) + "] Eu: Boa noite, Bruno, sobre a Zapizi",
		"## Tarefas (grupo)",
		"[" + h(brt(16, 9, 0)) + "] Ana Lima: Comprar café para a ZAPIZI",
		"## Família (grupo)",
		"[" + h(brt(16, 10, 0)) + "] Maria: Zapizi-POS e (zapizi).",
	}
	if len(l) != len(quer) {
		t.Fatalf("find_mentions:\n%s", got)
	}
	for i, q := range quer {
		if !strings.HasPrefix(l[i], q) {
			t.Errorf("linha %d = %q, queria começo %q", i, l[i], q)
		}
	}
	if !strings.HasSuffix(l[3], "(cortada: 1.274 caracteres; get_message_context com o id para ler inteira)") {
		t.Errorf("sem corte: %q", l[3])
	}

	// Frase de várias palavras, sem acento; contagem por termo.
	exigir(t, "frase", texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"francisco munoz", "zapizi", "ninguém"}})),
		[]string{": 4 mensagens · por termo: francisco munoz 1, zapizi 3, ninguém 0", "] Eu: Francisco Muñoz chegou"}, nil)
	exigir(t, "só parte", texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"Francisco Silva"}})),
		[]string{": 0 mensagens", "0 conversas · 0 mensagens"}, []string{"Muñoz"})

	// limit mostra as mais recentes e conta todas; kind filtra.
	exigir(t, "limit", texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"zapizi"}, "limit": 1})),
		[]string{": 3 mensagens, mostrando as 1 mais recentes", "Maria: Zapizi-POS"}, []string{"Ana Lima", "Boa noite"})
	exigir(t, "direct", texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"zapizi"}, "kind": "direct"})),
		[]string{": 1 mensagem\n", "Boa noite"}, []string{"Tarefas", "Família"})

	// Sem fuso é horário de Brasília: até 09:01 pega a das 09:00 (em UTC
	// seria 06:01 e ela ficaria de fora).
	exigir(t, "brasília", texto(t, cs, "find_mentions", map[string]any{"terms": []string{"zapizi"}, "after": "2026-12-16T00:00", "before": "2026-12-16T09:01"}),
		[]string{": 1 mensagem\n", "Período: " + h(brt(16, 0, 0)) + " → " + h(brt(16, 9, 1)) + " (horário de Brasília)", "Comprar café"}, nil)

	exigir(t, "with_ids", texto(t, cs, "find_mentions", com(map[string]any{"terms": []string{"zapizi"}, "with_ids": true})),
		[]string{"id=G1] Ana Lima", "id=S3] Eu", "id=F1] Maria"}, nil)
	for _, args := range []map[string]any{com(map[string]any{"terms": []string{" ", "?!"}}), com(map[string]any{"terms": []string{}})} {
		if s, erro := chamar(t, cs, "find_mentions", args); !erro {
			t.Errorf("%v aceito: %s", args, s)
		}
	}
}

// Sem with_ids, nenhuma resposta repete JID ou ID: não há id= em linha
// nenhuma e nenhum JID aparece mais de uma vez.
func TestLeituraSemIDsRepetidos(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	reID := regexp.MustCompile(`(^|[^_a-z])id=`)
	reJID := regexp.MustCompile(`[0-9A-Za-z.\-]+@(s\.whatsapp\.net|g\.us|lid|broadcast)`)

	casos := []struct {
		tool string
		args map[string]any
	}{
		{"search_contacts", map[string]any{"query": "55279"}},
		{"get_chat", map[string]any{"chat_jid": jTarefas.String()}},
		{"get_direct_chat_by_contact", map[string]any{"sender_phone_number": "5527900000001"}},
		{"get_contact_chats", map[string]any{"jid": jBruno.String()}},
		{"get_last_interaction", map[string]any{"jid": jAna.String(), "with_ids": false}},
		{"get_message_context", map[string]any{"message_id": "G2", "with_ids": false}},
		{"get_chats_activity", map[string]any{"after": "2026-12-01T00:00", "before": "2026-12-16T12:00", "kind": "all"}},
		{"find_mentions", map[string]any{"terms": []string{"zapizi", "ok"}, "after": "2026-12-01T00:00", "before": "2026-12-16T12:00"}},
	}
	for _, c := range casos {
		got := texto(t, cs, c.tool, c.args)
		if reID.MatchString(got) {
			t.Errorf("%s com id:\n%s", c.tool, got)
		}
		vistos := map[string]int{}
		for _, j := range reJID.FindAllString(got, -1) {
			vistos[j]++
			if vistos[j] == 2 {
				t.Errorf("%s repete %s:\n%s", c.tool, j, got)
			}
		}
		if len(got) > 4000 {
			t.Errorf("%s: resposta com %d bytes", c.tool, len(got))
		}
	}
}

func TestLeituraAnotacoesELogDeAcoes(t *testing.T) {
	a := subirComIngestao(t)
	a.povoarPelaIngestao(t)
	tok, cliente := a.tokenPeloFluxo(t, "a@x.com")
	cs := a.conectar(t, tok, "")

	lt, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	nomes := map[string]bool{}
	for _, tl := range lt.Tools {
		nomes[tl.Name] = true
		an := tl.Annotations
		// As de escrita têm as anotações conferidas em TestAnotacoesDasAcoes, e
		// get_media (leitura que vai à CDN do WhatsApp) em TestAnotacoesDosArquivos.
		if !acoes.Escrita(tl.Name) && tl.Name != "get_media" && (an == nil || !an.ReadOnlyHint || an.DestructiveHint == nil || *an.DestructiveHint ||
			an.OpenWorldHint == nil || *an.OpenWorldHint) {
			t.Errorf("%s: anotações %+v", tl.Name, an)
		}
		if len(tl.Description) == 0 || len(tl.Description) > 600 {
			t.Errorf("%s: descrição com %d bytes", tl.Name, len(tl.Description))
		}
	}
	for _, n := range []string{"search_contacts", "get_chat", "get_direct_chat_by_contact", "get_contact_chats",
		"get_last_interaction", "get_message_context", "get_chats_activity", "find_mentions"} {
		if !nomes[n] {
			t.Errorf("falta %s", n)
		}
	}

	texto(t, cs, "get_message_context", map[string]any{"message_id": "G2"})
	texto(t, cs, "find_mentions", map[string]any{"terms": []string{"zapizi"}})
	chamar(t, cs, "get_chats_activity", map[string]any{"after": "Comprar café"})

	b, _ := a.banco(t, "a@x.com")
	l, err := acoes.Listar(context.Background(), b, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 3 {
		t.Fatalf("ações: %+v", l)
	}
	falha, citou, contexto := l[0], l[1], l[2]
	if contexto.Tool != "get_message_context" || !contexto.Sucesso || contexto.Chat != jTarefas.String() || contexto.ClienteID != cliente {
		t.Errorf("get_message_context: %+v", contexto)
	}
	if citou.Tool != "find_mentions" || !citou.Sucesso || citou.Chat != "" {
		t.Errorf("find_mentions: %+v", citou)
	}
	if falha.Tool != "get_chats_activity" || falha.Sucesso || strings.Contains(falha.Erro, "Comprar") {
		t.Errorf("falha: %+v", falha)
	}
	logs := a.logs.String()
	for _, proibido := range []string{"Comprar café", "zapizinho", "5527900000001", tok} {
		if strings.Contains(logs, proibido) {
			t.Errorf("log com %q", proibido)
		}
	}
}
