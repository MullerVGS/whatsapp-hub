package identidade_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade/provedorteste"
)

const retorno = "https://hub.exemplo.dev/login/retorno"

func entrar(t *testing.T, p *provedorteste.Provedor, c *identidade.Provedor, nonce string) (identidade.Pessoa, error) {
	t.Helper()
	v := "verificador"
	h := sha256.Sum256([]byte(v))
	u, err := c.URLAutorizar(t.Context(), retorno, "estado", "n1", base64.RawURLEncoding.EncodeToString(h[:]))
	if err != nil {
		t.Fatal(err)
	}
	return c.Entrar(t.Context(), p.Entrar(t, u, "7").Query().Get("code"), retorno, v, nonce)
}

func TestEntrarTrazAPessoaComAChave(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"7": "Ana@Exemplo.com"})
	c := p.Cliente(t)
	pessoa, err := entrar(t, p, c, "n1")
	if err != nil || pessoa.ID != "7" || pessoa.Email != "ana@exemplo.com" || !bytes.Equal(pessoa.Privada, provedorteste.Privada("7")) {
		t.Fatalf("%+v %v", pessoa, err)
	}
	id, publica, err := c.ChavePublica(t.Context(), "ana@exemplo.com")
	if err != nil || id != "7" || !bytes.Equal(publica, pessoa.Publica) {
		t.Fatalf("a pública não é a da pessoa: %q %x %v", id, publica, err)
	}
	if _, _, err := c.ChavePublica(t.Context(), "ninguem@exemplo.com"); !errors.Is(err, identidade.ErrDesconhecida) {
		t.Fatalf("desconhecida: %v", err)
	}
}

func TestIDTokenQueNaoConfereERecusado(t *testing.T) {
	p := provedorteste.Subir(t, map[string]string{"7": "ana@exemplo.com"})
	c := p.Cliente(t)
	if _, err := entrar(t, p, c, "outro-nonce"); !errors.Is(err, identidade.ErrRecusado) {
		t.Errorf("nonce trocado: %v", err)
	}
	for nome, mexer := range map[string]func(map[string]any){
		"outro emissor":      func(m map[string]any) { m["iss"] = "https://outro.exemplo" },
		"outro destinatário": func(m map[string]any) { m["aud"] = "outro" },
		"dois destinatários": func(m map[string]any) { m["aud"] = []string{"hub", "outro"} },
		"vencido":            func(m map[string]any) { m["exp"] = time.Now().Add(-2 * time.Minute).Unix() },
		"sem validade":       func(m map[string]any) { delete(m, "exp") },
		"sem pessoa":         func(m map[string]any) { m["sub"] = "" },
		"sem a chave":        func(m map[string]any) { delete(m, "person_key") },
	} {
		p.Mudar(func() { p.Mexer = mexer })
		if pessoa, err := entrar(t, p, c, "n1"); err == nil {
			t.Errorf("%s: aceitou %+v", nome, pessoa.ID)
		}
	}
}

func TestCodigoErradoERecusado(t *testing.T) {
	c := provedorteste.Subir(t, nil).Cliente(t)
	if _, err := c.Entrar(t.Context(), "inexistente", retorno, "v", "n"); !errors.Is(err, identidade.ErrRecusado) {
		t.Fatal(err)
	}
}

func TestProvedorForaNaoEDesconhecida(t *testing.T) {
	p := provedorteste.Subir(t, nil)
	p.Mudar(func() { p.Fora = true })
	if _, _, err := p.Cliente(t).ChavePublica(t.Context(), "a@exemplo.com"); err == nil || errors.Is(err, identidade.ErrDesconhecida) {
		t.Fatal(err)
	}
}

func TestConfiguracaoInvalida(t *testing.T) {
	for _, o := range []identidade.Opcoes{
		{Emissor: "http://login.exemplo.com", ClienteID: "a", Segredo: "b"},
		{Emissor: "login.exemplo.com", ClienteID: "a", Segredo: "b"},
		{Emissor: "https://login.exemplo.com", Segredo: "b"},
		{Emissor: "https://login.exemplo.com", ClienteID: "a"},
	} {
		if _, err := identidade.Novo(o); err == nil {
			t.Errorf("aceitou %+v", o)
		}
	}
}

// Mesmo par que o provedor real deriva (segredo de 32 bytes 0x07): se a conta
// da pública mudar de um lado, a pessoa não reabre a conta.
func TestParDoProvedorReal(t *testing.T) {
	privada, _ := base64.RawURLEncoding.DecodeString("QV5a2aBpAzLADIjDDHwzBB_mk5B4dOLJxpPk2PQwVN8")
	publica, err := cofre.Publica(privada)
	if err != nil || base64.RawURLEncoding.EncodeToString(publica) != "BjSZulDiiNH-bBkDeqEx826qrrx4aGW38GEpc8Gt1CA" {
		t.Fatalf("%x %v", publica, err)
	}
}
