package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"

	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

func tipos(l []sessoes.EnvioFalso) string {
	var s []string
	for _, e := range l {
		s = append(s, e.Tipo)
	}
	return strings.Join(s, ",")
}

func TestUpdateGroupMudaSoOQueMudou(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	g := jid(t, tarefas)
	f.DefinirGrupo(g, "Tarefas")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	pedido := map[string]any{"chat_jid": tarefas, "name": "🚨 Alarmes: sigiloso", "description": "desde 18:31", "icon_emoji": "🚨", "icon_color": "red"}

	if r := texto(t, cs, "update_group", pedido); r != "Grupo atualizado: nome, descrição, ícone · chat_jid="+tarefas {
		t.Fatalf("resposta = %q", r)
	}
	env := f.Envios()
	if tipos(env) != "grupo_nome,grupo_descricao,grupo_foto" || env[0].Texto != "🚨 Alarmes: sigiloso" || env[1].Texto != "desde 18:31" || env[2].Chat != g {
		t.Fatalf("o falso recebeu %+v", env)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(env[2].Midia.Dados))
	if err != nil || cfg.Width != 640 || cfg.Height != 640 {
		t.Fatalf("foto %+v %v", cfg, err)
	}
	// O nome novo vale na hora para as leituras, sem mexer na última mensagem.
	if ch, _ := b.Chat(context.Background(), tarefas); ch.Nome != "🚨 Alarmes: sigiloso" || ch.UltimaEm.IsZero() {
		t.Fatalf("chat = %+v", ch)
	}
	if ac := ultimaAcao(t, b); ac.Tool != "update_group" || !ac.Sucesso || ac.Chat != tarefas {
		t.Fatalf("ação = %+v", ac)
	}
	if strings.Contains(a.logs.String(), "sigiloso") {
		t.Fatal("o nome do grupo foi para o log")
	}

	// O mesmo pedido de novo não chega ao WhatsApp.
	if r := texto(t, cs, "update_group", pedido); r != "Nada a mudar · já estava igual: nome, descrição, ícone · chat_jid="+tarefas {
		t.Fatalf("resposta = %q", r)
	}
	if n := len(f.Envios()); n != 3 {
		t.Fatalf("%d envios, quero 3", n)
	}
	// Só a cor.
	pedido["icon_color"] = "#2e9e4f"
	if r := texto(t, cs, "update_group", pedido); r != "Grupo atualizado: ícone · já estava igual: nome, descrição · chat_jid="+tarefas {
		t.Fatalf("resposta = %q", r)
	}
	// Foto trocada no celular: o mesmo ícone volta a ser enviado.
	f.TrocarFotoPeloCelular(g)
	texto(t, cs, "update_group", pedido)
	// Descrição vazia apaga; omitida não mexe.
	texto(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "description": ""})
	texto(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "name": "Outro"})
	env = f.Envios()
	if tipos(env[3:]) != "grupo_foto,grupo_foto,grupo_descricao,grupo_nome" || env[5].Texto != "" {
		t.Fatalf("envios = %s", tipos(env[3:]))
	}
}

