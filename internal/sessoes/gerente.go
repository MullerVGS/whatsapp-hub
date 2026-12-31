package sessoes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// ArquivoSessao é o store do whatsmeow dentro da pasta da conta.
const ArquivoSessao = "sessão.db"

// Situacao é o que o painel mostra da sessão de uma conta.
type Situacao struct {
	Pareado   bool
	Conectado bool
	// Pareando: há um pareamento aberto; QR e Codigo valem enquanto ele durar.
	Pareando bool
	QR       string
	Codigo   string
	// Aviso explica o último problema (código expirado, sessão encerrada no celular…).
	Aviso string
	// Numero é o telefone da conta pareada, só dígitos com DDI (vazio se não pareada).
	Numero string
	// Ban é o ban temporário em vigor (nil sem ban).
	Ban *Ban
}

// Ban é um ban temporário do WhatsApp em vigor.
type Ban struct {
	// Codigo é o motivo que o WhatsApp mandou (101 muitos desconhecidos, 102
	// bloqueios, 103 grupos, 104 mesma mensagem, 106 lista de transmissão).
	Codigo int
	// Ate é quando o ban acaba; zero se o WhatsApp não informou.
	Ate time.Time
}

// Gerente mantém um cliente por conta e um supervisor por conta pareada, que
// reconecta com backoff e recupera pânicos sem afetar as outras contas.
type Gerente struct {
	// Ajustes; os padrões valem para produção e os testes encurtam.
	BackoffMin, BackoffMax time.Duration
	// EsperaConexao é quanto esperar a conexão confirmar depois de Conectar.
	EsperaConexao time.Duration
	// EsperaCodigo é quanto Parear espera o QR e o código.
	EsperaCodigo time.Duration
	// VerificarACada é o intervalo da conferência de conexão viva.
	VerificarACada time.Duration
	// DuracaoPareamento limita um pareamento aberto.
	DuracaoPareamento time.Duration

	contas  *contas.Store
	fabrica Fabrica
	log     *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	sessoes  map[string]*sessao
	ouvintes []Ouvinte
}

// Ouvinte recebe todos os eventos de cada conta, fora das travas do gerente,
// com a agenda do cliente que os emitiu. É chamado de forma síncrona, na ordem
// em que o cliente entrega; um pânico nele é recuperado e não afeta a conta.
type Ouvinte func(contaID string, agenda Agenda, evt any)

// Ouvir registra um ouvinte; chame antes de Iniciar e de qualquer pareamento.
func (g *Gerente) Ouvir(o Ouvinte) {
	g.mu.Lock()
	g.ouvintes = append(g.ouvintes, o)
	g.mu.Unlock()
}

// NovoGerente cria o gerente; nenhuma conta conecta antes de Iniciar ou Parear.
func NovoGerente(c *contas.Store, f Fabrica, log *slog.Logger) *Gerente {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Gerente{
		BackoffMin:        2 * time.Second,
		BackoffMax:        5 * time.Minute,
		EsperaConexao:     time.Minute,
		EsperaCodigo:      30 * time.Second,
		VerificarACada:    30 * time.Second,
		DuracaoPareamento: 5 * time.Minute,
		contas:            c,
		fabrica:           f,
		log:               log,
		ctx:               ctx,
		cancel:            cancel,
		sessoes:           map[string]*sessao{},
	}
}

type sessao struct {
	id, pasta string

	mu        sync.Mutex
	mudou     chan struct{} // fechado e trocado a cada mudança
	cliente   Cliente
	queda     bool
	deslogado bool
	parado    bool // outra conexão assumiu: não reconectar até reiniciar
	banidaAte time.Time
	// ban é o último ban temporário, até a próxima conexão.
	ban        *Ban
	removida   bool
	pareamento *pareamento
	aviso      string

	supCancel context.CancelFunc
	supFim    chan struct{}
}

type pareamento struct {
	qr, codigo string
	erroCodigo bool
	cancel     context.CancelFunc
}

