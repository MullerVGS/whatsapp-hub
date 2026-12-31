package servidor_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// hub é o serviço com gerente explícito (como no main), para poder reiniciar
// sobre o mesmo diretório.
type hub struct {
	srv     *httptest.Server
	dataDir string
	store   *contas.Store
	falsos  *sessoes.Falsos
	gerente *sessoes.Gerente
	bancos  *mensagens.Bancos
	chaves  *cifrateste.Chaves // nil fora da rodada cifrada
	ing     *ingestao.Ingestor
	parado  bool
}

func subirHub(t *testing.T, dataDir string) *hub {
	t.Helper()
	store, err := contas.Abrir(dataDir)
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
	ing.Ligar(g)
	if err := g.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := &hub{
		srv:     httptest.NewServer(servidor.Novo(servidor.Opcoes{Contas: store, Gerente: g, Mensagens: bancos})),
		dataDir: dataDir, store: store, falsos: falsos, gerente: g, bancos: bancos, ing: ing, chaves: chaves,
	}
	t.Cleanup(h.parar)
	return h
}

func (h *hub) parar() {
	if h.parado {
		return
	}
	h.parado = true
	h.srv.Close()
	h.gerente.Parar()
	h.ing.Parar()
	h.bancos.Fechar()
	h.store.Fechar()
}

func (h *hub) req(t *testing.T, metodo, caminho, email string, form url.Values, cab map[string]string) (int, string) {
	t.Helper()
	var corpo io.Reader
	if form != nil {
		corpo = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(metodo, h.srv.URL+caminho, corpo)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if email != "" {
		req.Header.Set("Remote-Email", email)
	}
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var htmx = map[string]string{"HX-Request": "true"}

func (h *hub) contaID(t *testing.T, email string) string {
	t.Helper()
	c, err := h.store.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func (h *hub) sessao(t *testing.T, email string) string {
	t.Helper()
	st, corpo := h.req(t, "GET", "/sessao", email, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("/sessao = %d", st)
	}
	return corpo
}

// esperarEstado consulta /sessao, como o polling do painel, até ver o estado.
func (h *hub) esperarEstado(t *testing.T, email, estado string) string {
	t.Helper()
	limite := time.Now().Add(3 * time.Second)
	for {
		corpo := h.sessao(t, email)
		if strings.Contains(corpo, `data-estado="`+estado+`"`) {
			return corpo
		}
		if time.Now().After(limite) {
			t.Fatalf("%s não chegou a %q: %s", email, estado, corpo)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// parear faz o fluxo do dono até "Conectado".
func (h *hub) parear(t *testing.T, email string) {
	t.Helper()
	st, corpo := h.req(t, "POST", "/parear", email, url.Values{"telefone": {"+55 (11) 91234-5678"}}, htmx)
	if st != http.StatusOK || !strings.Contains(corpo, sessoes.CodigoFalso) {
		t.Fatalf("parear %s: %d %s", email, st, corpo)
	}
	if err := h.falsos.Da(h.contaID(t, email)).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	h.esperarEstado(t, email, "conectado")
}

func TestPedirPareamentoDevolveCodigoEQREPainelVaiAConectado(t *testing.T) {
	h := subirHub(t, t.TempDir())
	if !strings.Contains(h.sessao(t, "a@x.com"), "nenhum número pareado") {
		t.Fatal("conta nova deveria mostrar o formulário")
	}

	st, corpo := h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"+55 (11) 91234-5678"}}, htmx)
	if st != http.StatusOK {
		t.Fatalf("POST /parear = %d", st)
	}
	for _, quero := range []string{
		`data-estado="pareando"`,
		`<code id="codigo">` + sessoes.CodigoFalso + `</code>`,
		`data-copiar="` + sessoes.CodigoFalso + `"`,
		`<svg`, `hx-get="/sessao"`, `hx-trigger="every 2s"`,
	} {
		if !strings.Contains(corpo, quero) {
			t.Fatalf("resposta do pareamento sem %q:\n%s", quero, corpo)
		}
	}
	if strings.Contains(corpo, "<html") {
		t.Fatal("pedido htmx deveria receber só o bloco da sessão")
	}
	if strings.Contains(corpo, sessoes.QRFalso) {
		t.Fatal("o texto do QR não deveria aparecer no HTML, só o desenho")
	}
	// A página inteira, recarregada, mostra o mesmo pareamento.
	if _, pagina := h.req(t, "GET", "/", "a@x.com", nil, nil); !strings.Contains(pagina, sessoes.CodigoFalso) || !strings.Contains(pagina, "/estaticos/htmx.min.js") {
		t.Fatalf("página sem o código ou sem o htmx:\n%s", pagina)
	}

	if err := h.falsos.Da(h.contaID(t, "a@x.com")).ConcluirPareamento(); err != nil {
		t.Fatal(err)
	}
	corpo = h.esperarEstado(t, "a@x.com", "conectado")
	if strings.Contains(corpo, sessoes.CodigoFalso) {
		t.Fatalf("conectado deveria tirar o código:\n%s", corpo)
	}
	// O botão de desparear mora no cartão Sessão de Ajustes.
	if _, ajustes := h.req(t, "GET", "/ajustes", "a@x.com", nil, nil); !strings.Contains(ajustes, `action="/desparear"`) {
		t.Fatalf("conectado deveria oferecer desparear em Ajustes:\n%s", ajustes)
	}
	if _, err := os.Stat(filepath.Join(h.dataDir, "contas", h.contaID(t, "a@x.com"), sessoes.ArquivoSessao)); err != nil {
		t.Fatalf("sessão não ficou na pasta da conta: %v", err)
	}
}

func TestTelefoneInvalidoNaoAbrePareamento(t *testing.T) {
	h := subirHub(t, t.TempDir())
	st, corpo := h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"123"}}, htmx)
	if st != http.StatusOK || !strings.Contains(corpo, "Número inválido") || !strings.Contains(corpo, `data-estado="sem-numero"`) {
		t.Fatalf("telefone inválido: %d %s", st, corpo)
	}
	if h.falsos.Da(h.contaID(t, "a@x.com")) != nil {
		t.Fatal("telefone inválido não deveria criar cliente")
	}
}

