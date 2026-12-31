// Package transcricao leva os áudios das contas ao transcritor e guarda o
// texto no mensagens.db.
//
// Nota de voz que chega ao vivo entra sozinha na fila (AoVivo), se a conta
// não desligou; os outros áudios, só quando alguém pede (Pedir, do
// get_media). A fila é a tabela transcricoes de cada conta, então sobrevive a
// um reinício. Um áudio por vez; o pedido passa na frente e as contas se
// revezam. O áudio só existe em arquivo temporário, apagado no fim.
package transcricao

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/transcritor"
)

const (
	// maxTentativas por áudio; depois ele sai da fila de vez.
	maxTentativas = 3
	// validade: áudio parado na fila por mais que isso (conta sem conexão,
	// transcritor fora) é desistência; o WhatsApp também já o apagou.
	validade = 7 * 24 * time.Hour
	// maxPorAudio é o prazo do download mais a transcrição.
	maxPorAudio = 25 * time.Minute

	chavePreferencia = "transcricao_automatica"
	desligada        = "desligada"
)

// Motor transforma o áudio em texto (transcritor.Cliente).
type Motor interface {
	Transcrever(ctx context.Context, audio io.Reader) (transcritor.Resposta, error)
}

// Opcoes são as dependências do Servico.
type Opcoes struct {
	Motor    Motor
	Bancos   *mensagens.Bancos
	Sessoes  *sessoes.Gerente
	Eventos  *registro.Log
	Arquivos *arquivos.Servico
	Metricas *metricas.Metricas
	// Temp guarda os áudios em trânsito; é esvaziada ao subir.
	Temp string
	Log  *slog.Logger
	// Espera entre tentativas; zero usa 1 min. A segunda espera é dez vezes maior.
	Espera time.Duration
}

// Servico é a fila de transcrição. Um *Servico nil aceita as chamadas e não
// transcreve nada.
type Servico struct {
	o      Opcoes
	acorda chan struct{}

	mu sync.Mutex
	// mudou é fechado e trocado a cada áudio que sai da fila.
	mudou   chan struct{}
	foraAte time.Time
	servida map[string]time.Time
	fontes  map[chaveFonte]fonte
}

// fonte é de onde sai um áudio de conta cifrada: o banco não devolve o que dá
// para baixar, então isso fica na memória enquanto o áudio está na fila. Depois
// de um reinício não há fonte, e o áudio espera um agente pedir de novo.
type fonte struct {
	midia mensagens.Midia
	// guardado abre o arquivo que o get_media já baixou; nil se não há.
	guardado func() (io.ReadCloser, error)
	em       time.Time
}

type chaveFonte struct{ conta, chat, id string }

// Novo prepara o serviço; Rodar processa a fila.
func Novo(o Opcoes) (*Servico, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Espera <= 0 {
		o.Espera = time.Minute
	}
	if o.Temp == "" {
		o.Temp = filepath.Join(os.TempDir(), "whatsapp-hub-transcricao")
	}
	if err := os.MkdirAll(o.Temp, 0o700); err != nil {
		return nil, err
	}
	sobras, err := os.ReadDir(o.Temp)
	if err != nil {
		return nil, err
	}
	for _, s := range sobras {
		if err := os.RemoveAll(filepath.Join(o.Temp, s.Name())); err != nil {
			return nil, err
		}
	}
	return &Servico{o: o, acorda: make(chan struct{}, 1), mudou: make(chan struct{}), servida: map[string]time.Time{}, fontes: map[chaveFonte]fonte{}}, nil
}

// Ligada diz se a conta transcreve sozinha as notas de voz que chegam (o padrão).
func Ligada(ctx context.Context, b *mensagens.Banco) (bool, error) {
	v, err := b.Preferencia(ctx, chavePreferencia)
	return v != desligada, err
}

