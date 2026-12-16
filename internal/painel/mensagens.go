package painel

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Quantas linhas cada tela de Mensagens mostra de uma vez.
const (
	chatsPorPagina        = 100
	resultadosPorBusca    = 50
	mensagensPorJanela    = 100
	mensagensEmVolta      = 50
	filtroPadraoConversas = "todas"
)

var filtrosConversa = []struct{ valor, texto string }{
	{"todas", "Todas"},
	{"grupos", "Grupos"},
	{"diretas", "Diretas"},
	{"arquivadas", "Arquivadas"},
}

type pilulaVista struct {
	Texto, Href string
	Ativa       bool
}

type chatVista struct {
	Nome, Inicial, Previa, Hora, Href string
	Grupo                             bool
}

type resultadoVista struct {
	ChatNome, Autor, Corpo, Hora, Href string
}

type dadosMensagens struct {
	// SemConversas: a conta não tem nenhuma conversa guardada.
	SemConversas bool
	Pareado      bool
	Filtros      []pilulaVista
	Chats        []chatVista
	// VazioFiltro explica a lista vazia de um filtro.
	VazioFiltro string
	Cheia       bool

	// Busca: texto buscado; com ChatJID, só naquela conversa.
	Buscando   bool
	Busca      string
	ChatJID    string
	ChatNome   string
	Resultados []resultadoVista
	// TodasHref leva da busca numa conversa para a busca em todas.
	TodasHref string
}

type msgVista struct {
	ID, Autor, Corpo, Hora  string
	DeMim, ViaAPI, Destaque bool
}

type itemConversa struct {
	Dia string
	Msg *msgVista
}

type dadosConversa struct {
	NaoEncontrada bool
	JID, Nome     string
	Apoio         string
	BuscaHref     string
	Itens         []itemConversa
	AntigasHref   string
	RecentesHref  string
}

func hrefConversa(jid string) string { return "/mensagens/conversa?jid=" + url.QueryEscape(jid) }

// Mensagens lista as conversas com filtros ou, com ?q=, busca nas mensagens.
func (p *Painel) Mensagens(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	b, err := p.Bancos.Da(c.ID)
	if err != nil {
		p.erroInterno(w, c, "abrir mensagens", err)
		return
	}
	ctx := r.Context()
	agora := time.Now()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	chatJID := strings.TrimSpace(r.URL.Query().Get("chat"))
	d := dadosMensagens{Pareado: p.Sessoes.Situacao(c.ID).Pareado}

	todas, err := b.ListarChats(ctx, mensagens.FiltroChats{Limite: 1})
	if err != nil {
		p.erroInterno(w, c, "listar chats", err)
		return
	}
	d.SemConversas = len(todas) == 0

	if q != "" || chatJID != "" {
		d.Buscando, d.Busca, d.ChatJID = true, q, chatJID
		if chatJID != "" {
			ch, err := b.Chat(ctx, chatJID)
			if errors.Is(err, mensagens.ErrNaoEncontrado) {
				p.conversaNaoEncontrada(w, c)
				return
			}
			if err != nil {
				p.erroInterno(w, c, "ler chat", err)
				return
			}
			d.ChatNome = ch.Nome
			d.TodasHref = "/mensagens?q=" + url.QueryEscape(q)
		}
		if q != "" {
			achadas, err := b.Buscar(ctx, q, mensagens.FiltroMensagens{ChatJID: chatJID, Limite: resultadosPorBusca})
			if err != nil && !errors.Is(err, mensagens.ErrBuscaVazia) {
				p.erroInterno(w, c, "buscar", err)
				return
			}
			// As mais recentes primeiro.
			for i := len(achadas) - 1; i >= 0; i-- {
				m := achadas[i]
				autor := m.RemetenteNome
				if !m.ChatGrupo && !m.DeMim {
					autor = ""
				}
				d.Resultados = append(d.Resultados, resultadoVista{
					ChatNome: m.ChatNome, Autor: autor, Corpo: mensagens.Corpo(m, 0), Hora: horaCurta(m.Em, agora),
					Href: hrefConversa(m.ChatJID) + "&msg=" + url.QueryEscape(m.ID) + "#m-" + m.ID,
				})
			}
			d.Cheia = len(achadas) == resultadosPorBusca
		}
		p.renderizar(w, "mensagens", Pagina{Titulo: "Buscar", Secao: SecaoMensagens, Conta: c, Dados: d})
		return
	}

	filtro := r.URL.Query().Get("filtro")
	f := mensagens.FiltroChats{Limite: chatsPorPagina}
	switch filtro {
	case "grupos":
		f.Tipo, f.OcultarArquivadas = "grupo", true
		d.VazioFiltro = "Nenhum grupo fora das arquivadas."
	case "diretas":
		f.Tipo, f.OcultarArquivadas = "individual", true
		d.VazioFiltro = "Nenhuma conversa direta fora das arquivadas."
	case "arquivadas":
		f.SoArquivadas = true
		d.VazioFiltro = "Nenhuma conversa arquivada."
	default:
		filtro = filtroPadraoConversas
		f.OcultarArquivadas = true
		d.VazioFiltro = "Todas as conversas estão arquivadas."
	}
	for _, fc := range filtrosConversa {
		href := "/mensagens"
		if fc.valor != filtroPadraoConversas {
			href += "?filtro=" + fc.valor
		}
		d.Filtros = append(d.Filtros, pilulaVista{Texto: fc.texto, Href: href, Ativa: fc.valor == filtro})
	}
	lista, err := b.ListarChats(ctx, f)
	if err != nil {
		p.erroInterno(w, c, "listar chats", err)
		return
	}
	for _, ch := range lista {
		previa := ch.Previa
		if ch.PreviaAutor != "" && previa != "" {
			previa = ch.PreviaAutor + ": " + previa
		}
		d.Chats = append(d.Chats, chatVista{
			Nome: ch.Nome, Inicial: inicial(strings.TrimPrefix(ch.Nome, "+")), Previa: previa,
			Hora: horaCurta(ch.UltimaEm, agora), Href: hrefConversa(ch.JID) + "#fim", Grupo: ch.Grupo,
		})
	}
	d.Cheia = len(lista) == chatsPorPagina
	p.renderizar(w, "mensagens", Pagina{Titulo: "Mensagens", Secao: SecaoMensagens, Conta: c, Dados: d})
}

