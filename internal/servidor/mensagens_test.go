package servidor_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

var (
	jEu       = types.NewJID("5511912345678", types.DefaultUserServer)
	jBruno    = types.NewJID("5527900000001", types.DefaultUserServer)
	jBrunoLID = types.NewJID("111111111111111", types.HiddenUserServer)
	jMaria    = types.NewJID("5527900000002", types.DefaultUserServer)
	jMariaLID = types.NewJID("222222222222222", types.HiddenUserServer)
	jFamilia  = types.NewJID("120363000000000001", types.GroupServer)

	// Terça, 15/12/2026, 18:30 em Brasília.
	tBase = time.Date(2026, 12, 15, 21, 30, 0, 0, time.UTC)
)

func evTexto(id string, chat, remetente types.JID, deMim bool, push, txt string, em time.Time) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: remetente, IsFromMe: deMim, IsGroup: chat.Server == types.GroupServer},
			ID:            id, PushName: push, Timestamp: em,
		},
		Message: &waE2E.Message{Conversation: proto.String(txt)},
	}
}

// pareada pareia a conta pelo painel e devolve o cliente falso dela.
func (h *hub) pareada(t *testing.T, email string) *sessoes.Falso {
	t.Helper()
	h.parear(t, email)
	f := h.falsos.Da(h.contaID(t, email))
	f.DefinirProprio(jEu)
	return f
}

func (h *hub) pagina(t *testing.T, caminho, email string) string {
	t.Helper()
	st, corpo := h.req(t, "GET", caminho, email, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("%s = %d: %s", caminho, st, corpo)
	}
	return html.UnescapeString(corpo)
}

func conversaURL(jid types.JID) string {
	return "/mensagens/conversa?jid=" + url.QueryEscape(jid.String())
}

func deve(t *testing.T, corpo string, trechos ...string) {
	t.Helper()
	for _, tr := range trechos {
		if !strings.Contains(corpo, tr) {
			t.Errorf("faltou %q", tr)
		}
	}
	if t.Failed() {
		t.Logf("página:\n%s", corpo)
	}
}

func naoDeve(t *testing.T, corpo string, trechos ...string) {
	t.Helper()
	for _, tr := range trechos {
		if strings.Contains(corpo, tr) {
			t.Errorf("não devia ter %q", tr)
		}
	}
}

// bolha devolve o <li> da mensagem com o ID.
func bolha(t *testing.T, corpo, id string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<li class="msg[^"]*">\s*<details id="m-` + regexp.QuoteMeta(id) + `".*?</li>`).FindString(corpo)
	if m == "" {
		t.Fatalf("mensagem %s não está na conversa:\n%s", id, corpo)
	}
	return m
}

func TestMensagensAoVivoNaListaENaConversa(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})

	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "Favor olhar e incrementar", tBase))
	f.Emitir(evTexto("A2", jBruno, jEu, true, "", "Boa noite,\nBruno", tBase.Add(6*time.Hour+27*time.Minute)))

	lista := h.pagina(t, "/mensagens", "dono@x.com")
	deve(t, lista, "Bruno Arruda", "Eu: Boa noite,", `href="`+conversaURL(jBruno)+`#fim"`, `aria-current="page">Todas</a>`)

	conv := h.pagina(t, conversaURL(jBruno), "dono@x.com")
	deve(t, conv, "<h1>Bruno Arruda</h1>", "individual", "Terça, 15 de dezembro", "Quarta, 16 de dezembro",
		"Só leitura. Toque numa mensagem para copiar o ID.")
	recebida, enviada := bolha(t, conv, "A1"), bolha(t, conv, "A2")
	deve(t, recebida, `class="msg msg-outro"`, "Favor olhar e incrementar", ">18:30<", `data-copiar="A1"`)
	deve(t, enviada, `class="msg msg-eu"`, "Boa noite,\nBruno", ">00:57<", `data-copiar="A2"`)
	naoDeve(t, conv, "enviado por agente", `class="msg-autor"`)
	if strings.Index(conv, `id="m-A1"`) > strings.Index(conv, `id="m-A2"`) {
		t.Error("conversa fora da ordem cronológica")
	}
	if strings.Index(conv, "Terça, 15") > strings.Index(conv, `id="m-A1"`) || strings.Index(conv, "Quarta, 16") > strings.Index(conv, `id="m-A2"`) {
		t.Error("separador de dia fora do lugar")
	}
	// A conversa não tem a barra de baixo, tem o voltar.
	deve(t, conv, `aria-label="Voltar para Mensagens"`)
	naoDeve(t, conv, `<nav class="barra"`)
}

