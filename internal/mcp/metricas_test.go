package mcp_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// metricas lê /metrics como o vmagent: direto, sem cabeçalho de proxy.
func (a *ambiente) metricas(t *testing.T) string {
	t.Helper()
	resp, err := http.Get(a.srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	corpo, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics = %d", resp.StatusCode)
	}
	return string(corpo)
}

// serie confere uma linha exata do /metrics.
func serie(t *testing.T, saida, linha string) {
	t.Helper()
	for _, l := range strings.Split(saida, "\n") {
		if l == linha {
			return
		}
	}
	t.Errorf("falta a linha %q", linha)
}

const lidBruno = "88000000000001@lid"

func TestMetricasDosEnviosPorContaSemConteudo(t *testing.T) {
	a := subir(t)
	fA := a.parear(t, "a@x.com")
	a.parear(t, "b@x.com")
	bA, cA := a.banco(t, "a@x.com")
	_, cB := a.banco(t, "b@x.com")
	// Bruno já escreveu para A (e o falso conhece o LID dele); o contato novo nunca escreveu.
	gravar(t, bA, mensagens.Mensagem{ID: "R1", ChatJID: bruno, Remetente: bruno, Em: time.Now().Add(-48 * time.Hour), Texto: "segredo recebido"})
	fA.MapearLID(jid(t, lidBruno), jid(t, bruno))

	tokA, _ := a.tokenPeloFluxo(t, "a@x.com")
	tokB, _ := a.tokenPeloFluxo(t, "b@x.com")
	csA, csB := a.conectar(t, tokA, ""), a.conectar(t, tokB, "")

	const segredo = "relatório confidencial de A"
	texto(t, csA, "send_message", map[string]any{"recipient": "+55 (27) 90000-0001", "message": segredo})
	texto(t, csA, "send_message", map[string]any{"recipient": "5527900000077", "message": segredo})
	texto(t, csA, "send_message", map[string]any{"recipient": lidBruno, "message": segredo})
	texto(t, csA, "send_message", map[string]any{"recipient": tarefas, "message": segredo})
	id := fA.Envios()[0].ID
	texto(t, csA, "react_to_message", map[string]any{"message_id": id})
	fA.FalharEnvios(1)
	erroDe(t, csA, "send_message", map[string]any{"recipient": bruno, "message": segredo})
	// Recusa antes do WhatsApp não é envio.
	erroDe(t, csA, "send_message", map[string]any{"recipient": "abc", "message": segredo})
	texto(t, csB, "send_message", map[string]any{"recipient": deB, "message": "segredo de B"})

	out := a.metricas(t)
	A, B := `conta="`+cA.ID+`"`, `conta="`+cB.ID+`"`
	for _, l := range []string{
		`wa_envios_api_total{` + A + `,acao="texto",destino="direto",resultado="ok"} 2`,
		`wa_envios_api_total{` + A + `,acao="texto",destino="direto_novo",resultado="ok"} 1`,
		`wa_envios_api_total{` + A + `,acao="texto",destino="grupo",resultado="ok"} 1`,
		`wa_envios_api_total{` + A + `,acao="reacao",destino="direto",resultado="ok"} 1`,
		`wa_envios_api_total{` + A + `,acao="texto",destino="direto",resultado="erro"} 1`,
		`wa_envios_api_total{` + A + `,acao="edicao",destino="direto_novo",resultado="ok"} 0`,
		`wa_envio_erros_total{` + A + `,acao="texto",codigo="outro"} 1`,
		`wa_envios_api_total{` + B + `,acao="texto",destino="direto_novo",resultado="ok"} 1`,
		`wa_envios_api_total{` + B + `,acao="texto",destino="direto",resultado="erro"} 0`,
		// Conta inteira nas últimas 24 h, lida do mensagens.db.
		`wa_conta_enviadas_24h{` + A + `} 4`,
		`wa_conta_conversas_24h{` + A + `} 3`,
		`wa_conta_conversas_novas_24h{` + A + `} 1`,
		`wa_conta_enviadas_24h{` + B + `} 1`,
		`wa_conta_conversas_novas_24h{` + B + `} 1`,
		// Tools por conta, com as séries zeradas desde o início.
		`mcp_tool_chamadas_total{` + A + `,tool="send_message",resultado="ok"} 4`,
		`mcp_tool_chamadas_total{` + A + `,tool="send_message",resultado="erro"} 2`,
		`mcp_tool_chamadas_total{` + A + `,tool="react_to_message",resultado="ok"} 1`,
		`mcp_tool_chamadas_total{` + B + `,tool="send_message",resultado="ok"} 1`,
		`mcp_tool_chamadas_total{` + B + `,tool="list_chats",resultado="ok"} 0`,
		`wa_conectado{` + A + `} 1`,
		`wa_pareado{` + B + `} 1`,
	} {
		serie(t, out, l)
	}
	if !strings.Contains(out, `wa_api_requisicoes_total{`+A+`,rota="/mcp",status="200"}`) {
		t.Errorf("requisições ao /mcp sem a conta do token")
	}
	if strings.Contains(out, `mcp_tool_resposta_caracteres_total{`+A+`,tool="send_message"} 0`) {
		t.Errorf("tamanho das respostas não contado")
	}
	for _, proibido := range []string{"segredo", "confidencial", "5527", "88000", "@s.whatsapp.net", "@g.us", "@lid", "a@x.com", "b@x.com", "x.com"} {
		if strings.Contains(out, proibido) {
			t.Errorf("/metrics vazou %q", proibido)
		}
	}
}
