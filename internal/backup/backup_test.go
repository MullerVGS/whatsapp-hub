package backup_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const chat = "5511999990000@s.whatsapp.net"

var sp, _ = time.LoadLocation("America/Sao_Paulo")

// ambiente é um DataDir de verdade: hub.db pelo contas.Store, uma conta com
// mensagens.db pelo pacote mensagens e uma sessão.db em WAL no lugar da do
// whatsmeow.
type ambiente struct {
	dataDir, destino string
	store            *contas.Store
	conta            contas.Conta
	bancos           *mensagens.Bancos
	sessao           *sql.DB
}

func novoAmbiente(t *testing.T) *ambiente {
	t.Helper()
	raiz := t.TempDir()
	a := &ambiente{dataDir: filepath.Join(raiz, "dados"), destino: filepath.Join(raiz, "backups")}
	var err error
	a.store, err = contas.Abrir(a.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.store.Fechar() })
	a.conta, err = a.store.ObterOuCriar(context.Background(), "teste@exemplo.com")
	if err != nil {
		t.Fatal(err)
	}
	a.bancos = mensagens.NovosBancos(a.store.Pasta)
	t.Cleanup(func() { a.bancos.Fechar() })
	if err := a.banco(t).GravarChat(context.Background(), chat, "Teste", time.Now()); err != nil {
		t.Fatal(err)
	}
	a.sessao, err = sql.Open("sqlite", "file:"+filepath.Join(a.store.Pasta(a.conta.ID), sessoes.ArquivoSessao)+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.sessao.Close() })
	if _, err := a.sessao.Exec(`CREATE TABLE chaves (n INTEGER PRIMARY KEY, valor BLOB)`); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *ambiente) banco(t *testing.T) *mensagens.Banco {
	t.Helper()
	b, err := a.bancos.Da(a.conta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (a *ambiente) gravar(t *testing.T, i int) error {
	t.Helper()
	return a.banco(t).GravarMensagem(context.Background(), mensagens.Mensagem{
		ID: fmt.Sprintf("m%05d", i), ChatJID: chat, Remetente: chat,
		Texto: fmt.Sprintf("mensagem número %d", i), Em: time.Unix(1_800_000_000+int64(i), 0),
	})
}

func (a *ambiente) backup(agora time.Time) *backup.Backup {
	return backup.Novo(backup.Opcoes{
		DataDir: a.dataDir, Destino: a.destino, Fuso: sp,
		Agora: func() time.Time { return agora },
	})
}

func contar(t *testing.T, caminho, tabela string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+caminho)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + tabela).Scan(&n); err != nil {
		t.Fatalf("%s: %v", caminho, err)
	}
	return n
}

