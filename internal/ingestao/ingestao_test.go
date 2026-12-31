package ingestao_test

import (
	"context"
	"strings"
	"sync"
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
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

var (
	eu       = types.NewJID("5527900000000", types.DefaultUserServer)
	bruno    = types.NewJID("5527900000001", types.DefaultUserServer)
	brunoLID = types.NewJID("111111111111111", types.HiddenUserServer)
	maria    = types.NewJID("5527900000002", types.DefaultUserServer)
	mariaLID = types.NewJID("222222222222222", types.HiddenUserServer)
	zeLID    = types.NewJID("333333333333333", types.HiddenUserServer)
	ze       = types.NewJID("5527900000003", types.DefaultUserServer)
	familia  = types.NewJID("120363000000000001", types.GroupServer)

	// 15/12/2026 18:30 em Brasília.
	t0    = time.Date(2026, 12, 15, 21, 30, 0, 0, time.UTC)
	agora = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
)

type ambiente struct {
	store  *contas.Store
	falsos *sessoes.Falsos
	g      *sessoes.Gerente
	bancos *mensagens.Bancos
	chaves *cifrateste.Chaves
	ing    *ingestao.Ingestor
	reg    *registroTeste
}

type registroTeste struct {
	mu  sync.Mutex
	ids []string
}

func (r *registroTeste) MensagemAoVivo(_ context.Context, contaID string, m mensagens.Mensagem) {
	r.mu.Lock()
	r.ids = append(r.ids, contaID+"/"+m.ID)
	r.mu.Unlock()
}

func (r *registroTeste) MudancaAoVivo(_ context.Context, contaID string, md registro.Mudanca) {
	r.mu.Lock()
	r.ids = append(r.ids, contaID+"/"+string(md.Tipo)+"/"+md.MessageID)
	r.mu.Unlock()
}

func (r *registroTeste) lista() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ids...)
}

func subir(t *testing.T) *ambiente {
	t.Helper()
	store, err := contas.Abrir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	falsos := sessoes.NovosFalsos()
	g := sessoes.NovoGerente(store, falsos.Fabrica(), nil)
	g.BackoffMin, g.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	g.EsperaConexao, g.EsperaCodigo, g.VerificarACada = time.Second, time.Second, 20*time.Millisecond
	bancos := mensagens.NovosBancos(store.Pasta)
	chaves := cifrateste.Cifrar(t, store, bancos)
	ing := ingestao.Novo(bancos, nil)
	reg := &registroTeste{}
	ing.Registro = reg
	ing.Ligar(g)
	if err := g.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.Parar()
		ing.Parar()
		bancos.Fechar()
		store.Fechar()
	})
	return &ambiente{store: store, falsos: falsos, g: g, bancos: bancos, ing: ing, reg: reg, chaves: chaves}
}

// conta cria a conta, pareia pelo falso e devolve o ID, o cliente e o banco.
func (a *ambiente) conta(t *testing.T, email string) (string, *sessoes.Falso, *mensagens.Banco) {
	t.Helper()
	c, err := a.store.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.g.Parear(context.Background(), c.ID, "5527900000000"); err != nil {
		t.Fatal(err)
	}
	f := a.falsos.Da(c.ID)
	f.DefinirProprio(eu)
	if err := f.ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	b, err := a.bancos.Da(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID, f, a.chaves.Banco(c.ID, b)
}

// A ingestão grava o mesmo com a conta cifrada.
func TestTudoComContasCifradas(t *testing.T) { cifrateste.Repetir(t) }

func texto(id string, chat, remetente types.JID, deMim bool, push, txt string, em time.Time) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: remetente, IsFromMe: deMim, IsGroup: chat.Server == types.GroupServer},
			ID:            id, PushName: push, Timestamp: em,
		},
		Message: &waE2E.Message{Conversation: proto.String(txt)},
	}
}

func historico(convs ...*waHistorySync.Conversation) *events.HistorySync {
	return &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_FULL.Enum(), Conversations: convs,
	}}
}

