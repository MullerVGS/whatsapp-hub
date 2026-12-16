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
	// Callbacks OAuth aceitos (OAUTH_ALLOWED_REDIRECT_URIS); vazio = os do fork.
	Callbacks []string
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
}

// DoAmbiente lê o ambiente, com padrões para rodar no container.
func DoAmbiente() Config {
	return Config{
		Addr:    padrao(os.Getenv("ADDR"), ":8000"),
		DataDir: padrao(os.Getenv("DATA_DIR"), "/data"),

		URLPublica:     strings.TrimSpace(os.Getenv("PUBLIC_URL")),
		Apelidos:       lista(os.Getenv("PUBLIC_URL_APELIDOS")),
		Callbacks:      lista(os.Getenv("OAUTH_ALLOWED_REDIRECT_URIS")),
		DuracaoAcesso:  segundos(os.Getenv("OAUTH_ACCESS_TTL")),
		DuracaoRefresh: segundos(os.Getenv("OAUTH_REFRESH_TTL")),

		BackupDir:      padrao(os.Getenv("BACKUP_DIR"), "/backups"),
		BackupHorario:  padrao(strings.TrimSpace(os.Getenv("BACKUP_HORARIO")), "03:30"),
		BackupFuso:     padrao(strings.TrimSpace(os.Getenv("BACKUP_FUSO")), "America/Sao_Paulo"),
		BackupRetencao: inteiro(os.Getenv("BACKUP_RETENCAO_DIAS")),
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
