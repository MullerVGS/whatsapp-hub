# whatsapp-hub

Liga contas de WhatsApp a agentes (Claude, Claude Duet, Claude Code, ChatGPT) por MCP. Um binário Go, um container, várias contas: cada pessoa que passa pelo SSO tem a sua, pareia pelo painel e conecta os agentes pelo OAuth.

```
go test ./...
DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub
docker compose build
```

Documentação de produto em `pessoal/.scratch/whatsapp-hub/`; regras para agentes em `AGENTS.md`.

## Channel do Claude Code

`whatsapp-hub channel` é um servidor MCP stdio que o Claude Code carrega como [channel](https://code.claude.com/docs/en/channels-reference): ele assina o `/stream` do hub com um token de stream e põe cada evento (mensagem, reação, edição, apagada, estado da sessão) na sessão aberta, como `<channel source="whatsapp" tipo="mensagem" chat_jid="…" …>[Tarefas] Arthur, 00:22: …</channel>`. É só de leitura; para ler a conversa inteira ou responder, a sessão usa as tools do MCP do hub. Mensagens enviadas pela própria API ficam de fora.

1. Instale o binário no `PATH`: `go build -o ~/.local/bin/whatsapp-hub ./cmd/whatsapp-hub`.
2. Crie um token de stream no painel (bloco Eventos), com os chats que a sessão deve receber.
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

## Importar uma instância do fork

Com o serviço parado, traz para a conta de um e-mail (criada se preciso) a sessão do whatsmeow do fork, sem reparear, as conversas no `mensagens.db` novo e os clientes e tokens OAuth:

```
docker compose run --rm -v /caminho/da/copia:/origem:ro hub importar --email dono@exemplo.com \
  --whatsapp-db /origem/whatsapp.db --messages-db /origem/messages.db --oauth-json /origem/oauth.json
```

Os arquivos de origem só são lidos (o SQLite trabalha sobre cópias na pasta da conta, levando o `-wal` junto). Rodar de novo não duplica: mensagem com o mesmo id no mesmo chat fica como está, o chat só ganha nome se o dele for provisório e a sessão só é copiada se a conta não tiver outro dispositivo (store vazio é trocado; outro dispositivo é recusado). Cada parte é opcional: sem `--whatsapp-db`, a conta fica sem sessão e os remetentes perdem a ajuda do mapa LID.
