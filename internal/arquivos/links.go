package arquivos

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type tipoLink byte

const (
	linkDownload tipoLink = 'd'
	linkUpload   tipoLink = 'u'
)

type link struct {
	tipo   tipoLink
	conta  string
	rel    string // download: arquivo no store da conta
	nome   string
	expira time.Time
	emUso  bool
	usado  bool
}

var reToken = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

var errLinksDemais = errors.New("links ativos demais; tente de novo em alguns minutos")

// marca identifica um token no log sem revelá-lo.
func marca(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:4])
}

func (s *Servico) novoLink(l *link) (string, error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limparLinks()
	if len(s.links) >= maxLinks {
		return "", errLinksDemais
	}
	s.links[token] = l
	return token, nil
}

// limparLinks tira os vencidos e os de upload já usados; chame com s.mu.
func (s *Servico) limparLinks() {
	agora := s.o.Agora()
	for t, l := range s.links {
		if agora.After(l.expira) || (l.usado && !l.emUso) {
			delete(s.links, t)
		}
	}
}

// EsquecerConta invalida os links de download e upload da conta (ao apagá-la).
func (s *Servico) EsquecerConta(conta string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, l := range s.links {
		if l.conta == conta {
			delete(s.links, t)
		}
	}
}

// pegar devolve o link válido do tipo; chame com s.mu.
func (s *Servico) pegar(token string, tipo tipoLink) *link {
	if !reToken.MatchString(token) {
		return nil
	}
	l := s.links[token]
	if l == nil || l.tipo != tipo || l.usado || s.o.Agora().After(l.expira) {
		return nil
	}
	return l
}

func horario(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// LinkDownload cria um link temporário para um arquivo do store da conta.
func (s *Servico) LinkDownload(base, conta, rel, nome string) (url, expira string, err error) {
	if _, _, _, err := s.NoStore(conta, rel); err != nil {
		return "", "", err
	}
	nome = NomeSeguro(nome)
	if nome == "" {
		nome = "arquivo"
	}
	exp := s.o.Agora().Add(s.o.DuracaoLink)
	token, err := s.novoLink(&link{tipo: linkDownload, conta: conta, rel: rel, nome: nome, expira: exp})
	if err != nil {
		return "", "", err
	}
	return strings.TrimRight(base, "/") + "/arquivos/d/" + token, horario(exp), nil
}

// Upload é um link de upload criado.
type Upload struct {
	URL      string
	Expira   string
	MaxBytes int64
	// Guarda é por quanto tempo o arquivo recebido fica guardado.
	Guarda time.Duration
}

// LinkUpload cria um link de upload de uso único para a conta.
func (s *Servico) LinkUpload(base, conta, nome string) (Upload, error) {
	s.limparUploads(conta)
	livre := s.o.CotaUploads - s.usoDeUploads(conta)
	if livre <= 0 {
		return Upload{}, errors.New("a área de uploads da conta está cheia; espere os uploads antigos expirarem")
	}
	nome = NomeSeguro(nome)
	if nome == "" {
		nome = "arquivo"
	}
	exp := s.o.Agora().Add(s.o.DuracaoLink)
	token, err := s.novoLink(&link{tipo: linkUpload, conta: conta, nome: nome, expira: exp})
	if err != nil {
		return Upload{}, err
	}
	return Upload{
		URL: strings.TrimRight(base, "/") + "/arquivos/u/" + token, Expira: horario(exp),
		MaxBytes: min(s.o.MaxArquivo, livre), Guarda: s.o.GuardaUpload,
	}, nil
}

// Registrar põe /arquivos/d/<token> e /arquivos/u/<token> no mux. Estas rotas
// têm bypass do SSO na borda: a credencial é o token, nunca Remote-Email.
func (s *Servico) Registrar(mux *http.ServeMux) {
	mux.HandleFunc("GET /arquivos/d/{token}", s.servirDownload) // GET cobre HEAD
	mux.HandleFunc("PUT /arquivos/u/{token}", s.receberUpload)
	mux.HandleFunc("POST /arquivos/u/{token}", s.receberUpload)
}

func cabecalhosSeguros(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
}

func responderJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func naoEncontrado(w http.ResponseWriter) {
	responderJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "Link não encontrado ou expirado"})
}