func TestBackupComServicoEscrevendo(t *testing.T) {
	a := novoAmbiente(t)
	ctx := context.Background()
	for i := 0; i < 200; i++ {
		if err := a.gravar(t, i); err != nil {
			t.Fatal(err)
		}
	}

	// Escritores nos três bancos até o fim do teste.
	var gravadas, chaves, contasCriadas atomic.Int64
	gravadas.Store(200)
	parar := make(chan struct{})
	var wg sync.WaitGroup
	erros := make(chan error, 3)
	escritor := func(f func(i int) error, n *atomic.Int64) {
		defer wg.Done()
		for i := int(n.Load()); ; i++ {
			select {
			case <-parar:
				return
			default:
			}
			if err := f(i); err != nil {
				erros <- err
				return
			}
			n.Add(1)
		}
	}
	wg.Add(3)
	go escritor(func(i int) error { return a.gravar(t, i) }, &gravadas)
	go escritor(func(i int) error {
		_, err := a.sessao.Exec(`INSERT INTO chaves (n, valor) VALUES (?, randomblob(512))`, i)
		return err
	}, &chaves)
	go escritor(func(i int) error {
		_, err := a.store.ObterOuCriar(ctx, fmt.Sprintf("outra%d@exemplo.com", i))
		return err
	}, &contasCriadas)

	b := a.backup(time.Date(2026, 12, 16, 3, 30, 0, 0, sp))
	pasta := filepath.Join(a.destino, "2026-12-16")
	for rodada := 0; rodada < 3; rodada++ {
		antes := gravadas.Load()
		rel, err := b.Rodar(ctx)
		if err != nil {
			close(parar)
			wg.Wait()
			t.Fatalf("rodada %d: %v", rodada, err)
		}
		if rel.Pasta != pasta || rel.Contas != 1 || len(rel.Arquivos) != 3 || rel.Bytes == 0 {
			t.Fatalf("rodada %d: relatório %+v", rodada, rel)
		}
		msgs := filepath.Join(pasta, "contas", a.conta.ID, mensagens.Arquivo)
		if n := contar(t, msgs, "messages"); int64(n) < antes {
			t.Fatalf("rodada %d: backup com %d mensagens, %d já gravadas antes", rodada, n, antes)
		}
	}
	close(parar)
	wg.Wait()
	close(erros)
	for err := range erros {
		t.Fatalf("escritor: %v", err)
	}
	t.Logf("durante o backup: %d mensagens, %d chaves, %d contas gravadas", gravadas.Load()-200, chaves.Load(), contasCriadas.Load())
	if chaves.Load() == 0 || contasCriadas.Load() == 0 {
		t.Fatalf("escritores não escreveram: chaves=%d contas=%d", chaves.Load(), contasCriadas.Load())
	}

	for _, rel := range []string{"hub.db", "contas/" + a.conta.ID + "/" + sessoes.ArquivoSessao, "contas/" + a.conta.ID + "/" + mensagens.Arquivo} {
		if err := backup.Integra(ctx, filepath.Join(pasta, rel)); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if n := contar(t, filepath.Join(pasta, "hub.db"), "contas"); n < 1 {
		t.Errorf("hub.db do backup sem contas")
	}
	// A pasta do dia só tem os bancos: nada de -wal, -shm ou temporários.
	var achados []string
	filepath.WalkDir(a.destino, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			r, _ := filepath.Rel(a.destino, p)
			achados = append(achados, r)
		}
		return nil
	})
	sort.Strings(achados)
	quero := []string{".trava", "2026-12-16/contas/" + a.conta.ID + "/mensagens.db", "2026-12-16/contas/" + a.conta.ID + "/sessão.db", "2026-12-16/hub.db"}
	if strings.Join(achados, "\n") != strings.Join(quero, "\n") {
		t.Errorf("arquivos no destino:\n%s\nquero:\n%s", strings.Join(achados, "\n"), strings.Join(quero, "\n"))
	}
	st := b.Estado()
	if !st.Ok || st.UltimoOK.IsZero() || st.Contas != 1 || st.Bytes == 0 {
		t.Errorf("estado %+v", st)
	}
}

