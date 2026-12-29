package transcritor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func executavel(t *testing.T, pasta, nome, corpo string) string {
	t.Helper()
	p := filepath.Join(pasta, nome)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+corpo), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// subir roda o serviço no socket com programas falsos: o ffmpeg copia a
// entrada e o whisper devolve o conteúdo.
func subir(t *testing.T) (*Cliente, string) {
	t.Helper()
	pasta, temp := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(temp, prefixoTemp+"sobra"), 0o700); err != nil {
		t.Fatal(err)
	}
	modelo := executavel(t, pasta, "modelo.bin", "")
	cfg := Config{
		Socket: filepath.Join(pasta, "s.sock"), Modelo: modelo, VAD: modelo, NomeModelo: "falso", Idioma: "pt", Threads: 1, Temp: temp,
		FFmpeg: executavel(t, pasta, "ffmpeg", `
while [ $# -gt 1 ]; do [ "$1" = -i ] && ent="$2"; shift; done
grep -q ILEGIVEL "$ent" && exit 1
cp "$ent" "$1"`),
		Whisper: executavel(t, pasta, "whisper", `
for f; do :; done
grep -q QUEBRA "$f" && exit 9
echo; echo " $(cat "$f")"`),
	}
	ctx, cancel := context.WithCancel(context.Background())
	fim := make(chan error, 1)
	go func() { fim <- Rodar(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-fim; err != nil {
			t.Error(err)
		}
	})
	c := NovoCliente(cfg.Socket)
	for i := 0; c.Saude(ctx) != nil; i++ {
		if i > 200 {
			t.Fatal("não subiu")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return c, temp
}

func TestTranscreverPeloSocketSemDeixarSobras(t *testing.T) {
	c, temp := subir(t)
	ctx := context.Background()
	r, err := c.Transcrever(ctx, strings.NewReader("oi, tudo bem?"))
	if err != nil || r.Texto != "oi, tudo bem?" || r.Modelo != "falso" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := c.Transcrever(ctx, strings.NewReader("ILEGIVEL")); !errors.Is(err, ErrRecusado) {
		t.Fatalf("ilegível: %v", err)
	}
	if _, err := c.Transcrever(ctx, strings.NewReader("QUEBRA")); err == nil || errors.Is(err, ErrRecusado) || errors.Is(err, ErrIndisponivel) {
		t.Fatalf("queda do whisper: %v", err)
	}
	if l, _ := os.ReadDir(temp); len(l) != 0 {
		t.Fatalf("sobras: %v", l)
	}
}

func TestSemTranscritorEIndisponivel(t *testing.T) {
	_, err := NovoCliente(filepath.Join(t.TempDir(), "nada.sock")).Transcrever(context.Background(), strings.NewReader("x"))
	if !errors.Is(err, ErrIndisponivel) {
		t.Fatalf("erro = %v", err)
	}
}
