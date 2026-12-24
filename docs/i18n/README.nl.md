# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | **Nederlands** | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Een veelzijdige agent-vloot die je zelf draait — elk model, in een sandbox,
binnen een budget, gekoppeld aan je data.**

fleet is de manier waarop een hele afdeling AI-agents invoert zonder slapeloze
nachten: lokale uitvoering in een sandbox, elke beurt gemeten tegen een budget,
elke inloggegevensset server-side bewaard en elke werkende configuratie onder
versiebeheer zodat die morgen opnieuw werkt — voor de volgende collega, volgens een
schema. Onder MIT-licentie, op je eigen infrastructuur: jouw rekenkracht, jouw
data, jouw kennis. Je bent eigenaar van de productiemiddelen.

## Bekijk het in actie

Eén verhaal, vier oppervlakken: **bespreek het in Chat, stel Patrols in die op
schema inchecken, draai headless Background tasks en bestuur dezelfde vloot vanuit
je terminal.** Deze geautomatiseerde screenshots tonen de meegeleverde webapp en
terminalclient op basis van deterministische fixtures
([hoe ze worden gegenereerd](../generating-demo-gif.md)).

**Chat — bespreek het en plan het werk** _(geautomatiseerde screenshot)_

![Fleet chat-UI — een klantkickoffplan van zes weken met eigenaren en omzetberekening](../screenshots/web/chat.png)

**Patrols — chats die op schema inchecken** _(geautomatiseerde screenshot)_

![Fleet Patrols — een terugkerende patrol in chat die de voortgang van deals en uitgaven op werkdagen controleert](../screenshots/web/patrols.png)

**Background tasks — draaien headless, zonder chat** _(geautomatiseerde screenshot)_

![Fleet Background tasks — agent-slots, taakaantallen, wachtende timers en geplande runs](../screenshots/web/orchestrator.png)

**Terminalchat (`fleet chat`) — dezelfde vloot, vanuit je shell** _(geautomatiseerde screenshot)_

![Fleet terminalchat — triage van een mislukte geplande taak weergegeven in de TUI](../screenshots/tui/chat.png)

Meer: [alle geautomatiseerde screenshots](../screenshots/).

## Inhoud

