// Package backup copia os bancos do serviço para uma pasta por data, com o
// serviço rodando: o hub.db (contas e tokens OAuth) e, por conta, a sessão do
// whatsmeow e o mensagens.db.
//
// Cada banco é copiado por VACUUM INTO, que lê um retrato consistente mesmo com
// outras conexões escrevendo (WAL), e a cópia passa por PRAGMA integrity_check.
// O dia é montado numa pasta temporária e só vira <Destino>/<AAAA-MM-DD> por
// rename quando está completo. Depois de um backup bem-sucedido, as datas mais
// velhas que a retenção são apagadas. Com Pacotes, a cópia do dia também vira os
// arquivos cifrados que outra ferramenta leva para fora do servidor.
package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	// Fuso embutido: o horário do agendador não depende do zoneinfo da máquina.
	_ "time/tzdata"

	_ "modernc.org/sqlite"

	"github.com/MullerVGS/whatsapp-hub/internal/pacote"
)

const (
	arquivoHub       = "hub.db"
	formatoData      = "2006-01-02"
	prefixoParcial   = ".parcial-"
	prefixoVelho     = ".velho-"
	arquivoTrava     = ".trava"
	RetencaoPadrao   = 7
	HorarioPadrao    = "03:30"
	FusoPadrao       = "America/Sao_Paulo"
	HorarioDesligado = "desligado"
	// ValidadePacotes é quanto os pacotes ficam no servidor. A ferramenta que os
	// envia precisa rodar dentro desse prazo.
	ValidadePacotes = 3 * time.Hour
)

var nomeData = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// Opcoes configuram o backup.
type Opcoes struct {
	// DataDir tem o hub.db e contas/<id>/.
	DataDir string
	// Destino recebe uma pasta por data.
	Destino string
	// Retencao em dias, contando o de hoje; zero = 7.
	Retencao int
	// Fuso que define a data da pasta e o horário do agendador; nil = America/Sao_Paulo.
	Fuso *time.Location
	// Agora, para os testes; nil = time.Now.
	Agora func() time.Time
	// Pacotes é onde montar o backup que sai do servidor (pacote.Montar), a cada
	// cópia; vazio = não monta.
	Pacotes string
	// SoPacotes não guarda a cópia aberta no Destino depois de montar os pacotes.
	SoPacotes bool
	// Log; nil = descartado.
	Log *slog.Logger
}

// Arquivo é um banco copiado.
type Arquivo struct {
	// Caminho relativo à pasta da data, ex.: contas/<id>/mensagens.db.
	Caminho string
	Bytes   int64
}

// Relatorio descreve um backup concluído.
type Relatorio struct {
	Data     string
	Pasta    string
	Contas   int
	Arquivos []Arquivo
	Bytes    int64
	Duracao  time.Duration
	// Removidas são as datas apagadas pela retenção.
	Removidas []string
	// Pacotes é o que foi montado para sair do servidor.
	Pacotes pacote.Resumo
}

// Estado é o resumo do último backup, para métricas e saúde.
type Estado struct {
	// UltimoOK é o fim do último backup bem-sucedido; zero = nenhum desde que subiu.
	UltimoOK time.Time
	// UltimaTentativa é o fim da última execução, com ou sem erro.
	UltimaTentativa time.Time
	// Ok diz se a última execução deu certo.
	Ok      bool
	Erro    string
	Bytes   int64
	Contas  int
	Duracao time.Duration
}

// Backup faz backups do DataDir no Destino. Execuções no mesmo processo são
// serializadas; entre processos (o subcomando e o serviço), uma trava de
// arquivo no Destino faz o mesmo.
type Backup struct {
	o   Opcoes
	log *slog.Logger

	rodando sync.Mutex

	mu     sync.Mutex
	estado Estado
}

