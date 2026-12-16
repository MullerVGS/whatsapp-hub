package painel

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Janela463 é por quanto tempo o aviso de limite de contato novo fica no
// Início depois do último 463 que um envio recebeu.
const Janela463 = 24 * time.Hour

// DiasAtividade é o período do cartão Atividade, contando hoje.
const DiasAtividade = 7

// MaisAtivasHoje é quantas conversas o cartão "Mais ativas hoje" mostra.
const MaisAtivasHoje = 4

// avisoSessao é um aviso âmbar do Início (ban temporário, 463).
type avisoSessao struct {
	Titulo string
	Texto  string
}

// estadoDetalhado completa o cartão de estado do Início: número, último
// evento, desde quando está pareado e desde quando há histórico, e os avisos.
// Campo vazio não aparece (nada é inventado).
func (p *Painel) estadoDetalhado(ctx context.Context, c contas.Conta, v *vistaSessao) {
	if !v.Pareado {
		return
	}
	agora := time.Now()
	v.Telefone = mascararNumero(v.Situacao.Numero)
	if !c.PareadaEm.IsZero() {
		v.PareadoDesde = c.PareadaEm.In(mensagens.Brasilia).Format("02/01/2006")
	}
	v.UltimoEvento, v.Historico = "nenhum ainda", "nenhuma mensagem ainda"
	if p.Eventos != nil {
		if em, err := p.Eventos.UltimoEm(ctx, c.ID); err != nil {
			p.Log.Warn("painel: último evento", "conta", c.ID, "erro", err)
		} else if !em.IsZero() {
			v.UltimoEvento = haQuanto(em, agora)
		}
		if em, err := p.Eventos.UltimaSessao(ctx, c.ID, eventos.Limite463, agora.Add(-Janela463)); err != nil {
			p.Log.Warn("painel: último 463", "conta", c.ID, "erro", err)
		} else if !em.IsZero() {
			v.Avisos = append(v.Avisos, avisoSessao{
				Titulo: "Limite de contato novo (463)",
				Texto:  "O WhatsApp está segurando mensagens para quem nunca falou com você. Converse só com contatos conhecidos por algumas horas.",
			})
		}
	}
	if b := v.Situacao.Ban; b != nil {
		v.Avisos = append(v.Avisos, avisoBan(b))
	}
	if p.Bancos != nil {
		if b, err := p.Bancos.Da(c.ID); err == nil {
			if t, err := b.MaisAntiga(ctx); err == nil && !t.IsZero() {
				v.Historico = "desde " + t.In(mensagens.Brasilia).Format("02/01/2006")
			}
		}
	}
}

func avisoBan(b *sessoes.Ban) avisoSessao {
	motivo := map[int]string{
		101: " por mensagens a muitas pessoas que não têm o seu número",
		102: " porque muitas pessoas bloquearam você",
		103: " por criar grupos demais",
		104: " por mandar a mesma mensagem a muita gente",
		106: " por mensagens demais em lista de transmissão",
	}[b.Codigo]
	ate := "por algumas horas"
	if !b.Ate.IsZero() {
		t := b.Ate.In(mensagens.Brasilia)
		ate = "até " + t.Format("02/01") + " às " + t.Format("15:04")
	}
	return avisoSessao{
		Titulo: "Ban temporário do WhatsApp",
		Texto:  "O WhatsApp suspendeu esta conta" + motivo + ", " + ate + ". Não mande mensagens por enquanto; o servidor reconecta sozinho quando passar.",
	}
}

// mascararNumero mostra o DDI, o DDD e os quatro últimos dígitos:
// 5527900001856 vira "+55 27 9••••-1856".
func mascararNumero(d string) string {
	if len(d) < 8 {
		return ""
	}
	fim := d[len(d)-4:]
	if strings.HasPrefix(d, "55") && (len(d) == 12 || len(d) == 13) {
		resto := d[4 : len(d)-4]
		meio := "••••"
		if len(resto) == 5 {
			meio = resto[:1] + "••••"
		}
		return "+55 " + d[2:4] + " " + meio + "-" + fim
	}
	return "+" + d[:2] + " ••••-" + fim
}

