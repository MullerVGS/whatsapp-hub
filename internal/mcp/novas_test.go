package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/transcricao"
)

// ambienteEventos é o serviço como o main liga: ingestão e log de eventos
// ouvindo o gerente do cliente falso, com o relógio do log ajustável.
type ambienteEventos struct {
	*ambienteIngestao
	log    *registro.Log
	desvio atomic.Int64 // somado ao relógio do log
	transc *transcricao.Servico
	temp   string // onde a transcrição põe os áudios em trânsito
}

func subirComEventos(t *testing.T) *ambienteEventos { return subirComTranscricao(t, nil) }

// subirComTranscricao liga também a fila de transcrição, com o motor no lugar
// do transcritor.
func subirComTranscricao(t *testing.T, motor transcricao.Motor) *ambienteEventos {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	a := &ambiente{contas: store, logs: &logSeguro{}, bancos: mensagens.NovosBancos(store.Pasta)}
	a.chaves = cifrateste.Cifrar(t, store, a.bancos)
	lg := slog.New(slog.NewTextHandler(a.logs, nil))
	e := &ambienteEventos{}
	e.log = registro.Novo(a.bancos, registro.Opcoes{Log: lg, Agora: func() time.Time {
		return time.Now().Add(time.Duration(e.desvio.Load()))
	}})

	falsos := sessoes.NovosFalsos()
	g := sessoes.NovoGerente(store, falsos.Fabrica(), lg)
	g.BackoffMin, g.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	g.EsperaConexao, g.EsperaCodigo, g.VerificarACada = time.Second, time.Second, 20*time.Millisecond
	ing := ingestao.Novo(a.bancos, lg)
	ing.Registro = e.log
	arqs := arquivos.Novo(arquivos.Opcoes{Pasta: store.Pasta, Log: lg})
	if motor != nil {
		e.temp = t.TempDir()
		e.transc, err = transcricao.Novo(transcricao.Opcoes{Motor: motor, Bancos: a.bancos, Sessoes: g, Eventos: e.log,
			Arquivos: arqs, Temp: e.temp, Log: lg, Espera: 20 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		ing.Transcricao = e.transc
	}
	ing.Ligar(g)
	e.log.Ligar(g)
	if err := g.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, parar := context.WithCancel(context.Background())
	fim := make(chan struct{})
	go func() {
		defer close(fim)
		e.transc.Rodar(ctx, func(ctx context.Context) ([]string, error) {
			l, err := store.Listar(ctx)
			var ids []string
			for _, c := range l {
				ids = append(ids, c.ID)
			}
			return ids, err
		})
	}()
	t.Cleanup(func() {
		parar()
		<-fim
		g.Parar()
		ing.Parar()
		a.bancos.Fechar()
	})

	a.srv = httptest.NewUnstartedServer(nil)
	a.srv.Start()
	t.Cleanup(a.srv.Close)
	a.auth, err = oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: a.srv.URL, Log: lg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.auth.Fechar() })
	a.ger = g
	a.srv.Config.Handler = servidor.Novo(servidor.Opcoes{
		Contas: store, Gerente: g, Log: lg, OAuth: a.auth, Mensagens: a.bancos, Eventos: e.log, Versao: "teste",
		Arquivos: arqs, Transcricao: e.transc,
	})
	a.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	e.ambienteIngestao = &ambienteIngestao{ambiente: a, falsos: falsos, g: g}
	return e
}

func (e *ambienteEventos) contaID(t *testing.T, email string) string {
	t.Helper()
	_, c := e.banco(t, email)
	return c.ID
}

// todos devolve o log inteiro da conta.
func (e *ambienteEventos) todos(t *testing.T, conta string) []eventos.Evento {
	t.Helper()
	evs, err := e.log.Depois(context.Background(), conta, 0, registro.Filtro{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// agora em segundos, como o WhatsApp manda.
func seg(d time.Duration) time.Time { return time.Now().Add(d).Truncate(time.Second) }

func chave(id string) *waCommon.MessageKey { return &waCommon.MessageKey{ID: proto.String(id)} }

func reacao(id, emoji string) *waE2E.Message {
	return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: chave(id), Text: proto.String(emoji)}}
}

func edicao(id, texto string) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: chave(id), EditedMessage: txt(texto)}}
}

func revogacao(id string) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: chave(id)}}
}

