# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | **Português** | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Uma frota de agentes de propósito geral operada por você — qualquer modelo, em
sandbox, dentro do orçamento e conectada aos seus dados.**

fleet é como um departamento inteiro adota agentes de IA sem perder o sono:
execução local isolada em sandbox, cada turno medido contra um orçamento, cada
credencial mantida no servidor e cada configuração funcional versionada para
rodar novamente amanhã — para a próxima pessoa, de forma agendada. Licença MIT,
na sua infraestrutura: seu poder computacional, seus dados, seu conhecimento.
Você é dono dos meios de produção.

## Veja em ação

Uma história, quatro superfícies: **converse e planeje no Chat, configure
Patrols que checam em intervalos agendados, execute Background tasks sem
interface e controle a mesma frota pelo terminal.** Estas capturas de tela
automatizadas renderizam a aplicação web e o cliente de terminal entregues contra
fixtures determinísticos ([como são geradas](../generating-demo-gif.md)).

**Chat — converse e planeje o trabalho** _(captura automatizada)_

![Interface de chat do Fleet — um plano de kickoff de seis semanas para cliente com responsáveis e cálculo de receita](../screenshots/web/chat.png)

**Patrols — chats que checam em uma programação** _(captura automatizada)_

![Fleet Patrols — uma patrulha recorrente no chat verificando o ritmo de negociações e gastos em dias úteis](../screenshots/web/patrols.png)

**Background tasks — execute sem interface, sem chat** _(captura automatizada)_

![Fleet Background tasks — slots de agentes, contagens de tarefas, temporizadores em espera e execuções agendadas](../screenshots/web/orchestrator.png)

**Chat no terminal (`fleet chat`) — a mesma frota, direto do seu shell** _(captura automatizada)_

![Chat de terminal do Fleet — triagem de falhas de tarefas agendadas renderizada na TUI](../screenshots/tui/chat.png)

Mais: [todas as capturas automatizadas](../screenshots/).

## Conteúdo

