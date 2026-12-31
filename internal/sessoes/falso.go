package sessoes

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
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

	// Agenda simulada.
	proprio  types.JID
	lids     map[string]string // usuário LID → usuário telefone
	contatos map[types.JID]types.ContactInfo
	grupos   map[types.JID]string

	// Envios recebidos, para o teste conferir.
	envios     []EnvioFalso
	reacoes    map[string]string // chat|id → reação atual da conta
	gruposLID  map[types.JID]bool
	descricoes map[types.JID]string
	fotos      map[types.JID]string // grupo → ID da foto atual
	falharFoto int
	falharEnv  int
	erroEnv    error
	numEnviada int

	// CDN simulada: bytes por DirectPath, para BaixarMidia.
	cdn      map[string][]byte
	numCDN   int
	baixadas int
}

// EnvioFalso é uma ação de envio que o falso recebeu.
type EnvioFalso struct {
	// Tipo: texto, reacao, edicao, apagar, midia, grupo_nome, grupo_descricao
	// ou grupo_foto (com o JPEG em Midia.Dados).
	Tipo      string
	Chat      types.JID
	Remetente types.JID // só na reação
	ID        string    // o da mensagem criada (texto) ou o da mensagem alvo
	Texto     string    // texto enviado ou novo (edição), a reação ou a legenda
	Midia     *MidiaFalsa
}

// MidiaFalsa é o arquivo que o falso recebeu num envio de mídia.
type MidiaFalsa struct {
	Tipo     string // EnvioImagem, EnvioVideo, EnvioVoz ou EnvioDocumento
	Nome     string
	Mimetype string
	Tamanho  int64 // o anunciado por quem enviou
	Dados    []byte
	Segundos uint32
	Onda     []byte
}

// ErrMidiaFalsaAusente é o erro de BaixarMidia para um DirectPath que a CDN simulada não tem.
var ErrMidiaFalsaAusente = errors.New("mídia não está na CDN simulada")

// ErrEnvioFalso é a falha que FalharEnvios provoca.
var ErrEnvioFalso = errors.New("falha simulada de envio")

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
	f := &Falso{pasta: pasta, lids: map[string]string{}, contatos: map[types.JID]types.ContactInfo{}, grupos: map[types.JID]string{},
		reacoes: map[string]string{}, gruposLID: map[types.JID]bool{},
		descricoes: map[types.JID]string{}, fotos: map[types.JID]string{}, cdn: map[string][]byte{}}
	if _, err := os.Stat(f.arquivo()); err == nil {
		f.estado.Pareado = true
	}
	return f
}

func (f *Falso) arquivo() string { return filepath.Join(f.pasta, ArquivoSessao) }

// Emitir entrega um evento do whatsmeow (*events.Message, *events.HistorySync,
// *events.Archive…) ao handler, de forma síncrona, como o cliente real.
func (f *Falso) Emitir(evt any) { f.emitir(evt) }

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

// DefinirProprio define o número da conta (JID de telefone).
func (f *Falso) DefinirProprio(jid types.JID) {
	f.mu.Lock()
	f.proprio = jid.ToNonAD()
	f.mu.Unlock()
}

// MapearLID ensina ao store que o LID é daquele telefone.
func (f *Falso) MapearLID(lid, telefone types.JID) {
	f.mu.Lock()
	f.lids[lid.User] = telefone.User
	f.mu.Unlock()
}

// DefinirContato grava os nomes de um contato, como a agenda do store.
func (f *Falso) DefinirContato(jid types.JID, c types.ContactInfo) {
	c.Found = true
	f.mu.Lock()
	f.contatos[jid.ToNonAD()] = c
	f.mu.Unlock()
}

// DefinirGrupo dá o nome que NomeGrupo devolve para o grupo.
func (f *Falso) DefinirGrupo(jid types.JID, nome string) {
	f.mu.Lock()
	f.grupos[jid] = nome
	f.mu.Unlock()
}

func (f *Falso) Agenda() Agenda { return f }

func (f *Falso) Proprio() types.JID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.proprio
}

func (f *Falso) TelefoneDoLID(_ context.Context, lid types.JID) (types.JID, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pn, ok := f.lids[lid.User]
	if !ok {
		return types.JID{}, false
	}
	return types.NewJID(pn, types.DefaultUserServer), true
}