func TestRetencaoSeteDias(t *testing.T) {
	a := novoAmbiente(t)
	for d := 1; d <= 15; d++ {
		if err := os.MkdirAll(filepath.Join(a.destino, fmt.Sprintf("2026-12-%02d", d), "contas"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Coisas que a retenção não pode tocar.
	os.MkdirAll(filepath.Join(a.destino, "manual-2026-11-01"), 0o700)
	os.WriteFile(filepath.Join(a.destino, "2026-11-30"), []byte("arquivo, não pasta"), 0o600)
	// Sobra de uma execução interrompida.
	os.MkdirAll(filepath.Join(a.destino, ".parcial-2026-12-15-123"), 0o700)

	rel, err := a.backup(time.Date(2026, 12, 16, 3, 30, 0, 0, sp)).Rodar(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entradas, _ := os.ReadDir(a.destino)
	var nomes []string
	for _, e := range entradas {
		nomes = append(nomes, e.Name())
	}
	quero := []string{".trava", "2026-11-30", "2026-12-10", "2026-12-11", "2026-12-12", "2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16", "manual-2026-11-01"}
	if strings.Join(nomes, " ") != strings.Join(quero, " ") {
		t.Errorf("destino:\n %v\nquero:\n %v", nomes, quero)
	}
	if strings.Join(rel.Removidas, " ") != "2026-12-01 2026-12-02 2026-12-03 2026-12-04 2026-12-05 2026-12-06 2026-12-07 2026-12-08 2026-12-09" {
		t.Errorf("removidas %v", rel.Removidas)
	}
}

func TestBackupQueFalhaNaoApagaNada(t *testing.T) {
	raiz := t.TempDir()
	destino := filepath.Join(raiz, "backups")
	os.MkdirAll(filepath.Join(destino, "2026-12-01"), 0o700)
	b := backup.Novo(backup.Opcoes{
		DataDir: filepath.Join(raiz, "sem-dados"), Destino: destino, Fuso: sp,
		Agora: func() time.Time { return time.Date(2026, 12, 16, 3, 30, 0, 0, sp) },
	})
	if _, err := b.Rodar(context.Background()); err == nil {
		t.Fatal("backup sem hub.db deu certo")
	}
	entradas, _ := os.ReadDir(destino)
	if len(entradas) != 2 || entradas[1].Name() != "2026-12-01" {
		t.Errorf("destino mexido: %v", entradas)
	}
	if st := b.Estado(); st.Ok || st.Erro == "" || !st.UltimoOK.IsZero() {
		t.Errorf("estado %+v", st)
	}
}

// TestRestauracaoDeUmaConta segue o procedimento do README: com a conta
// parada, apaga mensagens.db e os -wal/-shm, copia o da data e abre de novo.
func TestRestauracaoDeUmaConta(t *testing.T) {
	a := novoAmbiente(t)
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if err := a.gravar(t, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.backup(time.Date(2026, 12, 16, 3, 30, 0, 0, sp)).Rodar(ctx); err != nil {
		t.Fatal(err)
	}
	// Depois do backup: mais escrita e um banco estragado.
	for i := 50; i < 60; i++ {
		a.gravar(t, i)
	}
	if err := a.bancos.FecharConta(a.conta.ID); err != nil {
		t.Fatal(err)
	}
	pasta := a.store.Pasta(a.conta.ID)
	if err := os.WriteFile(filepath.Join(pasta, mensagens.Arquivo), []byte("estragado"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, suf := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(filepath.Join(pasta, mensagens.Arquivo+suf)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	copiar(t, filepath.Join(a.destino, "2026-12-16", "contas", a.conta.ID, mensagens.Arquivo), filepath.Join(pasta, mensagens.Arquivo))

	b := a.banco(t)
	msgs, err := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: chat, Limite: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 50 || msgs[0].ID != "m00000" || msgs[49].ID != "m00049" {
		t.Fatalf("restaurado com %d mensagens", len(msgs))
	}
	achadas, err := b.Buscar(ctx, "numero 42", mensagens.FiltroMensagens{ChatJID: chat})
	if err != nil || len(achadas) != 1 || achadas[0].ID != "m00042" {
		t.Fatalf("busca no restaurado: %v %v", achadas, err)
	}
	// O serviço volta a escrever no banco restaurado.
	if err := a.gravar(t, 99); err != nil {
		t.Fatal(err)
	}
}

func TestOutroBackupEmAndamento(t *testing.T) {
	a := novoAmbiente(t)
	if err := os.MkdirAll(a.destino, 0o700); err != nil {
		t.Fatal(err)
	}
	// Um segundo processo segurando a trava é simulado por outra descrição de arquivo.
	f, err := os.OpenFile(filepath.Join(a.destino, ".trava"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := flock(f); err != nil {
		t.Fatal(err)
	}
	if _, err := a.backup(time.Now()).Rodar(context.Background()); err == nil || !strings.Contains(err.Error(), "em andamento") {
		t.Fatalf("esperava recusa, veio %v", err)
	}
}

func TestProxima(t *testing.T) {
	h, err := backup.LerHorario("03:30")
	if err != nil {
		t.Fatal(err)
	}
	casos := []struct{ agora, quero time.Time }{
		{time.Date(2026, 12, 16, 1, 0, 0, 0, sp), time.Date(2026, 12, 16, 3, 30, 0, 0, sp)},
		{time.Date(2026, 12, 16, 3, 30, 0, 0, sp), time.Date(2026, 12, 17, 3, 30, 0, 0, sp)},
		{time.Date(2026, 12, 16, 22, 0, 0, 0, sp), time.Date(2026, 12, 17, 3, 30, 0, 0, sp)},
		{time.Date(2026, 12, 31, 23, 0, 0, 0, sp), time.Date(2027, 1, 1, 3, 30, 0, 0, sp)},
		// 06:00 UTC = 03:00 em São Paulo.
		{time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC), time.Date(2026, 12, 16, 3, 30, 0, 0, sp)},
	}
	for _, c := range casos {
		if got := backup.Proxima(c.agora, h, sp); !got.Equal(c.quero) {
			t.Errorf("Proxima(%v) = %v, quero %v", c.agora, got, c.quero)
		}
	}
	for _, ruim := range []string{"", "3h30", "24:00", "03:60", "-1:10"} {
		if _, err := backup.LerHorario(ruim); err == nil {
			t.Errorf("LerHorario(%q) aceitou", ruim)
		}
	}
}

func copiar(t *testing.T, de, para string) {
	t.Helper()
	in, err := os.Open(de)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(para, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
