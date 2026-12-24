# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | **Italiano** | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Una flotta di agenti generici che gestisci in autonomia — qualsiasi modello, in
una sandbox, entro un budget, connessa ai tuoi dati.**

fleet è il modo in cui un intero reparto adotta agenti AI senza perdere il sonno:
esecuzione locale in sandbox, ogni turno misurato rispetto a un budget, ogni
credenziale custodita lato server e ogni configurazione funzionante versionata così
da funzionare di nuovo domani — per la persona successiva, secondo una pianificazione.
Con licenza MIT, sulla tua infrastruttura: la tua capacità di calcolo, i tuoi dati,
il tuo know-how. Possiedi i mezzi di produzione.

## Vedilo in azione

Una sola storia, quattro superfici: **discutilo in Chat, imposta i Patrol che
controllano a scadenza programmata, esegui Background tasks headless e guida la
stessa flotta dal terminale.** Questi screenshot automatizzati mostrano l'app web
e il client da terminale distribuiti contro fixture deterministiche
([come vengono generati](../generating-demo-gif.md)).

**Chat — discutilo e pianifica il lavoro** _(screenshot automatizzato)_

![Interfaccia chat di Fleet — piano di avvio cliente di sei settimane con responsabili e calcolo dei ricavi](../screenshots/web/chat.png)

**Patrols — chat che effettuano controlli a scadenza programmata** _(screenshot automatizzato)_

