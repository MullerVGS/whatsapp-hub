package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/MullerVGS/whatsapp-hub/internal/importar/forkteste"
)

func rodarImportarBinario(t *testing.T, args string) (stdout, stderr string, codigo int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "WHATSAPP_HUB_COMO_BINARIO=importar "+args)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var saida *exec.ExitError
	if errors.As(err, &saida) {
		codigo = saida.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), codigo
}

func TestImportarPelaLinhaDeComando(t *testing.T) {
	fork := forkteste.Nova(t)
	dados := t.TempDir()
	args := "--data-dir " + dados + " --email Dono@Exemplo.com --whatsapp-db " + fork.WhatsappDB +
		" --messages-db " + fork.MessagesDB + " --oauth-json " + fork.OAuthJSON
	out, errb, codigo := rodarImportarBinario(t, args)
	if codigo != 0 {
		t.Fatalf("código %d\nstdout:\n%s\nstderr:\n%s", codigo, out, errb)
	}
	for _, linha := range []string{"tempo total: ", "(dono@exemplo.com)", "sessão: copiada", "mensagens: 15 lidas, 12 novas, 2 ignoradas", "oauth: 1 clientes, 1 acessos"} {
		if !strings.Contains(out, linha) {
			t.Errorf("relatório sem %q:\n%s", linha, out)
		}
	}
	if strings.Contains(out+errb, forkteste.Proprio) || strings.Contains(out+errb, "Café") {
		t.Errorf("saída com número ou conteúdo:\n%s\n%s", out, errb)
	}

	out, _, codigo = rodarImportarBinario(t, args)
	if codigo != 0 || !strings.Contains(out, "sessão: já estava") || !strings.Contains(out, "0 novas") {
		t.Errorf("segunda rodada (%d):\n%s", codigo, out)
	}

	if _, errb, codigo := rodarImportarBinario(t, "--data-dir "+dados+" --messages-db "+fork.MessagesDB); codigo != 2 || !strings.Contains(errb, "uso:") {
		t.Errorf("sem e-mail: código %d\n%s", codigo, errb)
	}
}
