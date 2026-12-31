// Package config lê a configuração do serviço do ambiente.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config é o que o serviço precisa para subir.
type Config struct {
	// Endereço HTTP de escuta, ex.: ":8000".
	Addr string
	// Diretório dos dados: hub.db e uma pasta por conta em contas/<id>/.
	DataDir string
	// Endereço público principal (PUBLIC_URL); vazio desliga o OAuth.
	URLPublica string
	// Outros endereços do mesmo serviço (PUBLIC_URL_APELIDOS, separados por vírgula).
	Apelidos []string
	// EmailApelidos leva o e-mail que um SSO entrega à conta de outro e-mail
	// (EMAIL_APELIDOS="origem=destino,..."): a mesma pessoa por duas bordas.
	EmailApelidos map[string]string
	// Callbacks OAuth aceitos (OAUTH_ALLOWED_REDIRECT_URIS); vazio = os do fork.
	Callbacks []string
	// Provedor de login das pessoas (OIDC_ISSUER, OIDC_CLIENT_ID e
	// OIDC_CLIENT_SECRET), que guarda a chave de cada uma. Os três vazios =
	// contas sem chave.
	OIDCEmissor, OIDCCliente, OIDCSegredo string
	// CifrarContasNovas faz a conta que parear a partir de agora já nascer
	// cifrada (CIFRAR_CONTAS_NOVAS=sim).
	CifrarContasNovas bool
	// Validade dos tokens (OAUTH_ACCESS_TTL e OAUTH_REFRESH_TTL, em segundos); zero = padrão.
	DuracaoAcesso  time.Duration
	DuracaoRefresh time.Duration

	// Backup noturno: pasta de destino (BACKUP_DIR), horário HH:MM ou
	// "desligado" (BACKUP_HORARIO), fuso do horário e das datas (BACKUP_FUSO) e
	// dias guardados (BACKUP_RETENCAO_DIAS; zero = padrão).
	BackupDir      string
	BackupHorario  string
	BackupFuso     string
	BackupRetencao int
	// Pacotes cifrados para sair do servidor: pasta (BACKUP_PACOTES_DIR; vazia =
	// não monta) e se só eles ficam (BACKUP_SO_PACOTES=sim).
	BackupPacotes   string
	BackupSoPacotes bool

	// TranscritorSocket é o socket Unix do transcritor (TRANSCRITOR_SOCKET);
	// vazio desliga a transcrição. TranscricaoTemp guarda os áudios em
	// trânsito (TRANSCRICAO_TEMP; vazio = uma pasta em /tmp).
	TranscritorSocket string
	TranscricaoTemp   string
}

// DoAmbiente lê o ambiente, com padrões para rodar no container.
func DoAmbiente() Config {
	return Config{
		Addr:    padrao(os.Getenv("ADDR"), ":8000"),
		DataDir: padrao(os.Getenv("DATA_DIR"), "/data"),

		URLPublica:        strings.TrimSpace(os.Getenv("PUBLIC_URL")),
		Apelidos:          lista(os.Getenv("PUBLIC_URL_APELIDOS")),
		EmailApelidos:     pares(os.Getenv("EMAIL_APELIDOS")),
		Callbacks:         lista(os.Getenv("OAUTH_ALLOWED_REDIRECT_URIS")),
		OIDCEmissor:       strings.TrimSpace(os.Getenv("OIDC_ISSUER")),
		OIDCCliente:       strings.TrimSpace(os.Getenv("OIDC_CLIENT_ID")),
		OIDCSegredo:       strings.TrimSpace(os.Getenv("OIDC_CLIENT_SECRET")),
		CifrarContasNovas: strings.EqualFold(strings.TrimSpace(os.Getenv("CIFRAR_CONTAS_NOVAS")), "sim"),
		DuracaoAcesso:     segundos(os.Getenv("OAUTH_ACCESS_TTL")),
		DuracaoRefresh:    segundos(os.Getenv("OAUTH_REFRESH_TTL")),

		BackupDir:      padrao(os.Getenv("BACKUP_DIR"), "/backups"),
		BackupHorario:  padrao(strings.TrimSpace(os.Getenv("BACKUP_HORARIO")), "03:30"),
		BackupFuso:     padrao(strings.TrimSpace(os.Getenv("BACKUP_FUSO")), "America/Sao_Paulo"),
		BackupRetencao: inteiro(os.Getenv("BACKUP_RETENCAO_DIAS")),

		BackupPacotes:   strings.TrimSpace(os.Getenv("BACKUP_PACOTES_DIR")),
		BackupSoPacotes: strings.EqualFold(strings.TrimSpace(os.Getenv("BACKUP_SO_PACOTES")), "sim"),

		TranscritorSocket: strings.TrimSpace(os.Getenv("TRANSCRITOR_SOCKET")),
		TranscricaoTemp:   strings.TrimSpace(os.Getenv("TRANSCRICAO_TEMP")),
	}
}

func lista(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// pares lê "a=b,c=d" em minúsculas; par sem os dois lados fica de fora.
func pares(v string) map[string]string {
	out := map[string]string{}
	for _, par := range lista(v) {
		de, para, ok := strings.Cut(par, "=")
		de, para = strings.ToLower(strings.TrimSpace(de)), strings.ToLower(strings.TrimSpace(para))
		if ok && de != "" && para != "" && de != para {
			out[de] = para
		}
	}
	return out
}

func segundos(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

func inteiro(v string) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func padrao(v, p string) string {
	if v == "" {
		return p
	}
	return v
}
