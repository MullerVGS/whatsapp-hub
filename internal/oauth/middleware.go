package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// ErrTokenInvalido é devolvido por Verificar para token ausente, desconhecido,
// vencido ou revogado.
var ErrTokenInvalido = errors.New("token inválido")

// Acesso é o que um token de acesso válido autoriza: a conta e o cliente OAuth.
type Acesso struct {
	Conta     contas.Conta
	ClienteID string
	Escopos   []string
	ExpiraEm  time.Time
	// Privada abre os dados da conta e vive só durante o pedido; nil se a
	// conta ainda não tem chave.
	Privada []byte
}

type chaveAcesso struct{}

// AcessoDe devolve o Acesso que Exigir pôs no contexto.
func AcessoDe(ctx context.Context) (Acesso, bool) {
	a, ok := ctx.Value(chaveAcesso{}).(Acesso)
	return a, ok
}

// Verificar resolve um token de acesso (sem o prefixo "Bearer ") na conta e
// no cliente que ele autoriza.
func (s *Servico) Verificar(ctx context.Context, token string) (Acesso, error) {
	if token == "" {
		return Acesso{}, ErrTokenInvalido
	}
	t, err := s.tokenValido(ctx, "access", token)
	if err != nil {
		return Acesso{}, err
	}
	if t == nil {
		return Acesso{}, ErrTokenInvalido
	}
	var c contas.Conta
	err = s.db.QueryRowContext(ctx, `SELECT id, email, criada_em FROM contas WHERE id = ?`, t.ContaID).
		Scan(&c.ID, &c.Email, &c.CriadaEm)
	if errors.Is(err, sql.ErrNoRows) {
		return Acesso{}, ErrTokenInvalido
	}
	if err != nil {
		return Acesso{}, fmt.Errorf("ler conta do token: %w", err)
	}
	privada, err := s.privadaDoToken(ctx, t, token)
	if errors.Is(err, ErrSemChave) {
		return Acesso{}, ErrTokenInvalido
	}
	if err != nil {
		return Acesso{}, fmt.Errorf("abrir a chave da conta: %w", err)
	}
	if s.Restauro != nil {
		s.Restauro.Chave(ctx, c.ID, privada)
	}
	if err := s.primeiroUso(ctx, t); err != nil {
		return Acesso{}, fmt.Errorf("aposentar o refresh anterior: %w", err)
	}
	return Acesso{Conta: c, ClienteID: t.ClientID, Escopos: t.Escopos, ExpiraEm: t.ExpiraEm, Privada: privada}, nil
}

// Exigir protege um handler: com Authorization: Bearer válido e escopo mcp,
// segue com o Acesso no contexto (AcessoDe); senão responde 401 (ou 403 sem o
// escopo) com WWW-Authenticate apontando para os metadados do recurso.
func (s *Servico) Exigir(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if campos := strings.Fields(r.Header.Get("Authorization")); len(campos) == 2 && strings.EqualFold(campos[0], "bearer") {
			token = campos[1]
		}
		a, err := s.Verificar(r.Context(), token)
		switch {
		case errors.Is(err, ErrTokenInvalido):
			s.recusarToken(w, r, http.StatusUnauthorized, "invalid_token", "Authentication required")
			return
		case err != nil:
			s.log.Error("oauth: verificar token", "erro", err)
			http.Error(w, "Erro interno.", http.StatusInternalServerError)
			return
		case !slices.Contains(a.Escopos, Escopo):
			s.recusarToken(w, r, http.StatusForbidden, "insufficient_scope", "Required scope: "+Escopo)
			return
		}
		s.marcarUso(r.Context(), a.Conta.ID, a.ClienteID)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), chaveAcesso{}, a)))
	})
}

// URLMetadadosRecurso é o endereço anunciado no WWW-Authenticate.
func (s *Servico) URLMetadadosRecurso(r *http.Request) string {
	return s.base(r) + "/.well-known/oauth-protected-resource" + CaminhoRecurso
}

func (s *Servico) recusarToken(w http.ResponseWriter, r *http.Request, status int, codigo, desc string) {
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error=%q, error_description=%q, resource_metadata=%q`,
		codigo, desc, s.URLMetadadosRecurso(r)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(erroOAuth{codigo, desc})
}