func TestEnviadaPorAgenteMarcada(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("V1", jBruno, jEu, true, "", "mandada pela API", tBase))
	f.Emitir(evTexto("V2", jBruno, jEu, true, "", "mandada do celular", tBase.Add(time.Minute)))
	b, err := h.bancos.Da(h.contaID(t, "dono@x.com"))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.MarcarViaAPI(context.Background(), jBruno.String(), "V1"); err != nil {
		t.Fatal(err)
	}
	conv := h.pagina(t, conversaURL(jBruno), "dono@x.com")
	deve(t, bolha(t, conv, "V1"), "msg-agente", "enviado por agente")
	naoDeve(t, bolha(t, conv, "V2"), "msg-agente", "enviado por agente")
}

func TestGrupoDoHistoricoComParticipante(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.MapearLID(jMariaLID, jMaria)
	f.DefinirContato(jMaria, types.ContactInfo{FullName: "Maria da Agenda"})
	msg := func(id string, deMim bool, participante, push, txt string, em time.Time) *waHistorySync.HistorySyncMsg {
		wm := &waWeb.WebMessageInfo{
			Key:              &waCommon.MessageKey{RemoteJID: proto.String(jFamilia.String()), FromMe: proto.Bool(deMim), ID: proto.String(id)},
			Message:          &waE2E.Message{Conversation: proto.String(txt)},
			MessageTimestamp: proto.Uint64(uint64(em.Unix())),
		}
		if participante != "" {
			wm.Participant, wm.PushName = proto.String(participante), proto.String(push)
		}
		return &waHistorySync.HistorySyncMsg{Message: wm}
	}
	f.Emitir(&events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_FULL.Enum(),
		Conversations: []*waHistorySync.Conversation{{
			ID: proto.String(jFamilia.String()), Name: proto.String("Família"),
			Messages: []*waHistorySync.HistorySyncMsg{
				msg("G3", true, "", "", "já vou", tBase.Add(2*time.Minute)),
				msg("G2", false, jBruno.String(), "Bruno", "cadê vocês?", tBase.Add(time.Minute)),
				msg("G1", false, jMariaLID.String(), "Mari", "bom dia", tBase),
			},
		}},
	}})

	lista := h.pagina(t, "/mensagens?filtro=grupos", "dono@x.com")
	deve(t, lista, "Família", "(grupo)", "avatar-grupo", "Eu: já vou")
	naoDeve(t, h.pagina(t, "/mensagens?filtro=diretas", "dono@x.com"), "Família")

	conv := h.pagina(t, conversaURL(jFamilia), "dono@x.com")
	deve(t, conv, "<h1>Família</h1>", "grupo")
	deve(t, bolha(t, conv, "G1"), `<span class="msg-autor">Maria da Agenda</span>`, "bom dia")
	deve(t, bolha(t, conv, "G2"), `<span class="msg-autor">Bruno</span>`, "cadê vocês?")
	naoDeve(t, bolha(t, conv, "G3"), "msg-autor")
}