- [Veja em ação](#veja-em-ação) · [Por que fleet](#por-que-fleet) · [Pronto para uso](#pronto-para-uso) · [Feito para confiança](#feito-para-confiança-delegação-governada-e-auditável) · [Arquitetura em resumo](#arquitetura-em-resumo) · [Padrões](#padrões)
- [O pacote client-config](#o-pacote-client-config-a-propriedade-intelectual-dos-seus-agentes-é-portável) · [Desenvolvimento](#desenvolvimento) · [Implantação](#implantação) · [Operando o fleet](#operando-o-fleet) · [Documentação](#documentação)
- [Desenvolvido pela Elcano](#desenvolvido-pela-elcano-suporte-comercial) · [Contribuição](#contribuição) · [Agradecimentos](#agradecimentos) · [Licença](#licença)

## Por que fleet

Se a sua equipe recorre sempre às mesmas receitas de agentes — os mesmos prompts,
as mesmas ferramentas conectadas, as mesmas salvaguardas — o fleet é o lugar para
padronizá-las.

- **Qualquer modelo.** O fleet executa seu próprio loop nativo de agentes e
  permite escolher o **melhor modelo para cada tarefa** em vez de prender você a
  um único fornecedor. Você decide, **na camada do modelo**, quem vê os seus
  dados — tarefa por tarefa — e pode mudar de ideia amanhã.

- **Isolado em sandbox por padrão.** Toda execução local gerada por modelo —
  bash, Python e E/S de arquivos — roda em sandbox: Podman rootless por padrão ou
  um pod efêmero no Kubernetes. **Não há atalho para contorná-lo.** Chamadas MCP
  são uma exceção documentada de broker no host, executadas por um subprocesso
  broker dedicado, para que suas credenciais nunca entrem no sandbox nem no
  contexto do modelo ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Dois níveis de isolamento, uma linha de configuração.** Defina
  `sandbox.runtime: kata` (ou `libkrun`) e cada contêiner de sandbox se torna uma
  **microVM KVM dedicada** (uma por turno / execução agendada / conversa com REPL
  persistente) — escapar agora exige uma CVE de hipervisor, não uma fuga de
  contêiner; com verificação prévia fail-closed na inicialização.
  [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Custos sob controle.** **Tetos** de custo e tokens por turno, limite de
  iterações e timeout — aplicados de verdade, não apenas consultivos. Um loop
  descontrolado custa um turno limitado, não uma fatura sem fim.

- **Conectado aos seus dados.** O fleet fala [MCP](#padrões): um catálogo de
  conectores por implantação com credenciais multiconta intermediadas no host,
  seleção de ferramentas por tarefa e conexões MCP hospedadas por usuário.

- **Suas configurações, empacotadas.** Personas, playbooks, skills, conectores,
  identidade visual e padrões de modelo vivem em um **pacote client-config**
  versionado (veja abaixo) — padronize uma vez, reutilize em qualquer lugar.

- **Licença MIT e observável.** Eventos estruturados de observador para cada
  turno — cada chamada de ferramenta, resultado, contagem de tokens e custo —
  para que você saiba sempre o que um agente fez e quanto custou.

## Pronto para uso

O fleet já chega pronto para uso no primeiro dia — os blocos de plataforma que
você teria de montar por conta própria já vêm integrados, testados e governados
pelo mesmo núcleo:

- **Biblioteca de conectores MCP com duas classes de confiança.** Os conectores
  do seu pacote rodam como operações fixas de broker no host (não como código em
  sandbox gerado pelo modelo), e um diretório curado de **centenas de servidores
  MCP verificados hospedados por fornecedores** (GitHub, Google, Notion, Slack,
  Stripe, X, OpenRouter, Hugging Face, AWS, …) está a um clique de OAuth — cada
  um explicitamente sinalizado como *Bundled* vs *Third-party* para que os
  usuários saibam o que estão autorizando ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)).
  `http_tools` inline cobrem os casos de «apenas chamar este endpoint REST» sem
  precisar de um subprocesso MCP.
- **Um agendador de verdade, não um wrapper de cron.** Filas de prioridade com
  anti-starvation, retentativas apenas para falhas transitórias com backoff,
  rastreamento de SLA, dead-letter + replay, limites de sandbox por tarefa, saída
  JSON estruturada (`output_schema`), streams SSE de execução ao vivo,
  lote/importação/exportação e visualização de próximas execuções. Todos os
  controles e padrões: [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Superfície de automação para o seu ecossistema.** Chaves de API tipadas + uma
  API HTTP especificada em OpenAPI para enfileirar e consumir jobs governados de
  agentes via CI, cron, bots ou outras tarefas
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)); webhooks HMAC de
  entrada e gatilhos de e-mail para disparar trabalho; notificações de saída por
  webhook assinado, e-mail ou push do navegador ao concluir.
- **Memória confiável.** Memória de usuário tipada e com proveniência, gravações
  sujeitas a aprovação, ciclo de vida de fixação/aposentadoria e substituição
  confirmada por humanos ([`docs/MEMORY.md`](../MEMORY.md)).
- **Superfícies para equipes.** Projetos/espaços com instruções compartilhadas +
  conectores curados + memória compartilhada, RBAC de equipe, links de
  compartilhamento somente leitura, ramificação de conversas e rótulos de
  conversa.
- **Portões de qualidade para seus agentes.** Um verificador opcional ao fim da
  execução que revisa o trabalho de uma execução agendada em relação à tarefa
  antes de contabilizá-la como sucesso (ativo quando há modelo de fallback ou
  verificador configurado, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md));
  análise de erros por execução; ocultação opcional de PII.
- **Três formas de trabalhar, mais um cliente de terminal.** **Chat** (*Converse
  e resolva*), **Patrols** (*Chats que checam em uma programação* via Patrol
  Launchpad guiado ou `chat_patrol`), **Background tasks** (*Execuções sem chat*)
  e um cliente de terminal completo (`fleet chat`) — todas visões leves sobre a
  mesma API governada.
- **18 idiomas de interface integrados, incluindo RTL completo.** A interface web
  vem localizada em 18 idiomas — inglês, espanhol, português, alemão, francês,
  italiano, holandês, polonês, turco, russo, ucraniano, hindi, bengali, chinês
  simplificado, japonês, coreano, árabe e hebraico — com suporte completo a
  layout da direita para a esquerda (RTL) para árabe e hebraico pronto de fábrica.

## Feito para confiança: delegação governada e auditável

A parte difícil da adoção de agentes não é mais técnica — as barreiras reais são
humanas: *funciona, posso confiar e estou disposto a delegar o controle?* O fleet
conquista cada «sim» com engenharia, não com promessas: sandboxes, orçamentos,
aprovações e recibos de auditoria.

**Consegue fazer o trabalho de forma reproduzível?** Toda a configuração do
agente — prompts, personas, playbooks, skills, conectores e padrões de modelo — é
um **pacote versionado** (um repositório git comum), de modo que a configuração
que funcionou roda novamente na próxima vez, para a próxima pessoa, de forma
agendada. Cada turno transmite **eventos de observador** estruturados (cada
chamada de ferramenta, resultado, tokens e custo), para que você avalie o
trabalho pelo rastro de execução, não apenas pela resposta final.

**Devo confiar esta tarefa a ele?** Limites que realmente disparam — teto de
custo, teto de tokens, limite de iterações, timeout — e uma trilha de auditoria
persistida por turno. O fleet controla a execução de ponta a ponta: não há um
agente autoexecutável que ele só possa observar, portanto o log registra o que
realmente rodou.

**Sinto-me confortável delegando o controle?** O agente não tem poder direto:
cada chamada local de ferramenta gerada pelo modelo passa pelo sandbox sob
política do host (opcionalmente uma microVM KVM), as credenciais ficam no host e
ações sensíveis exibem um **cartão de permitir/negar com negação por padrão**,
com regras de sessão com escopo (por ferramenta ou padrão de argumento),
aprovações agrupadas com restrição de argumentos em lista e um botão explícito de
**Auto-approve** (`⚡`) acionado por humanos por conversa (nunca em nível de
workspace nem elevado pelo modelo; e-mails externos para terceiros, aprovações
exclusivas do handler e ferramentas `critical_tool_no_session_approval` continuam
exigindo um cartão explícito). **Patrols** (`chat_patrol` — chats que checam em
uma programação recorrente ou temporizador único via Patrol Launchpad ou barra de
Patrol no chat) mantêm a transcrição do chat, os arquivos do workspace, o estado
Python e os conectores, pré-aprovam e-mails de resumo endereçados apenas ao dono
da conversa e retêm ações sensíveis não aprovadas em cartões de 24 horas que
retomam automaticamente o turno da patrulha assim que aprovadas
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)). Tarefas
em segundo plano sem interface permanecem fail-closed — isoladas da rede por
padrão e com verificador ao fim da execução
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). A fronteira de espaço de
endereços MCP fora do processo está ativa para servidores MCP do pacote,
ferramentas HTTP inline e clientes MCP hospedados por execução. Endpoints HTTP
explícitos de OAuth/conectores MCP remotos permanecem no código do plano de
controle do processo pai
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Uma ressalva
importante: os próprios servidores MCP do pacote no host *recebem* credenciais
intermediadas por design, portanto trate acesso de escrita ao pacote como acesso
de produção ([`SECURITY.md`](../../SECURITY.md)).

