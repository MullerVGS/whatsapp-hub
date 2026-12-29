package transcritor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

var (
	// ErrIndisponivel: o transcritor não atendeu; o áudio não tem culpa.
	ErrIndisponivel = errors.New("transcritor indisponível")
	// ErrRecusado: o transcritor não consegue ler esse arquivo; tentar de novo não adianta.
	ErrRecusado = errors.New("áudio recusado pelo transcritor")
)

// Cliente fala com o transcritor pelo socket.
type Cliente struct{ http *http.Client }

// NovoCliente usa o socket do volume compartilhado.
func NovoCliente(socket string) *Cliente {
	d := net.Dialer{Timeout: 5 * time.Second}
	return &Cliente{http: &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := d.DialContext(ctx, "unix", socket)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrIndisponivel, err)
			}
			return c, nil
		},
	}}}
}

// Transcrever manda o áudio e espera o texto.
func (c *Cliente) Transcrever(ctx context.Context, audio io.Reader) (Resposta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://transcritor/transcrever", io.NopCloser(audio))
	if err != nil {
		return Resposta{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Resposta{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge:
		return Resposta{}, ErrRecusado
	default:
		return Resposta{}, fmt.Errorf("transcritor: HTTP %d", resp.StatusCode)
	}
	var r Resposta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return Resposta{}, fmt.Errorf("resposta do transcritor: %w", err)
	}
	return r, nil
}

// Saude diz se o transcritor atende.
func (c *Cliente) Saude(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://transcritor/saude", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("transcritor: HTTP %d", resp.StatusCode)
	}
	return nil
}