// Novo prepara o backup com os padrões preenchidos.
func Novo(o Opcoes) *Backup {
	if o.Retencao <= 0 {
		o.Retencao = RetencaoPadrao
	}
	if o.Fuso == nil {
		o.Fuso, _ = time.LoadLocation(FusoPadrao)
	}
	if o.Agora == nil {
		o.Agora = time.Now
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Backup{o: o, log: log.With("modulo", "backup")}
}

// Estado devolve o resumo da última execução.
func (b *Backup) Estado() Estado {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.estado
}

// Rodar faz o backup de agora em <Destino>/<data de hoje>, substituindo o do
// mesmo dia se já houver, e aplica a retenção.
func (b *Backup) Rodar(ctx context.Context) (Relatorio, error) {
	b.rodando.Lock()
	defer b.rodando.Unlock()

	inicio := time.Now()
	rel, err := b.rodar(ctx)
	rel.Duracao = time.Since(inicio)

	b.mu.Lock()
	b.estado.UltimaTentativa = b.o.Agora()
	b.estado.Ok = err == nil
	b.estado.Erro = ""
	if err != nil {
		b.estado.Erro = err.Error()
	} else {
		b.estado.UltimoOK = b.estado.UltimaTentativa
		b.estado.Bytes, b.estado.Contas, b.estado.Duracao = rel.Bytes, rel.Contas, rel.Duracao
	}
	b.mu.Unlock()

	if err != nil {
		b.log.Error("backup falhou", "erro", err, "duracao", rel.Duracao.Round(time.Millisecond))
		return rel, err
	}
	b.log.Info("backup concluído", "data", rel.Data, "contas", rel.Contas, "arquivos", len(rel.Arquivos),
		"bytes", rel.Bytes, "duracao", rel.Duracao.Round(time.Millisecond), "removidas", strings.Join(rel.Removidas, ","))
	return rel, nil
}

func (b *Backup) rodar(ctx context.Context) (Relatorio, error) {
	data := b.o.Agora().In(b.o.Fuso).Format(formatoData)
	rel := Relatorio{Data: data, Pasta: filepath.Join(b.o.Destino, data)}

	if err := os.MkdirAll(b.o.Destino, 0o700); err != nil {
		return rel, fmt.Errorf("criar destino: %w", err)
	}
	soltar, err := travar(filepath.Join(b.o.Destino, arquivoTrava))
	if err != nil {
		return rel, err
	}
	defer soltar()
	b.limparSobras()

	parcial, err := os.MkdirTemp(b.o.Destino, prefixoParcial+data+"-")
	if err != nil {
		return rel, fmt.Errorf("pasta temporária: %w", err)
	}
	pronto := false
	defer func() {
		if !pronto {
			os.RemoveAll(parcial)
		}
	}()

	copiar := func(origem, rel_ string) (Arquivo, error) {
		destino := filepath.Join(parcial, rel_)
		if err := os.MkdirAll(filepath.Dir(destino), 0o700); err != nil {
			return Arquivo{}, err
		}
		n, err := copiarBanco(ctx, origem, destino)
		if err != nil {
			return Arquivo{}, fmt.Errorf("%s: %w", rel_, err)
		}
		return Arquivo{Caminho: rel_, Bytes: n}, nil
	}

	hub := filepath.Join(b.o.DataDir, arquivoHub)
	if _, err := os.Stat(hub); err != nil {
		return rel, fmt.Errorf("hub.db: %w", err)
	}
	a, err := copiar(hub, arquivoHub)
	if err != nil {
		return rel, err
	}
	rel.Arquivos = append(rel.Arquivos, a)

	ids, err := contasNoDisco(filepath.Join(b.o.DataDir, "contas"))
	if err != nil {
		return rel, err
	}
	for _, id := range ids {
		var bytesConta int64
		copiados := 0
		for _, nome := range pacote.Bancos {
			origem := filepath.Join(b.o.DataDir, "contas", id, nome)
			if _, err := os.Stat(origem); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return rel, err
			}
			a, err := copiar(origem, filepath.Join("contas", id, nome))
			if err != nil {
				return rel, err
			}
			rel.Arquivos = append(rel.Arquivos, a)
			bytesConta += a.Bytes
			copiados++
		}
		if copiados > 0 {
			rel.Contas++
			b.log.Info("conta copiada", "conta", id, "arquivos", copiados, "bytes", bytesConta)
		}
	}
	for _, a := range rel.Arquivos {
		rel.Bytes += a.Bytes
	}

	if err := sincronizarArvore(parcial); err != nil {
		return rel, fmt.Errorf("sincronizar cópia: %w", err)
	}
	if b.o.SoPacotes {
		rel.Pasta = ""
		return rel, b.empacotar(ctx, &rel, parcial)
	}
	if err := substituir(parcial, rel.Pasta); err != nil {
		return rel, err
	}
	pronto = true
	if err := sincronizarPasta(b.o.Destino); err != nil {
		return rel, fmt.Errorf("sincronizar destino: %w", err)
	}

	rel.Removidas, err = b.aplicarRetencao()
	if err != nil {
		return rel, fmt.Errorf("retenção: %w", err)
	}
	return rel, b.empacotar(ctx, &rel, rel.Pasta)
}

func (b *Backup) empacotar(ctx context.Context, rel *Relatorio, copia string) error {
	if b.o.Pacotes == "" {
		return nil
	}
	r, err := pacote.Montar(ctx, copia, b.o.Pacotes)
	rel.Pacotes = r
	if err != nil {
		return fmt.Errorf("montar os pacotes: %w", err)
	}
	b.log.Info("pacotes montados", "contas", r.Contas, "bytes", r.Bytes)
	if len(r.SemChave) > 0 {
		b.log.Warn("conta sem chave fora do pacote", "contas", strings.Join(r.SemChave, ","))
	}
	return nil
}

