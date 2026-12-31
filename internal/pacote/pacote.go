// Package pacote monta e abre o backup que sai do servidor: um arquivo por
// conta, com a sessão e o mensagens.db comprimidos e cifrados para a chave
// pública dela, mais o hub.db sem nenhuma chave aberta. Quem lê o destino vê os
// e-mails das contas e mais nada; cada pacote só abre com a chave da conta.
package pacote

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const (
	// Extensao dos arquivos de conta: <id>.pacote.
	Extensao = ".pacote"
	// ArquivoHub é o hub.db do pacote.
	ArquivoHub = "hub.db"
	// Pronto é a pasta que a ferramenta de backup lê. Ela nunca é trocada, só o
	// que tem dentro: quem a monta num container não perde o inode.
	Pronto   = "pronto"
	montando = ".montando-"
)

// Bancos são os arquivos de uma conta que entram no pacote.
var Bancos = []string{sessoes.ArquivoSessao, mensagens.Arquivo}

// Resumo diz o que foi montado.
type Resumo struct {
	Contas int
	Bytes  int64
	// SemChave são as contas que ficaram de fora porque ainda não têm chave.
	SemChave []string
}

// Limpar esvazia a pasta pronta e tira sobras de uma montagem interrompida.
func Limpar(destino string) error {
	pronto := filepath.Join(destino, Pronto)
	if err := os.MkdirAll(pronto, 0o700); err != nil {
		return err
	}
	var errs []error
	for _, d := range []string{destino, pronto} {
		itens, err := os.ReadDir(d)
		if err != nil {
			return err
		}
		for _, it := range itens {
			if d == pronto || strings.HasPrefix(it.Name(), montando) {
				errs = append(errs, os.RemoveAll(filepath.Join(d, it.Name())))
			}
		}
	}
	return errors.Join(errs...)
}

// Vencer esvazia a pasta pronta se o que há nela tem mais que idade. O pacote só
// existe na janela do envio: se numa noite ele não for montado, a ferramenta
// acha a pasta vazia e acusa, em vez de mandar o de ontem.
func Vencer(destino string, idade time.Duration, agora time.Time) (bool, error) {
	itens, err := os.ReadDir(filepath.Join(destino, Pronto))
	if errors.Is(err, os.ErrNotExist) || err == nil && len(itens) == 0 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, it := range itens {
		if i, err := it.Info(); err == nil && agora.Sub(i.ModTime()) < idade {
			return false, nil
		}
	}
	return true, Limpar(destino)
}

