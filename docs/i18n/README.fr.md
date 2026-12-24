# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | **Français** | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Une flotte d'agents polyvalents que vous exploitez vous-même — n'importe quel
modèle, dans une sandbox, sous budget maîtrisé, connectée à vos données.**

fleet permet à tout un département d'adopter des agents IA sans perdre le
sommeil : exécution locale isolée en sandbox, chaque tour comptabilisé par
rapport à un budget, chaque identifiant conservé côté serveur et chaque
configuration opérationnelle versionnée pour tourner à nouveau demain — pour la
personne suivante, selon un calendrier. Sous licence MIT, sur votre
infrastructure : votre calcul, vos données, votre savoir-faire. Vous détenez vos
moyens de production.

## Voir en action

Une seule histoire, quatre surfaces : **discutez-en dans le Chat, configurez des
Patrols qui interviennent à heure fixe, exécutez des Background tasks sans
interface et pilotez la même flotte depuis votre terminal.** Ces captures
automatisées rendent l'application web et le client terminal livrés à partir de
jeux de données déterministes ([comment elles sont générées](../generating-demo-gif.md)).

**Chat — discuter et planifier le travail** _(capture automatisée)_

![Interface de chat Fleet — plan de lancement client sur six semaines avec responsables et calcul de chiffre d'affaires](../screenshots/web/chat.png)

**Patrols — des discussions qui reviennent selon un calendrier** _(capture automatisée)_

![Fleet Patrols — patrouille récurrente dans le chat vérifiant le rythme des affaires et les dépenses les jours ouvrés](../screenshots/web/patrols.png)

**Background tasks — exécution sans interface, sans chat** _(capture automatisée)_

![Fleet Background tasks — créneaux d'agents, compteurs de tâches, minuteurs en attente et exécutions planifiées](../screenshots/web/orchestrator.png)

**Chat en terminal (`fleet chat`) — la même flotte, depuis votre shell** _(capture automatisée)_

![Chat terminal Fleet — triage d'échecs de tâches planifiées affiché dans la TUI](../screenshots/tui/chat.png)

Plus : [toutes les captures automatisées](../screenshots/).

## Sommaire

- [Voir en action](#voir-en-action) · [Pourquoi fleet](#pourquoi-fleet) · [Prêt à l'emploi](#prêt-à-lemploi) · [Conçu pour la confiance](#conçu-pour-la-confiance--délégation-gouvernée-et-auditable) · [Architecture en un coup d'œil](#architecture-en-un-coup-dœil) · [Standards](#standards)
- [Le bundle client-config](#le-bundle-client-config--votre-propriété-intellectuelle-dagent-est-portable) · [Développement](#développement) · [Déploiement](#déploiement) · [Exploiter fleet](#exploiter-fleet) · [Documentation](#documentation)
- [Développé par Elcano](#développé-par-elcano-support-commercial) · [Contribuer](#contribuer) · [Remerciements](#remerciements) · [Licence](#licence)

## Pourquoi fleet

Si votre équipe revient sans cesse aux mêmes recettes d'agents — mêmes prompts,
mêmes outils connectés, mêmes garde-fous — fleet est l'endroit où les
standardiser.

- **N'importe quel modèle.** fleet exécute sa propre boucle d'agent native et
  vous permet de choisir le **meilleur modèle pour chaque tâche** au lieu de
  vous enfermer chez un seul fournisseur. Vous décidez, **au niveau du modèle**,
  qui voit vos données — tâche par tâche — et vous pouvez changer d'avis demain.

- **Isolé en sandbox par défaut.** Toute exécution locale générée par le modèle
  — bash, Python et E/S fichiers — tourne en sandbox : Podman sans root par
  défaut ou un pod Kubernetes éphémère. **Il n'existe aucun raccourci pour la
  contourner.** Les appels MCP constituent une exception documentée de courtier
  côté hôte, exécutée par un sous-processus dédié, de sorte que leurs
  identifiants n'entrent jamais dans la sandbox ni dans le contexte du modèle
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Deux niveaux d'isolation, une ligne de configuration.** Définissez
  `sandbox.runtime: kata` (ou `libkrun`) et chaque conteneur sandbox devient une
  **microVM KVM dédiée** (une par tour / exécution planifiée / conversation REPL
  persistante) — s'en échapper exige désormais une CVE d'hyperviseur, non une
  évasion de conteneur ; avec vérification préalable fail-closed au démarrage.
  [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Coûts maîtrisés.** **Plafonds** de coût et de jetons par tour, limite
  d'itérations et délai d'expiration — appliqués strictement, pas seulement
  indicatifs. Une boucle emballée coûte un tour plafonné, pas une facture
  illimitée.

- **Connecté à vos données.** fleet parle [MCP](#standards) : un catalogue de
  connecteurs par déploiement avec identifiants multi-comptes relayés côté hôte,
  sélection d'outils par tâche et connexions MCP hébergées par utilisateur.

- **Vos configurations, empaquetées.** Personas, playbooks, skills, connecteurs,
  charte visuelle et modèles par défaut vivent dans un **bundle client-config**
  versionné (voir ci-dessous) — standardisez une fois, réutilisez partout.

- **Sous licence MIT et observable.** Événements d'observateur structurés pour
  chaque tour — chaque appel d'outil, résultat, nombre de jetons et coût — afin
  que vous sachiez toujours ce qu'un agent a fait et ce que cela a coûté.

## Prêt à l'emploi

fleet est opérationnel dès le premier jour — les briques de plateforme que vous
devriez autrement assembler vous-même sont déjà intégrées, testées et gouvernées
par le même noyau :

- **Une bibliothèque de connecteurs MCP à deux classes de confiance.** Les
  connecteurs de votre bundle tournent comme opérations fixes de courtier côté
  hôte (et non comme code sandbox généré par le modèle), et un répertoire curaté
  de **centaines de serveurs MCP vérifiés hébergés par des éditeurs** (GitHub,
  Google, Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) est
  accessible en un clic OAuth — chacun explicitement badgé *Bundled* ou
  *Third-party* afin que les utilisateurs sachent ce qu'ils autorisent
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Les `http_tools` en ligne
  couvrent les cas où il suffit d'appeler un point de terminaison REST sans
  sous-processus MCP.
- **Un véritable ordonnanceur, pas un habillage de cron.** Files prioritaires
  avec anti-famine, réessais limités aux erreurs transitoires avec backoff,
  suivi des SLA, file dead-letter + rejeu, limites de sandbox par tâche, sortie
  JSON structurée (`output_schema`), flux SSE d'exécution en direct, traitement
  par lot/import/export et vue des prochaines exécutions. Tous les réglages et
  valeurs par défaut : [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Surface d'automatisation pour votre propre écosystème.** Clés API typées +
  API HTTP spécifiée en OpenAPI pour mettre en file et consommer des tâches
  d'agents gouvernées depuis CI, cron, bots ou d'autres tâches
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)) ; webhooks HMAC
  entrants et déclencheurs e-mail pour lancer du travail ; notifications
  sortantes par webhook signé, e-mail ou notification push navigateur à la fin.
- **Une mémoire fiable.** Mémoire utilisateur typée et dotée de provenance,
  écritures soumises à approbation, cycle de vie épinglage/retrait et
  remplacement confirmé par un humain ([`docs/MEMORY.md`](../MEMORY.md)).
- **Surfaces d'équipe.** Projets/espaces avec instructions partagées +
  connecteurs curatés + mémoire partagée, RBAC d'équipe, liens de partage en
  lecture seule, branchement de conversations et étiquettes de conversation.
- **Portes de qualité pour vos agents.** Un vérificateur optionnel en fin
  d'exécution qui contrôle le travail d'une exécution planifiée par rapport à sa
  tâche avant de la comptabiliser comme réussie (actif lorsqu'un modèle de
  repli ou de vérification est configuré,
  [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)) ; analyse d'erreurs par
  exécution ; masquage optionnel des données personnelles (PII).
- **Trois modes de travail, plus un client terminal.** **Chat** (*En discuter*),
  **Patrols** (*Discussions qui reviennent selon un calendrier* via le Patrol
  Launchpad guidé ou `chat_patrol`), **Background tasks** (*Exécutions sans
  chat*) et un client terminal complet (`fleet chat`) — autant de vues légères
  au-dessus de la même API gouvernée.
- **18 langues d'interface intégrées, dont prise en charge RTL complète.**
  L'interface web est livrée localisée en 18 langues — anglais, espagnol,
  portugais, allemand, français, italien, néerlandais, polonais, turc, russe,
  ukrainien, hindi, bengali, chinois simplifié, japonais, coréen, arabe et
  hébreu — avec prise en charge complète de la mise en page de droite à gauche
  (RTL) pour l'arabe et l'hébreu d'origine.

## Conçu pour la confiance : délégation gouvernée et auditable

La difficulté de l'adoption des agents n'est plus technique — les véritables
freins sont humains : *est-ce que cela fonctionne, puis-je lui faire confiance
et suis-je prêt à céder le contrôle ?* fleet mérite chaque « oui » par
l'ingénierie, pas par des promesses : sandboxes, budgets, approbations et
traces vérifiables.

**Peut-il faire le travail de manière reproductible ?** Toute la configuration de
l'agent — prompts, personas, playbooks, skills, connecteurs, modèles par défaut
— forme un **bundle versionné** (un simple dépôt git), afin que la configuration
qui a fonctionné tourne à nouveau la fois suivante, pour la personne suivante,
selon un calendrier. Chaque tour diffuse des **événements d'observateur**
structurés (chaque appel d'outil, résultat, jetons, coût), pour juger le travail
à sa trace et non uniquement à sa réponse finale.

**Dois-je lui confier cette tâche ?** Des limites qui se déclenchent réellement
— plafond de coût, plafond de jetons, limite d'itérations, délai d'expiration —
et une piste d'audit persistée par tour. fleet maîtrise l'exécution de bout en
bout : il n'existe aucun agent auto-exécuté qu'il ne ferait qu'observer, de
sorte que le journal consigne ce qui a réellement tourné.

**Suis-je à l'aise pour céder le contrôle ?** L'agent n'a aucun pouvoir direct :
chaque appel d'outil local généré par le modèle passe par la sandbox sous
politique de l'hôte (optionnellement une microVM KVM), les identifiants restent
côté hôte, et les actions sensibles déclenchent une **carte d'autorisation/refus
avec refus par défaut** dotée de règles de session ciblées (par outil ou motif
d'argument), d'approbations groupées avec restriction des arguments de liste et
d'un interrupteur explicite **Auto-approve** (`⚡`) activé par un humain par
conversation (jamais à l'échelle de l'espace de travail ni élevé par le modèle ;
les e-mails sortants vers des tiers, les approbations exclusives au gestionnaire
et les outils `critical_tool_no_session_approval` exigent toujours une carte
explicite). Les **Patrols** (`chat_patrol` — discussions qui interviennent selon
un calendrier récurrent ou un minuteur unique via le Patrol Launchpad ou la
barre Patrol dans le chat) conservent la transcription, les fichiers d'espace de
travail, l'état Python et les connecteurs, pré-approuvent les e-mails de
synthèse adressés uniquement au propriétaire de la conversation et retiennent
les actions sensibles non approuvées sur des cartes valables 24 heures qui
reprennent automatiquement le tour de patrouille une fois approuvées
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)). Les
tâches d'arrière-plan sans interface restent fail-closed — isolées du réseau par
défaut avec un vérificateur en fin d'exécution
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). La frontière d'espace
d'adressage MCP hors processus est active pour les serveurs MCP du bundle, les
outils HTTP en ligne et les clients MCP hébergés par exécution. Les points de
terminaison HTTP explicites OAuth/connecteurs MCP distants restent dans le code
du plan de contrôle côté parent
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Une réserve à
respecter : les serveurs MCP propres au bundle côté hôte *reçoivent* des
identifiants relayés par conception — traitez donc l'accès en écriture au bundle
comme un accès de production ([`SECURITY.md`](../../SECURITY.md)).

## Architecture en un coup d'œil

Un seul processus `fleet` fait tourner le **chat interactif en temps réel**
(diffusé en SSE) et un **moteur d'ordonnancement** pour les tâches d'agents
récurrentes en arrière-plan — tous deux pilotés par **un** moteur d'exécution
d'agent unifié (`internal/agentcore`), et tous deux exécutant leurs appels
d'outils dans la **même** sandbox : Podman sans root sur la machine par défaut,
ou pods éphémères sous `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standards

fleet repose sur des protocoles ouverts :

- **[MCP](https://modelcontextprotocol.io)** — le catalogue de connecteurs
  (stdio + HTTP), ainsi que OAuth par utilisateur vers des serveurs MCP hébergés
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** et
  **[Agent Plugins](https://agent-plugins.org)** — capacités empaquetées
  chargées depuis `skills/` et `plugins/` du bundle
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — appelez fleet comme agent ou déléguez à
  des agents A2A distants. Désactivé par défaut (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` permet aux clients
  ACP (Zed, JetBrains, Neovim, Emacs) de piloter des tours fleet gouvernés,
  ainsi qu'à Buzz via
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), un
  adaptateur séparé qui ne fait pas partie de fleet ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — l'API HTTP de l'orchestrateur
  ([`docs/openapi.yaml`](../openapi.yaml)), générée à partir du routeur et d'un
  catalogue de routes, dont dérivent les types de l'application web ; la CI
  échoue en cas de dérive ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)).
  Les routes de chat sont documentées dans
  [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## Le bundle client-config : votre propriété intellectuelle d'agent est portable

fleet n'embarque **aucun** contenu spécifique à un client. Tout ce qui définit
le comportement de vos agents réside dans un **bundle client-config** — un
simple dépôt git ou répertoire vous appartenant (`FLEET_CLIENT_CONFIG_DIR`), et
non dans la base de données ou le binaire de fleet :

- **`manifest.yaml`** — charte visuelle, modèles par défaut, catalogue MCP, politique d'outils, bloc sandbox
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — prompts de base, profils d'agents, playbooks
- **`skills/`** et **`plugins/`** — [Agent Skills et Agent Plugins](#standards)
- **`mcp/`** — vos connecteurs MCP (+ `requirements.txt`)
- **`sandbox/Containerfile`** — l'image exacte dans laquelle s'exécutent vos appels d'outils

Ces fichiers encodent le fonctionnement réel de votre organisation : en être
pleinement propriétaire compte. Versionnée et fondée sur des protocoles ouverts,
votre configuration vous suit — forkez-la par équipe, partagez-la entre
organisations ou branchez-la sur une autre plateforme compatible MCP. Contrat :
[`config/default/README.md`](../../config/default/README.md).

Trois façons de démarrer : **démarrer à nu** (le bundle générique intégré au
dépôt — idéal pour un premier aperçu), **forker un modèle public**
([`example-config`](https://github.com/ElcanoTek/example-config) pour une seule
machine,
[`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
pour un cluster — deux pairs, pas un parent et son enfant), ou **pointer vers
votre propre dépôt privé** (la machine a besoin d'un PAT granulaire en lecture
seule pour le cloner).
`bootstrap --client-config <git-url[#sha-or-tag]|path>` l'installe ; **épinglez
la référence en production** — le bundle tourne côté hôte sous l'identité du
service ([`SECURITY.md`](../../SECURITY.md)), si bien qu'une modification du
bundle doit être une action délibérée de l'opérateur et non un pull silencieux.

## Développement

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Pour le flux complet de compilation et de test (les suites Go adossées à
Postgres, l'application web, les suites e2e Playwright) et la carte de
l'arborescence, voir [`AGENTS.md`](../../AGENTS.md) ;
[`ONBOARDING.md`](../../ONBOARDING.md) couvre le parcours du clonage au premier
tour.

### Exécuter une tâche localement (`fleet task run`)

`fleet task run` exécute un **fichier YAML de tâche unique** jusqu'à son terme
en local — sans serveur, sans base de données — à travers le **même moteur
gouverné** que l'ordonnanceur de production (sandbox et courtage d'identifiants
inclus). Un point d'entrée de débogage, pas un second chemin d'exécution.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Voir [`docs/examples/local-task.yaml`](../examples/local-task.yaml) pour le
schéma de tâche (un miroir direct du format de création d'une tâche planifiée).

## Déploiement

fleet fonctionne comme **un** seul processus `fleet` sur **un hôte unique
dimensionné verticalement** : le même processus sert l'interface web — une SPA
React compilée dans le binaire — et ses routes `/api/*`, qui appellent en
processus les backends de chat et d'orchestrateur
([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)) ; Caddy le protège en
TLS et route l'API publique `/v1` (ainsi que `/api-info`, la carte d'agent A2A,
`/triggers/*` et `/webhooks/*`) directement vers ces backends. Le modèle mono-hôte
est délibéré : la reprise sur incident repose sur des baux DB à propriétaire
unique et le plafond de workers est un sémaphore par processus, de sorte que
fleet monte en charge sur une machine plus puissante plutôt qu'en multipliant
les réplicas.

Sur une machine Fedora vierge, une seule ligne — elle télécharge la dernière
version signée, la vérifie et lance le bootstrap interactif (service, interface web +
domaine TLS, clé OpenRouter, clé SSO, administrateurs) :

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

En mode non interactif, passez directement les options de bootstrap :

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Pour l'automatisation, téléchargez d'abord le script afin qu'un échec de
téléchargement fasse échouer l'étape (un pipe vers `bash` retourne 0 sur un
téléchargement vide), et alimentez stdin depuis `/dev/null` pour qu'un runner
allouant un TTY ne laisse pas le bootstrap en attente d'une saisie :

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Ensuite, utilisez `fleet status`, `sudo fleet doctor` et `sudo fleet update` (le
dépôt cloné et les binaires installés appartiennent à root). Note de conception :
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Guide de déploiement complet** — dimensionnement de l'hôte, la pile web +
Caddy/TLS en une commande, le fichier d'environnement et toutes les options :
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Environnement Kubernetes ?** fleet propose aussi une voie cluster de premier
ordre ([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)) : un
chart Helm (`deploy/helm/fleet`) pour le plan de contrôle mono-réplica, avec des
sandboxes d'agents exécutées en **pods éphémères** via
`FLEET_SANDBOX_BACKEND=kubernetes` — même boucle, même modèle de sécurité, un
seul changement de backend. Voir
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Exploiter fleet

Le cycle de vie opérationnel est **bootstrap → update → status**, sur une seule
machine. Le serveur tourne via `fleet serve` ; chaque autre verbe relève de la
CLI opérateur idempotente (chacun est un script shell dans `scripts/` enveloppé
par une sous-commande `fleet`). Chaque service exécute ses propres migrations au
démarrage.

| Verbe | Ce qu'il fait |
|---|---|
| `fleet bootstrap` | provisionner une machine (Postgres, binaire de release signé, systemd, web + TLS optionnel) — sans Go ni Node |
| `fleet update` | installer la dernière release signée : vérifier, permuter atomiquement, redémarrer, contrôler la santé, rollback automatique en cas d'échec |
| `fleet release rollback` | restaurer le binaire précédent (`fleet.prev`), redémarrer, contrôler la santé |
| `fleet status` / `fleet diagnose` | bilan de santé rapide / archive de support anonymisée |
| `fleet doctor` | diagnostiquer **et réparer** les dérives système (paquets, prérequis podman, dérive d'unités ; également visible en lecture seule dans Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | cycle de vie du service |
| `fleet chat [--email you@org]` | TUI terminal pour l'agent (jeton lu automatiquement sur la machine) |
| `fleet backup` / `fleet restore` | reprise après sinistre ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | installer et activer les timers systemd quotidiens de sauvegarde/maintenance sur une machine existante ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | identité de build — release datée + révision, ex. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Manuel opérateur complet** — fichier d'environnement, checkout client-config,
chaque verbe en détail, journaux de processus et sauvegarde/restauration :
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Documentation

Les références détaillées se trouvent dans [`docs/`](../) afin que ce README
reste un guide d'orientation et non un manuel :

| Document | Ce qu'il couvre |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Guide de déploiement complet — dimensionnement de l'hôte, pile web + Caddy/TLS en une commande, options |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Releases : datées (`vYYYY.MM.DD.N`), taguées automatiquement à chaque push vert sur `main`, personne ne saisit de numéro de version |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes comme voie de premier ordre — chart Helm, backend sandbox `kubernetes` (sandboxes d'agents en pods éphémères), guide kind + checklist de production |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Manuel opérateur — fichier d'environnement, checkout client-config, chaque verbe du cycle de vie |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Chaque variable d'environnement — type, valeur par défaut, secrète ou non — générée depuis le registre de configuration ; `fleet config explain` affiche les valeurs d'une machine |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Mécanique du runtime d'agent — sandbox par tour, plafonds, compaction, vérificateur, artefacts |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Runtimes OCI de sandbox — niveaux d'isolation `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Reprise après sinistre — sauvegarde + restauration des deux magasins |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Signature HMAC des webhooks · suite de tests + couche LLM simulé |
| [`docs/SCANNING.md`](../SCANNING.md) | La pile d'analyse de sécurité — quel scanner couvre quoi et ce qui bloque réellement un merge |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | L'API HTTP comme socle d'automatisation — clés, lancement de jobs, consommation de sortie structurée |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | Le catalogue de connecteurs — classes de confiance Bundled vs Third-party |
| [`docs/README.md`](../README.md) | Index complet de la documentation — chaque note de conception, runbook et ADR, par question |
| [`docs/adr/`](../adr/) | Architecture Decision Records — le *pourquoi* derrière les invariants non négociables |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Signaler une vulnérabilité · workflow de contribution + contrôles CI |

## Développé par Elcano (support commercial)

fleet est développé par **ElcanoTek**. Tout ce que contient ce dépôt constitue
la plateforme complète sous licence MIT — il n'existe pas d'édition entreprise
verrouillée. Ce qu'ajoute un **accompagnement Elcano**, c'est l'équipe qui l'a
bâtie, intervenant au cœur de votre stack :

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Tout ce dépôt constitue la plateforme open-source fleet complète ; un accompagnement Elcano ajoute des connecteurs MCP sur mesure, des intégrations de données, des capacités complémentaires, de l'ingénierie déployée sur le terrain, des workflows prêts pour la production et du support" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Ingénierie déployée sur le terrain.** Les ingénieurs d'Elcano s'intègrent à
  votre équipe, reprennent les workflows que vos collaborateurs exécutent déjà
  dans le chat et les rendent prêts pour la production : planifiés, supervisés,
  budgétés et vérifiés.
- **Connecteurs MCP sur mesure et intégrations de données.** Des connecteurs
  conçus spécifiquement pour les systèmes où vit réellement votre activité —
  développés, sécurisés par courtage d'identifiants et maintenus pour votre
  déploiement.
- **Capacités complémentaires.** Des agents et services qu'Elcano développe et
  opère au-delà de ce dépôt — agents natifs e-mail, outils de supervision et
  d'analyse et autres briques métier, empaquetés dans votre bundle
  client-config.
- **Déploiement, support et exploitation.** Des flottes mises en place sur votre
  infrastructure et maintenues en bonne santé — mises à jour, images sandbox et
  changements de modèles validés par des évaluations avant déploiement.

Les missions clients ne rétrécissent pas le dépôt : le travail propre à chaque
client vit dans son bundle de configuration, et les améliorations de la
plateforme atterrissent ici, en open source.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Contribuer

Les contributions sont les bienvenues — consultez
[`CONTRIBUTING.md`](../../CONTRIBUTING.md) pour le workflow de compilation/test,
les conventions de branches/PR et les contrôles CI. Veuillez également lire le
[`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Pour signaler un problème de
sécurité en privé, consultez [`SECURITY.md`](../../SECURITY.md).

## Remerciements

fleet s'appuie sur d'excellents projets open source et standards ouverts. Merci
aux équipes et communautés qui les font vivre :

- **[Podman](https://github.com/containers/podman)** — conteneurs sans root et
  sans démon — le backend sandbox par défaut dans lequel s'exécute chaque appel
  `bash`, `run_python` et d'E/S fichiers généré par le modèle.
- **[Kata Containers](https://katacontainers.io)** et
  **[libkrun](https://github.com/containers/libkrun)** — les runtimes OCI
  derrière le niveau optionnel d'isolation par hyperviseur de fleet : définissez
  `sandbox.runtime` et chaque conteneur sandbox devient une microVM KVM dédiée
  avec son propre noyau invité, en s'intégrant sans changement au même appel
  Podman.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` est l'image de base
  de la sandbox par défaut, et nous pensons que c'est la base la plus sûre pour
  ce rôle : une image volontairement légère (surface d'attaque réduite), adossée
  à l'une des chaînes de réponse aux CVE les plus rapides toutes distributions
  confondues, avec toute la pile data Python installée sous forme de **RPM
  Fedora signés** plutôt que via `pip` à l'exécution — une seule chaîne
  d'approvisionnement auditée, pas un millier d'archives PyPI. fleet suit le tag
  rolling afin que chaque reconstruction sur la machine récupère les correctifs
  récents, et les analyses Grype vérifient cet engagement.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** et
  **[Agent Plugins](https://agent-plugins.org)** — les standards ouverts pour
  les outils, les capacités empaquetées et les bundles portables qui les
  transportent. fleet parle MCP (stdio + HTTP) via un catalogue à courtage
  d'identifiants et charge skills et plugins directement depuis le bundle
  client-config.
- **[A2A](https://a2a-protocol.org)** et
  **[ACP](https://agentclientprotocol.com)** — les spécifications ouvertes
  agent-à-agent et agent-client utilisées par fleet pour dialoguer avec d'autres
  agents et avec les clients dans lesquels les utilisateurs travaillent déjà.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet s'appuie de bout
  en bout sur la pile charm :
  **[Fantasy](https://github.com/charmbracelet/fantasy)** est le framework Go
  sous la boucle d'exécution d'agent multi-fournisseur, et le client terminal
  `fleet chat` est construit avec
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** et
  **[Glamour](https://github.com/charmbracelet/glamour)** — tandis que
  **[vhs](https://github.com/charmbracelet/vhs)** enregistre la démo TUI du
  README et **[freeze](https://github.com/charmbracelet/freeze)** génère ses
  captures statiques.
- **[OpenRouter](https://openrouter.ai)** — routage de modèles unifié et
  indépendant du fournisseur qui soutient l'approche de fleet : « n'importe quel
  modèle, le bon pour chaque tâche ».

## Licence

fleet est distribué sous [licence MIT](../../LICENSE).

L'interface web intègre des fichiers du **système de design Flag** — Copyright
(c) 2026 ElcanoTek, Inc. — MIT, recensés avec leurs empreintes dans
[`flag.lock`](../../flag.lock) ; le texte de licence les accompagne dans
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). Ses polices
conservent leurs propres licences (Nebula Sans : SIL OFL 1.1 ; Hack : MIT +
Bitstream Vera), qui accompagnent les fichiers de polices dans
`web/src/app/fonts/`.

Icônes : certains glyphes de `core-icons.svg` de Flag sont inspirés de Lucide
(https://lucide.dev), licence ISC — la mention complète est conservée en tête du
sprite intégré (`web/public/icons/core-icons.svg`).