func TestLIDNoPainelPeloTelefone(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.MapearLID(jBrunoLID, jBruno)

	f.Emitir(evTexto("L1", jBrunoLID, jBrunoLID, false, "Bruno", "pelo mapa", tBase))
	m := evTexto("L2", jMariaLID, jMariaLID, false, "Maria Push", "sem mapa, com alt", tBase)
	m.Info.SenderAlt = jMaria
	f.Emitir(m)
	sem := types.NewJID("333333333333333", types.HiddenUserServer)
	f.Emitir(evTexto("L3", sem, sem, false, "Zé", "sem mapa nenhum", tBase))

	lista := h.pagina(t, "/mensagens", "dono@x.com")
	deve(t, lista, conversaURL(jBruno), conversaURL(jMaria), "Maria Push", "Zé")
	naoDeve(t, lista, conversaURL(jBrunoLID), conversaURL(jMariaLID))
	deve(t, h.pagina(t, conversaURL(jBruno), "dono@x.com"), "pelo mapa")
	if st, _ := h.req(t, "GET", conversaURL(jBrunoLID), "dono@x.com", nil, nil); st != http.StatusNotFound {
		t.Errorf("conversa pelo LID mapeado = %d, quero 404", st)
	}

	// O mapa do terceiro chega; a reconexão reconcilia e a lista passa a mostrar o telefone.
	tel := types.NewJID("5527900000003", types.DefaultUserServer)
	f.MapearLID(sem, tel)
	f.Cair()
	limite := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.pagina(t, "/mensagens", "dono@x.com"), conversaURL(tel)) {
		if time.Now().After(limite) {
			t.Fatal("a lista não passou a mostrar o telefone depois da reconciliação")
		}
		time.Sleep(20 * time.Millisecond)
	}
	deve(t, h.pagina(t, conversaURL(tel), "dono@x.com"), "<h1>Zé</h1>", "sem mapa nenhum")
}

func TestArquivadasSoNoFiltro(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirContato(jMaria, types.ContactInfo{FullName: "Maria Ribeiro"})
	f.Emitir(evTexto("R1", jBruno, jBruno, false, "", "oi", tBase))
	f.Emitir(evTexto("R2", jMaria, jMaria, false, "", "oi", tBase))
	f.Emitir(&events.Archive{JID: jBruno, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}})

	todas := h.pagina(t, "/mensagens", "dono@x.com")
	deve(t, todas, "Maria Ribeiro")
	naoDeve(t, todas, "Bruno Arruda")
	arq := h.pagina(t, "/mensagens?filtro=arquivadas", "dono@x.com")
	deve(t, arq, "Bruno Arruda", `aria-current="page">Arquivadas</a>`)
	naoDeve(t, arq, "Maria Ribeiro")
	deve(t, h.pagina(t, conversaURL(jBruno), "dono@x.com"), "individual · arquivada")

	f.Emitir(&events.Archive{JID: jMaria, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}})
	deve(t, h.pagina(t, "/mensagens", "dono@x.com"), "Todas as conversas estão arquivadas.")
	deve(t, h.pagina(t, "/mensagens?filtro=grupos", "dono@x.com"), "Nenhum grupo fora das arquivadas.")
}

func TestBuscaSemAcentoLevaAConversa(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.Emitir(evTexto("B1", jBruno, jBruno, false, "", "Reunião amanhã no CAFÉ", tBase))
	f.Emitir(evTexto("B2", jMaria, jMaria, false, "Maria", "nada a ver", tBase.Add(time.Minute)))

	res := h.pagina(t, "/mensagens?q=reuniao+cafe", "dono@x.com")
	deve(t, res, "Bruno Arruda", "Reunião amanhã no CAFÉ", "1 mensagem")
	naoDeve(t, res, "nada a ver")
	href := regexp.MustCompile(`<a class="conversa-item" href="([^"]+)"`).FindStringSubmatch(res)
	if href == nil || !strings.Contains(href[1], "msg=B1") {
		t.Fatalf("resultado sem link para a mensagem: %v", href)
	}
	conv := h.pagina(t, href[1], "dono@x.com")
	deve(t, bolha(t, conv, "B1"), "open data-destaque")

	// Busca dentro de uma conversa, pelo botão do topo.
	deve(t, h.pagina(t, "/mensagens?chat="+url.QueryEscape(jBruno.String()), "dono@x.com"), "Buscar em Bruno Arruda", "Digite uma palavra")
	deve(t, h.pagina(t, "/mensagens?chat="+url.QueryEscape(jMaria.String())+"&q=cafe", "dono@x.com"), "Nada encontrado para “cafe”")
}