// Definir liga ou desliga a transcrição automática da conta. Desligar também
// tira da fila o que ainda esperava.
func Definir(ctx context.Context, b *mensagens.Banco, ligada bool) error {
	v := "ligada"
	if !ligada {
		v = desligada
	}
	if err := b.DefinirPreferencia(ctx, chavePreferencia, v); err != nil || ligada {
		return err
	}
	return b.EsvaziarTranscricoes(ctx)
}

// AoVivo põe na fila a nota de voz que acabou de chegar. Música, status e
// conta desligada ficam de fora.
func (s *Servico) AoVivo(ctx context.Context, contaID string, b *mensagens.Banco, m mensagens.Mensagem) {
	if s == nil || m.Midia == nil || m.Midia.Tipo != "audio" || !m.Midia.Voz || m.ChatJID == mensagens.Status {
		return
	}
	ligada, err := Ligada(ctx, b)
	if err == nil && ligada {
		s.lembrar(contaID, b, m, nil)
		err = b.EnfileirarTranscricao(ctx, m.ChatJID, m.ID)
	}
	if err != nil {
		s.o.Log.Warn("transcrição: pôr na fila", "conta", contaID, "erro", err)
		return
	}
	s.acordar()
}

// Pedir passa o áudio na frente da fila e espera até espera pelo resultado.
// Devolve a mensagem como ficou: ainda pendente se não deu tempo. guardado abre
// o áudio que o hub já tem, se tiver.
func (s *Servico) Pedir(ctx context.Context, contaID string, b *mensagens.Banco, m mensagens.Mensagem, espera time.Duration, guardado func() (io.ReadCloser, error)) (mensagens.Mensagem, error) {
	if s == nil || m.Midia == nil || m.Midia.Tipo != "audio" {
		return m, nil
	}
	if m.Transcricao != nil && m.Transcricao.Estado == mensagens.TranscricaoPronta {
		return m, nil
	}
	mudou := s.sinal()
	s.lembrar(contaID, b, m, guardado)
	if err := b.PedirTranscricao(ctx, m.ChatJID, m.ID, maxTentativas-1); err != nil {
		return m, err
	}
	s.acordar()
	prazo := time.NewTimer(espera)
	defer prazo.Stop()
	for {
		atual, err := b.Mensagem(ctx, m.ChatJID, m.ID)
		if err != nil {
			return m, err
		}
		if atual.Transcricao == nil || atual.Transcricao.Estado != mensagens.TranscricaoPendente || s.fora() {
			return atual, nil
		}
		select {
		case <-mudou:
			mudou = s.sinal()
		case <-prazo.C:
			return atual, nil
		case <-ctx.Done():
			return atual, ctx.Err()
		}
	}
}

func (s *Servico) lembrar(contaID string, b *mensagens.Banco, m mensagens.Mensagem, guardado func() (io.ReadCloser, error)) {
	if !b.Cifrado() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	agora := time.Now()
	for k, f := range s.fontes {
		if agora.Sub(f.em) > validade {
			delete(s.fontes, k)
		}
	}
	s.fontes[chaveFonte{contaID, m.ChatJID, m.ID}] = fonte{midia: *m.Midia, guardado: guardado, em: agora}
}

func (s *Servico) esquecer(conta string, it mensagens.ItemTranscricao) {
	s.mu.Lock()
	delete(s.fontes, chaveFonte{conta, it.ChatJID, it.MessageID})
	s.mu.Unlock()
}

func (s *Servico) sinal() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mudou
}

func (s *Servico) avisar() {
	s.mu.Lock()
	close(s.mudou)
	s.mudou = make(chan struct{})
	s.mu.Unlock()
}

// pausar segura a fila inteira por um tempo.
func (s *Servico) pausar() {
	s.mu.Lock()
	s.foraAte = time.Now().Add(min(s.o.Espera, 30*time.Second))
	s.mu.Unlock()
}

func (s *Servico) fora() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().Before(s.foraAte)
}

func (s *Servico) acordar() {
	select {
	case s.acorda <- struct{}{}:
	default:
	}
}

