# AGENTS.md — whatsapp-hub

`CLAUDE.md` é symlink para cá.

Serviço Go único que liga contas de WhatsApp aos agentes por MCP: várias contas num container, uma por e-mail do SSO do Pangolin, painel do dono, log de eventos (SSE + channel do Claude Code). Sucessor do fork `pessoal/whatsapp-mcp`.

- PRD, desenho e tickets: `pessoal/.scratch/whatsapp-hub/` (`PRD.md`, `desenho.md`, `issues/`). Leia o ticket antes de mexer e marque `Status: claimed`.
- Memória: `pessoal/.agents/memory/` (`whatsapp-hub.md`, `whatsapp-mcp.md`).

## Rodar e testar

- `go test ./...` e `go vet ./...` antes de commitar.
- Local: `DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub` e `curl -H 'Remote-Email: voce@exemplo.com' 127.0.0.1:8080/`.
- Imagem: `docker compose build`. Em produção o compose sobe o hub e o newt da borda (`.env.newt`, no host) na rede `zapizi_borda`, só deles e sem porta publicada: quem alcança o hub por dentro consegue forjar o `Remote-Email`, então ele não entra em rede compartilhada.

## Painel

Tudo em `internal/painel`, embutido no binário (sem etapa de build, sem framework CSS, sem CDN além das fontes do Google com fallback de sistema).

- `estaticos/` (pacote Go `estaticos`, que também serve a página `/login` do OAuth): `tokens.css` (única fonte de cor, tipo, raio e medida), `painel.css` (componentes), `painel.js` (botão de copiar; mantém aberto o `<details>` que o htmx redesenha), `htmx.min.js` 2.0.11 do npm (`htmx.org`, licença 0BSD em `htmx.LICENSE`; sha256 conferido em `servidor/painel_test.go`). Servidos em `/estaticos/<arquivo>?v=<hash>` (`estaticos.Handler`); no template use `{{estatico "painel.css"}}` (`estaticos.URL`).
- `modelos/base.html`: layout, celular primeiro. Navegação embaixo no celular e na lateral a partir de 900 px (a mesma `.barra`, só CSS); sem `Secao`, `.pagina-avulsa`, sem navegação. Recebe `painel.Pagina{Titulo, Secao, Conta, Dados}`; `Secao` (`SecaoInicio`, `SecaoConversas`, `SecaoAgentes`, `SecaoAjustes`) marca a barra, vazia esconde a barra.
- `modelos/parciais/`: um arquivo por parcial, com as chaves no comentário do topo. Argumentos por `dict`: `{{template "botao" (dict "Texto" "Ver agentes" "Tipo" "primario" "Href" "/agentes")}}`.
  - `cabecalho-secao` (h1 da tela), `cabecalho-conta`, `titulo-cartao` (h2), `cartao`, `linha`, `botao` (primario/secundario/perigo, `<a>` ou `<button>` com `hx-*`), `campo`, `toggle`, `pilula`, `aviso` (ambar/vermelho), `estado` (ponto ok/aviso/perigo/neutro; `Grande` vira o h1), `copiar` e `botao-copiar` (`data-copiar="<valor>"`; o JS mostra "Copiado"), `vazio` (estado vazio; `Compacto` dentro de lista), `icone` (SVG de traço: inicio, mensagens, agentes, ajustes, busca, alerta, celular, chave, lista, cadeado, grupo, envio, leitura, check, seta, voltar), `barra`, `sessao` (bloco do Início: formulário, código + QR, reconectando, conectado; `data-estado` sem-numero/pareando/reconectando/conectado) e `sessao-ajustes` (cartão Sessão com Desparear).
  - Contêineres são classes: `.cartao`, `.cartao-lista` (com `.cartao-topo`/`.cartao-rodape` e linhas de borda a borda), `.cartao-acoes`, `.dados`/`.dado` (pares rótulo/valor em `<dl>`), `.passos`, `.pilulas`, `.campo-linha`, `.colunas` (duas a partir de 1100 px), `.sanfona` (`<details>` para o que se usa pouco), `.abas`, `.painel-estado`, `.texto-apoio`, `.texto-corpo`, `.oculto-visual`.
