package importar

import (
	"testing"
	"time"
)

func TestParaHora(t *testing.T) {
	brt := time.FixedZone("", -3*3600)
	casos := map[string]time.Time{
		"2026-12-15 18:00:00-03:00":   time.Date(2026, 12, 15, 18, 0, 0, 0, brt),
		"2026-12-15 18:00:00.5-03:00": time.Date(2026, 12, 15, 18, 0, 0, 5e8, brt),
		"2026-12-15T18:00:00-03:00":   time.Date(2026, 12, 15, 18, 0, 0, 0, brt),
		"2026-12-15T21:00:00Z":        time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC),
		"2026-12-15 21:00:00":         time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC),
		"1765832400":                  time.Unix(1765832400, 0),
	}
	for s, quero := range casos {
		got, ok := paraHora(s)
		if !ok || !got.Equal(quero) {
			t.Errorf("paraHora(%q) = %v %v, quero %v", s, got, ok, quero)
		}
	}
	for _, s := range []string{"", "0001-01-01 00:00:00+00:00", "0", "lixo"} {
		if _, ok := paraHora(s); ok {
			t.Errorf("paraHora(%q) deveria falhar", s)
		}
	}
}

func TestMidia(t *testing.T) {
	casos := []struct {
		tipo, arquivo, url              string
		nome, mime, urlNova, directPath string
	}{
		{"", "", "", "", "", "", ""},
		{"image", "image_20261216_101010.jpg", "https://mmg.whatsapp.net/v/a.enc?oh=1&oe=2", "", "image/jpeg", "https://mmg.whatsapp.net/v/a.enc?oh=1&oe=2", "/v/a.enc?oh=1&oe=2"},
		{"audio", "audio_20261216_101010.ogg", "/v/b.enc?oh=1", "", "audio/ogg; codecs=opus", "", "/v/b.enc?oh=1"},
		{"document", "document_20261216_101010", "https://x.net/c", "", "", "https://x.net/c", "/c"},
		{"document", "Relatório.PDF", "", "Relatório.PDF", "application/pdf", "", ""},
		{"video", "video_20261216_101010.mp4", "https://sem-caminho", "", "video/mp4", "https://sem-caminho", ""},
	}
	for _, c := range casos {
		n, m, u, d := midia(c.tipo, c.arquivo, c.url)
		if n != c.nome || m != c.mime || u != c.urlNova || d != c.directPath {
			t.Errorf("midia(%q, %q, %q) = %q %q %q %q", c.tipo, c.arquivo, c.url, n, m, u, d)
		}
	}
}
