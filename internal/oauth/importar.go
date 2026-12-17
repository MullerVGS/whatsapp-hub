package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

// Importados conta o que ImportarOAuthJSON gravou. JaImportado diz que a
// conta já tinha OAuth (importado antes ou emitido pelo hub) e nada foi gravado.
type Importados struct {
	Clientes, Acessos, Refreshes, Vencidos int
	JaImportado                            bool
}

// ErrTokenDeOutraConta: um token do oauth.json já está no hub preso a outra
// conta (oauth.json da instância errada ou --email trocado).
var ErrTokenDeOutraConta = errors.New("token do oauth.json já pertence a outra conta")

type tokenFork struct {
	ClientID  string   `json:"client_id"`
	Scopes    []string `json:"scopes"`
	Resource  *string  `json:"resource"`
	ExpiresAt *float64 `json:"expires_at"`
}

// ImportarOAuthJSON lê o oauth.json de uma instância do fork e grava clientes
// (mesmo client_id e segredo) e tokens (mesmo hash) presos à conta dada. Os
// tokens vencidos ficam de fora. Entra uma vez por conta, numa transação: se a
// conta já foi importada ou já tem token, não grava nada (um token revogado ou
// renovado depois da virada nunca volta). Cliente que já existe fica como
// está, e token que já existe noutra conta aborta tudo com ErrTokenDeOutraConta.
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return n, err
	}
	defer tx.Rollback()
	var ja int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM oauth_importacoes WHERE conta_id = ?)
		OR EXISTS (SELECT 1 FROM oauth_tokens WHERE conta_id = ?)`, contaID, contaID).Scan(&ja); err != nil {
		return n, err
	}
	if ja == 1 {
		return Importados{JaImportado: true}, nil
	}
	agora := time.Now()
	for id, raw := range dados.Clients {
		var c Cliente
		if err := json.Unmarshal(raw, &c); err != nil {
			return Importados{}, fmt.Errorf("cliente %s: %w", id, err)
		}
		if c.ClientID == "" {
			c.ClientID = id
		}
		segredo := ""
		if c.ClientSecret != "" {
			segredo = Hash(c.ClientSecret)
		}
		c.ClientSecret = ""
		meta, err := json.Marshal(c)
		if err != nil {
			return Importados{}, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO oauth_clientes (client_id, segredo_hash, metadados, criado_em)
			VALUES (?, NULLIF(?, ''), ?, ?) ON CONFLICT(client_id) DO NOTHING`, c.ClientID, segredo, string(meta), agora.Unix())
		if err != nil {
			return Importados{}, fmt.Errorf("cliente %s: %w", id, err)
		}
		if k, _ := res.RowsAffected(); k == 1 {
			n.Clientes++
		}
	}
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
			escopos := t.Scopes
			if len(escopos) == 0 {
				escopos = []string{Escopo}
			}
			resource := ""
			if t.Resource != nil {
				resource = *t.Resource
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens (hash, tipo, conta_id, client_id, escopos, resource, expira_em)
				VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?) ON CONFLICT(hash) DO NOTHING`,
				hash, tipo, contaID, t.ClientID, strings.Join(escopos, " "), resource, expira.Unix())
			if err != nil {
				return Importados{}, fmt.Errorf("token %s: %w", tipo, err)
			}
			if k, _ := res.RowsAffected(); k == 0 {
				return Importados{}, ErrTokenDeOutraConta
			}
			if tipo == "access" {
				n.Acessos++
			} else {
				n.Refreshes++
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_importacoes (conta_id, em) VALUES (?, ?)`, contaID, agora.Unix()); err != nil {
		return Importados{}, err
	}
	if err := tx.Commit(); err != nil {
		return Importados{}, err
	}
	return n, nil
}
