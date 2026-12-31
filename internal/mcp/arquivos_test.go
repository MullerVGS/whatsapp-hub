package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/MullerVGS/whatsapp-hub/internal/acoes"
	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/cifrateste"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
)

// --- relógio e rede comandados pelo teste ---

type relogio struct {
	mu     sync.Mutex
	avanco time.Duration
}

func (r *relogio) agora() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Add(r.avanco)
}

func (r *relogio) avancar(d time.Duration) {
	r.mu.Lock()
	r.avanco += d
	r.mu.Unlock()
}

// redeTeste faz o papel do DNS e da regra de endereços: sem liberar, vale a
// regra de produção (só públicos); liberar trata alguns endereços de loopback
// como se fossem públicos, para o servidor de teste fazer papel de site.
type redeTeste struct {
	mu        sync.Mutex
	liberados map[netip.Addr]bool
	nomes     map[string][]netip.Addr
	// rebind responde o primeiro endereço na primeira consulta e o segundo depois.
	rebind    map[string][2]netip.Addr
	consultas map[string]int
}

func (r *redeTeste) liberar(ips ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.liberados = map[netip.Addr]bool{}
	for _, s := range ips {
		r.liberados[netip.MustParseAddr(s)] = true
	}
}

func (r *redeTeste) nome(host string, ips ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nomes == nil {
		r.nomes = map[string][]netip.Addr{}
	}
	for _, s := range ips {
		r.nomes[host] = append(r.nomes[host], netip.MustParseAddr(s))
	}
}

func (r *redeTeste) religar(host, primeiro, depois string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rebind == nil {
		r.rebind = map[string][2]netip.Addr{}
	}
	r.rebind[host] = [2]netip.Addr{netip.MustParseAddr(primeiro), netip.MustParseAddr(depois)}
}

func (r *redeTeste) permitido(ip netip.Addr) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.liberados == nil {
		return arquivos.Publico(ip)
	}
	return r.liberados[ip]
}

func (r *redeTeste) resolver(_ context.Context, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.consultas == nil {
		r.consultas = map[string]int{}
	}
	r.consultas[host]++
	if par, ok := r.rebind[host]; ok {
		if r.consultas[host] == 1 {
			return []netip.Addr{par[0]}, nil
		}
		return []netip.Addr{par[1]}, nil
	}
	if l, ok := r.nomes[host]; ok {
		return l, nil
	}
	return nil, fmt.Errorf("nome desconhecido no teste")
}

// --- ajudantes ---

var pdf = []byte("%PDF-1.4\n%arquivo de teste com bytes \x00\x01\x02 binários\n%%EOF\n")

// nomeNoDisco é como a mídia de uma mensagem fica no store: em conta cifrada,
// sem o nome do arquivo.
func nomeNoDisco(id, nome string) string {
	if cifrateste.Ligado() {
		return id
	}
	return id + "_" + nome
}

func chamarRes(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res
}

func jsonDe(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) map[string]any {
	t.Helper()
	s := texto(t, cs, tool, args)
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%s não devolveu JSON: %s", tool, s)
	}
	return m
}

// gravarMidia publica os bytes na CDN do falso e grava a mensagem com a mídia.
func gravarMidia(t *testing.T, f *sessoes.Falso, b *mensagens.Banco, chat, id, tipo, nome, mime string, dados []byte) {
	t.Helper()
	sm := f.PublicarMidia(tipo, dados)
	gravar(t, b, mensagens.Mensagem{ID: id, ChatJID: chat, Remetente: chat, Em: time.Now().Add(-time.Hour), Midia: &mensagens.Midia{
		Tipo: tipo, Arquivo: nome, Mimetype: mime, URL: sm.URL, DirectPath: sm.DirectPath, MediaKey: sm.MediaKey,
		FileSHA256: sm.FileSHA256, FileEncSHA256: sm.FileEncSHA256, Tamanho: sm.Tamanho,
	}})
}

func (a *ambiente) get(t *testing.T, metodo, u string, cab map[string]string, corpo io.Reader) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(metodo, u, corpo)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func ultimoEnvio(t *testing.T, f *sessoes.Falso) sessoes.EnvioFalso {
	t.Helper()
	l := f.Envios()
	if len(l) == 0 {
		t.Fatal("o falso não recebeu envio")
	}
	return l[len(l)-1]
}

var reToken = regexp.MustCompile(`/arquivos/[du]/([A-Za-z0-9_-]{43})`)

// --- testes ---

