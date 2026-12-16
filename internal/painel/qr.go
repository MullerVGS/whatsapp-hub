package painel

import (
	"fmt"
	"html/template"
	"strings"

	"rsc.io/qr"
)

// qrSVG desenha o QR do texto como SVG embutível, gerado no servidor. O SVG só
// tem retângulos: o texto codificado não aparece nele.
func qrSVG(texto string) (template.HTML, error) {
	c, err := qr.Encode(texto, qr.M)
	if err != nil {
		return "", err
	}
	const borda = 4
	lado := c.Size + 2*borda
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR de pareamento">`, lado, lado)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, lado, lado)
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+borda, y+borda)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String()), nil
}