- Rotas: `Painel.Registrar(mux)` põe `/`, `/agentes` (com `?so=escritas`), `GET /agentes/acoes` (bloco "O que fizeram" para as pílulas do htmx), `/ajustes`, `/estaticos/`, `GET /sessao` (bloco da sessão; com `?versao=` igual à atual responde 204 e o htmx não redesenha), `POST /parear` e `POST /desparear` (com `HX-Target: sessao-ajustes` devolve o cartão de Ajustes; sem htmx, a página inteira), `/conversas` (`?ver=confirmacao`, `?q=`), `GET /conversas/lista` (só a lista, para a busca do htmx), `POST /conversas/bloqueio` e `POST /conversas/confirmacao` (`chat` + `ligado=1`; com htmx devolve a linha e o total da aba por `hx-swap-oob`, sem htmx volta para a aba; marcar só conversa que a conta tem), `POST /ajustes/tokens` (cria token de stream; devolve o bloco `tokens` com o valor uma vez), `POST /ajustes/tokens/revogar` (com `HX-Target: com-acesso` devolve o bloco de Agentes), `POST /agentes/revogar` (`cliente` = client_id; corta os tokens OAuth do conector na conta e devolve o bloco `com-acesso`) e `POST /ajustes/apagar` (`frase` = `apagar <email>`; errada responde 400 com o cartão de erro, certa apaga e mostra a tela `apagada`). POST confere a origem. O polling de `/sessao` manda `estado`; se era `pareando`/`sem-numero` e a conta pareou, a resposta leva `HX-Refresh` (a página inteira muda).
- Início pareado (`inicio.go`): cartão de estado com número mascarado, último evento (log de eventos, `Painel.Eventos`), pareado desde (`contas.pareada_em`, gravada pelo gerente ao parear e apagada ao desparear; vazia para conta importada) e histórico (mensagem mais antiga); avisos âmbar de ban temporário (`Situacao.Ban`, até a próxima conexão) e de 463 (evento `limite_463` nas últimas `Janela463` = 24 h); Atividade (7 dias por dia em Brasília, total e conversas) e Mais ativas hoje; como conectar um agente, só enquanto não há nenhum.
- A URL do MCP e o `HUB_URL` usam o `PUBLIC_URL` (`oauth.Servico.URLPublica`) quando há OAuth; sem ele, o host do pedido.
- Conversas (`conversas.go`): duas abas com a mesma lista, Bloqueadas e Confirmação; cada uma é um `aba` (listar e definir a marca). Sem busca, as marcadas e as recentes; com busca, só o resultado, cada conversa com o estado dela, para as marcadas não o empurrarem para baixo. A linha trocada fica onde estava até a próxima carga, para dar para desfazer.
- Ajustes, na ordem: Sua conta e Número (desparear), Transcrição, Tokens de stream e Apagar conta, os dois últimos em sanfona.
- "O que fizeram" mostra o nome da tool em português (`nomesDasAcoes`); tool nova sem nome ali aparece com o nome dela.
- Apagar conta (`apagar.go`): corta tokens OAuth (`oauth.ApagarConta`) e de stream (`stream.RevogarDaConta`, derruba os `/stream` abertos), `Gerente.Remover` (logout se pareada, fecha e esquece o cliente), links de `/arquivos`, fecha o `mensagens.db` e `contas.Store.Apagar` (linha do hub.db com cascata e a pasta). O botão só ativa com a frase exata (`data-confirma`/`data-frase` no `painel.js`); o servidor confere de novo. Os backups noturnos não são tocados.
- Confirmação automática: os chats marcados ficam no `mensagens.db` da conta (tabela `confirmacao_chats`, pacote `internal/confirmacao`), junto das posições do log de eventos; o `read_and_confirm` consulta a cada chamada, então mudar no painel vale na hora. Apelido invisível `ler_e_confirmar` (`desde` → `since`, middleware `apelidoDoFork`): clientes com a lista de tools do fork em cache (claude.ai, Duet) seguem funcionando; fora do `tools/list`.
- Tokens de stream: `internal/stream` (tabela `stream_tokens` no hub.db, só hash; `Handler` atende `GET /stream`). O painel lê por `Painel.Stream` (`servidor.Opcoes.Stream`).
- "Com acesso" em Agentes junta os conectores OAuth (`oauth.Servico.Conectores`: clientes com token vigente na conta, nome e site pelos metadados do DCR, `oauth_autorizacoes` com "autorizado em" gravado no consentimento e "usado em" gravado pelo `Exigir`, no máximo uma vez por minuto) e os tokens de stream, cada um com Revogar.
- **O painel não mostra conteúdo de mensagem.** Ele abre com o login, que não é a chave da conta: usa `ListarChats`, `Chat`, `Atividade` e `Contar` sem chave, que dão nomes, horários e contagens. Não traga de volta a tela de conversas.
- Agentes lê o log de ações (`internal/acoes`) por `Painel.Bancos` (`servidor.Opcoes.Mensagens`), com o nome do conector por `Painel.OAuth`; nunca mostra conteúdo de mensagem.
- O QR vem de `qr.go` (SVG gerado no servidor, branco e preto fixos para o leitor do celular); fica fora do teste de estilo, que só varre `modelos/` e `estaticos/`.
- **Conectar um agente sem número pareado:** o `GET /login` mostra a tela `conexao` (bloco `sessao` com `Conexao`, reconhecido nas trocas do htmx pelo `HX-Current-URL` em `/login`) e, quando o pareamento conclui, o `HX-Refresh` recarrega o `/login` já com o Autorizar. O `oauth` chama o painel pela interface `oauth.Pareamento` (ligada em `servidor.Novo`); o pedido de autorização vale 30 min para caber o pareamento. Nas tools de leitura, conta sem número e sem conversas responde erro com o endereço do painel; com histórico guardado ou ainda entrando, a resposta leva um aviso (`avisoDoNumero` em `internal/mcp/ferramenta.go`).
- A página `/login` do OAuth (`internal/oauth/modelos/login.html`) usa `tokens.css`/`painel.css` pelo pacote `estaticos`; o teste de estilo também a varre.
- Prints com dados montados: `PAINEL_DEMO=8099 go test ./internal/servidor -run TestDemoPainel -timeout 0 -v` sobe o painel com o cliente falso (8099 dono pareado, 8100 conta nova, 8101 para apagar), com o `Remote-Email` injetado por um proxy.