func TestDuasContasNoPainel(t *testing.T) {
	h := subirHub(t, t.TempDir())
	fa := h.pareada(t, "a@x.com")
	fb := h.pareada(t, "b@x.com")
	fa.Emitir(evTexto("X1", jBruno, jBruno, false, "Bruno", "segredo do Arthur", tBase))
	fa.Emitir(evTexto("X2", jFamilia, jBruno, false, "Bruno", "grupo só do A", tBase))
	fb.Emitir(evTexto("Y1", jBruno, jBruno, false, "Bruno", "assunto do Francisco", tBase))

	listaB := h.pagina(t, "/mensagens", "b@x.com")
	deve(t, listaB, "assunto do Francisco")
	naoDeve(t, listaB, "segredo", "grupo só do A")
	naoDeve(t, h.pagina(t, conversaURL(jBruno), "b@x.com"), "segredo")
	deve(t, h.pagina(t, "/mensagens?q=segredo", "b@x.com"), "Nada encontrado")
	if st, corpo := h.req(t, "GET", conversaURL(jFamilia), "b@x.com", nil, nil); st != http.StatusNotFound || strings.Contains(corpo, "grupo só do A") {
		t.Errorf("B abriu o grupo do A: %d", st)
	}
	deve(t, h.pagina(t, conversaURL(jFamilia), "a@x.com"), "grupo só do A")
}

func TestMensagensVaziasDizemQueNaoHaDados(t *testing.T) {
	h := subirHub(t, t.TempDir())
	deve(t, h.pagina(t, "/mensagens", "novo@x.com"), "Ainda não há conversas", "Parear número")
	h.pareada(t, "novo@x.com")
	pareado := h.pagina(t, "/mensagens", "novo@x.com")
	deve(t, pareado, "Ainda não há conversas", "O número está pareado")
	naoDeve(t, pareado, "Parear número", `class="pilulas"`)
	deve(t, h.pagina(t, "/mensagens?q=qualquer", "novo@x.com"), "Nada encontrado para “qualquer”")
	if st, corpo := h.req(t, "GET", "/mensagens/conversa?jid=nada", "novo@x.com", nil, nil); st != http.StatusNotFound || !strings.Contains(corpo, "Conversa não encontrada") {
		t.Errorf("conversa inexistente = %d", st)
	}
	if st, _ := h.req(t, "GET", "/mensagens/conversa?jid=nada", "", nil, nil); st != http.StatusUnauthorized {
		t.Errorf("conversa sem login = %d", st)
	}
}

// Sem gerente explícito, o servidor cria o seu já com a ingestão ligada.
func TestServidorSozinhoLigaAIngestao(t *testing.T) {
	store, err := contas.Abrir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	falsos := sessoes.NovosFalsos()
	srv := httptest.NewServer(servidor.Novo(servidor.Opcoes{Contas: store, Sessoes: falsos.Fabrica()}))
	t.Cleanup(srv.Close)
	h := &hub{srv: srv, store: store, falsos: falsos, parado: true}
	h.parear(t, "dono@x.com")
	h.falsos.Da(h.contaID(t, "dono@x.com")).Emitir(evTexto("S1", jBruno, jBruno, false, "Bruno", "chegou", tBase))
	deve(t, h.pagina(t, "/mensagens", "dono@x.com"), "Bruno", "chegou")
}