func TestGetNewMessagesPosicoesPorCliente(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirGrupo(jTarefas, "Tarefas")

	t1, t2 := seg(-50*time.Minute), seg(-40*time.Minute)
	f.Emitir(evento("ANTIGA", jBruno, jBruno, "Bruno", txt("de ontem cedo"), seg(-30*time.Hour)))
	f.Emitir(evento("N1", jBruno, jBruno, "Bruno", txt("Favor olhar e incrementar"), t1))
	f.Emitir(evento("N2", jTarefas, jAna, "Ana", txt("Comprar café"), t2))
	f.Emitir(evento("ST", types.StatusBroadcastJID, jAna, "Ana", txt("status"), t2))
	f.Emitir(evento("N1", jBruno, jBruno, "Bruno", txt("Favor olhar e incrementar"), t1)) // reentrega

	tok1, cli1 := e.tokenPeloFluxo(t, "a@x.com")
	tok2, cli2 := e.tokenPeloFluxo(t, "a@x.com")
	if cli1 == cli2 {
		t.Fatal("os dois tokens saíram do mesmo cliente")
	}
	cs1, cs2 := e.conectar(t, tok1, ""), e.conectar(t, tok2, "")

	// Primeira chamada: últimas 24 h, sem status, sem repetir a reentrega.
	r := texto(t, cs1, "get_new_messages", nil)
	linhas := linhasDe(r)
	if len(linhas) != 5 || !strings.HasPrefix(linhas[0], "Período: ") ||
		!strings.HasSuffix(linhas[0], "(horário de Brasília) · 2 conversas · 2 mensagens") ||
		linhas[1] != "## Bruno Arruda (individual)" ||
		linhas[2] != "["+h(t1)+"] Bruno Arruda: Favor olhar e incrementar" ||
		linhas[3] != "## Tarefas (grupo)" ||
		linhas[4] != "["+h(t2)+"] Ana Lima: Comprar café" {
		t.Fatalf("primeira chamada:\n%s", r)
	}
	if s := texto(t, cs1, "get_new_messages", nil); s != "Nenhuma mensagem nova." {
		t.Fatalf("segunda chamada sem novidade: %q", s)
	}
	// O outro cliente da mesma conta tem a própria posição.
	if s := texto(t, cs2, "get_new_messages", nil); !strings.Contains(s, "Favor olhar") || !strings.Contains(s, "Comprar café") {
		t.Fatalf("cliente 2 na primeira chamada:\n%s", s)
	}

	// Chega uma nova, a conta manda uma pelo celular e um agente manda uma pela API.
	t3 := seg(-10 * time.Minute)
	f.Emitir(evento("N3", jBruno, jBruno, "Bruno", txt("Mais uma"), t3))
	f.Emitir(evento("N4", jBruno, jEu, "", txt("Respondi do celular"), t3))
	if s := texto(t, cs2, "send_message", map[string]any{"recipient": "5527900000001", "message": "enviada pelo agente"}); !strings.Contains(s, "message_id=") {
		t.Fatalf("send_message: %s", s)
	}
	r = texto(t, cs1, "get_new_messages", map[string]any{"with_ids": true})
	exigir(t, "cliente 1 depois", r,
		[]string{"· 1 conversa · 2 mensagens", "[" + h(t3) + " id=N3] Bruno Arruda: Mais uma", "[" + h(t3) + " id=N4] Eu: Respondi do celular"},
		[]string{"enviada pelo agente", "Favor olhar", "Comprar café"})
	r = texto(t, cs2, "get_new_messages", nil)
	exigir(t, "cliente 2 depois", r, []string{"Mais uma", "Respondi do celular"}, []string{"enviada pelo agente", "id="})
	if s := texto(t, cs2, "get_new_messages", nil); s != "Nenhuma mensagem nova." {
		t.Fatalf("via_api voltou como nova: %q", s)
	}

	// since relê sem mexer na posição: a próxima chamada normal ainda traz N5.
	f.Emitir(evento("N5", jTarefas, jAna, "Ana", txt("Reunião às 15h"), seg(-time.Minute)))
	desde := seg(-45 * time.Minute).In(mensagens.Brasilia).Format("2006-01-02T15:04:05")
	r = texto(t, cs1, "get_new_messages", map[string]any{"since": desde})
	exigir(t, "since", r, []string{"Comprar café", "Mais uma", "Reunião às 15h"}, []string{"Favor olhar", "enviada pelo agente", "status"})
	r = texto(t, cs1, "get_new_messages", nil)
	exigir(t, "depois do since", r, []string{"Reunião às 15h"}, []string{"Mais uma", "Comprar café"})
	if s := texto(t, cs1, "get_new_messages", map[string]any{"since": time.Now().Add(time.Minute).Format(time.RFC3339)}); !strings.HasPrefix(s, "Nenhuma mensagem desde ") {
		t.Fatalf("since sem nada: %q", s)
	}

	// Filtro por chat e por tipo: posição própria, sem engolir as outras conversas.
	r = texto(t, cs1, "get_new_messages", map[string]any{"chat_jid": jTarefas.String()})
	exigir(t, "chat_jid", r, []string{"Comprar café", "Reunião às 15h"}, []string{"Bruno"})
	r = texto(t, cs1, "get_new_messages", map[string]any{"kind": "direct"})
	exigir(t, "kind=direct", r, []string{"Favor olhar", "Mais uma"}, []string{"Tarefas", "Comprar café"})
	if s, erro := chamar(t, cs1, "get_new_messages", map[string]any{"kind": "canal"}); !erro {
		t.Errorf("kind fora da lista aceito: %s", s)
	}

	// Editada depois de chegar aparece com o texto novo; apagada some.
	f.Emitir(evento("N6", jBruno, jBruno, "Bruno", txt("rascunho"), seg(0)))
	f.Emitir(evento("N7", jBruno, jBruno, "Bruno", txt("vou apagar"), seg(0)))
	f.Emitir(evento("E6", jBruno, jBruno, "Bruno", edicao("N6", "texto final"), seg(0)))
	f.Emitir(evento("R7", jBruno, jBruno, "Bruno", revogacao("N7"), seg(0)))
	r = texto(t, cs2, "get_new_messages", nil)
	exigir(t, "editada e apagada", r, []string{"Bruno Arruda: texto final", "Reunião às 15h", "· 2 conversas · 2 mensagens"}, []string{"rascunho", "vou apagar"})
}

