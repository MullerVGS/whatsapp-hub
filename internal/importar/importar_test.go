package importar_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/importar"
	"github.com/MullerVGS/whatsapp-hub/internal/importar/forkteste"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const email = "dono@exemplo.com"

type ambiente struct {
	contas *contas.Store
	oauth  *oauth.Servico
	fork   *forkteste.Instancia
	log    *slog.Logger
}

func novoAmbiente(t *testing.T) *ambiente {
	t.Helper()
	dir := t.TempDir()
	cs, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Fechar() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: cs, URLPublica: "https://hub.exemplo.dev", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Fechar() })
	return &ambiente{contas: cs, oauth: svc, fork: forkteste.Nova(t), log: log}
}

func (a *ambiente) importar(t *testing.T) importar.Relatorio {
	t.Helper()
	r, err := importar.Importar(context.Background(), a.opcoes())
	if err != nil {
		t.Fatalf("importar: %v\n%s", err, r)
	}
	return r
}

func (a *ambiente) opcoes() importar.Opcoes {
	return importar.Opcoes{
		Contas: a.contas, OAuth: a.oauth, Email: email, Log: a.log,
		WhatsappDB: a.fork.WhatsappDB, MessagesDB: a.fork.MessagesDB, OAuthJSON: a.fork.OAuthJSON,
	}
}

func (a *ambiente) banco(t *testing.T, contaID string) *mensagens.Banco {
	t.Helper()
	b, err := mensagens.Abrir(a.contas.Pasta(contaID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Fechar() })
	return b
}

func pn(u string) string  { return u + "@s.whatsapp.net" }
func lid(u string) string { return u + "@lid" }

// impressao é o conteúdo de cada arquivo da pasta, para provar que a origem
// não mudou (nem ganhou arquivo).
func impressao(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	m := map[string][32]byte{}
	entradas, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entradas {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = sha256.Sum256(b)
	}
	return m
}

func porID(t *testing.T, msgs []mensagens.Mensagem) map[string]mensagens.Mensagem {
	t.Helper()
	m := map[string]mensagens.Mensagem{}
	for _, x := range msgs {
		m[x.ID] = x
	}
	return m
}

func ids(msgs []mensagens.Mensagem) string {
	var s []string
	for _, m := range msgs {
		s = append(s, m.ID)
	}
	return strings.Join(s, ",")
}