// avisar acorda quem espera mudança; chamar com s.mu travado.
func (s *sessao) avisar() {
	close(s.mudou)
	s.mudou = make(chan struct{})
}

// esperar devolve quando pronto() é verdadeiro (avaliado com s.mu travado),
// ou erro no fim do prazo (limite 0 = sem prazo) ou do contexto. Reavalia a
// cada mudança e, se tick > 0, também periodicamente.
func (s *sessao) esperar(ctx context.Context, limite, tick time.Duration, pronto func() bool) error {
	var prazo <-chan time.Time
	if limite > 0 {
		t := time.NewTimer(limite)
		defer t.Stop()
		prazo = t.C
	}
	var batida <-chan time.Time
	if tick > 0 {
		t := time.NewTicker(tick)
		defer t.Stop()
		batida = t.C
	}
	for {
		s.mu.Lock()
		ok, ch := pronto(), s.mudou
		s.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ch:
		case <-batida:
		case <-prazo:
			return errPrazo
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

var errPrazo = errors.New("prazo esgotado")

// errPanico é um pânico recuperado numa chamada ao cliente.
type errPanico struct{ valor any }

func (e errPanico) Error() string { return fmt.Sprintf("pânico no cliente: %v", e.valor) }

// protegido roda f recuperando pânico como errPanico.
func (g *Gerente) protegido(contaID string, f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			g.log.Error("pânico recuperado", "conta", contaID, "valor", fmt.Sprint(v), "pilha", string(debug.Stack()))
			err = errPanico{v}
		}
	}()
	return f()
}

// Iniciar conecta as contas que já têm sessão pareada.
func (g *Gerente) Iniciar(ctx context.Context) error {
	lista, err := g.contas.Listar(ctx)
	if err != nil {
		return err
	}
	for _, c := range lista {
		if err := g.subir(c.ID); err != nil {
			g.log.Error("abrir sessão", "conta", c.ID, "erro", err)
		}
	}
	return nil
}

// Parar encerra supervisores, pareamentos e clientes.
func (g *Gerente) Parar() {
	g.cancel()
	g.mu.Lock()
	lista := make([]*sessao, 0, len(g.sessoes))
	for _, s := range g.sessoes {
		lista = append(lista, s)
	}
	g.mu.Unlock()
	for _, s := range lista {
		g.pararSupervisor(s)
		s.mu.Lock()
		if s.pareamento != nil {
			s.pareamento.cancel()
		}
		c := s.cliente
		s.mu.Unlock()
		_ = g.protegido(s.id, func() error { c.Fechar(); return nil })
	}
}

// sessao devolve a sessão da conta, criando o cliente na primeira vez.
func (g *Gerente) sessao(contaID string) (*sessao, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s, ok := g.sessoes[contaID]; ok {
		return s, nil
	}
	s := &sessao{id: contaID, pasta: g.contas.Pasta(contaID), mudou: make(chan struct{})}
	c, err := g.novoCliente(s)
	if err != nil {
		return nil, err
	}
	s.cliente = c
	g.sessoes[contaID] = s
	return s, nil
}

func (g *Gerente) novoCliente(s *sessao) (Cliente, error) {
	var c Cliente
	err := g.protegido(s.id, func() error {
		var err error
		c, err = g.fabrica(s.id, s.pasta)
		if err != nil {
			return err
		}
		c.AoEvento(func(evt any) { g.tratarEvento(s, c, evt) })
		return nil
	})
	return c, err
}

// Situacao devolve o estado da conta para o painel.
func (g *Gerente) Situacao(contaID string) Situacao {
	g.mu.Lock()
	s, ok := g.sessoes[contaID]
	g.mu.Unlock()
	if !ok {
		// Conta sem cliente carregado: nunca pareou nesta execução nem tinha sessão ao subir.
		return Situacao{}
	}
	s.mu.Lock()
	sit := g.situacao(s)
	c := s.cliente
	s.mu.Unlock()
	if sit.Pareado {
		// A agenda pode travar o cliente: fora de s.mu.
		_ = g.protegido(contaID, func() error { sit.Numero = c.Agenda().Proprio().User; return nil })
	}
	return sit
}