func msgHistorico(id string, chat types.JID, deMim bool, participante, push string, m *waE2E.Message, em time.Time) *waHistorySync.HistorySyncMsg {
	wm := &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(deMim), ID: proto.String(id)},
		Message:          m,
		MessageTimestamp: proto.Uint64(uint64(em.Unix())),
	}
	if participante != "" {
		wm.Participant = proto.String(participante)
	}
	if push != "" {
		wm.PushName = proto.String(push)
	}
	return &waHistorySync.HistorySyncMsg{Message: wm}
}

func conversa(t *testing.T, b *mensagens.Banco, chat types.JID) string {
	t.Helper()
	msgs, err := b.Mensagens(context.Background(), mensagens.FiltroMensagens{ChatJID: chat.String(), Limite: 100})
	if err != nil {
		t.Fatal(err)
	}
	return mensagens.Formatar(msgs, mensagens.Formato{Agora: agora})
}

func chats(t *testing.T, b *mensagens.Banco, f mensagens.FiltroChats) map[string]mensagens.Chat {
	t.Helper()
	l, err := b.ListarChats(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]mensagens.Chat{}
	for _, c := range l {
		if _, dup := m[c.JID]; dup {
			t.Errorf("chat repetido na lista: %s", c.JID)
		}
		m[c.JID] = c
	}
	return m
}

func contem(t *testing.T, saida string, trechos ...string) {
	t.Helper()
	for _, tr := range trechos {
		if !strings.Contains(saida, tr) {
			t.Errorf("faltou %q em:\n%s", tr, saida)
		}
	}
}

func TestMensagemAoVivo(t *testing.T) {
	a := subir(t)
	id, f, b := a.conta(t, "arthur@exemplo.com")
	f.DefinirContato(bruno, types.ContactInfo{FullName: "Bruno Arruda", PushName: "Bruno"})

	f.Emitir(texto("A1", bruno, bruno, false, "Bruno", "Favor olhar e incrementar", t0))
	f.Emitir(texto("A2", bruno, eu, true, "", "Boa noite, Bruno", t0.Add(3*time.Hour+27*time.Minute)))
	// Sem agenda: o PushName dá nome ao chat.
	f.Emitir(texto("A3", maria, maria, false, "Maria Push", "oi", t0.Add(time.Minute)))

	saida := conversa(t, b, bruno)
	contem(t, saida,
		"Período: 15/12 18:30 → 15/12 21:57 (horário de Brasília) · 1 conversa · 2 mensagens",
		"## Bruno Arruda (individual)",
		"[15/12 18:30] Bruno Arruda: Favor olhar e incrementar",
		"[15/12 21:57] Eu: Boa noite, Bruno",
	)
	if strings.Index(saida, "Favor olhar") > strings.Index(saida, "Boa noite") {
		t.Errorf("fora da ordem cronológica:\n%s", saida)
	}
	cs := chats(t, b, mensagens.FiltroChats{})
	if cs[maria.String()].Nome != "Maria Push" || cs[bruno.String()].Nome != "Bruno Arruda" {
		t.Errorf("nomes dos chats: %+v", cs)
	}
	if got := cs[bruno.String()].Previa; got != "Boa noite, Bruno" {
		t.Errorf("prévia = %q", got)
	}
	if got := a.reg.lista(); len(got) != 3 || got[0] != id+"/A1" {
		t.Errorf("registro recebeu %v", got)
	}
}

func TestHistoricoDeGrupoComParticipante(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")
	f.MapearLID(mariaLID, maria)
	f.DefinirContato(maria, types.ContactInfo{FullName: "Maria da Agenda"})

	f.Emitir(historico(&waHistorySync.Conversation{
		ID:   proto.String(familia.String()),
		Name: proto.String("Família"),
		Messages: []*waHistorySync.HistorySyncMsg{
			// O histórico vem do mais novo para o mais antigo.
			msgHistorico("H3", familia, true, "", "", &waE2E.Message{Conversation: proto.String("já vou")}, t0.Add(2*time.Minute)),
			msgHistorico("H2", familia, false, bruno.String(), "Bruno", &waE2E.Message{Conversation: proto.String("cadê vocês?")}, t0.Add(time.Minute)),
			msgHistorico("H1", familia, false, mariaLID.String(), "Mari", &waE2E.Message{Conversation: proto.String("bom dia")}, t0),
		},
	}))

	saida := conversa(t, b, familia)
	contem(t, saida,
		"## Família (grupo)",
		"[15/12 18:30] Maria da Agenda: bom dia",
		"[15/12 18:31] Bruno: cadê vocês?",
		"[15/12 18:32] Eu: já vou",
	)
	msgs, _ := b.Mensagens(context.Background(), mensagens.FiltroMensagens{Remetente: maria.String()})
	if len(msgs) != 1 || msgs[0].ID != "H1" {
		t.Errorf("participante LID não virou telefone: %+v", msgs)
	}
	if got := a.reg.lista(); len(got) != 0 {
		t.Errorf("histórico não vai para o registro ao vivo: %v", got)
	}
}

