package servidor_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

type ambienteMetricas struct {
	srv    *httptest.Server
	contas *contas.Store
	falsos *sessoes.Falsos
	ger    *sessoes.Gerente
	bk     *backup.Backup
}

// subirComMetricas monta o serviço como o main: métricas ligadas ao gerente
// antes de Iniciar e com o estado do backup.
func subirComMetricas(t *testing.T) *ambienteMetricas {
	t.Helper()
	dir := t.TempDir()
	store, err := contas.Abrir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Fechar() })
	bancos := mensagens.NovosBancos(store.Pasta)
	t.Cleanup(func() { bancos.Fechar() })
	a := &ambienteMetricas{contas: store, falsos: sessoes.NovosFalsos()}
	a.ger = sessoes.NovoGerente(store, a.falsos.Fabrica(), nil)
	a.ger.BackoffMin, a.ger.BackoffMax = 10*time.Millisecond, 50*time.Millisecond
	a.ger.EsperaConexao, a.ger.VerificarACada = time.Second, 20*time.Millisecond
	t.Cleanup(a.ger.Parar)
	a.bk = backup.Novo(backup.Opcoes{DataDir: dir, Destino: t.TempDir()})
	met := metricas.Novo(metricas.Opcoes{Contas: store, Bancos: bancos, Backup: a.bk.Estado, Versao: "abc123"})
	met.Ligar(a.ger)
	a.srv = httptest.NewServer(servidor.Novo(servidor.Opcoes{
		Contas: store, Gerente: a.ger, Mensagens: bancos, Metricas: met, Versao: "abc123",
	}))
	t.Cleanup(a.srv.Close)
	return a
}

