package painel

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/contas"
)

// catalogo usa todos os parciais documentados no AGENTS.md. Com
// PAINEL_CATALOGO=<arquivo>.html o teste grava a página, para conferir o
// visual no navegador sem dados de verdade no painel.
const catalogo = `{{define "conteudo"}}
{{template "cabecalho-secao" (dict "Titulo" "Catálogo" "Apoio" "parciais")}}
{{template "cabecalho-conta" .Conta}}
<section class="cartao">
{{template "estado" (dict "Tipo" "ok" "Texto" "Conectado" "Grande" true)}}
<dl class="dados"><div class="dado"><dt>Número</dt><dd>+55 00 0000-0000</dd></div><div class="dado"><dt>Último evento</dt><dd>há 2 min</dd></div></dl>
</section>
{{template "aviso" (dict "Tipo" "ambar" "Titulo" "Limite de contato novo (463)" "Texto" "Converse só com contatos conhecidos por algumas horas.")}}
{{template "aviso" (dict "Tipo" "vermelho" "Titulo" "Ban temporário" "Texto" "O WhatsApp suspendeu o envio por algumas horas.")}}
<section class="cartao">
{{template "titulo-cartao" (dict "Titulo" "Estados" "Apoio" "ponto")}}
{{template "estado" (dict "Tipo" "ok" "Texto" "ok")}}
{{template "estado" (dict "Tipo" "aviso" "Texto" "aviso")}}
{{template "estado" (dict "Tipo" "perigo" "Texto" "perigo")}}
{{template "estado" (dict "Tipo" "neutro" "Texto" "neutro")}}
</section>
<section class="cartao">
{{template "titulo-cartao" (dict "Titulo" "Botões")}}
<div class="cartao-acoes">
{{template "botao" (dict "Texto" "Primário" "Tipo" "primario")}}
{{template "botao" (dict "Texto" "Secundário")}}
{{template "botao" (dict "Texto" "Perigo" "Tipo" "perigo" "HxPost" "/x" "HxConfirm" "Certeza?")}}
{{template "botao" (dict "Texto" "Desativado" "Desativado" true)}}
</div>
{{template "botao" (dict "Texto" "Link largo" "Href" "/x" "Largo" true "Tipo" "primario")}}
</section>
<section class="cartao">
{{template "titulo-cartao" (dict "Titulo" "Campo e copiar")}}
{{template "campo" (dict "Id" "numero" "Rotulo" "Seu número, com DDD" "Tipo" "tel" "InputMode" "tel" "Placeholder" "+55 27 99999-9999" "Ajuda" "Só números, com o DDD.")}}
{{template "copiar" (dict "Valor" "https://outro.exemplo.dev/mcp" "Rotulo" "endereço do MCP")}}
{{template "botao-copiar" (dict "Valor" "K7QF-2M9X" "Rotulo" "código" "Tipo" "secundario")}}
</section>
<div class="pilulas">
{{template "pilula" (dict "Texto" "Todas" "Ativa" true)}}
{{template "pilula" (dict "Texto" "Grupos")}}
{{template "pilula" (dict "Texto" "Link" "Href" "/x")}}
</div>
<section class="cartao cartao-lista">
<div class="cartao-topo">{{template "titulo-cartao" (dict "Titulo" "Lista e toggle")}}</div>
{{template "linha" (dict "Titulo" "Tarefas" "Apoio" "grupo" "Lateral" "14" "Href" "/x")}}
{{template "linha" (dict "Titulo" "Sem link" "Lateral" "3")}}
{{template "toggle" (dict "Id" "t1" "Rotulo" "Ligado" "Apoio" "apoio" "Ligado" true)}}
{{template "toggle" (dict "Id" "t2" "Rotulo" "Desligado")}}
{{template "vazio" (dict "Compacto" true "Icone" "chave" "Titulo" "Vazio compacto" "Texto" "Texto de apoio.")}}
</section>
{{template "cartao" (dict "Titulo" "Cartão simples" "Texto" "Texto do cartão." "Acao" (dict "Texto" "Ação" "Href" "/x"))}}
<section class="cartao">{{template "vazio" (dict "Icone" "mensagens" "Titulo" "Vazio" "Texto" "Texto." "Acao" (dict "Texto" "Ação" "Tipo" "primario" "Href" "/x"))}}</section>
<p>{{range $n := (lista "inicio" "mensagens" "agentes" "ajustes" "busca" "alerta" "celular" "chave" "lista" "check" "seta")}}{{template "icone" $n}}{{end}}</p>
{{end}}`

func TestParciais(t *testing.T) {
	base := telas["inicio"]
	tpl, err := base.Clone()
	if err != nil {
		t.Fatal(err)
	}
	tpl.Funcs(map[string]any{"lista": func(s ...string) []string { return s }})
	if _, err := tpl.Parse(catalogo); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	pg := Pagina{Titulo: "Catálogo", Secao: SecaoAjustes, Conta: contas.Conta{Email: "dono@exemplo.com", CriadaEm: time.Now()}}
	if err := tpl.ExecuteTemplate(&buf, "base", pg); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, quero := range []string{
		`role="switch"`, `checked`, `aria-pressed="true"`, `aria-pressed="false"`, `aria-current="page"`,
		`data-copiar="K7QF-2M9X"`, `<label class="campo-rotulo" for="numero">`, `aria-describedby="numero-ajuda"`,
		`hx-post="/x"`, `hx-confirm="Certeza?"`, ` disabled>`, `class="aviso aviso-vermelho"`, `<a class="linha" href="/x">`,
	} {
		if !strings.Contains(html, quero) {
			t.Errorf("catálogo sem %q", quero)
		}
	}
	if strings.Contains(html, "<no value>") {
		t.Error("parcial deixou <no value> no HTML")
	}
	if destino := os.Getenv("PAINEL_CATALOGO"); destino != "" {
		if err := os.WriteFile(destino, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
