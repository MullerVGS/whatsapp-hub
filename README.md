# whatsapp-hub

Liga contas de WhatsApp a agentes (Claude, Claude Duet, Claude Code, ChatGPT) por MCP. Um binário Go, um container, várias contas: cada pessoa que passa pelo SSO tem a sua, pareia pelo painel e conecta os agentes pelo OAuth.

```
go test ./...
DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub
docker compose build
```

O painel (templates, CSS e htmx embutidos, sem build) está descrito em `AGENTS.md`, seção Painel.

Documentação de produto em `pessoal/.scratch/whatsapp-hub/`; regras para agentes em `AGENTS.md`.
