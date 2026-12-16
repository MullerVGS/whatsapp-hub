package sessoes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// Abre o store real do whatsmeow sobre o SQLite sem CGO, sem tocar na rede.
func TestFabricaWhatsmeowAbreSessaoNaPastaDaConta(t *testing.T) {
	pasta := t.TempDir()
	c, err := FabricaWhatsmeow(slog.New(slog.NewTextHandler(io.Discard, nil)))("conta", pasta)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Fechar()
	if e := c.Estado(); e.Pareado || e.Conectado {
		t.Fatalf("store novo deveria estar sem sessão: %+v", e)
	}
	if err := c.Conectar(context.Background()); !errors.Is(err, ErrNaoPareado) {
		t.Fatalf("Conectar sem sessão = %v, quero ErrNaoPareado", err)
	}
	if err := c.Desparear(context.Background()); err != nil {
		t.Fatalf("Desparear sem sessão = %v", err)
	}
	if _, err := os.Stat(filepath.Join(pasta, ArquivoSessao)); err != nil {
		t.Fatalf("sessão.db não foi criado: %v", err)
	}
}

func TestNormalizarTelefone(t *testing.T) {
	for entrada, quero := range map[string]string{
		"+55 (11) 91234-5678": "5511912345678",
		"5511912345678":       "5511912345678",
		"123":                 "",
		"011912345678":        "",
	} {
		got, err := NormalizarTelefone(entrada)
		if got != quero || (quero == "") != (err != nil) {
			t.Errorf("NormalizarTelefone(%q) = %q, %v", entrada, got, err)
		}
	}
}
