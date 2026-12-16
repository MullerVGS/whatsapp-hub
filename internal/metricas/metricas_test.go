package metricas

import (
	"errors"
	"testing"
)

func TestCodigoErroSoOCodigo(t *testing.T) {
	for msg, quer := range map[string]string{
		"server returned error 463":                                "463",
		"failed to send to 5527900000001@s.whatsapp.net: 429 rate": "429",
		"failed to send to 5527900000001@s.whatsapp.net":           "outro",
		"context deadline exceeded":                                "outro",
	} {
		if got := CodigoErro(errors.New(msg)); got != quer {
			t.Errorf("CodigoErro(%q) = %q, quero %q", msg, got, quer)
		}
	}
}