// Conversa mostra uma conversa em ordem cronológica, com separador de dia.
// ?msg= abre a conversa em volta daquela mensagem (vinda da busca) e ?antes=
// (unix) mostra as anteriores a um instante.
func (p *Painel) Conversa(w http.ResponseWriter, r *http.Request) {
	c, ok := p.conta(w, r)
	if !ok {
		return
	}
	b, err := p.Bancos.Da(c.ID)
	if err != nil {
		p.erroInterno(w, c, "abrir mensagens", err)
		return
	}
	ctx := r.Context()
	jid := r.URL.Query().Get("jid")
	ch, err := b.Chat(ctx, jid)
	if errors.Is(err, mensagens.ErrNaoEncontrado) || jid == "" {
		p.conversaNaoEncontrada(w, c)
		return
	}
	if err != nil {
		p.erroInterno(w, c, "ler chat", err)
		return
	}

	d := dadosConversa{JID: ch.JID, Nome: ch.Nome, BuscaHref: "/mensagens?chat=" + url.QueryEscape(ch.JID)}
	d.Apoio = "individual"
	if ch.Grupo {
		d.Apoio = "grupo"
	}
	if ch.Arquivada {
		d.Apoio += " · arquivada"
	}

	var msgs []mensagens.Mensagem
	destaque := r.URL.Query().Get("msg")
	antes, _ := strconv.ParseInt(r.URL.Query().Get("antes"), 10, 64)
	cheiaAntes := false
	switch {
	case destaque != "":
		alvo, err := b.Mensagem(ctx, ch.JID, destaque)
		if err != nil && !errors.Is(err, mensagens.ErrNaoEncontrado) {
			p.erroInterno(w, c, "ler mensagem", err)
			return
		}
		if err == nil {
			corte := alvo.Em.Add(time.Second)
			antesAlvo, err1 := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: ch.JID, Ate: corte, Limite: mensagensEmVolta})
			depois, err2 := b.Mensagens(ctx, mensagens.FiltroMensagens{ChatJID: ch.JID, Desde: corte, Limite: mensagensEmVolta, MaisAntigas: true})
			if err := errors.Join(err1, err2); err != nil {
				p.erroInterno(w, c, "ler conversa", err)
				return
			}
			msgs = append(antesAlvo, depois...)
			cheiaAntes = len(antesAlvo) == mensagensEmVolta
			if len(depois) == mensagensEmVolta {
				d.RecentesHref = hrefConversa(ch.JID)
			}
			break
		}
		destaque = ""
		fallthrough
	default:
		f := mensagens.FiltroMensagens{ChatJID: ch.JID, Limite: mensagensPorJanela}
		if antes > 0 {
			f.Ate = time.Unix(antes, 0)
			d.RecentesHref = hrefConversa(ch.JID)
		}
		msgs, err = b.Mensagens(ctx, f)
		if err != nil {
			p.erroInterno(w, c, "ler conversa", err)
			return
		}
		cheiaAntes = len(msgs) == mensagensPorJanela
	}
	if cheiaAntes && len(msgs) > 0 {
		d.AntigasHref = hrefConversa(ch.JID) + "&antes=" + strconv.FormatInt(msgs[0].Em.Unix(), 10)
	}

	agora := time.Now()
	diaAnterior := ""
	for _, m := range msgs {
		if dia := diaLegivel(m.Em, agora); dia != diaAnterior {
			d.Itens = append(d.Itens, itemConversa{Dia: dia})
			diaAnterior = dia
		}
		v := &msgVista{
			ID: m.ID, Corpo: mensagens.Corpo(m, 0), Hora: m.Em.In(mensagens.Brasilia).Format("15:04"),
			DeMim: m.DeMim, ViaAPI: m.ViaAPI, Destaque: m.ID == destaque,
		}
		if ch.Grupo && !m.DeMim {
			v.Autor = m.RemetenteNome
		}
		d.Itens = append(d.Itens, itemConversa{Msg: v})
	}
	p.renderizar(w, "conversa", Pagina{Titulo: ch.Nome, Conta: c, Dados: d})
}

