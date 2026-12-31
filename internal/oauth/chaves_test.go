package oauth_test

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade/provedorteste"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
)

const (
	ana   = "ana@exemplo.com"
	bruno = "bruno@exemplo.com"
)

var verificadorPadrao = strings.Repeat("v", 43)

func comProvedor(t *testing.T) (*ambiente, *provedorteste.Provedor) {
	t.Helper()
	p := provedorteste.Subir(t, map[string]string{"1": ana, "2": bruno})
	return subirCom(t, p.Cliente(t)), p
}

func (a *ambiente) conta(t *testing.T, email string) contas.Conta {
	t.Helper()
	c, err := a.contas.ObterOuCriar(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// irAoProvedor autoriza no hub e devolve o endereço do provedor e o cookie.
func (a *ambiente) irAoProvedor(t *testing.T, c cliente, email string) (destino, cookie string) {
	t.Helper()
	r := a.aprovar(t, a.abrirConsentimento(t, c, email, verificadorPadrao), email)
	if r.status != http.StatusFound {
		t.Fatalf("POST /login = %d %s", r.status, r.corpo)
	}
	for _, x := range r.resp.Cookies() {
		if x.Name == "entrada" && x.HttpOnly && x.Secure && x.SameSite == http.SameSiteLaxMode && x.Path == "/login" {
			cookie = x.Value
		}
	}
	if cookie == "" {
		t.Fatalf("sem o cookie da entrada: %v", r.resp.Cookies())
	}
	return r.h.Get("Location"), cookie
}

func (a *ambiente) voltar(t *testing.T, volta *url.URL, email, cookie string) resposta {
	t.Helper()
	return a.get(t, volta.RequestURI(), "Remote-Email", email, "Cookie", "entrada="+cookie)
}

// conectar é a reconexão inteira: Autorizar no hub, login no provedor, volta.
func (a *ambiente) conectar(t *testing.T, p *provedorteste.Provedor, c cliente, email, sub string) (acesso, refresh string) {
	t.Helper()
	destino, ck := a.irAoProvedor(t, c, email)
	r := a.voltar(t, p.Entrar(t, destino, sub), email, ck)
	loc, _ := url.Parse(r.h.Get("Location"))
	if r.status != http.StatusFound || !strings.HasPrefix(loc.String(), callbackClaude+"?") || loc.Query().Get("state") != "estado-123" {
		t.Fatalf("volta do provedor = %d %q %s", r.status, loc, r.corpo)
	}
	r = a.trocar(t, c, loc.Query().Get("code"), verificadorPadrao)
	if r.status != http.StatusOK {
		t.Fatalf("/token = %d %s", r.status, r.corpo)
	}
	m := r.json(t)
	return m["access_token"].(string), m["refresh_token"].(string)
}

func (a *ambiente) renovar(t *testing.T, c cliente, refresh string) resposta {
	t.Helper()
	return a.form(t, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {c.id}})
}

func (a *ambiente) par(t *testing.T, r resposta) (acesso, refresh string) {
	t.Helper()
	if r.status != http.StatusOK {
		t.Fatalf("/token = %d %s", r.status, r.corpo)
	}
	m := r.json(t)
	return m["access_token"].(string), m["refresh_token"].(string)
}

// privada devolve a chave que o token abre, já conferida com a da conta.
func (a *ambiente) privada(t *testing.T, token string) []byte {
	t.Helper()
	ac, err := a.auth.Verificar(t.Context(), token)
	if err != nil {
		t.Fatalf("o token não vale: %v", err)
	}
	if len(ac.Privada) == 0 {
		t.Fatal("o token não abriu a chave da conta")
	}
	pub, err := cofre.Publica(ac.Privada)
	if err != nil {
		t.Fatal(err)
	}
	var guardada []byte
	a.banco(t, func(db *sql.DB) {
		if err := db.QueryRow(`SELECT publica FROM contas_chaves WHERE conta_id = ?`, ac.Conta.ID).Scan(&guardada); err != nil {
			t.Fatal(err)
		}
	})
	if !bytes.Equal(pub, guardada) {
		t.Fatal("a chave aberta não é a da conta")
	}
	return ac.Privada
}

func (a *ambiente) banco(t *testing.T, f func(*sql.DB)) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(a.contas.Dir(), "hub.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f(db)
}

func (a *ambiente) abertaNoDisco(t *testing.T, contaID string) (aberta bool) {
	t.Helper()
	a.banco(t, func(db *sql.DB) {
		if err := db.QueryRow(`SELECT privada IS NOT NULL FROM contas_chaves WHERE conta_id = ?`, contaID).Scan(&aberta); err != nil {
			t.Fatal(err)
		}
	})
	return
}

func TestReconectarReabreAMesmaChave(t *testing.T) {
	a, p := comProvedor(t)
	acesso, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	k := a.privada(t, acesso)
	if a.abertaNoDisco(t, a.conta(t, ana).ID) {
		t.Fatal("conta nova ficou com a privada aberta no disco")
	}
	outro, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	if !bytes.Equal(a.privada(t, outro), k) {
		t.Fatal("reconectar abriu outra chave")
	}
}

func TestContaDeQuemNaoReconectouFicaRecuperavel(t *testing.T) {
	a, p := comProvedor(t)
	c := a.conta(t, ana)
	a.auth.GarantirChaves(t.Context())
	a.auth.GarantirChaves(t.Context())
	var selo []byte
	var n int
	a.banco(t, func(db *sql.DB) {
		if err := db.QueryRow(`SELECT COUNT(*), selo FROM contas_chaves WHERE conta_id = ? AND pessoa = '1'`, c.ID).Scan(&n, &selo); err != nil || n != 1 {
			t.Fatalf("chave da conta: %d %v", n, err)
		}
	})
	daPessoa, err := cofre.AbrirSelo(provedorteste.Privada("1"), c.ID, selo)
	if err != nil {
		t.Fatal("a pessoa não abre a conta dela")
	}
	acesso, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	if !bytes.Equal(a.privada(t, acesso), daPessoa) {
		t.Fatal("o login trocou a chave da conta")
	}
}

func TestApelidoLevaAChaveDaContaDeDestino(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"1": "ana@empresa.exemplo"})
	a := subirCom(t, p.Cliente(t))
	propria := a.conta(t, "ana@empresa.exemplo")
	destino := a.conta(t, ana)
	if _, err := a.contas.UsarApelidos(t.Context(), map[string]string{"ana@empresa.exemplo": ana}); err != nil {
		t.Fatal(err)
	}
	a.auth.GarantirChaves(t.Context())
	a.banco(t, func(db *sql.DB) {
		var dona string
		if err := db.QueryRow(`SELECT group_concat(conta_id) FROM contas_chaves`).Scan(&dona); err != nil || dona != destino.ID {
			t.Fatalf("chave em %q, quero só em %s (a inalcançável é %s): %v", dona, destino.ID, propria.ID, err)
		}
	})
	acesso, _ := a.conectar(t, p, a.clienteClaude(t), "ana@empresa.exemplo", "1")
	if ac, err := a.auth.Verificar(t.Context(), acesso); err != nil || ac.Conta.ID != destino.ID || ac.Privada == nil {
		t.Fatalf("%+v %v", ac.Conta, err)
	}
}

