// Package identidade é o cliente do provedor de login (OIDC) da pessoa. Além
// de dizer quem ela é, o provedor guarda um par de chaves X25519 para cada
// pessoa: a pública sai a pedido do hub (person_key_endpoint, no documento de
// descoberta) e a privada só vem no id_token, depois do login dela. É assim
// que o hub reabre a conta sem guardar nada que abra sozinho.
package identidade

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/cofre"
)

const (
	limiteResposta = 1 << 20
	descobertaVale = time.Hour
	folgaRelogio   = time.Minute
)

var (
	// ErrDesconhecida: o provedor não tem pessoa ativa com esse e-mail.
	ErrDesconhecida = errors.New("identidade: pessoa desconhecida")
	// ErrRecusado: o provedor não aceitou o código, ou o id_token não confere.
	ErrRecusado = errors.New("identidade: login recusado")
)

// Opcoes configuram o provedor.
type Opcoes struct {
	// Emissor é o issuer, sem barra no fim. O cadastro do hub lá precisa
	// receber a chave da pessoa.
	Emissor, ClienteID, Segredo string
	// HTTP é o cliente usado; nil = um com prazo de 10 s, sem seguir redirecionamento.
	HTTP *http.Client
}

// Provedor fala com o provedor de login.
type Provedor struct {
	o Opcoes

	mu          sync.Mutex
	documento   documento
	documentoEm time.Time
	chaves      map[string]*rsa.PublicKey
}

// Pessoa é quem entrou.
type Pessoa struct {
	// ID é estável; o e-mail pode mudar.
	ID, Email string
	// Publica e Privada são as chaves da pessoa. A privada serve para abrir o
	// selo da conta e não é guardada nem vai para log.
	Publica, Privada []byte
}

type documento struct {
	Issuer        string `json:"issuer"`
	Autorizacao   string `json:"authorization_endpoint"`
	Token         string `json:"token_endpoint"`
	JWKS          string `json:"jwks_uri"`
	ChaveDaPessoa string `json:"person_key_endpoint"`
}

