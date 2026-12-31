package oauth

// Conectores: os clientes OAuth que têm acesso a uma conta, para o painel
// listar ("Com acesso" em Agentes) e revogar.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// usoACada limita a gravação de "usado em" a uma por conta e cliente nesse
// intervalo: o MCP verifica o token a cada pedido.
const usoACada = time.Minute

// schemaAutorizacoes guarda quando o dono autorizou cada cliente e quando o
// cliente usou o acesso pela última vez. Tokens importados do fork não têm a
// data da autorização (fica NULL até o dono autorizar de novo).
const schemaAutorizacoes = `
CREATE TABLE IF NOT EXISTS oauth_autorizacoes (
	conta_id TEXT NOT NULL REFERENCES contas(id) ON DELETE CASCADE,
	client_id TEXT NOT NULL,
	autorizado_em INTEGER,
	usado_em INTEGER,
	PRIMARY KEY (conta_id, client_id)
);
`

// Conector é um cliente OAuth com token vigente (de acesso ou de refresh)
// numa conta.
type Conector struct {
	ClientID string
	// Nome é o client_name do registro (DCR); vazio se o cliente não mandou.
	Nome string
	// Site é o host do primeiro redirect URI registrado (claude.ai, chatgpt.com).
	Site string
	// AutorizadoEm é quando o dono aprovou no consentimento; zero se não se
	// sabe (token importado do fork).
	AutorizadoEm time.Time
	// UsadoEm é o último pedido com um token de acesso dele; zero se nunca.
	UsadoEm time.Time
}

// URLPublica é o endereço principal do serviço (PUBLIC_URL), sem barra no fim.
func (s *Servico) URLPublica() string { return s.bases[0].String() }

// Conectores lista os clientes com token vigente na conta, do uso mais
// recente ao mais antigo.
func (s *Servico) Conectores(ctx context.Context, contaID string) ([]Conector, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.client_id, COALESCE(c.metadados, ''), a.autorizado_em, a.usado_em
		FROM (SELECT DISTINCT client_id FROM oauth_tokens WHERE conta_id = ? AND expira_em > ?) t
		LEFT JOIN oauth_clientes c ON c.client_id = t.client_id
		LEFT JOIN oauth_autorizacoes a ON a.conta_id = ? AND a.client_id = t.client_id
		ORDER BY COALESCE(a.usado_em, 0) DESC, COALESCE(a.autorizado_em, 0) DESC, t.client_id`,
		contaID, time.Now().Unix(), contaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []Conector
	for rows.Next() {
		var c Conector
		var meta string
		var autorizado, usado sql.NullInt64
		if err := rows.Scan(&c.ClientID, &meta, &autorizado, &usado); err != nil {
			return nil, err
		}
		if meta != "" {
			var cli Cliente
			if err := json.Unmarshal([]byte(meta), &cli); err == nil {
				c.Nome = cli.ClientName
				if len(cli.RedirectURIs) > 0 {
					if u, err := url.Parse(cli.RedirectURIs[0]); err == nil {
						c.Site = u.Hostname()
					}
				}
			}
		}
		if autorizado.Valid {
			c.AutorizadoEm = time.Unix(autorizado.Int64, 0)
		}
		if usado.Valid {
			c.UsadoEm = time.Unix(usado.Int64, 0)
		}
		lista = append(lista, c)
	}
	return lista, rows.Err()
}

// RevogarConector corta o acesso do cliente à conta na hora: apaga os tokens
// de acesso e de refresh dele nessa conta, a autorização guardada e os
// códigos ainda não trocados. O próximo pedido com o token dá 401. Devolve
// false se o cliente não tinha nada na conta.
func (s *Servico) RevogarConector(ctx context.Context, contaID, clientID string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE conta_id = ? AND client_id = ?`, contaID, clientID)
	if err != nil {
		return false, fmt.Errorf("revogar tokens: %w", err)
	}
	n, _ := r.RowsAffected()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_autorizacoes WHERE conta_id = ? AND client_id = ?`, contaID, clientID); err != nil {
		return n > 0, fmt.Errorf("apagar autorização: %w", err)
	}
	s.esquecerCodigos(func(c codigo) bool { return c.contaID == contaID && c.clientID == clientID })
	s.esquecerUso(contaID, clientID)
	if n > 0 {
		s.log.Info("oauth: conector revogado pelo painel", "conta", contaID, "client_id", clientID)
	}
	return n > 0, nil
}

// ApagarConta apaga tudo que o OAuth guarda da conta: tokens, autorizações,
// códigos e pedidos abertos. Os clientes registrados (DCR) ficam, porque não
// são de uma conta só.
func (s *Servico) ApagarConta(ctx context.Context, conta string, email string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE conta_id = ?`, conta); err != nil {
		return fmt.Errorf("apagar tokens: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_autorizacoes WHERE conta_id = ?`, conta); err != nil {
		return fmt.Errorf("apagar autorizações: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM contas_chaves WHERE conta_id = ?`, conta); err != nil {
		return fmt.Errorf("apagar a chave: %w", err)
	}
	s.esquecerCodigos(func(c codigo) bool { return c.contaID == conta })
	s.mu.Lock()
	for k, e := range s.entradas {
		if e.contaID == conta {
			delete(s.entradas, k)
		}
	}
	for k, p := range s.pedidos {
		if p.email == email {
			delete(s.pedidos, k)
		}
	}
	for k := range s.usos {
		if k.conta == conta {
			delete(s.usos, k)
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Servico) esquecerCodigos(apagar func(codigo) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, c := range s.codigos {
		if apagar(c) {
			delete(s.codigos, k)
		}
	}
}

// marcarAutorizado grava a data da aprovação no consentimento.
func (s *Servico) marcarAutorizado(ctx context.Context, contaID, clientID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_autorizacoes (conta_id, client_id, autorizado_em) VALUES (?, ?, ?)
		ON CONFLICT(conta_id, client_id) DO UPDATE SET autorizado_em = excluded.autorizado_em`,
		contaID, clientID, time.Now().Unix())
	return err
}

type chaveUso struct{ conta, cliente string }

// marcarUso grava o uso do token de acesso, no máximo uma vez por usoACada
// para cada conta e cliente.
func (s *Servico) marcarUso(ctx context.Context, contaID, clientID string) {
	agora := time.Now()
	k := chaveUso{contaID, clientID}
	s.mu.Lock()
	if ultimo, ok := s.usos[k]; ok && agora.Sub(ultimo) < usoACada {
		s.mu.Unlock()
		return
	}
	s.usos[k] = agora
	s.mu.Unlock()
	if _, err := s.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO oauth_autorizacoes (conta_id, client_id, usado_em) VALUES (?, ?, ?)
		ON CONFLICT(conta_id, client_id) DO UPDATE SET usado_em = excluded.usado_em`,
		contaID, clientID, agora.Unix()); err != nil {
		s.log.Warn("oauth: guardar uso do token", "conta", contaID, "client_id", clientID, "erro", err)
	}
}

func (s *Servico) esquecerUso(contaID, clientID string) {
	s.mu.Lock()
	delete(s.usos, chaveUso{contaID, clientID})
	s.mu.Unlock()
}
