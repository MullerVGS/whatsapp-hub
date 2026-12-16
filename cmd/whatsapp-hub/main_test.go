package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestMain deixa o binário de teste fazer o papel do whatsapp-hub quando
// chamado como subprocesso.
func TestMain(m *testing.M) {
	if args := os.Getenv("WHATSAPP_HUB_COMO_BINARIO"); args != "" {
		os.Args = append([]string{"whatsapp-hub"}, strings.Fields(args)...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func rodarBinario(t *testing.T, env []string, stdin string) (stdout, stderr string, codigo int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), append(env, "WHATSAPP_HUB_COMO_BINARIO=channel")...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var saida *exec.ExitError
		if errors.As(err, &saida) {
			codigo = saida.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("o processo não terminou; stderr:\n%s", errb.String())
	}
	return out.String(), errb.String(), codigo
}

// Com o token recusado, o processo sai com código 1, explica no stderr e o
// stdout só tem JSON-RPC.
func TestChannelProcessoTokenRecusado(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "token inválido", http.StatusUnauthorized)
	}))
	defer srv.Close()

	// O stdin fica aberto até o processo sair, como no Claude Code.
	pr, pw, _ := os.Pipe()
	defer pw.Close()
	pw.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "WHATSAPP_HUB_COMO_BINARIO=channel", "HUB_URL="+srv.URL, "HUB_STREAM_TOKEN=velho")
	cmd.Stdin = pr
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pr.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("o processo não terminou; stderr:\n%s", errb.String())
	}
	var saida *exec.ExitError
	if !errors.As(err, &saida) || saida.ExitCode() != 1 {
		t.Fatalf("código de saída: %v; stderr:\n%s", err, errb.String())
	}
	if !strings.Contains(errb.String(), "o hub recusou o token de stream (HTTP 401)") {
		t.Fatalf("stderr sem mensagem clara:\n%s", errb.String())
	}
	conferirSoProtocolo(t, out.String(), 2)
}

func TestChannelProcessoSemVariaveis(t *testing.T) {
	stdout, stderr, codigo := rodarBinario(t, []string{"HUB_URL=", "HUB_STREAM_TOKEN="}, "")
	if codigo != 2 || stdout != "" || !strings.Contains(stderr, "HUB_URL") {
		t.Fatalf("código %d, stdout %q, stderr %q", codigo, stdout, stderr)
	}
}

// conferirSoProtocolo exige que cada linha do stdout seja JSON-RPC 2.0.
func conferirSoProtocolo(t *testing.T, stdout string, minimo int) {
	t.Helper()
	n := 0
	sc := bufio.NewScanner(strings.NewReader(stdout))
	for sc.Scan() {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil || string(m["jsonrpc"]) != `"2.0"` {
			t.Fatalf("stdout com algo que não é JSON-RPC: %q", sc.Text())
		}
		n++
	}
	if n < minimo {
		t.Fatalf("stdout com %d mensagens, quero ao menos %d:\n%s", n, minimo, stdout)
	}
}
