// Package arquivos guarda a mídia de cada conta e serve os links temporários
// de /arquivos: download (/arquivos/d/<token>, GET/HEAD com Range) e upload
// (/arquivos/u/<token>, PUT ou POST com o corpo cru, uso único).
//
// Cada conta tem o próprio store dentro da pasta dela: midia/<chat>/<id>_<nome>
// (o que o get_media baixou) e uploads/<pasta>/<nome> (o que chegou por link
// ou por URL). A raiz da pasta, com sessão.db e mensagens.db, nunca sai por
// aqui, nem arquivo *.db ou symlink.
//
// O token (256 bits, só em memória, 30 min) é a credencial: a borda deixa
// /arquivos/* passar sem SSO, e estas rotas nunca leem Remote-Email. O log
// leva só uma marca do token (hash curto), nunca o token.
//
// Em conta cifrada os arquivos ficam cifrados e sem o nome no disco
// (guardado.go). O link leva na memória a chave de um arquivo só.
package arquivos

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Limites padrão (os mesmos do fork).
const (
	// MaxBase64Padrao é o maior arquivo aceito em base64 no send_file.
	MaxBase64Padrao = 25_000_000
	// MaxArquivoPadrao é o limite do WhatsApp para documento.
	MaxArquivoPadrao = 2_000_000_000
	// MaxConteudoPadrao é o maior arquivo devolvido em base64 pelo get_media.
	MaxConteudoPadrao = 15_000_000
	// CotaUploadsPadrao é o espaço de uploads de cada conta.
	CotaUploadsPadrao = 8_000_000_000
	DuracaoLinkPadrao = 30 * time.Minute
	// GuardaUploadPadrao é por quanto tempo um arquivo recebido fica guardado.
	GuardaUploadPadrao = 6 * time.Hour
	// MaxNaConversa: acima disso foto, vídeo e voz vão como documento.
	MaxNaConversa = 16 << 20

	// PastaMidia e PastaUploads são as únicas subpastas da conta que saem por aqui.
	PastaMidia   = "midia"
	PastaUploads = "uploads"

	maxLinks      = 1000
	maxRedirects  = 5
	tamanhoInicio = 512
)