## Arquitetura em resumo

Um único processo `fleet` executa **chat interativo em tempo real** (transmitido
via SSE) e um **motor de agendamento** para tarefas recorrentes de agentes em
segundo plano — ambos conduzidos por **um** runtime de agentes unificado
(`internal/agentcore`), e ambos executando suas chamadas de ferramentas no
**mesmo** sandbox: Podman rootless no servidor por padrão ou pods efêmeros sob
`FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Padrões

O fleet é construído sobre protocolos abertos:

- **[MCP](https://modelcontextprotocol.io)** — o catálogo de conectores (stdio +
  HTTP), além de OAuth por usuário para servidores MCP hospedados
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** e
  **[Agent Plugins](https://agent-plugins.org)** — capacidades empacotadas
  carregadas de `skills/` e `plugins/` do pacote
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — chame o fleet como agente ou delegue para
  agentes A2A remotos. Desativado por padrão (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` permite que clientes
  ACP (Zed, JetBrains, Neovim, Emacs) conduzam turnos governados do fleet, e o
  Buzz via [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge),
  um adaptador separado que não faz parte do fleet ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — a API HTTP do orquestrador
  ([`docs/openapi.yaml`](../openapi.yaml)), gerada a partir do roteador e de um
  catálogo de rotas, com os tipos do app web gerados a partir dela; o CI falha em
  caso de divergência ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). As
  rotas de chat estão documentadas em [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## O pacote client-config: a propriedade intelectual dos seus agentes é portável

O fleet **não** traz conteúdo específico de clientes. Tudo o que define como seus
agentes se comportam fica em um **pacote client-config** — um repositório git
comum ou diretório de sua propriedade (`FLEET_CLIENT_CONFIG_DIR`), não dentro do
banco de dados ou do binário do fleet:

- **`manifest.yaml`** — identidade visual, padrões de modelo, catálogo MCP, política de ferramentas, bloco de sandbox
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — prompts base, perfis de agentes, playbooks
- **`skills/`** e **`plugins/`** — [Agent Skills e Agent Plugins](#padrões)
- **`mcp/`** — seus conectores MCP (+ `requirements.txt`)
- **`sandbox/Containerfile`** — a imagem exata na qual suas chamadas de ferramenta rodam

Esses arquivos codificam como o seu negócio realmente opera, por isso detê-los
por completo importa. Versionada e sobre protocolos abertos, sua configuração
viaja com você — faça fork por equipe, compartilhe entre organizações ou aponte
para outra plataforma compatível com MCP. Contrato:
[`config/default/README.md`](../../config/default/README.md).

Três formas de começar: **rodar sem pacote externo** (o pacote genérico no
próprio repositório — ótimo para uma primeira olhada), **fazer fork de um template
público** ([`example-config`](https://github.com/ElcanoTek/example-config) para
um único servidor,
[`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
para um cluster — equivalentes entre si, não pai e filho), ou **apontar para o
seu repositório privado** (o servidor precisa de um PAT granular somente leitura
para cloná-lo). `bootstrap --client-config <git-url[#sha-or-tag]|path>` configura
tudo; **fixe a referência em produção** — o pacote roda no host sob a identidade
do serviço ([`SECURITY.md`](../../SECURITY.md)), portanto toda alteração no
pacote deve ser uma ação deliberada do operador, não um pull silencioso.

## Desenvolvimento

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Para o fluxo completo de build e testes (as suítes Go com Postgres, o app web, as
suítes e2e em Playwright) e um mapa da árvore de diretórios, veja
[`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md) cobre o
caminho do clone até o primeiro turno.

### Executando uma tarefa localmente (`fleet task run`)

`fleet task run` executa **um único YAML de tarefa** até a conclusão localmente —
sem servidor, sem banco de dados — pelo **mesmo runtime governado** usado pelo
agendador em produção (incluindo sandbox e intermediação de credenciais). É um
ponto de entrada de depuração, não um segundo caminho de execução.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Veja [`docs/examples/local-task.yaml`](../examples/local-task.yaml) para o
esquema de tarefa (um espelho direto do formato de criação de tarefas agendadas).

## Implantação

O fleet roda como **um** único processo `fleet` em um **único host escalado
verticalmente**: o mesmo processo serve a interface web — uma SPA React compilada
no binário — e suas rotas `/api/*`, que chamam os backends de chat e do
orquestrador em processo ([ADR-0091](../adr/0091-go-serves-the-browser-tier.md));
o Caddy fica à frente com TLS e roteia a API pública `/v1` (além de `/api-info`,
o cartão de agente A2A, `/triggers/*` e `/webhooks/*`) diretamente para esses
backends. Host único é intencional — a recuperação de falhas usa leases de banco
de dados de proprietário único e o limite de workers é um semáforo por processo,
então o fleet escala migrando para uma máquina maior, não adicionando réplicas.

Em um servidor Fedora novo, uma linha — baixa a versão assinada mais recente,
verifica-a e executa o bootstrap interativo (serviço, interface web + domínio TLS, chave
OpenRouter, chave SSO, administradores):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

De forma desassistida, passe as flags de bootstrap diretamente:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Para automação, baixe primeiro para que um download falho falhe a etapa (um pipe
para `bash` retorna 0 em um download vazio) e redirecione stdin de `/dev/null`
para que um runner que aloque TTY não deixe o bootstrap aguardando um prompt:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

A partir daí use `fleet status`, `sudo fleet doctor` e `sudo fleet update` (o
checkout e os binários instalados pertencem ao root). Nota de design:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Guia completo de implantação** — dimensionamento de host, a stack web +
Caddy/TLS em um comando, o arquivo de ambiente e todas as opções:
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Usa Kubernetes?** O fleet também oferece um caminho de cluster de primeira
classe ([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): um
Helm chart (`deploy/helm/fleet`) para o plano de controle de réplica única, com
sandboxes de agentes rodando como **pods efêmeros** via
`FLEET_SANDBOX_BACKEND=kubernetes` — mesmo loop, mesmo modelo de segurança, uma
única troca de backend. Veja
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Operando o fleet

O ciclo de vida operacional é **bootstrap → update → status**, em um único
servidor. O servidor roda via `fleet serve`; todos os demais verbos compõem a CLI
operacional idempotente (cada um é um shell script em `scripts/` encapsulado por
um subcomando `fleet`). Cada serviço faz sua própria migração ao iniciar.

| Verbo | O que faz |
|---|---|
| `fleet bootstrap` | provisiona um servidor (Postgres, binário assinado da release, systemd, web + TLS opcional) — sem Go ou Node |
| `fleet update` | instala a release assinada mais recente: verifica, substitui atomicamente, reinicia, valida saúde e faz rollback automático em caso de falha |
| `fleet release rollback` | restaura o binário anterior (`fleet.prev`), reinicia e valida saúde |
| `fleet status` / `fleet diagnose` | relatório rápido de saúde / pacote de suporte anonimizado |
| `fleet doctor` | diagnostica **e repara** desvios no servidor (pacotes, pré-requisitos do podman, desvio de unidades; também visível somente leitura em Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | ciclo de vida do serviço |
| `fleet chat [--email you@org]` | TUI de terminal para o agente (token lido automaticamente no servidor) |
| `fleet backup` / `fleet restore` | recuperação de desastres ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | instala e habilita os timers diários do systemd de backup/manutenção em um servidor existente ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | identidade do build — release baseada em data + revisão, ex.: `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Manual operacional completo** — arquivo de ambiente, checkout do
client-config, cada verbo em detalhes, logs de processo e backup/restore:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Documentação

Referências aprofundadas ficam em [`docs/`](../) para que este README continue
sendo uma orientação, não um manual extenso:

| Documento | O que cobre |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Guia completo de implantação — dimensionamento de host, stack web + Caddy/TLS em um comando, opções |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Releases: baseadas em data (`vYYYY.MM.DD.N`), marcadas automaticamente a cada push verde em `main`, ninguém digita uma versão |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes como caminho de primeira classe — Helm chart, backend de sandbox `kubernetes` (sandboxes de agentes como pods efêmeros), guia com kind + checklist de produção |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Manual operacional — arquivo de ambiente, checkout do client-config, cada verbo do ciclo de vida |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Cada variável de ambiente — tipo, padrão, secreta ou não — gerada a partir do registro de configuração; `fleet config explain` mostra os valores de um servidor |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Mecânica do runtime de agentes — sandbox por turno, tetos, compactação, verificador, artefatos |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Runtimes OCI de sandbox — níveis de isolamento `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Recuperação de desastres — backup + restauração de ambos os armazenamentos |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Assinatura HMAC de webhooks · suíte de testes + camada de LLM simulado |
| [`docs/SCANNING.md`](../SCANNING.md) | A stack de varredura — qual scanner cuida de quê e o que realmente bloqueia um merge |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | A API HTTP como base de automação — chaves, disparo de jobs, consumo de saída estruturada |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | O catálogo de conectores — classes de confiança Bundled vs Third-party |
| [`docs/README.md`](../README.md) | Índice completo de documentação — cada nota de design, manual operacional e ADR, por pergunta |
| [`docs/adr/`](../adr/) | Registros de Decisões de Arquitetura (ADR) — o *porquê* por trás dos invariantes inegociáveis |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Como relatar uma vulnerabilidade · fluxo de contribuição + portões de CI |

## Desenvolvido pela Elcano (suporte comercial)

O fleet é desenvolvido pela **ElcanoTek**. Tudo neste repositório é a plataforma
completa sob licença MIT — não existe edição enterprise retida. O que um
**engajamento com a Elcano** acrescenta é o time que a construiu atuando dentro
da sua stack:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Tudo neste repositório é a plataforma fleet completa de código aberto; um engajamento com a Elcano acrescenta conectores MCP personalizados, integrações de dados, capacidades adicionais, engenharia alocada junto ao time, fluxos prontos para produção e suporte" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Engenharia alocada junto ao time.** Engenheiros da Elcano se integram à sua
  equipe, pegam os fluxos que o seu time já executa no chat e os tornam prontos
  para produção: agendados, monitorados, com orçamento definido e verificados.
- **Conectores MCP personalizados e integrações de dados.** Conectores sob medida
  para os sistemas onde o seu trabalho realmente acontece — construídos, com
  credenciais intermediadas e mantidos para a sua implantação.
- **Capacidades adicionais.** Agentes e serviços que a Elcano constrói e opera
  além deste repositório — agentes nativos de e-mail, ferramentas de
  monitoramento e análise e outros módulos específicos de domínio, empacotados no
  seu pacote client-config.
- **Implantação, suporte e operações.** Frotas colocadas no ar na sua
  infraestrutura e mantidas saudáveis — atualizações, imagens de sandbox e trocas
  de modelo validadas por avaliações antes de ir ao ar.

Engajamentos não encolhem o repositório: o trabalho específico de cada cliente
fica no seu próprio pacote de configuração, e as melhorias de plataforma vêm para
cá, em aberto.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Contribuição

Contribuições são bem-vindas — veja [`CONTRIBUTING.md`](../../CONTRIBUTING.md)
para o fluxo de build/testes, convenções de branch/PR e portões de CI. Leia
também o [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Para relatar um
problema de segurança de forma privada, consulte [`SECURITY.md`](../../SECURITY.md).

## Agradecimentos

O fleet se apoia em excelentes projetos de código aberto e padrões abertos. Nosso
agradecimento às equipes e comunidades por trás deles:

- **[Podman](https://github.com/containers/podman)** — contêineres rootless e sem
  daemon — o backend de sandbox padrão no qual toda chamada `bash`, `run_python`
  e de E/S de arquivos gerada por modelo é executada.
- **[Kata Containers](https://katacontainers.io)** e
  **[libkrun](https://github.com/containers/libkrun)** — os runtimes OCI por trás
  do nível opcional de isolamento por hipervisor do fleet: defina
  `sandbox.runtime` e cada contêiner de sandbox se torna uma microVM KVM dedicada
  com seu próprio kernel convidado, acoplando-se à mesma invocação do Podman sem
  alterações.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` é a imagem base do
  sandbox padrão, e acreditamos ser a base mais segura do mercado para essa
  função: uma imagem deliberadamente enxuta (menor superfície de ataque),
  sustentada por um dos pipelines de resposta a CVEs mais rápidos entre todas as
  distribuições, com toda a stack de dados Python instalada como **RPMs assinados
  do Fedora** em vez de `pip` em tempo de execução — uma única cadeia de
  suprimentos auditada, não mil tarballs do PyPI. O fleet acompanha a tag rolling
  para que cada rebuild no servidor incorpore os patches atuais, e varreduras com
  Grype mantêm essa afirmação verificável.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** e
  **[Agent Plugins](https://agent-plugins.org)** — os padrões abertos para
  ferramentas, capacidades empacotadas e os pacotes portáteis que as carregam. O
  fleet fala MCP (stdio + HTTP) por meio de um catálogo com intermediação de
  credenciais e carrega skills e plugins diretamente do pacote client-config.
- **[A2A](https://a2a-protocol.org)** e
  **[ACP](https://agentclientprotocol.com)** — as especificações abertas
  agente-para-agente e agente-para-cliente que o fleet usa para conversar com
  outros agentes e com os clientes nos quais as pessoas já trabalham.
- **[Charmbracelet](https://github.com/charmbracelet)** — o fleet utiliza a stack
  charm de ponta a ponta:
  **[Fantasy](https://github.com/charmbracelet/fantasy)** é o framework Go sob o
  loop de execução multi-provedor de agentes, e o cliente de terminal
  `fleet chat` é construído sobre
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** e
  **[Glamour](https://github.com/charmbracelet/glamour)** — com
  **[vhs](https://github.com/charmbracelet/vhs)** gravando a demo da TUI no
  README e **[freeze](https://github.com/charmbracelet/freeze)** renderizando
  suas capturas estáticas.
- **[OpenRouter](https://openrouter.ai)** — roteamento de modelos unificado e
  agnóstico a provedor que sustenta o design do fleet de «qualquer modelo, o
  certo para cada tarefa».

## Licença

O fleet é distribuído sob a [Licença MIT](../../LICENSE).

A interface web incorpora arquivos do **sistema de design Flag** — Copyright (c)
2026 ElcanoTek, Inc. — MIT, listados com seus hashes em
[`flag.lock`](../../flag.lock); o texto da licença acompanha os arquivos em
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). Suas fontes mantêm
suas próprias licenças (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream Vera),
que acompanham os arquivos de fonte em `web/src/app/fonts/`.

Ícones: alguns glifos em `core-icons.svg` do Flag são baseados no Lucide
(https://lucide.dev), Licença ISC — o aviso completo é mantido no topo do sprite
incorporado (`web/public/icons/core-icons.svg`).
