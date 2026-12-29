package mensagens

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Banco criado antes da transcrição: abre, guarda o que tinha e passa a achar
// o texto dos áudios.
func TestBancoAntigoGanhaTranscricao(t *testing.T) {
	ctx, pasta := context.Background(), t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(pasta, Arquivo))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(schema, "voice") {
		t.Fatal("o schema de base mudou: este teste não parte mais de um banco antigo")
	}
	if _, err := db.Exec(schema + `
		INSERT INTO chats (jid, name) VALUES ('c@g.us', 'Grupo');
		INSERT INTO messages (id, chat_jid, content, timestamp) VALUES ('T', 'c@g.us', 'texto velho', 100);
		INSERT INTO messages (id, chat_jid, timestamp, media_type) VALUES ('A', 'c@g.us', 200, 'audio');`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for range 2 { // abrir de novo não migra de novo
		b, err := Abrir(pasta)
		if err != nil {
			t.Fatal(err)
		}
		if l, err := b.Buscar(ctx, "velho", FiltroMensagens{}); err != nil || len(l) != 1 || l[0].Transcricao != nil {
			t.Fatalf("texto antigo: %+v %v", l, err)
		}
		if err := b.PedirTranscricao(ctx, "c@g.us", "A", 2); err != nil {
			t.Fatal(err)
		}
		if it, err := b.ProximaTranscricao(ctx, time.Now()); err == nil {
			if err := b.ConcluirTranscricao(ctx, it.PK, "Reunião às dez", "falso", 65); err != nil {
				t.Fatal(err)
			}
		}
		l, err := b.Buscar(ctx, "reuniao", FiltroMensagens{})
		if err != nil || len(l) != 1 || Corpo(l[0], 0) != "[áudio 1:05, transcrito] Reunião às dez" {
			t.Fatalf("áudio: %+v %v", l, err)
		}
		if c, err := b.Citacoes(ctx, []string{"reunião"}, FiltroCitacoes{}); err != nil || c.Total != 1 {
			t.Fatalf("citação: %+v %v", c, err)
		}
		if _, err := b.DB().Exec(`INSERT INTO transcricoes_fts(transcricoes_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
			t.Fatalf("índice: %v", err)
		}
		b.Fechar()
	}
}

func TestCorpoDoAudio(t *testing.T) {
	audio := func(seg uint32, tr *Transcricao) Mensagem {
		return Mensagem{Midia: &Midia{Tipo: "audio", Segundos: seg}, Transcricao: tr}
	}
	for quero, m := range map[string]Mensagem{
		"[áudio]":                      audio(0, nil),
		"[áudio 1:01:05]":              audio(3665, nil),
		"[áudio 0:07, transcrevendo]":  audio(7, &Transcricao{Estado: TranscricaoPendente}),
		"[áudio 0:07, sem fala]":       audio(7, &Transcricao{Estado: TranscricaoPronta}),
		"[áudio 0:07]":                 audio(7, &Transcricao{Estado: TranscricaoFalhou}),
		"[áudio 0:07, transcrito] Olá": audio(7, &Transcricao{Estado: TranscricaoPronta, Texto: "Olá"}),
	} {
		if s := Corpo(m, 0); s != quero {
			t.Errorf("%q, quero %q", s, quero)
		}
	}
	if s := Corpo(audio(7, &Transcricao{Estado: TranscricaoPronta, Texto: strings.Repeat("a", 30)}), 10); !strings.HasPrefix(s, "[áudio 0:07, transcrito] aaaaaaaaaa… (cortada: 30") {
		t.Errorf("corte: %q", s)
	}
}
