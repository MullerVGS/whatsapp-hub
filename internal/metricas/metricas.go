// Package metricas serve /metrics no formato de exposição do Prometheus, com
// os nomes e a semântica das métricas do fork (whatsapp-bridge/metricas.go e
// whatsapp-mcp-server/metricas.py) e o rótulo conta = ID da conta em todas as
// séries.
//
// Nenhum rótulo leva conteúdo de mensagem, telefone, JID ou argumento de tool:
// só tipos, códigos, nomes de tool e de rota. /metrics responde só a quem chama
// pela rede interna (o vmagent); pedido com cabeçalho de proxy recebe 404.
package metricas

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// Opcoes são as fontes dos medidores.
type Opcoes struct {
	// Contas lista as contas: cada uma ganha as séries zeradas e os medidores.
	Contas *contas.Store
	// Bancos dá o mensagens.db de cada conta (wa_conta_*_24h e direto_novo).
	Bancos *mensagens.Bancos
	// Backup devolve o estado do último backup; nil deixa as wa_backup_* de fora.
	Backup func() backup.Estado
	// Versao vai em wa_build_info.
	Versao string
	Log    *slog.Logger
}

// Metricas guarda os contadores e lê os medidores na hora da coleta. Um
// *Metricas nil aceita todas as chamadas e não conta nada.
type Metricas struct {
	o      Opcoes
	inicio time.Time

	mu       sync.Mutex
	gerente  *sessoes.Gerente
	contador map[serie]float64
	tools    []string
	contas   map[string]*estadoConta
}

type serie struct {
	nome   string
	rotulo string // já formatado: `a="x",b="y"`
}

type amostra struct {
	nome   string
	rotulo string
	valor  float64
}

// estadoConta é o que os eventos da sessão deixam para os medidores.
type estadoConta struct {
	banCodigo       int
	banExpira       time.Time
	ultimaAoVivo    time.Time
	ultimoConectado time.Time
}

// Novo cria as métricas; ligue ao gerente com Ligar antes de Iniciar.
func Novo(o Opcoes) *Metricas {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Versao == "" {
		o.Versao = "desconhecida"
	}
	return &Metricas{o: o, inicio: time.Now(), contador: map[serie]float64{}, contas: map[string]*estadoConta{}}
}

var ajuda = map[string]string{
	"wa_sessao_eventos_total":                      "Eventos da sessão do WhatsApp (conexão, queda, ban, logout), por tipo e motivo.",
	"wa_envios_api_total":                          "Envios feitos pelos agentes (tools do MCP), por ação, tipo de destino e resultado.",
	"wa_envio_erros_total":                         "Erros de envio pelos agentes, por ação e código devolvido pelo WhatsApp.",
	"wa_mensagens_ao_vivo_total":                   "Mensagens recebidas ao vivo, por tipo de conversa e origem (eu = outro aparelho da conta).",
	"wa_historico_mensagens_total":                 "Mensagens recebidas na sincronização de histórico.",
	"wa_falhas_decifrar_total":                     "Mensagens que o aparelho vinculado não conseguiu decifrar.",
	"wa_api_requisicoes_total":                     "Requisições HTTP ao hub, por rota e status (conta vazia = rota sem conta).",
	"wa_api_duracao_segundos_total":                "Soma das durações das requisições HTTP ao hub, por rota.",
	"wa_conectado":                                 "1 se a sessão com o WhatsApp está aberta e autenticada.",
	"wa_logado":                                    "1 se a sessão está autenticada.",
	"wa_pareado":                                   "1 se existe sessão pareada no store (0 depois de um logout).",
	"wa_ban_temporario":                            "1 enquanto um ban temporário recebido não expirou.",
	"wa_ban_temporario_codigo":                     "Código do último ban temporário (101 muitos desconhecidos, 102 bloqueios, 103 grupos, 104 mesma mensagem, 106 lista de transmissão).",
	"wa_ultima_mensagem_ao_vivo_timestamp_seconds": "Hora da última mensagem recebida ao vivo (início do processo enquanto não chega nenhuma).",
	"wa_ultimo_conectado_timestamp_seconds":        "Hora do último evento Connected.",
	"wa_inicio_timestamp_seconds":                  "Hora em que o processo do hub subiu.",
	"wa_conta_enviadas_24h":                        "Mensagens enviadas pela conta nas últimas 24 h, de qualquer aparelho.",
	"wa_conta_conversas_24h":                       "Conversas distintas para as quais a conta enviou nas últimas 24 h.",
	"wa_conta_conversas_novas_24h":                 "Conversas diretas com envio nas últimas 24 h sem nenhuma mensagem recebida da pessoa.",
	"wa_transcricoes_total":                        "Áudios que saíram da fila de transcrição, por resultado (ok, falha, expirada).",
	"wa_transcricao_duracao_segundos_total":        "Soma do tempo gasto por áudio, do download ao texto.",
	"wa_transcricao_audio_segundos_total":          "Soma da duração dos áudios transcritos.",
	"wa_transcricao_fila":                          "Áudios esperando transcrição.",
	"wa_build_info":                                "Revisão do código em execução.",
	"wa_backup_ok":                                 "1 se o último backup noturno (todas as contas juntas) deu certo.",
	"wa_backup_ultimo_ok_timestamp_seconds":        "Fim do último backup bem-sucedido desde que o processo subiu.",
	"wa_backup_ultima_tentativa_timestamp_seconds": "Fim da última execução do backup, com ou sem erro.",
	"mcp_tool_chamadas_total":                      "Chamadas de tool do MCP, por tool e resultado.",
	"mcp_tool_duracao_segundos_total":              "Soma das durações das chamadas, por tool.",
	"mcp_tool_resposta_caracteres_total":           "Soma do tamanho das respostas, por tool.",
}