### Tela nova

1. `modelos/telas/<nome>.html` com `{{define "conteudo"}}…{{end}}` (opcional: `{{define "cabeca"}}` para algo no `<head>`, e blocos nomeados que o htmx troca sozinhos).
2. Handler no pacote `painel`: `c, ok := p.conta(w, r)` (401 sem `Remote-Email`, cria a conta no primeiro acesso) e `p.renderizar(w, "<nome>", Pagina{Titulo: "…", Secao: SecaoX, Conta: c, Dados: …})`. Resposta parcial do htmx: `p.fragmento(w, "<nome>", "<bloco>", dados)`.
3. Rota em `Registrar`. Teste pela borda em `internal/servidor`.
4. Valor visual novo vira token em `tokens.css`: `TestEstiloSemLiterais` recusa cor literal em templates, CSS e JS, e tamanho de fonte literal no CSS. Estados vazios dizem que não há dados; nada de exemplo falso.
5. Para conferir parciais no navegador: `PAINEL_CATALOGO=/tmp/catalogo.html go test ./internal/painel -run TestParciais` grava uma página com todos.

## Arquivos

`internal/arquivos` guarda a mídia por conta (`<pasta da conta>/midia/<chat>/<id>_<nome>` e `uploads/<hex>/<nome>`, guardados 6 h com cota de 8 GB; em conta cifrada, `midia/<chat>/<id>` e `uploads/<hex>/arquivo`, com o nome dentro) e serve `/arquivos/d/<token>` (GET/HEAD/Range, `octet-stream` + `attachment` + CSP sandbox) e `/arquivos/u/<token>` (PUT/POST cru, uso único). Token de 256 bits só em memória, 30 min; o log leva só uma marca (hash curto). As tools ficam em `internal/mcp/arquivos.go` (`get_media`, `send_file`, `create_upload_url`). Nos testes, `subirCom` ajusta limites, relógio e a rede (`redeTeste`: DNS e endereços "públicos") do pacote; o falso tem uma CDN simulada (`PublicarMidia`, `Baixadas`, `EnvioFalso.Midia`).

