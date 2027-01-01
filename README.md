# whatsapp-hub

Liga contas de WhatsApp a agentes (Claude, Claude Duet, Claude Code, ChatGPT) por MCP. Um binário Go, um container, várias contas: cada pessoa que passa pelo SSO tem a sua, pareia pelo painel e conecta os agentes pelo OAuth.

```
go test ./...
DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub
docker compose build
```

O painel (templates, CSS e htmx embutidos, sem build) está descrito em `AGENTS.md`, seção Painel.

Documentação de produto em `pessoal/.scratch/whatsapp-hub/`; regras para agentes em `AGENTS.md`.

## Métricas

`GET /metrics` na mesma porta do serviço (`:8000`), no formato do Prometheus, para um vmagent ligado à rede `zapizi_borda` (alvo `whatsapp-hub:8000`). Responde só pela rede interna: pedido com cabeçalho de proxy (`X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `X-Real-Ip`, `Forwarded`, `Remote-Email`) recebe 404, e a rota não tem bypass no SSO.

Os nomes são os do fork (`wa_conectado`, `wa_pareado`, `wa_ban_temporario`, `wa_sessao_eventos_total{tipo,motivo}`, `wa_envios_api_total{acao,destino,resultado}`, `wa_envio_erros_total{acao,codigo}`, `wa_conta_*_24h`, `wa_api_requisicoes_total{rota,status}`, `mcp_tool_*`…), mais `wa_backup_ok`, `wa_backup_ultimo_ok_timestamp_seconds` e `wa_backup_ultima_tentativa_timestamp_seconds`. Toda série leva `conta` = ID da conta (vazio em requisição sem conta). `destino="direto_novo"` é conversa direta sem nenhuma mensagem recebida da pessoa. Nenhum rótulo leva conteúdo, telefone, JID ou e-mail. O código fica em `internal/metricas`; uma tool que manda algo ao WhatsApp chama `contarEnvio` logo depois da chamada ao cliente.

## Transcrição de áudio

Nota de voz que chega ao vivo vira texto sozinha e aparece na conversa, na busca e nas tools (`[áudio 0:07, transcrito] …`). Os outros áudios (música, encaminhados, histórico) são transcritos quando alguém os pede pelo `get_media`. Cada conta liga ou desliga a automática em Ajustes; começa ligada.

O trabalho é do container `transcritor` (`Dockerfile.transcritor`): whisper.cpp com o modelo dentro da imagem, sem rede, falando com o hub por um socket Unix no volume `transcritor`. O `whisper-cli` sobe a cada áudio e sai, um por vez. O áudio só passa por tmpfs, dos dois lados; no `mensagens.db` fica o texto (`transcricoes`), que sai junto com a mensagem apagada.

Sem o transcritor, os áudios esperam na fila e o resto funciona. Falhou três vezes ou passou de 7 dias, sai da fila; o `get_media` tenta de novo. Métricas: `wa_transcricoes_total{resultado}`, `wa_transcricao_fila`, `wa_transcricao_duracao_segundos_total` e `wa_transcricao_audio_segundos_total`.

| Variável | Uso |
| --- | --- |
| `TRANSCRITOR_SOCKET` | Socket do transcritor (o compose define). Vazio desliga a transcrição. |
| `TRANSCRICAO_TEMP` | Pasta dos áudios em trânsito no hub, esvaziada ao subir. |
| `WHISPER_THREADS`, `WHISPER_IDIOMA` | No transcritor: threads (3) e idioma falado (`pt`). |

## Conversas bloqueadas

Em Ajustes › Conversas bloqueadas, o dono escolhe pessoas e grupos que nenhum agente lê nem usa para enviar. As mensagens continuam chegando e ficam guardadas; ao desbloquear, tudo volta a ser lido. Os agentes veem só o nome da conversa, com a marca "bloqueada para agentes", e não têm como desbloquear. Vale também para o `/stream`, e os links de mídia já dados param de funcionar.

O bloqueio é da conversa: o que a pessoa escreve num grupo continua visível, a menos que o grupo também seja bloqueado. O que um agente já leu antes do bloqueio não é desfeito.

## Chave da conta

Cada conta tem um par de chaves X25519, com que o conteúdo é guardado cifrado e só abre na chamada de um agente (ver "Conteúdo cifrado").

- A pública fica no `hub.db`. A privada só existe no disco trancada: uma cópia em cada token OAuth vigente, que só o token cru abre (o hub guarda apenas o hash dele), e uma selada para a pessoa dona da conta.
- A pessoa reabre a conta entrando no provedor de login (OIDC), que guarda um par de chaves para ela: entrega a pública a pedido do hub (`person_key_endpoint`, no documento de descoberta) e a privada só no `id_token` (`person_key`), depois do login.
- Ligado o provedor, o Autorizar da página de consentimento passa por ele. O SSO sozinho não abre a chave. O provedor pode aprovar sem outra tela, porque a pessoa já confirmou no hub.
- A primeira pessoa vinculada à conta é a dona, pelo ID no provedor: trocar o e-mail não tira o acesso, e outra pessoa não entra.
- Renovar o token passa a chave ao par novo. O refresh antigo vale até o primeiro uso do novo, no máximo 10 min, para o conector que perdeu a resposta não ter de reconectar.
- **Transição:** os conectores de antes da chave têm só o hash no hub. A conta deles mantém a privada aberta no `hub.db` (e no backup) até o fim da transição, e cada um ganha a sua na próxima renovação.

| Variável | Uso |
| --- | --- |
| `OIDC_ISSUER` | Emissor do provedor, em https. As três vazias deixam as contas sem chave; preenchidas pela metade, o serviço não sobe. |
| `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | Cadastro do hub no provedor, com volta em `<PUBLIC_URL>/login/retorno`. |
| `CIFRAR_CONTAS_NOVAS` | `sim` faz a conta que pareia pela primeira vez já nascer cifrada. |

## Conteúdo cifrado

Numa conta cifrada, o hub grava com a chave pública e não consegue reler. O conteúdo só abre enquanto um agente autorizado chama uma ferramenta, com a chave que vem no token dele. As respostas são as mesmas de uma conta aberta, e a busca acha também a palavra colada num emoji.

| Trancado | Aberto |
| --- | --- |
| Texto das mensagens e das transcrições, e o índice de busca | Nomes de contatos e grupos, números, horários, contagens |
| Nome, endereço de download e chave das mídias | Tipo e tamanho das mídias |
| Arquivos de `midia/` e `uploads/`, com o nome | `sessão.db`, que o hub usa 24 h por dia |

- **Não protege** de quem controla o servidor enquanto ele roda: a mensagem passa aberta pela memória ao chegar e durante a chamada, e a `sessão.db` permite receber as próximas.
- O painel não mostra conversas: abre só com o login, que não é a chave.
- Depois de um reinício, um áudio que esperava transcrição só volta quando um agente pede (`get_media`), e quem reconecta ao `/stream` perde os eventos do intervalo.
- Uma conta que já tem mensagens continua aberta até alguém a converter. Com `CIFRAR_CONTAS_NOVAS=sim`, a que pareia pela primeira vez já nasce cifrada, se o dono existe no provedor de login.

### Converter uma conta que já existe

Com o serviço no ar:

```
docker compose exec hub whatsapp-hub cifrar                          # como está cada conta
docker compose exec hub whatsapp-hub cifrar --conta <id>             # cifra o histórico
docker compose exec hub whatsapp-hub cifrar --conta <id> --desfazer  # volta a aberta, com o que chegou depois
docker compose exec hub whatsapp-hub cifrar --conta <id> --encerrar  # sem volta
```

- As mensagens são copiadas com a conta no ar. No fim ela sai por alguns segundos: o hub aplica o que mudou, compara os dois bancos mensagem a mensagem, converte `midia/` e `uploads/` e troca. Se algo não bate, a conta segue como estava. Uma queda no meio da troca é resolvida na partida seguinte.
- O que havia fica em `contas/<id>/aberto-<data>/`, **legível**, até o `--encerrar`. É preciso espaço em disco para outra cópia da conta.
- Até o `--encerrar` a chave aberta da transição continua no `hub.db`: a conta só fica de fato fechada depois dele. Ele apaga essa chave e as cópias ao lado, e corta os conectores que ainda não têm a chave (o comando sem `--conta` diz quantos são e quando foram usados), que precisam reconectar.
- As cópias do dia em `/backups` feitas antes da conversão continuam abertas até vencerem.
- Não rode na hora do backup.

## Backup e restauração

O serviço faz backup toda noite (padrão 03:30, horário de São Paulo) de todos os bancos, com ele rodando: `hub.db` (contas e tokens OAuth) e, de cada conta, `sessão.db` (sessão do whatsmeow) e `mensagens.db`. Cada banco é copiado por `VACUUM INTO`, que lê um retrato consistente mesmo com escrita acontecendo, e a cópia passa por `PRAGMA integrity_check`. O dia é montado numa pasta temporária e só aparece com o nome da data quando está completo:

```
/root/backups/whatsapp-hub/          (host; /backups no container)
  2026-12-16/
    hub.db
    contas/<id>/sessão.db
    contas/<id>/mensagens.db
```

Guarda os últimos 7 dias, hoje incluído; as datas mais velhas são apagadas depois de cada backup bem-sucedido (um backup que falha não apaga nada). Só pastas com nome `AAAA-MM-DD` são apagadas. Rodar de novo no mesmo dia substitui a pasta do dia. O log diz contas, arquivos, bytes e duração, nunca conteúdo.

Preparar o host uma vez, antes do primeiro `docker compose up` com o backup (o container roda como uid 10001):

```
install -d -o 10001 -g 10001 -m 700 /root/backups/whatsapp-hub
```

Backup na hora (o serviço continua rodando; se o agendado estiver em andamento, este é recusado):

```
docker compose exec hub whatsapp-hub backup
```

| Variável | Uso |
| --- | --- |
| `BACKUP_HOST_DIR` | Pasta do host montada em `/backups` (compose). Padrão `/root/backups/whatsapp-hub`. |
| `BACKUP_DIR` | Pasta de destino dentro do container. Padrão `/backups`. |
| `BACKUP_HORARIO` | `HH:MM` do backup diário, ou `desligado`. Padrão `03:30`. |
| `BACKUP_FUSO` | Fuso do horário e do nome das pastas. Padrão `America/Sao_Paulo`. |
| `BACKUP_RETENCAO_DIAS` | Dias guardados. Padrão 7. |
| `BACKUP_PACOTES_DIR` | Onde montar os pacotes que saem do servidor (`/pacotes` no compose). Vazio não monta. |
| `BACKUP_SO_PACOTES` | `sim` deixa de guardar a cópia do dia em `BACKUP_DIR` depois de montar os pacotes. |

### Pacotes para fora do servidor

A cópia do dia fica aberta: nomes, sessão e o conteúdo das contas não cifradas. Para sair do servidor ela vira pacotes, em `/pacotes/pronto/`:

- `<id>.pacote`, um por conta: `sessão.db` e `mensagens.db` comprimidos e cifrados para a chave pública da conta. Só abre com a chave dela.
- `hub.db`: e-mails, hashes de token e as chaves trancadas, **sem as privadas que a transição deixa abertas**.

Os pacotes existem só por 3 h depois do backup. A ferramenta que os envia roda nessa janela e monta `pronto/` como somente leitura; se numa noite o hub não os montar, ela acha a pasta vazia e acusa, em vez de mandar os de ontem. Conta ainda sem chave fica de fora, com aviso no log. Mídia baixada não entra.

Para restaurar, com o serviço parado:

```
# Tudo, num volume vazio (servidor novo):
docker compose run --rm --no-deps -v /pasta/dos/pacotes:/r:ro hub restaurar /r
# Uma conta; os bancos atuais dela vão para contas/<id>/antes-da-restauracao-<data>/:
docker compose run --rm --no-deps -v /pasta/dos/pacotes:/r:ro hub restaurar --conta <id> /r
docker compose up -d hub
```

Isso só deixa os pacotes à espera. Cada conta volta sozinha na primeira chamada do agente dela, ou quando a pessoa conecta de novo pelo provedor de login, sem parear. O log diz quantas faltam. O WhatsApp guarda as mensagens de um aparelho desconectado por alguns dias e as entrega quando a sessão sobe.

### Restaurar a cópia do dia

Com o serviço parado, nada escreve nos bancos. Os `-wal` e `-shm` do banco que vai ser substituído precisam sair junto: são do banco antigo e estragariam o restaurado.

```
cd <clone do whatsapp-hub>
docker compose stop hub
ORIG=/root/backups/whatsapp-hub/2026-12-16
restaurar() { docker compose run --rm --no-deps -v "$ORIG:/restaurar:ro" --entrypoint sh hub -c "$1"; }

# Uma conta:
ID=<id da conta>
restaurar "cd /data/contas/$ID && rm -f *.db *.db-wal *.db-shm && cp /restaurar/contas/$ID/*.db ."

# Ou tudo (contas e tokens):
restaurar "rm -f /data/hub.db* /data/contas/*/*.db* && cp -R /restaurar/. /data/"

docker compose up -d hub
```

Depois de subir, confira no painel que a conta aparece conectada e com o histórico, e leia uma conversa por um agente. Mensagens que chegaram entre o backup e a restauração voltam só se o WhatsApp as reentregar; restaurar `sessão.db` antiga pode exigir parear de novo se o celular tiver renovado as chaves no meio tempo. Restaurar o `hub.db` volta os tokens OAuth à data do backup: agentes conectados depois dela precisam autorizar de novo.

## Channel do Claude Code

`whatsapp-hub channel` é um servidor MCP stdio que o Claude Code carrega como [channel](https://code.claude.com/docs/en/channels-reference): ele assina o `/stream` do hub com um token de stream e põe cada evento (mensagem, transcrição de áudio, reação, edição, apagada, estado da sessão) na sessão aberta, como `<channel source="whatsapp" tipo="mensagem" chat_jid="…" …>[Tarefas] Arthur, 00:22: …</channel>`. É só de leitura; para ler a conversa inteira ou responder, a sessão usa as tools do MCP do hub. Mensagens enviadas pela própria API ficam de fora.

1. Instale o binário no `PATH`: `go build -o ~/.local/bin/whatsapp-hub ./cmd/whatsapp-hub`.
2. No painel, em Ajustes › Tokens de stream › Novo token, dê um nome (o computador onde o channel vai rodar) e marque as conversas que a sessão deve receber. O valor (`hub_st_…`) aparece uma vez só, com o botão de copiar, junto com o `HUB_URL` (o mesmo endereço do painel). Guarde-o num gerenciador de senhas ou no ambiente da sessão; perdeu, crie outro e revogue o velho.
3. Registre o servidor no `.mcp.json` do projeto (ou em `~/.claude.json` para todos os projetos):

   ```json
   {
     "mcpServers": {
       "whatsapp": {
         "command": "whatsapp-hub",
         "args": ["channel"],
         "env": {
           "HUB_URL": "https://<endereço do hub>",
           "HUB_STREAM_TOKEN": "${HUB_STREAM_TOKEN}",
           "HUB_CURSOR_FILE": "${HOME}/.local/state/whatsapp-hub/cursor"
         }
       }
     }
   }
   ```

4. Abra a sessão, interativa, com o channel ligado:

   ```
   HUB_STREAM_TOKEN=<token> claude --dangerously-load-development-channels server:whatsapp
   ```

   Aceite os avisos (pasta confiável, servidor novo do projeto, channel de desenvolvimento). Abaixo do banner aparece `Channels (experimental) messages from server:whatsapp inject directly in this session`. Enquanto channels estiverem em research preview, channel próprio só entra por essa flag; com `-p` ela é ignorada. Precisa de login claude.ai ou chave da Console.

Variáveis:

| Variável | Uso |
| --- | --- |
| `HUB_URL` | Base do hub, sem `/stream`. `https://`; `http://` só para localhost. |
| `HUB_STREAM_TOKEN` | Token de stream do painel. |
| `HUB_CURSOR_FILE` | Opcional. Guarda o último cursor entregue; ao reiniciar, a sessão recebe o que chegou enquanto estava fechada. Sem ele, cada sessão começa do agora. |
| `HUB_INCLUIR_VIA_API` | Opcional, `1` para receber também as mensagens enviadas pela API. |

Se cair, o channel reconecta com backoff (1 s até 60 s) e `Last-Event-ID`, sem perder nem repetir evento; sem nada do hub (nem o `: ping` de 25 s) por 75 s, a conexão é dada por morta. Token recusado (401/403), redirecionamento para o login do SSO ou resposta que não é `text/event-stream` param o channel com a explicação no stderr e um aviso na sessão. Para ver o stderr: `claude --debug …` e `~/.claude/debug/<sessão>.txt`; `/mcp` mostra o estado do servidor.

O channel responde ao handshake por `initialize` e recusa a revisão 2026-07-28 do MCP, que não carrega channels. Se mesmo assim ele não registrar, rode o Claude Code com `MCP_PROTOCOL_NEGOTIATION=legacy`.

### Tokens e o `/stream`

- O filtro de conversas vale no servidor: um token só recebe os eventos das conversas marcadas, mais os de sessão (conectou, caiu, ban, 463), que não são de uma conversa. Por isso o cursor (`id:`) pula números.
- O hub guarda só o hash SHA-256 do token. Ajustes e Agentes (em "Com acesso") mostram nome, conversas, criação e uso ("em uso agora" enquanto há conexão aberta). Revogar derruba na hora a conexão aberta; o channel recebe 401 ao voltar e para com um aviso na sessão.
- Para conferir à mão: `curl -N -H "Authorization: Bearer $HUB_STREAM_TOKEN" https://<endereço do hub>/stream` (com `-H 'Last-Event-ID: <cursor>'` para retomar). Sem `Last-Event-ID`, vem só o que chegar depois de conectar; `: ping` a cada 25 s.
- Na borda, `/stream` precisa de bypass do SSO (como `/mcp`); o hub nunca lê o `Remote-Email` ali.

## Importar uma instância do fork

Com o serviço parado, traz para a conta de um e-mail (criada se preciso) a sessão do whatsmeow do fork, sem reparear, as conversas no `mensagens.db` novo e os clientes e tokens OAuth:

```
docker compose run --rm -v /caminho/da/copia:/origem:ro hub importar --email dono@exemplo.com \
  --whatsapp-db /origem/whatsapp.db --messages-db /origem/messages.db --oauth-json /origem/oauth.json
```

Os arquivos de origem só são lidos (o SQLite trabalha sobre cópias na pasta da conta, levando o `-wal` junto). Rodar de novo não duplica: mensagem com o mesmo id no mesmo chat fica como está, o chat só ganha nome se o dele for provisório e a sessão só é copiada se a conta não tiver outro dispositivo (store vazio é trocado; outro dispositivo é recusado). Cada parte é opcional: sem `--whatsapp-db`, a conta fica sem sessão e os remetentes perdem a ajuda do mapa LID.

O OAuth entra uma vez por conta, numa transação: conta já importada ou que já tem token emitido pelo hub fica como está (`oauth: já estava`), para um token revogado ou renovado depois da virada nunca voltar. Cliente que já existe não é sobrescrito, e token do `oauth.json` que já pertence a outra conta (arquivo da instância errada, `--email` trocado) aborta a importação do OAuth sem gravar nada. A pasta de origem precisa ser legível pelo uid 10001 (uma pasta `0700` do root dá `permission denied`).
