package sessoes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"go.mau.fi/whatsmeow/types/events"
)

// Códigos que o falso entrega no pareamento.
const (
	CodigoFalso = "FALS-0001"
	QRFalso     = "2@qr-falso"
)

// Falso é um Cliente em memória para testes. O pareamento fica num arquivo
// sessão.db na pasta da conta, para sobreviver a um "reinício" do serviço como
// o store do whatsmeow.
type Falso struct {
	pasta string

	mu          sync.Mutex
	estado      Estado
	handler     func(any)
	pareando    chan EventoPareamento
	panicar     int
	conexoes    int
	despareadas int
}

// Falsos guarda os clientes falsos criados, por conta, para o teste comandá-los.
type Falsos struct {
	mu      sync.Mutex
	criados map[string][]*Falso
}

// NovosFalsos devolve um registro vazio; use Fabrica no servidor e Da no teste.
func NovosFalsos() *Falsos { return &Falsos{criados: map[string][]*Falso{}} }

// Fabrica cria clientes Falso e os registra.
func (fs *Falsos) Fabrica() Fabrica {
	return func(contaID, pasta string) (Cliente, error) {
		f := novoFalso(pasta)
		fs.mu.Lock()
		fs.criados[contaID] = append(fs.criados[contaID], f)
		fs.mu.Unlock()
		return f, nil
	}
}

// Da devolve o último cliente criado para a conta (nil se nenhum).
func (fs *Falsos) Da(contaID string) *Falso {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	l := fs.criados[contaID]
	if len(l) == 0 {
		return nil
	}
	return l[len(l)-1]
}

// Criados conta quantos clientes a conta já teve (cresce quando um pânico força a troca).
func (fs *Falsos) Criados(contaID string) int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.criados[contaID])
}

// FabricaFalsa devolve uma Fabrica de clientes Falso sem registro.
func FabricaFalsa() Fabrica { return NovosFalsos().Fabrica() }

func novoFalso(pasta string) *Falso {
	f := &Falso{pasta: pasta}
	if _, err := os.Stat(f.arquivo()); err == nil {
		f.estado.Pareado = true
	}
	return f
}

func (f *Falso) arquivo() string { return filepath.Join(f.pasta, ArquivoSessao) }

func (f *Falso) emitir(evt any) {
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		h(evt)
	}
}

func (f *Falso) AoEvento(h func(any)) {
	f.mu.Lock()
	f.handler = h
	f.mu.Unlock()
}

func (f *Falso) Estado() Estado {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.estado
}

func (f *Falso) Conectar(context.Context) error {
	f.mu.Lock()
	if f.panicar > 0 {
		f.panicar--
		f.mu.Unlock()
		panic("pânico simulado no cliente falso")
	}
	if !f.estado.Pareado {
		f.mu.Unlock()
		return ErrNaoPareado
	}
	f.estado.Conectado = true
	f.conexoes++
	f.mu.Unlock()
	f.emitir(&events.Connected{})
	return nil
}

func (f *Falso) Parear(ctx context.Context, _ string) (<-chan EventoPareamento, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.estado.Pareado {
		return nil, ErrJaPareado
	}
	if f.pareando != nil {
		close(f.pareando)
	}
	ch := make(chan EventoPareamento, 8)
	ch <- EventoPareamento{QR: QRFalso}
	ch <- EventoPareamento{Codigo: CodigoFalso}
	f.pareando = ch
	go func() {
		<-ctx.Done()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.pareando == ch {
			ch <- EventoPareamento{Fim: FimExpirou}
			close(ch)
			f.pareando = nil
		}
	}()
	return ch, nil
}

func (f *Falso) Desparear(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.Remove(f.arquivo()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f.estado = Estado{}
	f.despareadas++
	return nil
}

func (f *Falso) Desconectar() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.estado.Conectado = false
}

func (f *Falso) Fechar() { f.Desconectar() }

// ConcluirPareamento simula o celular aceitando o código: grava a sessão,
// fecha o pareamento com sucesso e conecta, como o whatsmeow depois do 515.
func (f *Falso) ConcluirPareamento() error {
	f.mu.Lock()
	ch := f.pareando
	if ch == nil {
		f.mu.Unlock()
		return errors.New("nenhum pareamento aberto")
	}
	if err := os.WriteFile(f.arquivo(), []byte("falso"), 0o600); err != nil {
		f.mu.Unlock()
		return err
	}
	f.pareando = nil
	f.estado = Estado{Pareado: true, Conectado: true}
	f.conexoes++
	f.mu.Unlock()
	f.emitir(&events.PairSuccess{})
	ch <- EventoPareamento{Fim: FimSucesso}
	close(ch)
	f.emitir(&events.Connected{})
	return nil
}

// ExpirarPareamento simula os QRs acabando sem leitura.
func (f *Falso) ExpirarPareamento() {
	f.mu.Lock()
	ch := f.pareando
	f.pareando = nil
	f.mu.Unlock()
	if ch != nil {
		ch <- EventoPareamento{Fim: FimExpirou}
		close(ch)
	}
}

// Cair simula a conexão caindo pelo lado do servidor ou da rede.
func (f *Falso) Cair() {
	f.mu.Lock()
	f.estado.Conectado = false
	f.mu.Unlock()
	f.emitir(&events.Disconnected{})
}

// PanicarAoConectar faz as próximas n chamadas a Conectar entrarem em pânico.
func (f *Falso) PanicarAoConectar(n int) {
	f.mu.Lock()
	f.panicar = n
	f.mu.Unlock()
}

// Conexoes conta as conexões abertas por este cliente.
func (f *Falso) Conexoes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conexoes
}

// Despareadas conta as chamadas a Desparear.
func (f *Falso) Despareadas() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.despareadas
}
