package config

import "testing"

func TestEmailApelidos(t *testing.T) {
	t.Setenv("EMAIL_APELIDOS", " Arthur@Zapizi.com.br = arthur@pessoal.dev ,sem-destino=, =sem-origem, igual@x=igual@x,b@x=c@x")
	got := DoAmbiente().EmailApelidos
	want := map[string]string{"arthur@zapizi.com.br": "arthur@pessoal.dev", "b@x": "c@x"}
	if len(got) != len(want) {
		t.Fatalf("apelidos: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("apelidos: %v", got)
		}
	}
}