- [Bekijk het in actie](#bekijk-het-in-actie) · [Waarom fleet](#waarom-fleet) · [Compleet uitgerust](#compleet-uitgerust) · [Gebouwd voor vertrouwen](#gebouwd-voor-vertrouwen-beheerste-controleerbare-delegatie) · [Architectuur in één oogopslag](#architectuur-in-één-oogopslag) · [Standaarden](#standaarden)
- [De client-config-bundel](#de-client-config-bundel-het-intellectueel-eigendom-van-je-agents-is-draagbaar) · [Ontwikkeling](#ontwikkeling) · [Implementatie](#implementatie) · [fleet beheren](#fleet-beheren) · [Documentatie](#documentatie)
- [Gebouwd door Elcano](#gebouwd-door-elcano-commerciële-ondersteuning) · [Bijdragen](#bijdragen) · [Dankbetuigingen](#dankbetuigingen) · [Licentie](#licentie)

## Waarom fleet

Als je team steeds teruggrijpt op dezelfde agent-recepten — dezelfde prompts,
dezelfde gekoppelde tools, dezelfde vangrails — dan is fleet de plek om ze te
standaardiseren.

- **Elk model.** fleet draait zijn eigen native agent-loop en laat je **per taak het
  beste model** kiezen in plaats van vast te zitten aan één leverancier. Jij
  bepaalt **op modellaag** wie je data ziet — taak voor taak — en je kunt morgen
  van gedachten veranderen.

- **Standaard in een sandbox.** Door het model geschreven lokale uitvoering — bash,
  Python en bestands-I/O — draait in een sandbox: standaard rootless Podman, of een
  tijdelijke Kubernetes-pod. Er is **geen sluiproute omheen**. MCP-aanroepen zijn
  een gedocumenteerde uitzondering via een host-side broker, uitgevoerd door een
  apart brokersubproces, zodat inloggegevens nooit de sandbox of de modelcontext
  bereiken ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Twee isolatieniveaus, één configuratieregel.** Stel `sandbox.runtime: kata` (of
  `libkrun`) in en elke sandboxcontainer wordt een **toegewijde KVM-microVM** (één
  per beurt / geplande run / persistente REPL-conversatie) — ontsnappen vereist nu
  een hypervisor-CVE in plaats van een container-breakout; fail-closed preflight
  bij het opstarten. [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Kosten onder controle.** **Plafonds** per beurt voor kosten en tokens, een
  iteratielimiet en een time-out — afgedwongen, niet vrijblijvend. Een op hol
  geslagen loop kost één afgeknotte beurt, geen open rekening.

- **Gekoppeld aan je data.** fleet spreekt [MCP](#standaarden): een
  connectorcatalogus per deployment met host-side bemiddelde
  multi-accountcredentials, toolselectie per taak en hosted-MCP-koppelingen per
  gebruiker.

- **Je configuraties, verpakt.** Persona's, playbooks, skills, connectors, branding
  en standaardmodellen staan in een geversioneerde **client-config-bundel** (zie
  hieronder) — één keer standaardiseren, overal hergebruiken.

- **MIT-gelicentieerd en observeerbaar.** Gestructureerde observer-events voor elke
  beurt — elke tool-aanroep, elk resultaat, aantal tokens en kosten — zodat je
  altijd weet wat een agent heeft gedaan en wat het heeft gekost.

## Compleet uitgerust

fleet is vanaf dag één inzetbaar — de platformonderdelen die je anders zelf zou
moeten samenstellen zitten al in het pakket, getest en bestuurd door dezelfde kern:

- **Een MCP-connectorbibliotheek met twee vertrouwensklassen.** De connectors uit
  je eigen bundel draaien als vaste host-side brokeroperaties (geen door het model
  gegenereerde sandboxcode), en een gecureerde directory van **honderden
  geverifieerde, door leveranciers gehoste MCP-servers** (GitHub, Google, Notion,
  Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) is één OAuth-klik verwijderd
  — elk expliciet voorzien van een badge *Bundled* vs *Third-party* zodat
  gebruikers weten waarvoor ze kiezen ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)).
  Inline `http_tools` dekken de gevallen "roep gewoon dit REST-endpoint aan" zonder
  een MCP-subproces.
- **Een echte scheduler, geen cron-wrapper.** Prioriteitswachtrijen met
  anti-starvation, herpogingen alleen bij tijdelijke fouten met backoff,
  SLA-bewaking, dead-letter + replay, sandboxlimieten per taak, gestructureerde
  JSON-uitvoer (`output_schema`), live SSE-runstreams, batch/import/export en een
  overzicht van aankomende runs. Elke instelling en standaardwaarde:
  [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Automatiseringslaag voor je eigen ecosysteem.** Getypte API-sleutels + een
  OpenAPI-gespecificeerde HTTP API om beheerste agent-jobs in de wachtrij te zetten
  en uit te lezen vanuit CI, cron, bots of andere taken
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)); inkomende
  HMAC-webhooks en e-mailtriggers om werk te starten; uitgaande ondertekende
  webhook-, e-mail- en browserpushmeldingen wanneer het klaar is.
- **Geheugen dat je kunt vertrouwen.** Getypeerd gebruikersgeheugen met herkomst,
  schrijfacties pas na goedkeuring, levenscyclus voor vastpinnen/uitfaseren en door
  mensen bevestigde vervanging ([`docs/MEMORY.md`](../MEMORY.md)).
- **Teamoppervlakken.** Projecten/ruimtes met gedeelde instructies + gecureerde
  connectors + gedeeld geheugen, team-RBAC, alleen-lezen deellinks, vertakken van
  gesprekken en gesprekslabels.
- **Kwaliteitspoorten voor je agents.** Een optionele verifier aan het einde van een
  run die het werk van een geplande run opnieuw toetst aan de opdracht voordat de
  run als geslaagd telt (actief zodra een fallback- of verifier-model is
  geconfigureerd, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)); foutanalyse per
  run; optionele PII-redactie.
- **Drie manieren van werken, plus een terminalclient.** **Chat** (*Bespreek het*),
  **Patrols** (*Chats die op schema inchecken* via het begeleide Patrol Launchpad
  of `chat_patrol`), **Background tasks** (*Draaien zonder chat*) en een volledige
  terminalclient (`fleet chat`) — allemaal dunne weergaven boven dezelfde beheerste
  API.
- **18 ingebouwde interfacetalen, inclusief volledige RTL-ondersteuning.** De
  web-UI wordt gelokaliseerd geleverd in 18 talen — Engels, Spaans, Portugees,
  Duits, Frans, Italiaans, Nederlands, Pools, Turks, Russisch, Oekraïens, Hindi,
  Bengaals, Vereenvoudigd Chinees, Japans, Koreaans, Arabisch en Hebreeuws — met
  volledige ondersteuning voor rechts-naar-links (RTL) voor Arabisch en Hebreeuws
  direct uit de doos.

## Gebouwd voor vertrouwen: beheerste, controleerbare delegatie

Het lastige deel van agent-adoptie is niet langer technisch — de echte drempels
zijn menselijk: *werkt het, kan ik het vertrouwen en durf ik de controle uit handen
te geven?* fleet verdient elk "ja" met techniek, niet met beloftes: sandboxes,
budgetten, goedkeuringen en controleerbare verslagen.

**Kan het de klus klaren — reproduceerbaar?** De volledige agent-configuratie —
prompts, persona's, playbooks, skills, connectors, standaardmodellen — is een
**geversioneerde bundel** (een gewone git-repo), zodat de opstelling die werkte de
volgende keer opnieuw draait, voor de volgende persoon, volgens schema. Elke beurt
streamt gestructureerde **observer-events** (elke tool-aanroep, elk resultaat,
tokens, kosten), zodat je werk beoordeelt op de volledige trace, niet alleen op het
eindantwoord.

**Kan ik het deze taak toevertrouwen?** Limieten die daadwerkelijk ingrijpen —
kostenplafond, tokenplafond, iteratielimiet, time-out — en een blijvend
auditspoor per beurt. fleet beheert de uitvoering van begin tot eind: er is geen
zelfstandig uitvoerende agent die het alleen van buitenaf kan observeren, dus het
log legt vast wat er echt is uitgevoerd.

**Voel ik me op mijn gemak om de controle over te dragen?** De agent heeft geen
directe macht: elke door het model gegenereerde lokale tool-aanroep loopt via de
sandbox onder hostbeleid (optioneel een KVM-microVM), inloggegevens blijven
host-side, gevoelige acties tonen een **default-deny toestaan/weigeren-kaart** met
afgebakende sessieregels (op tool of argumentpatroon), gegroepeerde goedkeuringen
met inperking van lijstargumenten en een expliciete, door een mens bediende
**Auto-approve**-schakelaar (`⚡`) per gesprek (nooit workspace-breed en nooit door
het model te verhogen; uitgaande e-mail naar derden, goedkeuringen die alleen via
een handler lopen en `critical_tool_no_session_approval`-tools vereisen nog steeds
een expliciete kaart). **Patrols** (`chat_patrol` — chats die inchecken volgens een
terugkerend schema of eenmalige timer via het Patrol Launchpad of de Patrol-balk in
de chat) behouden het gesprekstranscript, workspace-bestanden, Python-status en
connectors, keuren samenvattingsmails die uitsluitend aan de gesprekseigenaar zijn
gericht vooraf goed en parkeren niet-goedgekeurde gevoelige acties op 24-uurskaarten
die de patrol-beurt automatisch hervatten zodra ze zijn goedgekeurd
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)).
Headless background tasks blijven fail-closed — standaard netwerkgeïsoleerd met een
verifier aan het einde van de run
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). De out-of-process
MCP-adresruimtegrens is actief voor bundel-MCP-servers, inline HTTP-tools en
gehoste MCP-clients per run. Expliciete HTTP-endpoints voor remote-MCP OAuth en
connectors blijven control-plane-code in het bovenliggende proces
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Eén belangrijk
aandachtspunt: de eigen host-side MCP-servers van de bundel *ontvangen* bewust
bemiddelde credentials, dus behandel schrijftoegang tot de bundel als
productietoegang ([`SECURITY.md`](../../SECURITY.md)).

