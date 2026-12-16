package servidor_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

type ambiente struct {
	srv     *httptest.Server
	dataDir string
}

// subir liga o serviço como em produção, com diretório temporário e o cliente
// de WhatsApp falso.
func subir(t *testing.T) ambiente {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	srv := httptest.NewServer(servidor.Novo(servidor.Opcoes{Contas: store, Sessoes: sessoes.FabricaFalsa()}))
	t.Cleanup(srv.Close)
	return ambiente{srv: srv, dataDir: dir}
}

func (a ambiente) get(t *testing.T, caminho, email string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", a.srv.URL+caminho, nil)
	if email != "" {
		req.Header.Set("Remote-Email", email)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	corpo, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(corpo)
}

func (a ambiente) pastasDeConta(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(a.dataDir, "contas"))
	if err != nil {
		t.Fatal(err)
	}
	var nomes []string
	for _, e := range ents {
		if e.IsDir() {
			nomes = append(nomes, e.Name())
		}
	}
	return nomes
}

func TestSaude(t *testing.T) {
	a := subir(t)
	if st, _ := a.get(t, "/saude", ""); st != http.StatusOK {
		t.Fatalf("/saude = %d, quero 200", st)
	}
}

func TestPrimeiroAcessoCriaContaESegundoReaproveita(t *testing.T) {
	a := subir(t)
	st, corpo := a.get(t, "/", "a@x.com")
	if st != http.StatusOK || !strings.Contains(corpo, "a@x.com") || !strings.Contains(strings.ToLower(corpo), "nenhum número pareado") {
		t.Fatalf("primeiro acesso: %d %q", st, corpo)
	}
	if n := len(a.pastasDeConta(t)); n != 1 {
		t.Fatalf("pastas depois do primeiro acesso = %d, quero 1", n)
	}
	if st, _ := a.get(t, "/", "A@X.com"); st != http.StatusOK {
		t.Fatalf("segundo acesso = %d", st)
	}
	if n := len(a.pastasDeConta(t)); n != 1 {
		t.Fatalf("segundo acesso criou outra conta: %d pastas", n)
	}
}

func TestSemCabecalhoRecusaSemCitarOProduto(t *testing.T) {
	a := subir(t)
	st, corpo := a.get(t, "/", "")
	if st != http.StatusUnauthorized {
		t.Fatalf("sem Remote-Email = %d, quero 401", st)
	}
	if strings.Contains(strings.ToLower(corpo), "whatsapp") {
		t.Fatalf("página sem login cita o produto: %q", corpo)
	}
	if n := len(a.pastasDeConta(t)); n != 0 {
		t.Fatalf("acesso sem login criou %d contas", n)
	}
}

func TestDuasContasDuasPastas(t *testing.T) {
	a := subir(t)
	a.get(t, "/", "a@x.com")
	a.get(t, "/", "b@x.com")
	if p := a.pastasDeConta(t); len(p) != 2 || p[0] == p[1] {
		t.Fatalf("pastas = %v, quero 2 diferentes", p)
	}
}