![Fleet Patrols — un patrol ricorrente in chat che verifica l'andamento delle trattative e la spesa nei giorni feriali](../screenshots/web/patrols.png)

**Background tasks — esecuzione headless, senza chat** _(screenshot automatizzato)_

![Fleet Background tasks — slot degli agenti, conteggi dei task, timer in attesa ed esecuzioni pianificate](../screenshots/web/orchestrator.png)

**Chat da terminale (`fleet chat`) — la stessa flotta, dalla tua shell** _(screenshot automatizzato)_

![Chat da terminale di Fleet — triage di un errore in un task pianificato mostrato nella TUI](../screenshots/tui/chat.png)

Altro: [tutti gli screenshot automatizzati](../screenshots/).

## Indice

- [Vedilo in azione](#vedilo-in-azione) · [Perché fleet](#perché-fleet) · [Tutto incluso](#tutto-incluso) · [Progettato per la fiducia](#progettato-per-la-fiducia-delega-governata-e-verificabile) · [Architettura in sintesi](#architettura-in-sintesi) · [Standard](#standard)
- [Il bundle client-config](#il-bundle-client-config-la-proprietà-intellettuale-dei-tuoi-agenti-è-portabile) · [Sviluppo](#sviluppo) · [Distribuzione](#distribuzione) · [Gestione operativa di fleet](#gestione-operativa-di-fleet) · [Documentazione](#documentazione)
- [Creato da Elcano](#creato-da-elcano-supporto-commerciale) · [Contribuire](#contribuire) · [Ringraziamenti](#ringraziamenti) · [Licenza](#licenza)

## Perché fleet

Se il tuo team ricorre continuamente alle stesse ricette per gli agenti — gli
stessi prompt, gli stessi strumenti connessi, le stesse barriere di sicurezza —
fleet è il posto giusto per standardizzarle.

- **Qualsiasi modello.** fleet esegue il proprio ciclo di agenti nativo e ti
  permette di scegliere il **modello migliore per ogni task** invece di vincolarti
  a un solo fornitore. Decidi tu, **a livello di modello**, chi vede i tuoi dati —
  task per task — e puoi cambiare idea domani.

- **In sandbox per impostazione predefinita.** L'esecuzione locale generata dal
  modello — bash, Python e I/O su file — avviene in una sandbox: Podman rootless
  per impostazione predefinita oppure un pod Kubernetes effimero. **Non esistono
  scorciatoie per aggirarla.** Le chiamate MCP sono un'eccezione documentata
  gestita da un broker lato host, eseguite da un sottoprocesso broker dedicato,
  così che le credenziali non entrino mai nella sandbox né nel contesto del modello
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Due livelli di isolamento, una sola riga di configurazione.** Imposta
  `sandbox.runtime: kata` (o `libkrun`) e ogni container sandbox diventa una
  **microVM KVM dedicata** (una per turno / esecuzione pianificata / conversazione
  REPL persistente): per evadere serve ora una CVE dell'hypervisor, non un
  container breakout; controllo preliminare fail-closed all'avvio.
  [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Costi sotto controllo.** **Tetti** per turno su costi e token, limite di
  iterazioni e timeout — applicati rigorosamente, non puramente indicativi. Un
  ciclo fuori controllo costa un turno con tetto massimo, non una fattura senza
  limiti.

- **Connesso ai tuoi dati.** fleet parla [MCP](#standard): un catalogo di
  connettori per singola distribuzione con credenziali multi-account intermediate
  lato host, selezione degli strumenti per singolo task e connessioni MCP ospitate
  per singolo utente.

- **Le tue configurazioni, impacchettate.** Persona, playbook, skill, connettori,
  branding e impostazioni predefinite dei modelli risiedono in un **bundle
  client-config** versionato (vedi sotto): standardizza una volta, riutilizza
  ovunque.

- **Licenza MIT e osservabilità completa.** Eventi observer strutturati per ogni
  turno — ogni chiamata a strumento, risultato, conteggio token e costo — così sai
  sempre cosa ha fatto un agente e quanto è costato.

## Tutto incluso

fleet è utilizzabile fin dal primo giorno: i componenti di piattaforma che
altrimenti dovresti assemblare da solo sono già inclusi, testati e governati dallo
stesso nucleo:

- **Una libreria di connettori MCP con due classi di fiducia.** I connettori del
  tuo bundle girano come operazioni fisse del broker lato host (non come codice
  generato dal modello nella sandbox), mentre una directory curata di **centinaia
  di server MCP verificati ospitati dai fornitori** (GitHub, Google, Notion, Slack,
  Stripe, X, OpenRouter, Hugging Face, AWS, …) è a un clic OAuth di distanza —
  ciascuno contrassegnato esplicitamente come *Bundled* o *Third-party* affinché
  gli utenti sappiano esattamente a cosa stanno aderendo
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Gli `http_tools` inline coprono i
  casi "chiama semplicemente questo endpoint REST" senza un sottoprocesso MCP.
- **Un vero scheduler, non un wrapper di cron.** Code con priorità e protezione
  dalla starvation, tentativi ripetuti solo per errori transitori con backoff,
  monitoraggio SLA, dead-letter + replay, limiti sandbox per singolo task, output
  JSON strutturato (`output_schema`), stream SSE live delle esecuzioni,
  batch/import/export e una vista delle esecuzioni imminenti. Ogni parametro e
  valore predefinito: [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Superficie di automazione per il tuo ecosistema.** Chiavi API tipizzate e una
  HTTP API con specifica OpenAPI per accodare e consumare job di agenti governati
  da CI, cron, bot o altri task ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md));
  webhook HMAC in ingresso e trigger email per avviare attività; notifiche in
  uscita via webhook firmati, email o push del browser al completamento.
- **Memoria affidabile.** Memoria utente tipizzata e con tracciabilità della
  provenienza, scritture subordinate ad approvazione, ciclo di vita pin/retire e
  sostituzione confermata da un umano ([`docs/MEMORY.md`](../MEMORY.md)).
- **Superfici per il team.** Progetti/spazi con istruzioni condivise + connettori
  selezionati + memoria condivisa, RBAC di team, link di condivisione in sola
  lettura, branching delle conversazioni ed etichette per conversazione.
- **Gate di qualità per i tuoi agenti.** Un verificatore opzionale di fine
  esecuzione che ricontrolla il lavoro di un'esecuzione pianificata rispetto al suo
  task prima che venga considerata riuscita (attivo quando è configurato un modello
  di fallback o verificatore, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md));
  analisi degli errori per esecuzione; oscuramento opzionale dei dati PII.
- **Tre modalità di lavoro, più un client da terminale.** **Chat** (*Discutilo*),
  **Patrols** (*Chat che controllano a scadenza programmata* tramite il Patrol
  Launchpad guidato o `chat_patrol`), **Background tasks** (*Esecuzioni senza
  chat*) e un client completo da terminale (`fleet chat`) — tutte viste leggere
  sopra la stessa API governata.
- **18 lingue di interfaccia integrate, incluso il supporto RTL completo.** L'UI
  web è distribuita localizzata in 18 lingue — inglese, spagnolo, portoghese,
  tedesco, francese, italiano, olandese, polacco, turco, russo, ucraino, hindi,
  bengalese, cinese semplificato, giapponese, coreano, arabo ed ebraico — con
  supporto completo al layout da destra a sinistra (RTL) per arabo ed ebraico
  pronto all'uso.

## Progettato per la fiducia: delega governata e verificabile

La parte difficile nell'adozione degli agenti non è più tecnica — le vere barriere
sono umane: *funziona, posso fidarmi e sono disposto a cedere il controllo?* fleet
si guadagna ogni "sì" con l'ingegneria, non con le promesse: sandbox, budget,
approvazioni e ricevute verificabili.

**Sa fare il lavoro — in modo riproducibile?** L'intera configurazione dell'agente —
prompt, persona, playbook, skill, connettori, impostazioni predefinite dei modelli —
è un **bundle versionato** (un normale repository git), così la configurazione che
ha funzionato viene rieseguita la volta successiva, per la persona successiva,
secondo una pianificazione. Ogni turno invia in streaming **eventi observer**
strutturati (ogni chiamata a strumento, risultato, token, costo), così valuti il
lavoro dalla sua traccia, non solo dalla risposta finale.

**Posso affidargli questo task?** Limiti che intervengono davvero — tetto di costo,
tetto di token, limite di iterazioni, timeout — e una traccia di audit persistente
per ogni turno. fleet controlla l'esecuzione da inizio a fine: non esiste alcun
agente auto-eseguente che possa solo osservare dall'esterno, quindi il log registra
ciò che è stato effettivamente eseguito.

**Mi sento tranquillo a cedere il controllo?** L'agente non ha potere diretto: ogni
chiamata locale a strumenti generata dal modello passa attraverso la sandbox sotto
la policy dell'host (opzionalmente una microVM KVM), le credenziali restano lato
host, le azioni sensibili generano una **scheda consenti/nega default-deny** con
regole di sessione con ambito limitato (per strumento o pattern di argomenti),
approvazioni raggruppate con restrizione su liste di argomenti e un interruttore
esplicito **Auto-approve** (`⚡`) attivabile manualmente per singola conversazione
(mai a livello di workspace né elevabile dal modello; email in uscita verso terze
parti, approvazioni gestite solo da handler e strumenti
`critical_tool_no_session_approval` richiedono comunque una scheda esplicita). I
**Patrols** (`chat_patrol` — chat che controllano a scadenza ricorrente o con timer
una tantum tramite il Patrol Launchpad o la barra Patrol in chat) mantengono la
trascrizione della chat, i file del workspace, lo stato Python e i connettori,
pre-approvano le email di riepilogo indirizzate esclusivamente al proprietario
della conversazione e mettono in attesa le azioni sensibili non approvate su schede
da 24 ore che riprendono automaticamente il turno del patrol una volta approvate
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)).
I background tasks headless restano fail-closed — isolati dalla rete per
impostazione predefinita con un verificatore di fine esecuzione
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). Il confine di spazio di indirizzi
MCP out-of-process è attivo per i server MCP del bundle, gli strumenti HTTP inline
e i client MCP ospitati per esecuzione. Gli endpoint HTTP espliciti per OAuth e
connettori MCP remoti restano codice del piano di controllo lato processo padre
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Un'avvertenza da
rispettare: i server MCP lato host del bundle *ricevono* per progettazione
credenziali intermediate dal broker, quindi tratta l'accesso in scrittura al bundle
come accesso alla produzione ([`SECURITY.md`](../../SECURITY.md)).

## Architettura in sintesi

Un singolo processo `fleet` esegue sia la **chat interattiva in tempo reale** (in
streaming su SSE) sia un **motore di pianificazione** per attività ricorrenti di
agenti in background — entrambi guidati da **un unico** runtime unificato per
agenti (`internal/agentcore`), ed entrambi eseguono le loro chiamate a strumenti
nella **stessa** sandbox: Podman rootless sulla macchina per impostazione
predefinita oppure pod effimeri con `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standard

fleet è costruito su protocolli aperti:

- **[MCP](https://modelcontextprotocol.io)** — il catalogo dei connettori (stdio +
  HTTP), più OAuth per singolo utente verso server MCP ospitati
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** e
  **[Agent Plugins](https://agent-plugins.org)** — capacità impacchettate caricate
  dalle directory `skills/` e `plugins/` del bundle
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — richiama fleet come agente o delega ad
  agenti A2A remoti. Disabilitato per impostazione predefinita (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` consente ai client ACP
  (Zed, JetBrains, Neovim, Emacs) di guidare turni fleet governati, e Buzz tramite
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), un
  adattatore separato che non fa parte di fleet ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — la HTTP API dell'orchestratore
  ([`docs/openapi.yaml`](../openapi.yaml)), generata dal router e da un catalogo
  delle rotte, da cui vengono generati i tipi dell'app web; la CI fallisce in caso
  di disallineamento ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). Le rotte
  della chat sono documentate in [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## Il bundle client-config: la proprietà intellettuale dei tuoi agenti è portabile

fleet non include **alcun** contenuto specifico del cliente. Tutto ciò che
definisce il comportamento dei tuoi agenti vive in un **bundle client-config** —
un normale repository git o una directory di tua proprietà
(`FLEET_CLIENT_CONFIG_DIR`), non dentro il database o il binario di fleet:

- **`manifest.yaml`** — branding, impostazioni predefinite dei modelli, catalogo MCP, policy sugli strumenti, blocco sandbox
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — prompt di base, profili degli agenti, playbook
- **`skills/`** e **`plugins/`** — [Agent Skills e Agent Plugins](#standard)
- **`mcp/`** — i tuoi connettori MCP (+ `requirements.txt`)
- **`sandbox/Containerfile`** — l'immagine esatta in cui girano le chiamate ai tuoi strumenti

Questi file codificano il modo in cui lavora concretamente la tua azienda, quindi
possederli pienamente conta. Versionati e basati su protocolli aperti, le tue
configurazioni ti seguono ovunque: fanne un fork per team, condividile tra
organizzazioni o usale su un'altra piattaforma compatibile con MCP. Contratto:
[`config/default/README.md`](../../config/default/README.md).

Tre modi per iniziare: **esecuzione minimale** (il bundle generico nel repository —
ottimo per un primo sguardo), **fork di un modello pubblico**
([`example-config`](https://github.com/ElcanoTek/example-config) per una singola
macchina, [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
per un cluster — modelli paralleli, non padre e figlio) oppure **puntare al tuo
repository privato** (la macchina richiede un PAT fine-grained in sola lettura per
clonarlo). `bootstrap --client-config <git-url[#sha-or-tag]|path>` lo configura;
**fissa il riferimento (ref) in produzione** — il bundle gira lato host con
l'identità del servizio ([`SECURITY.md`](../../SECURITY.md)), quindi ogni modifica
al bundle deve essere un'azione deliberata dell'operatore, non un pull silenzioso.

## Sviluppo

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Per il flusso completo di build e test (le suite Go su Postgres, l'app web, le
suite e2e Playwright) e la mappa dell'albero dei sorgenti, vedi
[`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md) copre il
percorso dal clone al primo turno.

### Eseguire un singolo task in locale (`fleet task run`)

`fleet task run` esegue localmente fino al completamento un **singolo task YAML** —
senza server, senza database — attraverso lo **stesso runtime governato** usato
dallo scheduler di produzione (sandbox e intermediazione credenziali incluse). È un
punto di ingresso per il debug, non un secondo percorso di esecuzione.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Vedi [`docs/examples/local-task.yaml`](../examples/local-task.yaml) per lo schema
del task (uno specchio leggero della struttura di creazione dei task pianificati).

## Distribuzione

fleet gira come **un singolo** processo `fleet` su **un unico host scalato
verticalmente**: lo stesso processo serve l'UI web — una SPA React compilata dentro
il binario — e le sue rotte `/api/*`, che chiamano in-process i backend di chat e
orchestratore ([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy lo
espone con TLS e instrada la `/v1` API pubblica (più `/api-info`, l'agent card A2A,
`/triggers/*` e `/webhooks/*`) direttamente verso quei backend. L'architettura
single-host è una scelta progettuale: il ripristino dopo un crash usa lease DB a
proprietario singolo e il limite dei worker è un semaforo per processo, quindi
fleet scala passando a una macchina più potente, non aggiungendo repliche.

Su una macchina Fedora pulita basta una riga — scarica l'ultima release firmata, la
verifica ed esegue il bootstrap interattivo (servizio, UI web + dominio TLS, chiave OpenRouter,
chiave SSO, amministratori):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

In modalità non presidiata, passa i flag di bootstrap:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Per l'automazione, scarica prima lo script così che un download fallito faccia
fallire il passo (una pipe verso `bash` esce con 0 su un download vuoto) e collega
stdin a `/dev/null` affinché un runner che alloca un TTY non lasci il bootstrap in
attesa di un prompt:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Da lì in avanti usa `fleet status`, `sudo fleet doctor` e `sudo fleet update` (il
checkout e i binari installati appartengono a root). Nota di progettazione:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Guida completa alla distribuzione** — dimensionamento dell'host, stack
web + Caddy/TLS con un solo comando, file env e tutte le opzioni:
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Ambiente Kubernetes?** fleet offre anche un percorso di prima classe per cluster
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): un chart Helm
(`deploy/helm/fleet`) per il control plane a singola replica, con le sandbox degli
agenti in esecuzione come **pod effimeri** tramite
`FLEET_SANDBOX_BACKEND=kubernetes` — stesso ciclo, stesso modello di sicurezza, un
solo switch di backend. Vedi
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Gestione operativa di fleet

Il ciclo di vita dell'operatore è **bootstrap → update → status**, su una sola
macchina. Il server gira tramite `fleet serve`; ogni altro comando è la CLI
operativa idempotente (ciascuno uno script shell in `scripts/` avvolto da un
sottocomando `fleet`). Ogni servizio esegue le proprie migrazioni all'avvio.

| Comando | Cosa fa |
|---|---|
| `fleet bootstrap` | prepara una macchina (Postgres, binario release firmato, systemd, web + TLS opzionale) — senza Go né Node |
| `fleet update` | installa la release firmata più recente: verifica, scambia atomicamente, riavvia, verifica lo stato di salute, rollback automatico in caso di errore |
| `fleet release rollback` | ripristina il binario precedente (`fleet.prev`), riavvia, verifica lo stato di salute |
| `fleet status` / `fleet diagnose` | report rapido sullo stato / pacchetto di supporto con dati sensibili oscurati |
| `fleet doctor` | diagnostica **e ripara** le derive a livello di macchina (pacchetti, prerequisiti podman, derive delle unit; visibile anche in sola lettura in Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | ciclo di vita del servizio |
| `fleet chat [--email you@org]` | TUI da terminale per l'agente (token letto automaticamente sulla macchina) |
| `fleet backup` / `fleet restore` | disaster recovery ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | installa e abilita i timer systemd giornalieri di backup/manutenzione su una macchina esistente ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | identità della build — release basata su data + revisione, es. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Manuale operativo completo** — file env, checkout di client-config, ogni
comando in dettaglio, log di processo e backup/ripristino:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Documentazione

I riferimenti approfonditi si trovano in [`docs/`](../) affinché questo README
rimanga un orientamento e non un manuale:

| Documento | Cosa copre |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Guida completa alla distribuzione — dimensionamento host, stack web + Caddy/TLS in un comando, opzioni |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Release: basate su data (`vYYYY.MM.DD.N`), taggate automaticamente a ogni push verde su `main`, nessuno digita una versione |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes come percorso di prima classe — chart Helm, backend sandbox `kubernetes` (sandbox agenti come pod effimeri), guida kind + checklist di produzione |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Manuale operativo — file env, checkout di client-config, ogni comando del ciclo di vita |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Ogni variabile d'ambiente — tipo, valore predefinito, se è segreta o meno — generata dal registro di configurazione; `fleet config explain` mostra i valori di una macchina |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Meccanica del runtime degli agenti — sandbox per turno, tetti, compattazione, verificatore, artefatti |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Runtime OCI della sandbox — livelli di isolamento `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Disaster recovery — backup + ripristino di entrambi gli archivi |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Firma HMAC dei webhook · suite di test + punto di innesto fake-LLM |
| [`docs/SCANNING.md`](../SCANNING.md) | Lo stack di scansione — quale scanner copre cosa e cosa blocca effettivamente un merge |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | La HTTP API come substrato di automazione — chiavi, avvio di job, consumo di output strutturati |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | Il catalogo dei connettori — classi di fiducia bundled e third-party |
| [`docs/README.md`](../README.md) | Indice completo della documentazione — ogni nota di progettazione, manuale operativo e ADR, per domanda |
| [`docs/adr/`](../adr/) | Architecture Decision Records — il *perché* dietro gli invarianti non negoziabili |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Segnalare una vulnerabilità · flusso di contribuzione + gate CI |

## Creato da Elcano (supporto commerciale)

fleet è sviluppato da **ElcanoTek**. Tutto ciò che si trova in questo repository è
la piattaforma completa con licenza MIT — non esiste alcuna edizione enterprise
nascosta. Ciò che una **collaborazione con Elcano** aggiunge è il team che l'ha
costruita, al lavoro dentro il tuo stack:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Tutto in questo repository è la piattaforma open-source fleet completa; una collaborazione con Elcano aggiunge connettori MCP personalizzati, integrazioni dati, capacità aggiuntive, ingegneria sul campo, flussi pronti per la produzione e supporto" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Ingegneria sul campo (forward-deployed).** Gli ingegneri Elcano si integrano
  nel tuo team, prendono i flussi che le tue persone già eseguono in chat e li
  rendono pronti per la produzione: pianificati, monitorati, con budget e
  verificati.
- **Connettori MCP personalizzati e integrazioni dati.** Connettori su misura verso
  i sistemi in cui vive davvero il tuo lavoro — sviluppati, con credenziali
  intermediate e mantenuti per la tua distribuzione.
- **Capacità aggiuntive.** Agenti e servizi che Elcano sviluppa e gestisce oltre
  questo repository — agenti nativi per email, strumenti di monitoraggio e analisi
  e altri componenti specifici di dominio, impacchettati nel tuo bundle
  client-config.
- **Distribuzione, supporto e gestione operativa.** Flotte avviate sulla tua
  infrastruttura e mantenute in salute — aggiornamenti, immagini sandbox e cambi di
  modello validati da eval prima del rilascio.

Le collaborazioni non riducono il repository: il lavoro specifico del cliente vive
nel bundle di configurazione di ciascun cliente, e i miglioramenti della
piattaforma approdano qui, in aperto.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Contribuire

I contributi sono i benvenuti — consulta [`CONTRIBUTING.md`](../../CONTRIBUTING.md)
per il flusso di build/test, le convenzioni su branch e PR e i gate CI. Ti preghiamo
di leggere anche [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Per segnalare
privatamente un problema di sicurezza, consulta
[`SECURITY.md`](../../SECURITY.md).

## Ringraziamenti

fleet poggia sulle spalle di eccellenti progetti open-source e standard aperti. Il
nostro ringraziamento ai team e alle community che li rendono possibili:

- **[Podman](https://github.com/containers/podman)** — container rootless e senza
  demone — il backend sandbox predefinito in cui viene eseguita ogni chiamata
  `bash`, `run_python` e di I/O su file generata dal modello.
- **[Kata Containers](https://katacontainers.io)** e
  **[libkrun](https://github.com/containers/libkrun)** — i runtime OCI alla base
  del livello opzionale di isolamento tramite hypervisor di fleet: imposta
  `sandbox.runtime` e ogni container sandbox diventa una microVM KVM dedicata con
  il proprio kernel guest, innestandosi senza modifiche nella stessa invocazione di
  Podman.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` è l'immagine di base
  per la sandbox predefinita e riteniamo sia la base più sicura in circolazione per
  questo compito: un'immagine deliberatamente ridotta (minore superficie di
  attacco), supportata da una delle pipeline di risposta alle CVE più rapide tra
  tutte le distribuzioni, con l'intero stack dati Python installato come **RPM
  Fedora firmati** invece di `pip` a runtime — un'unica supply chain verificata,
  non mille archivi tar di PyPI. fleet segue il tag rolling così ogni rebuild sulla
  macchina incorpora le patch correnti, e le scansioni Grype mantengono onesta
  questa promessa.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** e
  **[Agent Plugins](https://agent-plugins.org)** — gli standard aperti per gli
  strumenti, le capacità impacchettate e i bundle portabili che li trasportano.
  fleet parla MCP (stdio + HTTP) tramite un catalogo con intermediazione delle
  credenziali e carica skill e plugin direttamente dal bundle client-config.
- **[A2A](https://a2a-protocol.org)** e
  **[ACP](https://agentclientprotocol.com)** — le specifiche aperte agent-to-agent
  e agent-client che fleet utilizza per comunicare con altri agenti e con i client
  in cui le persone già lavorano.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet si appoggia allo
  stack Charm da capo a piedi:
  **[Fantasy](https://github.com/charmbracelet/fantasy)** è il framework Go sotto
  il ciclo di esecuzione multi-provider degli agenti, e il client da terminale
  `fleet chat` è costruito su
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** e
  **[Glamour](https://github.com/charmbracelet/glamour)** — con
  **[vhs](https://github.com/charmbracelet/vhs)** per registrare la demo TUI del
  README e **[freeze](https://github.com/charmbracelet/freeze)** per generare gli
  screenshot statici.
- **[OpenRouter](https://openrouter.ai)** — instradamento unificato e agnostico
  rispetto al provider dei modelli che sostiene il principio di fleet "qualsiasi
  modello, quello giusto per ogni task".

## Licenza

fleet è rilasciato sotto [Licenza MIT](../../LICENSE).

L'UI web include file dal **design system Flag** — Copyright (c) 2026 ElcanoTek,
Inc. — MIT, elencati con i relativi hash in [`flag.lock`](../../flag.lock); il
testo della licenza è distribuito accanto a essi in
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). I suoi font
mantengono le rispettive licenze (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream
Vera), che accompagnano i file dei font in `web/src/app/fonts/`.

Icone: alcuni glifi in `core-icons.svg` di Flag sono disegnati a partire da Lucide
(https://lucide.dev), Licenza ISC — l'avviso completo è conservato in cima allo
sprite incluso (`web/public/icons/core-icons.svg`).
