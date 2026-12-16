package metricas

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type chaveMarca struct{}

// marca recebe, durante uma requisição, a conta que o handler reconheceu.
type marca struct {
	mu    sync.Mutex
	conta string
}

// MarcarConta diz à medição da requisição de qual conta ela é (o painel pelo
// Remote-Email, o MCP pelo token). Fora de Medir não faz nada.
func MarcarConta(ctx context.Context, conta string) {
	if m, ok := ctx.Value(chaveMarca{}).(*marca); ok {
		m.mu.Lock()
		m.conta = conta
		m.mu.Unlock()
	}
}

// Medir envolve o mux contando requisições e duração por rota (o padrão do
// ServeMux, sem método; "outra" quando nenhum casou), status e conta.
func (m *Metricas) Medir(h http.Handler) http.Handler {
	if m == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mc := &marca{}
		r = r.WithContext(context.WithValue(r.Context(), chaveMarca{}, mc))
		g := &gravadorStatus{ResponseWriter: w, status: http.StatusOK}
		t0 := time.Now()
		h.ServeHTTP(g, r)
		rota := r.Pattern
		if i := strings.IndexByte(rota, ' '); i >= 0 {
			rota = rota[i+1:]
		}
		if rota == "" {
			rota = "outra"
		}
		mc.mu.Lock()
		conta := mc.conta
		mc.mu.Unlock()
		m.inc("wa_api_requisicoes_total", conta, "rota", rota, "status", fmt.Sprint(g.status))
		m.somar("wa_api_duracao_segundos_total", time.Since(t0).Seconds(), conta, "rota", rota)
	})
}

type gravadorStatus struct {
	http.ResponseWriter
	status  int
	escrito bool
}

func (g *gravadorStatus) WriteHeader(s int) {
	if !g.escrito {
		g.status, g.escrito = s, true
	}
	g.ResponseWriter.WriteHeader(s)
}

func (g *gravadorStatus) Write(b []byte) (int, error) {
	g.escrito = true
	return g.ResponseWriter.Write(b)
}

// Flush mantém o streaming (MCP, SSE) através do gravador.
func (g *gravadorStatus) Flush() {
	g.escrito = true
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

func (g *gravadorStatus) Unwrap() http.ResponseWriter { return g.ResponseWriter }
