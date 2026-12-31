// Package conversao cifra o histórico de uma conta que já existia (e desfaz).
// Quase tudo acontece com a conta no ar: as mensagens vão para um banco novo
// enquanto o atual anota o que muda. Só no fim a sessão da conta sai, para
// aplicar a diferença, conferir os dois bancos inteiros e trocar. O que havia
// fica ao lado, em aberto-<data> ou cifrado-<data>, até Encerrar.
package conversao

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

const (
	pastaNova = ".convertendo"
	// pausa entre a sessão sair e o banco fechar, para a última mensagem que
	// chegou terminar de ser gravada.
	pausaPadrao = 2 * time.Second

	prefixoAberto  = "aberto-"
	prefixoCifrado = "cifrado-"
)

// Servico converte contas com o serviço no ar.
type Servico struct {
	Contas  *contas.Store
	Bancos  *mensagens.Bancos
	Gerente *sessoes.Gerente
	OAuth   *oauth.Servico
	Log     *slog.Logger
	// Pausa; zero = 2 s.
	Pausa time.Duration
}

// Resultado resume uma conversão.
type Resultado struct {
	Mensagens, Conversas, Arquivos int
	// Copia foi feita com a conta no ar; Fora, sem ela.
	Copia, Fora time.Duration
}

var (
	errSemChave    = errors.New("a conta ainda não tem chave: o dono precisa existir no provedor de login")
	errEncerrada   = errors.New("a transição desta conta já acabou: a chave não está mais no servidor")
	errJaCifrada   = errors.New("a conta já é cifrada")
	errJaAberta    = errors.New("a conta não é cifrada")
	errAindaAberta = errors.New("a conta ainda não é cifrada")
)

// Cifrar passa a conta a cifrada.
func (s *Servico) Cifrar(ctx context.Context, contaID string) (Resultado, error) {
	return s.converter(ctx, contaID, true)
}

// Desfazer volta a conta a aberta, com o que chegou depois da conversão. Só
// enquanto a transição dela não acaba.
func (s *Servico) Desfazer(ctx context.Context, contaID string) (Resultado, error) {
	return s.converter(ctx, contaID, false)
}

func (s *Servico) converter(ctx context.Context, contaID string, cifrar bool) (r Resultado, err error) {
	publica, privada, err := s.OAuth.ChaveDaConta(ctx, contaID)
	switch {
	case err != nil:
		return r, err
	case publica == nil:
		return r, errSemChave
	case privada == nil:
		return r, errEncerrada
	}
	atual, err := s.Bancos.Da(contaID)
	if err != nil {
		return r, err
	}
	if atual.Cifrado() == cifrar {
		if cifrar {
			return r, errJaCifrada
		}
		return r, errJaAberta
	}
	pasta := s.Contas.Pasta(contaID)
	nova := filepath.Join(pasta, pastaNova)
	if err := limparNova(nova); err != nil {
		return r, err
	}
	defer limparNova(nova)
	inicio := time.Now()
	s.Log.Info("conversão: copiando", "conta", contaID, "cifrar", cifrar)

	novo, err := mensagens.Abrir(nova)
	if err != nil {
		return r, err
	}
	fechado := false
	defer func() {
		if !fechado {
			novo.Fechar()
		}
	}()
	if cifrar {
		if err := novo.Cifrar(ctx, contaID, publica); err != nil {
			return r, err
		}
	}
	de, para := atual.ComChave(privada), novo.ComChave(privada)
	if err := atual.Anotar(ctx); err != nil {
		return r, err
	}
	trocou := false
	defer func() {
		if !trocou {
			// O banco pode ter sido reaberto pela troca que falhou.
			if b, e := s.Bancos.Da(contaID); e == nil {
				_ = b.PararDeAnotar(context.WithoutCancel(ctx))
			}
		}
	}()
	if err := de.CopiarMensagens(ctx, para); err != nil {
		return r, fmt.Errorf("copiar mensagens: %w", err)
	}
	if err := compactar(ctx, para); err != nil {
		return r, err
	}
	r.Copia = time.Since(inicio)

	fora := time.Now()
	s.Log.Info("conversão: conta fora do ar", "conta", contaID)
	err = s.Gerente.Trocar(contaID, func() error {
		pausa := s.Pausa
		if pausa == 0 {
			pausa = pausaPadrao
		}
		time.Sleep(pausa)
		return s.Bancos.Trocar(contaID, func() error {
			// Reabre só aqui dentro: ninguém mais alcança o banco da conta.
			velho, err := mensagens.Abrir(pasta)
			if err != nil {
				return err
			}
			defer func() {
				if velho != nil {
					velho.Fechar()
				}
			}()
			de := velho.ComChave(privada)
			if err := de.CopiarMudancas(ctx, para); err != nil {
				return fmt.Errorf("copiar mudanças: %w", err)
			}
			if err := compactar(ctx, para); err != nil {
				return err
			}
			if r.Mensagens, err = de.Comparar(ctx, para); err != nil {
				return err
			}
			if _, r.Conversas, err = velho.Contagens(ctx); err != nil {
				return err
			}
			if r.Arquivos, err = arquivos.Converter(pasta, nova, de.Chave(), para.Chave(), func(id string) bool {
				tem, err := velho.TemMensagem(ctx, id)
				return err == nil && tem
			}); err != nil {
				return fmt.Errorf("converter arquivos: %w", err)
			}
			if err := velho.PararDeAnotar(ctx); err != nil {
				return err
			}
			err = velho.Fechar()
			velho = nil
			fechado = true
			if err := errors.Join(err, novo.Fechar()); err != nil {
				return err
			}
			prefixo := prefixoCifrado
			if cifrar {
				prefixo = prefixoAberto
			}
			lado, err := pastaAoLado(pasta, prefixo)
			if err != nil {
				return err
			}
			if err := trocar(pasta, nova, lado); err != nil {
				return err
			}
			trocou = true
			return nil
		})
	})
	r.Fora = time.Since(fora)
	if err != nil && trocou {
		s.Log.Error("conta convertida, mas a sessão não voltou", "conta", contaID, "erro", err)
		return r, fmt.Errorf("conta convertida, mas a sessão não voltou: %w", err)
	}
	if err != nil {
		s.Log.Error("conversão falhou: a conta segue como estava", "conta", contaID, "erro", err)
		return r, err
	}
	s.Log.Info("conversão concluída", "conta", contaID, "cifrada", cifrar, "mensagens", r.Mensagens, "arquivos", r.Arquivos,
		"copia_ms", r.Copia.Milliseconds(), "fora_ms", r.Fora.Milliseconds())
	return r, nil
}

