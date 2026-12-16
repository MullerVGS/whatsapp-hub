// Package painel serve a página do dono da conta.
//
// O painel só é alcançável atrás do SSO do Pangolin, que injeta o cabeçalho
// Remote-Email; é nele que a conta é identificada. Nenhuma rota pública pode
// confiar nesse cabeçalho.
package painel

import (
	"embed"
	"html/template"
	"log/slog"
	"net/http"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

//go:embed modelos/*.html
var arquivos embed.FS

var modelos = template.Must(template.ParseFS(arquivos, "modelos/*.html"))

// CabecalhoEmail é o cabeçalho que o SSO preenche com o e-mail de quem entrou.
const CabecalhoEmail = "Remote-Email"

// Painel atende as páginas do dono da conta.
type Painel struct {
	Contas *contas.Store
	Log    *slog.Logger
}

// Inicio mostra a página principal, criando a conta no primeiro acesso.
func (p *Painel) Inicio(w http.ResponseWriter, r *http.Request) {
	email := r.Header.Get(CabecalhoEmail)
	if email == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Acesso restrito.\n"))
		return
	}
	conta, err := p.Contas.ObterOuCriar(r.Context(), email)
	if err != nil {
		p.Log.Error("obter conta", "erro", err)
		http.Error(w, "Erro interno.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := modelos.ExecuteTemplate(w, "inicio.html", conta); err != nil {
		p.Log.Error("renderizar início", "erro", err)
	}
}
