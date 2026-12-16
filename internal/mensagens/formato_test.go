package mensagens_test

import (
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

func TestFormatoUnico(t *testing.T) {
	agora := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	longa := strings.Repeat("á", 1240)
	msgs := []mensagens.Mensagem{
		{ID: "M1", ChatJID: "5527900000001@s.whatsapp.net", ChatNome: "Bruno Arruda", RemetenteNome: "Bruno Arruda",
			Em: time.Date(2026, 12, 15, 21, 30, 0, 0, time.UTC), Midia: &mensagens.Midia{Tipo: "document", Arquivo: "EAP.pdf"}},
		{ID: "M2", ChatJID: "5527900000001@s.whatsapp.net", ChatNome: "Bruno Arruda", RemetenteNome: "Eu", DeMim: true,
			Em: time.Date(2026, 12, 16, 2, 57, 0, 0, time.UTC), Texto: longa},
	}
	got := mensagens.Formatar(msgs, mensagens.Formato{Cortar: mensagens.CorteAgentes, Agora: agora,
		Desde: time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC), Ate: time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)})
	linhas := strings.Split(got, "\n")
	quer := []string{
		"Período: 15/12 00:00 → 16/12 02:00 (horário de Brasília) · 1 conversa · 2 mensagens",
		"## Bruno Arruda (individual)",
		"[15/12 18:30] Bruno Arruda: [documento: EAP.pdf]",
	}
	for i, q := range quer {
		if linhas[i] != q {
			t.Errorf("linha %d = %q, queria %q", i, linhas[i], q)
		}
	}
	ultima := linhas[3]
	if !strings.HasPrefix(ultima, "[15/12 23:57] Eu: "+strings.Repeat("á", 500)+"…") ||
		!strings.HasSuffix(ultima, "(cortada: 1.240 caracteres; list_messages com with_ids e o id para ler inteira)") {
		t.Errorf("corte: %q", ultima)
	}

	com := mensagens.Linha(msgs[0], mensagens.Formato{ComIDs: true, Agora: agora})
	if com != "[15/12 18:30 id=M1] Bruno Arruda: [documento: EAP.pdf]" {
		t.Errorf("com IDs: %q", com)
	}
	if strings.Contains(got, "M1") {
		t.Error("ID apareceu sem ComIDs")
	}
	antiga := mensagens.Hora(time.Date(2025, 3, 2, 12, 0, 0, 0, time.UTC), agora)
	if antiga != "02/03/2025 09:00" {
		t.Errorf("data de outro ano = %q", antiga)
	}
}