func TestGetMediaDocumentoEIdaEVoltaPorCaminhoEBase64(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	gravarMidia(t, f, b, bruno, "D1", "document", "../contrato.pdf", "application/pdf", pdf)

	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1"})
	caminho := "midia/" + bruno + "/" + nomeNoDisco("D1", "contrato.pdf")
	if r["success"] != true || r["filename"] != "contrato.pdf" || r["mimetype"] != "application/pdf" ||
		r["size_bytes"] != float64(len(pdf)) || r["path"] != caminho || r["chat_jid"] != bruno || r["type"] != "document" {
		t.Fatalf("get_media = %v", r)
	}
	if got, _ := base64.StdEncoding.DecodeString(r["content_base64"].(string)); !bytes.Equal(got, pdf) {
		t.Fatal("content_base64 não tem os mesmos bytes")
	}
	du, _ := r["download_url"].(string)
	if !strings.HasPrefix(du, a.srv.URL+"/arquivos/d/") || r["download_url_expires_at"] == nil {
		t.Fatalf("download_url = %q", du)
	}

	// O link: GET, HEAD e Range, sempre como anexo opaco.
	resp, corpo := a.get(t, "GET", du, nil, nil)
	if resp.StatusCode != 200 || !bytes.Equal(corpo, pdf) {
		t.Fatalf("GET do link = %d (%d bytes)", resp.StatusCode, len(corpo))
	}
	h := resp.Header
	if h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") ||
		!strings.Contains(h.Get("Content-Disposition"), "contrato.pdf") || h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("cabeçalhos do download: %v", h)
	}
	resp, corpo = a.get(t, "HEAD", du, nil, nil)
	if resp.StatusCode != 200 || len(corpo) != 0 || resp.ContentLength != int64(len(pdf)) {
		t.Fatalf("HEAD = %d, %d bytes, Content-Length %d", resp.StatusCode, len(corpo), resp.ContentLength)
	}
	resp, corpo = a.get(t, "GET", du, map[string]string{"Range": "bytes=2-6"}, nil)
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(corpo, pdf[2:7]) ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 2-6/%d", len(pdf)) {
		t.Fatalf("Range = %d %q %q", resp.StatusCode, corpo, resp.Header.Get("Content-Range"))
	}

	// Segunda vez vem do store da conta, sem baixar de novo.
	jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1", "chat_jid": bruno})
	if f.Baixadas() != 1 {
		t.Fatalf("baixou %d vezes", f.Baixadas())
	}
	// include_content=false: só metadados e link.
	if r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1", "include_content": false}); r["content_base64"] != nil || r["download_url"] == nil {
		t.Fatalf("include_content=false = %v", r)
	}

	// Encaminhar pelo path: os mesmos bytes, com o nome sem o ID.
	out := texto(t, cs, "send_file", map[string]any{"recipient": ana, "file_path": caminho, "caption": "segue o contrato"})
	env := ultimoEnvio(t, f)
	if env.Tipo != "midia" || env.Chat.String() != ana || env.Texto != "segue o contrato" || env.Midia.Tipo != sessoes.EnvioDocumento ||
		env.Midia.Nome != "contrato.pdf" || env.Midia.Mimetype != "application/pdf" || !bytes.Equal(env.Midia.Dados, pdf) {
		t.Fatalf("envio = %+v", env)
	}
	if out != fmt.Sprintf("Arquivo enviado como documento · message_id=%s · chat_jid=%s · filename=contrato.pdf · mimetype=application/pdf · size_bytes=%d", env.ID, ana, len(pdf)) {
		t.Fatalf("resposta = %q", out)
	}
	m, err := b.Mensagem(context.Background(), ana, env.ID)
	if err != nil || !m.ViaAPI || !m.DeMim || m.Texto != "segue o contrato" || m.Midia == nil || m.Midia.Tipo != "document" ||
		m.Midia.Arquivo != "contrato.pdf" || len(m.Midia.MediaKey) == 0 || m.Midia.DirectPath == "" {
		t.Fatalf("gravada = %+v (%v)", m, err)
	}
	if l := texto(t, cs, "list_messages", map[string]any{"chat_jid": ana, "limit": 1}); !strings.Contains(l, "[documento: contrato.pdf]") {
		t.Fatalf("list_messages não mostra o documento enviado:\n%s", l)
	}
	// A enviada também é baixável pelo get_media, com os mesmos bytes.
	r2 := jsonDe(t, cs, "get_media", map[string]any{"message_id": env.ID})
	if got, _ := base64.StdEncoding.DecodeString(r2["content_base64"].(string)); !bytes.Equal(got, pdf) {
		t.Fatal("a enviada voltou com outros bytes")
	}

	// Ida e volta por base64 (com prefixo data:).
	texto(t, cs, "send_file", map[string]any{"recipient": bruno, "file_base64": "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(pdf), "filename": "outro"})
	env = ultimoEnvio(t, f)
	if !bytes.Equal(env.Midia.Dados, pdf) || env.Midia.Nome != "outro.pdf" || env.Midia.Tipo != sessoes.EnvioDocumento {
		t.Fatalf("base64: %+v", env.Midia)
	}

	// Log de ações e log do processo: tool registrada, nenhum token nem conteúdo.
	if ac := ultimaAcao(t, b); ac.Tool != "send_file" || !ac.Sucesso || ac.Chat != bruno || !acoes.Escrita("send_file") {
		t.Fatalf("ação = %+v", ac)
	}
	logs := a.logs.String()
	tok := reToken.FindStringSubmatch(du)[1]
	if strings.Contains(logs, tok) || !strings.Contains(logs, "arquivos: download") || strings.Contains(logs, "segue o contrato") {
		t.Fatalf("log com token ou conteúdo, ou sem o download:\n%s", logs)
	}
}

func TestGetMediaRecusas(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	fb := a.parear(t, "b@x.com")
	bb, _ := a.banco(t, "b@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	gravar(t, b, mensagens.Mensagem{ID: "T1", ChatJID: bruno, Remetente: bruno, Em: time.Now(), Texto: "só texto"})
	gravar(t, b, mensagens.Mensagem{ID: "I1", ChatJID: bruno, Remetente: bruno, Em: time.Now(), Midia: &mensagens.Midia{Tipo: "image"}})
	gravarMidia(t, fb, bb, deB, "BX", "document", "segredo.pdf", "application/pdf", []byte("%PDF segredo de B"))
	// Na CDN do falso de A, mas a mensagem aponta para um caminho que não existe.
	gravar(t, b, mensagens.Mensagem{ID: "X1", ChatJID: bruno, Remetente: bruno, Em: time.Now(), Midia: &mensagens.Midia{
		Tipo: "document", Arquivo: "x.pdf", DirectPath: "/v/inexistente", MediaKey: []byte{1}, FileSHA256: []byte{1}, FileEncSHA256: []byte{1}}})
	_ = f

	casos := map[string]map[string]any{
		"a mensagem não tem mídia":                     {"message_id": "T1"},
		"não guardou os dados de download":             {"message_id": "I1"},
		"mensagem não encontrada nesta conta":          {"message_id": "BX"},
		"o WhatsApp não completou o download da mídia": {"message_id": "X1"},
		"message_id é obrigatório":                     {"message_id": ""},
	}
	for quero, args := range casos {
		if e := erroDe(t, cs, "get_media", args); !strings.Contains(e, quero) {
			t.Errorf("get_media(%v) = %q, quero %q", args, e, quero)
		}
	}
	if strings.Contains(a.logs.String(), "inexistente") {
		t.Fatal("o log leva o caminho da mídia")
	}
}

func TestGetMediaGrandeSemBase64(t *testing.T) {
	a := subirCom(t, func(o *arquivos.Opcoes) { o.MaxConteudo = 1000 })
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	grande := bytes.Repeat([]byte("v"), 1001)
	gravarMidia(t, f, b, bruno, "V1", "video", "", "video/mp4", grande)
	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "V1"})
	if r["content_base64"] != nil || !strings.Contains(fmt.Sprint(r["content_omitted"]), "download_url") ||
		r["filename"] != "video.mp4" || r["mimetype"] != "video/mp4" || r["size_bytes"] != float64(1001) {
		t.Fatalf("get_media grande = %v", r)
	}
	_, corpo := a.get(t, "GET", r["download_url"].(string), nil, nil)
	if !bytes.Equal(corpo, grande) {
		t.Fatal("o link do arquivo grande trouxe outros bytes")
	}
}