func (g *Gerente) situacao(s *sessao) Situacao {
	var e Estado
	_ = g.protegido(s.id, func() error { e = s.cliente.Estado(); return nil })
	sit := Situacao{Pareado: e.Pareado, Conectado: e.Conectado, Aviso: s.aviso}
	if p := s.pareamento; p != nil {
		sit.Pareando, sit.QR, sit.Codigo = true, p.qr, p.codigo
	}
	if b := s.ban; b != nil && (b.Ate.IsZero() || time.Now().Before(b.Ate)) {
		copia := *b
		sit.Ban = &copia
	}
	return sit
}

// Usar roda f com o cliente da conta, se ela está conectada; senão devolve
// ErrNaoConectado sem chamar f. Um pânico no cliente vira erro e não derruba
// quem chamou. É por aqui que as tools MCP enviam.
func (g *Gerente) Usar(contaID string, f func(Cliente) error) error {
	g.mu.Lock()
	s, ok := g.sessoes[contaID]
	g.mu.Unlock()
	if !ok {
		return ErrNaoConectado
	}
	s.mu.Lock()
	c := s.cliente
	s.mu.Unlock()
	var conectado bool
	if err := g.protegido(contaID, func() error { conectado = c.Estado().Conectado; return nil }); err != nil {
		return err
	}
	if !conectado {
		return ErrNaoConectado
	}
	return g.protegido(contaID, func() error { return f(c) })
}

// Parear pede QR e código para o telefone e espera os dois (até EsperaCodigo).
// O pareamento segue em segundo plano; Situacao mostra o andamento.
func (g *Gerente) Parear(ctx context.Context, contaID, telefone string) (Situacao, error) {
	tel, err := NormalizarTelefone(telefone)
	if err != nil {
		return g.Situacao(contaID), err
	}
	s, err := g.sessao(contaID)
	if err != nil {
		return Situacao{}, err
	}
	s.mu.Lock()
	c := s.cliente
	if c.Estado().Pareado {
		sit := g.situacao(s)
		s.mu.Unlock()
		return sit, ErrJaPareado
	}
	if s.pareamento != nil {
		s.pareamento.cancel()
	}
	pctx, cancel := context.WithTimeout(g.ctx, g.DuracaoPareamento)
	p := &pareamento{cancel: cancel}
	s.pareamento, s.aviso, s.deslogado, s.parado = p, "", false, false
	s.avisar()
	s.mu.Unlock()

	var eventos <-chan EventoPareamento
	err = g.protegido(contaID, func() error {
		var err error
		eventos, err = c.Parear(pctx, tel)
		return err
	})
	if err != nil {
		cancel()
		g.log.Warn("pedir pareamento", "conta", contaID, "erro", err)
		s.mu.Lock()
		if s.pareamento == p {
			s.pareamento = nil
			s.aviso = "Não foi possível pedir o código. Tente de novo."
			s.avisar()
		}
		sit := g.situacao(s)
		s.mu.Unlock()
		return sit, err
	}
	g.log.Info("pareamento aberto", "conta", contaID)
	go g.acompanharPareamento(s, p, eventos)

	_ = s.esperar(ctx, g.EsperaCodigo, 0, func() bool {
		return s.pareamento != p || (p.qr != "" && (p.codigo != "" || p.erroCodigo))
	})
	return g.Situacao(contaID), nil
}

