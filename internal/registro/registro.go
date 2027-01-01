// Package registro guarda o log de eventos de cada conta no mensagens.db
// dela (tabela eventos): mensagem recebida ou enviada, reação, edição,
// apagada e mudança de sessão, cada um com um cursor inteiro crescente por
// conta, no formato do contrato do SSE (pacote eventos). Os eventos ficam
// Retencao (30 dias); a limpeza não toca nas mensagens.
//
// Quem escreve: a ingestão (MensagemAoVivo, MudancaAoVivo), o gerente de
// sessões (Ligar) e as tools que agem no WhatsApp. Quem lê: get_new_messages
// (Depois + posições), read_and_confirm (posições) e o /stream (Depois,
// Ultimo e Assinar/Esperar para acordar quando chega evento novo).
//
// Em conta cifrada o log no disco só diz qual mensagem mudou e quando; o evento
// inteiro fica um tempo na memória, para o /stream (memoria.go).
package registro

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/eventos"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
)

// Retencao é por quanto tempo um evento fica no log, contado de quando entrou.
const Retencao = 30 * 24 * time.Hour

// expurgoACada limita a limpeza feita ao gravar a uma por conta nesse intervalo.
const expurgoACada = time.Hour

// LimitePadrao e LimiteMaximo valem para Depois.
const (
	LimitePadrao = 500
	LimiteMaximo = 1000
)

// AUTOINCREMENT: o cursor nunca é reaproveitado, nem depois da limpeza.
// dados é o JSON do evento no contrato do SSE, sem o cursor; as outras
// colunas existem para filtrar.
const schema = `
CREATE TABLE IF NOT EXISTS eventos (
	cursor INTEGER PRIMARY KEY AUTOINCREMENT,
	em INTEGER NOT NULL,
	horario INTEGER NOT NULL,
	tipo TEXT NOT NULL,
	chat_jid TEXT NOT NULL DEFAULT '',
	message_id TEXT NOT NULL DEFAULT '',
	via_api INTEGER NOT NULL DEFAULT 0,
	dados TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_eventos_em ON eventos(em);
CREATE INDEX IF NOT EXISTS idx_eventos_chat ON eventos(chat_jid, message_id);

CREATE TABLE IF NOT EXISTS posicoes (
	chave TEXT PRIMARY KEY,
	cursor INTEGER NOT NULL,
	em INTEGER NOT NULL
);
`

// Opcoes ajustam o Log.
type Opcoes struct {
	Log *slog.Logger
	// Agora é o relógio de quando o evento entra no log (e da retenção);
	// nil = time.Now. Os testes trocam para envelhecer eventos.
	Agora func() time.Time
}

// Log é o log de eventos de todas as contas.
type Log struct {
	bancos *mensagens.Bancos
	log    *slog.Logger
	agora  func() time.Time

	mu         sync.Mutex
	memoria    map[string][]lembrado
	preparados map[*sql.DB]bool
	assinantes map[string]map[*Assinatura]struct{}
	expurgoEm  map[string]time.Time
	estado     map[string]eventos.EstadoSessao
}

// Novo cria o log sobre os bancos das contas.
func Novo(bancos *mensagens.Bancos, o Opcoes) *Log {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Agora == nil {
		o.Agora = time.Now
	}
	return &Log{
		bancos: bancos, log: o.Log, agora: o.Agora,
		preparados: map[*sql.DB]bool{}, assinantes: map[string]map[*Assinatura]struct{}{},
		memoria:   map[string][]lembrado{},
		expurgoEm: map[string]time.Time{}, estado: map[string]eventos.EstadoSessao{},
	}
}

// db devolve o mensagens.db da conta com as tabelas do log.
func (l *Log) db(ctx context.Context, contaID string) (*sql.DB, error) {
	b, err := l.bancos.Da(contaID)
	if err != nil {
		return nil, err
	}
	db := b.DB()
	l.mu.Lock()
	pronto := l.preparados[db]
	l.mu.Unlock()
	if pronto {
		return db, nil
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("schema do log de eventos: %w", err)
	}
	l.mu.Lock()
	l.preparados[db] = true
	l.mu.Unlock()
	return db, nil
}