// Novo confere a configuração; não fala com o provedor.
func Novo(o Opcoes) (*Provedor, error) {
	o.Emissor = strings.TrimRight(strings.TrimSpace(o.Emissor), "/")
	if !enderecoSeguro(o.Emissor) {
		return nil, errors.New("identidade: o emissor precisa ser um endereço https")
	}
	if o.ClienteID == "" || o.Segredo == "" {
		return nil, errors.New("identidade: faltam o cliente e o segredo")
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Provedor{o: o}, nil
}

// enderecoSeguro aceita https e, para teste local, http em loopback.
func enderecoSeguro(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && err == nil && ip.IsLoopback()
}

// URLAutorizar é para onde o navegador da pessoa vai.
func (p *Provedor) URLAutorizar(ctx context.Context, retorno, state, nonce, desafio string) (string, error) {
	d, err := p.descobrir(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(d.Autorizacao)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range map[string]string{
		"response_type": "code", "client_id": p.o.ClienteID, "redirect_uri": retorno, "scope": "openid email",
		"state": state, "nonce": nonce, "code_challenge": desafio, "code_challenge_method": "S256",
	} {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Entrar troca o código da volta pela pessoa, com a chave dela.
func (p *Provedor) Entrar(ctx context.Context, codigo, retorno, verificador, nonce string) (Pessoa, error) {
	d, err := p.descobrir(ctx)
	if err != nil {
		return Pessoa{}, err
	}
	var r struct {
		IDToken string `json:"id_token"`
	}
	st, err := p.enviar(ctx, d.Token, "application/x-www-form-urlencoded", []byte(url.Values{
		"grant_type": {"authorization_code"}, "code": {codigo}, "redirect_uri": {retorno}, "code_verifier": {verificador},
	}.Encode()), &r)
	if err != nil {
		return Pessoa{}, err
	}
	if st == http.StatusBadRequest {
		return Pessoa{}, ErrRecusado
	}
	if st != http.StatusOK {
		return Pessoa{}, fmt.Errorf("identidade: troca do código: status %d", st)
	}
	return p.conferir(ctx, d, r.IDToken, nonce)
}

// ChavePublica devolve o ID e a chave pública da pessoa com esse e-mail, sem
// ela precisar entrar.
func (p *Provedor) ChavePublica(ctx context.Context, email string) (string, []byte, error) {
	d, err := p.descobrir(ctx)
	if err != nil {
		return "", nil, err
	}
	if d.ChaveDaPessoa == "" {
		return "", nil, errors.New("identidade: o provedor não oferece a chave da pessoa")
	}
	corpo, err := json.Marshal(map[string]string{"email": email})
	if err != nil {
		return "", nil, err
	}
	var r struct {
		Sub     string `json:"sub"`
		Publica string `json:"public_key"`
	}
	st, err := p.enviar(ctx, d.ChaveDaPessoa, "application/json", corpo, &r)
	if err != nil {
		return "", nil, err
	}
	if st == http.StatusNotFound {
		return "", nil, ErrDesconhecida
	}
	k, erroChave := base64.RawURLEncoding.DecodeString(r.Publica)
	if st != http.StatusOK || r.Sub == "" || erroChave != nil || len(k) != cofre.Tamanho {
		return "", nil, fmt.Errorf("identidade: chave da pessoa: resposta inválida (status %d)", st)
	}
	return r.Sub, k, nil
}

func (p *Provedor) enviar(ctx context.Context, endereco, tipo string, corpo []byte, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endereco, bytes.NewReader(corpo))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", tipo)
	req.SetBasicAuth(url.QueryEscape(p.o.ClienteID), url.QueryEscape(p.o.Segredo))
	return p.fazer(req, v)
}

func (p *Provedor) ler(ctx context.Context, endereco string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endereco, nil)
	if err != nil {
		return err
	}
	st, err := p.fazer(req, v)
	if err == nil && st != http.StatusOK {
		err = fmt.Errorf("identidade: %s: status %d", req.URL.Path, st)
	}
	return err
}

// fazer decodifica o JSON só no 200: o corpo de um erro não interessa.
func (p *Provedor) fazer(req *http.Request, v any) (int, error) {
	req.Header.Set("Accept", "application/json")
	resp, err := p.o.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("identidade: provedor inacessível: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, limiteResposta)).Decode(v); err != nil {
		return resp.StatusCode, fmt.Errorf("identidade: %s: resposta inválida", req.URL.Path)
	}
	return resp.StatusCode, nil
}

func (p *Provedor) descobrir(ctx context.Context) (documento, error) {
	p.mu.Lock()
	d, em := p.documento, p.documentoEm
	p.mu.Unlock()
	if d.Issuer != "" && time.Since(em) < descobertaVale {
		return d, nil
	}
	var novo documento
	if err := p.ler(ctx, p.o.Emissor+"/.well-known/openid-configuration", &novo); err != nil {
		return documento{}, err
	}
	if novo.Issuer != p.o.Emissor {
		return documento{}, errors.New("identidade: o documento de descoberta é de outro emissor")
	}
	for _, e := range []string{novo.Autorizacao, novo.Token, novo.JWKS} {
		if !enderecoSeguro(e) {
			return documento{}, errors.New("identidade: o documento de descoberta tem endereço inválido")
		}
	}
	if novo.ChaveDaPessoa != "" && !enderecoSeguro(novo.ChaveDaPessoa) {
		return documento{}, errors.New("identidade: o documento de descoberta tem endereço inválido")
	}
	p.mu.Lock()
	p.documento, p.documentoEm = novo, time.Now()
	p.mu.Unlock()
	return novo, nil
}

// chave devolve a chave de assinatura pelo kid; um kid novo recarrega a lista.
func (p *Provedor) chave(ctx context.Context, d documento, kid string) (*rsa.PublicKey, error) {
	p.mu.Lock()
	k := p.chaves[kid]
	p.mu.Unlock()
	if k != nil {
		return k, nil
	}
	var lista struct {
		Keys []struct{ Kty, Kid, Alg, N, E string }
	}
	if err := p.ler(ctx, d.JWKS, &lista); err != nil {
		return nil, err
	}
	chaves := map[string]*rsa.PublicKey{}
	for _, j := range lista.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(j.N)
		e, err2 := base64.RawURLEncoding.DecodeString(j.E)
		if j.Kty != "RSA" || (j.Alg != "" && j.Alg != "RS256") || err1 != nil || err2 != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		chaves[j.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	p.mu.Lock()
	p.chaves = chaves
	p.mu.Unlock()
	if chaves[kid] == nil {
		return nil, ErrRecusado
	}
	return chaves[kid], nil
}

type audiencia []string

func (a *audiencia) UnmarshalJSON(b []byte) error {
	var um string
	if json.Unmarshal(b, &um) == nil {
		*a = audiencia{um}
		return nil
	}
	var varios []string
	err := json.Unmarshal(b, &varios)
	*a = varios
	return err
}

// conferir valida o id_token (RS256, emissor, destinatário, validade e nonce)
// e tira dele a pessoa.
func (p *Provedor) conferir(ctx context.Context, d documento, token, nonce string) (Pessoa, error) {
	partes := strings.Split(token, ".")
	if len(partes) != 3 {
		return Pessoa{}, ErrRecusado
	}
	var cru [3][]byte
	for i, s := range partes {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			return Pessoa{}, ErrRecusado
		}
		cru[i] = b
	}
	var cab struct{ Alg, Kid string }
	if json.Unmarshal(cru[0], &cab) != nil || cab.Alg != "RS256" {
		return Pessoa{}, ErrRecusado
	}
	k, err := p.chave(ctx, d, cab.Kid)
	if err != nil {
		return Pessoa{}, err
	}
	h := sha256.Sum256([]byte(partes[0] + "." + partes[1]))
	if rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], cru[2]) != nil {
		return Pessoa{}, ErrRecusado
	}
	var c struct {
		Iss     string    `json:"iss"`
		Aud     audiencia `json:"aud"`
		Exp     int64     `json:"exp"`
		Nonce   string    `json:"nonce"`
		Sub     string    `json:"sub"`
		Email   string    `json:"email"`
		Privada string    `json:"person_key"`
	}
	if json.Unmarshal(cru[1], &c) != nil || c.Iss != d.Issuer || len(c.Aud) != 1 || c.Aud[0] != p.o.ClienteID ||
		time.Now().Add(-folgaRelogio).Unix() >= c.Exp || nonce == "" || c.Nonce != nonce || c.Sub == "" || c.Email == "" {
		return Pessoa{}, ErrRecusado
	}
	privada, err := base64.RawURLEncoding.DecodeString(c.Privada)
	if err != nil || len(privada) != cofre.Tamanho {
		return Pessoa{}, errors.New("identidade: o provedor não mandou a chave da pessoa")
	}
	publica, err := cofre.Publica(privada)
	if err != nil {
		return Pessoa{}, err
	}
	return Pessoa{ID: c.Sub, Email: strings.ToLower(strings.TrimSpace(c.Email)), Publica: publica, Privada: privada}, nil
}
