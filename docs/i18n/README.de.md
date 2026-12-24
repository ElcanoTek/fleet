# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | **Deutsch** | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Eine universelle Agentenflotte, die Sie selbst betreiben – jedes Modell, in
einer Sandbox, im Budget und mit Ihren Daten verbunden.**

Mit fleet führt eine ganze Abteilung KI-Agenten ein, ohne schlaflose Nächte:
lokale Ausführung in einer Sandbox, jeder Turn gegen ein Budget abgerechnet,
alle Zugangsdaten serverseitig verwahrt und jede funktionierende Konfiguration
versioniert, damit sie morgen erneut läuft – für die nächste Person, nach
Zeitplan. MIT-lizenziert, auf Ihrer Infrastruktur: Ihre Rechenleistung, Ihre
Daten, Ihr Know-how. Ihnen gehören die Produktionsmittel.

## In Aktion erleben

Eine Geschichte, vier Oberflächen: **im Chat durchsprechen, Patrols einrichten,
die sich nach Zeitplan melden, Headless-Background-Tasks ausführen und dieselbe
Flotte aus dem Terminal steuern.** Diese automatisierten Screenshots rendern die
ausgelieferte Web-App und den Terminal-Client gegen deterministische Fixtures
([wie sie erzeugt werden](../generating-demo-gif.md)).

**Chat – gemeinsam durchsprechen und die Arbeit planen** _(automatisierter Screenshot)_

![Fleet-Chat-Oberfläche – ein sechswöchiger Kunden-Kickoff-Plan mit Verantwortlichen und Umsatzberechnung](../screenshots/web/chat.png)

**Patrols – Chats, die sich nach Zeitplan melden** _(automatisierter Screenshot)_

![Fleet Patrols – eine wiederkehrende Patrol im Chat, die Deal-Pacing und Ausgaben werktags nach Zeitplan prüft](../screenshots/web/patrols.png)

**Background tasks – headless ausführen, ohne Chat** _(automatisierter Screenshot)_

![Fleet Background tasks – Agenten-Slots, Aufgabenanzahlen, wartende Timer und geplante Läufe](../screenshots/web/orchestrator.png)

**Terminal-Chat (`fleet chat`) – dieselbe Flotte aus Ihrer Shell** _(automatisierter Screenshot)_

![Fleet Terminal-Chat – Triage fehlgeschlagener geplanter Aufgaben in der TUI](../screenshots/tui/chat.png)

Mehr: [alle automatisierten Screenshots](../screenshots/).

## Inhalt