// Gravar põe o evento no log da conta e acorda quem assina a conta. O cursor
// do evento é ignorado; o novo é devolvido. Mensagem já registrada (mesmo
// chat e ID, como numa reentrega do WhatsApp) não entra de novo: devolve 0.
func (l *Log) Gravar(ctx context.Context, contaID string, ev eventos.Evento) (int64, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return 0, err
	}
	b, err := l.bancos.Da(contaID)
	if err != nil {
		return 0, err
	}
	ev = comCursor(ev, 0)
	if ev == nil {
		return 0, eventos.ErrTipoDesconhecido
	}
	dados, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	tipo := ev.Cabecalho().Tipo
	var conv eventos.Conversa
	var horario time.Time
	switch v := ev.(type) {
	case *eventos.Mensagem:
		conv = v.Conversa
	case *eventos.Reacao:
		conv = v.Conversa
	case *eventos.Edicao:
		conv = v.Conversa
	case *eventos.Apagada:
		conv = v.Conversa
	case *eventos.Transcricao:
		conv = v.Conversa
	case *eventos.Sessao:
		horario = v.Horario
	}
	if tipo != eventos.TipoSessao {
		horario = conv.Horario
	}
	soNaMemoria := b.Cifrado() && tipo != eventos.TipoSessao
	if soNaMemoria {
		dados = nil
	}
	agora := l.agora()
	if horario.IsZero() {
		horario = agora
	}

	var cursor int64
	err = emTransacao(ctx, db, func(tx *sql.Tx) error {
		if tipo == eventos.TipoMensagem {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM eventos
				WHERE chat_jid = ? AND message_id = ? AND tipo = ?`, conv.ChatJID, conv.MessageID, tipo).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO eventos (em, horario, tipo, chat_jid, message_id, via_api, dados)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			agora.UnixMilli(), horario.UnixMilli(), string(tipo), conv.ChatJID, conv.MessageID, conv.ViaAPI, string(dados))
		if err != nil {
			return err
		}
		cursor, err = r.LastInsertId()
		return err
	})
	if err != nil || cursor == 0 {
		return 0, err
	}
	if soNaMemoria {
		l.lembrar(contaID, comCursor(ev, cursor), agora)
	}
	l.avisar(contaID)
	l.expurgarDeVezEmQuando(ctx, contaID, agora)
	return cursor, nil
}

func emTransacao(ctx context.Context, db *sql.DB, f func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// comCursor devolve uma cópia do evento com o cursor trocado (nil para tipo
// desconhecido).
func comCursor(ev eventos.Evento, cursor int64) eventos.Evento {
	switch v := ev.(type) {
	case *eventos.Mensagem:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoMensagem
		return &c
	case *eventos.Reacao:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoReacao
		return &c
	case *eventos.Edicao:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoEdicao
		return &c
	case *eventos.Apagada:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoApagada
		return &c
	case *eventos.Transcricao:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoTranscricao
		return &c
	case *eventos.Sessao:
		c := *v
		c.Cursor, c.Tipo = cursor, eventos.TipoSessao
		return &c
	}
	return nil
}

// Filtro escolhe eventos em Depois e Esperar. Campos zerados não filtram.
type Filtro struct {
	// Chats restringe os eventos de conversa a estes chat_jid; os de sessão
	// passam sempre (não são de um chat).
	Chats []string
	// Tipos restringe aos tipos dados.
	Tipos []eventos.Tipo
	// Conversas: "grupo" ou "individual" (os eventos de sessão passam).
	Conversas string
	// SemViaAPI tira o que os agentes fizeram pelo hub.
	SemViaAPI bool
	// SemStatus tira status@broadcast.
	SemStatus bool
	// SemBloqueadas tira as conversas que o dono bloqueou para agentes.
	SemBloqueadas bool
	// Desde: só eventos com horário (da mensagem ou da sessão) a partir daí.
	Desde time.Time
	// Ate: só cursores até este (inclusive); 0 = sem teto.
	Ate int64
	// SoInteiros pula, em conta cifrada, os eventos que já saíram da memória
	// e de que só se sabe a mensagem.
	SoInteiros bool
	// Limite padrão LimitePadrao, máximo LimiteMaximo.
	Limite int
}

// Depois devolve os eventos da conta com cursor maior que cursor, em ordem
// de cursor. Um cursor mais velho que a retenção começa do mais antigo que
// houver; buracos no cursor são normais (filtro e limpeza). Em conta cifrada,
// um evento fora da memória vem só com a conversa, o ID e o horário.
func (l *Log) Depois(ctx context.Context, contaID string, cursor int64, f Filtro) ([]eventos.Evento, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return nil, err
	}
	where := []string{"cursor > ?"}
	args := []any{cursor}
	if f.Ate > 0 {
		where = append(where, "cursor <= ?")
		args = append(args, f.Ate)
	}
	if len(f.Chats) > 0 {
		where = append(where, "(tipo = 'sessao' OR chat_jid IN ("+marcadores(len(f.Chats))+"))")
		for _, c := range f.Chats {
			args = append(args, c)
		}
	}
	if len(f.Tipos) > 0 {
		where = append(where, "tipo IN ("+marcadores(len(f.Tipos))+")")
		for _, t := range f.Tipos {
			args = append(args, string(t))
		}
	}
	switch f.Conversas {
	case "grupo":
		where = append(where, "(tipo = 'sessao' OR chat_jid LIKE '%@g.us')")
	case "individual":
		where = append(where, "(tipo = 'sessao' OR chat_jid NOT LIKE '%@g.us')")
	}
	if f.SemViaAPI {
		where = append(where, "via_api = 0")
	}
	if f.SemStatus {
		where = append(where, "chat_jid <> ?")
		args = append(args, mensagens.Status)
	}
	if f.SemBloqueadas {
		// Conversa @lid que sumiu foi juntada à do telefone, que pode estar bloqueada.
		where = append(where, "chat_jid NOT IN (SELECT jid FROM chats WHERE bloqueada = 1)",
			"(chat_jid NOT LIKE '%@lid' OR chat_jid IN (SELECT jid FROM chats))")
	}
	if !f.Desde.IsZero() {
		where = append(where, "horario >= ?")
		args = append(args, f.Desde.UnixMilli())
	}
	lim := f.Limite
	if lim <= 0 {
		lim = LimitePadrao
	}
	args = append(args, min(lim, LimiteMaximo))
	rows, err := db.QueryContext(ctx, `SELECT cursor, dados, tipo, chat_jid, message_id, via_api, horario FROM eventos WHERE `+strings.Join(where, " AND ")+`
		ORDER BY cursor LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lista []eventos.Evento
	for rows.Next() {
		var c int64
		var dados, tipo string
		var conv eventos.Conversa
		var em int64
		if err := rows.Scan(&c, &dados, &tipo, &conv.ChatJID, &conv.MessageID, &conv.ViaAPI, &em); err != nil {
			return nil, err
		}
		if dados == "" {
			ev := l.lembrado(contaID, c)
			if ev == nil && !f.SoInteiros {
				conv.Horario, conv.Grupo = horario(time.UnixMilli(em)), mensagens.EhGrupo(conv.ChatJID)
				ev = comCursor(soConversa(eventos.Tipo(tipo), conv), c)
			}
			if ev != nil {
				lista = append(lista, ev)
			}
			continue
		}
		ev, err := eventos.Ler([]byte(dados))
		if err != nil {
			l.log.Warn("log de eventos: evento ilegível", "conta", contaID, "cursor", c, "erro", err)
			continue
		}
		lista = append(lista, comCursor(ev, c))
	}
	return lista, rows.Err()
}

func marcadores(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// Ultimo devolve o maior cursor já dado na conta (0 se nenhum), mesmo que o
// evento já tenha saído pela limpeza. Um /stream sem Last-Event-ID começa daí.
func (l *Log) Ultimo(ctx context.Context, contaID string) (int64, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return 0, err
	}
	var c int64
	err = db.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'eventos'), 0)`).Scan(&c)
	return c, err
}

// UltimoEm devolve quando entrou o evento mais recente da conta (zero se o
// log está vazio). O painel mostra como "último evento".
func (l *Log) UltimoEm(ctx context.Context, contaID string) (time.Time, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return time.Time{}, err
	}
	var em sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT MAX(em) FROM eventos`).Scan(&em); err != nil || !em.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(em.Int64), nil
}