func TestLIDComMapa(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")
	f.MapearLID(brunoLID, bruno)

	// Pelo mapa do store.
	f.Emitir(texto("L1", brunoLID, brunoLID, false, "Bruno", "pelo mapa", t0))
	// Pelo SenderAlt, sem precisar do mapa.
	m := texto("L2", mariaLID, mariaLID, false, "Maria", "pelo alt", t0)
	m.Info.SenderAlt = maria
	f.Emitir(m)
	// Enviada por mim a um LID, com RecipientAlt.
	m = texto("L3", mariaLID, eu, true, "", "resposta", t0.Add(time.Minute))
	m.Info.RecipientAlt = maria
	f.Emitir(m)

	cs := chats(t, b, mensagens.FiltroChats{})
	for _, lid := range []types.JID{brunoLID, mariaLID} {
		if _, ok := cs[lid.String()]; ok {
			t.Errorf("sobrou chat por LID: %s", lid)
		}
	}
	contem(t, conversa(t, b, bruno), "Bruno: pelo mapa")
	contem(t, conversa(t, b, maria), "Maria: pelo alt", "Eu: resposta")
}

func TestLIDSemMapaReconciliado(t *testing.T) {
	a := subir(t)
	id, f, b := a.conta(t, "arthur@exemplo.com")

	f.Emitir(texto("S1", zeLID, zeLID, false, "Zé do Push", "oi, sou novo", t0))
	// A mesma mensagem já gravada pelo número (o histórico às vezes entrega pelos dois lados).
	f.Emitir(historico(&waHistorySync.Conversation{
		ID: proto.String(ze.String()),
		Messages: []*waHistorySync.HistorySyncMsg{
			msgHistorico("S1", ze, false, "", "", &waE2E.Message{Conversation: proto.String("oi, sou novo")}, t0),
			msgHistorico("S0", ze, false, "", "", &waE2E.Message{Conversation: proto.String("antes")}, t0.Add(-time.Hour)),
		},
	}))

	cs := chats(t, b, mensagens.FiltroChats{})
	if c, ok := cs[zeLID.String()]; !ok || c.Nome != "Zé do Push" {
		t.Fatalf("sem mapa, a conversa fica no LID com o PushName: %+v", cs)
	}

	// O mapa chega; a reconexão dispara a reconciliação.
	f.MapearLID(zeLID, ze)
	f.Cair()
	prazo := time.Now().Add(5 * time.Second)
	for {
		cs = chats(t, b, mensagens.FiltroChats{})
		if _, ok := cs[zeLID.String()]; !ok {
			break
		}
		if time.Now().After(prazo) {
			t.Fatal("a reconciliação não moveu o chat do LID")
		}
		time.Sleep(20 * time.Millisecond)
	}
	c := cs[ze.String()]
	if c.Nome != "Zé do Push" {
		t.Errorf("nome do chat movido = %q", c.Nome)
	}
	saida := conversa(t, b, ze)
	contem(t, saida, "· 2 mensagens", "Zé do Push: antes", "Zé do Push: oi, sou novo")
	msgs, _ := b.Mensagens(context.Background(), mensagens.FiltroMensagens{Remetente: zeLID.String()})
	if len(msgs) != 0 {
		t.Errorf("sobrou remetente LID: %+v", msgs)
	}
	// Idempotente.
	if err := a.ing.Reconciliar(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if depois := conversa(t, b, ze); depois != saida {
		t.Errorf("segunda reconciliação mudou a conversa:\n%s", depois)
	}
}

func TestArquivada(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")
	f.MapearLID(brunoLID, bruno)

	f.Emitir(texto("R1", bruno, bruno, false, "Bruno", "oi", t0))
	f.Emitir(texto("R2", maria, maria, false, "Maria", "oi", t0))
	f.Emitir(&events.Archive{JID: brunoLID, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}})
	// Arquivada no histórico, sem mensagens: o chat vazio aparece.
	f.Emitir(historico(&waHistorySync.Conversation{ID: proto.String(familia.String()), Name: proto.String("Família"), Archived: proto.Bool(true)}))

	cs := chats(t, b, mensagens.FiltroChats{})
	if !cs[bruno.String()].Arquivada || cs[maria.String()].Arquivada || !cs[familia.String()].Arquivada {
		t.Errorf("arquivadas: %+v", cs)
	}
	if cs[familia.String()].Nome != "Família" {
		t.Errorf("chat vazio do histórico sem nome: %+v", cs[familia.String()])
	}
	vis := chats(t, b, mensagens.FiltroChats{OcultarArquivadas: true})
	if len(vis) != 1 || vis[maria.String()].JID == "" {
		t.Errorf("sem arquivadas: %+v", vis)
	}

	f.Emitir(&events.Archive{JID: bruno, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(false)}})
	if chats(t, b, mensagens.FiltroChats{})[bruno.String()].Arquivada {
		t.Error("desarquivar não valeu")
	}
}

