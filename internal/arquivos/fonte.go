package arquivos

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/MullerVGS/whatsapp-hub/internal/icone"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Fonte é de onde vem o arquivo do send_file: exatamente um entre Base64,
// URL e Caminho. Nome é o nome pedido (opcional).
type Fonte struct {
	Base64, URL, Caminho, Nome string
	// Chave é a da conta (Banco.Chave).
	Chave mensagens.Chave
}

// Arquivo é um arquivo pronto para enviar.
type Arquivo struct {
	dados      []byte   // base64: já na memória
	disco      Guardado // URL e caminho: lido do disco em streaming
	temporario bool     // baixado de URL: apagado em Fechar

	Tamanho int64
	Nome    string
	Mime    string
}

var errUmaFonte = errors.New("passe exatamente um entre file_base64, url e file_path")

// Abrir resolve a fonte. Feche o Arquivo depois de enviar.
func (s *Servico) Abrir(ctx context.Context, conta string, f Fonte) (*Arquivo, error) {
	n := 0
	for _, v := range []string{f.Base64, f.URL, f.Caminho} {
		if strings.TrimSpace(v) != "" {
			n++
		}
	}
	if n != 1 {
		return nil, errUmaFonte
	}
	a := &Arquivo{}
	var sugerido, tipoURL string
	var inicio []byte
	switch {
	case strings.TrimSpace(f.Base64) != "":
		dados, err := s.decodificar(f.Base64)
		if err != nil {
			return nil, err
		}
		a.dados, a.Tamanho = dados, int64(len(dados))
		inicio = dados[:min(len(dados), tamanhoInicio)]
	case strings.TrimSpace(f.URL) != "":
		b, err := s.baixarURL(ctx, conta, f.Chave, strings.TrimSpace(f.URL))
		if err != nil {
			return nil, err
		}
		a.disco = Guardado{abs: b.caminho, chave: b.chave, Tamanho: b.tamanho}
		a.temporario, sugerido, tipoURL = true, b.nome, b.tipo
	default:
		abs, rel, _, err := s.NoStore(conta, f.Caminho)
		if errors.Is(err, errNaoExiste) && f.Chave.Publica != nil {
			for _, atual := range comoCifrado(f.Caminho) {
				if abs, rel, _, err = s.NoStore(conta, atual); err == nil {
					break
				}
			}
		}
		if err != nil {
			return nil, err
		}
		if a.disco, err = guardado(abs, rel, f.Chave); err != nil {
			return nil, errNaoExiste
		}
		if a.disco.Tamanho > s.o.MaxArquivo {
			return nil, fmt.Errorf("arquivo maior que %s, o limite do WhatsApp", limiteTexto(s.o.MaxArquivo))
		}
		// A mídia baixada fica como <id da mensagem>_<nome>; upload fica com o nome.
		sugerido = filepath.Base(abs)
		if a.disco.Nome != "" {
			sugerido = a.disco.Nome
		} else if strings.HasPrefix(rel, PastaMidia+"/") {
			if _, depois, ok := strings.Cut(sugerido, "_"); ok {
				sugerido = depois
			}
		}
	}
	if a.disco.abs != "" {
		a.Tamanho = a.disco.Tamanho
		var err error
		if inicio, err = a.ler(tamanhoInicio); err != nil {
			a.Fechar()
			return nil, errNaoExiste
		}
	}
	if a.Tamanho == 0 {
		a.Fechar()
		return nil, errArquivoVazio
	}
	nome := NomeSeguro(f.Nome)
	if nome == "" {
		nome = NomeSeguro(sugerido)
	}
	if nome == "" {
		nome = "arquivo"
	}
	a.Mime = MimeDe(nome, inicio)
	if a.Mime == Octeto && tipoURL != "" {
		a.Mime = tipoBase(tipoURL)
	}
	a.Nome = completarExtensao(nome, a.Mime)
	return a, nil
}