func TestUpdateGroupComImagem(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	f.DefinirGrupo(jid(t, tarefas), "Tarefas")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	img := image.NewRGBA(image.Rect(0, 0, 900, 300))
	for x := 300; x < 600; x++ {
		for y := range 300 {
			img.Set(x, y, color.RGBA{0, 0, 0xFF, 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	texto(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "file_base64": base64.StdEncoding.EncodeToString(buf.Bytes())})
	env := f.Envios()
	if tipos(env) != "grupo_foto" {
		t.Fatalf("envios = %s", tipos(env))
	}
	foto, err := jpeg.Decode(bytes.NewReader(env[0].Midia.Dados))
	if err != nil || foto.Bounds().Dx() != 640 || foto.Bounds().Dy() != 640 {
		t.Fatal(err, foto.Bounds())
	}
	if _, _, az, _ := foto.At(10, 10).RGBA(); az>>8 < 200 {
		t.Fatal("não recortou o centro")
	}

	// Arquivo que não é imagem: nem o nome muda.
	e := erroDe(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "name": "Novo", "file_base64": base64.StdEncoding.EncodeToString([]byte("não é imagem"))})
	if !strings.Contains(e, "não é uma imagem") || len(f.Envios()) != 1 {
		t.Fatalf("erro = %q, envios %d", e, len(f.Envios()))
	}
}

func TestUpdateGroupRecusas(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	g := jid(t, tarefas)
	f.DefinirGrupo(g, "Tarefas")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	for _, c := range []struct {
		args map[string]any
		quer string
	}{
		{map[string]any{"chat_jid": bruno, "name": "x"}, "precisa ser o JID de um grupo"},
		{map[string]any{"chat_jid": "Tarefas", "name": "x"}, "precisa ser o JID de um grupo"},
		{map[string]any{"chat_jid": tarefas}, "passe ao menos um"},
		{map[string]any{"chat_jid": tarefas, "name": "  "}, "passe ao menos um"},
		{map[string]any{"chat_jid": tarefas, "name": strings.Repeat("á", 101)}, "passa de 100"},
		{map[string]any{"chat_jid": tarefas, "name": "a\nb"}, "uma linha só"},
		{map[string]any{"chat_jid": tarefas, "description": strings.Repeat("á", 2049)}, "passa de 2048"},
		{map[string]any{"chat_jid": tarefas, "icon_color": "red"}, "passe os dois"},
		{map[string]any{"chat_jid": tarefas, "icon_emoji": "🚨", "url": "https://exemplo.com/a.png"}, "não os dois"},
		{map[string]any{"chat_jid": tarefas, "name": "x", "icon_emoji": "alarme"}, "único emoji"},
		{map[string]any{"chat_jid": tarefas, "name": "x", "icon_emoji": "🚨", "icon_color": "vermelho"}, "icon_color inválida"},
		{map[string]any{"chat_jid": "120363000000000999@g.us", "name": "x"}, "não achou esse grupo"},
	} {
		if e := erroDe(t, cs, "update_group", c.args); !strings.Contains(e, c.quer) {
			t.Errorf("%v: erro = %q", c.args, e)
		}
	}
	if n := len(f.Envios()); n != 0 {
		t.Fatalf("%d envios depois só de recusas", n)
	}

	f.FalharEnviosCom(1, whatsmeow.ErrIQForbidden)
	if e := erroDe(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "name": "x"}); !strings.Contains(e, "só administradores") {
		t.Fatalf("erro = %q", e)
	}
	b, _ := a.banco(t, "a@x.com")
	if ch, _ := b.Chat(context.Background(), tarefas); ch.Nome != "Tarefas" {
		t.Fatalf("troca recusada mudou o nome guardado: %q", ch.Nome)
	}
	f.FalharEnvios(1)
	if e := erroDe(t, cs, "update_group", map[string]any{"chat_jid": tarefas, "name": "x"}); e != "o WhatsApp não completou o ajuste do grupo; tente de novo" {
		t.Fatalf("erro = %q", e)
	}
}

// Falha no meio: a resposta diz o que já mudou, sem o erro cru.
func TestUpdateGroupPelaMetade(t *testing.T) {
	a := subir(t)
	a.povoar(t)
	f := a.parear(t, "a@x.com")
	g := jid(t, tarefas)
	f.DefinirGrupo(g, "Tarefas")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	pedido := map[string]any{"chat_jid": tarefas, "name": "Novo", "icon_emoji": "✅", "icon_color": "green"}

	f.FalharFotoGrupo(1)
	if e := erroDe(t, cs, "update_group", pedido); e != "mudou nome, mas não ícone: o WhatsApp não completou a troca; tente de novo" {
		t.Fatalf("erro = %q", e)
	}
	if r := texto(t, cs, "update_group", pedido); !strings.HasPrefix(r, "Grupo atualizado: ícone · já estava igual: nome") {
		t.Fatalf("resposta = %q", r)
	}
	if s := tipos(f.Envios()); s != "grupo_nome,grupo_foto" {
		t.Fatalf("envios = %s", s)
	}
}
