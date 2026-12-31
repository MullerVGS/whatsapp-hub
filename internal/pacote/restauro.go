package pacote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
)

// pastaRestauro guarda, dentro do DATA_DIR, os pacotes à espera do dono.
const pastaRestauro = "restaurar"

// Preparar deixa os pacotes de pasta (como a ferramenta de backup devolve)
// prontos no DATA_DIR, com o serviço parado. Eles continuam fechados: cada conta
// volta quando o dono entra ou o agente dele chama. Sem conta, restaura tudo num
// DATA_DIR vazio; com conta, só ela, e os bancos que ela tem hoje vão para uma
// pasta ao lado. Devolve quantas contas ficaram à espera.
func Preparar(pasta, dataDir, conta string, agora time.Time) (int, error) {
	espera := filepath.Join(dataDir, pastaRestauro)
	if err := os.MkdirAll(espera, 0o700); err != nil {
		return 0, err
	}
	hub := filepath.Join(dataDir, ArquivoHub)
	_, err := os.Stat(hub)
	existe := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if conta != "" {
		if !existe {
			return 0, errors.New("não há hub.db: restaure tudo antes, sem --conta")
		}
		if strings.ContainsAny(conta, `/\.`) {
			return 0, errors.New("conta inválida")
		}
		if err := copiarPara(filepath.Join(pasta, conta+Extensao), espera); err != nil {
			return 0, err
		}
		return 1, afastar(filepath.Join(dataDir, "contas", conta), agora)
	}
	if existe {
		return 0, errors.New("já há dados aqui: use --conta para uma só, ou um DATA_DIR vazio")
	}
	pacotes, err := filepath.Glob(filepath.Join(pasta, "*"+Extensao))
	if err != nil {
		return 0, err
	}
	if len(pacotes) == 0 {
		return 0, errors.New("nenhum pacote na pasta")
	}
	for _, p := range pacotes {
		if err := copiarPara(p, espera); err != nil {
			return 0, err
		}
	}
	// Por último: sem ele o serviço não reconhece ninguém, e dá para repetir.
	return len(pacotes), copiarArquivo(filepath.Join(pasta, ArquivoHub), hub)
}

func copiarPara(origem, pasta string) error {
	destino := filepath.Join(pasta, filepath.Base(origem))
	if err := os.Remove(destino); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return copiarArquivo(origem, destino)
}

// afastar guarda os bancos atuais da conta em antes-da-restauracao-<data>.
func afastar(pasta string, agora time.Time) error {
	itens, err := os.ReadDir(pasta)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	fora := filepath.Join(pasta, "antes-da-restauracao-"+agora.Format("20060102-150405"))
	for _, it := range itens {
		if it.IsDir() || !strings.Contains(it.Name(), ".db") {
			continue
		}
		if err := os.MkdirAll(fora, 0o700); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(pasta, it.Name()), filepath.Join(fora, it.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Espera são as contas com pacote à espera da chave do dono.
type Espera struct {
	dataDir string
	log     *slog.Logger
	// trocar para a conta, roda f e a religa.
	trocar func(contaID string, f func() error) error

	// fazendo serializa as restaurações; mu guarda só o mapa, para as outras
	// contas não esperarem por uma.
	fazendo sync.Mutex
	mu      sync.Mutex
	ids     map[string]bool
}

// Esperando lê o DATA_DIR. trocar precisa soltar os bancos da conta, rodar a
// função e subir a sessão de novo.
func Esperando(dataDir string, log *slog.Logger, trocar func(contaID string, f func() error) error) (*Espera, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	e := &Espera{dataDir: dataDir, log: log, trocar: trocar, ids: map[string]bool{}}
	l, err := filepath.Glob(filepath.Join(dataDir, pastaRestauro, "*"+Extensao))
	for _, p := range l {
		e.ids[strings.TrimSuffix(filepath.Base(p), Extensao)] = true
	}
	return e, err
}

// Contas diz quantas esperam.
func (e *Espera) Contas() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.ids)
}

// Falta diz se a conta espera.
func (e *Espera) Falta(contaID string) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ids[contaID]
}

// Chave recebe a privada de uma conta quando alguém a abre e, se há um pacote à
// espera, restaura na hora. Um pacote que não abre fica no disco e só é tentado
// de novo depois de um reinício.
func (e *Espera) Chave(ctx context.Context, contaID string, privada []byte) {
	if len(privada) == 0 || !e.Falta(contaID) {
		return
	}
	e.fazendo.Lock()
	defer e.fazendo.Unlock()
	if !e.Falta(contaID) {
		return // outra chamada restaurou enquanto esta esperava
	}
	defer func() {
		e.mu.Lock()
		delete(e.ids, contaID)
		e.mu.Unlock()
	}()
	inicio := time.Now()
	// Quem chamou pode desistir; a restauração não fica pela metade.
	if err := e.restaurar(context.WithoutCancel(ctx), contaID, privada); err != nil {
		e.log.Error("restauração da conta", "conta", contaID, "erro", err)
		return
	}
	e.log.Info("conta restaurada", "conta", contaID, "ms", time.Since(inicio).Milliseconds())
}

func (e *Espera) restaurar(ctx context.Context, contaID string, privada []byte) error {
	caminho := filepath.Join(e.dataDir, pastaRestauro, contaID+Extensao)
	pasta := filepath.Join(e.dataDir, "contas", contaID)
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(pasta, ".restaurando-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := Abrir(ctx, caminho, contaID, privada, tmp); errors.Is(err, cofre.ErrNaoAbre) {
		return errors.New("o pacote não abre com a chave atual da conta")
	} else if err != nil {
		return err
	}
	if err := e.trocar(contaID, func() error {
		// O serviço no ar pode ter criado bancos vazios para a conta.
		if err := afastar(pasta, time.Now()); err != nil {
			return err
		}
		for _, nome := range Bancos {
			err := os.Rename(filepath.Join(tmp, nome), filepath.Join(pasta, nome))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("pôr no lugar: %w", err)
	}
	return os.Remove(caminho)
}