func compactar(ctx context.Context, b *mensagens.Banco) error {
	for {
		falta, err := b.Compactar(ctx)
		if err != nil || !falta {
			return err
		}
	}
}

// pastaAoLado cria a pasta que recebe o que havia. O nome não se repete.
func pastaAoLado(pasta, prefixo string) (string, error) {
	base := filepath.Join(pasta, prefixo+time.Now().Format("20060102-150405"))
	for i := 1; ; i++ {
		lado := base
		if i > 1 {
			lado = fmt.Sprintf("%s-%d", base, i)
		}
		if err := os.Mkdir(lado, 0o700); !errors.Is(err, os.ErrExist) {
			return lado, err
		}
	}
}

// itens são o que a conversão substitui na pasta da conta. A sessão fica.
var itens = []string{mensagens.Arquivo, mensagens.Arquivo + "-wal", mensagens.Arquivo + "-shm", arquivos.PastaMidia, arquivos.PastaUploads}

// A troca são vários renames. Estes arquivos, na pasta nova, dizem a Recuperar
// onde ela parou se o processo cair no meio: com saindo (que guarda o nome da
// pasta ao lado) volta o que saiu; com entrando também, termina de entrar.
const (
	marcaSaindo   = "saindo"
	marcaEntrando = "entrando"
)

// trocar guarda o que havia em lado e põe o novo no lugar.
func trocar(pasta, nova, lado string) error {
	if err := gravar(filepath.Join(nova, marcaSaindo), []byte(filepath.Base(lado))); err != nil {
		return err
	}
	err := sincronizar(nova)
	if err == nil {
		err = mover(pasta, lado)
	}
	if err == nil {
		err = errors.Join(sincronizar(lado), sincronizar(pasta))
	}
	if err == nil {
		err = gravar(filepath.Join(nova, marcaEntrando), nil)
	}
	if err != nil {
		return errors.Join(err, desfazerTroca(pasta, nova, lado))
	}
	return terminarTroca(pasta, nova)
}

func desfazerTroca(pasta, nova, lado string) error {
	if err := mover(lado, pasta); err != nil {
		return err
	}
	_ = os.Remove(lado)
	return errors.Join(sincronizar(pasta), os.Remove(filepath.Join(nova, marcaSaindo)))
}

func terminarTroca(pasta, nova string) error {
	if err := errors.Join(sincronizar(nova), mover(nova, pasta), sincronizar(pasta)); err != nil {
		return err
	}
	// Primeiro a marca: sem ela, uma queda daqui em diante não desfaz nada.
	if err := os.Remove(filepath.Join(nova, marcaSaindo)); err != nil {
		return err
	}
	return os.RemoveAll(nova)
}

