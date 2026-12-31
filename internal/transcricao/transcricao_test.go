package transcricao

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/transcritor"
)

type motor func(ctx context.Context) (transcritor.Resposta, error)

func (m motor) Transcrever(ctx context.Context, _ io.Reader) (transcritor.Resposta, error) {
	return m(ctx)
}

// Reinício no meio de um áudio: ele continua na fila sem gastar tentativa, sai
// uma vez só na volta, e o temporário que a queda deixou é apagado.
func TestReinicioRetomaAFila(t *testing.T) {
	ctx, dir, temp := context.Background(), t.TempDir(), t.TempDir()
	bancos := mensagens.NovosBancos(func(id string) string { return filepath.Join(dir, id) })
	defer bancos.Fechar()
	b, err := bancos.Da("c1")
	if err != nil {
		t.Fatal(err)
	}
	arqs := arquivos.Novo(arquivos.Opcoes{Pasta: func(id string) string { return filepath.Join(dir, id) }})
	const chat = "5527900000001@s.whatsapp.net"
	m := mensagens.Mensagem{ID: "A1", ChatJID: chat, Em: time.Now(), Midia: &mensagens.Midia{Tipo: "audio", Voz: true, Mimetype: "audio/ogg"}}
	if err := errors.Join(b.GravarChat(ctx, chat, "", m.Em), b.GravarMensagem(ctx, m)); err != nil {
		t.Fatal(err)
	}
	if _, err := arqs.Midia("c1", mensagens.Chave{}, chat, "A1", arquivos.NomeDaMidia("audio", "", "audio/ogg"), func(f sessoes.Destino) error {
		_, err := f.Write([]byte("áudio"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(temp, "audio-velho"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	contas := func(context.Context) ([]string, error) { return []string{"c1"}, nil }
	novo := func(m Motor) *Servico {
		s, err := Novo(Opcoes{Motor: m, Bancos: bancos, Arquivos: arqs, Eventos: registro.Novo(bancos, registro.Opcoes{}), Temp: temp, Espera: 10 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	pegou := make(chan struct{})
	s := novo(motor(func(ctx context.Context) (transcritor.Resposta, error) {
		close(pegou)
		<-ctx.Done()
		return transcritor.Resposta{}, ctx.Err()
	}))
	if l, _ := os.ReadDir(temp); len(l) != 0 {
		t.Fatalf("sobras ao subir: %v", l)
	}
	rodando, parar := context.WithCancel(ctx)
	fim := make(chan struct{})
	go func() { s.Rodar(rodando, contas); close(fim) }()
	s.AoVivo(ctx, "c1", b, m)
	<-pegou
	parar()
	<-fim
	it, err := b.ProximaTranscricao(ctx, time.Now())
	if err != nil || it.Tentativas != 0 {
		t.Fatalf("depois da parada: %+v %v", it, err)
	}

	var n atomic.Int32
	s = novo(motor(func(context.Context) (transcritor.Resposta, error) {
		n.Add(1)
		return transcritor.Resposta{Texto: "voltou", Segundos: 2}, nil
	}))
	rodando, parar = context.WithCancel(ctx)
	defer parar()
	go s.Rodar(rodando, contas)
	for fim := time.Now().Add(3 * time.Second); time.Now().Before(fim); time.Sleep(5 * time.Millisecond) {
		if q, _ := b.FilaTranscricoes(ctx); q == 0 {
			break
		}
	}
	s.AoVivo(ctx, "c1", b, m) // reentrega
	time.Sleep(40 * time.Millisecond)
	g, err := b.Mensagem(ctx, chat, "A1")
	if err != nil || n.Load() != 1 || !strings.HasSuffix(mensagens.Corpo(g, 0), "transcrito] voltou") {
		t.Fatalf("na volta: %d chamadas, %q, %v", n.Load(), mensagens.Corpo(g, 0), err)
	}
}

// Conta cifrada: o que dá para baixar o áudio só está na memória. Depois de um
// reinício ele sai da fila sem falhar, e um agente que pede faz recomeçar.
func TestContaCifradaRecomecaQuandoUmAgentePede(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	bancos := mensagens.NovosBancos(func(id string) string { return filepath.Join(dir, id) })
	defer bancos.Fechar()
	par, err := cofre.Novo()
	if err != nil {
		t.Fatal(err)
	}
	bancos.ChaveNova = func(string) ([]byte, error) { return par.Publica, nil }
	b, err := bancos.Da("c1")
	if err != nil {
		t.Fatal(err)
	}
	const chat = "5527900000001@s.whatsapp.net"
	novaMsg := func(id string) mensagens.Mensagem {
		m := mensagens.Mensagem{ID: id, ChatJID: chat, Em: time.Now(), Midia: &mensagens.Midia{Tipo: "audio", Voz: true, Mimetype: "audio/ogg", MediaKey: []byte("k")}}
		if err := errors.Join(b.GravarChat(ctx, chat, "", m.Em), b.GravarMensagem(ctx, m)); err != nil {
			t.Fatal(err)
		}
		return m
	}
	contas := func(context.Context) ([]string, error) { return []string{"c1"}, nil }
	novo := func(m Motor) (*Servico, func()) {
		s, err := Novo(Opcoes{Motor: m, Bancos: bancos, Eventos: registro.Novo(bancos, registro.Opcoes{}), Temp: t.TempDir(), Espera: 5 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		rodando, parar := context.WithCancel(ctx)
		fim := make(chan struct{})
		go func() { s.Rodar(rodando, contas); close(fim) }()
		return s, func() { parar(); <-fim }
	}
	fila := func(quer int) {
		t.Helper()
		var q int
		for fim := time.Now().Add(3 * time.Second); time.Now().Before(fim); time.Sleep(5 * time.Millisecond) {
			if q, _ = b.FilaTranscricoes(ctx); q == quer {
				return
			}
		}
		t.Fatalf("fila em %d, quero %d", q, quer)
	}
	ouvir := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("áudio")), nil }

	// Três na fila e o processo cai.
	preso, parar := novo(motor(func(ctx context.Context) (transcritor.Resposta, error) {
		<-ctx.Done()
		return transcritor.Resposta{}, ctx.Err()
	}))
	a1, a2 := novaMsg("A1"), novaMsg("A2")
	for _, m := range []mensagens.Mensagem{a1, a2} {
		if err := b.EnfileirarTranscricao(ctx, m.ChatJID, m.ID); err != nil {
			t.Fatal(err)
		}
		preso.lembrar("c1", b, m, ouvir)
	}
	parar()
	fila(2)

	// Na volta, saem da fila sem chamar o transcritor e sem virar falha.
	var n atomic.Int32
	falhar := atomic.Bool{}
	s, parar := novo(motor(func(context.Context) (transcritor.Resposta, error) {
		n.Add(1)
		if falhar.Load() {
			return transcritor.Resposta{}, transcritor.ErrRecusado
		}
		return transcritor.Resposta{Texto: "voltou", Segundos: 2}, nil
	}))
	defer parar()
	fila(0)
	c := b.ComChave(par.Privada)
	m, err := c.Mensagem(ctx, chat, "A1")
	if err != nil || m.Transcricao != nil || n.Load() != 0 {
		t.Fatalf("na volta: %+v, %d chamadas, %v", m.Transcricao, n.Load(), err)
	}
	// O agente pede, e ela sai.
	if m, err = s.Pedir(ctx, "c1", c, m, 3*time.Second, ouvir); err != nil || m.Transcricao == nil || m.Transcricao.Texto != "voltou" {
		t.Fatalf("a pedido: %+v %v", m.Transcricao, err)
	}
	// Também a que falhou de vez.
	falhar.Store(true)
	m2, _ := c.Mensagem(ctx, chat, "A2")
	if m2, err = s.Pedir(ctx, "c1", c, m2, 3*time.Second, ouvir); err != nil || m2.Transcricao.Estado != mensagens.TranscricaoFalhou {
		t.Fatalf("devia falhar: %+v %v", m2.Transcricao, err)
	}
	falhar.Store(false)
	if m2, err = s.Pedir(ctx, "c1", c, m2, 3*time.Second, ouvir); err != nil || m2.Transcricao.Texto != "voltou" {
		t.Fatalf("depois da falha: %+v %v", m2.Transcricao, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fontes) != 0 {
		t.Fatalf("sobraram %d fontes na memória", len(s.fontes))
	}
}