func (g *Gerente) acompanharPareamento(s *sessao, p *pareamento, eventos <-chan EventoPareamento) {
	defer p.cancel()
	fim, motivo := FimExpirou, error(nil)
	_ = g.protegido(s.id, func() error {
		for ev := range eventos {
			s.mu.Lock()
			if s.pareamento == p {
				if ev.QR != "" {
					p.qr = ev.QR
				}
				if ev.Codigo != "" {
					p.codigo = ev.Codigo
				}
				if ev.ErroCodigo != nil {
					p.erroCodigo = true
					s.aviso = "O código não saiu; use o QR ou peça de novo."
				}
				s.avisar()
			}
			s.mu.Unlock()
			if ev.ErroCodigo != nil {
				g.log.Warn("código de pareamento", "conta", s.id, "erro", ev.ErroCodigo)
			}
			if ev.Fim != FimNenhum {
				fim, motivo = ev.Fim, ev.Erro
				return nil
			}
		}
		return nil
	})

	s.mu.Lock()
	atual := s.pareamento == p
	if atual {
		s.pareamento = nil
		switch fim {
		case FimSucesso:
			s.aviso = ""
		case FimExpirou:
			s.aviso = "O código expirou. Peça outro."
		default:
			s.aviso = "O pareamento falhou. Tente de novo."
		}
		s.avisar()
	}
	s.mu.Unlock()
	if !atual {
		return
	}
	switch fim {
	case FimSucesso:
		g.log.Info("pareada", "conta", s.id)
		if err := g.contas.MarcarPareada(context.Background(), s.id, time.Now()); err != nil {
			g.log.Warn("guardar data do pareamento", "conta", s.id, "erro", err)
		}
		g.iniciarSupervisor(s)
	case FimExpirou:
		g.log.Info("pareamento expirou", "conta", s.id)
	default:
		g.log.Warn("pareamento falhou", "conta", s.id, "erro", motivo)
	}
}

// Desparear encerra a sessão (logout) e mantém a pasta da conta.
func (g *Gerente) Desparear(ctx context.Context, contaID string) error {
	s, err := g.sessao(contaID)
	if err != nil {
		return err
	}
	g.pararSupervisor(s)
	s.mu.Lock()
	if s.pareamento != nil {
		s.pareamento.cancel()
		s.pareamento = nil
	}
	c := s.cliente
	s.mu.Unlock()
	err = g.protegido(contaID, func() error { return c.Desparear(ctx) })
	s.mu.Lock()
	s.aviso, s.queda, s.deslogado, s.parado = "", false, false, false
	s.avisar()
	s.mu.Unlock()
	if err != nil {
		g.log.Warn("desparear", "conta", contaID, "erro", err)
		return err
	}
	g.log.Info("despareada", "conta", contaID)
	if err := g.contas.MarcarPareada(ctx, contaID, time.Time{}); err != nil {
		g.log.Warn("apagar data do pareamento", "conta", contaID, "erro", err)
	}
	return nil
}

