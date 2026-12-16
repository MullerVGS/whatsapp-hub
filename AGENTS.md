# AGENTS.md — whatsapp-hub

`CLAUDE.md` é symlink para cá.

Serviço Go único que liga contas de WhatsApp aos agentes por MCP: várias contas num container, uma por e-mail do SSO do Pangolin, painel do dono, log de eventos (SSE + channel do Claude Code). Sucessor do fork `pessoal/whatsapp-mcp`.

- PRD, desenho e tickets: `pessoal/.scratch/whatsapp-hub/` (`PRD.md`, `desenho.md`, `issues/`). Leia o ticket antes de mexer e marque `Status: claimed`.
- Memória: `pessoal/.agents/memory/` (`whatsapp-hub.md`, `whatsapp-mcp.md`).

## Rodar e testar

- `go test ./...` e `go vet ./...` antes de commitar.
- Local: `DATA_DIR=./dados ADDR=127.0.0.1:8080 go run ./cmd/whatsapp-hub` e `curl -H 'Remote-Email: voce@exemplo.com' 127.0.0.1:8080/`.
- Imagem: `docker compose build`. Em produção o compose sobe na `admin_network` sem porta publicada.

## Painel

Tudo em `internal/painel`, embutido no binário (sem etapa de build, sem framework CSS, sem CDN além das fontes do Google com fallback de sistema).

- `estaticos/`: `tokens.css` (única fonte de cor, tipo, raio e medida), `painel.css` (componentes), `painel.js` (botão de copiar; mantém aberto o `<details>` que o htmx redesenha), `htmx.min.js` 2.0.11 do npm (`htmx.org`, licença 0BSD em `htmx.LICENSE`; sha256 conferido em `servidor/painel_test.go`). Servidos em `/estaticos/<arquivo>?v=<hash>`; no template use `{{estatico "painel.css"}}`.
- `modelos/base.html`: layout (coluna central de `--largura-max`, barra de baixo). Recebe `painel.Pagina{Titulo, Secao, Conta, Dados}`; `Secao` (`SecaoInicio`, `SecaoMensagens`, `SecaoAgentes`, `SecaoAjustes`) marca a barra, vazia esconde a barra.
- `modelos/parciais/`: um arquivo por parcial, com as chaves no comentário do topo. Argumentos por `dict`: `{{template "botao" (dict "Texto" "Ver conversas" "Tipo" "primario" "Href" "/mensagens")}}`.
  - `cabecalho-secao` (h1 da tela), `cabecalho-conta`, `titulo-cartao` (h2), `cartao`, `linha`, `botao` (primario/secundario/perigo, `<a>` ou `<button>` com `hx-*`), `campo`, `toggle`, `pilula`, `aviso` (ambar/vermelho), `estado` (ponto ok/aviso/perigo/neutro; `Grande` vira o h1), `copiar` e `botao-copiar` (`data-copiar="<valor>"`; o JS mostra "Copiado"), `vazio` (estado vazio; `Compacto` dentro de lista), `icone` (SVG de traço: inicio, mensagens, agentes, ajustes, busca, alerta, celular, chave, lista, check, seta, voltar), `barra`, `sessao` (bloco do Início: formulário, código + QR, reconectando, conectado; `data-estado` sem-numero/pareando/reconectando/conectado) e `sessao-ajustes` (cartão Sessão com Desparear).
  - Contêineres são classes: `.cartao`, `.cartao-lista` (com `.cartao-topo`/`.cartao-rodape` e linhas de borda a borda), `.cartao-acoes`, `.dados`/`.dado` (pares rótulo/valor em `<dl>`), `.passos`, `.pilulas`, `.campo-linha`, `.texto-apoio`, `.texto-corpo`, `.oculto-visual`.