- [In Aktion erleben](#in-aktion-erleben) · [Warum fleet](#warum-fleet) · [Alles an Bord](#alles-an-bord) · [Auf Vertrauen ausgelegt](#auf-vertrauen-ausgelegt-gesteuerte-auditierbare-delegation) · [Architektur auf einen Blick](#architektur-auf-einen-blick) · [Standards](#standards)
- [Das client-config-Bundle](#das-client-config-bundle-ihr-agenten-ip-bleibt-portabel) · [Entwicklung](#entwicklung) · [Bereitstellung](#bereitstellung) · [Betrieb von fleet](#betrieb-von-fleet) · [Dokumentation](#dokumentation)
- [Entwickelt von Elcano](#entwickelt-von-elcano-kommerzieller-support) · [Mitwirken](#mitwirken) · [Danksagungen](#danksagungen) · [Lizenz](#lizenz)

## Warum fleet

Wenn Ihr Team immer wieder zu denselben Agenten-Rezepten greift – dieselben
Prompts, dieselben angebundenen Tools, dieselben Leitplanken – ist fleet der
Ort, um sie zu standardisieren.

- **Jedes Modell.** fleet betreibt eine eigene native Agentenschleife und lässt
  Sie für jede Aufgabe das **beste Modell** wählen, statt Sie fest an einen
  Anbieter zu binden. Sie entscheiden **auf Modellebene**, wer Ihre Daten sieht
  – Aufgabe für Aufgabe – und können sich morgen umentscheiden.

- **Standardmäßig in der Sandbox.** Modellgenerierte lokale Ausführung – Bash,
  Python und Datei-I/O – läuft in einer Sandbox: standardmäßig Rootless-Podman
  oder ein ephemerer Kubernetes-Pod. **Es gibt keine Abkürzung daran vorbei.**
  MCP-Aufrufe sind eine dokumentierte hostseitige Broker-Ausnahme, ausgeführt
  von einem eigenen Broker-Subprozess, sodass ihre Zugangsdaten niemals in die
  Sandbox oder den Modellkontext gelangen
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Zwei Isolationsstufen, eine Konfigurationszeile.** Setzen Sie
  `sandbox.runtime: kata` (oder `libkrun`), und jeder Sandbox-Container wird zu
  einer **dedizierten KVM-MicroVM** (eine pro Turn / geplantem Lauf /
  persistentem REPL-Gespräch) – ein Ausbruch erfordert nun eine
  Hypervisor-CVE statt eines Container-Ausbruchs; mit Fail-Closed-Preflight beim
  Start. [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Kostenkontrolle.** **Obergrenzen** für Kosten und Tokens pro Turn, ein
  Iterationslimit und ein Timeout – erzwungen, nicht nur beratend. Eine
  durchgehende Schleife kostet einen gedeckelten Turn, keine offene Rechnung.

- **Mit Ihren Daten verbunden.** fleet spricht [MCP](#standards): ein
  deployment-spezifischer Konnektorenkatalog mit hostseitig vermittelten
  Multi-Account-Zugangsdaten, Tool-Auswahl pro Aufgabe und nutzerspezifischen
  Hosted-MCP-Verbindungen.

- **Ihre Setups, sauber paketiert.** Personas, Playbooks, Skills, Konnektoren,
  Branding und Modellstandards liegen in einem versionierten
  **client-config-Bundle** (siehe unten) – einmal standardisieren, überall
  wiederverwenden.

- **MIT-lizenziert und beobachtbar.** Strukturierte Observer-Events für jeden
  Turn – jeder Tool-Aufruf, jedes Ergebnis, Token-Anzahl und Kosten – damit Sie
  jederzeit wissen, was ein Agent getan hat und was es gekostet hat.

## Alles an Bord

fleet ist ab dem ersten Tag einsatzbereit – die Plattformbausteine, die Sie
sonst selbst zusammenbauen müssten, sind bereits enthalten, getestet und vom
selben Kern gesteuert:

- **Eine MCP-Konnektorenbibliothek mit zwei Vertrauensklassen.** Die eigenen
  Konnektoren Ihres Bundles laufen als feste hostseitige Broker-Operationen
  (nicht als modellgenerierter Sandbox-Code), und ein kuratiertes Verzeichnis
  von **Hunderten verifizierter, anbietergehosteter MCP-Server** (GitHub,
  Google, Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) ist einen
  OAuth-Klick entfernt – jeder eindeutig als *Bundled* vs. *Third-party*
  gekennzeichnet, damit Nutzer wissen, wofür sie sich entscheiden
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Inline-`http_tools` decken
  Fälle ab, in denen „einfach nur dieser REST-Endpunkt aufgerufen“ werden soll,
  ohne eigenen MCP-Subprozess.
- **Ein echter Scheduler, kein Cron-Wrapper.** Prioritätswarteschlangen mit
  Anti-Starvation, Wiederholungen nur bei transienten Fehlern mit Backoff,
  SLA-Tracking, Dead-Letter + Replay, aufgabenspezifische Sandbox-Limits,
  strukturierte JSON-Ausgabe (`output_schema`), Live-SSE-Laufstreams,
  Batch/Import/Export und eine Ansicht bevorstehender Läufe. Alle Stellschrauben
  und Standardwerte: [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Automatisierungsschnittstelle für Ihr Ökosystem.** Typisierte API-Keys +
  eine OpenAPI-spezifizierte HTTP-API zum Einreihen und Auswerten gesteuerter
  Agentenjobs aus CI, Cron, Bots oder anderen Tasks
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)); eingehende
  HMAC-Webhooks und E-Mail-Trigger zum Starten von Arbeit; ausgehende signierte
  Webhook-, E-Mail- oder Browser-Push-Benachrichtigungen nach Abschluss.
- **Verlässlicher Speicher.** Typisierter Benutzerspeicher mit Herkunftsnachweis,
  genehmigungspflichtigen Schreibvorgängen, Pin/Retire-Lebenszyklus und
  menschlich bestätigter Ablösung ([`docs/MEMORY.md`](../MEMORY.md)).
- **Team-Oberflächen.** Projekte/Spaces mit gemeinsamen Anweisungen +
  kuratierten Konnektoren + gemeinsamem Speicher, Team-RBAC, schreibgeschützte
  Freigabelinks, Gesprächsverzweigungen und Gesprächslabels.
- **Qualitätsgates für Ihre Agenten.** Ein optionaler Verifizierer am Laufende,
  der das Ergebnis eines geplanten Laufs gegen die Aufgabe prüft, bevor der Lauf
  als Erfolg zählt (aktiv, sobald ein Fallback- oder Verifizierermodell
  konfiguriert ist, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md));
  Fehleranalyse pro Lauf; optionale PII-Schwärzung.
- **Drei Arbeitsweisen plus Terminal-Client.** **Chat** (*Durchsprechen*),
  **Patrols** (*Chats, die sich nach Zeitplan melden* über das geführte Patrol
  Launchpad oder `chat_patrol`), **Background tasks** (*Läufe ohne Chat*) und
  ein vollwertiger Terminal-Client (`fleet chat`) – alles schlanke Ansichten auf
  dieselbe gesteuerte API.
- **18 integrierte Oberflächensprachen, inklusive vollständigem RTL.** Die
  Web-Oberfläche wird in 18 Sprachen lokalisiert ausgeliefert – Englisch,
  Spanisch, Portugiesisch, Deutsch, Französisch, Italienisch, Niederländisch,
  Polnisch, Türkisch, Russisch, Ukrainisch, Hindi, Bengalisch, vereinfachtes
  Chinesisch, Japanisch, Koreanisch, Arabisch und Hebräisch – mit vollständiger
  Rechts-nach-links-Unterstützung (RTL) für Arabisch und Hebräisch ab Werk.

## Auf Vertrauen ausgelegt: gesteuerte, auditierbare Delegation

Die eigentliche Hürde bei der Einführung von Agenten ist nicht mehr technisch –
die wahren Barrieren sind menschlich: *Funktioniert es, kann ich dem vertrauen
und bin ich bereit, Kontrolle abzugeben?* fleet verdient sich jedes Ja mit
Ingenieurskunst statt Versprechen: Sandboxes, Budgets, Freigaben und Belege.

**Kann es die Aufgabe reproduzierbar erledigen?** Das gesamte Agenten-Setup –
Prompts, Personas, Playbooks, Skills, Konnektoren, Modellstandards – ist ein
**versioniertes Bundle** (ein schlichtes Git-Repository), sodass ein Setup, das
funktioniert hat, beim nächsten Mal erneut läuft – für die nächste Person, nach
Zeitplan. Jeder Turn streamt strukturierte **Observer-Events** (jeder
Tool-Aufruf, jedes Ergebnis, Tokens, Kosten), sodass Sie Arbeit anhand ihres
Verlaufs beurteilen und nicht nur anhand der Endantwort.

**Sollte ich ihm diese Aufgabe anvertrauen?** Limits, die tatsächlich greifen –
Kostenobergrenze, Token-Obergrenze, Iterationslimit, Timeout – und ein
persistierter Audit-Trail pro Turn. fleet kontrolliert die Ausführung Ende zu
Ende: Es gibt keinen selbstausführenden Agenten, den fleet nur beobachten
könnte, sodass das Protokoll aufzeichnet, was tatsächlich lief.

**Fühle ich mich wohl dabei, Kontrolle abzugeben?** Der Agent hat keine direkte
Macht: Jeder modellgenerierte lokale Tool-Aufruf läuft durch die Sandbox unter
Host-Richtlinie (optional eine KVM-MicroVM), Zugangsdaten bleiben auf dem Host,
und sensible Aktionen lösen eine **Default-Deny-Freigabekarte** mit begrenzten
Sitzungsregeln (nach Tool oder Argumentmuster), gruppierten Freigaben mit
Eingrenzung von Listenargumenten sowie einem expliziten, von Menschen pro
Konversation umgeschalteten **Auto-approve**-Schalter (`⚡`) aus (niemals
workspace-weit oder vom Modell hochgestuft; ausgehende E-Mails an Dritte,
Handler-only-Freigaben und `critical_tool_no_session_approval`-Tools erfordern
weiterhin eine explizite Karte). **Patrols** (`chat_patrol` – Chats, die sich
nach wiederkehrendem Zeitplan oder einmaligem Timer über das Patrol Launchpad
oder die Patrol-Leiste im Chat melden) behalten Chatverlauf, Workspace-Dateien,
Python-Zustand und Konnektoren, geben Digest-E-Mails ausschließlich an den
Gesprächsinhaber vorab frei und halten nicht freigegebene sensible Aktionen auf
24-Stunden-Karten an, die den Patrol-Turn nach Freigabe automatisch fortsetzen
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)).
Headless-Background-Tasks bleiben fail-closed – standardmäßig vom Netzwerk
abgeschottet und mit Verifizierer am Laufende
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). Die Out-of-Process-MCP-Adressraumgrenze
ist für Bundle-MCP-Server, Inline-HTTP-Tools und laufbezogene Hosted-MCP-Clients
aktiv. Explizite Remote-MCP-OAuth-/Konnektoren-HTTP-Endpunkte bleiben
Control-Plane-Code im Elternprozess
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Ein wichtiger
Hinweis: Die eigenen hostseitigen MCP-Server des Bundles *erhalten*
vermittelte Zugangsdaten per Design – behandeln Sie Schreibzugriff auf das
Bundle daher wie Produktionszugriff ([`SECURITY.md`](../../SECURITY.md)).