// haQuanto diz "agora", "há 4 min", "há 3 h", "ontem" ou "em 12/12".
func haQuanto(t, agora time.Time) string {
	d := agora.Sub(t)
	switch {
	case d < time.Minute:
		return "agora"
	case d < time.Hour:
		return fmt.Sprintf("há %d min", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("há %d h", int(d/time.Hour))
	}
	t, agora = t.In(mensagens.Brasilia), agora.In(mensagens.Brasilia)
	a, m, dia := agora.Date()
	ontem := time.Date(a, m, dia, 0, 0, 0, 0, mensagens.Brasilia).AddDate(0, 0, -1)
	if !t.Before(ontem) {
		return "ontem"
	}
	return "em " + t.Format("02/01")
}

// vistaAtividade são os cartões Atividade e "Mais ativas hoje" do Início.
type vistaAtividade struct {
	Total      string
	Resumo     string
	Barras     []barraDia
	MaisAtivas []maisAtiva
}

type barraDia struct {
	Dia    string
	Total  int
	Altura int // em % da maior barra
	Hoje   bool
}

type maisAtiva struct {
	Nome  string
	Href  string
	Total int
}

// atividade conta as mensagens por dia (horário de Brasília) dos últimos
// DiasAtividade dias, o total e as conversas com movimento, e as conversas
// mais ativas de hoje.
func (p *Painel) atividade(ctx context.Context, contaID string) vistaAtividade {
	var v vistaAtividade
	if p.Bancos == nil {
		return v
	}
	b, err := p.Bancos.Da(contaID)
	if err != nil {
		p.Log.Error("painel: abrir mensagens.db", "conta", contaID, "erro", err)
		return v
	}
	agora := time.Now().In(mensagens.Brasilia)
	a, m, d := agora.Date()
	hoje := time.Date(a, m, d, 0, 0, 0, 0, mensagens.Brasilia)
	inicio := hoje.AddDate(0, 0, -(DiasAtividade - 1))
	maior := 0
	for i := range DiasAtividade {
		dia := inicio.AddDate(0, 0, i)
		n, err := b.Contar(ctx, dia, dia.AddDate(0, 0, 1))
		if err != nil {
			p.Log.Error("painel: contar mensagens", "conta", contaID, "erro", err)
			return vistaAtividade{}
		}
		v.Barras = append(v.Barras, barraDia{Dia: diasCurtos[dia.Weekday()], Total: n, Hoje: i == DiasAtividade-1})
		maior = max(maior, n)
	}
	total := 0
	for i := range v.Barras {
		total += v.Barras[i].Total
		if maior > 0 && v.Barras[i].Total > 0 {
			v.Barras[i].Altura = max(4, v.Barras[i].Total*100/maior)
		}
	}
	semana, err := b.Atividade(ctx, mensagens.FiltroAtividade{Desde: inicio, Ate: hoje.AddDate(0, 0, 1)})
	if err != nil {
		p.Log.Error("painel: atividade", "conta", contaID, "erro", err)
	}
	v.Total = milhar(total)
	v.Resumo = plural(total, "mensagem", "mensagens") + " · " + milhar(len(semana)) + " " + plural(len(semana), "conversa", "conversas")
	if total == 0 {
		v.Barras = nil
	}
	dia, err := b.Atividade(ctx, mensagens.FiltroAtividade{Desde: hoje, Ate: hoje.AddDate(0, 0, 1)})
	if err != nil {
		p.Log.Error("painel: mais ativas hoje", "conta", contaID, "erro", err)
	}
	for i, a := range dia {
		if i == MaisAtivasHoje {
			break
		}
		nome := a.Chat.Nome
		if nome == "" {
			nome = mensagens.NumeroLegivel(a.Chat.JID)
		}
		v.MaisAtivas = append(v.MaisAtivas, maisAtiva{Nome: nome, Href: hrefConversa(a.Chat.JID), Total: a.Total})
	}
	return v
}

func plural(n int, um, varios string) string {
	if n == 1 {
		return um
	}
	return varios
}

// milhar escreve o número com ponto de milhar: 1284 vira "1.284".
func milhar(n int) string {
	s := strconv.Itoa(n)
	if n < 1000 {
		return s
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	return b.String()
}