## Conversas bloqueadas

O dono bloqueia conversas no painel (Conversas › Bloqueadas) e nenhum agente as lê nem envia nelas. A ingestão não muda. A marca é `chats.bloqueada` (`internal/mensagens/bloqueio.go`).

- O MCP só recebe o banco por `Banco.ParaAgentes()`. Consulta nova sobre `messages` passa o filtro por `visiveis`; a que esquecer dá `ErrBloqueada` ao topar com uma linha bloqueada, em vez de vazar. Contagem não passa por ali: confira à mão.
- Tool que age numa conversa usa `usarNoChat`, não `usar`: ele confere também o LID e o nono dígito. Arquivo do store que vai para outra conversa passa por `barrarArquivo`.
- Quem lê o log de eventos para um agente põe `SemBloqueadas` no filtro.
- `TestConversaBloqueadaNenhumaToolLeNemEnvia` exige um caso para cada tool do `tools/list`.
- Vale para a conversa: o que a pessoa escreve num grupo não bloqueado continua legível.

## Dados do grupo

A tool `update_group` (`internal/mcp/grupo.go`) muda nome, descrição e ícone de um grupo. `internal/icone` desenha a foto (emoji sobre cor, 640 px) ou recorta a imagem dada: para o WhatsApp só existe a foto. Os emojis vêm de `emojis.zip`, gerado por `gerar.py` a partir da fonte Noto Color Emoji.

- O que já está igual não vai ao WhatsApp, porque cada troca deixa um aviso na conversa. Para o ícone, a preferência `icone_grupo:<jid>` guarda o hash do JPEG e o ID da foto: mudar o desenho ou o codificador faz o próximo pedido reenviar uma vez.
- `ICONE_AMOSTRAS=<pasta> go test ./internal/icone -run TestAmostras` grava ícones para conferir a olho.

## Chave da conta

`internal/cofre` tranca e sela; `internal/identidade` é o cliente do provedor de login (OIDC), com o de mentira em `identidade/provedorteste`; `internal/oauth/chaves.go` cria a chave, abre pelo token e encerra a transição, e `internal/oauth/entrada.go` leva a pessoa ao provedor depois do Autorizar e a recebe em `/login/retorno` (atrás do SSO). O README explica o desenho.

- A privada vive só durante o pedido (`oauth.Acesso.Privada`) ou no código OAuth, em memória. Nunca vai para log, métrica, resposta ou disco.
- Conta com chave e token que não a abre = token inválido: o cliente reconecta.
- Sem `OIDC_*` tudo funciona como antes, sem chave. `Opcoes.Identidade` nil nos testes que não tratam disso.

## Conteúdo cifrado

Uma conta é cifrada quando o `mensagens.db` dela tem a tabela `cofre` preenchida (`Banco.Cifrar`, só em banco vazio, ou `Bancos.ChaveNova` ao abrir um). O resto continua aberto, no mesmo código. O README diz o que é trancado.

- Ler conteúdo pede `Banco.ComChave(privada)`, que só o MCP faz, em `rodar`, com a chave do token e para aquela chamada. Sem ela a leitura dá `ErrTrancado`. Quem só quer nomes, horário e tipo usa `Envelope`.
- O hub grava e não relê. Código que grava e lê de volta para montar outra coisa quebra em conta cifrada: passe o conteúdo adiante (`registro.MensagemAoVivo`, `TranscricaoPronta`).
- Coluna nova com conteúdo de mensagem vai para uma caixa (`internal/mensagens/cifra.go`), com rótulo próprio.
- Abra as caixas depois de fechar as linhas da consulta e pela conexão de quem chama (`b.q`). Pedir outra conexão com linhas abertas trava com quatro chamadas ao mesmo tempo.
- A busca fica em blocos (`blocos.go`) e tem de responder igual ao FTS5. `TestCifradoRespondeIgualAoAberto` compara os dois com sementes aleatórias. A exceção é a palavra colada num emoji novo ("🤣boleto"), que só os blocos acham.
- As suítes de `mcp`, `servidor` e `ingestao` rodam duas vezes, a segunda com tudo cifrado (`internal/cifrateste`). Só a rodada cifrada: `TESTE_CONTAS_CIFRADAS=1 go test ./internal/mcp`.
- O evento inteiro só existe na memória (`registro/memoria.go`): 1 h ou 500 por conta. O `/stream` pula o que não tem inteiro.

