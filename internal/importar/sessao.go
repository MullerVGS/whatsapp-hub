package importar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"

	_ "modernc.org/sqlite"
)

// ErrOutraSessao: a conta já tem outro dispositivo pareado; a importação não o troca.
var ErrOutraSessao = errors.New("a conta já tem outra sessão pareada; desparear antes de importar")

// identidade é o que o store do fork diz sobre a conta.
type identidade struct {
	dispositivo types.JID
	lid         types.JID
	// lidParaPN vai do usuário LID ao usuário telefone.
	lidParaPN map[string]string
	// telefones são os usuários telefone do mapa LID.
	telefones map[string]bool
	// servidorDoContato vai do usuário ao servidor com que aparece nos contatos.
	servidorDoContato map[string]string
}

// instantaneo copia o arquivo de origem (com o -wal ou o -journal, se houver)
// para dir e devolve o caminho da cópia. O SQLite nunca abre a origem: mesmo
// só para leitura, ele criaria -wal e -shm ao lado dela.
func instantaneo(origem, dir string) (string, error) {
	destino := filepath.Join(dir, filepath.Base(origem))
	for _, suf := range []string{"", "-wal", "-journal"} {
		if err := copiarArquivo(origem+suf, destino+suf); err != nil {
			if suf != "" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", err
		}
	}
	return destino, nil
}

func copiarArquivo(de, para string) error {
	in, err := os.Open(de)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(para, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// abrir abre um SQLite que a importação só lê (uma cópia de trabalho ou o
// sessão.db da conta).
func abrir(arquivo string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+arquivo+"?_pragma=busy_timeout(15000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func temTabela(ctx context.Context, db *sql.DB, nome string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, nome).Scan(&n)
	return n > 0, err
}

// lerIdentidade lê o dispositivo, o mapa LID e os servidores dos contatos da
// cópia do store do fork.
func lerIdentidade(ctx context.Context, arquivo string) (identidade, error) {
	id := identidade{lidParaPN: map[string]string{}, telefones: map[string]bool{}, servidorDoContato: map[string]string{}}
	db, err := abrir(arquivo)
	if err != nil {
		return id, err
	}
	defer db.Close()

	jid, lid, n, err := dispositivoDe(ctx, db)
	if err != nil {
		return id, err
	}
	switch {
	case n == 0:
		return id, fmt.Errorf("%s não tem dispositivo pareado", filepath.Base(arquivo))
	case n > 1:
		return id, fmt.Errorf("%s tem %d dispositivos; esperado um", filepath.Base(arquivo), n)
	}
	if id.dispositivo, err = types.ParseJID(jid); err != nil {
		return id, fmt.Errorf("dispositivo %q: %w", jid, err)
	}
	if lid != "" {
		id.lid, _ = types.ParseJID(lid)
	}

	if ok, err := temTabela(ctx, db, "whatsmeow_lid_map"); err != nil {
		return id, err
	} else if ok {
		rows, err := db.QueryContext(ctx, `SELECT lid, pn FROM whatsmeow_lid_map`)
		if err != nil {
			return id, err
		}
		for rows.Next() {
			var l, p string
			if err := rows.Scan(&l, &p); err != nil {
				rows.Close()
				return id, err
			}
			id.lidParaPN[l] = p
			id.telefones[p] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return id, err
		}
	}

	if ok, err := temTabela(ctx, db, "whatsmeow_contacts"); err != nil {
		return id, err
	} else if ok {
		rows, err := db.QueryContext(ctx, `SELECT DISTINCT their_jid FROM whatsmeow_contacts`)
		if err != nil {
			return id, err
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return id, err
			}
			if j, err := types.ParseJID(s); err == nil && j.User != "" {
				id.servidorDoContato[j.User] = j.Server
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return id, err
		}
	}
	return id, nil
}

// dispositivoDe devolve o JID e o LID do primeiro dispositivo e quantos há.
func dispositivoDe(ctx context.Context, db *sql.DB) (jid, lid string, n int, err error) {
	ok, err := temTabela(ctx, db, "whatsmeow_device")
	if err != nil || !ok {
		return "", "", 0, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM whatsmeow_device`).Scan(&n); err != nil || n == 0 {
		return "", "", n, err
	}
	var l sql.NullString
	err = db.QueryRowContext(ctx, `SELECT jid, lid FROM whatsmeow_device ORDER BY jid LIMIT 1`).Scan(&jid, &l)
	return jid, l.String, n, err
}

// copiarSessao copia a cópia de trabalho do store do fork para o sessão.db da pasta. Se a pasta já
// tem a sessão do mesmo dispositivo, não faz nada; se tem um store vazio
// (aberto pelo painel sem parear), troca; se tem outro dispositivo, recusa.
func copiarSessao(ctx context.Context, origem, pasta string, id identidade) (string, error) {
	destino := filepath.Join(pasta, sessoes.ArquivoSessao)
	if _, err := os.Stat(destino); err == nil {
		atual, err := dispositivoNoArquivo(ctx, destino)
		if err != nil {
			return "", fmt.Errorf("ler %s atual: %w", sessoes.ArquivoSessao, err)
		}
		switch atual {
		case id.dispositivo.String():
			return "já estava", nil
		case "":
			for _, f := range []string{destino, destino + "-wal", destino + "-shm"} {
				if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
					return "", err
				}
			}
		default:
			return "", ErrOutraSessao
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	tmp := filepath.Join(pasta, ".sessão-importando.db")
	for _, f := range []string{tmp, tmp + "-journal"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	src, err := abrir(origem)
	if err != nil {
		return "", err
	}
	// VACUUM INTO tira uma cópia consistente sem escrever na origem.
	_, err = src.ExecContext(ctx, `VACUUM INTO ?`, tmp)
	src.Close()
	if err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("copiar o store: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := validarSessao(ctx, tmp, id); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, destino); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if d, err := os.Open(pasta); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return "copiada", nil
}

// dispositivoNoArquivo devolve o JID do dispositivo guardado no store ("" se não há).
func dispositivoNoArquivo(ctx context.Context, arquivo string) (string, error) {
	db, err := abrir(arquivo)
	if err != nil {
		return "", err
	}
	defer db.Close()
	jid, _, _, err := dispositivoDe(ctx, db)
	return jid, err
}

// validarSessao roda as migrações do sqlstore do hub sobre a cópia e confere
// que o dispositivo carrega com a mesma identidade.
func validarSessao(ctx context.Context, arquivo string, id identidade) error {
	db, err := sql.Open("sqlite", "file:"+arquivo+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	container := sqlstore.NewWithDB(db, "sqlite3", waLog.Noop)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := container.Upgrade(ctx); err != nil {
		return fmt.Errorf("migrar o store para a versão do hub: %w", err)
	}
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("carregar o dispositivo: %w", err)
	}
	if dev.ID == nil || *dev.ID != id.dispositivo {
		return fmt.Errorf("o dispositivo não carregou da cópia")
	}
	if !id.lid.IsEmpty() && dev.LID != id.lid {
		return fmt.Errorf("o LID do dispositivo mudou na cópia")
	}
	return nil
}
