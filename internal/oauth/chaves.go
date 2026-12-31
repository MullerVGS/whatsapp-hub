package oauth

// Chave de cada conta: um par X25519 (pacote cofre). A privada fica trancada
// em cada token vigente (oauth_tokens.caixa) e selada para a pessoa dona da
// conta no provedor de login (contas_chaves.selo), que é como ela reconecta.
//
// Transição: o hub só guarda o hash dos tokens emitidos antes da chave, então
// não consegue trancar a privada neles. Conta que já tinha conector mantém a
// privada aberta (contas_chaves.privada) até EncerrarTransicao, e cada
// conector ganha a dele na próxima renovação.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
)

const schemaChaves = `
CREATE TABLE IF NOT EXISTS contas_chaves (
	conta_id TEXT PRIMARY KEY REFERENCES contas(id) ON DELETE CASCADE,
	publica BLOB NOT NULL,
	privada BLOB,
	pessoa TEXT NOT NULL UNIQUE,
	selo BLOB NOT NULL,
	criada_em INTEGER NOT NULL
);
`

var (
	// ErrSemPessoa: o provedor de login não conhece nenhum e-mail da conta.
	ErrSemPessoa = errors.New("nenhum e-mail da conta existe no provedor de login")
	// ErrOutraPessoa: a conta já é de outra pessoa do provedor de login.
	ErrOutraPessoa = errors.New("a conta é de outra pessoa")
	// ErrSemChave: a conta tem chave e este token não a abre.
	ErrSemChave = errors.New("o token não abre a chave da conta")
	// ErrSemConta: não há o que encerrar, porque a conta ainda não tem chave.
	ErrSemConta = errors.New("a conta ainda não tem chave")
)

type chaveDaConta struct {
	publica, privada, selo []byte
	pessoa                 string
}

func migrarTokens(db *sql.DB) error {
	for _, c := range []string{"caixa BLOB", "anterior TEXT"} {
		nome, _, _ := bytes.Cut([]byte(c), []byte(" "))
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('oauth_tokens') WHERE name = ?`, string(nome)).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE oauth_tokens ADD COLUMN ` + c); err != nil {
				return err
			}
		}
	}
	return nil
}