func ruido(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(r.IntN(256))
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	return img
}

// comOrientacao põe um APP1 Exif com Orientation logo depois do SOI.
func comOrientacao(jpg []byte, o uint16) []byte {
	var tiff bytes.Buffer
	tiff.WriteString("MM\x00\x2a")
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1))
	_ = binary.Write(&tiff, binary.BigEndian, []uint16{0x0112, 3})
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))
	_ = binary.Write(&tiff, binary.BigEndian, []uint16{o, 0})
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0))
	seg := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(jpg[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(seg)+2))
	out.Write(seg)
	out.Write(jpg[2:])
	return out.Bytes()
}

func TestGetMediaImagem(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")

	var grande bytes.Buffer
	_ = png.Encode(&grande, ruido(2400, 1800))
	gravarMidia(t, f, b, bruno, "IMG1", "image", "", "image/png", grande.Bytes())
	var pequena bytes.Buffer
	_ = png.Encode(&pequena, ruido(40, 30))
	gravarMidia(t, f, b, bruno, "IMG2", "image", "", "image/png", pequena.Bytes())
	var deitada bytes.Buffer
	_ = jpeg.Encode(&deitada, ruido(2000, 1000), &jpeg.Options{Quality: 90})
	gravarMidia(t, f, b, bruno, "IMG3", "image", "", "image/jpeg", comOrientacao(deitada.Bytes(), 6))

	imagem := func(id string) (*sdk.ImageContent, string) {
		t.Helper()
		res := chamarRes(t, cs, "get_media", map[string]any{"message_id": id})
		if res.IsError || len(res.Content) != 2 {
			t.Fatalf("get_media(%s) = %+v", id, res.Content)
		}
		tc, _ := res.Content[0].(*sdk.TextContent)
		ic, ok := res.Content[1].(*sdk.ImageContent)
		if !ok || tc == nil {
			t.Fatalf("get_media(%s) sem imagem: %+v", id, res.Content)
		}
		return ic, tc.Text
	}

	ic, leg := imagem("IMG1")
	cfg, formato, err := image.DecodeConfig(bytes.NewReader(ic.Data))
	if err != nil || formato != "jpeg" || ic.MIMEType != "image/jpeg" || max(cfg.Width, cfg.Height) > 1568 || len(ic.Data) > 1_000_000 {
		t.Fatalf("reduzida: %s %dx%d %d bytes (%v)", formato, cfg.Width, cfg.Height, len(ic.Data), err)
	}
	if cfg.Width != 1568 || cfg.Height != 1176 || !strings.Contains(leg, "reduzida de 2400x1800") || !strings.Contains(leg, "midia/"+bruno+"/"+nomeNoDisco("IMG1", "image.png")) {
		t.Fatalf("legenda %q, %dx%d", leg, cfg.Width, cfg.Height)
	}

	ic, leg = imagem("IMG2")
	if !bytes.Equal(ic.Data, pequena.Bytes()) || ic.MIMEType != "image/png" || strings.Contains(leg, "reduzida") {
		t.Fatalf("a pequena devia ir como veio: %s %q", ic.MIMEType, leg)
	}

	ic, _ = imagem("IMG3")
	cfg, _, _ = image.DecodeConfig(bytes.NewReader(ic.Data))
	if cfg.Width != 784 || cfg.Height != 1568 {
		t.Fatalf("orientação 6 do EXIF não girou: %dx%d", cfg.Width, cfg.Height)
	}

	// as_file: o arquivo original em JSON.
	r := jsonDe(t, cs, "get_media", map[string]any{"message_id": "IMG3", "as_file": true})
	if got, _ := base64.StdEncoding.DecodeString(r["content_base64"].(string)); !bytes.Equal(got, comOrientacao(deitada.Bytes(), 6)) || r["mimetype"] != "image/jpeg" {
		t.Fatalf("as_file não devolveu o original (%v)", r["mimetype"])
	}
}

