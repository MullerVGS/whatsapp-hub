// Package forkteste monta, para testes, os arquivos de uma instância do fork
// (whatsapp.db do whatsmeow, messages.db e oauth.json) com o schema dele e um
// cenário fixo: chat individual com mídia e envio da API, o mesmo contato pelo
// LID, um LID sem mapa arquivado, grupo com remetentes de vários tipos,
// status e linhas que a importação precisa ignorar.
package forkteste

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/MullerVGS/whatsapp-hub/internal/oauth"

	_ "modernc.org/sqlite"
)

// Identificadores do cenário.
const (
	Proprio      = "5527999990000"
	ProprioLID   = "99999999999999"
	Ana          = "5527900000001"
	AnaLID       = "111111111111111"
	BiaLID       = "222222222222222" // LID sem mapa: o chat fica @lid
	CaioLID      = "333333333333333" // só nos contatos do whatsmeow, como @lid
	DaviLID      = "444444444444444" // em lugar nenhum: LID pelo tamanho
	Eva          = "5511988887777"   // em lugar nenhum: telefone pelo tamanho
	Grupo        = "120363000000000001@g.us"
	TokenAntigo  = "token-antigo-do-fork"
	ClienteFork  = "0b6f1c1e-7a52-4d0e-9c0b-1f7e5a3d2c10"
	URLImagem    = "https://mmg.whatsapp.net/v/t62.7118-24/123_456_n.enc?ccb=11-4&oh=01_Q5Aa&oe=6789ABCD&_nc_sid=5e03e0&mms3=true"
	CaminhoImg   = "/v/t62.7118-24/123_456_n.enc?ccb=11-4&oh=01_Q5Aa&oe=6789ABCD&_nc_sid=5e03e0&mms3=true"
	URLDocumento = "https://mmg.whatsapp.net/v/t62.7119-24/789_n.enc?ccb=11-4&oh=01_Zz&oe=1234&_nc_sid=5e03e0"
)

// Dispositivo é o JID do aparelho do cenário.
var Dispositivo = types.JID{User: Proprio, Device: 12, Server: types.DefaultUserServer}

// Instancia são os arquivos de uma instância do fork numa pasta.
type Instancia struct {
	Dir, WhatsappDB, MessagesDB, OAuthJSON string
}

// brt é o fuso do container do fork.
var brt = time.FixedZone("-03", -3*3600)

// Hora devolve um instante do cenário em -03:00.
func Hora(mes, dia, h, m int) time.Time {
	return time.Date(2026, time.Month(mes), dia, h, m, 0, 0, brt)
}

// texto é como o go-sqlite3 do fork grava time.Time.
func texto(t time.Time) string { return t.Format("2006-01-02 15:04:05.999999999-07:00") }

// Nova monta a instância numa pasta temporária.
func Nova(t testing.TB) *Instancia {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := &Instancia{
		Dir:        dir,
		WhatsappDB: filepath.Join(dir, "whatsapp.db"),
		MessagesDB: filepath.Join(dir, "messages.db"),
		OAuthJSON:  filepath.Join(dir, "oauth.json"),
	}
	if err := Sessao(in.WhatsappDB, Dispositivo); err != nil {
		t.Fatal(err)
	}
	if err := mensagens(in.MessagesDB); err != nil {
		t.Fatal(err)
	}
	if err := oauthJSON(in.OAuthJSON); err != nil {
		t.Fatal(err)
	}
	return in
}

// Sessao grava um store do whatsmeow com o dispositivo dado, o mapa LID da
// Ana e o contato do Caio pelo LID.
func Sessao(arquivo string, jid types.JID) error {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+arquivo+"?_pragma=foreign_keys(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	c := sqlstore.NewWithDB(db, "sqlite3", waLog.Noop)
	if err := c.Upgrade(ctx); err != nil {
		return err
	}
	dev := c.NewDevice()
	dev.ID = &jid
	dev.LID = types.NewJID(ProprioLID, types.HiddenUserServer)
	dev.PushName = "Dono"
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte("detalhes"),
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := c.PutDevice(ctx, dev); err != nil {
		return err
	}
	if err := c.LIDMap.PutLIDMapping(ctx, types.NewJID(AnaLID, types.HiddenUserServer), types.NewJID(Ana, types.DefaultUserServer)); err != nil {
		return err
	}
	if _, _, err := dev.Contacts.PutPushName(ctx, types.NewJID(CaioLID, types.HiddenUserServer), "Caio"); err != nil {
		return err
	}
	return dev.Contacts.PutContactName(ctx, types.NewJID(Ana, types.DefaultUserServer), "Ana", "Ana Lima")
}