## Architektur auf einen Blick

Ein einziger `fleet`-Prozess betreibt **interaktiven Echtzeit-Chat** (gestreamt
über SSE) und eine **Scheduling-Engine** für wiederkehrende
Hintergrund-Agentenaufgaben – beide angetrieben von **einer** einheitlichen
Agenten-Laufzeit (`internal/agentcore`), und beide führen ihre Tool-Aufrufe in
**derselben** Sandbox aus: standardmäßig Rootless-Podman auf dem Host oder
ephemere Pods unter `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standards

fleet baut auf offenen Protokollen auf:

- **[MCP](https://modelcontextprotocol.io)** – der Konnektorenkatalog (stdio +
  HTTP) plus nutzerspezifisches OAuth für gehostete MCP-Server
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** und
  **[Agent Plugins](https://agent-plugins.org)** – paketierte Fähigkeiten,
  geladen aus `skills/` und `plugins/` des Bundles
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** – fleet als Agent aufrufen oder an
  entfernte A2A-Agenten delegieren. Standardmäßig deaktiviert
  (`FLEET_A2A_ENABLED`) ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** – `fleet acp` ermöglicht
  ACP-Clients (Zed, JetBrains, Neovim, Emacs), gesteuerte fleet-Turns
  auszuführen, sowie Buzz über
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), einen
  separaten Adapter, der nicht Teil von fleet ist ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** – die Orchestrator-HTTP-API
  ([`docs/openapi.yaml`](../openapi.yaml)), generiert aus dem Router und einem
  Routenkatalog, woraus wiederum die Typen der Web-App erzeugt werden; CI schlägt
  bei Abweichungen fehl ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). Die
  Chat-Routen sind in [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md) dokumentiert.

## Das client-config-Bundle: Ihr Agenten-IP bleibt portabel

fleet enthält **keinerlei** kundenspezifische Inhalte. Alles, was das Verhalten
Ihrer Agenten bestimmt, liegt in einem **client-config-Bundle** – einem
schlichten Git-Repository oder Verzeichnis in Ihrem Besitz
(`FLEET_CLIENT_CONFIG_DIR`), nicht in der Datenbank oder dem Binary von fleet:

- **`manifest.yaml`** – Branding, Modellstandards, MCP-Katalog, Tool-Richtlinie, Sandbox-Block
- **`system_prompts/`**, **`personas/`**, **`protocols/`** – Basis-Prompts, Agentenprofile, Playbooks
- **`skills/`** und **`plugins/`** – [Agent Skills und Agent Plugins](#standards)
- **`mcp/`** – Ihre MCP-Konnektoren (+ `requirements.txt`)
- **`sandbox/Containerfile`** – genau das Image, in dem Ihre Tool-Aufrufe laufen

Diese Dateien kodieren, wie Ihr Unternehmen tatsächlich arbeitet – deshalb
zählt echtes Eigentum. Versioniert und auf offenen Protokollen basierend zieht
Ihr Setup mit Ihnen um: forken Sie es pro Team, teilen Sie es über
Organisationen hinweg oder nutzen Sie es mit einer anderen MCP-fähigen
Plattform. Vertrag: [`config/default/README.md`](../../config/default/README.md).

Drei Einstiegswege: **minimal starten** (das generische Bundle im Repo – ideal
für einen ersten Eindruck), **eine öffentliche Vorlage forken**
([`example-config`](https://github.com/ElcanoTek/example-config) für einen
einzelnen Host,
[`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
für einen Cluster – gleichwertige Vorlagen, nicht Eltern und Kind) oder **auf
Ihr eigenes privates Repository zeigen** (der Host benötigt ein
schreibgeschütztes Fine-Grained PAT zum Klonen).
`bootstrap --client-config <git-url[#sha-or-tag]|path>` richtet es ein;
**pinnen Sie die Referenz in der Produktion** – das Bundle läuft hostseitig
unter der Dienstidentität ([`SECURITY.md`](../../SECURITY.md)), daher sollte
jede Bundle-Änderung eine bewusste Betreiberaktion sein und kein stilles Pull.