// parear cria a conta do e-mail já pareada e espera conectar.
func (a *ambienteMetricas) parear(t *testing.T, email string) (contas.Conta, *sessoes.Falso) {
	t.Helper()
	c, err := a.contas.ObterOuCriar(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	pasta := a.contas.Pasta(c.ID)
	if err := os.MkdirAll(pasta, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pasta, sessoes.ArquivoSessao), []byte("falso"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.ger.Iniciar(context.Background()); err != nil {
		t.Fatal(err)
	}
	limite := time.Now().Add(5 * time.Second)
	for !a.ger.Situacao(c.ID).Conectado {
		if time.Now().After(limite) {
			t.Fatal("a conta não conectou")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return c, a.falsos.Da(c.ID)
}

func (a *ambienteMetricas) metricas(t *testing.T, cabecalho ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", a.srv.URL+"/metrics", nil)
	for i := 0; i+1 < len(cabecalho); i += 2 {
		req.Header.Set(cabecalho[i], cabecalho[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	corpo, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(corpo)
}

func exigirLinhas(t *testing.T, saida string, linhas ...string) {
	t.Helper()
	tem := map[string]bool{}
	for _, l := range strings.Split(saida, "\n") {
		tem[l] = true
	}
	for _, l := range linhas {
		if !tem[l] {
			t.Errorf("falta a linha %q", l)
		}
	}
}

func TestMetricasSoPelaRedeInterna(t *testing.T) {
	a := subirComMetricas(t)
	if _, err := a.contas.ObterOuCriar(context.Background(), "a@x.com"); err != nil {
		t.Fatal(err)
	}
	st, corpo := a.metricas(t)
	if st != http.StatusOK || !strings.Contains(corpo, "# TYPE wa_conectado gauge") {
		t.Fatalf("pedido interno: %d\n%s", st, corpo)
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-Ip", "Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto", "Remote-Email"} {
		st, corpo := a.metricas(t, h, "203.0.113.7")
		if st != http.StatusNotFound || strings.Contains(corpo, "wa_") {
			t.Errorf("com %s: %d %q", h, st, corpo)
		}
	}
}

func TestMetricasDaSessaoSeparadasPorConta(t *testing.T) {
	a := subirComMetricas(t)
	cA, fA := a.parear(t, "a@x.com")
	cB, _ := a.parear(t, "b@x.com")
	cC, err := a.contas.ObterOuCriar(context.Background(), "c@x.com") // entrou no painel e não pareou
	if err != nil {
		t.Fatal(err)
	}
	A, B, C := `conta="`+cA.ID+`"`, `conta="`+cB.ID+`"`, `conta="`+cC.ID+`"`

	fA.Emitir(&events.TemporaryBan{Code: events.TempBanSentToTooManyPeople, Expire: time.Hour})
	fA.Emitir(&events.StreamError{Code: "515"})
	fA.Emitir(&events.UndecryptableMessage{IsUnavailable: true})
	fA.Emitir(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: types.NewJID("5527900000001", types.DefaultUserServer), Sender: types.NewJID("5527900000001", types.DefaultUserServer)},
			ID:            "VIVO1", Timestamp: time.Now(),
		},
	})

	req, _ := http.NewRequest("GET", a.srv.URL+"/", nil)
	req.Header.Set("Remote-Email", "a@x.com")
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}

	_, out := a.metricas(t)
	exigirLinhas(t, out,
		`wa_api_requisicoes_total{`+A+`,rota="/{$}",status="200"} 1`,
		`wa_conectado{`+A+`} 1`, `wa_conectado{`+B+`} 1`, `wa_conectado{`+C+`} 0`,
		`wa_pareado{`+A+`} 1`, `wa_pareado{`+C+`} 0`,
		`wa_ban_temporario{`+A+`} 1`, `wa_ban_temporario{`+B+`} 0`,
		`wa_ban_temporario_codigo{`+A+`} 101`,
		`wa_sessao_eventos_total{`+A+`,tipo="ban_temporario",motivo="101"} 1`,
		`wa_sessao_eventos_total{`+A+`,tipo="erro_stream",motivo="515"} 1`,
		`wa_sessao_eventos_total{`+A+`,tipo="conectado",motivo=""} 1`,
		`wa_sessao_eventos_total{`+B+`,tipo="conectado",motivo=""} 1`,
		`wa_sessao_eventos_total{`+B+`,tipo="ban_temporario",motivo=""} 0`,
		`wa_sessao_eventos_total{`+C+`,tipo="conectado",motivo=""} 0`,
		`wa_falhas_decifrar_total{`+A+`,indisponivel="true"} 1`,
		`wa_falhas_decifrar_total{`+B+`,indisponivel="true"} 0`,
		`wa_mensagens_ao_vivo_total{`+A+`,conversa="direto",origem="outros"} 1`,
		`wa_mensagens_ao_vivo_total{`+B+`,conversa="direto",origem="outros"} 0`,
		`wa_build_info{`+C+`,revision="abc123"} 1`,
	)
	for _, l := range strings.Split(out, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !strings.Contains(l, `{conta="`) {
			t.Errorf("série sem o rótulo conta primeiro: %q", l)
		}
	}
	for _, proibido := range []string{"5527", "VIVO1", "@s.whatsapp.net", "x.com"} {
		if strings.Contains(out, proibido) {
			t.Errorf("/metrics vazou %q", proibido)
		}
	}

	// O ban acaba quando a conta conecta de novo.
	fA.Emitir(&events.Connected{})
	_, out = a.metricas(t)
	exigirLinhas(t, out, `wa_ban_temporario{`+A+`} 0`, `wa_sessao_eventos_total{`+A+`,tipo="conectado",motivo=""} 2`)
}

func TestMetricaDoBackup(t *testing.T) {
	a := subirComMetricas(t)
	cA, _ := a.parear(t, "a@x.com")
	A := `conta="` + cA.ID + `"`
	_, out := a.metricas(t)
	if strings.Contains(out, "wa_backup_") {
		t.Fatalf("backup antes de rodar:\n%s", out)
	}

	// O sessão.db do falso não é SQLite: o backup falha.
	if _, err := a.bk.Rodar(context.Background()); err == nil {
		t.Fatal("o backup devia falhar com o sessão.db falso")
	}
	_, out = a.metricas(t)
	exigirLinhas(t, out, `wa_backup_ok{`+A+`} 0`)
	if strings.Contains(out, "wa_backup_ultimo_ok_timestamp_seconds") {
		t.Errorf("último ok sem nenhum backup bem-sucedido")
	}

	a.ger.Parar()
	if err := os.Remove(filepath.Join(a.contas.Pasta(cA.ID), sessoes.ArquivoSessao)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.bk.Rodar(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, out = a.metricas(t)
	est := a.bk.Estado()
	exigirLinhas(t, out,
		`wa_backup_ok{`+A+`} 1`,
		`wa_backup_ultimo_ok_timestamp_seconds{`+A+`} `+valor(est.UltimoOK.Unix()),
		`wa_backup_ultima_tentativa_timestamp_seconds{`+A+`} `+valor(est.UltimaTentativa.Unix()),
	)
}

// valor formata como o /metrics escreve.
func valor(n int64) string { return strconv.FormatFloat(float64(n), 'g', -1, 64) }
