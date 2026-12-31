package arquivos

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// Limites da imagem devolvida como conteúdo de imagem do MCP.
const (
	MaxLadoImagem  = 1568
	MaxBytesImagem = 1_000_000
	// maxPixels recusa bomba de descompressão antes de decodificar.
	maxPixels = 120_000_000
)

// ErrImagemIlegivel diz que a imagem não pôde ser decodificada (formato sem
// suporte, arquivo corrompido ou grande demais para abrir).
var ErrImagemIlegivel = errors.New("imagem ilegível")

// Imagem é a imagem pronta para o MCP.
type Imagem struct {
	Dados []byte
	Mime  string
	// Nota descreve a redução ("" se a imagem foi como veio).
	Nota string
}

// ReduzirImagem devolve a imagem como veio quando cabe (até 1 MB e 1568 px
// de lado, em JPEG, PNG, GIF ou WebP); senão a gira pela orientação do EXIF,
// reduz a 1568 px de lado e regrava em JPEG, baixando a qualidade (e depois o
// tamanho) até caber em 1 MB.
func ReduzirImagem(dados []byte) (Imagem, error) {
	cfg, formato, err := image.DecodeConfig(bytes.NewReader(dados))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return Imagem{}, ErrImagemIlegivel
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return Imagem{}, ErrImagemIlegivel
	}
	if len(dados) <= MaxBytesImagem && max(cfg.Width, cfg.Height) <= MaxLadoImagem {
		return Imagem{Dados: dados, Mime: "image/" + formato}, nil
	}
	img, _, err := image.Decode(bytes.NewReader(dados))
	if err != nil {
		return Imagem{}, ErrImagemIlegivel
	}
	// Reduz antes de girar: girar pixel a pixel a imagem grande custaria caro.
	img = caber(img, MaxLadoImagem)
	if formato == "jpeg" {
		img = orientar(img, orientacaoEXIF(dados))
	}
	qualidade := 85
	var buf bytes.Buffer
	for {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: qualidade}); err != nil {
			return Imagem{}, err
		}
		b := img.Bounds()
		if buf.Len() <= MaxBytesImagem || max(b.Dx(), b.Dy()) < 200 {
			break
		}
		if qualidade > 55 {
			qualidade -= 10
		} else {
			img = caber(img, max(b.Dx(), b.Dy())*3/4)
		}
	}
	b := img.Bounds()
	nota := fmt.Sprintf("reduzida de %dx%d (%d bytes) para %dx%d (%d bytes)",
		cfg.Width, cfg.Height, len(dados), b.Dx(), b.Dy(), buf.Len())
	return Imagem{Dados: buf.Bytes(), Mime: "image/jpeg", Nota: nota}, nil
}

// decodificarImagem abre a imagem já na orientação certa; o lado menor fica
// com no mínimo menorLado, se a original tiver tanto.
func decodificarImagem(dados []byte, menorLado int) (image.Image, error) {
	cfg, formato, err := image.DecodeConfig(bytes.NewReader(dados))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, ErrImagemIlegivel
	}
	img, _, err := image.Decode(bytes.NewReader(dados))
	if err != nil {
		return nil, ErrImagemIlegivel
	}
	if formato != "jpeg" {
		return img, nil
	}
	// Reduz antes de girar, como em ReduzirImagem.
	if maior, menor := max(cfg.Width, cfg.Height), min(cfg.Width, cfg.Height); menor > menorLado {
		img = caber(img, maior*menorLado/menor)
	}
	return orientar(img, orientacaoEXIF(dados)), nil
}

// caber reduz a imagem para o maior lado ter até lado px, sobre fundo branco
// (o JPEG não tem transparência).
func caber(img image.Image, lado int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if m := max(w, h); m > lado {
		w, h = max(1, w*lado/m), max(1, h*lado/m)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	stddraw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	return dst
}

// orientacaoEXIF lê a tag Orientation (0x0112) do segmento APP1 de um JPEG;
// 1 (normal) se não houver.
func orientacaoEXIF(dados []byte) int {
	if len(dados) < 4 || dados[0] != 0xFF || dados[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(dados) {
		if dados[i] != 0xFF {
			return 1
		}
		marcador := dados[i+1]
		if marcador == 0xDA || marcador == 0xD9 { // começo dos dados da imagem
			return 1
		}
		tam := int(binary.BigEndian.Uint16(dados[i+2 : i+4]))
		if tam < 2 || i+2+tam > len(dados) {
			return 1
		}
		seg := dados[i+4 : i+2+tam]
		if marcador == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			return orientacaoTIFF(seg[6:])
		}
		i += 2 + tam
	}
	return 1
}

func orientacaoTIFF(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	ifd := int(bo.Uint32(t[4:8]))
	if ifd+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[ifd : ifd+2]))
	for k := 0; k < n; k++ {
		e := ifd + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:e+2]) == 0x0112 {
			if v := int(bo.Uint16(t[e+8 : e+10])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// orientar aplica a orientação do EXIF (2–8: espelhos e giros).
func orientar(img image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	troca := o >= 5
	dw, dh := w, h
	if troca {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}
