// Package transcritor é o serviço que transforma áudio em texto com o
// whisper.cpp, e o cliente dele. Roda num container à parte, sem rede: o hub
// fala com ele por HTTP num socket Unix de um volume que só os dois montam.
//
// O whisper-cli sobe a cada pedido e sai no fim, então parado o serviço quase
// não ocupa memória. Um pedido por vez. Áudio só em arquivo temporário,
// apagado no fim; nada de conteúdo no log.
package transcritor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxAudio é o maior arquivo aceito.
	MaxAudio = 64 << 20
	// maxDuracao é quanto do áudio é transcrito; o resto fica de fora.
	maxDuracao = 2 * time.Hour
	// prefixoTemp marca as pastas temporárias, para limpar as que uma queda deixou.
	prefixoTemp = "transcricao-"
)

// Config é o que o serviço precisa para subir.
type Config struct {
	Socket string
	// FFmpeg e Whisper são os executáveis; Modelo e VAD, os arquivos ggml.
	FFmpeg, Whisper, Modelo, VAD string
	// NomeModelo vai na resposta e fica guardado com o texto.
	NomeModelo string
	Idioma     string
	Threads    int
	// Temp é a pasta dos temporários.
	Temp string
	Log  *slog.Logger
}

// DoAmbiente lê a configuração do container.
func DoAmbiente(getenv func(string) string) Config {
	padrao := func(k, p string) string {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
		return p
	}
	n, err := strconv.Atoi(padrao("WHISPER_THREADS", "3"))
	if err != nil || n < 1 {
		n = 3
	}
	return Config{
		Socket: padrao("TRANSCRITOR_SOCKET", "/run/transcritor/transcritor.sock"),
		FFmpeg: padrao("FFMPEG", "ffmpeg"), Whisper: padrao("WHISPER_CLI", "whisper-cli"),
		Modelo: padrao("WHISPER_MODELO", "/modelos/modelo.bin"), VAD: padrao("WHISPER_VAD", "/modelos/vad.bin"),
		NomeModelo: padrao("WHISPER_NOME", "whisper"), Idioma: padrao("WHISPER_IDIOMA", "pt"),
		Threads: n, Temp: padrao("TRANSCRITOR_TEMP", os.TempDir()),
	}
}

// Resposta é o resultado de um áudio. Texto vazio: ninguém fala nele.
type Resposta struct {
	Texto    string `json:"texto"`
	Segundos int    `json:"segundos"`
	Modelo   string `json:"modelo"`
}

type servidor struct {
	cfg Config
	vez chan struct{}
}