func TestAnotacoesDosArquivos(t *testing.T) {
	a := subir(t)
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	quero := map[string]struct {
		leitura, idempotente, mundo bool
		obrigatorios                string
	}{
		"get_media":         {true, true, true, "message_id"},
		"send_file":         {false, false, true, "recipient"},
		"create_upload_url": {false, false, false, ""},
	}
	achadas := 0
	for _, tl := range res.Tools {
		q, ok := quero[tl.Name]
		if !ok {
			continue
		}
		achadas++
		an := tl.Annotations
		if an == nil || an.ReadOnlyHint != q.leitura || an.IdempotentHint != q.idempotente || an.DestructiveHint == nil ||
			*an.DestructiveHint || an.OpenWorldHint == nil || *an.OpenWorldHint != q.mundo {
			t.Errorf("%s: anotações %+v", tl.Name, an)
		}
		if !q.leitura && !acoes.Escrita(tl.Name) {
			t.Errorf("%s falta em acoes.Escrita", tl.Name)
		}
		esq, _ := tl.InputSchema.(map[string]any)
		var obrig []string
		if l, ok := esq["required"].([]any); ok {
			for _, x := range l {
				obrig = append(obrig, x.(string))
			}
		}
		if strings.Join(obrig, ",") != q.obrigatorios {
			t.Errorf("%s: obrigatórios %v", tl.Name, obrig)
		}
		if len(tl.Description) > 600 {
			t.Errorf("%s: descrição com %d bytes", tl.Name, len(tl.Description))
		}
	}
	if achadas != 3 {
		t.Fatalf("achei %d das 3 tools de arquivos", achadas)
	}
}

// siteDeTeste faz papel de site público para o send_file por URL.
func siteDeTeste(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	var porta string
	mux := http.NewServeMux()
	mux.HandleFunc("/arquivo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="../Nota Fiscal.pdf"`)
		_, _ = w.Write(pdf)
	})
	mux.HandleFunc("/sem-nome", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		var b bytes.Buffer
		_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 3, 3)))
		_, _ = w.Write(b.Bytes())
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/arquivo", http.StatusFound) })
	mux.HandleFunc("/redir-ip-interno", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.2:"+porta+"/arquivo", http.StatusFound)
	})
	mux.HandleFunc("/redir-nome-interno", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://interno.teste:"+porta+"/arquivo", http.StatusFound)
	})
	mux.HandleFunc("/redir-mesmo-host", func(w http.ResponseWriter, r *http.Request) {
		// Fecha a conexão: o próximo pedido resolve o nome de novo.
		w.Header().Set("Connection", "close")
		http.Redirect(w, r, "/arquivo", http.StatusFound)
	})
	mux.HandleFunc("/ftp", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "ftp://publico.teste/arquivo", http.StatusFound)
	})
	mux.HandleFunc("/sumiu", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	porta = u.Port()
	return srv, porta
}