// Montar troca o conteúdo da pasta pronta pelos pacotes da cópia que está em
// origem (hub.db e contas/<id>/*.db, como o backup deixa). Em erro a pasta
// pronta fica vazia.
func Montar(ctx context.Context, origem, destino string) (Resumo, error) {
	var r Resumo
	if err := Limpar(destino); err != nil {
		return r, err
	}
	tmp, err := os.MkdirTemp(destino, montando)
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(tmp)
	hub := filepath.Join(tmp, ArquivoHub)
	if err := copiarSemChaves(ctx, filepath.Join(origem, ArquivoHub), hub); err != nil {
		return r, fmt.Errorf("hub.db: %w", err)
	}
	publicas, err := chavesPublicas(ctx, hub)
	if err != nil {
		return r, err
	}
	contas, err := os.ReadDir(filepath.Join(origem, "contas"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	for _, c := range contas {
		if err := ctx.Err(); err != nil {
			return r, err
		}
		id := c.Name()
		if publicas[id] == nil {
			r.SemChave = append(r.SemChave, id)
			continue
		}
		if err := montarConta(filepath.Join(origem, "contas", id), filepath.Join(tmp, id+Extensao), publicas[id], id); err != nil {
			return r, fmt.Errorf("conta %s: %w", id, err)
		}
		r.Contas++
	}
	itens, err := os.ReadDir(tmp)
	if err != nil {
		return r, err
	}
	for _, it := range itens {
		i, err := it.Info()
		if err != nil {
			return r, err
		}
		r.Bytes += i.Size()
		if err := os.Rename(filepath.Join(tmp, it.Name()), filepath.Join(destino, Pronto, it.Name())); err != nil {
			return r, errors.Join(err, Limpar(destino))
		}
	}
	return r, nil
}

// copiarSemChaves copia o hub.db sem as privadas que a transição deixa abertas:
// com elas, quem lesse o destino abriria todos os pacotes.
func copiarSemChaves(ctx context.Context, origem, destino string) error {
	if err := copiarArquivo(origem, destino); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+destino+"?_pragma=secure_delete(1)&_pragma=journal_mode(DELETE)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tem, err := temTabela(ctx, db, "contas_chaves")
	if err != nil {
		return err
	}
	if tem {
		if _, err := db.ExecContext(ctx, `UPDATE contas_chaves SET privada = NULL`); err != nil {
			return err
		}
	}
	// O VACUUM reescreve o arquivo: nada do que foi apagado sobra nas páginas livres.
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	return db.Close()
}

func temTabela(ctx context.Context, db *sql.DB, nome string) (tem bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, nome).Scan(&tem)
	return
}

func chavesPublicas(ctx context.Context, hub string) (map[string][]byte, error) {
	db, err := sql.Open("sqlite", "file:"+hub)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	m := map[string][]byte{}
	if tem, err := temTabela(ctx, db, "contas_chaves"); err != nil || !tem {
		return m, err
	}
	rows, err := db.QueryContext(ctx, `SELECT conta_id, publica FROM contas_chaves`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var k []byte
		if err := rows.Scan(&id, &k); err != nil {
			return nil, err
		}
		m[id] = k
	}
	return m, rows.Err()
}

func copiarArquivo(origem, destino string) error {
	o, err := os.Open(origem)
	if err != nil {
		return err
	}
	defer o.Close()
	d, err := os.OpenFile(destino, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(d, o)
	return errors.Join(err, d.Close())
}

func montarConta(pasta, destino string, publica []byte, id string) (err error) {
	f, err := os.OpenFile(destino, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	e, err := cofre.NovoEscritorArquivo(f, publica, id, id+Extensao)
	if err != nil {
		return err
	}
	// Rápido: conteúdo já cifrado não comprime, e o servidor é compartilhado.
	z, err := gzip.NewWriterLevel(e, gzip.BestSpeed)
	if err != nil {
		return err
	}
	t := tar.NewWriter(z)
	for _, nome := range Bancos {
		if err := porNoTar(t, filepath.Join(pasta, nome), nome); err != nil {
			return err
		}
	}
	if err := errors.Join(t.Close(), z.Close(), e.Close()); err != nil {
		return err
	}
	return f.Sync()
}

func porNoTar(t *tar.Writer, caminho, nome string) error {
	f, err := os.Open(caminho)
	if errors.Is(err, os.ErrNotExist) {
		return nil // conta que nunca pareou não tem sessão
	}
	if err != nil {
		return err
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil {
		return err
	}
	if err := t.WriteHeader(&tar.Header{Name: nome, Mode: 0o600, Size: i.Size(), ModTime: i.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(t, f)
	return err
}

// Abrir desfaz o pacote de uma conta em pasta, com a chave privada dela, e
// confere cada banco. Só cria os arquivos dos bancos.
func Abrir(ctx context.Context, caminho, id string, privada []byte, pasta string) (err error) {
	f, err := os.Open(caminho)
	if err != nil {
		return err
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil {
		return err
	}
	chave, err := cofre.ChaveDoArquivo(f, privada, id)
	if err != nil {
		return err
	}
	l, err := cofre.AbrirArquivo(f, i.Size(), chave)
	if err != nil {
		return err
	}
	z, err := gzip.NewReader(l)
	if err != nil {
		return err
	}
	t := tar.NewReader(z)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !slices.Contains(Bancos, h.Name) {
			return fmt.Errorf("pacote com arquivo inesperado")
		}
		destino := filepath.Join(pasta, h.Name)
		if err := escreverNovo(destino, t); err != nil {
			return err
		}
		if err := integro(ctx, destino); err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
	}
}

func escreverNovo(destino string, r io.Reader) error {
	d, err := os.OpenFile(destino, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(d, r)
	return errors.Join(err, d.Sync(), d.Close())
}

func integro(ctx context.Context, caminho string) error {
	db, err := sql.Open("sqlite", "file:"+caminho+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var s string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&s); err != nil {
		return err
	}
	if s != "ok" {
		return errors.New("banco não íntegro")
	}
	return nil
}
