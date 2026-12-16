// Package channel é o subcomando "whatsapp-hub channel": um servidor MCP stdio
// que o Claude Code carrega como channel. Ele assina o /stream do hub e emite
// cada evento como notifications/claude/channel na sessão aberta.
//
// stdout é só protocolo; logs vão para o stderr, sem conteúdo de mensagem.
package channel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
)

// ErrTokenRecusado: o hub respondeu 401 ou 403. O channel para sem tentar de
// novo.
var ErrTokenRecusado = errors.New("o hub recusou o token de stream")

// erroTerminal é uma falha que não se resolve tentando de novo.
type erroTerminal struct {
	motivo string
	causa  error
}

func (e *erroTerminal) Error() string { return e.motivo }
func (e *erroTerminal) Unwrap() error { return e.causa }

// Rodar atende o Claude Code em in/out até o stdin fechar, o contexto acabar ou
// uma falha terminal (token recusado, redirecionamento, resposta que não é SSE).
func Rodar(ctx context.Context, cfg Config, in io.Reader, out, errw io.Writer) error {
	cfg = cfg.comPadroes()
	log := slog.New(slog.NewTextHandler(errw, nil))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	c := &channel{cfg: cfg, log: log, errw: errw, rpc: &rpc{out: out}, http: novoClienteHTTP()}
	c.ultimo = c.lerCursor()

	pronto := make(chan struct{})
	var uma sync.Once
	fimStdin := make(chan error, 1)
	go func() { fimStdin <- c.rpc.servir(in, cfg, func() { uma.Do(func() { close(pronto) }) }) }()

	select {
	case <-pronto:
	case err := <-fimStdin:
		return err
	case <-ctx.Done():
		return nil
	}

	log.Info("channel iniciado", "hub", cfg.URL, "cursor", c.ultimo)
	fimStream := make(chan error, 1)
	go func() { fimStream <- c.assinar(ctx) }()

	var err error
	select {
	case err = <-fimStdin:
		log.Info("stdin fechado, encerrando")
	case err = <-fimStream:
		return err
	case <-ctx.Done():
	}
	// Espera o evento em curso terminar, com o cursor gravado.
	cancel()
	<-fimStream
	return err
}

type channel struct {
	cfg    Config
	log    *slog.Logger
	errw   io.Writer // stderr, para a mensagem final em texto simples
	rpc    *rpc
	http   *http.Client
	ultimo int64 // último cursor tratado; volta no Last-Event-ID
}

func novoClienteHTTP() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: t,
		// Um redirecionamento aqui é a página de login do SSO: não seguir.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// assinar mantém o stream: reconecta com backoff até uma falha terminal.
func (c *channel) assinar(ctx context.Context) error {
	espera := c.cfg.EsperaInicial
	for {
		recebeu, err := c.conectar(ctx)
		if ctx.Err() != nil {
			return nil
		}
		var term *erroTerminal
		if errors.As(err, &term) {
			c.log.Error("channel parado", "motivo", term.motivo)
			fmt.Fprintf(c.errw, "whatsapp-hub channel: %s. O channel parou.\n", term.motivo)
			_ = c.rpc.notificarCanal(paramsCanal{
				Content: "Aviso do whatsapp-hub: o channel parou e não vai mais trazer eventos. " + term.motivo + ".",
				Meta:    map[string]string{"tipo": "channel", "estado": "parado"},
			})
			return err
		}
		var escrita *erroEscrita
		if errors.As(err, &escrita) {
			return escrita.causa
		}
		if recebeu {
			espera = c.cfg.EsperaInicial
		}
		c.log.Warn("stream caiu, reconectando", "erro", err, "espera", espera.String(), "cursor", c.ultimo)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(espera):
		}
		espera = min(espera*2, c.cfg.EsperaMaxima)
	}
}

// erroEscrita: o stdout falhou, o Claude Code foi embora.
type erroEscrita struct{ causa error }

func (e *erroEscrita) Error() string { return "stdout: " + e.causa.Error() }