func TestGetNewMessagesAnotacoesECorte(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.Emitir(evento("L", jBruno, jBruno, "Bruno", txt(longaZapizi), seg(-time.Minute)))
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	lt, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *sdk.Tool
	for _, tl := range lt.Tools {
		if tl.Name == "get_new_messages" {
			tool = tl
		}
	}
	if tool == nil {
		t.Fatal("falta get_new_messages")
	}
	if an := tool.Annotations; an == nil || !an.ReadOnlyHint || an.DestructiveHint == nil || *an.DestructiveHint ||
		an.OpenWorldHint == nil || *an.OpenWorldHint {
		t.Errorf("anotações: %+v", tool.Annotations)
	}
	if n := len(tool.Description); n == 0 || n > 1000 {
		t.Errorf("descrição com %d bytes", n)
	}
	r := texto(t, cs, "get_new_messages", nil)
	if !strings.Contains(r, "(cortada: 1.274 caracteres; get_message_context com o id para ler inteira)") {
		t.Errorf("sem corte:\n%s", r)
	}
	if a := ultimaAcao(t, mustBanco(t, e, "a@x.com")); a.Tool != "get_new_messages" || !a.Sucesso {
		t.Errorf("log de ações: %+v", a)
	}
}

func mustBanco(t *testing.T, e *ambienteEventos, email string) *mensagens.Banco {
	t.Helper()
	b, _ := e.banco(t, email)
	return b
}

// lerQuadro faz o caminho do /stream: Quadro no servidor, eventos.Ler no channel.
func lerQuadro(t *testing.T, ev eventos.Evento) (string, eventos.Evento) {
	t.Helper()
	q, err := eventos.Quadro(ev)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(bytes.NewReader(q))
	var id, tipo, data string
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ": ")
		switch k {
		case "id":
			id = v
		case "event":
			tipo = v
		case "data":
			data = v
		}
	}
	if id != fmt.Sprint(ev.Cabecalho().Cursor) || tipo != string(ev.Cabecalho().Tipo) {
		t.Fatalf("quadro: id=%s event=%s para %+v", id, tipo, ev.Cabecalho())
	}
	lido, err := eventos.Ler([]byte(data))
	if err != nil {
		t.Fatalf("eventos.Ler(%s): %v", data, err)
	}
	return data, lido
}