func TestDocumentoComLegendaEEnvelopes(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")

	doc := &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		DocumentMessage: &waE2E.DocumentMessage{
			FileName: proto.String("EAP.pdf"), Caption: proto.String("Favor olhar"), Mimetype: proto.String("application/pdf"),
			URL:      proto.String("https://mmg.whatsapp.net/v/t62.7119-24/123_n.enc?ccb=11-4&oh=abc&oe=def"),
			MediaKey: []byte{1, 2, 3}, FileSHA256: []byte{4}, FileEncSHA256: []byte{5}, FileLength: proto.Uint64(2048),
		},
	}}}
	m := &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: bruno, Sender: bruno}, ID: "D1", PushName: "Bruno", Timestamp: t0,
	}, Message: doc}
	f.Emitir(m)

	// No histórico os envelopes chegam fechados: efêmera e view once.
	f.Emitir(historico(&waHistorySync.Conversation{
		ID: proto.String(bruno.String()),
		Messages: []*waHistorySync.HistorySyncMsg{
			msgHistorico("D3", bruno, false, "", "", &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				ImageMessage: &waE2E.ImageMessage{Caption: proto.String("só uma vez"), DirectPath: proto.String("/v/img?oh=1"), Mimetype: proto.String("image/jpeg")},
			}}}, t0.Add(2*time.Minute)),
			msgHistorico("D2", bruno, false, "", "", &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("some em 7 dias")},
			}}}, t0.Add(time.Minute)),
		},
	}))

	contem(t, conversa(t, b, bruno),
		"[15/12 18:30] Bruno: [documento: EAP.pdf] Favor olhar",
		"[15/12 18:31] Bruno: some em 7 dias",
		"[15/12 18:32] Bruno: [imagem] só uma vez",
	)
	got, err := b.Mensagem(context.Background(), bruno.String(), "D1")
	if err != nil {
		t.Fatal(err)
	}
	md := got.Midia
	if md == nil || md.Tipo != "document" || md.Arquivo != "EAP.pdf" || md.Mimetype != "application/pdf" ||
		md.DirectPath != "/v/t62.7119-24/123_n.enc?ccb=11-4&oh=abc&oe=def" || md.Tamanho != 2048 ||
		string(md.MediaKey) != "\x01\x02\x03" || string(md.FileSHA256) != "\x04" || string(md.FileEncSHA256) != "\x05" {
		t.Errorf("mídia gravada: %+v", md)
	}
	// O nome do documento também entra na busca.
	if l, _ := b.Buscar(context.Background(), "eap", mensagens.FiltroMensagens{}); len(l) != 1 {
		t.Errorf("busca pelo nome do arquivo achou %d", len(l))
	}
}