// UltimaSessao devolve o horário do evento de sessão mais recente com o
// estado dado que entrou no log a partir de desde (zero se não houver). O
// painel usa para o aviso do 463.
func (l *Log) UltimaSessao(ctx context.Context, contaID string, estado eventos.EstadoSessao, desde time.Time) (time.Time, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return time.Time{}, err
	}
	var h sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT MAX(horario) FROM eventos
		WHERE em >= ? AND tipo = 'sessao' AND json_extract(dados, '$.estado') = ?`, desde.UnixMilli(), string(estado)).Scan(&h)
	if err != nil || !h.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(h.Int64), nil
}

// Posicao é onde um leitor parou no log da conta.
type Posicao struct {
	Cursor int64
	// Em é quando a posição foi guardada.
	Em time.Time
}

// Posicao devolve a posição guardada sob chave (ok falso se nunca foi
// guardada). A chave é do leitor: get_new_messages usa
// "get_new_messages|<cliente OAuth>|…", read_and_confirm pode usar
// "read_and_confirm|<chat>".
func (l *Log) Posicao(ctx context.Context, contaID, chave string) (Posicao, bool, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return Posicao{}, false, err
	}
	var p Posicao
	var em int64
	err = db.QueryRowContext(ctx, `SELECT cursor, em FROM posicoes WHERE chave = ?`, chave).Scan(&p.Cursor, &em)
	if errors.Is(err, sql.ErrNoRows) {
		return Posicao{}, false, nil
	}
	if err != nil {
		return Posicao{}, false, err
	}
	p.Em = time.UnixMilli(em)
	return p, true, nil
}

// GuardarPosicao grava a posição sob chave com o horário de agora. O cursor
// nunca volta: guardar um menor que o atual só atualiza o horário.
func (l *Log) GuardarPosicao(ctx context.Context, contaID, chave string, cursor int64) error {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO posicoes (chave, cursor, em) VALUES (?, ?, ?)
		ON CONFLICT(chave) DO UPDATE SET cursor = MAX(posicoes.cursor, excluded.cursor), em = excluded.em`,
		chave, cursor, time.Now().UnixMilli())
	return err
}