func TestDoisConectoresRenovamERevogamSemPerderAChave(t *testing.T) {
	a, p := comProvedor(t)
	c1, c2 := a.clienteClaude(t), a.clienteClaude(t)
	ac1, rf1 := a.conectar(t, p, c1, ana, "1")
	_, rf2 := a.conectar(t, p, c2, ana, "1")
	k := a.privada(t, ac1)
	for range 5 {
		var ac string
		ac, rf1 = a.par(t, a.renovar(t, c1, rf1))
		if !bytes.Equal(a.privada(t, ac), k) {
			t.Fatal("renovar trocou a chave")
		}
	}
	if ok, err := a.auth.RevogarConector(t.Context(), a.conta(t, ana).ID, c1.id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if r := a.renovar(t, c1, rf1); r.status != http.StatusBadRequest {
		t.Fatalf("revogado renovou: %d", r.status)
	}
	ac, _ := a.par(t, a.renovar(t, c2, rf2))
	if !bytes.Equal(a.privada(t, ac), k) {
		t.Fatal("o outro conector perdeu a chave")
	}
	if ok, err := a.auth.RevogarConector(t.Context(), a.conta(t, ana).ID, c2.id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ac, _ = a.conectar(t, p, a.clienteClaude(t), ana, "1")
	if !bytes.Equal(a.privada(t, ac), k) {
		t.Fatal("sem nenhum conector, a pessoa não recuperou a chave")
	}
}

func TestRespostaDaRenovacaoPerdida(t *testing.T) {
	a, p := comProvedor(t)
	c := a.clienteClaude(t)
	_, refresh := a.conectar(t, p, c, ana, "1")

	a.par(t, a.renovar(t, c, refresh)) // o cliente nunca viu esta resposta
	acesso, novo := a.par(t, a.renovar(t, c, refresh))
	a.privada(t, acesso) // primeiro uso do par novo aposenta o antigo
	if r := a.renovar(t, c, refresh); r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_grant" {
		t.Fatalf("o refresh antigo valeu depois do uso do novo: %d %s", r.status, r.corpo)
	}

	// Renovar com o novo também conta como uso.
	_, novo2 := a.par(t, a.renovar(t, c, novo))
	a.par(t, a.renovar(t, c, novo2))
	if r := a.renovar(t, c, novo); r.status != http.StatusBadRequest {
		t.Fatalf("refresh aposentado valeu: %d", r.status)
	}
}

func TestToleranciaDoRefreshAntigoAcaba(t *testing.T) {
	a, p := comProvedor(t)
	c := a.clienteClaude(t)
	_, refresh := a.conectar(t, p, c, ana, "1")
	a.par(t, a.renovar(t, c, refresh))
	a.banco(t, func(db *sql.DB) {
		var falta int
		if err := db.QueryRow(`SELECT expira_em - unixepoch() FROM oauth_tokens WHERE hash = ?`, oauth.Hash(refresh)).Scan(&falta); err != nil || falta > 600 {
			t.Fatalf("o refresh antigo ainda vale %d s: %v", falta, err)
		}
		if _, err := db.Exec(`UPDATE oauth_tokens SET expira_em = unixepoch() - 1 WHERE hash = ?`, oauth.Hash(refresh)); err != nil {
			t.Fatal(err)
		}
	})
	if r := a.renovar(t, c, refresh); r.status != http.StatusBadRequest {
		t.Fatalf("refresh vencido valeu: %d", r.status)
	}
}

func TestRevogarONovoDerrubaOAntigo(t *testing.T) {
	a, p := comProvedor(t)
	c := a.clienteClaude(t)
	_, refresh := a.conectar(t, p, c, ana, "1")
	_, novo := a.par(t, a.renovar(t, c, refresh))
	a.form(t, "/revoke", url.Values{"token": {novo}, "client_id": {c.id}})
	for _, r := range []string{novo, refresh} {
		if x := a.renovar(t, c, r); x.status != http.StatusBadRequest {
			t.Fatalf("refresh revogado renovou: %d", x.status)
		}
	}
}

// legado monta uma conta com conectores de antes da chave e reabre o serviço
// com o provedor, como na atualização.
func legado(t *testing.T, conectores int) (*ambiente, *provedorteste.Provedor, []cliente, [][2]string) {
	t.Helper()
	velho := subir(t)
	var cs []cliente
	var tks [][2]string
	for range conectores {
		c := velho.clienteClaude(t)
		ac, rf := velho.tokens(t, c, ana)
		cs, tks = append(cs, c), append(tks, [2]string{ac, rf})
	}
	p := provedorteste.Subir(t, map[string]string{"1": ana})
	velho.auth.Fechar()
	auth, err := oauth.Novo(oauth.Opcoes{DataDir: velho.contas.Dir(), Contas: velho.contas, URLPublica: velho.srv.URL, Identidade: p.Cliente(t),
		Log: slog.New(slog.NewTextHandler(velho.logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { auth.Fechar() })
	mux := http.NewServeMux()
	auth.Registrar(mux)
	velho.srv.Config.Handler = mux
	velho.auth = auth
	return velho, p, cs, tks
}

func TestTransicaoNaoDerrubaQuemJaEstavaConectado(t *testing.T) {
	a, _, cs, tks := legado(t, 2)
	conta := a.conta(t, ana)
	if ac, err := a.auth.Verificar(t.Context(), tks[0][0]); err != nil || ac.Privada != nil {
		t.Fatalf("antes da chave: %v", err)
	}
	a.auth.GarantirChaves(t.Context())
	k := a.privada(t, tks[0][0])
	if !a.abertaNoDisco(t, conta.ID) {
		t.Fatal("na transição a privada precisa ficar até cada conector renovar")
	}
	acesso, refresh := a.par(t, a.renovar(t, cs[0], tks[0][1]))

	cortados, err := a.auth.EncerrarTransicao(t.Context(), conta.ID)
	if err != nil || len(cortados) != 1 || cortados[0] != cs[1].id {
		t.Fatalf("cortados: %v %v", cortados, err)
	}
	if a.abertaNoDisco(t, conta.ID) || !bytes.Equal(a.privada(t, acesso), k) {
		t.Fatal("quem renovou perdeu a chave, ou ela continuou aberta")
	}
	a.par(t, a.renovar(t, cs[0], refresh))
	if _, err := a.auth.Verificar(t.Context(), tks[1][0]); !errors.Is(err, oauth.ErrTokenInvalido) {
		t.Fatalf("token sem chave: %v", err)
	}
	if r := a.renovar(t, cs[1], tks[1][1]); r.status != http.StatusBadRequest || r.json(t)["error"] != "invalid_grant" {
		t.Fatalf("conector sem chave não foi mandado reconectar: %d %s", r.status, r.corpo)
	}
}

func TestHubDBInteiroNaoAbreNada(t *testing.T) {
	a, _, cs, tks := legado(t, 1)
	conta := a.conta(t, ana)
	a.auth.GarantirChaves(t.Context())
	acesso, refresh := a.par(t, a.renovar(t, cs[0], tks[0][1]))
	k := a.privada(t, acesso)
	noDisco := func() bool {
		for _, n := range []string{"hub.db", "hub.db-wal"} {
			if b, _ := os.ReadFile(filepath.Join(a.contas.Dir(), n)); bytes.Contains(b, k) {
				return true
			}
		}
		return false
	}
	if !noDisco() {
		t.Fatal("o teste não enxerga a privada que está aberta na transição")
	}
	if _, err := a.auth.EncerrarTransicao(t.Context(), conta.ID); err != nil {
		t.Fatal(err)
	}
	if noDisco() {
		t.Fatal("a privada continua nos arquivos depois da transição")
	}
	for _, n := range []string{"hub.db", "hub.db-wal"} {
		b, _ := os.ReadFile(filepath.Join(a.contas.Dir(), n))
		for _, tok := range []string{acesso, refresh, hex.EncodeToString(k), base64.StdEncoding.EncodeToString(k)} {
			if bytes.Contains(b, []byte(tok)) {
				t.Fatal("token ou chave em claro no hub.db")
			}
		}
	}
	// Tudo que o banco tem, usado como chave de tudo que está trancado.
	var candidatos []string
	var caixas, selos [][]byte
	a.banco(t, func(db *sql.DB) {
		rows, err := db.Query(`SELECT hash, caixa FROM oauth_tokens`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var h string
			var cx []byte
			if err := rows.Scan(&h, &cx); err != nil {
				t.Fatal(err)
			}
			cru, _ := hex.DecodeString(h)
			candidatos, caixas = append(candidatos, h, string(cru), string(cx)), append(caixas, cx)
		}
		rows.Close()
		var pub, selo []byte
		var pessoa string
		if err := db.QueryRow(`SELECT publica, pessoa, selo FROM contas_chaves`).Scan(&pub, &pessoa, &selo); err != nil {
			t.Fatal(err)
		}
		candidatos, selos = append(candidatos, string(pub), pessoa, string(selo), string(selo[:32]), conta.ID, conta.Email), append(selos, selo)
	})
	if len(caixas) < 2 {
		t.Fatalf("só %d caixas", len(caixas))
	}
	for _, c := range candidatos {
		for _, cx := range caixas {
			if _, err := cofre.Destrancar(c, conta.ID, cx); err == nil {
				t.Fatal("algo do hub.db abre a caixa de um token")
			}
		}
		for _, s := range selos {
			if _, err := cofre.AbrirSelo([]byte(c), conta.ID, s); err == nil {
				t.Fatal("algo do hub.db abre o selo")
			}
		}
	}
}

func TestOutraPessoaNaoAbreAConta(t *testing.T) {
	for nome, preparar := range map[string]func(*testing.T, *ambiente){
		"conta com chave": func(t *testing.T, a *ambiente) { a.auth.GarantirChaves(t.Context()) },
		"conta sem chave": func(*testing.T, *ambiente) {},
	} {
		t.Run(nome, func(t *testing.T) {
			a, p := comProvedor(t)
			a.conta(t, ana)
			preparar(t, a)
			// O SSO (ou quem forjou o cabeçalho) diz Ana; quem entra no provedor é Bruno.
			destino, ck := a.irAoProvedor(t, a.clienteClaude(t), ana)
			r := a.voltar(t, p.Entrar(t, destino, "2"), ana, ck)
			if r.status != http.StatusForbidden || r.h.Get("Location") != "" {
				t.Fatalf("%d %q", r.status, r.h.Get("Location"))
			}
			if l, _ := a.contas.Listar(t.Context()); len(l) != 1 {
				t.Fatalf("a tentativa criou conta: %d", len(l))
			}
			acesso, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
			a.privada(t, acesso)
		})
	}
}

func TestVoltaDoProvedorSoValeParaQuemSaiu(t *testing.T) {
	a, p := comProvedor(t)
	destino, ck := a.irAoProvedor(t, a.clienteClaude(t), ana)
	volta := p.Entrar(t, destino, "1")
	for nome, r := range map[string]resposta{
		"sem SSO":         a.get(t, volta.RequestURI(), "Cookie", "entrada="+ck),
		"outro e-mail":    a.voltar(t, volta, bruno, ck),
		"sem o cookie":    a.get(t, volta.RequestURI(), "Remote-Email", ana),
		"cookie de outro": a.voltar(t, volta, ana, "x"),
	} {
		if r.status < 400 || r.h.Get("Location") != "" {
			t.Errorf("%s: %d %q", nome, r.status, r.h.Get("Location"))
		}
	}
	if r := a.voltar(t, volta, ana, ck); r.status != http.StatusFound {
		t.Fatalf("a volta certa falhou: %d %s", r.status, r.corpo)
	}
	if r := a.voltar(t, volta, ana, ck); r.status != http.StatusBadRequest {
		t.Fatalf("a volta valeu duas vezes: %d", r.status)
	}
}

func TestRecusarNoProvedorVoltaAoAplicativo(t *testing.T) {
	a, _ := comProvedor(t)
	destino, ck := a.irAoProvedor(t, a.clienteClaude(t), ana)
	u, _ := url.Parse(destino)
	volta, _ := url.Parse(u.Query().Get("redirect_uri") + "?error=access_denied&state=" + u.Query().Get("state"))
	r := a.voltar(t, volta, ana, ck)
	loc, _ := url.Parse(r.h.Get("Location"))
	if r.status != http.StatusFound || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "estado-123" || loc.Query().Has("code") {
		t.Fatalf("%d %s", r.status, loc)
	}
}

func TestTrocarOEmailNaoTiraOAcesso(t *testing.T) {
	a, p := comProvedor(t)
	acesso, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	k, conta := a.privada(t, acesso), a.conta(t, ana)
	p.Mudar(func() { p.Pessoas["1"] = "ana.nova@exemplo.com" })
	acesso, _ = a.conectar(t, p, a.clienteClaude(t), "ana.nova@exemplo.com", "1")
	if !bytes.Equal(a.privada(t, acesso), k) || a.conta(t, "ana.nova@exemplo.com").ID != conta.ID {
		t.Fatal("o e-mail novo não chegou à conta de sempre")
	}
	if l, _ := a.contas.Listar(t.Context()); len(l) != 1 {
		t.Fatalf("o e-mail novo criou conta: %d", len(l))
	}
	n := p.Consultas
	a.conta(t, "ana.nova@exemplo.com")
	if p.Consultas != n {
		t.Fatal("o hub consulta o provedor a cada acesso")
	}
}

func TestProvedorForaNaoDerrubaQuemEstaConectado(t *testing.T) {
	a, p := comProvedor(t)
	c := a.clienteClaude(t)
	_, refresh := a.conectar(t, p, c, ana, "1")
	p.Mudar(func() { p.Fora = true })
	acesso, _ := a.par(t, a.renovar(t, c, refresh))
	a.privada(t, acesso)
}

func TestProvedorForaNaoGastaOPedido(t *testing.T) {
	a, p, _, _ := legado(t, 1) // reaberto: ainda não falou com o provedor
	cons := a.abrirConsentimento(t, a.clienteClaude(t), ana, verificadorPadrao)
	p.Mudar(func() { p.Fora = true })
	if r := a.aprovar(t, cons, ana); r.status != http.StatusServiceUnavailable || !strings.Contains(r.corpo, "Login indisponível") {
		t.Fatalf("provedor fora: %d %s", r.status, r.corpo)
	}
	p.Mudar(func() { p.Fora = false })
	if r := a.aprovar(t, cons, ana); r.status != http.StatusFound {
		t.Fatalf("o pedido não sobreviveu à queda: %d", r.status)
	}
}

func TestCaixaDeUmaContaNaoServeNaOutra(t *testing.T) {
	a, p := comProvedor(t)
	acA, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	acB, _ := a.conectar(t, p, a.clienteClaude(t), bruno, "2")
	if bytes.Equal(a.privada(t, acA), a.privada(t, acB)) {
		t.Fatal("duas contas com a mesma chave")
	}
	// Quem mexe no hub.db passa o token de Bruno para a conta de Ana.
	a.banco(t, func(db *sql.DB) {
		if _, err := db.Exec(`UPDATE oauth_tokens SET conta_id = ? WHERE hash = ?`, a.conta(t, ana).ID, oauth.Hash(acB)); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := a.auth.Verificar(t.Context(), acB); !errors.Is(err, oauth.ErrTokenInvalido) {
		t.Fatalf("token de uma conta abriu a outra: %v", err)
	}
}

func TestChaveETokensForaDoLog(t *testing.T) {
	a, p := comProvedor(t)
	c := a.clienteClaude(t)
	acesso, refresh := a.conectar(t, p, c, ana, "1")
	k := a.privada(t, acesso)
	ac2, rf2 := a.par(t, a.renovar(t, c, refresh))
	destino, ck := a.irAoProvedor(t, a.clienteClaude(t), ana)
	a.voltar(t, p.Entrar(t, destino, "2"), ana, ck)
	pessoa := provedorteste.Privada("1")
	log := a.logs.String()
	for _, s := range []string{acesso, refresh, ac2, rf2, string(k), hex.EncodeToString(k), base64.RawURLEncoding.EncodeToString(k),
		string(pessoa), hex.EncodeToString(pessoa), base64.RawURLEncoding.EncodeToString(pessoa), provedorteste.Segredo} {
		if strings.Contains(log, s) {
			t.Fatal("o log leva token, chave ou segredo")
		}
	}
	if !strings.Contains(log, "chave da conta criada") {
		t.Fatal("log vazio: o teste não olhou o lugar certo")
	}
}

func TestApagarContaApagaAChave(t *testing.T) {
	a, p := comProvedor(t)
	acesso, _ := a.conectar(t, p, a.clienteClaude(t), ana, "1")
	k, c := a.privada(t, acesso), a.conta(t, ana)
	if err := a.auth.ApagarConta(t.Context(), c.ID, c.Email); err != nil {
		t.Fatal(err)
	}
	if err := a.contas.Apagar(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	acesso, _ = a.conectar(t, p, a.clienteClaude(t), ana, "1")
	if bytes.Equal(a.privada(t, acesso), k) {
		t.Fatal("a conta recomeçada herdou a chave da apagada")
	}
}

// Banco da versão anterior, sem as colunas nem a tabela da chave.
func TestAtualizaBancoDeAntesDaChave(t *testing.T) {
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Fechar()
	c, err := store.ObterOuCriar(t.Context(), ana)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE oauth_tokens (hash TEXT PRIMARY KEY, tipo TEXT NOT NULL CHECK (tipo IN ('access', 'refresh')),
		conta_id TEXT NOT NULL REFERENCES contas(id) ON DELETE CASCADE, client_id TEXT NOT NULL, escopos TEXT NOT NULL, resource TEXT, expira_em INTEGER NOT NULL);
		INSERT INTO oauth_tokens VALUES (?, 'access', ?, 'cliente', 'mcp', NULL, unixepoch() + 600)`, oauth.Hash("token-antigo"), c.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	p := provedorteste.Subir(t, map[string]string{"1": ana})
	for range 2 { // abrir de novo não migra duas vezes
		auth, err := oauth.Novo(oauth.Opcoes{DataDir: dir, Contas: store, URLPublica: "https://hub.exemplo.dev", Identidade: p.Cliente(t)})
		if err != nil {
			t.Fatal(err)
		}
		auth.GarantirChaves(t.Context())
		if ac, err := auth.Verificar(t.Context(), "token-antigo"); err != nil || ac.Conta.ID != c.ID || len(ac.Privada) != cofre.Tamanho {
			t.Fatalf("token de antes da atualização: %v", err)
		}
		auth.Fechar()
	}
}