func (f *Falso) MapaLID(context.Context) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := make(map[string]string, len(f.lids))
	for k, v := range f.lids {
		m[k] = v
	}
	return m, nil
}

func (f *Falso) Contato(_ context.Context, jid types.JID) (types.ContactInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.contatos[jid.ToNonAD()]
	return c, ok
}

func (f *Falso) Contatos(context.Context) (map[types.JID]types.ContactInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := make(map[types.JID]types.ContactInfo, len(f.contatos))
	for k, v := range f.contatos {
		m[k] = v
	}
	return m, nil
}

func (f *Falso) NomeGrupo(_ context.Context, grupo types.JID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.grupos[grupo]
}

func (f *Falso) LIDDoTelefone(_ context.Context, telefone types.JID) (types.JID, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for lid, pn := range f.lids {
		if pn == telefone.User {
			return types.NewJID(lid, types.HiddenUserServer), true
		}
	}
	return types.JID{}, false
}

// registrar guarda o envio, ou falha se FalharEnvios pediu.
func (f *Falso) registrar(e EnvioFalso) error {
	if f.falharEnv > 0 {
		f.falharEnv--
		if f.erroEnv != nil {
			return f.erroEnv
		}
		return ErrEnvioFalso
	}
	if !f.estado.Conectado {
		return ErrNaoConectado
	}
	f.envios = append(f.envios, e)
	return nil
}

func (f *Falso) EnviarTexto(_ context.Context, para types.JID, texto string) (Enviada, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("3EB0FA%010d", f.numEnviada+1)
	if err := f.registrar(EnvioFalso{Tipo: "texto", Chat: para, ID: id, Texto: texto}); err != nil {
		return Enviada{}, err
	}
	f.numEnviada++
	return Enviada{ID: id, Em: time.Now()}, nil
}

func (f *Falso) Reagir(_ context.Context, chat, remetente types.JID, id, reacao string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.registrar(EnvioFalso{Tipo: "reacao", Chat: chat, Remetente: remetente, ID: id, Texto: reacao}); err != nil {
		return err
	}
	chave := chat.String() + "|" + id
	if reacao == "" {
		delete(f.reacoes, chave)
	} else {
		f.reacoes[chave] = reacao
	}
	return nil
}

func (f *Falso) Editar(_ context.Context, chat types.JID, id, texto string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registrar(EnvioFalso{Tipo: "edicao", Chat: chat, ID: id, Texto: texto})
}

func (f *Falso) Apagar(_ context.Context, chat types.JID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registrar(EnvioFalso{Tipo: "apagar", Chat: chat, ID: id})
}

func (f *Falso) GrupoPorLID(_ context.Context, grupo types.JID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gruposLID[grupo], nil
}

// DefinirGrupoLID faz GrupoPorLID responder que o grupo endereça por LID.
func (f *Falso) DefinirGrupoLID(grupo types.JID) {
	f.mu.Lock()
	f.gruposLID[grupo] = true
	f.mu.Unlock()
}

func (f *Falso) Grupo(_ context.Context, grupo types.JID) (DadosGrupo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	nome, ok := f.grupos[grupo]
	if !ok {
		return DadosGrupo{}, whatsmeow.ErrGroupNotFound
	}
	return DadosGrupo{Nome: nome, Descricao: f.descricoes[grupo]}, nil
}

func (f *Falso) MudarNomeGrupo(_ context.Context, grupo types.JID, nome string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.registrar(EnvioFalso{Tipo: "grupo_nome", Chat: grupo, Texto: nome}); err != nil {
		return err
	}
	f.grupos[grupo] = nome
	return nil
}

func (f *Falso) MudarDescricaoGrupo(_ context.Context, grupo types.JID, _ DadosGrupo, descricao string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.registrar(EnvioFalso{Tipo: "grupo_descricao", Chat: grupo, Texto: descricao}); err != nil {
		return err
	}
	f.descricoes[grupo] = descricao
	return nil
}

func (f *Falso) MudarFotoGrupo(_ context.Context, grupo types.JID, jpeg []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.falharFoto > 0 {
		f.falharFoto--
		return "", ErrEnvioFalso
	}
	if err := f.registrar(EnvioFalso{Tipo: "grupo_foto", Chat: grupo, Midia: &MidiaFalsa{Dados: jpeg}}); err != nil {
		return "", err
	}
	f.fotos[grupo] = fmt.Sprintf("foto-%d", len(f.envios))
	return f.fotos[grupo], nil
}