// Remover desliga a conta de vez, para apagá-la: encerra a supervisão e o
// pareamento, faz logout se houver número pareado (o celular deixa de
// listar o aparelho), fecha o cliente e esquece a sessão. Um logout que
// falha volta como erro, mas o cliente é fechado e esquecido do mesmo jeito.
func (g *Gerente) Remover(ctx context.Context, contaID string) error {
	g.mu.Lock()
	s, ok := g.sessoes[contaID]
	g.mu.Unlock()
	if !ok {
		if _, err := os.Stat(filepath.Join(g.contas.Pasta(contaID), ArquivoSessao)); err != nil {
			return nil // nunca pareou: não há o que desligar
		}
		var err error
		if s, err = g.sessao(contaID); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.removida = true
	if s.pareamento != nil {
		s.pareamento.cancel()
		s.pareamento = nil
	}
	s.mu.Unlock()
	g.pararSupervisor(s)
	s.mu.Lock()
	c := s.cliente
	s.mu.Unlock()
	var pareado bool
	_ = g.protegido(contaID, func() error { pareado = c.Estado().Pareado; return nil })
	var err error
	if pareado {
		err = g.protegido(contaID, func() error { return c.Desparear(ctx) })
	}
	_ = g.protegido(contaID, func() error { c.Fechar(); return nil })
	g.mu.Lock()
	if g.sessoes[contaID] == s {
		delete(g.sessoes, contaID)
	}
	g.mu.Unlock()
	if err != nil {
		g.log.Warn("logout ao remover a conta", "conta", contaID, "erro", err)
		return err
	}
	g.log.Info("conta removida das sessões", "conta", contaID)
	return nil
}

// Trocar solta a sessão da conta sem deslogar, roda f e a sobe de novo do disco:
// serve para restaurar a sessão.db com o serviço no ar.
func (g *Gerente) Trocar(contaID string, f func() error) error {
	g.mu.Lock()
	s, ok := g.sessoes[contaID]
	g.mu.Unlock()
	if ok {
		s.mu.Lock()
		s.removida = true
		if s.pareamento != nil {
			s.pareamento.cancel()
			s.pareamento = nil
		}
		s.mu.Unlock()
		g.pararSupervisor(s)
		s.mu.Lock()
		c := s.cliente
		s.mu.Unlock()
		_ = g.protegido(contaID, func() error { c.Fechar(); return nil })
		g.mu.Lock()
		if g.sessoes[contaID] == s {
			delete(g.sessoes, contaID)
		}
		g.mu.Unlock()
	}
	// Se f falha, a conta volta como estava.
	return errors.Join(f(), g.subir(contaID))
}

// subir abre a sessão da conta, se ela tem uma no disco, e a conecta se está
// pareada.
func (g *Gerente) subir(contaID string) error {
	if _, err := os.Stat(filepath.Join(g.contas.Pasta(contaID), ArquivoSessao)); err != nil {
		return nil
	}
	s, err := g.sessao(contaID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	pareado := s.cliente.Estado().Pareado
	s.mu.Unlock()
	if pareado {
		g.iniciarSupervisor(s)
	}
	return nil
}

// tratarEvento recebe os eventos do cliente c da sessão s.
func (g *Gerente) tratarEvento(s *sessao, c Cliente, evt any) {
	defer func() {
		if v := recover(); v != nil {
			g.log.Error("pânico ao tratar evento", "conta", s.id, "tipo", fmt.Sprintf("%T", evt), "valor", fmt.Sprint(v))
		}
	}()
	if !g.tratarSessao(s, c, evt) {
		return
	}
	g.mu.Lock()
	ouvintes := g.ouvintes
	g.mu.Unlock()
	for _, o := range ouvintes {
		func() {
			defer func() {
				if v := recover(); v != nil {
					g.log.Error("pânico num ouvinte de eventos", "conta", s.id, "tipo", fmt.Sprintf("%T", evt), "valor", fmt.Sprint(v), "pilha", string(debug.Stack()))
				}
			}()
			o(s.id, c.Agenda(), evt)
		}()
	}
}

// tratarSessao atualiza o estado da sessão; devolve falso para evento de um
// cliente já trocado.
func (g *Gerente) tratarSessao(s *sessao, c Cliente, evt any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cliente != c {
		return false // evento atrasado de um cliente já trocado
	}
	switch v := evt.(type) {
	case *events.Connected:
		g.log.Info("conectada", "conta", s.id)
		s.queda = false
		s.aviso = ""
		s.ban = nil
	case *events.Disconnected:
		g.log.Warn("conexão caiu", "conta", s.id)
		s.queda = true
	case *events.LoggedOut:
		g.log.Warn("sessão encerrada pelo celular", "conta", s.id, "motivo", v.Reason.String())
		s.deslogado = true
		s.aviso = "A sessão foi encerrada no celular. Pareie de novo."
	case *events.StreamReplaced:
		g.log.Warn("outra conexão assumiu a sessão", "conta", s.id)
		s.parado = true
		s.aviso = "Outra conexão assumiu esta sessão; ela volta quando o serviço reiniciar."
	case *events.TemporaryBan:
		g.log.Warn("ban temporário", "conta", s.id, "codigo", v.Code.String(), "expira", v.Expire.String())
		s.banidaAte = time.Now().Add(v.Expire)
		s.ban = &Ban{Codigo: int(v.Code)}
		if v.Expire > 0 {
			s.ban.Ate = s.banidaAte
		}
	case *events.ClientOutdated:
		g.log.Error("cliente desatualizado", "conta", s.id)
		s.aviso = "O serviço precisa de atualização para conectar."
	default:
		return true
	}
	s.avisar()
	return true
}

func (g *Gerente) iniciarSupervisor(s *sessao) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supCancel != nil || s.removida || g.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(g.ctx)
	fim := make(chan struct{})
	s.supCancel, s.supFim = cancel, fim
	s.queda, s.deslogado, s.parado = false, false, false
	go func() {
		defer close(fim)
		g.supervisionar(ctx, s)
		s.mu.Lock()
		if s.supFim == fim {
			s.supCancel, s.supFim = nil, nil
		}
		s.mu.Unlock()
		cancel()
	}()
}

func (g *Gerente) pararSupervisor(s *sessao) {
	s.mu.Lock()
	cancel, fim := s.supCancel, s.supFim
	s.supCancel, s.supFim = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-fim
	}
}