## Architectuur in één oogopslag

Eén enkel `fleet`-proces draait zowel **interactieve realtime chat** (gestreamd via
SSE) als een **planningengine** voor terugkerende achtergrondtaken van agents —
beide aangedreven door **één** uniforme agent-runtime (`internal/agentcore`), en
beide voeren hun tool-aanroepen uit in **dezelfde** sandbox: standaard rootless
Podman op de server, of tijdelijke pods onder `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standaarden

fleet is gebouwd op open protocollen:

- **[MCP](https://modelcontextprotocol.io)** — de connectorcatalogus (stdio +
  HTTP), plus OAuth per gebruiker naar gehoste MCP-servers
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** en
  **[Agent Plugins](https://agent-plugins.org)** — verpakte vaardigheden geladen
  uit `skills/` en `plugins/` van de bundel
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — roep fleet aan als agent, of delegeer naar
  externe A2A-agents. Standaard uitgeschakeld (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — met `fleet acp` kunnen ACP-clients
  (Zed, JetBrains, Neovim, Emacs) beheerste fleet-beurten aansturen, en Buzz via
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), een aparte
  adapter die geen deel uitmaakt van fleet ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — de orchestrator HTTP API
  ([`docs/openapi.yaml`](../openapi.yaml)), gegenereerd vanuit de router en een
  routecatalogus, waaruit ook de types van de webapp worden gegenereerd; CI faalt
  bij afwijking ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). De chatroutes
  zijn gedocumenteerd in [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## De client-config-bundel: het intellectueel eigendom van je agents is draagbaar

fleet bevat **geen** klantspecifieke inhoud. Alles wat bepaalt hoe je agents zich
gedragen staat in een **client-config-bundel** — een gewone git-repo of map die van
jou is (`FLEET_CLIENT_CONFIG_DIR`), niet in de database of het binaire bestand van
fleet:

- **`manifest.yaml`** — branding, standaardmodellen, de MCP-catalogus, toolbeleid, sandboxblok
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — basisprompts, agentprofielen, playbooks
- **`skills/`** en **`plugins/`** — [Agent Skills en Agent Plugins](#standaarden)
- **`mcp/`** — je MCP-connectors (+ `requirements.txt`)
- **`sandbox/Containerfile`** — de exacte image waarin je tool-aanroepen draaien

Deze bestanden leggen vast hoe jouw organisatie echt werkt, dus volledig eigendom
doet ertoe. Onder versiebeheer en gebouwd op open protocollen reist je opstelling
met je mee — fork haar per team, deel haar tussen organisaties of koppel haar aan
een ander MCP-compatibel platform. Contract:
[`config/default/README.md`](../../config/default/README.md).

Drie manieren om te starten: **kaal draaien** (de generieke bundel in de repo —
fijn voor een eerste indruk), **een publiek sjabloon forken**
([`example-config`](https://github.com/ElcanoTek/example-config) voor één server,
[`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
voor een cluster — gelijkwaardige sjablonen, geen ouder en kind) of **verwijzen
naar je eigen privérepo** (de server heeft een alleen-lezen fine-grained PAT nodig
om te klonen). `bootstrap --client-config <git-url[#sha-or-tag]|path>` richt het
in; **pin de ref in productie** — de bundel draait host-side onder de
service-identiteit ([`SECURITY.md`](../../SECURITY.md)), dus een bundelwijziging
moet een bewuste actie van de beheerder zijn, geen stille pull.

