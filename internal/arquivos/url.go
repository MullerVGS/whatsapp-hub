package arquivos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Download por URL sem alcançar a rede interna: cada conexão resolve o nome
// uma vez, confere todos os endereços e conecta exatamente no endereço
// conferido (o nome não tem como trocar de endereço no meio, o DNS
// rebinding), conferido de novo no socket. Redirecionamentos abrem conexões
// novas, que passam pela mesma checagem.

var (
	errEnderecoInterno = errors.New("a url aponta para um endereço que não é público")
	errEsquema         = errors.New("url precisa ser http ou https")
	errRedirects       = errors.New("a url redirecionou vezes demais")
)

// faixasReservadas não são alcançáveis pela internet (ou embutem endereços que
// talvez não sejam), além do que netip já classifica.
var faixasReservadas = func() []netip.Prefix {
	var l []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "fc00::/7",
	} {
		l = append(l, netip.MustParsePrefix(s))
	}
	return l
}()

// Publico diz se o endereço é público (o padrão de Opcoes.IPPermitido).
func Publico(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range faixasReservadas {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func (s *Servico) permitido(ip netip.Addr) bool { return s.o.IPPermitido(ip.Unmap()) }

func (s *Servico) novoTransporte() *http.Transport {
	return &http.Transport{
		Proxy:                 nil, // nada de proxy do ambiente
		DialContext:           s.discar,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          10,
	}
}

func (s *Servico) discar(ctx context.Context, rede, endereco string) (net.Conn, error) {
	host, portaTxt, err := net.SplitHostPort(endereco)
	if err != nil {
		return nil, err
	}
	porta, err := strconv.ParseUint(portaTxt, 10, 16)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		ips, err = s.o.Resolver(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	if len(ips) == 0 {
		return nil, errEnderecoInterno
	}
	// Um endereço interno entre os do nome já recusa o nome inteiro.
	for _, ip := range ips {
		if !s.permitido(ip) {
			return nil, errEnderecoInterno
		}
	}
	d := net.Dialer{Timeout: 15 * time.Second, Control: func(_, endereco string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(endereco)
		if err != nil || !s.permitido(ap.Addr()) {
			return errEnderecoInterno
		}
		return nil
	}}
	var ultimo error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, rede, netip.AddrPortFrom(ip.Unmap(), uint16(porta)).String())
		if err != nil {
			ultimo = err
			continue
		}
		// O endereço de fato conectado.
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err != nil || !s.permitido(ap.Addr()) {
			c.Close()
			return nil, errEnderecoInterno
		}
		return c, nil
	}
	return nil, ultimo
}

// baixado é um arquivo trazido por URL para uploads/.
type baixado struct {
	caminho string
	chave   []byte // do arquivo, em conta cifrada
	tamanho int64
	nome    string // sugerido pelo Content-Disposition ou pela URL
	tipo    string // Content-Type da resposta
}

// baixarURL baixa em streaming para uma pasta nova em uploads/ da conta.
func (s *Servico) baixarURL(ctx context.Context, conta string, k mensagens.Chave, bruta string) (baixado, error) {
	u, err := url.Parse(bruta)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return baixado{}, errEsquema
	}
	cli := &http.Client{Transport: s.transporte, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return errRedirects
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return errEsquema
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return baixado{}, errEsquema
	}
	req.Header.Set("User-Agent", "whatsapp-hub")
	resp, err := cli.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, errEnderecoInterno):
			return baixado{}, errEnderecoInterno
		case errors.Is(err, errRedirects):
			return baixado{}, errRedirects
		case errors.Is(err, errEsquema):
			return baixado{}, errEsquema
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return baixado{}, errors.New("o download da url não terminou a tempo")
		}
		return baixado{}, errors.New("não foi possível baixar a url")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return baixado{}, fmt.Errorf("a url respondeu HTTP %d", resp.StatusCode)
	}
	limite := s.o.MaxArquivo
	if resp.ContentLength > limite {
		return baixado{}, fmt.Errorf("arquivo maior que %s", limiteTexto(limite))
	}
	nome := ""
	if _, p, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		nome = NomeSeguro(p["filename"])
	}
	if nome == "" {
		nome = NomeSeguro(path.Base(resp.Request.URL.Path))
	}
	if nome == "" || nome == "/" {
		nome = "arquivo"
	}
	pasta, err := s.novaPastaDeUpload(conta)
	if err != nil {
		return baixado{}, err
	}
	destino := filepath.Join(pasta, nome)
	if k.Publica != nil {
		destino = filepath.Join(pasta, nomeCifrado)
	}
	n, chave, err := escrever(destino, k, nome, io.LimitReader(resp.Body, limite+1))
	switch {
	case err != nil:
		apagar(destino)
		return baixado{}, errors.New("o download da url foi interrompido")
	case n > limite:
		apagar(destino)
		return baixado{}, fmt.Errorf("arquivo maior que %s", limiteTexto(limite))
	}
	tipo := ""
	if t, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil {
		tipo = t
	}
	return baixado{caminho: destino, chave: chave, tamanho: n, nome: nome, tipo: tipo}, nil
}