func TestSendFilePorURLSoEnderecoPublico(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	site, porta := siteDeTeste(t)

	// Regra de produção: o servidor de teste (loopback) não é público.
	if e := erroDe(t, cs, "send_file", map[string]any{"recipient": bruno, "url": site.URL + "/arquivo"}); !strings.Contains(e, "não é público") {
		t.Fatalf("loopback aceito: %q", e)
	}
	if strings.Contains(a.logs.String(), site.URL) {
		t.Fatal("o log leva a url")
	}

	// Agora 127.0.0.1 faz papel de endereço público; 127.0.0.2 e 10.0.0.5 continuam internos.
	a.rede.liberar("127.0.0.1")
	a.rede.nome("publico.teste", "127.0.0.1")
	a.rede.nome("interno.teste", "10.0.0.5")
	a.rede.nome("misto.teste", "127.0.0.1", "10.0.0.5")
	a.rede.religar("rebind.teste", "127.0.0.1", "127.0.0.2")
	base := "http://publico.teste:" + porta

	for _, caminho := range []string{"/arquivo", "/redir"} {
		texto(t, cs, "send_file", map[string]any{"recipient": bruno, "url": base + caminho})
		env := ultimoEnvio(t, f)
		if !bytes.Equal(env.Midia.Dados, pdf) || env.Midia.Nome != "Nota Fiscal.pdf" || env.Midia.Mimetype != "application/pdf" {
			t.Fatalf("url %s: %+v", caminho, env.Midia)
		}
	}
	// Sem nome na resposta: o nome sai da URL e o tipo do Content-Type.
	texto(t, cs, "send_file", map[string]any{"recipient": bruno, "url": base + "/sem-nome"})
	if env := ultimoEnvio(t, f); env.Midia.Nome != "sem-nome.png" || env.Midia.Tipo != sessoes.EnvioImagem {
		t.Fatalf("sem nome: %+v", env.Midia)
	}
	enviados := len(f.Envios())

	casos := map[string]string{
		base + "/redir-ip-interno":                           "não é público",
		base + "/redir-nome-interno":                         "não é público",
		"http://misto.teste:" + porta + "/arquivo":           "não é público",
		"http://interno.teste:" + porta + "/arquivo":         "não é público",
		"http://rebind.teste:" + porta + "/redir-mesmo-host": "não é público",
		"http://[::1]:" + porta + "/arquivo":                 "não é público",
		"http://169.254.169.254/latest/meta-data":            "não é público",
		base + "/ftp":        "http ou https",
		"file:///etc/passwd": "http ou https",
		base + "/sumiu":      "HTTP 404",
	}
	for u, quero := range casos {
		if e := erroDe(t, cs, "send_file", map[string]any{"recipient": bruno, "url": u}); !strings.Contains(e, quero) {
			t.Errorf("url %s: %q, quero %q", u, e, quero)
		}
	}
	if len(f.Envios()) != enviados {
		t.Fatal("uma url recusada chegou ao WhatsApp")
	}
	// O rebind foi consultado duas vezes: a segunda conexão caiu no endereço interno.
	if a.rede.consultas["rebind.teste"] != 2 {
		t.Fatalf("rebind.teste consultado %d vezes", a.rede.consultas["rebind.teste"])
	}
	// O baixado por URL não fica no store.
	_, c := a.banco(t, "a@x.com")
	if itens, _ := os.ReadDir(filepath.Join(a.contas.Pasta(c.ID), "uploads")); len(itens) != 0 {
		t.Fatalf("sobrou %d itens em uploads", len(itens))
	}
}