## Entwicklung

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Den vollständigen Build- und Test-Workflow (Postgres-gestützte Go-Suites,
Web-App, Playwright-E2E-Suites) sowie eine Übersicht der Verzeichnisstruktur
finden Sie in [`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md)
beschreibt den Weg vom Klonen bis zum ersten Turn.

### Eine Aufgabe lokal ausführen (`fleet task run`)

`fleet task run` führt **ein einzelnes Task-YAML** lokal bis zum Abschluss aus –
ohne Server, ohne Datenbank – über **dieselbe gesteuerte Laufzeit**, die der
Produktions-Scheduler nutzt (inklusive Sandbox und Zugangsdaten-Brokering). Ein
Debug-Einstiegspunkt, kein zweiter Ausführungspfad.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Siehe [`docs/examples/local-task.yaml`](../examples/local-task.yaml) für das
Task-Schema (ein direktes Abbild des Erstellungsformats geplanter Aufgaben).

## Bereitstellung

fleet läuft als **ein** `fleet`-Prozess auf einem **einzelnen, vertikal
skalierten Host**: Derselbe Prozess liefert die Web-Oberfläche – eine ins Binary
kompilierte React-SPA – und ihre `/api/*`-Routen aus, die Chat- und
Orchestrator-Backends direkt im Prozess aufrufen
([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy steht mit TLS
davor und routet die öffentliche `/v1`-API (sowie `/api-info`, die
A2A-Agentenkarte, `/triggers/*` und `/webhooks/*`) direkt zu diesen Backends.
Single-Host ist eine bewusste Architekturentscheidung – die
Absturzwiederherstellung nutzt Single-Owner-DB-Leases und das Worker-Limit ist
ein prozesslokales Semaphor, sodass fleet über eine größere Maschine statt über
weitere Replikate skaliert.

Auf einem frischen Fedora-Host genügt eine Zeile – sie lädt das neueste
signierte Release herunter, prüft es und startet das interaktive Bootstrap (Dienst, Web-UI +
TLS-Domain, OpenRouter-Key, SSO-Key, Admins):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

Unbeaufsichtigt übergeben Sie die Bootstrap-Flags direkt:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Für Automatisierung laden Sie das Skript zuerst herunter, damit ein
fehlgeschlagener Abruf den Schritt fehlschlagen lässt (eine Pipe in `bash` endet
bei leerem Download mit 0), und leiten stdin von `/dev/null` um, damit ein Runner
mit TTY-Zuweisung nicht an einer Eingabeaufforderung hängen bleibt:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Danach verwenden Sie `fleet status`, `sudo fleet doctor` und `sudo fleet update`
(Checkout und installierte Binaries gehören root). Designnotiz:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Vollständige Bereitstellungsanleitung** – Host-Dimensionierung, der
Ein-Befehl-Stack aus Web + Caddy/TLS, die Env-Datei und alle Optionen:
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Kubernetes-Umgebung?** fleet bietet auch einen erstklassigen Cluster-Pfad
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): ein
Helm-Chart (`deploy/helm/fleet`) für die Single-Replica-Control-Plane, während
Agenten-Sandboxes über `FLEET_SANDBOX_BACKEND=kubernetes` als **ephemere Pods**
laufen – dieselbe Schleife, dasselbe Sicherheitsmodell, ein einziger
Backend-Schalter. Siehe
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Betrieb von fleet

Der Betriebslebenszyklus lautet **bootstrap → update → status**, auf einem
Host. Der Server läuft über `fleet serve`; jedes andere Verb gehört zur
idempotenten Operator-CLI (jeweils ein Shell-Skript in `scripts/`, umschlossen
von einem `fleet`-Unterbefehl). Jeder Dienst führt beim Start eigene Migrationen
aus.

| Verb | Funktion |
|---|---|
| `fleet bootstrap` | Host provisionieren (Postgres, signiertes Release-Binary, systemd, optional Web + TLS) – ohne Go oder Node |
| `fleet update` | neuestes signiertes Release installieren: prüfen, atomar tauschen, neu starten, Health-Gate prüfen, bei Fehler automatisches Rollback |
| `fleet release rollback` | vorheriges Binary (`fleet.prev`) wiederherstellen, neu starten, Health-Gate prüfen |
| `fleet status` / `fleet diagnose` | schneller Gesundheitsbericht / geschwärztes Support-Bundle |
| `fleet doctor` | Host-Drift diagnostizieren **und beheben** (Pakete, Podman-Voraussetzungen, Unit-Drift; auch schreibgeschützt unter Settings → Admin → System checks sichtbar) |
| `fleet restart` · `stop` · `logs` | Dienst-Lebenszyklus |
| `fleet chat [--email you@org]` | Terminal-TUI für den Agenten (Token wird auf dem Host automatisch gelesen) |
| `fleet backup` / `fleet restore` | Disaster Recovery ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | tägliche Backup-/Wartungs-systemd-Timer auf einem bestehenden Host installieren und aktivieren ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | Build-Identität – datumsbasiertes Release + Revision, z. B. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Vollständiges Betriebshandbuch** – Env-Datei, client-config-Checkout, jedes
Verb im Detail, Prozessprotokolle und Backup/Restore:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Dokumentation

Vertiefende Referenzen liegen in [`docs/`](../), damit diese README eine
Orientierung bleibt und kein Handbuch wird:

| Dokument | Inhalt |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Vollständige Bereitstellungsanleitung – Host-Dimensionierung, Ein-Befehl-Stack Web + Caddy/TLS, Optionen |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Releases: datumsbasiert (`vYYYY.MM.DD.N`), bei jedem grünen Push auf `main` automatisch getaggt, niemand tippt Versionen von Hand |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes als erstklassiger Pfad – Helm-Chart, `kubernetes`-Sandbox-Backend (Agenten-Sandboxes als ephemere Pods), kind-Walkthrough + Produktions-Checkliste |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Betriebshandbuch – Env-Datei, client-config-Checkout, jedes Lebenszyklus-Verb |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Jede Umgebungsvariable – Typ, Standardwert, geheim oder nicht – generiert aus der Konfigurationsregistry; `fleet config explain` zeigt die Werte eines Hosts |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Mechanik der Agenten-Laufzeit – Sandbox pro Turn, Obergrenzen, Komprimierung, Verifizierer, Artefakte |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Sandbox-OCI-Runtimes – Isolationsstufen `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Disaster Recovery – Backup + Restore beider Datenspeicher |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Webhook-HMAC-Signierung · Testsuite + Fake-LLM-Schnittstelle |
| [`docs/SCANNING.md`](../SCANNING.md) | Der Scanning-Stack – welcher Scanner wofür zuständig ist und was einen Merge tatsächlich blockiert |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | Die HTTP-API als Automatisierungsbasis – Keys, Jobs anstoßen, strukturierte Ausgaben verarbeiten |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | Der Konnektorenkatalog – Vertrauensklassen Bundled vs. Third-party |
| [`docs/README.md`](../README.md) | Vollständiger Dokumentationsindex – jede Designnotiz, jedes Runbook und jeder ADR nach Fragestellung |
| [`docs/adr/`](../adr/) | Architecture Decision Records – das *Warum* hinter den nicht verhandelbaren Invarianten |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Sicherheitslücke melden · Mitwirkungs-Workflow + CI-Gates |

## Entwickelt von Elcano (kommerzieller Support)

fleet wird von **ElcanoTek** entwickelt. Alles in diesem Repository ist die
vollständige, MIT-lizenzierte Plattform – es gibt keine zurückgehaltene
Enterprise-Edition. Was eine **Zusammenarbeit mit Elcano** hinzufügt, ist das
Entwicklerteam dahinter, direkt in Ihrem Stack:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Alles in diesem Repository ist die vollständige Open-Source-Plattform fleet; eine Zusammenarbeit mit Elcano ergänzt maßgeschneiderte MCP-Konnektoren, Datenintegrationen, Zusatzfunktionen, Forward-Deployed Engineering, produktionsreife Workflows und Support" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Forward-Deployed Engineering.** Elcano-Ingenieure arbeiten direkt mit Ihrem
  Team zusammen, nehmen die Workflows, die Ihre Mitarbeitenden bereits im Chat
  ausführen, und machen sie produktionsreif: geplant, überwacht, budgetiert und
  verifiziert.
- **Maßgeschneiderte MCP-Konnektoren & Datenintegrationen.** Individuelle
  Konnektoren für genau die Systeme, in denen Ihre Arbeit stattfindet – gebaut,
  mit Zugangsdaten-Brokering abgesichert und für Ihr Deployment gewartet.
- **Zusatzfunktionen.** Agenten und Dienste, die Elcano über dieses Repository
  hinaus entwickelt und betreibt – E-Mail-native Agenten, Monitoring- und
  Analysewerkzeuge sowie weitere domänenspezifische Bausteine, paketiert in
  Ihrem client-config-Bundle.
- **Bereitstellung, Support & Betrieb.** Flotten auf Ihrer Infrastruktur
  aufgebaut und dauerhaft gesund gehalten – Upgrades, Sandbox-Images und
  Modellwechsel vor dem Rollout durch Evals abgesichert.

Kundenprojekte schmälern das Repository nicht: Kundenspezifische Arbeit liegt im
jeweiligen client-config-Bundle, und Plattformverbesserungen landen offen hier.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Mitwirken

Beiträge sind willkommen – siehe [`CONTRIBUTING.md`](../../CONTRIBUTING.md) für
Build-/Test-Workflow, Branch-/PR-Konventionen und CI-Gates. Bitte lesen Sie auch
den [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Um ein Sicherheitsproblem
vertraulich zu melden, siehe [`SECURITY.md`](../../SECURITY.md).

## Danksagungen

fleet steht auf den Schultern herausragender Open-Source-Projekte und offener
Standards. Unser Dank gilt den Teams und Communities dahinter:

- **[Podman](https://github.com/containers/podman)** – rootless, daemonlose
  Container – das Standard-Sandbox-Backend, in dem jeder modellgenerierte
  `bash`-, `run_python`- und Datei-I/O-Aufruf läuft.
- **[Kata Containers](https://katacontainers.io)** und
  **[libkrun](https://github.com/containers/libkrun)** – die OCI-Runtimes hinter
  fleets optionaler Hypervisor-Isolationsstufe: Setzen Sie `sandbox.runtime`,
  und jeder Sandbox-Container wird zu einer dedizierten KVM-MicroVM mit eigenem
  Gast-Kernel – nahtlos über denselben Podman-Aufruf.
- **[Fedora](https://fedoraproject.org)** – `fedora-minimal` ist das Basis-Image
  der Standard-Sandbox, und wir halten es für die sicherste Grundlage für diese
  Aufgabe: ein bewusst schlankes Image (kleinere Angriffsfläche), gestützt von
  einer der schnellsten CVE-Reaktionspipelines aller Distributionen, wobei der
  gesamte Python-Datenstack als **signierte Fedora-RPMs** statt über `pip` zur
  Laufzeit installiert wird – eine auditierte Lieferkette statt tausend
  PyPI-Tarballs. fleet folgt dem Rolling-Tag, sodass jeder Rebuild auf dem Host
  aktuelle Patches aufnimmt, und Grype-Scans halten dieses Versprechen ehrlich.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** und
  **[Agent Plugins](https://agent-plugins.org)** – die offenen Standards für
  Tools, paketierte Fähigkeiten und die portablen Bundles, die sie tragen. fleet
  spricht MCP (stdio + HTTP) über einen Katalog mit Zugangsdaten-Brokering und
  lädt Skills und Plugins direkt aus dem client-config-Bundle.
- **[A2A](https://a2a-protocol.org)** und
  **[ACP](https://agentclientprotocol.com)** – die offenen Agent-to-Agent- und
  Agent-Client-Spezifikationen, über die fleet mit anderen Agenten und mit den
  Clients kommuniziert, in denen Menschen bereits arbeiten.
- **[Charmbracelet](https://github.com/charmbracelet)** – fleet setzt durchgängig
  auf den Charm-Stack:
  **[Fantasy](https://github.com/charmbracelet/fantasy)** ist das Go-Framework
  unter der Multi-Provider-Agentenschleife, und der Terminal-Client `fleet chat`
  basiert auf **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** und
  **[Glamour](https://github.com/charmbracelet/glamour)** – während
  **[vhs](https://github.com/charmbracelet/vhs)** die TUI-Demo dieser README
  aufzeichnet und **[freeze](https://github.com/charmbracelet/freeze)** die
  statischen Screenshots rendert.
- **[OpenRouter](https://openrouter.ai)** – einheitliches, anbieterunabhängiges
  Modell-Routing als Grundlage für fleets Ansatz „jedes Modell, das richtige für
  jede Aufgabe“.

## Lizenz

fleet steht unter der [MIT-Lizenz](../../LICENSE).

Die Web-Oberfläche bindet Dateien aus dem **Flag Design System** ein – Copyright
(c) 2026 ElcanoTek, Inc. – MIT, mit ihren Hashes aufgeführt in
[`flag.lock`](../../flag.lock); der Lizenztext liegt daneben unter
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). Die Schriftarten
behalten ihre eigenen Lizenzen (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream
Vera), die zusammen mit den Schriftdateien unter `web/src/app/fonts/`
ausgeliefert werden.

Icons: Einige Glyphen in Flags `core-icons.svg` basieren auf Lucide
(https://lucide.dev), ISC-Lizenz – der vollständige Hinweis bleibt am Anfang des
eingebundenen Sprites (`web/public/icons/core-icons.svg`) erhalten.