func (p *Painel) conversaNaoEncontrada(w http.ResponseWriter, c contas.Conta) {
	p.renderizarStatus(w, http.StatusNotFound, "conversa", Pagina{Titulo: "Conversa não encontrada", Secao: SecaoMensagens, Conta: c,
		Dados: dadosConversa{NaoEncontrada: true}})
}

func (p *Painel) erroInterno(w http.ResponseWriter, c contas.Conta, oque string, err error) {
	p.Log.Error(oque, "conta", c.ID, "erro", err)
	http.Error(w, "Erro interno.", http.StatusInternalServerError)
}

var (
	diasSemana = [...]string{"Domingo", "Segunda", "Terça", "Quarta", "Quinta", "Sexta", "Sábado"}
	diasCurtos = [...]string{"dom", "seg", "ter", "qua", "qui", "sex", "sáb"}
	meses      = [...]string{"janeiro", "fevereiro", "março", "abril", "maio", "junho", "julho",
		"agosto", "setembro", "outubro", "novembro", "dezembro"}
)

// diaLegivel é o separador de dia da conversa: "Segunda, 14 de dezembro",
// com o ano quando não é o de agora. Horário de Brasília.
func diaLegivel(t, agora time.Time) string {
	t = t.In(mensagens.Brasilia)
	s := diasSemana[t.Weekday()] + ", " + strconv.Itoa(t.Day()) + " de " + meses[t.Month()-1]
	if t.Year() != agora.In(mensagens.Brasilia).Year() {
		s += " de " + strconv.Itoa(t.Year())
	}
	return s
}

// horaCurta é a hora da lista: "18:30" hoje, "ontem", o dia da semana nos
// últimos 7 dias e a data antes disso. Horário de Brasília.
func horaCurta(t, agora time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, agora = t.In(mensagens.Brasilia), agora.In(mensagens.Brasilia)
	hoje := time.Date(agora.Year(), agora.Month(), agora.Day(), 0, 0, 0, 0, mensagens.Brasilia)
	dia := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, mensagens.Brasilia)
	switch dias := int(hoje.Sub(dia).Hours() / 24); {
	case dias <= 0:
		return t.Format("15:04")
	case dias == 1:
		return "ontem"
	case dias < 7:
		return diasCurtos[t.Weekday()]
	case t.Year() == agora.Year():
		return t.Format("02/01")
	default:
		return t.Format("02/01/06")
	}
}