func TestLinksPorContaUsoUnicoEExpiracao(t *testing.T) {
	a := subir(t)
	fa := a.parear(t, "a@x.com")
	ba, ca := a.banco(t, "a@x.com")
	fb := a.parear(t, "b@x.com")
	bb, _ := a.banco(t, "b@x.com")
	csA := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	csB := a.conectar(t, a.tokenDireto(t, "b@x.com", "cli"), "")

	// Upload por link: PUT cru, uso único.
	up := jsonDe(t, csA, "create_upload_url", map[string]any{"filename": "../Relatório 2026.pdf"})
	uu, _ := up["upload_url"].(string)
	if !strings.HasPrefix(uu, a.srv.URL+"/arquivos/u/") || up["method"] != "PUT" || up["max_bytes"] != float64(arquivos.MaxArquivoPadrao) {
		t.Fatalf("create_upload_url = %v", up)
	}
	resp, corpo := a.get(t, "PUT", uu, nil, bytes.NewReader(pdf))
	var rec map[string]any
	_ = json.Unmarshal(corpo, &rec)
	fp, _ := rec["file_path"].(string)
	if resp.StatusCode != 200 || !strings.HasPrefix(fp, "uploads/") || (!strings.HasSuffix(fp, "/Relatório 2026.pdf") && !cifrateste.Ligado()) || rec["filename"] != "Relatório 2026.pdf" ||
		rec["size_bytes"] != float64(len(pdf)) || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("upload = %d %s", resp.StatusCode, corpo)
	}
	if resp, _ := a.get(t, "PUT", uu, nil, bytes.NewReader(pdf)); resp.StatusCode != 404 {
		t.Fatalf("link usado = %d", resp.StatusCode)
	}

	// O arquivo é de A: B não alcança nem pelo relativo nem pelo absoluto.
	abs := filepath.Join(a.contas.Pasta(ca.ID), filepath.FromSlash(fp))
	for _, p := range []string{fp, abs} {
		if e := erroDe(t, csB, "send_file", map[string]any{"recipient": deB, "file_path": p}); !strings.Contains(e, "store da conta") {
			t.Errorf("B usou o arquivo de A por %q: %s", p, e)
		}
	}
	if len(fb.Envios()) != 0 {
		t.Fatal("B enviou o arquivo de A")
	}
	texto(t, csA, "send_file", map[string]any{"recipient": bruno, "file_path": fp})
	if env := ultimoEnvio(t, fa); !bytes.Equal(env.Midia.Dados, pdf) || env.Midia.Nome != "Relatório 2026.pdf" {
		t.Fatalf("A pelo upload: %+v", env.Midia)
	}

	// POST cru também serve.
	up2 := jsonDe(t, csA, "create_upload_url", nil)
	resp, corpo = a.get(t, "POST", up2["upload_url"].(string), nil, strings.NewReader("conteúdo"))
	if resp.StatusCode != 200 || !strings.Contains(string(corpo), `"filename":"arquivo"`) {
		t.Fatalf("POST = %d %s", resp.StatusCode, corpo)
	}
	// Corpo vazio: recusado, e o link se gasta.
	up3 := jsonDe(t, csA, "create_upload_url", nil)
	if resp, _ := a.get(t, "PUT", up3["upload_url"].(string), nil, strings.NewReader("")); resp.StatusCode != 400 {
		t.Fatalf("corpo vazio = %d", resp.StatusCode)
	}

	// Mesmo caminho relativo nas duas contas: cada link serve só o da sua conta.
	gravarMidia(t, fa, ba, bruno, "MESMO", "document", "doc.pdf", "application/pdf", []byte("%PDF de A"))
	gravarMidia(t, fb, bb, bruno, "MESMO", "document", "doc.pdf", "application/pdf", []byte("%PDF de B"))
	ra := jsonDe(t, csA, "get_media", map[string]any{"message_id": "MESMO"})
	rb := jsonDe(t, csB, "get_media", map[string]any{"message_id": "MESMO"})
	if ra["path"] != rb["path"] {
		t.Fatalf("caminhos diferentes: %v %v", ra["path"], rb["path"])
	}
	if _, c := a.get(t, "GET", ra["download_url"].(string), nil, nil); string(c) != "%PDF de A" {
		t.Fatalf("link de A serviu %q", c)
	}
	if _, c := a.get(t, "GET", rb["download_url"].(string), nil, nil); string(c) != "%PDF de B" {
		t.Fatalf("link de B serviu %q", c)
	}

	// Token inventado, malformado ou de outro tipo: 404.
	tokA := reToken.FindStringSubmatch(ra["download_url"].(string))[1]
	for _, u := range []string{
		a.srv.URL + "/arquivos/d/" + strings.Repeat("A", 43),
		a.srv.URL + "/arquivos/d/curto",
		a.srv.URL + "/arquivos/u/" + tokA,
	} {
		metodo := "GET"
		if strings.Contains(u, "/u/") {
			metodo = "PUT"
		}
		if resp, _ := a.get(t, metodo, u, nil, strings.NewReader("x")); resp.StatusCode != 404 {
			t.Errorf("%s %s = %d", metodo, u, resp.StatusCode)
		}
	}
	// Só com Remote-Email não adianta: a rota não lê identidade.
	if resp, _ := a.get(t, "GET", a.srv.URL+"/arquivos/d/"+strings.Repeat("B", 43), map[string]string{"Remote-Email": "a@x.com"}, nil); resp.StatusCode != 404 {
		t.Fatalf("Remote-Email abriu um link: %d", resp.StatusCode)
	}

	// Vencidos depois de 30 min: download e upload.
	up4 := jsonDe(t, csA, "create_upload_url", nil)
	a.relogio.avancar(31 * time.Minute)
	if resp, _ := a.get(t, "GET", ra["download_url"].(string), nil, nil); resp.StatusCode != 404 {
		t.Fatalf("download vencido = %d", resp.StatusCode)
	}
	if resp, _ := a.get(t, "PUT", up4["upload_url"].(string), nil, strings.NewReader("x")); resp.StatusCode != 404 {
		t.Fatalf("upload vencido = %d", resp.StatusCode)
	}

	// Nenhum token no log.
	logs := a.logs.String()
	for _, u := range []string{uu, up2["upload_url"].(string), ra["download_url"].(string), rb["download_url"].(string), up4["upload_url"].(string)} {
		if tok := reToken.FindStringSubmatch(u)[1]; strings.Contains(logs, tok) {
			t.Fatalf("token no log:\n%s", logs)
		}
	}
	if !strings.Contains(logs, "arquivos: upload recebido") || !strings.Contains(logs, "arquivos: link recusado") {
		t.Fatalf("log sem os eventos de arquivos:\n%s", logs)
	}
}

