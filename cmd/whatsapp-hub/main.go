// Comando whatsapp-hub: um binário com subcomandos. Sem argumento, roda o serviço.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/MullerVGS/whatsapp-hub/internal/arquivos"
	"github.com/MullerVGS/whatsapp-hub/internal/backup"
	"github.com/MullerVGS/whatsapp-hub/internal/channel"
	"github.com/MullerVGS/whatsapp-hub/internal/config"
	"github.com/MullerVGS/whatsapp-hub/internal/contas"
	"github.com/MullerVGS/whatsapp-hub/internal/conversao"
	"github.com/MullerVGS/whatsapp-hub/internal/identidade"
	"github.com/MullerVGS/whatsapp-hub/internal/importar"
	"github.com/MullerVGS/whatsapp-hub/internal/ingestao"
	"github.com/MullerVGS/whatsapp-hub/internal/mensagens"
	"github.com/MullerVGS/whatsapp-hub/internal/metricas"
	"github.com/MullerVGS/whatsapp-hub/internal/oauth"
	"github.com/MullerVGS/whatsapp-hub/internal/pacote"
	"github.com/MullerVGS/whatsapp-hub/internal/registro"
	"github.com/MullerVGS/whatsapp-hub/internal/servidor"
	"github.com/MullerVGS/whatsapp-hub/internal/sessoes"
	"github.com/MullerVGS/whatsapp-hub/internal/stream"
	"github.com/MullerVGS/whatsapp-hub/internal/transcricao"
	"github.com/MullerVGS/whatsapp-hub/internal/transcritor"
)

// revisao é o commit da imagem, gravado no build.
var revisao = "desconhecida"

const uso = `uso: whatsapp-hub [serve|backup|restaurar|cifrar|channel|importar|transcritor]

  serve     roda o serviço (padrão), com o backup noturno agendado
  backup    faz o backup agora (DATA_DIR, BACKUP_DIR; ver README)
  restaurar deixa pacotes do backup à espera do dono, com o serviço
            parado (whatsapp-hub restaurar PASTA [--conta ID])
  cifrar    com o serviço no ar, mostra as contas ou converte o histórico
            de uma (whatsapp-hub cifrar -h)
  channel   channel do Claude Code: MCP stdio que traz os eventos do hub
            para a sessão (HUB_URL, HUB_STREAM_TOKEN; ver README)
  importar  traz uma instância do fork para a conta de um e-mail, com o
            serviço parado (whatsapp-hub importar -h)
  transcritor  serviço que transcreve os áudios, num container sem rede
            (Dockerfile.transcritor); "transcritor saude" confere se atende
`

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "backup":
		os.Exit(rodarBackup())
	case "restaurar":
		os.Exit(rodarRestaurar(os.Args[2:]))
	case "cifrar":
		os.Exit(rodarCifrar(os.Args[2:]))
	case "channel":
		os.Exit(rodarChannel())
	case "importar":
		os.Exit(rodarImportar(os.Args[2:]))
	case "transcritor":
		os.Exit(rodarTranscritor(os.Args[2:]))
	case "-h", "--help", "help":
		fmt.Print(uso)
		return
	default:
		fmt.Fprint(os.Stderr, uso)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("encerrado com erro", "erro", err)
		os.Exit(1)
	}
}