// Expurgar apaga os eventos da conta que entraram há mais de Retencao.
// Mensagens e posições ficam. Devolve quantos saíram.
func (l *Log) Expurgar(ctx context.Context, contaID string) (int64, error) {
	db, err := l.db(ctx, contaID)
	if err != nil {
		return 0, err
	}
	agora := l.agora()
	r, err := db.ExecContext(ctx, `DELETE FROM eventos WHERE em < ?`, agora.Add(-Retencao).UnixMilli())
	if err != nil {
		return 0, err
	}
	l.mu.Lock()
	l.expurgoEm[contaID] = agora
	l.mu.Unlock()
	return r.RowsAffected()
}

func (l *Log) expurgarDeVezEmQuando(ctx context.Context, contaID string, agora time.Time) {
	l.mu.Lock()
	ultimo, ok := l.expurgoEm[contaID]
	l.mu.Unlock()
	if ok && agora.Sub(ultimo) < expurgoACada && !agora.Before(ultimo) {
		return
	}
	if _, err := l.Expurgar(ctx, contaID); err != nil {
		l.log.Warn("log de eventos: limpeza", "conta", contaID, "erro", err)
	}
}

// Rodar limpa o log de todas as contas a cada intervalo, até ctx acabar.
// contas lista os IDs (contas.Store.Listar).
func (l *Log) Rodar(ctx context.Context, cada time.Duration, contas func(context.Context) ([]string, error)) {
	t := time.NewTicker(cada)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l.esquecerVelhos(l.agora())
		ids, err := contas(ctx)
		if err != nil {
			l.log.Warn("log de eventos: listar contas", "erro", err)
			continue
		}
		for _, id := range ids {
			n, err := l.Expurgar(ctx, id)
			if err != nil {
				l.log.Warn("log de eventos: limpeza", "conta", id, "erro", err)
			} else if n > 0 {
				l.log.Info("log de eventos: limpeza", "conta", id, "removidos", n)
			}
		}
	}
}

// Assinatura acorda quem espera eventos novos de uma conta. C recebe um
// sinal (sem dado) depois de cada evento gravado; sinais seguidos se juntam
// num só, então quem acorda deve ler tudo depois do último cursor que viu.
type Assinatura struct {
	C <-chan struct{}

	c     chan struct{}
	l     *Log
	conta string
}

// Assinar começa a assinar a conta. Assine antes de ler o que já existe,
// para não perder o que chegar entre a leitura e a espera. Cancele ao sair.
func (l *Log) Assinar(contaID string) *Assinatura {
	c := make(chan struct{}, 1)
	a := &Assinatura{C: c, c: c, l: l, conta: contaID}
	l.mu.Lock()
	m := l.assinantes[contaID]
	if m == nil {
		m = map[*Assinatura]struct{}{}
		l.assinantes[contaID] = m
	}
	m[a] = struct{}{}
	l.mu.Unlock()
	return a
}

// Cancelar encerra a assinatura; C não recebe mais sinais.
func (a *Assinatura) Cancelar() {
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	if m := a.l.assinantes[a.conta]; m != nil {
		delete(m, a)
		if len(m) == 0 {
			delete(a.l.assinantes, a.conta)
		}
	}
}

func (l *Log) avisar(contaID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for a := range l.assinantes[contaID] {
		select {
		case a.c <- struct{}{}:
		default:
		}
	}
}

// Esperar devolve os eventos depois de cursor que passam no filtro; se não
// há nenhum, espera chegar algum ou ctx acabar (aí devolve o erro de ctx).
func (l *Log) Esperar(ctx context.Context, contaID string, cursor int64, f Filtro) ([]eventos.Evento, error) {
	a := l.Assinar(contaID)
	defer a.Cancelar()
	for {
		evs, err := l.Depois(ctx, contaID, cursor, f)
		if err != nil || len(evs) > 0 {
			return evs, err
		}
		select {
		case <-a.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