- Rotas: `Painel.Registrar(mux)` põe `/`, `/mensagens` (lista com `?filtro=grupos|diretas|arquivadas`; com `?q=` busca no FTS5, `&chat=<jid>` só numa conversa), `/mensagens/conversa?jid=` (cronológica, separador de dia, `&msg=<id>` abre em volta da mensagem e a destaca, `&antes=<unix>` pagina; 404 para conversa que a conta não tem), `/agentes` (com `?so=escritas`), `GET /agentes/acoes` (bloco "O que fizeram" para as pílulas do htmx), `/ajustes`, `/estaticos/`, `GET /sessao` (bloco da sessão; com `?versao=` igual à atual responde 204 e o htmx não redesenha), `POST /parear` e `POST /desparear` (com `HX-Target: sessao-ajustes` devolve o cartão de Ajustes; sem htmx, a página inteira), `GET /ajustes/confirmacao?q=` (conversas não marcadas, recentes ou da busca por nome, para o htmx; `/ajustes?q=` sem JS), `POST /ajustes/confirmacao` (`chat` + `ligado=1`; com htmx devolve a linha do toggle, sem htmx redireciona para Ajustes; marcar só conversa que a conta tem), `POST /ajustes/tokens` (cria token de stream; devolve o bloco `tokens` com o valor uma vez) e `POST /ajustes/tokens/revogar` (com `HX-Target: com-acesso` devolve o bloco de Agentes). POST confere a origem.
- Ajustes, na ordem do protótipo: Sua conta, Confirmação automática, Tokens de stream e Sessão.
- Confirmação automática: os chats marcados ficam no `mensagens.db` da conta (tabela `confirmacao_chats`, pacote `internal/confirmacao`), junto das posições do log de eventos; o `read_and_confirm` consulta a cada chamada, então mudar no painel vale na hora.
- Tokens de stream: `internal/stream` (tabela `stream_tokens` no hub.db, só hash; `Handler` atende `GET /stream`). O painel lê por `Painel.Stream` (`servidor.Opcoes.Stream`); "Com acesso" em Agentes mostra só eles até o ticket 12 juntar os conectores OAuth.
- Mensagens leem o `mensagens.db` da conta por `Painel.Bancos` (`servidor.Opcoes.Mensagens`) e mostram tudo pela formatação única de `internal/mensagens` (`Corpo`, horário de Brasília). Tocar numa mensagem abre um `<details>` com o ID e o botão de copiar.
- Agentes lê o log de ações (`internal/acoes`) pelo mesmo `Painel.Bancos`, com o nome do conector por `Painel.OAuth`; nunca mostra conteúdo de mensagem.
- O QR vem de `qr.go` (SVG gerado no servidor, branco e preto fixos para o leitor do celular); fica fora do teste de estilo, que só varre `modelos/` e `estaticos/`.
- A página `/login` do OAuth (`internal/oauth/modelos/login.html`) ainda tem CSS próprio com os mesmos tokens; passar para `tokens.css`/`painel.css` fica para o ticket 12.

### Tela nova

1. `modelos/telas/<nome>.html` com `{{define "conteudo"}}…{{end}}` (opcional: `{{define "cabeca"}}` para algo no `<head>`, e blocos nomeados que o htmx troca sozinhos).
2. Handler no pacote `painel`: `c, ok := p.conta(w, r)` (401 sem `Remote-Email`, cria a conta no primeiro acesso) e `p.renderizar(w, "<nome>", Pagina{Titulo: "…", Secao: SecaoX, Conta: c, Dados: …})`. Resposta parcial do htmx: `p.fragmento(w, "<nome>", "<bloco>", dados)`.
3. Rota em `Registrar`. Teste pela borda em `internal/servidor`.
4. Valor visual novo vira token em `tokens.css`: `TestEstiloSemLiterais` recusa cor literal em templates, CSS e JS, e tamanho de fonte literal no CSS. Estados vazios dizem que não há dados; nada de exemplo falso.
5. Para conferir parciais no navegador: `PAINEL_CATALOGO=/tmp/catalogo.html go test ./internal/painel -run TestParciais` grava uma página com todos.

## Arquivos

`internal/arquivos` guarda a mídia por conta (`<pasta da conta>/midia/<chat>/<id>_<nome>` e `uploads/<hex>/<nome>`, guardados 6 h com cota de 8 GB) e serve `/arquivos/d/<token>` (GET/HEAD/Range, `octet-stream` + `attachment` + CSP sandbox) e `/arquivos/u/<token>` (PUT/POST cru, uso único). Token de 256 bits só em memória, 30 min; o log leva só uma marca (hash curto). As tools ficam em `internal/mcp/arquivos.go` (`get_media`, `send_file`, `create_upload_url`). Nos testes, `subirCom` ajusta limites, relógio e a rede (`redeTeste`: DNS e endereços "públicos") do pacote; o falso tem uma CDN simulada (`PublicarMidia`, `Baixadas`, `EnvioFalso.Midia`).

## Regras

- **Testes pela borda HTTP**: suba o servidor com `servidor.Novo`, diretório temporário e o cliente falso de `sessoes` (`FabricaFalsa`, ou `NovosFalsos` + `sessoes.NovoGerente` para comandar o falso: concluir pareamento, queda, pânico, reinício); verifique o que as rotas devolvem, não o detalhe interno.
- **`Remote-Email` só é confiável nas rotas atrás do SSO** (painel, `/authorize`, `/login`). Rota com bypass na borda (`/mcp`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/saude`, `/arquivos/*`, `/stream`) nunca lê esse cabeçalho.
- **Logs e métricas sem conteúdo de mensagem.** Nem telefone, código ou QR de pareamento.
- **Nunca pareie nem conecte um número real em teste automatizado**: o whatsmeow real (`FabricaWhatsmeow`) só sobe no `main`.
- Páginas sem login não citam WhatsApp.
- Painel acessível: `<button>`/`<a href>`/`<label>`, contraste 4.5:1, alvos de 44 px, ícone em SVG de traço (nunca emoji).
- PT-BR em textos, commits e comentários; identificadores conforme o código. Commit sem trailers.