## Conversão do histórico

`internal/conversao` passa uma conta de aberta a cifrada, ou de volta, com o serviço no ar; o subcomando `cifrar` pede por arquivos em `DATA_DIR/pedidos`. O README diz como usar.

- Tabela nova no `mensagens.db` é copiada sozinha (`copiarOutras`). Se ela guarda conteúdo de mensagem, trate-a à parte, como `messages`: a cópia genérica a levaria aberta.
- Quem grava ou lê o banco em mais de um passo usa `Bancos.Usar`, para um `Trocar` não o fechar no meio. `Usar` não aninha; dentro dele, `Da` vale.
- A ordem dos renames e as marcas `saindo`/`entrando` existem para `Recuperar` saber, depois de uma queda, se volta ou termina.
- `ENSAIO_CONTA=<cópia da pasta da conta, sem sessão.db> go test ./internal/mcp -run TestEnsaio -v` converte, desfaz e compara centenas de respostas dos agentes. Só imprime contagens e tempos. Diferença em busca pode ser só a do emoji colado ou UTF-8 inválido: confira antes de aceitar.

## Backup

`internal/backup` faz a cópia do dia; `internal/pacote` a transforma no que sai do servidor e restaura. O README descreve os dois.

- Nada do que sai pode levar chave aberta. Tabela nova com segredo no `hub.db` entra em `copiarSemChaves`.
- A pasta `pronto/` nunca é trocada, só esvaziada: a ferramenta de backup a monta por bind e perderia o inode.
- `pacote.Espera` recebe a chave de cada conta que alguém abre (`oauth.Servico.Restauro`) e restaura com o serviço no ar, por `Gerente.Trocar` e `Bancos.Trocar`.

## Transcrição

`internal/transcritor` é o serviço (subcomando `transcritor`, container sem rede) e o cliente do socket; `internal/transcricao`, a fila no hub e a chave da conta; a tabela, a busca e a fila em SQL ficam em `internal/mensagens/transcricoes.go`. A ingestão chama `AoVivo` depois do log de eventos, para o evento `mensagem` sair antes do `transcricao`. Áudio nunca vai para `midia/` pelo caminho automático. Em conta cifrada, o que dá para baixar o áudio fica na memória da fila (`fontes`); depois de um reinício ele sai da fila sem falhar, e um `get_media` recomeça. O transcritor não entra em rede nenhuma (ver o compose): ele abre arquivo de desconhecido.

## Regras

- **Testes pela borda HTTP**: suba o servidor com `servidor.Novo`, diretório temporário e o cliente falso de `sessoes` (`FabricaFalsa`, ou `NovosFalsos` + `sessoes.NovoGerente` para comandar o falso: concluir pareamento, queda, pânico, reinício); verifique o que as rotas devolvem, não o detalhe interno.
- Conta = e-mail do `Remote-Email`, salvo `EMAIL_APELIDOS="origem=destino,..."`: `contas.Store.ObterOuCriar` leva a origem à conta do destino (a mesma pessoa por duas bordas, ex. SSO da Zapizi). Origem que já tinha conta própria fica inalcançável (aviso no log ao subir).
- **`Remote-Email` só é confiável nas rotas atrás do SSO** (painel, `/authorize`, `/login`). Rota com bypass na borda (`/mcp`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/saude`, `/arquivos/*`, `/stream`) nunca lê esse cabeçalho.
- **Logs e métricas sem conteúdo de mensagem.** Nem telefone, código ou QR de pareamento.
- **Nunca pareie nem conecte um número real em teste automatizado**: o whatsmeow real (`FabricaWhatsmeow`) só sobe no `main`.
- Páginas sem login não citam WhatsApp.
- Painel acessível: `<button>`/`<a href>`/`<label>`, contraste 4.5:1, alvos de 44 px, ícone em SVG de traço (nunca emoji).
- PT-BR em textos, commits e comentários; identificadores conforme o código. Commit sem trailers.