// conectar faz uma conexão ao /stream e lê até cair. recebeu diz se chegou ao
// menos uma linha, para zerar o backoff.
func (c *channel) conectar(ctx context.Context) (recebeu bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL+"/stream", nil)
	if err != nil {
		return false, &erroTerminal{motivo: "HUB_URL inválida", causa: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if c.ultimo > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(c.ultimo, 10))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, &erroTerminal{
			motivo: fmt.Sprintf("o hub recusou o token de stream (HTTP %d): crie outro no painel, bloco Eventos, e atualize HUB_STREAM_TOKEN", resp.StatusCode),
			causa:  ErrTokenRecusado,
		}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return false, &erroTerminal{motivo: fmt.Sprintf("o /stream redirecionou (HTTP %d), provavelmente para o login do SSO: confira HUB_URL e o bypass de /stream na borda", resp.StatusCode)}
	case resp.StatusCode != http.StatusOK:
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "text/event-stream" {
		return false, &erroTerminal{motivo: fmt.Sprintf("o /stream respondeu %q em vez de text/event-stream: confira HUB_URL", mt)}
	}
	c.log.Info("stream conectado", "cursor", c.ultimo)

	// Vigia de silêncio: o hub manda ": ping" a cada 25 s; sem nenhuma linha
	// por cfg.Silencio, a conexão está morta e é derrubada.
	vigia := time.AfterFunc(c.cfg.Silencio, cancel)
	defer vigia.Stop()
	aoLer := func() {
		recebeu = true
		vigia.Reset(c.cfg.Silencio)
	}
	err = lerSSE(resp.Body, aoLer, c.tratar)
	if ctx.Err() != nil && err != nil {
		var escrita *erroEscrita
		if !errors.As(err, &escrita) {
			err = errors.New("sem dados do hub, nem ping, dentro do limite")
		}
	}
	return recebeu, err
}

// tratar entrega um quadro do stream e avança o cursor.
func (c *channel) tratar(q quadroSSE) error {
	var cursor int64
	if q.ID != "" {
		v, err := strconv.ParseInt(strings.TrimSpace(q.ID), 10, 64)
		if err != nil {
			c.log.Warn("id de evento inválido, ignorado")
		} else {
			cursor = v
		}
	}
	ev, err := eventos.Ler([]byte(q.Data))
	if cursor == 0 && ev != nil {
		cursor = ev.Cabecalho().Cursor
	}
	if cursor != 0 && cursor <= c.ultimo {
		c.log.Debug("evento repetido, ignorado", "cursor", cursor)
		return nil
	}
	switch {
	case errors.Is(err, eventos.ErrTipoDesconhecido):
		c.log.Warn("tipo de evento desconhecido, ignorado", "cursor", cursor, "event", q.Event)
	case err != nil:
		c.log.Warn("evento ilegível, ignorado", "cursor", cursor, "erro", "JSON inválido")
	default:
		if n, ok := formatar(ev, c.cfg); ok {
			if err := c.rpc.notificarCanal(n); err != nil {
				return &erroEscrita{causa: err}
			}
			c.log.Info("evento entregue", "cursor", cursor, "tipo", ev.Cabecalho().Tipo)
		} else {
			c.log.Debug("evento da API, ignorado", "cursor", cursor)
		}
	}
	if cursor > c.ultimo {
		c.ultimo = cursor
		c.gravarCursor()
	}
	return nil
}

func (c *channel) lerCursor() int64 {
	if c.cfg.ArquivoCursor == "" {
		return 0
	}
	b, err := os.ReadFile(c.cfg.ArquivoCursor)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		c.log.Warn("não consegui ler o arquivo do cursor; começando do agora", "erro", err)
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || v < 0 {
		c.log.Warn("arquivo do cursor inválido; começando do agora")
		return 0
	}
	return v
}

func (c *channel) gravarCursor() {
	if c.cfg.ArquivoCursor == "" {
		return
	}
	dir := filepath.Dir(c.cfg.ArquivoCursor)
	err := os.MkdirAll(dir, 0o700)
	var tmp *os.File
	if err == nil {
		tmp, err = os.CreateTemp(dir, ".cursor-*")
	}
	if err == nil {
		_, err = tmp.WriteString(strconv.FormatInt(c.ultimo, 10) + "\n")
		if errFechar := tmp.Close(); err == nil {
			err = errFechar
		}
		if err == nil {
			err = os.Rename(tmp.Name(), c.cfg.ArquivoCursor)
		}
		if err != nil {
			os.Remove(tmp.Name())
		}
	}
	if err != nil {
		c.log.Warn("não consegui gravar o cursor", "erro", err)
	}
}