func TestBuscaSemAcentoECaixa(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")
	f.Emitir(texto("B1", bruno, bruno, false, "Bruno", "Reunião amanhã no CAFÉ da praça", t0))
	f.Emitir(texto("B2", maria, maria, false, "Maria", "o cafezinho tá pronto", t0.Add(time.Minute)))
	f.Emitir(texto("B3", maria, maria, false, "Maria", "nada a ver", t0.Add(2*time.Minute)))

	casos := map[string][]string{
		"reuniao":         {"B1"},
		"REUNIÃO amanha":  {"B1"},
		"café":            {"B1", "B2"}, // prefixo: cafe* acha cafezinho
		"cafe praca":      {"B1"},
		"inexistente":     nil,
		`"; DROP TABLE x`: nil,
	}
	for q, quer := range casos {
		l, err := b.Buscar(context.Background(), q, mensagens.FiltroMensagens{})
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var ids []string
		for _, m := range l {
			ids = append(ids, m.ID)
		}
		if strings.Join(ids, ",") != strings.Join(quer, ",") {
			t.Errorf("busca %q achou %v, queria %v", q, ids, quer)
		}
	}
	if l, _ := b.Buscar(context.Background(), "café", mensagens.FiltroMensagens{ChatJID: maria.String()}); len(l) != 1 || l[0].ID != "B2" {
		t.Errorf("busca filtrada pelo chat: %+v", l)
	}
	if _, err := b.Buscar(context.Background(), " !? ", mensagens.FiltroMensagens{}); err != mensagens.ErrBuscaVazia {
		t.Errorf("busca vazia: %v", err)
	}
}

func TestDuasContasIsoladas(t *testing.T) {
	a := subir(t)
	_, fa, ba := a.conta(t, "arthur@exemplo.com")
	_, fb, bb := a.conta(t, "francisco@exemplo.com")

	fa.Emitir(texto("X1", bruno, bruno, false, "Bruno", "segredo do Arthur", t0))
	fb.Emitir(texto("Y1", maria, maria, false, "Maria", "assunto do Francisco", t0))

	if l, _ := bb.Buscar(context.Background(), "segredo", mensagens.FiltroMensagens{}); len(l) != 0 {
		t.Errorf("conta B achou mensagem da A: %+v", l)
	}
	if l, _ := ba.Buscar(context.Background(), "assunto", mensagens.FiltroMensagens{}); len(l) != 0 {
		t.Errorf("conta A achou mensagem da B: %+v", l)
	}
	ca, cb := chats(t, ba, mensagens.FiltroChats{}), chats(t, bb, mensagens.FiltroChats{})
	if len(ca) != 1 || ca[bruno.String()].JID == "" || len(cb) != 1 || cb[maria.String()].JID == "" {
		t.Errorf("chats A=%v B=%v", ca, cb)
	}
	if _, err := bb.Mensagem(context.Background(), bruno.String(), "X1"); err != mensagens.ErrNaoEncontrado {
		t.Errorf("conta B leu a mensagem X1 da A: %v", err)
	}
}

func TestStatusForaDasListas(t *testing.T) {
	a := subir(t)
	_, f, b := a.conta(t, "arthur@exemplo.com")
	status := types.NewJID("status", types.BroadcastServer)
	f.Emitir(texto("T1", status, bruno, false, "Bruno", "meu status", t0))
	f.Emitir(texto("T2", bruno, bruno, false, "Bruno", "oi", t0))

	if cs := chats(t, b, mensagens.FiltroChats{}); len(cs) != 1 {
		t.Errorf("status apareceu na lista: %v", cs)
	}
	if cs := chats(t, b, mensagens.FiltroChats{IncluirStatus: true}); len(cs) != 2 {
		t.Errorf("status pedido não veio: %v", cs)
	}
	if l, _ := b.Mensagens(context.Background(), mensagens.FiltroMensagens{}); len(l) != 1 {
		t.Errorf("mensagens sem chat incluíram status: %d", len(l))
	}
}
