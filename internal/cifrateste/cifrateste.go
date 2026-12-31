// Package cifrateste roda uma suíte uma segunda vez com todas as contas
// cifradas: o que as ferramentas respondem tem de ser igual.
package cifrateste

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

const variavel = "TESTE_CONTAS_CIFRADAS"

// Ligado diz se esta é a rodada com as contas cifradas.
func Ligado() bool { return os.Getenv(variavel) == "1" }

// Chaves guarda a privada de cada conta do teste.
type Chaves struct {
	mu sync.Mutex
	m  map[string][]byte
}

// Banco devolve o banco com a chave da conta, como numa chamada de agente.
func (c *Chaves) Banco(contaID string, b *mensagens.Banco) *mensagens.Banco {
	if c == nil {
		return b
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return b.ComChave(c.m[contaID])
}

// Cifrar faz as contas novas de bancos nascerem cifradas e põe a chave delas
// no hub.db, como na transição: os tokens emitidos a levam. Sem a rodada
// cifrada não faz nada e devolve nil.
func Cifrar(t testing.TB, store *contas.Store, bancos *mensagens.Bancos) *Chaves {
	t.Helper()
	if !Ligado() {
		return nil
	}
	c := &Chaves{m: map[string][]byte{}}
	bancos.ChaveNova = func(contaID string) ([]byte, error) {
		par, err := cofre.Novo()
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.m[contaID] = par.Privada
		c.mu.Unlock()
		return par.Publica, PorChave(store, contaID, par)
	}
	return c
}

// PorChave grava a chave da conta no hub.db, aberta, como na transição.
func PorChave(store *contas.Store, contaID string, par cofre.Par) error {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(store.Dir(), "hub.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS contas_chaves (conta_id TEXT PRIMARY KEY REFERENCES contas(id) ON DELETE CASCADE,
		publica BLOB NOT NULL, privada BLOB, pessoa TEXT NOT NULL UNIQUE, selo BLOB NOT NULL, criada_em INTEGER NOT NULL);
		INSERT INTO contas_chaves VALUES (?1, ?2, ?3, ?1, x'00', 0)
		ON CONFLICT(conta_id) DO UPDATE SET publica = excluded.publica, privada = excluded.privada`, contaID, par.Publica, par.Privada)
	return err
}

// Repetir roda de novo todos os testes do pacote com as contas cifradas.
func Repetir(t *testing.T) {
	if Ligado() {
		t.Skip("já é a rodada cifrada")
	}
	if testing.Short() {
		t.Skip("-short")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.v")
	cmd.Env = append(os.Environ(), variavel+"=1")
	out, err := cmd.CombinedOutput()
	s := string(out)
	if err != nil {
		var falhas []string
		linhas := strings.Split(s, "\n")
		for i, l := range linhas {
			if strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") || strings.HasPrefix(l, "panic") {
				falhas = append(falhas, linhas[i:min(i+6, len(linhas))]...)
			}
		}
		t.Fatalf("com as contas cifradas: %v\n%s", err, strings.Join(falhas, "\n"))
	}
	if n := strings.Count(s, "\n--- PASS"); n < 3 {
		t.Fatalf("a rodada cifrada só rodou %d testes", n)
	}
}
