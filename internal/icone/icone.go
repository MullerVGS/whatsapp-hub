// Package icone desenha a foto de um grupo: um emoji sobre um fundo colorido,
// ou uma imagem recortada em quadrado. O WhatsApp só conhece a foto pronta;
// emoji e cor não são campos dele.
package icone

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"io"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// Lado é o tamanho da foto, em pixels: o que o próprio WhatsApp usa.
const Lado = 640

// ladoEmoji deixa o emoji inteiro dentro do círculo em que a foto aparece.
const ladoEmoji = Lado * 60 / 100

// Cores são os nomes aceitos por Cor, na ordem em que a tool os anuncia.
var Cores = []string{"red", "orange", "yellow", "green", "teal", "blue", "purple", "pink", "brown", "gray", "black", "white"}

var cores = map[string]color.RGBA{
	"red":    {0xE5, 0x39, 0x35, 0xFF},
	"orange": {0xFB, 0x8C, 0x00, 0xFF},
	"yellow": {0xFD, 0xD8, 0x35, 0xFF},
	"green":  {0x2E, 0x9E, 0x4F, 0xFF},
	"teal":   {0x00, 0x96, 0x88, 0xFF},
	"blue":   {0x1E, 0x88, 0xE5, 0xFF},
	"purple": {0x8E, 0x4E, 0xC6, 0xFF},
	"pink":   {0xFF, 0xA6, 0xC4, 0xFF},
	"brown":  {0x79, 0x55, 0x48, 0xFF},
	"gray":   {0xCF, 0xD8, 0xDC, 0xFF},
	"black":  {0x21, 0x21, 0x21, 0xFF},
	"white":  {0xFF, 0xFF, 0xFF, 0xFF},
}

// CorPadrao é o fundo de quem pede só o emoji.
const CorPadrao = "gray"

var (
	// ErrCor diz que a cor não é um nome de Cores nem #RRGGBB.
	ErrCor = fmt.Errorf("icon_color inválida: use #RRGGBB ou um destes nomes: %s", strings.Join(Cores, ", "))
	// ErrEmoji diz que não há desenho para o texto pedido.
	ErrEmoji = errors.New("icon_emoji precisa ser um único emoji conhecido")
)

//go:embed emojis.zip
var pacote []byte

var abrir = sync.OnceValues(func() (map[string]*zip.File, error) {
	z, err := zip.NewReader(bytes.NewReader(pacote), int64(len(pacote)))
	if err != nil {
		return nil, err
	}
	m := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		m[f.Name] = f
	}
	return m, nil
})

// Cor lê um nome de Cores ou #RRGGBB (o # é opcional); vazio é CorPadrao.
func Cor(s string) (color.RGBA, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		s = CorPadrao
	}
	if c, ok := cores[s]; ok {
		return c, nil
	}
	s = strings.TrimPrefix(s, "#")
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil || len(s) != 6 {
		return color.RGBA{}, ErrCor
	}
	return color.RGBA{uint8(n >> 16), uint8(n >> 8), uint8(n), 0xFF}, nil
}

// nomeNoPacote leva o emoji ao nome dele em emojis.zip (ver gerar.py): sem o
// seletor de variação e sem o tom de pele.
func nomeNoPacote(emoji string) string {
	var p []string
	for _, r := range strings.TrimSpace(emoji) {
		if r == 0xFE0F || (r >= 0x1F3FB && r <= 0x1F3FF) {
			continue
		}
		p = append(p, strconv.FormatInt(int64(r), 16))
	}
	return strings.Join(p, "-")
}

func desenho(emoji string) (image.Image, error) {
	// O maior emoji tem uns 10 códigos: texto longo nem é procurado.
	if len(emoji) > 64 {
		return nil, ErrEmoji
	}
	m, err := abrir()
	if err != nil {
		return nil, err
	}
	f := m[nomeNoPacote(emoji)]
	if f == nil {
		return nil, ErrEmoji
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	dados, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return webp.Decode(bytes.NewReader(dados))
}

// DeEmoji desenha o emoji no centro de um fundo da cor dada e devolve o JPEG.
// Os mesmos argumentos dão sempre os mesmos bytes.
func DeEmoji(emoji, cor string) ([]byte, error) {
	fundo, err := Cor(cor)
	if err != nil {
		return nil, err
	}
	img, err := desenho(emoji)
	if err != nil {
		return nil, err
	}
	dst := quadro(fundo)
	b := img.Bounds()
	w, h := ladoEmoji, ladoEmoji*b.Dy()/b.Dx()
	x, y := (Lado-w)/2, (Lado-h)/2
	draw.CatmullRom.Scale(dst, image.Rect(x, y, x+w, y+h), img, b, draw.Over, nil)
	return codificar(dst)
}

// DeImagem recorta o quadrado central da imagem e o leva a Lado, sobre fundo
// branco onde ela for transparente.
func DeImagem(img image.Image) ([]byte, error) {
	b := img.Bounds()
	l := min(b.Dx(), b.Dy())
	x, y := b.Min.X+(b.Dx()-l)/2, b.Min.Y+(b.Dy()-l)/2
	dst := quadro(color.RGBA{0xFF, 0xFF, 0xFF, 0xFF})
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, image.Rect(x, y, x+l, y+l), draw.Over, nil)
	return codificar(dst)
}

func quadro(fundo color.RGBA) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, Lado, Lado))
	stddraw.Draw(dst, dst.Bounds(), &image.Uniform{C: fundo}, image.Point{}, stddraw.Src)
	return dst
}

func codificar(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