// supervisionar mantém a conta conectada enquanto ela estiver pareada.
func (g *Gerente) supervisionar(ctx context.Context, s *sessao) {
	espera := g.BackoffMin
	dormir := func() bool {
		s.mu.Lock()
		d := espera
		if ate := time.Until(s.banidaAte); ate > d {
			d = ate
		}
		s.mu.Unlock()
		espera = min(espera*2, g.BackoffMax)
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for ctx.Err() == nil {
		s.mu.Lock()
		c := s.cliente
		s.queda = false
		fim := s.deslogado || s.parado || !c.Estado().Pareado
		s.mu.Unlock()
		if fim {
			g.encerrarSupervisao(s, c)
			return
		}

		err := g.protegido(s.id, func() error { return c.Conectar(ctx) })
		if err == nil {
			err = s.esperar(ctx, g.EsperaConexao, time.Second, func() bool {
				return s.queda || s.deslogado || s.parado || c.Estado().Conectado
			})
			s.mu.Lock()
			if err == nil && !c.Estado().Conectado {
				err = errors.New("caiu antes de confirmar a conexão")
			}
			s.mu.Unlock()
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if _, ok := errors.AsType[errPanico](err); ok {
				g.recriarCliente(s, c)
			} else {
				_ = g.protegido(s.id, func() error { c.Desconectar(); return nil })
			}
			g.log.Warn("falha ao conectar", "conta", s.id, "erro", err, "proxima_em", espera.String())
			if !dormir() {
				return
			}
			continue
		}

		conectadaEm := time.Now()
		_ = s.esperar(ctx, 0, g.VerificarACada, func() bool {
			return s.queda || s.deslogado || s.parado || !c.Estado().Conectado
		})
		if ctx.Err() != nil {
			return
		}
		if time.Since(conectadaEm) > time.Minute {
			espera = g.BackoffMin
		}
		if !dormir() {
			return
		}
	}
}

func (g *Gerente) encerrarSupervisao(s *sessao, c Cliente) {
	_ = g.protegido(s.id, func() error { c.Desconectar(); return nil })
}

// recriarCliente troca um cliente que entrou em pânico por um novo, da mesma pasta.
func (g *Gerente) recriarCliente(s *sessao, velho Cliente) {
	_ = g.protegido(s.id, func() error { velho.Fechar(); return nil })
	novo, err := g.novoCliente(s)
	if err != nil {
		g.log.Error("recriar cliente", "conta", s.id, "erro", err)
		return
	}
	s.mu.Lock()
	s.cliente = novo
	s.avisar()
	s.mu.Unlock()
}
