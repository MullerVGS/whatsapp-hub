package oauth_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/conversao"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade/provedorteste"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/pacote"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// instalacao é o serviço sobre um DATA_DIR, ligado como no main.
type instalacao struct {
	*ambiente
	bancos  *mensagens.Bancos
	gerente *sessoes.Gerente
	espera  *pacote.Espera
	dir     string
}

func instalar(t *testing.T, dir string, p *provedorteste.Provedor) *instalacao {
	t.Helper()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &ambiente{contas: store, logs: &bytes.Buffer{}, falsos: sessoes.NovosFalsos()}
	log := slog.New(slog.NewTextHandler(a.logs, nil))
	a.srv = httptest.NewServer(nil)
	a.auth, err = oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: a.srv.URL, Log: log, Identidade: p.Cliente(t)})
	if err != nil {
		t.Fatal(err)
	}
	i := &instalacao{ambiente: a, bancos: mensagens.NovosBancos(store.Pasta), dir: dir}
	i.gerente = sessoes.NovoGerente(store, a.falsos.Fabrica(), log)
	i.gerente.BackoffMin, i.gerente.BackoffMax, i.gerente.VerificarACada = 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond
	i.espera, err = pacote.Esperando(dir, log, func(id string, f func() error) error {
		return i.gerente.Trocar(id, func() error { return i.bancos.Trocar(id, f) })
	})
	if err != nil {
		t.Fatal(err)
	}
	a.auth.Restauro = i.espera
	if err := i.gerente.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.srv.Config.Handler = servidor.Novo(servidor.Opcoes{Contas: store, Gerente: i.gerente, Mensagens: i.bancos, Log: log, OAuth: a.auth})
	a.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(i.desligar)
	return i
}

func (i *instalacao) desligar() {
	if i.srv == nil {
		return
	}
	i.srv.Close()
	i.gerente.Parar()
	i.bancos.Fechar()
	i.auth.Fechar()
	i.contas.Fechar()
	i.srv = nil
}

const chatDoBackup = "5527900000001@s.whatsapp.net"

