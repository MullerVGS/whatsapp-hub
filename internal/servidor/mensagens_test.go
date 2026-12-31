package servidor_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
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

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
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

// conversa são as mensagens de um chat como o agente as lê.
func (h *hub) conversa(t *testing.T, email string, chat types.JID) map[string]mensagens.Mensagem {
	t.Helper()
	l, err := h.banco(t, email).Mensagens(context.Background(), mensagens.FiltroMensagens{ChatJID: chat.String(), Limite: 500})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]mensagens.Mensagem{}
	for _, x := range l {
		m[x.ID] = x
	}
	return m
}

func (h *hub) banco(t *testing.T, email string) *mensagens.Banco {
	t.Helper()
	id := h.contaID(t, email)
	b, err := h.bancos.Da(id)
	if err != nil {
		t.Fatal(err)
	}
	return h.chaves.Banco(id, b)
}

// chats são as conversas da conta, da mais recente à mais antiga.
func (h *hub) chats(t *testing.T, email string, f mensagens.FiltroChats) []mensagens.Chat {
	t.Helper()
	l, err := h.banco(t, email).ListarChats(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func jids(l []mensagens.Chat) string {
	var s []string
	for _, c := range l {
		s = append(s, c.JID)
	}
	return strings.Join(s, " ")
}

func TestMensagensAoVivoEntramNaConversa(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.Emitir(evTexto("A1", jBruno, jBruno, false, "Bruno", "Favor olhar e incrementar", tBase))
	f.Emitir(evTexto("A2", jBruno, jEu, true, "", "Boa noite,\nBruno", tBase.Add(6*time.Hour+27*time.Minute)))

	l := h.chats(t, "dono@x.com", mensagens.FiltroChats{})
	if len(l) != 1 || l[0].Nome != "Bruno Arruda" || l[0].PreviaAutor != "Eu" || !strings.HasPrefix(l[0].Previa, "Boa noite,") {
		t.Fatalf("chats: %+v", l)
	}
	c := h.conversa(t, "dono@x.com", jBruno)
	if a := c["A1"]; a.Texto != "Favor olhar e incrementar" || a.DeMim || a.RemetenteNome != "Bruno Arruda" || !a.Em.Equal(tBase) {
		t.Errorf("recebida: %+v", a)
	}
	if a := c["A2"]; a.Texto != "Boa noite,\nBruno" || !a.DeMim || a.ViaAPI {
		t.Errorf("enviada: %+v", a)
	}
}

func TestEnviadaPorAgenteMarcada(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("V1", jBruno, jEu, true, "", "mandada pela API", tBase))
	f.Emitir(evTexto("V2", jBruno, jEu, true, "", "mandada do celular", tBase.Add(time.Minute)))
	if err := h.banco(t, "dono@x.com").MarcarViaAPI(context.Background(), jBruno.String(), "V1"); err != nil {
		t.Fatal(err)
	}
	if c := h.conversa(t, "dono@x.com", jBruno); !c["V1"].ViaAPI || c["V2"].ViaAPI {
		t.Errorf("via API: %+v", c)
	}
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

	if l := h.chats(t, "dono@x.com", mensagens.FiltroChats{Tipo: "grupo"}); len(l) != 1 || l[0].Nome != "Família" || l[0].Previa != "já vou" || l[0].PreviaAutor != "Eu" {
		t.Errorf("grupos: %+v", l)
	}
	if l := h.chats(t, "dono@x.com", mensagens.FiltroChats{Tipo: "individual"}); strings.Contains(jids(l), jFamilia.String()) {
		t.Errorf("grupo entre as individuais: %+v", l)
	}
	c := h.conversa(t, "dono@x.com", jFamilia)
	if c["G1"].RemetenteNome != "Maria da Agenda" || c["G1"].Texto != "bom dia" || c["G2"].RemetenteNome != "Bruno" || c["G2"].Texto != "cadê vocês?" || !c["G3"].DeMim {
		t.Errorf("histórico: %+v", c)
	}
}

func TestLIDEntraPeloTelefone(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.MapearLID(jBrunoLID, jBruno)

	f.Emitir(evTexto("L1", jBrunoLID, jBrunoLID, false, "Bruno", "pelo mapa", tBase))
	m := evTexto("L2", jMariaLID, jMariaLID, false, "Maria Push", "sem mapa, com alt", tBase)
	m.Info.SenderAlt = jMaria
	f.Emitir(m)
	sem := types.NewJID("333333333333333", types.HiddenUserServer)
	f.Emitir(evTexto("L3", sem, sem, false, "Zé", "sem mapa nenhum", tBase))

	l := jids(h.chats(t, "dono@x.com", mensagens.FiltroChats{}))
	deve(t, l, jBruno.String(), jMaria.String(), sem.String())
	naoDeve(t, l, jBrunoLID.String(), jMariaLID.String())
	if c := h.conversa(t, "dono@x.com", jBruno); c["L1"].Texto != "pelo mapa" {
		t.Errorf("pelo mapa: %+v", c)
	}

	// O mapa do terceiro chega; a reconexão reconcilia e a conversa passa ao telefone.
	tel := types.NewJID("5527900000003", types.DefaultUserServer)
	f.MapearLID(sem, tel)
	f.Cair()
	esperar(t, "a reconciliação", func() bool {
		return strings.Contains(jids(h.chats(t, "dono@x.com", mensagens.FiltroChats{})), tel.String())
	})
	if c := h.conversa(t, "dono@x.com", tel); c["L3"].Texto != "sem mapa nenhum" || c["L3"].ChatNome != "Zé" {
		t.Errorf("reconciliada: %+v", c)
	}
}

func TestArquivadasSoNoFiltro(t *testing.T) {
	h := subirHub(t, t.TempDir())
	f := h.pareada(t, "dono@x.com")
	f.Emitir(evTexto("R1", jBruno, jBruno, false, "", "oi", tBase))
	f.Emitir(evTexto("R2", jMaria, jMaria, false, "", "oi", tBase))
	f.Emitir(&events.Archive{JID: jBruno, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}})
	if l := jids(h.chats(t, "dono@x.com", mensagens.FiltroChats{OcultarArquivadas: true})); l != jMaria.String() {
		t.Errorf("fora das arquivadas: %s", l)
	}
	if l := jids(h.chats(t, "dono@x.com", mensagens.FiltroChats{SoArquivadas: true})); l != jBruno.String() {
		t.Errorf("arquivadas: %s", l)
	}
}