// Opcoes são as dependências e os limites; zero vale o padrão.
type Opcoes struct {
	// Pasta dá a pasta de cada conta (contas.Store.Pasta).
	Pasta func(contaID string) string
	Log   *slog.Logger
	// Agora é o relógio (os testes avançam o tempo por ele).
	Agora func() time.Time

	MaxBase64    int64
	MaxArquivo   int64
	MaxConteudo  int64
	CotaUploads  int64
	DuracaoLink  time.Duration
	GuardaUpload time.Duration

	// IPPermitido decide os endereços que o send_file por URL pode alcançar;
	// nil aceita só endereços públicos.
	IPPermitido func(netip.Addr) bool
	// Resolver resolve os nomes das URLs; nil usa o DNS do sistema.
	Resolver func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Servico é o store de arquivos das contas e os links temporários.
type Servico struct {
	o          Opcoes
	log        *slog.Logger
	transporte *http.Transport

	mu    sync.Mutex
	links map[string]*link
}

// Novo monta o serviço.
func Novo(o Opcoes) *Servico {
	if o.Pasta == nil {
		panic("arquivos: Opcoes.Pasta é obrigatória")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Agora == nil {
		o.Agora = time.Now
	}
	padrao := func(v *int64, p int64) {
		if *v <= 0 {
			*v = p
		}
	}
	padrao(&o.MaxBase64, MaxBase64Padrao)
	padrao(&o.MaxArquivo, MaxArquivoPadrao)
	padrao(&o.MaxConteudo, MaxConteudoPadrao)
	padrao(&o.CotaUploads, CotaUploadsPadrao)
	if o.DuracaoLink <= 0 {
		o.DuracaoLink = DuracaoLinkPadrao
	}
	if o.GuardaUpload <= 0 {
		o.GuardaUpload = GuardaUploadPadrao
	}
	if o.IPPermitido == nil {
		o.IPPermitido = Publico
	}
	if o.Resolver == nil {
		o.Resolver = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	s := &Servico{o: o, log: o.Log, links: map[string]*link{}}
	s.transporte = s.novoTransporte()
	return s
}

// MaxBase64 é o maior arquivo aceito em base64 no send_file.
func (s *Servico) MaxBase64() int64 { return s.o.MaxBase64 }

// MaxConteudo é o maior arquivo que o get_media devolve em base64.
func (s *Servico) MaxConteudo() int64 { return s.o.MaxConteudo }

var (
	errForaDoStore  = errors.New("file_path precisa ser um arquivo do store da conta (o path de get_media ou o file_path de um upload)")
	errNaoExiste    = errors.New("arquivo não encontrado no store da conta")
	errMaiorQueLim  = errors.New("arquivo maior que o limite")
	errArquivoVazio = errors.New("arquivo vazio")
)

// raiz devolve a pasta da conta já sem symlinks, criando-a se preciso.
func (s *Servico) raiz(conta string) (string, error) {
	p := s.o.Pasta(conta)
	if err := os.MkdirAll(p, 0o700); err != nil {
		return "", err
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(r)
}

// NoStore confere um caminho dado pelo agente: relativo à pasta da conta ou
// absoluto dentro dela, só em midia/ ou uploads/, arquivo comum, sem symlink
// no caminho e sem ser banco. Devolve o caminho absoluto e o relativo.
func (s *Servico) NoStore(conta, caminho string) (abs, rel string, info fs.FileInfo, err error) {
	raiz, err := s.raiz(conta)
	if err != nil {
		return "", "", nil, err
	}
	p := strings.TrimSpace(caminho)
	if p == "" {
		return "", "", nil, errForaDoStore
	}
	if filepath.IsAbs(p) {
		p = filepath.Clean(p)
		// Aceita também o caminho pela pasta da conta antes de resolver symlinks.
		if orig, err := filepath.Abs(s.o.Pasta(conta)); err == nil && orig != raiz {
			if r, err := filepath.Rel(orig, p); err == nil && !strings.HasPrefix(r, "..") {
				p = filepath.Join(raiz, r)
			}
		}
	} else {
		p = filepath.Join(raiz, p)
	}
	rel, err = filepath.Rel(raiz, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", nil, errForaDoStore
	}
	partes := strings.Split(rel, string(filepath.Separator))
	if len(partes) < 2 || (partes[0] != PastaMidia && partes[0] != PastaUploads) {
		return "", "", nil, errForaDoStore
	}
	base := strings.ToLower(filepath.Base(p))
	for _, suf := range []string{".db", ".db-wal", ".db-shm", ".db-journal"} {
		if strings.HasSuffix(base, suf) {
			return "", "", nil, errForaDoStore
		}
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", "", nil, errNaoExiste
	}
	if real != p {
		return "", "", nil, errForaDoStore
	}
	info, err = os.Lstat(p)
	if err != nil {
		return "", "", nil, errNaoExiste
	}
	if !info.Mode().IsRegular() {
		return "", "", nil, errForaDoStore
	}
	return p, filepath.ToSlash(rel), info, nil
}

// novaPastaDeUpload cria uploads/<hex> na conta, exclusiva de um arquivo.
func (s *Servico) novaPastaDeUpload(conta string) (string, error) {
	raiz, err := s.raiz(conta)
	if err != nil {
		return "", err
	}
	up := filepath.Join(raiz, PastaUploads)
	if err := os.MkdirAll(up, 0o700); err != nil {
		return "", err
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	p := filepath.Join(up, hex.EncodeToString(b))
	if err := os.Mkdir(p, 0o700); err != nil {
		return "", err
	}
	return p, nil
}

// apagar remove o arquivo e a pasta de upload dele, se ficou vazia.
func apagar(caminho string) {
	_ = os.Remove(caminho)
	_ = os.Remove(filepath.Dir(caminho))
}

// usoDeUploads soma o tamanho dos uploads da conta.
func (s *Servico) usoDeUploads(conta string) int64 {
	raiz, err := s.raiz(conta)
	if err != nil {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(filepath.Join(raiz, PastaUploads), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				total += i.Size()
			}
		}
		return nil
	})
	return total
}

// limparUploads apaga as pastas de upload mais velhas que o prazo de guarda.
func (s *Servico) limparUploads(conta string) {
	raiz, err := s.raiz(conta)
	if err != nil {
		return
	}
	up := filepath.Join(raiz, PastaUploads)
	itens, err := os.ReadDir(up)
	if err != nil {
		return
	}
	limite := s.o.Agora().Add(-s.o.GuardaUpload)
	for _, it := range itens {
		if !it.IsDir() {
			continue
		}
		info, err := it.Info()
		if err == nil && info.ModTime().Before(limite) {
			_ = os.RemoveAll(filepath.Join(up, it.Name()))
		}
	}
}

// Midia devolve o arquivo da mídia de uma mensagem, baixando com baixar na
// primeira vez: midia/<chat>/<id>_<nome>, ou midia/<chat>/<id> em conta
// cifrada. O download vai para um temporário na mesma pasta e só vira o arquivo
// final quando termina.
func (s *Servico) Midia(conta string, k mensagens.Chave, chat, id, nome string, baixar func(sessoes.Destino) error) (Guardado, error) {
	raiz, err := s.raiz(conta)
	if err != nil {
		return Guardado{}, err
	}
	pasta := filepath.Join(raiz, PastaMidia, nomeDePasta(chat))
	abs := filepath.Join(pasta, nomeDePasta(id)+"_"+nome)
	if k.Publica != nil {
		abs = filepath.Join(pasta, nomeDePasta(id))
	}
	rel := filepath.ToSlash(filepath.Join(PastaMidia, nomeDePasta(chat), filepath.Base(abs)))
	if info, err := os.Lstat(abs); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return guardado(abs, rel, k)
	}
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		return Guardado{}, err
	}
	tmp, err := os.CreateTemp(pasta, ".baixando-*")
	if err != nil {
		return Guardado{}, err
	}
	defer os.Remove(tmp.Name())
	if k.Publica == nil {
		err = baixar(tmp)
	} else {
		err = baixarCifrado(tmp, pasta, k, nome, baixar)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Guardado{}, err
	}
	if err := os.Rename(tmp.Name(), abs); err != nil {
		return Guardado{}, err
	}
	return guardado(abs, rel, k)
}

// baixarCifrado baixa para um rascunho e passa dele para o arquivo cifrado: a
// mídia em claro não chega ao disco.
func baixarCifrado(tmp io.Writer, pasta string, k mensagens.Chave, nome string, baixar func(sessoes.Destino) error) error {
	r, err := cofre.NovoRascunho(pasta)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := baixar(r); err != nil {
		return err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	e, err := cofre.NovoEscritorArquivo(tmp, k.Publica, k.Conta, nome)
	if err != nil {
		return err
	}
	if _, err := io.Copy(e, r); err != nil {
		return err
	}
	return e.Close()
}

// AbrirMidia abre a mídia que Midia já guardou em conta aberta; os.ErrNotExist
// se ela não foi baixada.
func (s *Servico) AbrirMidia(conta, chat, id, nome string) (*os.File, error) {
	raiz, err := s.raiz(conta)
	if err != nil {
		return nil, err
	}
	abs := filepath.Join(raiz, PastaMidia, nomeDePasta(chat), nomeDePasta(id)+"_"+nome)
	if info, err := os.Lstat(abs); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, os.ErrNotExist
	}
	return os.Open(abs)
}

// nomeDePasta deixa só caracteres que não montam caminho.
func nomeDePasta(s string) string {
	out := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '@' {
			return r
		}
		return '_'
	}, s)
	if out == "" || strings.HasPrefix(out, ".") {
		out = "_" + out
	}
	return out
}

func limiteTexto(n int64) string {
	switch {
	case n >= 1_000_000_000 && n%1_000_000_000 == 0:
		return fmt.Sprintf("%d GB", n/1_000_000_000)
	case n >= 1_000_000 && n%1_000_000 == 0:
		return fmt.Sprintf("%d MB", n/1_000_000)
	}
	return fmt.Sprintf("%d bytes", n)
}