// Handler atende POST /transcrever (corpo = o arquivo) e GET /saude.
func Handler(cfg Config) http.Handler {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &servidor{cfg: cfg, vez: make(chan struct{}, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /saude", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("POST /transcrever", s.transcrever)
	return mux
}

// Rodar atende no socket até ctx acabar.
func Rodar(ctx context.Context, cfg Config) error {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	for _, f := range []string{cfg.Modelo, cfg.VAD} {
		if _, err := os.Stat(f); err != nil {
			return fmt.Errorf("modelo: %w", err)
		}
	}
	limparSobras(cfg.Temp)
	if err := os.Remove(cfg.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return err
	}
	if err := os.Chmod(cfg.Socket, 0o600); err != nil {
		l.Close()
		return err
	}
	srv := &http.Server{Handler: Handler(cfg), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		fim, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(fim)
	}()
	cfg.Log.Info("transcritor servindo", "modelo", cfg.NomeModelo, "threads", cfg.Threads)
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// limparSobras apaga os temporários que uma queda deixou.
func limparSobras(pasta string) {
	l, _ := filepath.Glob(filepath.Join(pasta, prefixoTemp+"*"))
	for _, p := range l {
		_ = os.RemoveAll(p)
	}
}

var errIlegivel = errors.New("áudio ilegível")

func (s *servidor) transcrever(w http.ResponseWriter, r *http.Request) {
	pasta, err := os.MkdirTemp(s.cfg.Temp, prefixoTemp)
	if err != nil {
		s.falha(w, http.StatusInternalServerError, "temporário", err)
		return
	}
	defer os.RemoveAll(pasta)
	entrada := filepath.Join(pasta, "entrada")
	if err := receber(entrada, http.MaxBytesReader(w, r.Body, MaxAudio)); err != nil {
		if _, grande := errors.AsType[*http.MaxBytesError](err); grande {
			s.falha(w, http.StatusRequestEntityTooLarge, "receber", errors.New("grande demais"))
			return
		}
		s.falha(w, http.StatusInternalServerError, "receber", err)
		return
	}
	ctx := r.Context()
	select {
	case s.vez <- struct{}{}:
		defer func() { <-s.vez }()
	case <-ctx.Done():
		return
	}
	inicio := time.Now()
	res, err := s.rodar(ctx, pasta, entrada)
	switch {
	case errors.Is(err, errIlegivel):
		s.falha(w, http.StatusUnprocessableEntity, "converter", err)
		return
	case err != nil:
		s.falha(w, http.StatusInternalServerError, "transcrever", err)
		return
	}
	s.cfg.Log.Info("transcrito", "audio_s", res.Segundos, "ms", time.Since(inicio).Milliseconds())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (s *servidor) falha(w http.ResponseWriter, status int, etapa string, err error) {
	s.cfg.Log.Warn("não transcrito", "etapa", etapa, "status", status, "erro", err)
	http.Error(w, etapa, status)
}

func receber(caminho string, corpo io.Reader) error {
	f, err := os.OpenFile(caminho, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, corpo)
	return errors.Join(err, f.Close())
}

// rodar converte para WAV 16 kHz mono e chama o whisper-cli. Os erros levam só
// o código de saída: a saída dos programas pode citar o conteúdo.
func (s *servidor) rodar(ctx context.Context, pasta, entrada string) (Resposta, error) {
	wav := filepath.Join(pasta, "audio.wav")
	// O arquivo vem de qualquer pessoa: só formatos de áudio e só arquivo
	// local, para um "áudio" que é playlist não abrir outra coisa.
	ff := exec.CommandContext(ctx, s.cfg.FFmpeg, "-nostdin", "-v", "error",
		"-protocol_whitelist", "file", "-format_whitelist", "ogg,mp3,mov,aac,wav,flac,amr,matroska",
		"-i", entrada, "-map", "0:a:0", "-t", strconv.Itoa(int(maxDuracao.Seconds())),
		"-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", "-f", "wav", wav)
	if err := ff.Run(); err != nil {
		if ctx.Err() != nil {
			return Resposta{}, ctx.Err()
		}
		return Resposta{}, fmt.Errorf("%w (ffmpeg: %v)", errIlegivel, err)
	}
	info, err := os.Stat(wav)
	if err != nil {
		return Resposta{}, err
	}
	res := Resposta{Modelo: s.cfg.NomeModelo, Segundos: int(math.Round(float64(info.Size()) / 32000))}
	var saida bytes.Buffer
	// -mc 0: sem o texto anterior como contexto, que num áudio longo prende o
	// modelo repetindo a última frase e engole o fim.
	wh := exec.CommandContext(ctx, s.cfg.Whisper, "-m", s.cfg.Modelo, "-l", s.cfg.Idioma,
		"-t", strconv.Itoa(s.cfg.Threads), "--vad", "-vm", s.cfg.VAD, "-mc", "0", "-nt", "-np", "-f", wav)
	wh.Stdout = &saida
	if err := wh.Run(); err != nil {
		if ctx.Err() != nil {
			return Resposta{}, ctx.Err()
		}
		return Resposta{}, fmt.Errorf("whisper-cli: %w", err)
	}
	res.Texto = strings.Join(strings.Fields(saida.String()), " ")
	return res, nil
}