// chave devolve a chave da conta; nil se ela ainda não tem.
func (s *Servico) chave(ctx context.Context, contaID string) (*chaveDaConta, error) {
	var k chaveDaConta
	err := s.db.QueryRowContext(ctx, `SELECT publica, privada, pessoa, selo FROM contas_chaves WHERE conta_id = ?`, contaID).
		Scan(&k.publica, &k.privada, &k.pessoa, &k.selo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// abre diz se a privada é mesmo a da conta.
func (k *chaveDaConta) abre(privada []byte) bool {
	p, err := cofre.Publica(privada)
	return err == nil && bytes.Equal(p, k.publica)
}

// privadaDoToken abre a chave da conta com o token cru. Devolve nil sem erro
// se a conta ainda não tem chave.
func (s *Servico) privadaDoToken(ctx context.Context, t *Token, cru string) ([]byte, error) {
	k, err := s.chave(ctx, t.ContaID)
	if err != nil || k == nil {
		return nil, err
	}
	if len(t.caixa) > 0 {
		if p, err := cofre.Destrancar(cru, t.ContaID, t.caixa); err == nil && k.abre(p) {
			return p, nil
		}
		return nil, ErrSemChave
	}
	if len(k.privada) > 0 {
		return k.privada, nil
	}
	return nil, ErrSemChave
}

// GarantirChave cria a chave da conta, se ela não tem, selada para a pessoa
// que o provedor de login conhece por um dos e-mails dela. A pessoa não
// participa. Devolve se criou.
func (s *Servico) GarantirChave(ctx context.Context, c contas.Conta) (bool, error) {
	if s.identidade == nil {
		return false, nil
	}
	if k, err := s.chave(ctx, c.ID); err != nil || k != nil {
		return false, err
	}
	emails, err := s.contas.Emails(ctx, c)
	if err != nil {
		return false, err
	}
	for _, e := range emails {
		id, publica, err := s.identidade.ChavePublica(ctx, e)
		if errors.Is(err, identidade.ErrDesconhecida) {
			continue
		}
		if err != nil {
			return false, err
		}
		return true, s.criarChave(ctx, c.ID, id, publica)
	}
	return false, ErrSemPessoa
}

func (s *Servico) criarChave(ctx context.Context, contaID, pessoa string, pessoaPublica []byte) error {
	par, err := cofre.Novo()
	if err != nil {
		return err
	}
	selo, err := cofre.Selar(pessoaPublica, contaID, par.Privada)
	if err != nil {
		return err
	}
	// Numa instrução só: a privada fica aberta apenas se já havia conector.
	_, err = s.db.ExecContext(ctx, `INSERT INTO contas_chaves (conta_id, publica, privada, pessoa, selo, criada_em)
		VALUES (?, ?, CASE WHEN EXISTS (SELECT 1 FROM oauth_tokens WHERE conta_id = ? AND expira_em > ?) THEN ? END, ?, ?, ?)
		ON CONFLICT(conta_id) DO NOTHING`,
		contaID, par.Publica, contaID, time.Now().Unix(), par.Privada, pessoa, selo, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("guardar a chave da conta: %w", err)
	}
	s.log.Info("oauth: chave da conta criada", "conta", contaID)
	return nil
}

// ChaveDaConta devolve a pública da conta e, enquanto a transição dela não
// acaba, a privada. Nil, nil se a conta ainda não tem chave.
func (s *Servico) ChaveDaConta(ctx context.Context, contaID string) (publica, privada []byte, err error) {
	k, err := s.chave(ctx, contaID)
	if err != nil || k == nil {
		return nil, nil, err
	}
	return k.publica, k.privada, nil
}

// SemChave conta os conectores vigentes que ainda não têm a chave da conta: os
// que EncerrarTransicao cortaria. usado é o último uso do mais recente deles.
func (s *Servico) SemChave(ctx context.Context, contaID string) (n int, usado time.Time, err error) {
	var em sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), MAX(a.usado_em) FROM (
			SELECT client_id FROM oauth_tokens WHERE conta_id = ? AND expira_em > ? GROUP BY client_id HAVING SUM(caixa IS NOT NULL) = 0
		) t LEFT JOIN oauth_autorizacoes a ON a.conta_id = ? AND a.client_id = t.client_id`,
		contaID, time.Now().Unix(), contaID).Scan(&n, &em)
	if em.Valid {
		usado = time.Unix(em.Int64, 0)
	}
	return n, usado, err
}

// GarantirChaves cria a chave de todas as contas que ainda não têm.
func (s *Servico) GarantirChaves(ctx context.Context) {
	if s.identidade == nil {
		return
	}
	lista, err := s.contas.Listar(ctx)
	if err != nil {
		s.log.Warn("oauth: chaves das contas", "erro", err)
		return
	}
	for _, c := range lista {
		if _, err := s.GarantirChave(ctx, c); errors.Is(err, ErrSemPessoa) {
			s.log.Debug("oauth: conta sem pessoa no provedor de login", "conta", c.ID)
		} else if err != nil && ctx.Err() == nil {
			s.log.Warn("oauth: chave da conta", "conta", c.ID, "erro", err)
		}
	}
}

// RodarChaves chama GarantirChaves já e a cada intervalo, até ctx acabar.
func (s *Servico) RodarChaves(ctx context.Context, cada time.Duration) {
	t := time.NewTicker(cada)
	defer t.Stop()
	for {
		s.GarantirChaves(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// contaDaPessoa acha pelo provedor de login a conta de um e-mail que o hub
// não conhece: a pessoa é a mesma e o e-mail dela mudou.
func (s *Servico) contaDaPessoa(ctx context.Context, email string) (string, error) {
	id, _, err := s.identidade.ChavePublica(ctx, email)
	if errors.Is(err, identidade.ErrDesconhecida) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var conta string
	err = s.db.QueryRowContext(ctx, `SELECT conta_id FROM contas_chaves WHERE pessoa = ?`, id).Scan(&conta)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return conta, err
}

// abrirComPessoa abre a chave da conta com quem acabou de entrar, criando-a
// se a conta não tem. A primeira pessoa vira a dona e não é trocada.
func (s *Servico) abrirComPessoa(ctx context.Context, c contas.Conta, p identidade.Pessoa) ([]byte, error) {
	k, err := s.chave(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if k == nil {
		emails, err := s.contas.Emails(ctx, c)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(emails, p.Email) {
			return nil, ErrOutraPessoa
		}
		if err := s.criarChave(ctx, c.ID, p.ID, p.Publica); err != nil {
			return nil, err
		}
		if k, err = s.chave(ctx, c.ID); err != nil || k == nil {
			return nil, errors.Join(err, ErrSemChave)
		}
	}
	if k.pessoa != p.ID {
		return nil, ErrOutraPessoa
	}
	privada, err := cofre.AbrirSelo(p.Privada, c.ID, k.selo)
	if err != nil {
		return nil, err
	}
	if !k.abre(privada) {
		return nil, ErrSemChave
	}
	return privada, nil
}

// EncerrarTransicao apaga a privada aberta da conta. Os conectores que ainda
// não têm a deles perdem o acesso e precisam reconectar; devolve quais.
func (s *Servico) EncerrarTransicao(ctx context.Context, contaID string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var ha int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contas_chaves WHERE conta_id = ?`, contaID).Scan(&ha); err != nil {
		return nil, err
	}
	if ha == 0 {
		return nil, ErrSemConta
	}
	rows, err := tx.QueryContext(ctx, `SELECT client_id FROM oauth_tokens WHERE conta_id = ? AND expira_em > ?
		GROUP BY client_id HAVING SUM(caixa IS NOT NULL) = 0 ORDER BY client_id`, contaID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	var cortados []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return nil, err
		}
		cortados = append(cortados, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE conta_id = ? AND caixa IS NULL`, contaID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE contas_chaves SET privada = NULL WHERE conta_id = ?`, contaID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// secure_delete zera o que saiu do banco; falta tirar a privada do WAL.
	var ocupado, a, b int
	if err := s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&ocupado, &a, &b); err != nil {
		return cortados, err
	}
	if ocupado != 0 {
		return cortados, errors.New("a chave saiu do banco, mas o WAL está em uso: rode de novo")
	}
	s.log.Info("oauth: transição da chave encerrada", "conta", contaID, "conectores_cortados", len(cortados))
	return cortados, nil
}