func mover(de, para string) error {
	for _, n := range itens {
		if err := os.Rename(filepath.Join(de, n), filepath.Join(para, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func sincronizar(pasta string) error {
	d, err := os.Open(pasta)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// limparNova apaga a pasta da conversão, menos se uma troca parou no meio dela.
func limparNova(nova string) error {
	if _, err := os.Stat(filepath.Join(nova, marcaSaindo)); err == nil {
		return errors.New("uma troca anterior parou no meio: reinicie o serviço")
	}
	return os.RemoveAll(nova)
}

// Recuperar termina ou desfaz a troca que uma queda interrompeu e apaga a
// conversão que ficou pela metade. Rode antes de abrir os bancos.
func Recuperar(ctx context.Context, cs *contas.Store, log *slog.Logger) error {
	lista, err := cs.Listar(ctx)
	if err != nil {
		return err
	}
	for _, c := range lista {
		pasta := cs.Pasta(c.ID)
		nova := filepath.Join(pasta, pastaNova)
		if _, err := os.Stat(nova); errors.Is(err, os.ErrNotExist) {
			continue
		}
		lado, err := os.ReadFile(filepath.Join(nova, marcaSaindo))
		switch {
		case errors.Is(err, os.ErrNotExist):
			err = os.RemoveAll(nova)
		case err != nil:
		default:
			if _, e := os.Stat(filepath.Join(nova, marcaEntrando)); e == nil {
				err = terminarTroca(pasta, nova)
			} else if err = desfazerTroca(pasta, nova, filepath.Join(pasta, filepath.Base(string(lado)))); err == nil {
				err = os.RemoveAll(nova)
			}
		}
		if err != nil {
			return fmt.Errorf("conversão interrompida da conta %s: %w", c.ID, err)
		}
		log.Warn("conversão interrompida: conta posta em ordem", "conta", c.ID)
	}
	return nil
}

// deLado lista as cópias que as conversões da conta deixaram.
func (s *Servico) deLado(contaID string) ([]string, error) {
	l, err := os.ReadDir(s.Contas.Pasta(contaID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var nomes []string
	for _, e := range l {
		if e.IsDir() && (strings.HasPrefix(e.Name(), prefixoAberto) || strings.HasPrefix(e.Name(), prefixoCifrado)) {
			nomes = append(nomes, e.Name())
		}
	}
	return nomes, err
}

// Encerrar acaba a transição de uma conta cifrada: apaga a chave aberta e as
// cópias que ficaram ao lado. Os conectores que não têm a chave precisam
// reconectar; devolve quantos. Não tem volta.
func (s *Servico) Encerrar(ctx context.Context, contaID string) (cortados int, err error) {
	b, err := s.Bancos.Da(contaID)
	if err != nil {
		return 0, err
	}
	if !b.Cifrado() {
		return 0, errAindaAberta
	}
	publica, _, err := s.OAuth.ChaveDaConta(ctx, contaID)
	if err != nil {
		return 0, err
	}
	// Com outra chave, ninguém abriria a conta depois.
	if !b.MesmaChave(publica) {
		return 0, errors.New("o banco foi cifrado para outra chave")
	}
	l, err := s.OAuth.EncerrarTransicao(ctx, contaID)
	if err != nil {
		return len(l), err
	}
	lado, err := s.deLado(contaID)
	for _, n := range lado {
		err = errors.Join(err, os.RemoveAll(filepath.Join(s.Contas.Pasta(contaID), n)))
	}
	return len(l), err
}

// Estado descreve as contas, uma por linha, para quem opera.
func (s *Servico) Estado(ctx context.Context) (string, error) {
	lista, err := s.Contas.Listar(ctx)
	if err != nil {
		return "", err
	}
	var t strings.Builder
	for _, c := range lista {
		b, err := s.Bancos.Da(c.ID)
		if err != nil {
			return "", err
		}
		n, _, err := b.Contagens(ctx)
		if err != nil {
			return "", err
		}
		publica, privada, err := s.OAuth.ChaveDaConta(ctx, c.ID)
		if err != nil {
			return "", err
		}
		sem, usado, err := s.OAuth.SemChave(ctx, c.ID)
		if err != nil {
			return "", err
		}
		situacao := "aberta"
		if b.Cifrado() {
			situacao = "cifrada"
		}
		switch {
		case publica == nil:
			situacao += ", sem chave"
		case privada != nil:
			situacao += ", em transição"
		}
		fmt.Fprintf(&t, "%s  %s\n    %s, %d mensagens", c.ID, c.Email, situacao, n)
		if sem > 0 {
			fmt.Fprintf(&t, "; %d conector(es) sem a chave", sem)
			if !usado.IsZero() {
				fmt.Fprintf(&t, ", último uso %s", usado.In(mensagens.Brasilia).Format("02/01 15:04"))
			}
		}
		if l, _ := s.deLado(c.ID); len(l) > 0 {
			fmt.Fprintf(&t, "; ao lado: %s", strings.Join(l, ", "))
		}
		t.WriteString("\n")
	}
	return t.String(), nil
}

// NascerCifrada prepara uma conta ainda sem mensagens: cria a chave dela, se
// falta, e reabre o banco vazio para Bancos.ChaveNova o cifrar. Sem chave a conta
// pareia aberta, e o Estado mostra.
func (s *Servico) NascerCifrada(ctx context.Context, c contas.Conta) {
	b, err := s.Bancos.Da(c.ID)
	if err != nil || b.Cifrado() {
		return
	}
	if n, _, err := b.Contagens(ctx); err != nil || n > 0 {
		return
	}
	if _, err := s.OAuth.GarantirChave(ctx, c); err != nil {
		s.Log.Warn("conta nova sem chave: vai parear aberta", "conta", c.ID, "erro", err)
		return
	}
	if err := s.Bancos.Trocar(c.ID, func() error { return nil }); err != nil {
		s.Log.Warn("conta nova: reabrir o banco", "conta", c.ID, "erro", err)
	}
}