// Rodar processa a fila até ctx acabar. contas lista os IDs.
func (s *Servico) Rodar(ctx context.Context, contas func(context.Context) ([]string, error)) {
	if s == nil {
		return
	}
	for ctx.Err() == nil {
		conta, b, it, ok := s.proxima(ctx, contas)
		if ok {
			s.processar(ctx, conta, b, it)
			s.avisar()
			continue
		}
		t := time.NewTimer(min(s.o.Espera, 30*time.Second))
		select {
		case <-ctx.Done():
		case <-s.acorda:
		case <-t.C:
		}
		t.Stop()
	}
}

// proxima escolhe o áudio da vez: um pedido antes dos automáticos e, entre
// iguais, a conta atendida há mais tempo.
func (s *Servico) proxima(ctx context.Context, contas func(context.Context) ([]string, error)) (conta string, b *mensagens.Banco, it mensagens.ItemTranscricao, ok bool) {
	if s.fora() {
		return
	}
	ids, err := contas(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.o.Log.Warn("transcrição: listar contas", "erro", err)
		}
		return
	}
	for _, id := range ids {
		bc, err := s.o.Bancos.Da(id)
		if err != nil {
			continue
		}
		cand, err := bc.ProximaTranscricao(ctx, time.Now())
		if errors.Is(err, mensagens.ErrNaoEncontrado) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				s.o.Log.Warn("transcrição: ler a fila", "conta", id, "erro", err)
			}
			continue
		}
		if !ok || cand.Pedida && !it.Pedida || cand.Pedida == it.Pedida && s.servida[id].Before(s.servida[conta]) {
			conta, b, it, ok = id, bc, cand, true
		}
	}
	if ok {
		s.servida[conta] = time.Now()
	}
	return
}

var (
	errExpirada    = errors.New("o WhatsApp não tem mais o áudio")
	errSemDownload = errors.New("sem dados de download")
	errSemFonte    = errors.New("conta cifrada: só com o pedido de um agente")
)

func (s *Servico) processar(ctx context.Context, conta string, b *mensagens.Banco, it mensagens.ItemTranscricao) {
	inicio := time.Now()
	resp, err := s.transcrever(ctx, conta, b, it)
	if ctx.Err() != nil {
		return // desligando: fica na fila como estava
	}
	log := s.o.Log.With("conta", conta)
	if errors.Is(err, errSemFonte) {
		// Sobrou de antes de um reinício. Sai da fila sem ser falha.
		if err := b.EsquecerTranscricao(ctx, it.PK); err != nil {
			log.Error("transcrição: tirar da fila", "erro", err)
			s.pausar()
		}
		return
	}
	velho := time.Since(it.CriadaEm) > validade
	resultado := "falha"
	switch {
	case err == nil:
		err = b.ConcluirTranscricao(ctx, it.PK, resp.Texto, resp.Modelo, resp.Segundos)
		if errors.Is(err, mensagens.ErrNaoEncontrado) {
			s.esquecer(conta, it)
			return // apagada enquanto transcrevia
		}
		if err != nil {
			log.Error("transcrição: guardar", "erro", err)
			s.adiar(ctx, b, it, it.Tentativas+1)
			return
		}
		s.esquecer(conta, it)
		s.o.Metricas.Transcricao(conta, "ok", time.Since(inicio), resp.Segundos)
		if it.Automatica {
			s.o.Eventos.TranscricaoPronta(ctx, conta, it.ChatJID, it.MessageID, resp.Texto)
		}
		return
	case errors.Is(err, mensagens.ErrNaoEncontrado):
		s.esquecer(conta, it)
		return
	case errors.Is(err, transcritor.ErrIndisponivel) && !velho:
		s.pausar()
		log.Warn("transcrição: transcritor fora do ar")
		return
	case errors.Is(err, sessoes.ErrNaoConectado) && !velho:
		s.adiar(ctx, b, it, it.Tentativas)
		return
	case errors.Is(err, errExpirada):
		resultado = "expirada"
	case errors.Is(err, transcritor.ErrRecusado), errors.Is(err, errSemDownload), velho:
	case it.Tentativas+1 < maxTentativas:
		// O erro do whatsmeow pode trazer JID: só o tipo vai para o log.
		log.Warn("transcrição: nova tentativa depois", "tentativa", it.Tentativas+1, "tipo_erro", fmt.Sprintf("%T", err))
		s.adiar(ctx, b, it, it.Tentativas+1)
		return
	}
	s.esquecer(conta, it)
	log.Warn("transcrição: desistiu", "resultado", resultado, "tipo_erro", fmt.Sprintf("%T", err))
	s.o.Metricas.Transcricao(conta, resultado, time.Since(inicio), 0)
	if err := b.FalharTranscricao(ctx, it.PK); err != nil {
		log.Error("transcrição: tirar da fila", "erro", err)
		s.pausar()
	}
}