func (s *Servico) servirDownload(w http.ResponseWriter, r *http.Request) {
	cabecalhosSeguros(w)
	token := r.PathValue("token")
	s.mu.Lock()
	l := s.pegar(token, linkDownload)
	var conta, rel, nome string
	if l != nil {
		conta, rel, nome = l.conta, l.rel, l.nome
	}
	s.mu.Unlock()
	if l == nil {
		s.log.Info("arquivos: link recusado", "tipo", "d", "link", marca(token))
		naoEncontrado(w)
		return
	}
	abs, _, _, err := s.NoStore(conta, rel)
	if err != nil {
		s.log.Info("arquivos: arquivo do link sumiu", "conta", conta, "link", marca(token))
		naoEncontrado(w)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		naoEncontrado(w)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		naoEncontrado(w)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": nome}))
	s.log.Info("arquivos: download", "conta", conta, "link", marca(token), "metodo", r.Method,
		"range", r.Header.Get("Range") != "", "bytes", info.Size())
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func (s *Servico) receberUpload(w http.ResponseWriter, r *http.Request) {
	cabecalhosSeguros(w)
	token := r.PathValue("token")
	s.mu.Lock()
	l := s.pegar(token, linkUpload)
	if l != nil && l.emUso {
		l = nil
	}
	if l != nil {
		l.emUso = true
	}
	s.mu.Unlock()
	if l == nil {
		s.log.Info("arquivos: link recusado", "tipo", "u", "link", marca(token))
		naoEncontrado(w)
		return
	}
	defer func() {
		// Uso único, mesmo se falhou: peça outro link.
		s.mu.Lock()
		l.emUso, l.usado = false, true
		s.mu.Unlock()
	}()

	limite := min(s.o.MaxArquivo, s.o.CotaUploads-s.usoDeUploads(l.conta))
	if limite <= 0 || r.ContentLength > limite {
		responderJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"success": false, "message": fmt.Sprintf("arquivo maior que %s", limiteTexto(max(limite, 0)))})
		return
	}
	pasta, err := s.novaPastaDeUpload(l.conta)
	if err != nil {
		s.log.Error("arquivos: pasta de upload", "conta", l.conta, "erro", err)
		responderJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "erro interno"})
		return
	}
	destino := filepath.Join(pasta, l.nome)
	f, err := os.OpenFile(destino, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		apagar(destino)
		responderJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "erro interno"})
		return
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r.Body, limite+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	falhar := func(status int, msg string) {
		apagar(destino)
		responderJSON(w, status, map[string]any{"success": false, "message": msg})
	}
	switch {
	case err != nil:
		falhar(http.StatusBadRequest, "upload interrompido")
		return
	case n > limite:
		falhar(http.StatusRequestEntityTooLarge, fmt.Sprintf("arquivo maior que %s", limiteTexto(limite)))
		return
	case n == 0:
		falhar(http.StatusBadRequest, "corpo vazio; mande o arquivo como corpo cru do pedido")
		return
	}
	rel := filepath.ToSlash(filepath.Join(PastaUploads, filepath.Base(pasta), l.nome))
	s.log.Info("arquivos: upload recebido", "conta", l.conta, "link", marca(token), "bytes", n)
	responderJSON(w, http.StatusOK, map[string]any{
		"success": true, "file_path": rel, "filename": l.nome, "size_bytes": n,
		"sha256": hex.EncodeToString(h.Sum(nil)),
		"next":   "send_file(recipient, file_path=<file_path>, caption=...)",
	})
}