// schema é o do bridge do fork, com as colunas que ele acrescenta ao subir.
const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid TEXT PRIMARY KEY,
	name TEXT,
	last_message_time TIMESTAMP
);
CREATE TABLE IF NOT EXISTS messages (
	id TEXT,
	chat_jid TEXT,
	sender TEXT,
	content TEXT,
	timestamp TIMESTAMP,
	is_from_me BOOLEAN,
	media_type TEXT,
	filename TEXT,
	url TEXT,
	media_key BLOB,
	file_sha256 BLOB,
	file_enc_sha256 BLOB,
	file_length INTEGER,
	PRIMARY KEY (id, chat_jid),
	FOREIGN KEY (chat_jid) REFERENCES chats(jid)
);
CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp);
CREATE INDEX IF NOT EXISTS idx_messages_ts ON messages(timestamp);
CREATE INDEX IF NOT EXISTS idx_messages_sender ON messages(sender);
ALTER TABLE messages ADD COLUMN sender_name TEXT;
ALTER TABLE chats ADD COLUMN archived BOOLEAN;
ALTER TABLE messages ADD COLUMN via_api BOOLEAN;
`

// Msg é uma linha do messages.db do fork.
type Msg struct {
	ID, Chat, Sender, SenderName, Content string
	// Timestamp é o texto gravado; vazio usa Em.
	Timestamp     string
	Em            time.Time
	DeMim, ViaAPI bool
	Tipo, Arquivo string
	URL           string
	MediaKey      []byte
	SHA, EncSHA   []byte
	Tamanho       int64
}

// Chats do cenário.
var Chats = []struct {
	JID, Nome string
	Ultima    time.Time
	Arquivada any
}{
	{Ana + "@s.whatsapp.net", "Ana", Hora(12, 15, 18, 30), false},
	{AnaLID + "@lid", AnaLID, Hora(12, 14, 9, 0), nil},
	{BiaLID + "@lid", "Bia", Hora(12, 10, 12, 0), true},
	{Grupo, "Família", Hora(12, 16, 8, 10), false},
	{"status@broadcast", "status", Hora(12, 16, 7, 0), nil},
}

// Mensagens do cenário.
var Mensagens = []Msg{
	{ID: "A1", Chat: Ana + "@s.whatsapp.net", Sender: Ana, SenderName: "Ana", Content: "Oi, tudo bem? Café amanhã?", Em: Hora(12, 15, 18, 0)},
	{ID: "A2", Chat: Ana + "@s.whatsapp.net", Sender: Proprio, Content: "Tudo! Bora", Em: Hora(12, 15, 18, 5), DeMim: true, ViaAPI: true},
	{ID: "A3", Chat: Ana + "@s.whatsapp.net", Sender: Ana, Content: "olha a foto", Em: Hora(12, 15, 18, 30),
		Tipo: "image", Arquivo: "image_20261216_101010.jpg", URL: URLImagem,
		MediaKey: []byte("chave-da-midia-32-bytes-xxxxxxxx"), SHA: []byte("sha"), EncSHA: []byte("enc"), Tamanho: 12345},
	// A mesma conversa gravada pelo LID antes de o mapa existir, com A1 repetida.
	{ID: "A0", Chat: AnaLID + "@lid", Sender: AnaLID, Content: "mensagem pelo LID", Em: Hora(12, 14, 9, 0)},
	{ID: "A1", Chat: AnaLID + "@lid", Sender: AnaLID, Content: "Oi, tudo bem? Café amanhã?", Em: Hora(12, 15, 18, 0)},
	{ID: "B1", Chat: BiaLID + "@lid", Sender: BiaLID, SenderName: "Bia", Content: "conversa arquivada", Em: Hora(12, 10, 12, 0)},
	{ID: "G1", Chat: Grupo, Sender: Ana, SenderName: "Ana", Content: "Bom dia, família", Em: Hora(12, 16, 8, 0)},
	{ID: "G2", Chat: Grupo, Sender: AnaLID, Content: "pelo LID no grupo", Em: Hora(12, 16, 8, 1)},
	{ID: "G3", Chat: Grupo, Sender: CaioLID, SenderName: "Caio", Content: "sou o Caio", Em: Hora(12, 16, 8, 2)},
	{ID: "G4", Chat: Grupo, Sender: DaviLID, SenderName: "Davi", Content: "sou o Davi", Em: Hora(12, 16, 8, 3)},
	{ID: "G5", Chat: Grupo, Sender: Eva, SenderName: "Eva", Content: "segue o orçamento", Em: Hora(12, 16, 8, 4),
		Timestamp: "2026-12-16 08:04:00.123456789-03:00",
		Tipo:      "document", Arquivo: "Orçamento 2027.pdf", URL: URLDocumento, MediaKey: []byte("k"), SHA: []byte("s"), EncSHA: []byte("e"), Tamanho: 999},
	{ID: "G6", Chat: Grupo, Sender: Proprio, Content: "eu no grupo", Em: Hora(12, 16, 8, 10), DeMim: true},
	{ID: "S1", Chat: "status@broadcast", Sender: Ana, Content: "status da Ana", Em: Hora(12, 16, 7, 0)},
	// Linhas que a importação ignora: data zero do Go e sem conteúdo nem mídia.
	{ID: "X1", Chat: Grupo, Sender: Ana, Content: "sem data", Timestamp: "0001-01-01 00:00:00+00:00"},
	{ID: "X2", Chat: Grupo, Sender: Ana, Em: Hora(12, 16, 8, 5)},
}

// Gravar acrescenta mensagens a um messages.db do fork.
func Gravar(arquivo string, msgs ...Msg) error {
	db, err := sql.Open("sqlite", "file:"+arquivo+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		return err
	}
	defer db.Close()
	for _, m := range msgs {
		ts := m.Timestamp
		if ts == "" {
			ts = texto(m.Em)
		}
		var nome, tipo, arq, url any
		if m.SenderName != "" {
			nome = m.SenderName
		}
		if m.Tipo != "" {
			tipo, arq, url = m.Tipo, m.Arquivo, m.URL
		}
		var via any
		if m.ViaAPI {
			via = true
		}
		var content any
		if m.Content != "" {
			content = m.Content
		}
		if _, err := db.Exec(`INSERT OR REPLACE INTO messages
			(id, chat_jid, sender, sender_name, content, timestamp, is_from_me, media_type, filename, url,
			 media_key, file_sha256, file_enc_sha256, file_length, via_api)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, m.Chat, m.Sender, nome, content, ts, m.DeMim, tipo, arq, url,
			m.MediaKey, m.SHA, m.EncSHA, m.Tamanho, via); err != nil {
			return err
		}
	}
	return nil
}

