package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"time"
)

// Importados conta o que ImportarOAuthJSON gravou.
type Importados struct {
	Clientes, Acessos, Refreshes, Vencidos int
}

type tokenFork struct {
	ClientID  string   `json:"client_id"`
	Scopes    []string `json:"scopes"`
	Resource  *string  `json:"resource"`
	ExpiresAt *float64 `json:"expires_at"`
}

// ImportarOAuthJSON lê o oauth.json de uma instância do fork e grava clientes
// (mesmo client_id e segredo) e tokens (mesmo hash) presos à conta dada. Os
// tokens vencidos ficam de fora. Pode rodar de novo: regrava o que já existe.
func (s *Servico) ImportarOAuthJSON(ctx context.Context, contaID string, r io.Reader) (Importados, error) {
	var dados struct {
		Clients map[string]json.RawMessage `json:"clients"`
		Access  map[string]tokenFork       `json:"access"`
		Refresh map[string]tokenFork       `json:"refresh"`
	}
	var n Importados
	if err := json.NewDecoder(r).Decode(&dados); err != nil {
		return n, fmt.Errorf("oauth.json: %w", err)
	}
	for id, raw := range dados.Clients {
		var c Cliente
		if err := json.Unmarshal(raw, &c); err != nil {
			return n, fmt.Errorf("cliente %s: %w", id, err)
		}
		if c.ClientID == "" {
			c.ClientID = id
		}
		if err := s.GravarCliente(ctx, c); err != nil {
			return n, fmt.Errorf("cliente %s: %w", id, err)
		}
		n.Clientes++
	}
	agora := time.Now()
	for tipo, m := range map[string]map[string]tokenFork{"access": dados.Access, "refresh": dados.Refresh} {
		for hash, t := range m {
			expira := agora.Add(DuracaoRefreshPadrao)
			if t.ExpiresAt != nil {
				expira = time.Unix(int64(math.Floor(*t.ExpiresAt)), 0)
			}
			if !expira.After(agora) {
				n.Vencidos++
				continue
			}
			tok := Token{Hash: hash, Tipo: tipo, ContaID: contaID, ClientID: t.ClientID, Escopos: t.Scopes, ExpiraEm: expira}
			if t.Resource != nil {
				tok.Resource = *t.Resource
			}
			if len(tok.Escopos) == 0 {
				tok.Escopos = []string{Escopo}
			}
			if err := s.GravarToken(ctx, tok); err != nil {
				return n, fmt.Errorf("token %s: %w", tipo, err)
			}
			if tipo == "access" {
				n.Acessos++
			} else {
				n.Refreshes++
			}
		}
	}
	return n, nil
}
