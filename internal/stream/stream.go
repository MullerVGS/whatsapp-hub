package stream

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
)

// PingPadrao é o intervalo do comentário ": ping", que mantém a conexão viva
// na borda e deixa o channel saber que o hub está lá.
const PingPadrao = 25 * time.Second

// Handler atende GET /stream.
//
// Contrato (ticket 20): Authorization: Bearer <token de stream>; cada evento
// sai como "id: <cursor>", "event: <tipo>", "data: <JSON>" (eventos.Quadro).
// Sem Last-Event-ID, só o que chegar depois da conexão; com ele, tudo depois
// daquele cursor (mais velho que a retenção começa do mais antigo que houver).
// Buracos no cursor são o filtro de chats do token e as conversas bloqueadas
// para agentes. 401 para token inválido
// ou revogado.
type Handler struct {
	Tokens  *Tokens
	Eventos *registro.Log
	Log     *slog.Logger
	// Ping é o intervalo do ": ping"; zero usa PingPadrao.
	Ping time.Duration
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Use GET.", http.StatusMethodNotAllowed)
		return
	}
	log := h.Log
	if log == nil {
		log = slog.Default()
	}
	valor, ok := bearer(r)
	if !ok {
		recusar(w)
		return
	}
	tk, err := h.Tokens.Verificar(r.Context(), valor)
	if err != nil {
		log.Error("stream: verificar token", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	if tk == nil {
		recusar(w)
		return
	}

	var desde int64 = -1
	if s := strings.TrimSpace(r.Header.Get("Last-Event-ID")); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			http.Error(w, "Last-Event-ID precisa ser o cursor (inteiro) do último evento recebido.", http.StatusBadRequest)
			return
		}
		desde = n
	}

	ctx, cancelar := context.WithCancel(r.Context())
	defer cancelar()
	fechar, ok, err := h.Tokens.abrirConexao(ctx, tk.ID, cancelar)
	if err != nil {
		log.Error("stream: registrar conexão", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	if !ok {
		recusar(w)
		return
	}
	defer fechar()

	// Assina antes de ler o último cursor: nada que chegue no meio se perde.
	a := h.Eventos.Assinar(tk.ContaID)
	defer a.Cancelar()
	ultimo, err := h.Eventos.Ultimo(ctx, tk.ContaID)
	if err != nil {
		log.Error("stream: último cursor", "conta", tk.ContaID, "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	cursor := ultimo
	if desde >= 0 && desde < ultimo {
		cursor = desde
	}

	rc := http.NewResponseController(w)
	cab := w.Header()
	cab.Set("Content-Type", "text/event-stream")
	cab.Set("Cache-Control", "no-cache, no-store, no-transform")
	cab.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(": conectado\n\n")); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}
	log.Info("stream: conexão aberta", "conta", tk.ContaID, "token", tk.ID, "cursor", cursor)
	defer func() {
		motivo := "cliente saiu"
		if r.Context().Err() == nil && ctx.Err() != nil {
			motivo = "token revogado"
		}
		log.Info("stream: conexão fechada", "conta", tk.ContaID, "token", tk.ID, "cursor", cursor, "motivo", motivo)
	}()

	ping := h.Ping
	if ping <= 0 {
		ping = PingPadrao
	}
	relogio := time.NewTicker(ping)
	defer relogio.Stop()
	filtro := registro.Filtro{Chats: tk.Chats, SoInteiros: true, SemBloqueadas: true, Limite: registro.LimiteMaximo}
	for {
		// Lê até o último cursor dado agora; o que passar no filtro sai, e o
		// cursor avança até o teto mesmo sem nada para mandar.
		teto, err := h.Eventos.Ultimo(ctx, tk.ContaID)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("stream: último cursor", "conta", tk.ContaID, "erro", err)
			}
			return
		}
		for cursor < teto {
			f := filtro
			f.Ate = teto
			evs, err := h.Eventos.Depois(ctx, tk.ContaID, cursor, f)
			if err != nil {
				if ctx.Err() == nil {
					log.Error("stream: ler eventos", "conta", tk.ContaID, "erro", err)
				}
				return
			}
			for _, ev := range evs {
				q, err := eventos.Quadro(ev)
				if err != nil {
					log.Error("stream: montar quadro", "conta", tk.ContaID, "cursor", ev.Cabecalho().Cursor, "erro", err)
					continue
				}
				if _, err := w.Write(q); err != nil {
					return
				}
				cursor = ev.Cabecalho().Cursor
			}
			if len(evs) < registro.LimiteMaximo {
				cursor = teto
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-a.C:
		case <-relogio.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

func bearer(r *http.Request) (string, bool) {
	tipo, valor, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(tipo, "Bearer") {
		return "", false
	}
	valor = strings.TrimSpace(valor)
	return valor, valor != ""
}

func recusar(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="stream"`)
	http.Error(w, "Token de stream inválido ou revogado.", http.StatusUnauthorized)
}