func (s *Servico) adiar(ctx context.Context, b *mensagens.Banco, it mensagens.ItemTranscricao, tentativas int) {
	espera := s.o.Espera
	if tentativas > 1 {
		espera *= 10
	}
	if err := b.AdiarTranscricao(ctx, it.PK, tentativas, time.Now().Add(espera)); err != nil {
		// Sem gravar no banco, o mesmo áudio voltaria em seguida, sem parar.
		s.o.Log.Error("transcrição: adiar", "erro", err)
		s.pausar()
	}
}

func (s *Servico) transcrever(ctx context.Context, conta string, b *mensagens.Banco, it mensagens.ItemTranscricao) (transcritor.Resposta, error) {
	ctx, cancel := context.WithTimeout(ctx, maxPorAudio)
	defer cancel()
	m, err := b.Envelope(ctx, it.ChatJID, it.MessageID)
	if err != nil {
		return transcritor.Resposta{}, err
	}
	if m.Midia == nil {
		return transcritor.Resposta{}, errSemDownload
	}
	var guardado func() (io.ReadCloser, error)
	if b.Cifrado() {
		s.mu.Lock()
		fo, ok := s.fontes[chaveFonte{conta, it.ChatJID, it.MessageID}]
		s.mu.Unlock()
		if !ok {
			return transcritor.Resposta{}, errSemFonte
		}
		m.Midia, guardado = &fo.midia, fo.guardado
	} else if s.o.Arquivos != nil {
		nome := arquivos.NomeDaMidia(m.Midia.Tipo, m.Midia.Arquivo, m.Midia.Mimetype)
		guardado = func() (io.ReadCloser, error) { return s.o.Arquivos.AbrirMidia(conta, m.ChatJID, m.ID, nome) }
	}
	f, err := s.abrir(ctx, conta, m, guardado)
	if err != nil {
		return transcritor.Resposta{}, err
	}
	defer f.Close()
	return s.o.Motor.Transcrever(ctx, f)
}

// abrir devolve o áudio: o que o get_media já guardou ou um download para um
// temporário, que some do disco já aqui (o arquivo aberto continua legível).
func (s *Servico) abrir(ctx context.Context, conta string, m mensagens.Mensagem, guardado func() (io.ReadCloser, error)) (io.ReadCloser, error) {
	md := m.Midia
	if guardado != nil {
		if f, err := guardado(); err == nil {
			return f, nil
		}
	}
	if (md.DirectPath == "" && md.URL == "") || len(md.MediaKey) == 0 || len(md.FileSHA256) == 0 || len(md.FileEncSHA256) == 0 {
		return nil, errSemDownload
	}
	f, err := os.CreateTemp(s.o.Temp, "audio-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	err = s.o.Sessoes.Usar(conta, func(c sessoes.Cliente) error {
		return c.BaixarMidia(ctx, sessoes.Midia{
			Tipo: md.Tipo, URL: md.URL, DirectPath: md.DirectPath, MediaKey: md.MediaKey,
			FileSHA256: md.FileSHA256, FileEncSHA256: md.FileEncSHA256, Tamanho: md.Tamanho,
		}, f)
	})
	if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		err = errExpirada
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