## Ontwikkeling

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Voor de volledige build- en testworkflow (de op Postgres gebaseerde Go-suites, de
webapp, de Playwright e2e-suites) en een kaart van de mappenstructuur, zie
[`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md) beschrijft
het pad van klonen tot de eerste beurt.

### Eén taak lokaal uitvoeren (`fleet task run`)

`fleet task run` voert één **enkele taak-YAML** lokaal volledig uit — zonder server,
zonder database — via **dezelfde beheerste runtime** die de productiescheduler
gebruikt (inclusief sandbox en credential-bemiddeling). Een debug-ingang, geen
tweede uitvoeringspad.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Zie [`docs/examples/local-task.yaml`](../examples/local-task.yaml) voor het
taakschema (een dunne afspiegeling van de aanmaakstructuur voor geplande taken).

## Implementatie

fleet draait als **één** `fleet`-proces op **één verticaal geschaalde host**:
hetzelfde proces bedient de web-UI — een React SPA die in het binaire bestand is
gecompileerd — en zijn `/api/*`-routes, die de chat- en orchestrator-backends
in-process aanroepen ([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy
staat ervoor met TLS en routeert de publieke `/v1` API (plus `/api-info`, de A2A
agent card, `/triggers/*` en `/webhooks/*`) rechtstreeks naar die backends.
Single-host is een bewuste ontwerpkeuze — crashherstel gebruikt DB-leases met één
eigenaar en het worker-plafond is een semafoor per proces, dus fleet schaalt door
naar een zwaardere machine te gaan, niet door meer replica's.

Op een verse Fedora-machine volstaat één regel — deze downloadt de nieuwste
ondertekende release, controleert die en start de interactieve bootstrap (service, web-UI + TLS-domein,
OpenRouter-sleutel, SSO-sleutel, beheerders):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

Voor installatie zonder tussenkomst geef je bootstrap-flags mee:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Download het script voor automatisering eerst, zodat een mislukte download een
mislukte stap oplevert (een pipe naar `bash` sluit met 0 af bij een lege download),
en stuur stdin vanuit `/dev/null` zodat een runner met TTY de bootstrap niet op een
prompt laat wachten:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Gebruik daarna `fleet status`, `sudo fleet doctor` en `sudo fleet update` (de
checkout en geïnstalleerde binaries zijn eigendom van root). Ontwerpnotitie:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Volledige implementatiegids** — host-sizing, de één-commando web + Caddy/TLS-stack,
het env-bestand en elke optie: **[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Kubernetes-omgeving?** fleet levert ook een volwaardig clusterpad
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): een Helm-chart
(`deploy/helm/fleet`) voor het single-replica control plane, waarbij
agent-sandboxes draaien als **tijdelijke pods** via
`FLEET_SANDBOX_BACKEND=kubernetes` — dezelfde loop, hetzelfde beveiligingsmodel,
één backend-schakelaar. Zie
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## fleet beheren

De beheerlevenscyclus is **bootstrap → update → status**, op één machine. De server
draait via `fleet serve`; elk ander commando is de idempotente beheer-CLI (elk een
shellscript uit `scripts/` verpakt in een `fleet`-subcommando). Elke service voert
bij het opstarten zelf migraties uit.

| Commando | Wat het doet |
|---|---|
| `fleet bootstrap` | richt een machine in (Postgres, de ondertekende release-binary, systemd, optioneel web + TLS) — geen Go of Node nodig |
| `fleet update` | installeert de nieuwste ondertekende release: verifiëren, atomisch wisselen, herstarten, health-gate, automatische rollback bij fout |
| `fleet release rollback` | zet de vorige binary (`fleet.prev`) terug, herstart, health-gate |
| `fleet status` / `fleet diagnose` | snel gezondheidsrapport / geanonimiseerde supportbundel |
| `fleet doctor` | diagnosticeert **en herstelt** drift op machineniveau (pakketten, podman-vereisten, unit-drift; ook alleen-lezen zichtbaar in Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | levenscyclus van de service |
| `fleet chat [--email you@org]` | terminal-TUI voor de agent (token wordt automatisch op de machine gelezen) |
| `fleet backup` / `fleet restore` | noodherstel ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | installeert en activeert de dagelijkse systemd-timers voor back-up en onderhoud op een bestaande machine ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | de build-identiteit — release op datum + revisie, bijv. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Volledig beheerhandboek** — het env-bestand, de client-config-checkout, elk
commando in detail, proceslogs en back-up/herstel:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Documentatie

Diepgaande referentiedocumentatie staat in [`docs/`](../) zodat deze README een
oriëntatie blijft en geen handboek wordt:

| Document | Wat het behandelt |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Volledige implementatiegids — host-sizing, de één-commando web + Caddy/TLS-stack, opties |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Releases: op datum gebaseerd (`vYYYY.MM.DD.N`), automatisch getagd bij elke groene push naar `main`, niemand typt een versie |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes als volwaardig pad — de Helm-chart, de `kubernetes`-sandboxbackend (agent-sandboxes als tijdelijke pods), kind-walkthrough + productiechecklist |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Beheerhandboek — het env-bestand, de client-config-checkout, elk levenscycluscommando |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Elke omgevingsvariabele — type, standaardwaarde, geheim of niet — gegenereerd uit het configuratieregister; `fleet config explain` toont de waarden van een machine |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Werking van de agent-runtime — sandbox per beurt, plafonds, compactie, verifier, artefacten |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Sandbox OCI-runtimes — `runc` / Kata / libkrun isolatieniveaus |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Noodherstel — back-up + herstel van beide stores |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | HMAC-ondertekening van webhooks · de testsuite + fake-LLM-koppeling |
| [`docs/SCANNING.md`](../SCANNING.md) | De scanningstack — welke scanner wat bewaakt en wat daadwerkelijk een merge blokkeert |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | De HTTP API als automatiseringslaag — sleutels, jobs starten, gestructureerde uitvoer verwerken |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | De connectorcatalogus — bundled vs third-party vertrouwensklassen |
| [`docs/README.md`](../README.md) | De volledige documentatie-index — elke ontwerpnotitie, elk handboek en elke ADR, geordend op vraag |
| [`docs/adr/`](../adr/) | Architecture Decision Records — het *waarom* achter de niet-onderhandelbare invarianten |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Een kwetsbaarheid melden · bijdragersworkflow + CI-poorten |

## Gebouwd door Elcano (commerciële ondersteuning)

fleet is gebouwd door **ElcanoTek**. Alles in deze repository is het volledige
platform onder MIT-licentie — er is geen achtergehouden enterprise-editie. Wat een
**samenwerking met Elcano** toevoegt is het team dat het bouwde, rechtstreeks in
jouw stack:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Alles in deze repo is het volledige open-source fleet-platform; een samenwerking met Elcano voegt op maat gemaakte MCP-connectors, data-integraties, aanvullende mogelijkheden, forward-deployed engineering, productierijpe workflows en ondersteuning toe" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Forward-deployed engineering.** Elcano-engineers werken samen met je team,
  nemen de workflows over die je medewerkers al in chat gebruiken en maken ze
  productierijp: gepland, gemonitord, gebudgetteerd en geverifieerd.
- **Op maat gemaakte MCP-connectors & data-integraties.** Maatwerkconnectors naar
  de systemen waarin je werk daadwerkelijk plaatsvindt — gebouwd, met bemiddelde
  credentials en onderhouden voor jouw deployment.
- **Aanvullende mogelijkheden.** Agents en services die Elcano buiten deze repo
  bouwt en beheert — e-mailnative agents, monitoring- en analysetools en andere
  domeinspecifieke onderdelen, verpakt in je client-config-bundel.
- **Implementatie, ondersteuning & beheer.** Vloten opgezet op jouw infrastructuur
  en gezond gehouden — upgrades, sandbox-images en modelwijzigingen worden vóór
  uitrol getoetst met evals.

Samenwerkingen verkleinen de repo niet: klantspecifiek werk leeft in de eigen
config-bundel van elke klant, en platformverbeteringen landen hier, in het openbaar.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Bijdragen

Bijdragen zijn welkom — zie [`CONTRIBUTING.md`](../../CONTRIBUTING.md) voor de
build-/testworkflow, branch-/PR-conventies en CI-poorten. Lees ook
[`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Om een beveiligingsprobleem
vertrouwelijk te melden, zie [`SECURITY.md`](../../SECURITY.md).

## Dankbetuigingen

fleet staat op de schouders van uitstekende open-sourceprojecten en open
standaarden. Onze dank gaat uit naar de teams en gemeenschappen erachter:

- **[Podman](https://github.com/containers/podman)** — rootless containers zonder
  daemon — de standaard sandbox-backend waarin elke door het model geschreven
  `bash`-, `run_python`- en bestands-I/O-aanroep draait.
- **[Kata Containers](https://katacontainers.io)** en
  **[libkrun](https://github.com/containers/libkrun)** — de OCI-runtimes achter de
  optionele hypervisor-isolatielaag van fleet: stel `sandbox.runtime` in en elke
  sandboxcontainer wordt een toegewijde KVM-microVM met eigen guest-kernel, zonder
  enige wijziging in dezelfde Podman-aanroep.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` is de basisimage voor
  de standaard sandbox en volgens ons de veiligste basis voor deze taak: een bewust
  kleine image (kleiner aanvalsoppervlak), ondersteund door een van de snelste
  CVE-responspipelines onder alle distributies, waarbij de volledige
  Python-datastack wordt geïnstalleerd als **ondertekende Fedora-RPM's** in plaats
  van `pip` tijdens runtime — één gecontroleerde toeleveringsketen in plaats van
  duizend PyPI-tarballs. fleet volgt de rolling tag zodat elke rebuild op de
  machine actuele patches meeneemt, en Grype-scans houden die belofte eerlijk.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** en
  **[Agent Plugins](https://agent-plugins.org)** — de open standaarden voor tools,
  verpakte vaardigheden en de draagbare bundels die ze meenemen. fleet spreekt MCP
  (stdio + HTTP) via een catalogus met credential-bemiddeling en laadt skills en
  plugins rechtstreeks uit de client-config-bundel.
- **[A2A](https://a2a-protocol.org)** en
  **[ACP](https://agentclientprotocol.com)** — de open agent-to-agent- en
  agent-client-specificaties die fleet gebruikt om met andere agents te praten en
  met de clients waarin mensen al werken.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet leunt van begin tot
  eind op de charm-stack: **[Fantasy](https://github.com/charmbracelet/fantasy)**
  is het Go-framework onder de multi-provider agent-runloop, en de terminalclient
  `fleet chat` is gebouwd op
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** en
  **[Glamour](https://github.com/charmbracelet/glamour)** — met
  **[vhs](https://github.com/charmbracelet/vhs)** voor het opnemen van de TUI-demo
  in de README en **[freeze](https://github.com/charmbracelet/freeze)** voor het
  renderen van de statische screenshots.
- **[OpenRouter](https://openrouter.ai)** — uniforme, provider-agnostische
  modelrouting die het "elk model, het juiste per taak"-ontwerp van fleet ondersteunt.

## Licentie

fleet wordt uitgebracht onder de [MIT-licentie](../../LICENSE).

De web-UI bevat bestanden uit het **Flag-ontwerpsysteem** — Copyright (c) 2026
ElcanoTek, Inc. — MIT, vermeld met hun hashes in [`flag.lock`](../../flag.lock); de
licentietekst wordt ernaast meegeleverd als
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). De lettertypen
behouden hun eigen licenties (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream
Vera), die bij de lettertypebestanden onder `web/src/app/fonts/` zitten.

Iconen: sommige glyphs in Flag's `core-icons.svg` zijn gebaseerd op Lucide
(https://lucide.dev), ISC-licentie — de volledige kennisgeving staat behouden boven
aan de meegeleverde sprite (`web/public/icons/core-icons.svg`).