// povoarConta põe uma sessão, uma conversa e, se pedido, cifra a conta.
func (i *instalacao) povoarConta(t *testing.T, email, texto string, privada []byte, cifrar bool) contas.Conta {
	t.Helper()
	c := i.conta(t, email)
	b, err := i.bancos.Da(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cifrar {
		pub, _ := cofre.Publica(privada)
		if err := b.Cifrar(t.Context(), c.ID, pub); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.GravarChat(t.Context(), chatDoBackup, "nomedocontato", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := b.GravarMensagem(t.Context(), mensagens.Mensagem{ID: "M1", ChatJID: chatDoBackup, Em: time.Now(), Texto: texto}); err != nil {
		t.Fatal(err)
	}
	return c
}

func sessaoDeVerdade(t *testing.T, pasta string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(pasta, sessoes.ArquivoSessao))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS chaves (v TEXT); INSERT INTO chaves VALUES ('segredodasessao')`); err != nil {
		t.Fatal(err)
	}
}

func (i *instalacao) empacotar(t *testing.T, so bool) (string, backup.Relatorio) {
	t.Helper()
	d := t.TempDir()
	rel, err := backup.Novo(backup.Opcoes{DataDir: i.dir, Destino: filepath.Join(d, "abertos"), Pacotes: filepath.Join(d, "pacotes"), SoPacotes: so}).Rodar(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return d, rel
}

func TestBackupFechadoVaiEVolta(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"1": ana, "2": bruno})
	velho := instalar(t, t.TempDir(), p)
	cAna, cBruno := velho.clienteClaude(t), velho.clienteClaude(t)
	acAna, rfAna := velho.conectar(t, p, cAna, ana, "1")
	acBruno, _ := velho.conectar(t, p, cBruno, bruno, "2")
	kAna, kBruno := velho.privada(t, acAna), velho.privada(t, acBruno)
	contaAna := velho.povoarConta(t, ana, "textodaana", kAna, true)
	contaBruno := velho.povoarConta(t, bruno, "textodobruno", kBruno, false)
	semChave := velho.conta(t, "semchave@exemplo.com")
	// Na transição a privada fica aberta no hub.db.
	velho.banco(t, func(db *sql.DB) {
		if _, err := db.Exec(`UPDATE contas_chaves SET privada = ? WHERE conta_id = ?`, kBruno, contaBruno.ID); err != nil {
			t.Fatal(err)
		}
	})
	velho.gerente.Parar()
	for _, c := range []contas.Conta{contaAna, contaBruno} {
		os.Remove(filepath.Join(velho.contas.Pasta(c.ID), sessoes.ArquivoSessao))
		sessaoDeVerdade(t, velho.contas.Pasta(c.ID))
	}
	if b, _ := velho.bancos.Da(semChave.ID); b == nil {
		t.Fatal("sem banco")
	}
	d, rel := velho.empacotar(t, false)
	if rel.Pacotes.Contas != 2 || len(rel.Pacotes.SemChave) != 1 || rel.Pacotes.SemChave[0] != semChave.ID {
		t.Fatalf("pacotes: %+v", rel.Pacotes)
	}
	pronto := filepath.Join(d, "pacotes", pacote.Pronto)

	// Nada legível, nenhuma chave, e o hub.db vai sem a privada.
	aberta := false
	l, _ := os.ReadDir(pronto)
	if len(l) != 3 {
		t.Fatalf("pasta pronta: %v", l)
	}
	for _, x := range l {
		b, err := os.ReadFile(filepath.Join(pronto, x.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"textodaana", "textodobruno", "nomedocontato", "segredodasessao", string(kAna), string(kBruno), acAna, rfAna} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s leva algo legível (%d bytes)", x.Name(), len(s))
			}
		}
		aberta = aberta || x.Name() == pacote.ArquivoHub && bytes.Contains(b, []byte(ana))
	}
	if !aberta {
		t.Error("o hub.db devia levar os e-mails: o teste não está lendo o que pensa")
	}
	// Só a chave da conta abre.
	arq := filepath.Join(pronto, contaAna.ID+pacote.Extensao)
	if err := pacote.Abrir(t.Context(), arq, contaAna.ID, kBruno, t.TempDir()); err == nil {
		t.Fatal("abriu com a chave de outra conta")
	}
	velho.desligar()

	// Servidor novo, vazio.
	dir := t.TempDir()
	if n, err := pacote.Preparar(pronto, dir, "", time.Now()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := pacote.Preparar(pronto, dir, "", time.Now()); err == nil {
		t.Fatal("restaurou por cima de dados")
	}
	novo := instalar(t, dir, p)
	ler := func(c contas.Conta, k []byte) string {
		b, err := novo.bancos.Da(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		m, err := b.ComChave(k).Mensagem(t.Context(), chatDoBackup, "M1")
		if err != nil {
			return err.Error()
		}
		return m.Texto
	}
	if s := ler(contaAna, kAna); s == "textodaana" {
		t.Fatal("a conta voltou sem ninguém abrir")
	}
	// Ana: o agente dela renova o acesso e chama, como todo dia.
	ac, _ := novo.par(t, novo.renovar(t, cAna, rfAna))
	if !bytes.Equal(novo.privada(t, ac), kAna) {
		t.Fatal("chave diferente")
	}
	if s := ler(contaAna, kAna); s != "textodaana" {
		t.Fatalf("Ana depois da chamada: %q", s)
	}
	if novo.espera.Falta(contaAna.ID) || !novo.espera.Falta(contaBruno.ID) {
		t.Fatal("só Ana devia ter voltado")
	}
	for fim := time.Now().Add(3 * time.Second); !novo.gerente.Situacao(contaAna.ID).Conectado; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(fim) {
			t.Fatalf("a sessão de Ana não subiu:\n%s", novo.logs)
		}
	}
	// Bruno perdeu o conector: entra pelo provedor, sem parear de novo.
	r := novo.aprovar(t, novo.consentimentoSemParear(t, novo.clienteClaude(t), bruno), bruno)
	ck := ""
	for _, x := range r.resp.Cookies() {
		if x.Name == "entrada" {
			ck = x.Value
		}
	}
	if s := ler(contaBruno, kBruno); s == "textodobruno" {
		t.Fatal("a conta de Bruno voltou antes de ele entrar")
	}
	if r = novo.voltar(t, p.Entrar(t, r.h.Get("Location"), "2"), bruno, ck); r.status != http.StatusFound {
		t.Fatalf("login de Bruno: %d %s", r.status, r.corpo)
	}
	if s := ler(contaBruno, kBruno); s != "textodobruno" {
		t.Fatalf("Bruno depois do login: %q", s)
	}
	if n := novo.espera.Contas(); n != 0 {
		t.Fatalf("%d contas ainda à espera", n)
	}
	if l, _ := filepath.Glob(filepath.Join(dir, "restaurar", "*")); len(l) != 0 {
		t.Fatalf("pacotes ficaram: %v", l)
	}
}

func (a *ambiente) consentimentoSemParear(t *testing.T, c cliente, email string) consentimento {
	t.Helper()
	r := a.get(t, "/authorize?response_type=code&client_id="+c.id+"&redirect_uri="+callbackClaude+"&code_challenge="+desafio(verificadorPadrao)+
		"&code_challenge_method=S256&scope=mcp&state=s", "Remote-Email", email)
	r = a.get(t, strings.TrimPrefix(r.h.Get("Location"), a.srv.URL), "Remote-Email", email)
	txn, csrf := reTxn.FindStringSubmatch(r.corpo), reCSRF.FindStringSubmatch(r.corpo)
	if txn == nil || csrf == nil {
		t.Fatalf("a página pediu para parear em vez de autorizar: %s", r.corpo)
	}
	return consentimento{txn[1], csrf[1], csrf[1]}
}

func TestRestaurarUmaContaGuardaOQueHavia(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"1": ana, "2": bruno})
	i := instalar(t, t.TempDir(), p)
	cAna := i.clienteClaude(t)
	ac, _ := i.conectar(t, p, cAna, ana, "1")
	k := i.privada(t, ac)
	c := i.povoarConta(t, ana, "antes", k, true)
	i.gerente.Parar()
	os.Remove(filepath.Join(i.contas.Pasta(c.ID), sessoes.ArquivoSessao))
	d, _ := i.empacotar(t, true)
	if l, _ := os.ReadDir(filepath.Join(d, "abertos")); len(l) != 1 { // só a trava
		t.Fatalf("com só pacotes, sobrou cópia aberta: %v", l)
	}
	b, _ := i.bancos.Da(c.ID)
	if err := b.AtualizarTexto(t.Context(), chatDoBackup, "M1", "estragada"); err != nil {
		t.Fatal(err)
	}
	dir := i.dir
	i.desligar()
	if _, err := pacote.Preparar(filepath.Join(d, "pacotes", pacote.Pronto), dir, "../x", time.Now()); err == nil {
		t.Fatal("aceitou um ID que sai da pasta")
	}
	if n, err := pacote.Preparar(filepath.Join(d, "pacotes", pacote.Pronto), dir, c.ID, time.Now()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	i = instalar(t, dir, p)
	if _, err := i.auth.Verificar(t.Context(), ac); err != nil {
		t.Fatal(err)
	}
	b, _ = i.bancos.Da(c.ID)
	if m, err := b.ComChave(k).Mensagem(t.Context(), chatDoBackup, "M1"); err != nil || m.Texto != "antes" {
		t.Fatalf("%+v %v", m, err)
	}
	if l, _ := filepath.Glob(filepath.Join(i.contas.Pasta(c.ID), "antes-da-restauracao-*", mensagens.Arquivo)); len(l) == 0 {
		t.Fatal("o que havia não foi guardado")
	}
}

// Conta que pareia com CIFRAR_CONTAS_NOVAS já recebe o histórico cifrado; a que
// já tinha conversas não muda.
func TestContaNovaNasceCifrada(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"1": ana})
	i := instalar(t, t.TempDir(), p)
	conv := &conversao.Servico{Contas: i.contas, Bancos: i.bancos, Gerente: i.gerente, OAuth: i.auth, Log: slog.New(slog.DiscardHandler)}
	i.bancos.ChaveNova = func(id string) ([]byte, error) { pub, _, err := i.auth.ChaveDaConta(t.Context(), id); return pub, err }
	i.srv.Config.Handler = servidor.Novo(servidor.Opcoes{Contas: i.contas, Gerente: i.gerente, Mensagens: i.bancos,
		Log: slog.New(slog.DiscardHandler), OAuth: i.auth, AntesDeParear: conv.NascerCifrada})
	parear := func(email string) *mensagens.Banco {
		t.Helper()
		req, _ := http.NewRequest("POST", i.srv.URL+"/parear", strings.NewReader("telefone=5527900000000"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Remote-Email", email)
		resp, err := i.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			t.Fatalf("/parear = %d", resp.StatusCode)
		}
		b, err := i.bancos.Da(i.conta(t, email).ID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// O painel abre o banco antes de a conta ter chave.
	if b, err := i.bancos.Da(i.conta(t, ana).ID); err != nil || b.Cifrado() {
		t.Fatal("a conta nova já estava cifrada", err)
	}
	if b := parear(ana); !b.Cifrado() {
		t.Error("a conta nova pareou aberta")
	}
	i.povoarConta(t, bruno, "texto", nil, false)
	if b := parear(bruno); b.Cifrado() {
		t.Error("a conta com conversas mudou sozinha")
	}
	// Quem o provedor não conhece pareia do mesmo jeito.
	if b := parear("semchave@exemplo.com"); b.Cifrado() {
		t.Error("cifrou sem chave")
	}
}
