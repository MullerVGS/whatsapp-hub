package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/confirmacao"
	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
)

// read_and_confirm: porta do ler_e_confirmar do fork. Devolve as mensagens
// novas de um chat que o dono marcou no painel (pacote confirmacao) e reage
// ✅ a cada uma, na mesma chamada.
//
// A posição é por conta+chat, guardada no log de eventos sob
// "read_and_confirm|<chat>", e só avança sobre o que recebeu a reação: a
// primeira mensagem que falhar segura a posição, e ela e as seguintes voltam
// na próxima chamada (reagir ✅ de novo é idempotente). O que os agentes
// enviaram pelo hub (via_api) fica de fora. O áudio lido antes de a
// transcrição ficar pronta volta uma vez, com o texto e sem outra reação. A ordem é a de chegada ao log,
// então uma mensagem entregue atrasada, com horário antigo, não se perde.
//
// A anotação é de leitura (readOnlyHint=true) por decisão do dono no PRD: o
// servidor só reage nos chats marcados por ele. No log de ações ela continua
// sendo escrita (acoes.Escrita), porque reage.

const (
	reacaoConfirmar = "✅"
	// loteConfirmar é o máximo de mensagens numa chamada; o resto fica para a próxima.
	loteConfirmar = 50
	// janelaConfirmar é o que a primeira chamada de um chat devolve.
	janelaConfirmar = 24 * time.Hour
)

// Textos de resposta, iguais aos do fork.
const (
	txtNaoLiberado = "Este chat não está liberado para confirmação automática."
	txtNenhuma     = "Nenhuma mensagem nova."
)

func registrarConfirmar(s *Servico, srv *sdk.Server) {
	adicionar(s, srv, Ferramenta[argsConfirmar]{
		Nome: acoes.LeituraQueReage,
		Descricao: "Read the new messages of a chat the owner enabled for auto-confirmation and react ✅ to each one " +
			"on WhatsApp, in one call: whatever it returns is already marked with ✅. Chats the owner did not enable in " +
			"the panel are refused without reacting. \"New\" means since the last call for that chat (position kept by " +
			"the server; the first call looks back 24 hours); messages whose reaction failed come back next call. " +
			"Messages sent by agents are left out. Up to 50 per call. since re-reads without moving the position back.",
		// Decisão do dono (PRD): leitura, porque só age nos chats que ele marcou.
		Anotacoes: &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: verdade(false), IdempotentHint: true, OpenWorldHint: verdade(false)},
		Rodar:     s.readAndConfirm,
	})
	srv.AddReceivingMiddleware(apelidoDoFork)
}

// nomeDoFork é o nome da tool no fork. Clientes que guardaram a lista de
// tools do fork (o conector do claude.ai, a rotina do Duet) continuam
// chamando por ele com o argumento desde; apelidoDoFork traduz para
// read_and_confirm e since. Não entra no tools/list.
const nomeDoFork = "ler_e_confirmar"

func apelidoDoFork(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, metodo string, req sdk.Request) (sdk.Result, error) {
		if p, ok := req.GetParams().(*sdk.CallToolParamsRaw); ok && metodo == "tools/call" && p.Name == nomeDoFork {
			p.Name = acoes.LeituraQueReage
			var args map[string]json.RawMessage
			if len(p.Arguments) > 0 && json.Unmarshal(p.Arguments, &args) == nil {
				if v, ok := args["desde"]; ok {
					delete(args, "desde")
					if _, tem := args["since"]; !tem {
						args["since"] = v
					}
					if b, err := json.Marshal(args); err == nil {
						p.Arguments = b
					}
				}
			}
		}
		return next(ctx, metodo, req)
	}
}

type argsConfirmar struct {
	ChatJID string `json:"chat_jid" jsonschema:"JID of the enabled chat, e.g. 120363000000000001@g.us"`
	Since   string `json:"since,omitempty" jsonschema:"Re-read (and re-confirm) from this time, ISO-8601 (without an offset it is Brasília time); the saved position does not move backwards"`
}