func TestDuasContasSeparadas(t *testing.T) {
	h := subirHub(t, t.TempDir())
	fa := h.pareada(t, "a@x.com")
	fb := h.pareada(t, "b@x.com")
	fa.Emitir(evTexto("X1", jBruno, jBruno, false, "Bruno", "segredo do A", tBase))
	fa.Emitir(evTexto("X2", jFamilia, jBruno, false, "Bruno", "grupo só do A", tBase))
	fb.Emitir(evTexto("Y1", jBruno, jBruno, false, "Bruno", "assunto do B", tBase))
	if l := jids(h.chats(t, "b@x.com", mensagens.FiltroChats{})); l != jBruno.String() {
		t.Errorf("chats de B: %s", l)
	}
	if c := h.conversa(t, "b@x.com", jBruno); len(c) != 1 || c["Y1"].Texto != "assunto do B" {
		t.Errorf("conversa de B: %+v", c)
	}
	if r, err := h.banco(t, "b@x.com").Buscar(context.Background(), "segredo", mensagens.FiltroMensagens{}); err != nil || len(r) != 0 {
		t.Errorf("B achou mensagem de A: %+v %v", r, err)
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
	h.falsos.Da(h.contaID(t, "dono@x.com")).Emitir(evTexto("S1", jBruno, jBruno, false, "Bruno", "chegou", time.Now()))
	deve(t, h.pagina(t, "/", "dono@x.com"), "Mais ativas hoje", "Bruno")
}

// O servidor inteiro com as contas cifradas.
func TestTudoComContasCifradas(t *testing.T) { cifrateste.Repetir(t) }