func TestUploadsComCotaEGuarda(t *testing.T) {
	a := subirCom(t, func(o *arquivos.Opcoes) { o.CotaUploads = 10_000 })
	a.parear(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	enviar := func(n int) (int, map[string]any) {
		t.Helper()
		up := jsonDe(t, cs, "create_upload_url", nil)
		resp, corpo := a.get(t, "PUT", up["upload_url"].(string), nil, bytes.NewReader(bytes.Repeat([]byte("u"), n)))
		var r map[string]any
		_ = json.Unmarshal(corpo, &r)
		return resp.StatusCode, up
	}
	// O arquivo cifrado ocupa um pouco mais que o conteúdo.
	perto := func(v any, quer float64) bool { return v.(float64) <= quer && v.(float64) > quer-300 }
	if st, up := enviar(6000); st != 200 || up["max_bytes"] != float64(10_000) {
		t.Fatalf("primeiro upload = %d %v", st, up)
	}
	if st, up := enviar(5000); st != http.StatusRequestEntityTooLarge || !perto(up["max_bytes"], 4000) {
		t.Fatalf("acima da cota = %d %v", st, up)
	}
	resto := 4000
	if cifrateste.Ligado() {
		resto = 3850
	}
	if st, _ := enviar(resto); st != 200 {
		t.Fatalf("até a cota = %d", st)
	}
	if e := erroDe(t, cs, "create_upload_url", nil); !strings.Contains(e, "cheia") {
		t.Fatalf("cota cheia: %q", e)
	}
	// Passadas 6 h, os uploads somem e a cota volta.
	a.relogio.avancar(7 * time.Hour)
	if up := jsonDe(t, cs, "create_upload_url", nil); up["max_bytes"] != float64(10_000) {
		t.Fatalf("depois da guarda: %v", up)
	}
}

func TestSendFileCaminhoForaDoStore(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, c := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	gravarMidia(t, f, b, bruno, "D1", "document", "ok.pdf", "application/pdf", pdf)
	jsonDe(t, cs, "get_media", map[string]any{"message_id": "D1"})

	pasta := a.contas.Pasta(c.ID)
	chat := filepath.Join(pasta, "midia", bruno)
	fora := filepath.Join(t.TempDir(), "fora.pdf")
	_ = os.WriteFile(fora, pdf, 0o600)
	_ = os.WriteFile(filepath.Join(chat, "copia.db"), pdf, 0o600)
	_ = os.WriteFile(filepath.Join(pasta, "solto.pdf"), pdf, 0o600)
	_ = os.Mkdir(filepath.Join(pasta, "outra"), 0o700)
	_ = os.WriteFile(filepath.Join(pasta, "outra", "x.pdf"), pdf, 0o600)
	if err := os.Symlink(filepath.Join(pasta, "mensagens.db"), filepath.Join(chat, "atalho.pdf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fora, filepath.Join(chat, "fora.pdf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(chat, filepath.Join(pasta, "midia", "ligada")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		"mensagens.db", sessoes.ArquivoSessao, "solto.pdf", "outra/x.pdf", "../" + filepath.Base(pasta) + "/mensagens.db",
		"/etc/passwd", fora, filepath.Join(pasta, "mensagens.db"), "midia", "midia/" + bruno,
		"midia/" + bruno + "/copia.db", "midia/" + bruno + "/atalho.pdf", "midia/" + bruno + "/fora.pdf",
		"midia/ligada/" + nomeNoDisco("D1", "ok.pdf"), "midia/" + bruno + "/../../mensagens.db", "uploads/../mensagens.db",
		"midia/" + bruno + "/nao-existe.pdf",
	} {
		if _, erro := chamar(t, cs, "send_file", map[string]any{"recipient": bruno, "file_path": p}); !erro {
			t.Errorf("file_path %q aceito", p)
		}
	}
	if len(f.Envios()) != 0 {
		t.Fatalf("enviou %d arquivos de fora do store", len(f.Envios()))
	}
	// O próprio arquivo, pelo caminho absoluto, passa.
	texto(t, cs, "send_file", map[string]any{"recipient": bruno, "file_path": filepath.Join(chat, nomeNoDisco("D1", "ok.pdf"))})
}

// ogg monta um Ogg Opus mínimo com a duração dada.
func ogg(segundos int, comHead bool) []byte {
	pagina := func(seq uint32, granule uint64, dados []byte) []byte {
		var b bytes.Buffer
		b.WriteString("OggS")
		b.WriteByte(0)
		b.WriteByte(0)
		_ = binary.Write(&b, binary.LittleEndian, granule)
		_ = binary.Write(&b, binary.LittleEndian, uint32(7))
		_ = binary.Write(&b, binary.LittleEndian, seq)
		_ = binary.Write(&b, binary.LittleEndian, uint32(0))
		b.WriteByte(1)
		b.WriteByte(byte(len(dados)))
		b.Write(dados)
		return b.Bytes()
	}
	head := []byte("OpusHead\x01\x01")
	head = binary.LittleEndian.AppendUint16(head, 312)
	head = binary.LittleEndian.AppendUint32(head, 24000) // taxa original: não muda a conta
	head = append(head, 0, 0, 0)
	if !comHead {
		head = []byte("vorbis-qualquer-coisa")
	}
	var out []byte
	out = append(out, pagina(0, 0, head)...)
	out = append(out, pagina(1, 0, []byte("OpusTags\x00\x00\x00\x00"))...)
	out = append(out, pagina(2, uint64(segundos*48000+312), bytes.Repeat([]byte{0xAB}, 100))...)
	return out
}

func TestSendFileTiposDeEnvio(t *testing.T) {
	a := subir(t)
	f := a.parear(t, "a@x.com")
	b, _ := a.banco(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	b64 := func(d []byte) string { return base64.StdEncoding.EncodeToString(d) }
	var foto bytes.Buffer
	_ = png.Encode(&foto, image.NewGray(image.Rect(0, 0, 4, 4)))
	mp4 := append([]byte("\x00\x00\x00\x18ftypmp42"), bytes.Repeat([]byte{1}, 50)...)
	grande := append(append([]byte{}, foto.Bytes()...), bytes.Repeat([]byte{0}, arquivos.MaxNaConversa)...)

	casos := []struct {
		nome          string
		args          map[string]any
		tipo, arquivo string
		mime          string
		legenda       string
		resposta      string
	}{
		{"foto", map[string]any{"file_base64": b64(foto.Bytes()), "filename": "foto.png", "caption": "olha"}, sessoes.EnvioImagem, "foto.png", "image/png", "olha", "como foto"},
		{"foto sem nome", map[string]any{"file_base64": b64(foto.Bytes())}, sessoes.EnvioImagem, "arquivo.png", "image/png", "", "como foto"},
		{"foto como documento", map[string]any{"file_base64": b64(foto.Bytes()), "filename": "f.png", "as_document": true}, sessoes.EnvioDocumento, "f.png", "image/png", "", "como documento"},
		{"foto acima de 16 MB", map[string]any{"file_base64": b64(grande), "filename": "g.png"}, sessoes.EnvioDocumento, "g.png", "image/png", "", "como documento"},
		{"vídeo", map[string]any{"file_base64": b64(mp4), "filename": "v.mp4"}, sessoes.EnvioVideo, "v.mp4", "video/mp4", "", "como vídeo"},
		{"voz", map[string]any{"file_base64": b64(ogg(5, true)), "filename": "voz.opus", "caption": "sumida"}, sessoes.EnvioVoz, "voz.opus", "audio/ogg; codecs=opus", "", "nota de voz não leva legenda"},
		{"ogg sem opus", map[string]any{"file_base64": b64(ogg(5, false)), "filename": "a.ogg"}, sessoes.EnvioDocumento, "a.ogg", "audio/ogg", "", "como documento"},
		{"pdf pelo conteúdo", map[string]any{"file_base64": b64(pdf), "caption": "com legenda"}, sessoes.EnvioDocumento, "arquivo.pdf", "application/pdf", "com legenda", "como documento"},
	}
	for _, c := range casos {
		c.args["recipient"] = bruno
		out := texto(t, cs, "send_file", c.args)
		env := ultimoEnvio(t, f)
		if env.Midia.Tipo != c.tipo || env.Midia.Nome != c.arquivo || env.Midia.Mimetype != c.mime || env.Texto != c.legenda || !strings.Contains(out, c.resposta) {
			t.Errorf("%s: envio %+v legenda %q, resposta %q", c.nome, *env.Midia, env.Texto, out)
			continue
		}
		m, err := b.Mensagem(context.Background(), bruno, env.ID)
		if err != nil || !m.ViaAPI || m.Midia == nil || m.Midia.Tipo != c.tipo || m.Texto != c.legenda {
			t.Errorf("%s: gravada %+v (%v)", c.nome, m, err)
		}
	}
	if env := ultimoEnvio(t, f); env.Tipo != "midia" {
		t.Fatal("último envio não é mídia")
	}
	for _, e := range f.Envios() {
		if e.Midia != nil && e.Midia.Tipo == sessoes.EnvioVoz && (e.Midia.Segundos != 5 || len(e.Midia.Onda) != 64) {
			t.Fatalf("nota de voz: %d s, onda de %d", e.Midia.Segundos, len(e.Midia.Onda))
		}
	}
}

func TestSendFileRecusas(t *testing.T) {
	a := subirCom(t, func(o *arquivos.Opcoes) { o.MaxBase64 = 100 })
	f := a.parear(t, "a@x.com")
	cs := a.conectar(t, a.tokenDireto(t, "a@x.com", "cli"), "")
	b64 := base64.StdEncoding.EncodeToString(pdf)
	casos := []struct {
		args  map[string]any
		quero string
	}{
		{map[string]any{"recipient": bruno}, "exatamente um"},
		{map[string]any{"recipient": bruno, "file_base64": b64, "url": "https://x.com/a"}, "exatamente um"},
		{map[string]any{"recipient": bruno, "file_base64": "@@@não"}, "base64 válido"},
		{map[string]any{"recipient": bruno, "file_base64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 200))}, "create_upload_url"},
		{map[string]any{"recipient": "abc", "file_base64": b64}, "recipient inválido"},
	}
	for _, c := range casos {
		if e := erroDe(t, cs, "send_file", c.args); !strings.Contains(e, c.quero) {
			t.Errorf("send_file(%v) = %q, quero %q", c.args, e, c.quero)
		}
	}
	f.FalharEnvios(1)
	if e := erroDe(t, cs, "send_file", map[string]any{"recipient": bruno, "file_base64": b64}); !strings.Contains(e, "não completou") {
		t.Fatalf("falha do WhatsApp: %q", e)
	}
	if len(f.Envios()) != 0 {
		t.Fatalf("%d envios com recusa", len(f.Envios()))
	}
	// Conta sem conexão: nem a URL é baixada.
	csC := a.conectar(t, a.tokenDireto(t, "c@x.com", "cli"), "")
	if e := erroDe(t, csC, "send_file", map[string]any{"recipient": bruno, "url": "http://publico.teste/arquivo"}); !strings.Contains(e, "não está conectada") {
		t.Fatalf("sem conexão: %q", e)
	}
	if a.rede.consultas["publico.teste"] != 0 {
		t.Fatal("baixou a URL sem conexão")
	}
}