func TestPareamentoExpiradoVoltaAoFormularioComAviso(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"5511912345678"}}, htmx)
	h.falsos.Da(h.contaID(t, "a@x.com")).ExpirarPareamento()
	corpo := h.esperarEstado(t, "a@x.com", "sem-numero")
	if !strings.Contains(corpo, "expirou") {
		t.Fatalf("deveria avisar que o código expirou:\n%s", corpo)
	}
}

func TestQuedaReconectaSozinha(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.parear(t, "a@x.com")
	f := h.falsos.Da(h.contaID(t, "a@x.com"))
	antes := f.Conexoes()
	f.Cair()
	limite := time.Now().Add(3 * time.Second)
	for f.Conexoes() == antes {
		if time.Now().After(limite) {
			t.Fatal("não reconectou depois da queda")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.esperarEstado(t, "a@x.com", "conectado")
}

func TestPanicoNumaContaNaoDerrubaAOutraEElaVolta(t *testing.T) {
	h := subirHub(t, t.TempDir())
	h.parear(t, "a@x.com")
	h.parear(t, "b@x.com")
	a, b := h.contaID(t, "a@x.com"), h.contaID(t, "b@x.com")
	conexoesB := h.falsos.Da(b).Conexoes()

	fa := h.falsos.Da(a)
	fa.PanicarAoConectar(1)
	fa.Cair()

	limite := time.Now().Add(3 * time.Second)
	for h.falsos.Criados(a) < 2 || !strings.Contains(h.sessao(t, "a@x.com"), `data-estado="conectado"`) {
		if !strings.Contains(h.sessao(t, "b@x.com"), `data-estado="conectado"`) {
			t.Fatal("a conta b caiu junto com o pânico da a")
		}
		if time.Now().After(limite) {
			t.Fatalf("a conta a não voltou: clientes=%d %s", h.falsos.Criados(a), h.sessao(t, "a@x.com"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := h.falsos.Da(b).Conexoes(); n != conexoesB || h.falsos.Criados(b) != 1 {
		t.Fatalf("a conta b foi mexida: conexões %d→%d, clientes %d", conexoesB, n, h.falsos.Criados(b))
	}
}

func TestReinicioReconectaContasPareadasSemAcaoDoDono(t *testing.T) {
	dir := t.TempDir()
	h := subirHub(t, dir)
	h.parear(t, "a@x.com")
	h.sessao(t, "b@x.com") // conta sem número
	a := h.contaID(t, "a@x.com")
	h.parar()

	h2 := subirHub(t, dir)
	limite := time.Now().Add(3 * time.Second)
	for h2.falsos.Da(a) == nil || h2.falsos.Da(a).Conexoes() == 0 {
		if time.Now().After(limite) {
			t.Fatal("a conta pareada não reconectou ao subir")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h2.esperarEstado(t, "a@x.com", "conectado")
	h2.esperarEstado(t, "b@x.com", "sem-numero")
}

func TestDesparearEncerraSessaoEMantemMensagens(t *testing.T) {
	dir := t.TempDir()
	h := subirHub(t, dir)
	h.parear(t, "a@x.com")
	a := h.contaID(t, "a@x.com")
	mensagens := filepath.Join(dir, "contas", a, "mensagens.db")
	if err := os.WriteFile(mensagens, []byte("histórico"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, corpo := h.req(t, "POST", "/desparear", "a@x.com", nil, htmx)
	if st != http.StatusOK || !strings.Contains(corpo, `data-estado="sem-numero"`) {
		t.Fatalf("desparear: %d %s", st, corpo)
	}
	if n := h.falsos.Da(a).Despareadas(); n != 1 {
		t.Fatalf("logout chamado %d vezes, quero 1", n)
	}
	if b, err := os.ReadFile(mensagens); err != nil || string(b) != "histórico" {
		t.Fatalf("mensagens.db não ficou: %v", err)
	}

	// Depois de reiniciar, a conta despareada não reconecta.
	h.parar()
	h2 := subirHub(t, dir)
	time.Sleep(50 * time.Millisecond)
	if f := h2.falsos.Da(a); f != nil && f.Conexoes() > 0 {
		t.Fatal("conta despareada reconectou ao subir")
	}
	h2.esperarEstado(t, "a@x.com", "sem-numero")
}

func TestPostDeOutroSiteERecusado(t *testing.T) {
	h := subirHub(t, t.TempDir())
	for _, cab := range []map[string]string{
		{"Origin": "https://mal.example"},
		{"Sec-Fetch-Site": "cross-site"},
	} {
		if st, _ := h.req(t, "POST", "/desparear", "a@x.com", nil, cab); st != http.StatusForbidden {
			t.Fatalf("POST com %v = %d, quero 403", cab, st)
		}
		if st, _ := h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"5511912345678"}}, cab); st != http.StatusForbidden {
			t.Fatalf("POST /parear com %v = %d, quero 403", cab, st)
		}
	}
	if st, _ := h.req(t, "POST", "/parear", "a@x.com", url.Values{"telefone": {"5511912345678"}}, map[string]string{"Origin": h.srv.URL}); st != http.StatusOK {
		t.Fatalf("POST da mesma origem = %d", st)
	}
}

func TestRotasDoPareamentoExigemLogin(t *testing.T) {
	h := subirHub(t, t.TempDir())
	if st, _ := h.req(t, "GET", "/sessao", "", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("/sessao sem login = %d", st)
	}
	if st, _ := h.req(t, "POST", "/parear", "", url.Values{"telefone": {"5511912345678"}}, nil); st != http.StatusUnauthorized {
		t.Fatalf("/parear sem login = %d", st)
	}
	if st, _ := h.req(t, "POST", "/desparear", "", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("/desparear sem login = %d", st)
	}
	if st, js := h.req(t, "GET", "/estaticos/htmx.min.js", "", nil, nil); st != http.StatusOK || !strings.Contains(js, "htmx") {
		t.Fatalf("htmx embutido = %d", st)
	}
}