// VencerPacotes apaga os pacotes que já tiveram tempo de sair, a cada
// intervalo, até ctx acabar.
func (b *Backup) VencerPacotes(ctx context.Context, cada time.Duration) {
	if b.o.Pacotes == "" {
		return
	}
	t := time.NewTicker(cada)
	defer t.Stop()
	for {
		if b.rodando.TryLock() {
			if venceu, err := pacote.Vencer(b.o.Pacotes, ValidadePacotes, b.o.Agora()); err != nil {
				b.log.Warn("apagar pacotes enviados", "erro", err)
			} else if venceu {
				b.log.Info("pacotes apagados depois da janela do envio")
			}
			b.rodando.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// copiarBanco faz VACUUM INTO de origem para destino, confere a cópia e
// devolve o tamanho dela.
func copiarBanco(ctx context.Context, origem, destino string) (int64, error) {
	db, err := sql.Open("sqlite", "file:"+origem+"?_pragma=busy_timeout(30000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "VACUUM INTO "+literal(destino)); err != nil {
		return 0, fmt.Errorf("vacuum into: %w", err)
	}
	if err := conferir(ctx, destino); err != nil {
		return 0, err
	}
	if err := os.Chmod(destino, 0o600); err != nil {
		return 0, err
	}
	st, err := os.Stat(destino)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// conferir roda PRAGMA integrity_check na cópia.
func conferir(ctx context.Context, caminho string) error {
	db, err := sql.Open("sqlite", "file:"+caminho)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	defer rows.Close()
	var problemas []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		if s != "ok" {
			problemas = append(problemas, s)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(problemas) > 0 {
		return fmt.Errorf("cópia não íntegra: %d problemas", len(problemas))
	}
	return nil
}

// Integra roda PRAGMA integrity_check num banco (cópia ou restaurado).
func Integra(ctx context.Context, caminho string) error { return conferir(ctx, caminho) }

func literal(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// contasNoDisco lista as pastas de conta: toda pasta em contas/, mesmo de conta
// que ainda não está no hub.db, entra no backup.
func contasNoDisco(dir string) ([]string, error) {
	entradas, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entradas {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// substituir põe parcial no lugar de final; um final que já existe (backup
// anterior do mesmo dia) só é apagado depois que o novo está no lugar.
func substituir(parcial, final string) error {
	velho := ""
	if _, err := os.Stat(final); err == nil {
		velho = filepath.Join(filepath.Dir(final), prefixoVelho+filepath.Base(final)+"-"+fmt.Sprint(time.Now().UnixNano()))
		if err := os.Rename(final, velho); err != nil {
			return fmt.Errorf("afastar backup anterior do dia: %w", err)
		}
	}
	if err := os.Rename(parcial, final); err != nil {
		if velho != "" {
			_ = os.Rename(velho, final)
		}
		return fmt.Errorf("publicar backup: %w", err)
	}
	if velho != "" {
		_ = os.RemoveAll(velho)
	}
	return nil
}

// limparSobras apaga pastas temporárias de execuções interrompidas. Só roda com
// a trava na mão.
func (b *Backup) limparSobras() {
	entradas, err := os.ReadDir(b.o.Destino)
	if err != nil {
		return
	}
	for _, e := range entradas {
		n := e.Name()
		if e.IsDir() && (strings.HasPrefix(n, prefixoParcial) || strings.HasPrefix(n, prefixoVelho)) {
			if err := os.RemoveAll(filepath.Join(b.o.Destino, n)); err == nil {
				b.log.Warn("sobra de backup interrompido apagada", "pasta", n)
			}
		}
	}
}

// aplicarRetencao apaga as pastas de data anteriores a hoje-(Retencao-1). Só
// toca em pastas com nome AAAA-MM-DD.
func (b *Backup) aplicarRetencao() ([]string, error) {
	hoje := b.o.Agora().In(b.o.Fuso)
	limite := time.Date(hoje.Year(), hoje.Month(), hoje.Day(), 0, 0, 0, 0, b.o.Fuso).AddDate(0, 0, -(b.o.Retencao - 1))
	entradas, err := os.ReadDir(b.o.Destino)
	if err != nil {
		return nil, err
	}
	var removidas []string
	for _, e := range entradas {
		if !e.IsDir() || !nomeData.MatchString(e.Name()) {
			continue
		}
		d, err := time.ParseInLocation(formatoData, e.Name(), b.o.Fuso)
		if err != nil || !d.Before(limite) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(b.o.Destino, e.Name())); err != nil {
			return removidas, err
		}
		removidas = append(removidas, e.Name())
	}
	return removidas, nil
}

// travar pega uma trava exclusiva (flock) no arquivo; o sistema a solta se o
// processo morrer.
func travar(caminho string) (func(), error) {
	f, err := os.OpenFile(caminho, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("abrir trava: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("outro backup em andamento")
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func sincronizarArvore(raiz string) error {
	return filepath.WalkDir(raiz, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return sincronizarPasta(p)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Sync()
	})
}

func sincronizarPasta(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