// trava devolve o mutex da conta+chat: duas chamadas simultâneas no mesmo
// chat não reagem e respondem em dobro.
func (s *Servico) trava(conta, chat string) *sync.Mutex {
	m, _ := s.travas.LoadOrStore(conta+"|"+chat, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (s *Servico) readAndConfirm(ctx context.Context, c *Chamada, in argsConfirmar) (*sdk.CallToolResult, error) {
	chat := strings.TrimSpace(in.ChatJID)
	c.Chat = chat
	if chat == "" {
		return nil, errors.New("chat_jid é obrigatório")
	}
	desde, err := instante(in.Since)
	if err != nil {
		return nil, errors.New("since inválido: use ISO-8601, como 2026-12-15T18:30:00-03:00")
	}
	if err := c.barrada(ctx, chat); err != nil {
		return nil, err
	}
	liberado, err := confirmacao.Liberado(ctx, c.Banco, chat)
	if err != nil {
		s.o.Log.Error("mcp: ler chats de confirmação", "conta", c.Conta.ID, "erro", err)
		return nil, errors.New("erro ao conferir se o chat está liberado")
	}
	if !liberado {
		// Recusa antes de ler ou reagir; vai como erro para o log de ações.
		return nil, errors.New(txtNaoLiberado)
	}
	jid, err := types.ParseJID(chat)
	if err != nil {
		return nil, errChatInvalido
	}

	conta := c.Conta.ID
	tr := s.trava(conta, chat)
	tr.Lock()
	defer tr.Unlock()

	log := s.o.Eventos
	chave := "read_and_confirm|" + chat
	pos, temPos, err := log.Posicao(ctx, conta, chave)
	if err != nil {
		return nil, errors.New("erro ao ler a posição guardada")
	}
	relendo := !desde.IsZero()
	f := registro.Filtro{
		Chats: []string{chat}, Tipos: []eventos.Tipo{eventos.TipoMensagem, eventos.TipoTranscricao}, SemViaAPI: true, Limite: loteConfirmar + 1,
	}
	var depois int64
	switch {
	case relendo:
		f.Desde = desde
	case temPos:
		depois = pos.Cursor
	default:
		f.Desde = time.Now().Add(-janelaConfirmar)
	}
	// O teto fixa o que esta chamada viu: o que chegar durante a leitura fica
	// para a próxima.
	ultimo, err := log.Ultimo(ctx, conta)
	if err != nil {
		return nil, errors.New("erro ao ler o log de eventos")
	}
	f.Ate = ultimo
	evs, err := log.Depois(ctx, conta, depois, f)
	if err != nil {
		return nil, errors.New("erro ao ler o log de eventos")
	}
	mais := len(evs) > loteConfirmar
	if mais {
		evs = evs[:loteConfirmar]
	}

	// nova é até onde a posição pode ir: o cursor da última mensagem com ✅
	// antes da primeira falha. Sem posição, começa logo antes do primeiro
	// evento lido (ou no último do log, se não há nada), para a janela de
	// 24 h não se repetir.
	var nova int64
	switch {
	case relendo:
	case temPos:
		nova = depois
	case len(evs) > 0:
		nova = evs[0].Cabecalho().Cursor - 1
	default:
		nova = ultimo
	}
	avancando := true
	var linhas []string
	vistas := map[string]bool{}
	transcricoes := 0
	falhas, motivo := 0, ""
	agora := time.Now()
	for _, ev := range evs {
		cursor := ev.Cabecalho().Cursor
		e, ok := conversaDoEvento(ev)
		if !ok {
			continue
		}
		if vistas[e.MessageID] {
			if avancando {
				nova = cursor
			}
			continue
		}
		vistas[e.MessageID] = true
		m, err := c.Banco.Mensagem(ctx, chat, e.MessageID)
		if errors.Is(err, mensagens.ErrNaoEncontrado) || (err == nil && m.ViaAPI) {
			// Apagada depois de chegar, ou enviada por um agente: nada a confirmar.
			if avancando {
				nova = cursor
			}
			continue
		}
		if err != nil {
			return nil, errors.New("erro ao ler as mensagens")
		}
		if _, ok := ev.(*eventos.Transcricao); ok {
			// A mensagem saiu numa chamada anterior, já com a reação.
			if avancando {
				nova = cursor
			}
			transcricoes++
			linhas = append(linhas, mensagens.Linha(m, mensagens.Formato{Agora: agora})+" (transcrição de áudio já confirmado)")
			continue
		}
		var errReacao error
		if motivo == "" {
			errReacao = s.reagir(ctx, c, m, jid, reacaoConfirmar)
		} else {
			// Sem conexão, as outras falhariam igual: nem tenta.
			errReacao = errDesconectada
		}
		marca := ""
		if errReacao == nil {
			if avancando {
				nova = cursor
			}
		} else {
			avancando = false
			falhas++
			marca = " (sem " + reacaoConfirmar + ")"
			if errors.Is(errReacao, errDesconectada) {
				motivo = "a conta não está conectada ao WhatsApp agora"
			}
		}
		linhas = append(linhas, mensagens.Linha(m, mensagens.Formato{Agora: agora})+marca)
	}

	if !relendo && avancando && !mais {
		// Tudo confirmado: o que veio depois no log (outros chats, via_api)
		// não precisa ser relido.
		nova = max(nova, ultimo)
	}
	if !relendo || nova > 0 {
		// GuardarPosicao nunca volta o cursor: since não desfaz a posição.
		if err := log.GuardarPosicao(context.WithoutCancel(ctx), conta, chave, nova); err != nil {
			s.o.Log.Error("mcp: guardar posição", "conta", conta, "erro", err)
			return nil, errors.New("erro ao guardar a posição")
		}
	}

	if len(linhas) == 0 {
		return Texto(txtNenhuma), nil
	}
	novas := len(linhas) - transcricoes
	cabeca := fmt.Sprintf("%d nova(s), %s em %d", novas, reacaoConfirmar, novas-falhas)
	if transcricoes > 0 {
		cabeca += fmt.Sprintf("; %d transcrição(ões) de áudio já confirmado", transcricoes)
	}
	if falhas > 0 {
		cabeca += fmt.Sprintf("; %d sem reação, voltam na próxima chamada", falhas)
		if motivo != "" {
			cabeca += " (" + motivo + ")"
		}
	}
	if mais {
		cabeca += "; há mais, chame de novo"
	}
	return Texto(cabeca + ":\n" + strings.Join(linhas, "\n")), nil
}