func serve() error {
	cfg := config.DoAmbiente()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	store, err := contas.Abrir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Fechar()
	sombra, err := store.UsarApelidos(context.Background(), cfg.EmailApelidos)
	if err != nil {
		return err
	}
	if len(cfg.EmailApelidos) > 0 {
		log.Info("apelidos de e-mail", "quantos", len(cfg.EmailApelidos))
	}
	for _, e := range sombra {
		log.Warn("e-mail com apelido tem conta própria, que fica inalcançável pelo SSO", "email", e)
	}

	bk, horario, err := novoBackup(cfg, log)
	if err != nil {
		return err
	}

	// Configuração pela metade não sobe: as contas ficariam sem chave em silêncio.
	var provedor *identidade.Provedor
	if cfg.OIDCEmissor+cfg.OIDCCliente+cfg.OIDCSegredo == "" {
		log.Warn("OIDC_ISSUER vazio: contas sem chave")
	} else if provedor, err = identidade.Novo(identidade.Opcoes{Emissor: cfg.OIDCEmissor, ClienteID: cfg.OIDCCliente, Segredo: cfg.OIDCSegredo}); err != nil {
		return err
	}

	var auth *oauth.Servico
	if cfg.URLPublica == "" {
		log.Warn("PUBLIC_URL vazio: OAuth desligado")
	} else {
		auth, err = oauth.Novo(oauth.Opcoes{
			DataDir: cfg.DataDir, Contas: store, URLPublica: cfg.URLPublica, Apelidos: cfg.Apelidos,
			Callbacks: cfg.Callbacks, DuracaoAcesso: cfg.DuracaoAcesso, DuracaoRefresh: cfg.DuracaoRefresh, Log: log, Identidade: provedor,
		})
		if err != nil {
			return err
		}
		defer auth.Fechar()
	}

	tokensStream, err := stream.Abrir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer tokensStream.Fechar()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := conversao.Recuperar(ctx, store, log); err != nil {
		return err
	}
	bancos := mensagens.NovosBancos(store.Pasta)
	defer bancos.Fechar()
	eventosLog := registro.Novo(bancos, registro.Opcoes{Log: log})
	ing := ingestao.Novo(bancos, log)
	ing.Registro = eventosLog
	defer ing.Parar()

	gerente := sessoes.NovoGerente(store, sessoes.FabricaWhatsmeow(log), log)
	arqs := arquivos.Novo(arquivos.Opcoes{Pasta: store.Pasta, Log: log})
	met := metricas.Novo(metricas.Opcoes{Contas: store, Bancos: bancos, Backup: bk.Estado, Versao: revisao, Log: log})
	var transc *transcricao.Servico
	if cfg.TranscritorSocket == "" {
		log.Warn("TRANSCRITOR_SOCKET vazio: transcrição de áudio desligada")
	} else {
		transc, err = transcricao.Novo(transcricao.Opcoes{
			Motor: transcritor.NovoCliente(cfg.TranscritorSocket), Bancos: bancos, Sessoes: gerente, Eventos: eventosLog,
			Arquivos: arqs, Metricas: met, Temp: cfg.TranscricaoTemp, Log: log,
		})
		if err != nil {
			return fmt.Errorf("transcrição: %w", err)
		}
		ing.Transcricao = transc
	}
	ing.Ligar(gerente)
	eventosLog.Ligar(gerente)
	met.Ligar(gerente)
	espera, err := pacote.Esperando(cfg.DataDir, log, func(contaID string, f func() error) error {
		return gerente.Trocar(contaID, func() error { return bancos.Trocar(contaID, f) })
	})
	if err != nil {
		return err
	}
	if n := espera.Contas(); n > 0 {
		log.Warn("contas à espera do dono para restaurar", "contas", n)
	}
	var antesDeParear func(context.Context, contas.Conta)
	if auth != nil {
		auth.Restauro = espera
		conv := &conversao.Servico{Contas: store, Bancos: bancos, Gerente: gerente, OAuth: auth, Log: log}
		go conv.Atender(ctx)
		if cfg.CifrarContasNovas {
			antesDeParear = conv.NascerCifrada
			bancos.ChaveNova = func(contaID string) ([]byte, error) {
				publica, _, err := auth.ChaveDaConta(ctx, contaID)
				return publica, err
			}
		}
	}
	defer gerente.Parar()
	if err := gerente.Iniciar(ctx); err != nil {
		return err
	}
	go ing.Rodar(ctx, ingestao.ReconciliarACada)
	idsDasContas := func(ctx context.Context) ([]string, error) {
		l, err := store.Listar(ctx)
		ids := make([]string, len(l))
		for i, c := range l {
			ids[i] = c.ID
		}
		return ids, err
	}
	go eventosLog.Rodar(ctx, time.Hour, idsDasContas)
	if auth != nil && provedor != nil {
		go auth.RodarChaves(ctx, time.Hour)
	}
	go transc.Rodar(ctx, idsDasContas)
	go bk.VencerPacotes(ctx, 10*time.Minute)
	if horario != nil {
		go bk.Agendar(ctx, *horario)
	} else {
		log.Warn("backup noturno desligado (BACKUP_HORARIO)")
	}

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: servidor.Novo(servidor.Opcoes{
			Contas: store, Gerente: gerente, Log: log, OAuth: auth, Mensagens: bancos, Eventos: eventosLog, Stream: tokensStream, Versao: revisao, Metricas: met,
			Arquivos: arqs, Transcricao: transc, AntesDeParear: antesDeParear,
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// Shutdown espera as conexões ficarem ociosas; um /stream nunca fica.
	srv.RegisterOnShutdown(tokensStream.EncerrarConexoes)
	go func() {
		<-ctx.Done()
		desligar, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(desligar)
	}()

	log.Info("servindo", "addr", cfg.Addr, "dados", cfg.DataDir, "revisao", revisao)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// novoBackup monta o backup da configuração. horario nil = agendador desligado.
func novoBackup(cfg config.Config, log *slog.Logger) (*backup.Backup, *backup.Horario, error) {
	fuso, err := time.LoadLocation(cfg.BackupFuso)
	if err != nil {
		return nil, nil, fmt.Errorf("BACKUP_FUSO: %w", err)
	}
	bk := backup.Novo(backup.Opcoes{
		DataDir: cfg.DataDir, Destino: cfg.BackupDir, Retencao: cfg.BackupRetencao, Fuso: fuso, Log: log,
		Pacotes: cfg.BackupPacotes, SoPacotes: cfg.BackupSoPacotes,
	})
	if cfg.BackupSoPacotes && cfg.BackupPacotes == "" {
		return nil, nil, errors.New("BACKUP_SO_PACOTES sem BACKUP_PACOTES_DIR: não sobraria backup")
	}
	if cfg.BackupHorario == backup.HorarioDesligado {
		return bk, nil, nil
	}
	h, err := backup.LerHorario(cfg.BackupHorario)
	if err != nil {
		return nil, nil, err
	}
	return bk, &h, nil
}

// rodarBackup faz um backup na hora e sai: 0 se deu certo.
func rodarBackup() int {
	cfg := config.DoAmbiente()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	bk, _, err := novoBackup(cfg, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub backup:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rel, err := bk.Rodar(ctx)
	if err != nil {
		return 1
	}
	fmt.Printf("%s: %d contas, %d arquivos, %d bytes em %s\n",
		rel.Pasta, rel.Contas, len(rel.Arquivos), rel.Bytes, rel.Duracao.Round(time.Millisecond))
	return 0
}

// rodarRestaurar põe os pacotes de uma pasta no DATA_DIR.
func rodarRestaurar(args []string) int {
	fs := flag.NewFlagSet("restaurar", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "uso: whatsapp-hub restaurar [--conta ID] PASTA")
		fs.PrintDefaults()
	}
	conta := fs.String("conta", "", "ID da conta; vazio restaura tudo num DATA_DIR vazio")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	n, err := pacote.Preparar(fs.Arg(0), config.DoAmbiente().DataDir, *conta, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub restaurar:", err)
		return 1
	}
	fmt.Printf("%d conta(s) à espera. Suba o serviço: cada uma volta quando o dono entrar ou o agente dele chamar.\n", n)
	return 0
}

// rodarCifrar pede ao serviço no ar a conversão de uma conta.
func rodarCifrar(args []string) int {
	fs := flag.NewFlagSet("cifrar", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `uso: whatsapp-hub cifrar [--conta ID [--desfazer | --encerrar]]

Sem --conta, mostra as contas. Com ela, cifra o histórico: a conta fica fora do
ar só no fim, e o que havia fica ao lado.

`)
		fs.PrintDefaults()
	}
	conta := fs.String("conta", "", "ID da conta")
	desfazer := fs.Bool("desfazer", false, "volta a conta a aberta, sem perder o que chegou depois")
	encerrar := fs.Bool("encerrar", false, "apaga a chave aberta e as cópias ao lado; não tem volta")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	p := conversao.Pedido{Acao: "estado", Conta: *conta}
	switch {
	case fs.NArg() > 0 || *desfazer && *encerrar || *conta == "" && (*desfazer || *encerrar):
		fs.Usage()
		return 2
	case *desfazer:
		p.Acao = "desfazer"
	case *encerrar:
		p.Acao = "encerrar"
	case *conta != "":
		p.Acao = "cifrar"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := conversao.Pedir(ctx, config.DoAmbiente().DataDir, p)
	fmt.Println(strings.TrimRight(s, "\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub cifrar:", err)
		return 1
	}
	return 0
}

// rodarChannel roda o subcomando channel. stdout é do protocolo MCP: toda
// mensagem para pessoas vai para o stderr.
func rodarChannel() int {
	cfg, err := channel.DoAmbiente(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub channel:", err)
		return 2
	}
	cfg.Versao = revisao
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := channel.Rodar(ctx, cfg, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub channel: encerrado:", err)
		return 1
	}
	return 0
}

// rodarImportar roda o subcomando importar: cria ou preenche a conta do
// e-mail com a sessão, as conversas e o OAuth de uma instância do fork.
func rodarImportar(args []string) int {
	fs := flag.NewFlagSet("importar", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `uso: whatsapp-hub importar --email EMAIL [--whatsapp-db F] [--messages-db F] [--oauth-json F] [--data-dir D]

Traz uma instância do fork para a conta do e-mail (criada se preciso): a
sessão do whatsmeow (sem reparear), chats e mensagens e os clientes e tokens
OAuth. Os arquivos de origem só são lidos; rodar de novo não duplica nada.
Rode com o serviço parado: a sessão só é carregada quando ele sobe.

`)
		fs.PrintDefaults()
	}
	cfg := config.DoAmbiente()
	email := fs.String("email", "", "e-mail do SSO do dono da conta")
	wa := fs.String("whatsapp-db", "", "store do whatsmeow do fork (whatsapp.db)")
	msgs := fs.String("messages-db", "", "banco de conversas do fork (messages.db)")
	oa := fs.String("oauth-json", "", "oauth.json do servidor MCP do fork")
	dataDir := fs.String("data-dir", cfg.DataDir, "diretório de dados do hub (DATA_DIR)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *email == "" || fs.NArg() > 0 || (*wa == "" && *msgs == "" && *oa == "") {
		fs.Usage()
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	store, err := contas.Abrir(*dataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub importar:", err)
		return 1
	}
	defer store.Fechar()
	var auth *oauth.Servico
	if *oa != "" {
		// A importação só grava clientes e tokens; o endereço não entra neles.
		url := cfg.URLPublica
		if url == "" {
			url = "http://localhost"
		}
		auth, err = oauth.Novo(oauth.Opcoes{DataDir: *dataDir, Contas: store, URLPublica: url, Log: log})
		if err != nil {
			fmt.Fprintln(os.Stderr, "whatsapp-hub importar:", err)
			return 1
		}
		defer auth.Fechar()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r, err := importar.Importar(ctx, importar.Opcoes{
		Contas: store, OAuth: auth, Email: *email, Log: log,
		WhatsappDB: *wa, MessagesDB: *msgs, OAuthJSON: *oa,
	})
	fmt.Print(r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "whatsapp-hub importar:", err)
		return 1
	}
	return 0
}

// rodarTranscritor roda o serviço de transcrição ou, com "saude", confere se
// ele atende no socket.
func rodarTranscritor(args []string) int {
	cfg := transcritor.DoAmbiente(os.Getenv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) > 0 && args[0] == "saude" {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if err := transcritor.NovoCliente(cfg.Socket).Saude(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "whatsapp-hub transcritor:", err)
			return 1
		}
		return 0
	}
	cfg.Log = slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := transcritor.Rodar(ctx, cfg); err != nil {
		cfg.Log.Error("encerrado com erro", "erro", err)
		return 1
	}
	return 0
}
