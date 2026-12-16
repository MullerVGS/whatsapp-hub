# AGENTS.md — whatsapp-hub

`CLAUDE.md` é symlink para cá.

Serviço Go único que liga contas de WhatsApp aos agentes por MCP: várias contas num container, uma por e-mail do SSO do Pangolin, painel do dono, log de eventos (SSE + channel do Claude Code). Sucessor do fork `pessoal/whatsapp-mcp`.

- PRD, desenho e tickets: `pessoal/.scratch/whatsapp-hub/` (`PRD.md`, `desenho.md`, `issues/`). Leia o ticket antes de mexer e marque `Status: claimed`.
- Memória: `pessoal/.agents/memory/` (`whatsapp-hub.md`, `whatsapp-mcp.md`).

## Rodar e testar

- `go test ./...` e `go vet ./...` antes de commitar.
- Local: `DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub` e `curl -H 'Remote-Email: voce@exemplo.com' 127.0.0.1:8080/`.
- Imagem: `docker compose build`. Em produção o compose sobe na `admin_network` sem porta publicada.

## Regras

- **Testes pela borda HTTP**: suba o servidor com `servidor.Novo`, diretório temporário e o cliente falso de `sessoes` (`FabricaFalsa`, ou `NovosFalsos` + `sessoes.NovoGerente` para comandar o falso: concluir pareamento, queda, pânico, reinício); verifique o que as rotas devolvem, não o detalhe interno.
- **`Remote-Email` só é confiável nas rotas atrás do SSO** (painel, `/authorize`, `/login`). Rota com bypass na borda (`/mcp`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/saude`, `/arquivos/*`) nunca lê esse cabeçalho.
- **Logs e métricas sem conteúdo de mensagem.** Nem telefone, código ou QR de pareamento.
- **Nunca pareie nem conecte um número real em teste automatizado**: o whatsmeow real (`FabricaWhatsmeow`) só sobe no `main`.
- Páginas sem login não citam WhatsApp.
- PT-BR em textos, commits e comentários; identificadores conforme o código. Commit sem trailers.
