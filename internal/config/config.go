// Package config lê a configuração do serviço do ambiente.
package config

import "os"

// Config é o que o serviço precisa para subir.
type Config struct {
	// Endereço HTTP de escuta, ex.: ":8000".
	Addr string
	// Diretório dos dados: hub.db e uma pasta por conta em contas/<id>/.
	DataDir string
}

// DoAmbiente lê ADDR e DATA_DIR, com padrões para rodar no container.
func DoAmbiente() Config {
	return Config{
		Addr:    padrao(os.Getenv("ADDR"), ":8000"),
		DataDir: padrao(os.Getenv("DATA_DIR"), "/data"),
	}
}

func padrao(v, p string) string {
	if v == "" {
		return p
	}
	return v
}