// Séries que cada conta tem desde a primeira coleta, com 0, para que
// increase() enxergue o primeiro evento.
var (
	tiposSessao     = []string{"conectado", "desconectado", "keepalive_falhou", "keepalive_voltou", "substituida", "deslogado", "ban_temporario", "falha_conexao", "cliente_desatualizado", "erro_stream", "cat_erro", "pareado"}
	acoesEnvio      = []string{"texto", "midia", "reacao", "edicao", "apagar"}
	destinosEnvio   = []string{"grupo", "direto", "direto_novo"}
	conversasAoVivo = []string{"direto", "grupo", "status", "outro"}
)

func zerosDaConta(tools []string) [][]string {
	var z [][]string
	for _, t := range tiposSessao {
		z = append(z, []string{"wa_sessao_eventos_total", "tipo", t, "motivo", ""})
	}
	for _, a := range acoesEnvio {
		for _, d := range destinosEnvio {
			for _, r := range []string{"ok", "erro"} {
				z = append(z, []string{"wa_envios_api_total", "acao", a, "destino", d, "resultado", r})
			}
		}
	}
	for _, c := range conversasAoVivo {
		for _, o := range []string{"eu", "outros"} {
			z = append(z, []string{"wa_mensagens_ao_vivo_total", "conversa", c, "origem", o})
		}
	}
	z = append(z,
		[]string{"wa_historico_mensagens_total"},
		[]string{"wa_falhas_decifrar_total", "indisponivel", "false"},
		[]string{"wa_falhas_decifrar_total", "indisponivel", "true"},
	)
	for _, r := range []string{"ok", "falha", "expirada"} {
		z = append(z, []string{"wa_transcricoes_total", "resultado", r})
	}
	z = append(z, []string{"wa_transcricao_duracao_segundos_total"}, []string{"wa_transcricao_audio_segundos_total"})
	for _, t := range tools {
		z = append(z,
			[]string{"mcp_tool_chamadas_total", "tool", t, "resultado", "ok"},
			[]string{"mcp_tool_chamadas_total", "tool", t, "resultado", "erro"},
			[]string{"mcp_tool_duracao_segundos_total", "tool", t},
			[]string{"mcp_tool_resposta_caracteres_total", "tool", t},
		)
	}
	return z
}

// rotulos formata os pares, sempre com conta primeiro.
func rotulos(conta string, pares ...string) string {
	partes := make([]string, 0, 1+len(pares)/2)
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	partes = append(partes, fmt.Sprintf(`conta="%s"`, esc.Replace(conta)))
	for i := 0; i+1 < len(pares); i += 2 {
		partes = append(partes, fmt.Sprintf(`%s="%s"`, pares[i], esc.Replace(pares[i+1])))
	}
	return strings.Join(partes, ",")
}

func (m *Metricas) somar(nome string, v float64, conta string, pares ...string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.contador[serie{nome, rotulos(conta, pares...)}] += v
	m.mu.Unlock()
}

func (m *Metricas) inc(nome, conta string, pares ...string) { m.somar(nome, 1, conta, pares...) }

// estado devolve o estado da conta, criando; chamar com m.mu travado.
func (m *Metricas) estado(conta string) *estadoConta {
	e := m.contas[conta]
	if e == nil {
		e = &estadoConta{}
		m.contas[conta] = e
	}
	return e
}

// PrepararTool cria, em cada conta, as séries da tool com 0.
func (m *Metricas) PrepararTool(nome string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !slices.Contains(m.tools, nome) {
		m.tools = append(m.tools, nome)
	}
	m.mu.Unlock()
}

// Tool conta uma chamada de tool da conta; caracteres é o tamanho da resposta.
func (m *Metricas) Tool(conta, nome string, ok bool, d time.Duration, caracteres int) {
	if m == nil {
		return
	}
	r := "ok"
	if !ok {
		r = "erro"
	}
	m.inc("mcp_tool_chamadas_total", conta, "tool", nome, "resultado", r)
	m.somar("mcp_tool_duracao_segundos_total", d.Seconds(), conta, "tool", nome)
	m.somar("mcp_tool_resposta_caracteres_total", float64(caracteres), conta, "tool", nome)
}