func (f *Falso) FotoGrupoIgual(_ context.Context, grupo types.JID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fotos[grupo] == id, nil
}

// FalharFotoGrupo faz as próximas n trocas de foto de grupo falharem.
func (f *Falso) FalharFotoGrupo(n int) {
	f.mu.Lock()
	f.falharFoto = n
	f.mu.Unlock()
}

// TrocarFotoPeloCelular simula o dono trocando a foto do grupo fora do hub.
func (f *Falso) TrocarFotoPeloCelular(grupo types.JID) {
	f.mu.Lock()
	f.fotos[grupo] = "foto-do-celular"
	f.mu.Unlock()
}

// FalharEnvios faz as próximas n ações de envio falharem com ErrEnvioFalso.
func (f *Falso) FalharEnvios(n int) {
	f.mu.Lock()
	f.falharEnv, f.erroEnv = n, nil
	f.mu.Unlock()
}

// FalharEnviosCom faz as próximas n ações de envio falharem com err (o erro
// 463 do WhatsApp, por exemplo).
func (f *Falso) FalharEnviosCom(n int, err error) {
	f.mu.Lock()
	f.falharEnv, f.erroEnv = n, err
	f.mu.Unlock()
}

// Envios devolve as ações de envio recebidas, na ordem.
func (f *Falso) Envios() []EnvioFalso {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]EnvioFalso(nil), f.envios...)
}

// Reacao devolve a reação atual da conta na mensagem ("" se nenhuma).
func (f *Falso) Reacao(chat types.JID, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reacoes[chat.String()+"|"+id]
}

// publicar põe os bytes na CDN simulada e devolve a descrição de download.
func (f *Falso) publicar(tipo string, dados []byte) Midia {
	f.numCDN++
	dp := fmt.Sprintf("/v/t62.falso/%d_n.enc?ccb=11-4&oh=falso&oe=%d", f.numCDN, f.numCDN)
	f.cdn[dp] = append([]byte(nil), dados...)
	h := sha256.Sum256(dados)
	he := sha256.Sum256(append([]byte("cifrado:"), dados...))
	chave := sha256.Sum256([]byte(dp))
	return Midia{
		Tipo: tipo, URL: "https://mmg.whatsapp.net" + dp, DirectPath: dp, MediaKey: chave[:],
		FileSHA256: h[:], FileEncSHA256: he[:], Tamanho: uint64(len(dados)),
	}
}

// PublicarMidia põe um arquivo na CDN simulada, como se alguém o tivesse
// mandado, e devolve os campos de download para gravar na mensagem.
func (f *Falso) PublicarMidia(tipo string, dados []byte) Midia {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.publicar(tipo, dados)
}

// Baixadas conta os downloads de mídia feitos pela CDN simulada.
func (f *Falso) Baixadas() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.baixadas
}

func (f *Falso) BaixarMidia(_ context.Context, m Midia, destino Destino) error {
	f.mu.Lock()
	dados, ok := f.cdn[m.DirectPath]
	conectado := f.estado.Conectado
	if ok && conectado {
		f.baixadas++
	}
	f.mu.Unlock()
	if !conectado {
		return ErrNaoConectado
	}
	if !ok {
		return ErrMidiaFalsaAusente
	}
	_, err := destino.Write(dados)
	return err
}

func (f *Falso) EnviarMidia(_ context.Context, para types.JID, m MidiaEnvio) (Enviada, Midia, error) {
	// Lê fora da trava, como o whatsmeow lê o arquivo antes de enviar.
	dados, err := io.ReadAll(m.Conteudo)
	if err != nil {
		return Enviada{}, Midia{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("3EB0FA%010d", f.numEnviada+1)
	mf := &MidiaFalsa{Tipo: m.Tipo, Nome: m.Nome, Mimetype: m.Mimetype, Tamanho: m.Tamanho, Dados: dados,
		Segundos: m.Segundos, Onda: m.Onda}
	if err := f.registrar(EnvioFalso{Tipo: "midia", Chat: para, ID: id, Texto: m.Legenda, Midia: mf}); err != nil {
		return Enviada{}, Midia{}, err
	}
	f.numEnviada++
	return Enviada{ID: id, Em: time.Now()}, f.publicar(m.Tipo, dados), nil
}