func TestImportaAInstanciaDoFork(t *testing.T) {
	a := novoAmbiente(t)
	ctx := context.Background()
	antes := impressao(t, a.fork.Dir)

	r := a.importar(t)

	if r.Sessao != "copiada" || r.Dispositivo != forkteste.Dispositivo.String() {
		t.Errorf("sessão = %q %q", r.Sessao, r.Dispositivo)
	}
	if r.Chats != 5 || r.ChatsNovos != 4 || r.ChatsLIDParaTelefone != 1 {
		t.Errorf("chats: %+v", r)
	}
	if r.Mensagens != len(forkteste.Mensagens) || r.MensagensNovas != 12 || r.Ignoradas != 2 {
		t.Errorf("mensagens: lidas %d novas %d ignoradas %d", r.Mensagens, r.MensagensNovas, r.Ignoradas)
	}
	if r.RemetentesPorTamanho != 2 {
		t.Errorf("remetentes pelo tamanho = %d, quero 2 (Davi e Eva)", r.RemetentesPorTamanho)
	}
	if r.Duracao <= 0 || r.TempoMensagens <= 0 {
		t.Errorf("tempos: %v %v", r.Duracao, r.TempoMensagens)
	}
	if r.OAuth.Clientes != 1 || r.OAuth.Acessos != 1 {
		t.Errorf("oauth: %+v", r.OAuth)
	}
	if s := r.String(); strings.Contains(s, forkteste.Proprio) || strings.Contains(s, "Café") {
		t.Errorf("relatório com número ou conteúdo:\n%s", s)
	}

	// A origem ficou intacta.
	depois := impressao(t, a.fork.Dir)
	if len(antes) != len(depois) {
		t.Errorf("arquivos na origem: antes %v, depois %v", antes, depois)
	}
	for k, v := range antes {
		if depois[k] != v {
			t.Errorf("%s mudou", k)
		}
	}

	b := a.banco(t, r.Conta.ID)

	// Conversas: as mesmas do fork, com o chat LID da Ana junto ao do telefone e o status fora.
	chats, err := b.ListarChats(ctx, mensagens.FiltroChats{})
	if err != nil {
		t.Fatal(err)
	}
	var lista []string
	for _, c := range chats {
		lista = append(lista, c.JID+"="+c.Nome)
	}
	quero := forkteste.Grupo + "=Família," + pn(forkteste.Ana) + "=Ana," + lid(forkteste.BiaLID) + "=Bia"
	if got := strings.Join(lista, ","); got != quero {
		t.Errorf("chats = %s\nquero    %s", got, quero)
	}
	bia, err := b.Chat(ctx, lid(forkteste.BiaLID))
	if err != nil || !bia.Arquivada {
		t.Errorf("Bia arquivada: %+v %v", bia, err)
	}
	fam, _ := b.Chat(ctx, forkteste.Grupo)
	if !fam.Grupo || !fam.UltimaEm.Equal(forkteste.Hora(12, 16, 8, 10)) {
		t.Errorf("grupo: %+v", fam)
	}

	// Conversa individual: ordem, remetentes, via_api, mídia.
	ana, err := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: pn(forkteste.Ana)})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(ana); got != "A0,A1,A2,A3" {
		t.Fatalf("mensagens da Ana = %s", got)
	}
	m := porID(t, ana)
	if m["A0"].Remetente != pn(forkteste.Ana) || m["A0"].RemetenteNome != "Ana" {
		t.Errorf("A0 (pelo LID): %q %q", m["A0"].Remetente, m["A0"].RemetenteNome)
	}
	if !m["A1"].Em.Equal(forkteste.Hora(12, 15, 18, 0)) || m["A1"].Em.Unix() != time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("A1 em %v", m["A1"].Em)
	}
	if a2 := m["A2"]; !a2.DeMim || !a2.ViaAPI || a2.Remetente != pn(forkteste.Proprio) || a2.RemetenteNome != "Eu" {
		t.Errorf("A2: %+v", a2)
	}
	if m["A1"].ViaAPI {
		t.Error("A1 não veio pela API")
	}
	md := m["A3"].Midia
	if md == nil {
		t.Fatal("A3 sem mídia")
	}
	if md.Tipo != "image" || md.Arquivo != "" || md.Mimetype != "image/jpeg" || md.URL != forkteste.URLImagem ||
		md.DirectPath != forkteste.CaminhoImg || string(md.MediaKey) != "chave-da-midia-32-bytes-xxxxxxxx" ||
		string(md.FileSHA256) != "sha" || string(md.FileEncSHA256) != "enc" || md.Tamanho != 12345 {
		t.Errorf("mídia: %+v", md)
	}
	if m["A3"].Texto != "olha a foto" {
		t.Errorf("legenda: %q", m["A3"].Texto)
	}
	txt := mensagens.Formatar(ana, mensagens.Formato{Agora: forkteste.Hora(12, 16, 9, 0)})
	for _, linha := range []string{"## Ana (individual)", "[15/12 18:00] Ana: Oi, tudo bem? Café amanhã?", "[15/12 18:05] Eu: Tudo! Bora"} {
		if !strings.Contains(txt, linha) {
			t.Errorf("formato sem %q:\n%s", linha, txt)
		}
	}

	// Grupo: cada remetente com o servidor certo.
	grupo, err := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: forkteste.Grupo})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(grupo); got != "G1,G2,G3,G4,G5,G6" {
		t.Fatalf("mensagens do grupo = %s", got)
	}
	g := porID(t, grupo)
	for id, rem := range map[string]string{
		"G1": pn(forkteste.Ana), "G2": pn(forkteste.Ana), "G3": lid(forkteste.CaioLID),
		"G4": lid(forkteste.DaviLID), "G5": pn(forkteste.Eva), "G6": pn(forkteste.Proprio),
	} {
		if g[id].Remetente != rem {
			t.Errorf("%s remetente = %q, quero %q", id, g[id].Remetente, rem)
		}
	}
	if g["G3"].RemetenteNome != "Caio" {
		t.Errorf("G3 nome = %q", g["G3"].RemetenteNome)
	}
	doc := g["G5"].Midia
	if doc == nil || doc.Tipo != "document" || doc.Arquivo != "Orçamento 2027.pdf" || doc.Mimetype != "application/pdf" ||
		doc.DirectPath != "/v/t62.7119-24/789_n.enc?ccb=11-4&oh=01_Zz&oe=1234&_nc_sid=5e03e0" {
		t.Errorf("documento: %+v", doc)
	}
	if !g["G5"].Em.Equal(forkteste.Hora(12, 16, 8, 4)) {
		t.Errorf("G5 em %v (fração de segundo)", g["G5"].Em)
	}

	biaMsgs, _ := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: lid(forkteste.BiaLID)})
	if len(biaMsgs) != 1 || biaMsgs[0].Remetente != lid(forkteste.BiaLID) {
		t.Errorf("Bia: %+v", biaMsgs)
	}

	// Busca FTS5 sem acento e caixa, em texto e nome de arquivo.
	for busca, id := range map[string]string{"cafe AMANHA": "A1", "orcamento 2027": "G5", "arquivada": "B1"} {
		achou, err := b.Buscar(ctx, busca, mensagens.FiltroMensagens{})
		if err != nil || len(achou) != 1 || achou[0].ID != id {
			t.Errorf("buscar %q = %s %v", busca, ids(achou), err)
		}
	}
	if achou, _ := b.Buscar(ctx, "image", mensagens.FiltroMensagens{}); len(achou) != 0 {
		t.Errorf("o nome inventado pelo fork entrou na busca: %s", ids(achou))
	}
	if st, _ := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: "status@broadcast", IncluirStatus: true}); len(st) != 1 {
		t.Errorf("status pedido: %s", ids(st))
	}

	// O token antigo continua aceito, preso à conta.
	ac, err := a.oauth.Verificar(ctx, forkteste.TokenAntigo)
	if err != nil || ac.Conta.Email != email || ac.ClienteID != forkteste.ClienteFork {
		t.Errorf("token antigo: %+v %v", ac, err)
	}

	// O dispositivo carrega do sessão.db pelo mesmo caminho do serviço (sem conectar).
	c, err := sessoes.FabricaWhatsmeow(a.log)(r.Conta.ID, a.contas.Pasta(r.Conta.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Fechar()
	if !c.Estado().Pareado || c.Agenda().Proprio() != forkteste.Dispositivo.ToNonAD() {
		t.Errorf("sessão: %+v %v", c.Estado(), c.Agenda().Proprio())
	}
	if tel, ok := c.Agenda().TelefoneDoLID(ctx, types.NewJID(forkteste.AnaLID, types.HiddenUserServer)); !ok || tel.User != forkteste.Ana {
		t.Errorf("mapa LID na sessão copiada: %v %v", tel, ok)
	}
	if st, err := os.Stat(filepath.Join(a.contas.Pasta(r.Conta.ID), sessoes.ArquivoSessao)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("permissão do sessão.db: %v %v", st.Mode(), err)
	}
}

func contar(t *testing.T, b *mensagens.Banco) (msgs, fts, chats int) {
	t.Helper()
	db := b.DB()
	for q, dst := range map[string]*int{
		`SELECT count(*) FROM messages`:     &msgs,
		`SELECT count(*) FROM messages_fts`: &fts,
		`SELECT count(*) FROM chats`:        &chats,
	} {
		if err := db.QueryRow(q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func TestSegundaExecucaoNaoDuplica(t *testing.T) {
	a := novoAmbiente(t)
	r1 := a.importar(t)
	b := a.banco(t, r1.Conta.ID)
	m1, f1, c1 := contar(t, b)

	r2 := a.importar(t)
	if r2.Conta.ID != r1.Conta.ID {
		t.Fatalf("outra conta: %s × %s", r2.Conta.ID, r1.Conta.ID)
	}
	if r2.Sessao != "já estava" || r2.MensagensNovas != 0 || r2.ChatsNovos != 0 {
		t.Errorf("segunda execução: sessão %q, novas %d, chats novos %d", r2.Sessao, r2.MensagensNovas, r2.ChatsNovos)
	}
	if m2, f2, c2 := contar(t, b); m2 != m1 || f2 != f1 || c2 != c1 {
		t.Errorf("contagens mudaram: %d/%d/%d → %d/%d/%d", m1, f1, c1, m2, f2, c2)
	}
	if _, err := a.oauth.Verificar(context.Background(), forkteste.TokenAntigo); err != nil {
		t.Errorf("token depois da segunda execução: %v", err)
	}
	if !r2.OAuth.JaImportado || r2.OAuth.Acessos != 0 || !strings.Contains(r2.String(), "oauth: já estava") {
		t.Errorf("oauth na segunda execução: %+v\n%s", r2.OAuth, r2.String())
	}

	// O que chegou ao fork depois entra numa nova rodada, sem mexer no resto.
	if err := forkteste.Gravar(a.fork.MessagesDB, forkteste.Msg{
		ID: "A4", Chat: pn(forkteste.Ana), Sender: forkteste.Ana, Content: "chegou depois", Em: forkteste.Hora(12, 16, 10, 0),
	}); err != nil {
		t.Fatal(err)
	}
	r3 := a.importar(t)
	if r3.MensagensNovas != 1 {
		t.Errorf("terceira execução: novas %d, quero 1", r3.MensagensNovas)
	}
	if m3, _, _ := contar(t, b); m3 != m1+1 {
		t.Errorf("mensagens = %d, quero %d", m3, m1+1)
	}
}

func TestNaoTrocaOutraSessao(t *testing.T) {
	a := novoAmbiente(t)
	conta, err := a.contas.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	destino := filepath.Join(a.contas.Pasta(conta.ID), sessoes.ArquivoSessao)
	outro := types.JID{User: "5527911112222", Device: 3, Server: types.DefaultUserServer}
	if err := forkteste.Sessao(destino, outro); err != nil {
		t.Fatal(err)
	}
	antes, _ := os.ReadFile(destino)

	_, err = importar.Importar(context.Background(), a.opcoes())
	if !errors.Is(err, importar.ErrOutraSessao) {
		t.Fatalf("erro = %v, quero ErrOutraSessao", err)
	}
	if depois, _ := os.ReadFile(destino); !bytes.Equal(antes, depois) {
		t.Error("a sessão da conta mudou")
	}
	if _, err := os.Stat(filepath.Join(a.contas.Pasta(conta.ID), mensagens.Arquivo)); err == nil {
		t.Error("importou mensagens apesar da recusa")
	}
}

func TestTrocaStoreVazioDoPainel(t *testing.T) {
	a := novoAmbiente(t)
	conta, err := a.contas.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	// Abrir o painel cria o cliente, que deixa um sessão.db sem dispositivo.
	c, err := sessoes.FabricaWhatsmeow(a.log)(conta.ID, a.contas.Pasta(conta.ID))
	if err != nil {
		t.Fatal(err)
	}
	c.Fechar()

	r := a.importar(t)
	if r.Sessao != "copiada" {
		t.Errorf("sessão = %q", r.Sessao)
	}
	c, err = sessoes.FabricaWhatsmeow(a.log)(conta.ID, a.contas.Pasta(conta.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Fechar()
	if !c.Estado().Pareado {
		t.Error("o dispositivo não carregou")
	}
}

func TestPartesOpcionais(t *testing.T) {
	a := novoAmbiente(t)
	o := a.opcoes()
	o.WhatsappDB, o.OAuthJSON = "", ""
	r, err := importar.Importar(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Sessao != "" || r.MensagensNovas != 13 { // sem o mapa LID, a A1 repetida no chat LID fica separada
		t.Errorf("só mensagens: %+v", r)
	}
	// Sem o store, a mensagem própria fica com o número que o fork guardou.
	b := a.banco(t, r.Conta.ID)
	m, err := b.Mensagem(context.Background(), pn(forkteste.Ana), "A2")
	if err != nil || m.Remetente != pn(forkteste.Proprio) {
		t.Errorf("A2 sem store: %q %v", m.Remetente, err)
	}
	if _, err := os.Stat(filepath.Join(a.contas.Pasta(r.Conta.ID), sessoes.ArquivoSessao)); err == nil {
		t.Error("criou sessão sem store de origem")
	}

	o = a.opcoes()
	o.OAuth = nil
	if _, err := importar.Importar(context.Background(), o); err == nil {
		t.Error("oauth.json sem serviço OAuth deveria falhar")
	}
	o = importar.Opcoes{Contas: a.contas, Email: email}
	if _, err := importar.Importar(context.Background(), o); err == nil {
		t.Error("sem origem deveria falhar")
	}
	o = a.opcoes()
	o.MessagesDB = filepath.Join(t.TempDir(), "nao-existe.db")
	if _, err := importar.Importar(context.Background(), o); err == nil {
		t.Error("origem inexistente deveria falhar")
	}
}

func TestEsquemaAntigoDoFork(t *testing.T) {
	// Instâncias que nunca rodaram as migrações do bridge não têm sender_name,
	// archived nem via_api.
	a := novoAmbiente(t)
	dir := t.TempDir()
	arq := filepath.Join(dir, "messages.db")
	db, err := openSQLite(arq)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP)`,
		`CREATE TABLE messages (id TEXT, chat_jid TEXT, sender TEXT, content TEXT, timestamp TIMESTAMP, is_from_me BOOLEAN,
			media_type TEXT, filename TEXT, url TEXT, media_key BLOB, file_sha256 BLOB, file_enc_sha256 BLOB, file_length INTEGER,
			PRIMARY KEY (id, chat_jid), FOREIGN KEY (chat_jid) REFERENCES chats(jid))`,
		`INSERT INTO chats VALUES ('5527900000001@s.whatsapp.net', 'Ana', '2025-03-01 10:00:00-03:00')`,
		`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES
			('V1', '5527900000001@s.whatsapp.net', '5527900000001', 'antiga', '2025-03-01 10:00:00-03:00', 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	r, err := importar.Importar(context.Background(), importar.Opcoes{Contas: a.contas, Email: email, MessagesDB: arq, Log: a.log})
	if err != nil {
		t.Fatal(err)
	}
	if r.MensagensNovas != 1 {
		t.Errorf("novas = %d", r.MensagensNovas)
	}
	m, err := a.banco(t, r.Conta.ID).Mensagem(context.Background(), "5527900000001@s.whatsapp.net", "V1")
	if err != nil || m.Texto != "antiga" || m.Em.Year() != 2025 {
		t.Errorf("V1: %+v %v", m, err)
	}
}

func TestOrdemDosChatsSegueOFork(t *testing.T) {
	a := novoAmbiente(t)
	r := a.importar(t)
	chats, err := a.banco(t, r.Conta.ID).ListarChats(context.Background(), mensagens.FiltroChats{IncluirStatus: true})
	if err != nil {
		t.Fatal(err)
	}
	var datas []int64
	for _, c := range chats {
		datas = append(datas, c.UltimaEm.Unix())
	}
	if !sort.SliceIsSorted(datas, func(i, j int) bool { return datas[i] > datas[j] }) || len(chats) != 4 {
		t.Errorf("chats fora de ordem ou faltando: %v", datas)
	}
}

func openSQLite(arquivo string) (*sql.DB, error) { return sql.Open("sqlite", "file:"+arquivo) }

// O ensaio no host copia os arquivos de um fork rodando: o -wal pode ter
// mensagens que ainda não foram para o banco.
func TestOrigemComWALPendente(t *testing.T) {
	a := novoAmbiente(t)
	db, err := sql.Open("sqlite", "file:"+a.fork.MessagesDB+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me)
		VALUES ('W1', ?, ?, 'só no wal', '2026-12-16 11:00:00-03:00', 0)`, pn(forkteste.Ana), forkteste.Ana); err != nil {
		t.Fatal(err)
	}
	copia := t.TempDir()
	for _, f := range []string{"messages.db", "messages.db-wal", "whatsapp.db", "oauth.json"} {
		b, err := os.ReadFile(filepath.Join(a.fork.Dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copia, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o := a.opcoes()
	o.MessagesDB = filepath.Join(copia, "messages.db")
	o.WhatsappDB = filepath.Join(copia, "whatsapp.db")
	antes := impressao(t, copia)
	r, err := importar.Importar(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.MensagensNovas != 13 {
		t.Errorf("novas = %d, quero 13 (12 + a do wal)", r.MensagensNovas)
	}
	if m, err := a.banco(t, r.Conta.ID).Mensagem(context.Background(), pn(forkteste.Ana), "W1"); err != nil || m.Texto != "só no wal" {
		t.Errorf("W1: %+v %v", m, err)
	}
	depois := impressao(t, copia)
	if len(antes) != len(depois) {
		t.Errorf("a cópia de origem ganhou arquivos: %d → %d", len(antes), len(depois))
	}
	for k, v := range antes {
		if depois[k] != v {
			t.Errorf("%s mudou", k)
		}
	}
	if sobras, _ := filepath.Glob(filepath.Join(a.contas.Pasta(r.Conta.ID), ".importando-*")); len(sobras) > 0 {
		t.Errorf("cópias de trabalho ficaram: %v", sobras)
	}
}