// Transcricao conta um áudio que saiu da fila; segundos é a duração dele.
func (m *Metricas) Transcricao(conta, resultado string, d time.Duration, segundos int) {
	m.inc("wa_transcricoes_total", conta, "resultado", resultado)
	m.somar("wa_transcricao_duracao_segundos_total", d.Seconds(), conta)
	m.somar("wa_transcricao_audio_segundos_total", float64(segundos), conta)
}

// CabecalhosDeProxy marcam pedido que passou pela borda (Traefik, Pangolin).
var CabecalhosDeProxy = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded", "Remote-Email"}

// Handler atende /metrics: 404 para pedido com cabeçalho de proxy, para a
// borda nunca conseguir ler.
func (m *Metricas) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range CabecalhosDeProxy {
			if _, ok := r.Header[http.CanonicalHeaderKey(h)]; ok {
				http.NotFound(w, r)
				return
			}
		}
		m.escrever(r.Context(), w)
	})
}

func (m *Metricas) escrever(ctx context.Context, w http.ResponseWriter) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var ids []string
	if m.o.Contas != nil {
		lista, err := m.o.Contas.Listar(ctx)
		if err != nil {
			m.o.Log.Error("métricas: listar contas", "erro", err)
		}
		for _, c := range lista {
			ids = append(ids, c.ID)
		}
	}

	todas := map[string][]amostra{}
	tipo := map[string]string{}
	m.mu.Lock()
	tools := slices.Clone(m.tools)
	presentes := make(map[serie]bool, len(m.contador))
	for s, v := range m.contador {
		todas[s.nome] = append(todas[s.nome], amostra{s.nome, s.rotulo, v})
		tipo[s.nome] = "counter"
		presentes[s] = true
	}
	m.mu.Unlock()
	zeros := zerosDaConta(tools)
	for _, id := range ids {
		for _, z := range zeros {
			s := serie{z[0], rotulos(id, z[1:]...)}
			if !presentes[s] {
				todas[s.nome] = append(todas[s.nome], amostra{s.nome, s.rotulo, 0})
				tipo[s.nome] = "counter"
			}
		}
	}
	for _, id := range ids {
		for _, a := range m.medir(ctx, id) {
			todas[a.nome] = append(todas[a.nome], a)
			tipo[a.nome] = "gauge"
		}
	}

	nomes := make([]string, 0, len(todas))
	for n := range todas {
		nomes = append(nomes, n)
	}
	sort.Strings(nomes)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	for _, n := range nomes {
		if h := ajuda[n]; h != "" {
			fmt.Fprintf(w, "# HELP %s %s\n", n, h)
		}
		fmt.Fprintf(w, "# TYPE %s %s\n", n, tipo[n])
		as := todas[n]
		sort.Slice(as, func(i, j int) bool { return as[i].rotulo < as[j].rotulo })
		for _, a := range as {
			fmt.Fprintf(w, "%s{%s} %g\n", n, a.rotulo, a.valor)
		}
	}
}

func b2f(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

// medir lê os medidores de uma conta.
func (m *Metricas) medir(ctx context.Context, conta string) []amostra {
	r := rotulos(conta)
	m.mu.Lock()
	g := m.gerente
	e := *m.estado(conta)
	m.mu.Unlock()
	var sit sessoes.Situacao
	if g != nil {
		sit = g.Situacao(conta)
	}
	ultima := e.ultimaAoVivo
	if ultima.IsZero() {
		ultima = m.inicio
	}
	ban := e.banCodigo != 0 && (e.banExpira.IsZero() || time.Now().Before(e.banExpira))
	out := []amostra{
		{"wa_conectado", r, b2f(sit.Conectado)},
		// O cliente só se diz conectado depois de autenticar.
		{"wa_logado", r, b2f(sit.Conectado)},
		{"wa_pareado", r, b2f(sit.Pareado)},
		{"wa_ban_temporario", r, b2f(ban)},
		{"wa_ban_temporario_codigo", r, float64(e.banCodigo)},
		{"wa_ultima_mensagem_ao_vivo_timestamp_seconds", r, float64(ultima.Unix())},
		{"wa_inicio_timestamp_seconds", r, float64(m.inicio.Unix())},
		{"wa_build_info", rotulos(conta, "revision", m.o.Versao), 1},
	}
	if !e.ultimoConectado.IsZero() {
		out = append(out, amostra{"wa_ultimo_conectado_timestamp_seconds", r, float64(e.ultimoConectado.Unix())})
	}
	if m.o.Backup != nil {
		b := m.o.Backup()
		if !b.UltimaTentativa.IsZero() {
			out = append(out,
				amostra{"wa_backup_ok", r, b2f(b.Ok)},
				amostra{"wa_backup_ultima_tentativa_timestamp_seconds", r, float64(b.UltimaTentativa.Unix())},
			)
		}
		if !b.UltimoOK.IsZero() {
			out = append(out, amostra{"wa_backup_ultimo_ok_timestamp_seconds", r, float64(b.UltimoOK.Unix())})
		}
	}
	return append(out, m.medirConta(ctx, conta)...)
}
