package icone

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func perto(a color.Color, b color.RGBA) bool {
	r, g, bl, _ := a.RGBA()
	d := func(x uint32, y uint8) bool { n := int(x>>8) - int(y); return n > -12 && n < 12 }
	return d(r, b.R) && d(g, b.G) && d(bl, b.B)
}

func decodificar(t *testing.T, dados []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(dados))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != Lado || b.Dy() != Lado {
		t.Fatalf("saiu %v", b)
	}
	return img
}

func TestDeEmoji(t *testing.T) {
	for _, e := range []string{"🚨", "✅", "⚠️", "⚠", "❤️", "🇧🇷", "👨‍💻", "👍🏽", "1️⃣", "🔴", " 🟢 "} {
		dados, err := DeEmoji(e, "#112233")
		if err != nil {
			t.Errorf("%q: %v", e, err)
			continue
		}
		img := decodificar(t, dados)
		if !perto(img.At(5, 5), color.RGBA{0x11, 0x22, 0x33, 0xFF}) {
			t.Errorf("%q: fundo %v", e, img.At(5, 5))
		}
		if perto(img.At(Lado/2, Lado/2), color.RGBA{0x11, 0x22, 0x33, 0xFF}) {
			t.Errorf("%q: nada desenhado no centro", e)
		}
		outra, _ := DeEmoji(e, "112233")
		if !bytes.Equal(dados, outra) {
			t.Errorf("%q: o mesmo pedido deu bytes diferentes", e)
		}
	}
	for _, e := range []string{"", "a", "1", "🚨🚨", "alarme", string(make([]byte, 100))} {
		if _, err := DeEmoji(e, "red"); !errors.Is(err, ErrEmoji) {
			t.Errorf("%q: erro = %v", e, err)
		}
	}
}

func TestCor(t *testing.T) {
	for _, n := range Cores {
		if _, err := Cor(n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if len(Cores) != len(cores) {
		t.Error("Cores e cores divergem")
	}
	if c, err := Cor(" #Ff8000 "); err != nil || c != (color.RGBA{0xFF, 0x80, 0, 0xFF}) {
		t.Errorf("%v %v", c, err)
	}
	for _, s := range []string{"vermelho", "#fff", "#12345678", "+12345"} {
		if _, err := Cor(s); !errors.Is(err, ErrCor) {
			t.Errorf("%q: erro = %v", s, err)
		}
	}
}

func TestDeImagemRecortaOCentro(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 100))
	azul := color.RGBA{0, 0, 0xFF, 0xFF}
	for x := range 300 {
		for y := range 100 {
			c := color.RGBA{0xFF, 0, 0, 0xFF}
			if x >= 100 && x < 200 {
				c = azul
			}
			img.Set(x, y, c)
		}
	}
	dados, err := DeImagem(img)
	if err != nil {
		t.Fatal(err)
	}
	s := decodificar(t, dados)
	for _, p := range []image.Point{{20, 20}, {620, 620}, {320, 320}} {
		if !perto(s.At(p.X, p.Y), azul) {
			t.Errorf("%v = %v, quero azul", p, s.At(p.X, p.Y))
		}
	}
}

// ICONE_AMOSTRAS=<pasta> grava alguns ícones para conferir a olho.
func TestAmostras(t *testing.T) {
	pasta := os.Getenv("ICONE_AMOSTRAS")
	if pasta == "" {
		t.Skip("só com ICONE_AMOSTRAS")
	}
	for nome, a := range map[string][2]string{"alarme": {"🚨", "red"}, "rosa": {"🚨", "pink"}, "ok": {"✅", "green"}, "atencao": {"⚠️", "yellow"}} {
		dados, err := DeEmoji(a[0], a[1])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pasta, nome+".jpg"), dados, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