func (s *Servico) decodificar(texto string) ([]byte, error) {
	texto = strings.TrimSpace(texto)
	if strings.HasPrefix(texto, "data:") {
		if _, depois, ok := strings.Cut(texto, ","); ok {
			texto = depois
		}
	}
	texto = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, texto)
	if int64(len(texto))*3/4 > s.o.MaxBase64+3 {
		return nil, fmt.Errorf("file_base64 passa de %s; para arquivo grande use create_upload_url", limiteTexto(s.o.MaxBase64))
	}
	texto = strings.TrimRight(texto, "=")
	dados, err := base64.RawStdEncoding.DecodeString(texto)
	if err != nil {
		if d, err2 := base64.RawURLEncoding.DecodeString(texto); err2 == nil {
			return d, nil
		}
		return nil, errors.New("file_base64 não é base64 válido")
	}
	if int64(len(dados)) > s.o.MaxBase64 {
		return nil, fmt.Errorf("file_base64 passa de %s; para arquivo grande use create_upload_url", limiteTexto(s.o.MaxBase64))
	}
	return dados, nil
}

// ler devolve até n bytes do começo do arquivo.
func (a *Arquivo) ler(n int64) ([]byte, error) {
	if a.dados != nil {
		return a.dados[:min(int64(len(a.dados)), n)], nil
	}
	f, err := a.disco.Abrir()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

func (a *Arquivo) abrir() (io.ReadCloser, error) {
	if a.dados != nil {
		return io.NopCloser(bytes.NewReader(a.dados)), nil
	}
	return a.disco.Abrir()
}

// Chat é a conversa de onde veio a mídia ("" se não é mídia de conversa).
func (a *Arquivo) Chat() string {
	partes := strings.Split(a.disco.Rel, "/")
	if len(partes) < 3 || partes[0] != PastaMidia {
		return ""
	}
	return partes[1]
}

// Fechar apaga o arquivo baixado de URL.
func (a *Arquivo) Fechar() {
	if a.temporario && a.disco.abs != "" {
		apagar(a.disco.abs)
	}
}

// maxIcone: imagem maior que isso não é aberta para virar foto de grupo.
const maxIcone = 20 << 20

// Icone devolve a imagem como foto de grupo: JPEG quadrado, cortado no centro.
func (a *Arquivo) Icone() ([]byte, error) {
	if a.Tamanho > maxIcone {
		return nil, fmt.Errorf("a imagem do ícone passa de %s", limiteTexto(maxIcone))
	}
	dados, err := a.ler(maxIcone)
	if err != nil {
		return nil, errNaoExiste
	}
	img, err := decodificarImagem(dados, icone.Lado*2)
	if err != nil {
		return nil, errors.New("o arquivo do ícone não é uma imagem que dê para abrir (use JPEG, PNG, WebP ou GIF)")
	}
	return icone.DeImagem(img)
}

// Envio decide como o WhatsApp mostra o arquivo e abre o conteúdo: JPEG, PNG,
// WebP e GIF como foto, MP4 como vídeo e Ogg Opus como nota de voz, todos até
// 16 MB; o resto, e o que passa disso, como documento. Feche o io.Closer
// depois de enviar.
func (a *Arquivo) Envio(comoDocumento bool, legenda string) (sessoes.MidiaEnvio, io.Closer, error) {
	m := sessoes.MidiaEnvio{Tipo: sessoes.EnvioDocumento, Tamanho: a.Tamanho, Nome: a.Nome, Mimetype: a.Mime, Legenda: legenda}
	if !comoDocumento && a.Tamanho <= MaxNaConversa {
		switch tipoBase(a.Mime) {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
			m.Tipo = sessoes.EnvioImagem
		case "video/mp4":
			m.Tipo = sessoes.EnvioVideo
		case "audio/ogg":
			// Nota de voz só com Ogg Opus que dá para analisar; o resto vai como documento.
			if dados, err := a.ler(MaxNaConversa); err == nil {
				if seg, onda, err := analisarOgg(dados); err == nil {
					m.Tipo, m.Segundos, m.Onda, m.Mimetype, m.Legenda = sessoes.EnvioVoz, seg, onda, "audio/ogg; codecs=opus", ""
				}
			}
		}
	}
	r, err := a.abrir()
	if err != nil {
		return sessoes.MidiaEnvio{}, nil, errNaoExiste
	}
	m.Conteudo = r
	return m, r, nil
}
