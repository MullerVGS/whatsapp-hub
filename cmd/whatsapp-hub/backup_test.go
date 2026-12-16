package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// O subcomando backup copia o hub.db e as contas para BACKUP_DIR/<hoje> e sai com 0.
func TestBackupProcesso(t *testing.T) {
	raiz := t.TempDir()
	dados, destino := filepath.Join(raiz, "dados"), filepath.Join(raiz, "backups")
	store, err := contas.Abrir(dados)
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.ObterOuCriar(context.Background(), "teste@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	store.Fechar()
	if err := os.WriteFile(filepath.Join(store.Pasta(c.ID), "nada.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "WHATSAPP_HUB_COMO_BINARIO=backup", "DATA_DIR="+dados, "BACKUP_DIR="+destino)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v; stderr:\n%s", err, errb.String())
	}
	sp, _ := time.LoadLocation("America/Sao_Paulo")
	hoje := filepath.Join(destino, time.Now().In(sp).Format("2006-01-02"))
	if !strings.HasPrefix(out.String(), hoje+": 0 contas, 1 arquivos") {
		t.Errorf("stdout: %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(hoje, "hub.db")); err != nil {
		t.Error(err)
	}
	if !strings.Contains(errb.String(), "backup concluído") {
		t.Errorf("stderr sem o log: %s", errb.String())
	}
}

// Configuração inválida (fuso inexistente) para o subcomando antes de copiar.
func TestBackupProcessoConfigInvalida(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "WHATSAPP_HUB_COMO_BINARIO=backup", "DATA_DIR="+t.TempDir(), "BACKUP_FUSO=Lugar/Nenhum")
	err := cmd.Run()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 {
		t.Fatalf("esperava código 2, veio %v", err)
	}
}
