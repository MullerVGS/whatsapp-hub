package channel

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Config é o que o channel precisa para rodar.
type Config struct {
	// URL é a base do hub (HUB_URL), sem o /stream.
	URL string
	// Token é o token de stream criado no painel (HUB_STREAM_TOKEN).
	Token string
	// ArquivoCursor guarda o último cursor entregue, para retomar depois de
	// reiniciar (HUB_CURSOR_FILE). Vazio: retoma só dentro do mesmo processo.
	ArquivoCursor string
	// IncluirViaAPI entrega também as mensagens enviadas pela API, que por
	// padrão são do próprio agente e ficam de fora (HUB_INCLUIR_VIA_API).
	IncluirViaAPI bool
	// Versao vai no serverInfo do initialize.
	Versao string

	// Ajustes de tempo; zero usa o padrão. Os testes encurtam.
	EsperaInicial time.Duration // primeira espera antes de reconectar (1 s)
	EsperaMaxima  time.Duration // teto do backoff (60 s)
	Silencio      time.Duration // sem nenhuma linha (nem ping) por esse tempo, reconecta (75 s)
}

// DoAmbiente lê a configuração das variáveis de ambiente.
func DoAmbiente(getenv func(string) string) (Config, error) {
	cfg := Config{
		URL:           strings.TrimRight(strings.TrimSpace(getenv("HUB_URL")), "/"),
		Token:         strings.TrimSpace(getenv("HUB_STREAM_TOKEN")),
		ArquivoCursor: strings.TrimSpace(getenv("HUB_CURSOR_FILE")),
	}
	switch strings.ToLower(strings.TrimSpace(getenv("HUB_INCLUIR_VIA_API"))) {
	case "1", "true", "sim":
		cfg.IncluirViaAPI = true
	}
	var faltando []string
	if cfg.URL == "" {
		faltando = append(faltando, "HUB_URL")
	}
	if cfg.Token == "" {
		faltando = append(faltando, "HUB_STREAM_TOKEN")
	}
	if len(faltando) > 0 {
		return cfg, fmt.Errorf("faltam variáveis de ambiente: %s", strings.Join(faltando, ", "))
	}
	if err := conferirURL(cfg.URL); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// conferirURL aceita https, e http só no próprio computador, porque o token
// vai no cabeçalho.
func conferirURL(bruta string) error {
	u, err := url.Parse(bruta)
	if err != nil || u.Host == "" {
		return fmt.Errorf("HUB_URL inválida: %q", bruta)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return errors.New("HUB_URL precisa ser https (http só para localhost)")
	default:
		return fmt.Errorf("HUB_URL precisa começar com https://: %q", bruta)
	}
}

func (c Config) comPadroes() Config {
	if c.EsperaInicial <= 0 {
		c.EsperaInicial = time.Second
	}
	if c.EsperaMaxima <= 0 {
		c.EsperaMaxima = time.Minute
	}
	if c.Silencio <= 0 {
		c.Silencio = 75 * time.Second
	}
	return c
}