func TestEventosNoContratoDoStream(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	conta := e.contaID(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	f.DefinirContato(jAna, types.ContactInfo{FullName: "Ana Lima"})
	f.DefinirGrupo(jTarefas, "Tarefas")
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	em := seg(-5 * time.Minute)
	f.Emitir(evento("G1", jTarefas, jAna, "Ana", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName: proto.String("EAP.pdf"), Mimetype: proto.String("application/pdf"), Caption: proto.String("segue")}}, em))
	f.Emitir(evento("G2", jTarefas, jAna, "Ana", txt("original"), em))
	f.Emitir(evento("X1", jTarefas, jBruno, "Bruno", reacao("G1", "👍"), em.Add(time.Second)))
	f.Emitir(evento("X2", jTarefas, jBruno, "Bruno", reacao("G1", ""), em.Add(2*time.Second)))
	// Edição como o whatsmeow entrega depois do UnwrapRaw e com o envelope.
	f.Emitir(evento("X3", jTarefas, jAna, "Ana", edicao("G2", "corrigida"), em.Add(3*time.Second)))
	f.Emitir(evento("X4", jTarefas, jAna, "Ana", &waE2E.Message{EditedMessage: &waE2E.FutureProofMessage{
		Message: edicao("G2", "corrigida de novo")}}, em.Add(4*time.Second)))
	f.Emitir(evento("X5", jTarefas, jAna, "Ana", revogacao("G1"), em.Add(5*time.Second)))
	f.Cair()
	limite := time.Now().Add(5 * time.Second)
	for !e.g.Situacao(conta).Conectado {
		if time.Now().After(limite) {
			t.Fatal("não reconectou")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// O falso se diz conectado antes de avisar quem ouve.
	ate(t, "a reconexão no log", func() bool {
		evs := e.todos(t, conta)
		s, ok := evs[len(evs)-1].(*eventos.Sessao)
		return ok && s.Estado == eventos.Conectado
	})
	f.Emitir(&events.TemporaryBan{Code: events.TempBanSentToTooManyPeople})

	// Ações pela API.
	r := texto(t, cs, "send_message", map[string]any{"recipient": jBruno.String(), "message": "pela API"})
	id := strings.TrimSpace(strings.Split(strings.Split(r, "message_id=")[1], "·")[0])
	texto(t, cs, "react_to_message", map[string]any{"message_id": "G2"})
	texto(t, cs, "edit_message", map[string]any{"message_id": id, "message": "pela API, editada"})
	texto(t, cs, "delete_message", map[string]any{"message_id": id})
	f.FalharEnviosCom(1, fmt.Errorf("%w 463", whatsmeow.ErrServerReturnedError))
	if s := erroDe(t, cs, "send_message", map[string]any{"recipient": "5527900000077", "message": "contato novo"}); !strings.Contains(s, "463") || strings.Contains(s, "contato novo") {
		t.Errorf("erro do 463: %q", s)
	}

	type esperado struct {
		tipo                eventos.Tipo
		msgID, remet, extra string
		deMim, viaAPI       bool
	}
	quer := []esperado{
		{tipo: eventos.TipoSessao, extra: "conectado"},
		{tipo: eventos.TipoMensagem, msgID: "G1", remet: "Ana Lima", extra: "segue"},
		{tipo: eventos.TipoMensagem, msgID: "G2", remet: "Ana Lima", extra: "original"},
		{tipo: eventos.TipoReacao, msgID: "G1", remet: "Bruno Arruda", extra: "👍"},
		{tipo: eventos.TipoReacao, msgID: "G1", remet: "Bruno Arruda", extra: ""},
		{tipo: eventos.TipoEdicao, msgID: "G2", remet: "Ana Lima", extra: "corrigida"},
		{tipo: eventos.TipoEdicao, msgID: "G2", remet: "Ana Lima", extra: "corrigida de novo"},
		{tipo: eventos.TipoApagada, msgID: "G1", remet: "Ana Lima"},
		{tipo: eventos.TipoSessao, extra: "desconectado"},
		{tipo: eventos.TipoSessao, extra: "conectado"},
		{tipo: eventos.TipoSessao, extra: "ban_temporario"},
		{tipo: eventos.TipoMensagem, msgID: id, remet: "Eu", extra: "pela API", deMim: true, viaAPI: true},
		{tipo: eventos.TipoReacao, msgID: "G2", remet: "Eu", extra: "✅", deMim: true, viaAPI: true},
		{tipo: eventos.TipoEdicao, msgID: id, remet: "Eu", extra: "pela API, editada", deMim: true, viaAPI: true},
		{tipo: eventos.TipoApagada, msgID: id, remet: "Eu", deMim: true, viaAPI: true},
		{tipo: eventos.TipoSessao, extra: "limite_463"},
	}
	evs := e.todos(t, conta)
	if len(evs) != len(quer) {
		for _, ev := range evs {
			d, _ := lerQuadro(t, ev)
			t.Log(d)
		}
		t.Fatalf("%d eventos, queria %d", len(evs), len(quer))
	}
	var anterior int64
	for i, ev := range evs {
		data, lido := lerQuadro(t, ev)
		q := quer[i]
		c := lido.Cabecalho()
		if c.Tipo != q.tipo || c.Cursor <= anterior || c.Cursor != ev.Cabecalho().Cursor {
			t.Fatalf("evento %d: %s (anterior %d)", i, data, anterior)
		}
		anterior = c.Cursor
		var conv eventos.Conversa
		var extra string
		switch v := lido.(type) {
		case *eventos.Sessao:
			if string(v.Estado) != q.extra || !strings.Contains(data, `-03:00"`) {
				t.Errorf("evento %d: %s", i, data)
			}
			continue
		case *eventos.Mensagem:
			conv, extra = v.Conversa, v.Texto
			if q.msgID == "G1" && (v.Midia == nil || v.Midia.Tipo != "documento" || v.Midia.Nome != "EAP.pdf" || v.Midia.Mime != "application/pdf") {
				t.Errorf("mídia: %s", data)
			}
		case *eventos.Reacao:
			conv, extra = v.Conversa, v.Emoji
			if !strings.Contains(data, `"emoji":""`) && v.Emoji == "" {
				t.Errorf("reação removida sem emoji vazio: %s", data)
			}
		case *eventos.Edicao:
			conv, extra = v.Conversa, v.Texto
		case *eventos.Apagada:
			conv = v.Conversa
		}
		if conv.MessageID != q.msgID || conv.Remetente != q.remet || extra != q.extra ||
			conv.DeMim != q.deMim || conv.ViaAPI != q.viaAPI {
			t.Errorf("evento %d: %s", i, data)
		}
		if q.msgID[0] == 'G' && (conv.ChatJID != jTarefas.String() || conv.ChatNome != "Tarefas" || !conv.Grupo) {
			t.Errorf("evento %d sem a conversa: %s", i, data)
		}
		if q.msgID == id && (conv.ChatJID != jBruno.String() || conv.ChatNome != "Bruno Arruda" || conv.Grupo) {
			t.Errorf("evento %d sem a conversa: %s", i, data)
		}
		if _, off := conv.Horario.Zone(); off != -3*3600 || !strings.Contains(data, `-03:00"`) {
			t.Errorf("evento %d fora do horário de Brasília: %s", i, data)
		}
	}

	// O banco acompanhou: G2 editada, G1 apagada.
	r = texto(t, cs, "list_messages", map[string]any{"chat_jid": jTarefas.String()})
	exigir(t, "list_messages", r, []string{"corrigida de novo"}, []string{"EAP.pdf", "original"})

	// Os filtros do /stream: chats (sessão passa sempre), tipos e via_api.
	so, err := e.log.Depois(context.Background(), conta, 0, registro.Filtro{Chats: []string{jBruno.String()}, SemViaAPI: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range so {
		if ev.Cabecalho().Tipo != eventos.TipoSessao {
			t.Errorf("filtro de chat deixou passar %+v", ev)
		}
	}
	if len(so) != 5 {
		t.Errorf("filtro de chat: %d eventos, queria os 5 de sessão", len(so))
	}
	if ult, _ := e.log.Ultimo(context.Background(), conta); ult != evs[len(evs)-1].Cabecalho().Cursor {
		t.Errorf("Ultimo = %d", ult)
	}

	// A conta B não vê nada da A.
	e.parear(t, "b@x.com")
	for _, ev := range e.todos(t, e.contaID(t, "b@x.com")) {
		if ev.Cabecalho().Tipo != eventos.TipoSessao {
			t.Errorf("B recebeu %+v", ev)
		}
	}
}

func TestEventosRetencaoNaoTocaNasMensagens(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	conta := e.contaID(t, "a@x.com")
	f.DefinirContato(jBruno, types.ContactInfo{FullName: "Bruno Arruda"})
	tok, _ := e.tokenPeloFluxo(t, "a@x.com")
	cs := e.conectar(t, tok, "")

	// Entra no log há 31 dias.
	e.desvio.Store(int64(-31 * 24 * time.Hour))
	velha := seg(-31 * 24 * time.Hour)
	f.Emitir(evento("VELHA", jBruno, jBruno, "Bruno", txt("mensagem de um mês atrás"), velha))
	e.desvio.Store(0)
	if n := len(e.todos(t, conta)); n != 2 { // conectado + VELHA
		t.Fatalf("antes da limpeza: %d eventos", n)
	}

	// O próximo evento dispara a limpeza.
	f.Emitir(evento("NOVA", jBruno, jBruno, "Bruno", txt("de agora"), seg(0)))
	evs := e.todos(t, conta)
	for _, ev := range evs {
		if m, ok := ev.(*eventos.Mensagem); ok && m.MessageID == "VELHA" {
			t.Fatal("o evento de 31 dias continuou no log")
		}
	}
	r := texto(t, cs, "get_new_messages", map[string]any{"since": velha.Add(-time.Hour).Format(time.RFC3339)})
	exigir(t, "since depois da limpeza", r, []string{"de agora"}, []string{"um mês atrás"})
	r = texto(t, cs, "list_messages", map[string]any{"chat_jid": jBruno.String()})
	exigir(t, "mensagens intactas", r, []string{"mensagem de um mês atrás", "de agora"}, nil)

	// A limpeza periódica pega a conta que não recebe nada.
	e.desvio.Store(int64(-40 * 24 * time.Hour))
	if _, err := e.log.Gravar(context.Background(), conta, &eventos.Sessao{Estado: eventos.Desconectado}); err != nil {
		t.Fatal(err)
	}
	e.desvio.Store(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.log.Rodar(ctx, 10*time.Millisecond, func(context.Context) ([]string, error) { return []string{conta}, nil })
	limite := time.Now().Add(5 * time.Second)
	for {
		evs := e.todos(t, conta)
		antigo := false
		for _, ev := range evs {
			if s, ok := ev.(*eventos.Sessao); ok && s.Estado == eventos.Desconectado {
				antigo = true
			}
		}
		if !antigo {
			break
		}
		if time.Now().After(limite) {
			t.Fatal("a limpeza periódica não rodou")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r = texto(t, cs, "list_messages", map[string]any{"chat_jid": jBruno.String()})
	exigir(t, "mensagens intactas depois da periódica", r, []string{"mensagem de um mês atrás", "de agora"}, nil)
	// O cursor não volta depois da limpeza.
	ult, _ := e.log.Ultimo(context.Background(), conta)
	c, _ := e.log.Gravar(context.Background(), conta, &eventos.Sessao{Estado: eventos.Conectado})
	if c != ult+1 {
		t.Errorf("cursor depois da limpeza = %d, último era %d", c, ult)
	}
}

func TestAssinaturaRecebeEventoNovo(t *testing.T) {
	e := subirComEventos(t)
	f := e.parear(t, "a@x.com")
	conta := e.contaID(t, "a@x.com")
	ult, err := e.log.Ultimo(context.Background(), conta)
	if err != nil {
		t.Fatal(err)
	}

	a := e.log.Assinar(conta)
	defer a.Cancelar()
	outra := e.log.Assinar("outra-conta")
	defer outra.Cancelar()

	// Esperar fica parado até chegar o evento.
	type res struct {
		evs []eventos.Evento
		err error
	}
	fim := make(chan res, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		evs, err := e.log.Esperar(ctx, conta, ult, registro.Filtro{Tipos: []eventos.Tipo{eventos.TipoMensagem}})
		fim <- res{evs, err}
	}()
	time.Sleep(50 * time.Millisecond)
	f.Emitir(evento("A1", jBruno, jBruno, "Bruno", txt("acorda"), seg(0)))

	select {
	case <-a.C:
	case <-time.After(5 * time.Second):
		t.Fatal("a assinatura não recebeu o sinal")
	}
	r := <-fim
	if r.err != nil || len(r.evs) != 1 || r.evs[0].(*eventos.Mensagem).MessageID != "A1" {
		t.Fatalf("Esperar = %+v, %v", r.evs, r.err)
	}
	select {
	case <-outra.C:
		t.Error("a assinatura de outra conta foi acordada")
	default:
	}

	// Sem evento novo, Esperar devolve o erro do contexto.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.log.Esperar(ctx, conta, r.evs[0].Cabecalho().Cursor, registro.Filtro{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Esperar sem novidade: %v", err)
	}
	// Cancelada, não recebe mais.
	a.Cancelar()
	f.Emitir(evento("A2", jBruno, jBruno, "Bruno", txt("de novo"), seg(0)))
	select {
	case <-a.C:
		t.Error("assinatura cancelada recebeu sinal")
	default:
	}
}