func mensagens(arquivo string) error {
	db, err := sql.Open("sqlite", "file:"+arquivo+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	for _, c := range Chats {
		if _, err := db.Exec(`INSERT INTO chats (jid, name, last_message_time, archived) VALUES (?, ?, ?, ?)`,
			c.JID, c.Nome, texto(c.Ultima), c.Arquivada); err != nil {
			return err
		}
	}
	db.Close()
	return Gravar(arquivo, Mensagens...)
}

// oauthJSON grava um oauth.json no formato do oauth.py do fork, com um cliente
// e um token de acesso válido (TokenAntigo).
func oauthJSON(arquivo string) error {
	exp := float64(4102444800)
	dados := map[string]any{
		"clients": map[string]any{
			ClienteFork: map[string]any{
				"redirect_uris":              []string{"https://claude.ai/api/mcp/auth_callback"},
				"token_endpoint_auth_method": "none",
				"grant_types":                []string{"authorization_code", "refresh_token"},
				"response_types":             []string{"code"},
				"scope":                      "mcp",
				"client_name":                "Claude",
				"client_id":                  ClienteFork,
				"client_id_issued_at":        1765000000,
				"client_secret":              nil,
			},
		},
		"access": map[string]any{
			oauth.Hash(TokenAntigo): map[string]any{
				"client_id": ClienteFork, "scopes": []string{"mcp"},
				"resource": "https://hub.exemplo.dev/mcp", "subject": "dono@exemplo.com", "expires_at": exp,
			},
		},
		"refresh": map[string]any{},
	}
	b, err := json.MarshalIndent(dados, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(arquivo, b, 0o600)
}
