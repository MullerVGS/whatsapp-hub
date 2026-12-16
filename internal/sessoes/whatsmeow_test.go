package sessoes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow/types"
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

// A agenda do cliente real lê o mapa LID→telefone e os contatos do sessão.db.
func TestAgendaWhatsmeowLeOStore(t *testing.T) {
	c, err := FabricaWhatsmeow(slog.New(slog.NewTextHandler(io.Discard, nil)))("conta", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Fechar()
	ctx := context.Background()
	w := c.(*clienteWA)
	lid := types.NewJID("111111111111111", types.HiddenUserServer)
	pn := types.NewJID("5527900000001", types.DefaultUserServer)
	if err := w.container.LIDMap.PutLIDMapping(ctx, lid, pn); err != nil {
		t.Fatal(err)
	}
	ag := c.Agenda()
	if got, ok := ag.TelefoneDoLID(ctx, lid); !ok || got != pn {
		t.Errorf("TelefoneDoLID = %v, %v", got, ok)
	}
	mapa, err := ag.MapaLID(ctx)
	if err != nil || mapa[lid.User] != pn.User {
		t.Errorf("MapaLID = %v, %v", mapa, err)
	}
	if _, ok := ag.Contato(ctx, pn); ok {
		t.Error("sem sessão não há contatos")
	}
	if !ag.Proprio().IsEmpty() || ag.NomeGrupo(ctx, types.NewJID("1", types.GroupServer)) != "" {
		t.Error("sem sessão não há número próprio nem nome de grupo")
	}
}
