# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | **Polski** | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Uniwersalna flota agentów uruchamiana samodzielnie — dowolny model, w piaskownicy,
w ramach budżetu, połączona z Twoimi danymi.**

fleet to sposób, w jaki cały dział wdraża agentów AI bez bezsennych nocy: lokalne
wykonywanie kodu w piaskownicy, każda tura rozliczana względem budżetu, wszystkie
poświadczenia przechowywane po stronie serwera, a każda działająca konfiguracja
wersjonowana tak, aby jutro zadziałała ponownie — dla kolejnej osoby, według
harmonogramu. Na licencji MIT, na Twojej infrastrukturze: Twoja moc obliczeniowa,
Twoje dane, Twoje know-how. Jesteś właścicielem środków produkcji.

## Zobacz w działaniu

Jedna historia, cztery powierzchnie: **omów to w Chat, ustaw Patrols sprawdzające
według harmonogramu, uruchamiaj bezinterfejsowe Background tasks i steruj tą samą
flotą z terminala.** Te automatyczne zrzuty ekranu pokazują dostarczaną aplikację
webową i klienta terminalowego na deterministycznych danych testowych
([jak są generowane](../generating-demo-gif.md)).

**Chat — omów zadanie i zaplanuj pracę** _(automatyczny zrzut ekranu)_

![Interfejs czatu Fleet — sześciotygodniowy plan wdrożenia klienta z właścicielami i kalkulacją przychodów](../screenshots/web/chat.png)

**Patrols — czaty, które meldują się według harmonogramu** _(automatyczny zrzut ekranu)_

![Fleet Patrols — cykliczny patrol w czacie sprawdzający tempo sprzedaży i wydatki w dni robocze](../screenshots/web/patrols.png)

**Background tasks — działanie w tle, bez czatu** _(automatyczny zrzut ekranu)_

![Fleet Background tasks — sloty agentów, liczniki zadań, uśpione timery i zaplanowane uruchomienia](../screenshots/web/orchestrator.png)

**Czat w terminalu (`fleet chat`) — ta sama flota, z Twojej powłoki** _(automatyczny zrzut ekranu)_

![Czat terminalowy Fleet — analiza awarii zaplanowanego zadania w interfejsie TUI](../screenshots/tui/chat.png)

Więcej: [wszystkie automatyczne zrzuty ekranu](../screenshots/).

## Spis treści

- [Zobacz w działaniu](#zobacz-w-działaniu) · [Dlaczego fleet](#dlaczego-fleet) · [Gotowe od pierwszego dnia](#gotowe-od-pierwszego-dnia) · [Zaprojektowane z myślą o zaufaniu](#zaprojektowane-z-myślą-o-zaufaniu-zarządzana-i-audytowalna-delegacja) · [Architektura w skrócie](#architektura-w-skrócie) · [Standardy](#standardy)
- [Pakiet client-config](#pakiet-client-config-własność-intelektualna-twoich-agentów-jest-przenośna) · [Rozwój](#rozwój) · [Wdrożenie](#wdrożenie) · [Zarządzanie fleet](#zarządzanie-fleet) · [Dokumentacja](#dokumentacja)
- [Stworzone przez Elcano](#stworzone-przez-elcano-wsparcie-komercyjne) · [Współtworzenie](#współtworzenie) · [Podziękowania](#podziękowania) · [Licencja](#licencja)

## Dlaczego fleet

Jeśli Twój zespół stale wraca do tych samych przepisów na agentów — tych samych
promptów, tych samych podłączonych narzędzi, tych samych barier ochronnych —
fleet to miejsce, w którym je ustandaryzujesz.

- **Dowolny model.** fleet uruchamia własną natywną pętlę agentową i pozwala wybrać
  **najlepszy model do każdego zadania** zamiast przywiązywać się na sztywno do
  jednego dostawcy. To Ty decydujesz **na warstwie modelu**, kto widzi Twoje dane —
  zadanie po zadaniu — i jutro możesz zmienić zdanie.

- **Domyślnie w piaskownicy.** Lokalny kod generowany przez model — bash, Python
  oraz operacje wejścia/wyjścia na plikach — wykonuje się w piaskownicy: domyślnie
  w bezuprawnieniowym Podman albo w efemerycznym podzie Kubernetes. **Nie ma żadnej
  drogi na skróty.** Wywołania MCP są udokumentowanym wyjątkiem realizowanym przez
  broker po stronie hosta w dedykowanym podprocesie, dzięki czemu poświadczenia
  nigdy nie trafiają do piaskownicy ani do kontekstu modelu
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **Dwa poziomy izolacji, jedna linia konfiguracji.** Ustaw
  `sandbox.runtime: kata` (lub `libkrun`), a każdy kontener piaskownicy stanie się
  **dedykowaną mikro-maszyną wirtualną KVM** (jedna na turę / zaplanowane
  uruchomienie / trwałą konwersację REPL) — ucieczka wymaga wówczas podatności CVE
  hiperwizora, a nie przełamania kontenera; przy starcie działa kontrola wstępna w
  trybie fail-closed. [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Koszty pod kontrolą.** **Limity** kosztu i tokenów na turę, limit iteracji oraz
  timeout — egzekwowane, a nie tylko doradcze. Niekontrolowana pętla kosztuje jedną
  ograniczoną turę, a nie otwarty rachunek.

- **Połączenie z Twoimi danymi.** fleet obsługuje [MCP](#standardy): katalog
  konektorów na wdrożenie z poświadczeniami dla wielu kont pośredniczonymi po
  stronie hosta, dobór narzędzi dla każdego zadania oraz połączenia z hostowanymi
  serwerami MCP na poziomie użytkownika.

- **Twoje konfiguracje jako pakiet.** Persony, playbooki, umiejętności (skills),
  konektory, branding i domyślne modele znajdują się w wersjonowanym **pakiecie
  client-config** (zobacz niżej) — ustandaryzuj raz, używaj wszędzie.

- **Licencja MIT i pełna obserwowalność.** Ustrukturyzowane zdarzenia obserwatora
  dla każdej tury — każde wywołanie narzędzia, wynik, liczba tokenów i koszt —
  dzięki czemu zawsze wiesz, co zrobił agent i ile to kosztowało.

## Gotowe od pierwszego dnia

fleet jest gotowy do pracy od pierwszego dnia — elementy platformy, które w
przeciwnym razie musiałbyś składać samodzielnie, są już w pakiecie, przetestowane
i zarządzane przez ten sam rdzeń:

- **Biblioteka konektorów MCP w dwóch klasach zaufania.** Konektory z Twojego
  pakietu działają jako ustalone operacje brokera po stronie hosta (nie kod
  wygenerowany przez model w piaskownicy), a wyselekcjonowany katalog **setek
  zweryfikowanych, hostowanych przez dostawców serwerów MCP** (GitHub, Google,
  Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) jest na wyciągnięcie
  jednego kliknięcia OAuth — każdy wyraźnie oznaczony jako *Bundled* albo
  *Third-party*, aby użytkownicy wiedzieli, na co się decydują
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Wbudowane `http_tools` obsługują
  proste wywołania endpointów REST bez podprocesu MCP.
- **Prawdziwy harmonogram, a nie nakładka na crona.** Kolejki priorytetowe z
  ochroną przed zagłodzeniem, ponawianie wyłącznie błędów przejściowych z
  backoffem, śledzenie SLA, kolejka dead-letter + powtarzanie, limity piaskownicy
  dla pojedynczego zadania, ustrukturyzowany wynik JSON (`output_schema`), strumienie
  uruchomień SSE na żywo, przetwarzanie wsadowe/import/eksport oraz widok
  nadchodzących uruchomień. Każde ustawienie i wartość domyślna:
  [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Warstwa automatyzacji dla Twojego ekosystemu.** Typowane klucze API + HTTP API
  ze specyfikacją OpenAPI do kolejkowania i odbierania zarządzanych zadań agentów z
  CI, crona, botów czy innych zadań ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md));
  przychodzące webhooki HMAC i wyzwalacze e-mail inicjujące pracę; wychodzące
  powiadomienia przez podpisane webhooki, e-mail i powiadomienia push w
  przeglądarce po zakończeniu.
- **Pamięć, której można zaufać.** Typowana pamięć użytkownika z pochodzeniem
  danych, zapisami wymagającymi zatwierdzenia, cyklem życia przypinania/wycofywania
  oraz zastępowaniem potwierdzanym przez człowieka
  ([`docs/MEMORY.md`](../MEMORY.md)).
- **Powierzchnie zespołowe.** Projekty/przestrzenie ze wspólnymi instrukcjami +
  wybranymi konektorami + wspólną pamięcią, zespołowe RBAC, linki do udostępniania
  tylko do odczytu, rozgałęzianie konwersacji oraz etykiety konwersacji.
- **Bramki jakości dla Twoich agentów.** Opcjonalny weryfikator na końcu
  uruchomienia, który ponownie sprawdza wynik zaplanowanego zadania pod kątem
  polecenia, zanim uruchomienie zostanie uznane za udane (aktywny po skonfigurowaniu
  modelu zapasowego lub weryfikującego,
  [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)); analiza błędów na uruchomienie;
  opcjonalna redakcja danych PII.
- **Trzy sposoby pracy oraz klient terminalowy.** **Chat** (*Omów to*),
  **Patrols** (*Czaty meldujące się według harmonogramu* poprzez przewodnik Patrol
  Launchpad lub `chat_patrol`), **Background tasks** (*Uruchomienia bez czatu*)
  oraz pełny klient terminalowy (`fleet chat`) — wszystkie jako lekkie widoki nad
  tym samym zarządzanym API.
- **18 wbudowanych języków interfejsu, w tym pełne wsparcie RTL.** Interfejs webowy
  jest zlokalizowany w 18 językach — angielskim, hiszpańskim, portugalskim,
  niemieckim, francuskim, włoskim, niderlandzkim, polskim, tureckim, rosyjskim,
  ukraińskim, hindi, bengalskim, chińskim uproszczonym, japońskim, koreańskim,
  arabskim i hebrajskim — z pełną obsługą układu od prawej do lewej (RTL) dla
  języka arabskiego i hebrajskiego od razu po instalacji.

## Zaprojektowane z myślą o zaufaniu: zarządzana i audytowalna delegacja

Najtrudniejsza część wdrażania agentów nie jest już techniczna — prawdziwe bariery
są ludzkie: *czy to działa, czy mogę temu zaufać i czy jestem gotów oddać
kontrolę?* fleet zdobywa każde „tak” dzięki inżynierii, a nie obietnicom:
piaskownicom, budżetom, zatwierdzeniom i weryfikowalnym śladom wykonania.

**Czy wykona zadanie — w sposób powtarzalny?** Cała konfiguracja agenta — prompty,
persony, playbooki, umiejętności, konektory, domyślne modele — to **wersjonowany
pakiet** (zwykłe repozytorium git), więc konfiguracja, która zadziałała, uruchomi
się ponownie następnym razem, dla kolejnej osoby, według harmonogramu. Każda tura
strumieniuje ustrukturyzowane **zdarzenia obserwatora** (każde wywołanie narzędzia,
wynik, tokeny, koszt), więc oceniasz pracę na podstawie jej przebiegu, a nie tylko
końcowej odpowiedzi.

**Czy mogę powierzyć mu to zadanie?** Limity, które naprawdę działają — limit
kosztu, limit tokenów, limit iteracji, timeout — oraz trwały ślad audytowy dla
każdej tury. fleet kontroluje wykonanie od początku do końca: nie ma tu
samodzielnie wykonującego się agenta, którego można jedynie obserwować, więc log
zapisuje to, co faktycznie zostało uruchomione.

**Czy czuję się bezpiecznie, oddając kontrolę?** Agent nie ma bezpośrednich
uprawnień: każde lokalne wywołanie narzędzia wygenerowane przez model przechodzi
przez piaskownicę zgodnie z polityką hosta (opcjonalnie mikro-VM KVM), poświadczenia
pozostają po stronie hosta, a wrażliwe akcje wyświetlają **kartę
zezwalaj/odmawiaj w trybie default-deny** z ograniczonymi regułami sesji (według
narzędzia lub wzorca argumentów), grupowane zatwierdzenia z zawężaniem list
argumentów oraz jawny, przełączany ręcznie przez człowieka przełącznik
**Auto-approve** (`⚡`) dla pojedynczej konwersacji (nigdy dla całej przestrzeni
roboczej ani niepodnoszony przez model; wychodzące e-maile do stron trzecich,
zatwierdzenia obsługiwane wyłącznie przez handler oraz narzędzia
`critical_tool_no_session_approval` nadal wymagają jawnej karty). **Patrols**
(`chat_patrol` — czaty meldujące się według cyklicznego harmonogramu lub
jednorazowego timera przez Patrol Launchpad albo pasek Patrol w czacie) zachowują
transkrypcję czatu, pliki przestrzeni roboczej, stan Pythona i konektory, wstępnie
zatwierdzają podsumowania e-mail kierowane wyłącznie do właściciela konwersacji
oraz wstrzymują niezatwierdzone wrażliwe akcje na 24-godzinnych kartach, które po
zatwierdzeniu automatycznie wznawiają turę patrolu
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)).
Bezinterfejsowe zadania w tle pozostają fail-closed — domyślnie odcięte od sieci z
weryfikatorem na końcu uruchomienia
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). Granica przestrzeni adresowej
MCP poza procesem głównym jest aktywna dla serwerów MCP pakietu, narzędzi HTTP
inline oraz hostowanych klientów MCP na uruchomienie. Jawne endpointy HTTP dla
OAuth i konektorów zdalnego MCP pozostają kodem płaszczyzny sterowania w procesie
nadrzędnym ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Jedno
zastrzeżenie, o którym trzeba pamiętać: własne serwery MCP pakietu po stronie hosta
*otrzymują* pośredniczone poświadczenia z założenia, więc traktuj prawo zapisu do
pakietu jak dostęp do produkcji ([`SECURITY.md`](../../SECURITY.md)).

## Architektura w skrócie

Pojedynczy proces `fleet` obsługuje zarówno **interaktywny czat w czasie
rzeczywistym** (strumieniowany przez SSE), jak i **silnik harmonogramu** dla
cyklicznych zadań agentów w tle — oba napędzane przez **jedno** zunifikowane
środowisko uruchomieniowe agenta (`internal/agentcore`) i oba wykonujące wywołania
narzędzi w **tej samej** piaskownicy: domyślnie bezuprawnieniowy Podman na serwerze
lub efemeryczne pody przy `FLEET_SANDBOX_BACKEND=kubernetes`
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standardy

fleet opiera się na otwartych protokołach:

- **[MCP](https://modelcontextprotocol.io)** — katalog konektorów (stdio + HTTP)
  oraz OAuth na użytkownika do hostowanych serwerów MCP
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** oraz
  **[Agent Plugins](https://agent-plugins.org)** — spakowane możliwości ładowane z
  katalogów `skills/` i `plugins/` pakietu
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — wywołuj fleet jako agenta lub deleguj do
  zdalnych agentów A2A. Domyślnie wyłączone (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` pozwala klientom ACP
  (Zed, JetBrains, Neovim, Emacs) uruchamiać zarządzane tury fleet, a Buzz poprzez
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), osobny
  adapter niebędący częścią fleet ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — HTTP API orkiestratora
  ([`docs/openapi.yaml`](../openapi.yaml)), generowane z routera i katalogu tras,
  z którego generowane są też typy aplikacji webowej; CI zgłasza błąd przy
  rozbieżności ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). Trasy czatu są
  opisane w [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md).

## Pakiet client-config: własność intelektualna Twoich agentów jest przenośna

fleet nie zawiera **żadnych** treści specyficznych dla klienta. Wszystko, co
definiuje zachowanie Twoich agentów, znajduje się w **pakiecie client-config** —
zwykłym repozytorium git lub katalogu będącym Twoją własnością
(`FLEET_CLIENT_CONFIG_DIR`), a nie w bazie danych ani binarce fleet:

- **`manifest.yaml`** — branding, domyślne modele, katalog MCP, polityka narzędzi, blok piaskownicy
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — prompty bazowe, profile agentów, playbooki
- **`skills/`** oraz **`plugins/`** — [Agent Skills i Agent Plugins](#standardy)
- **`mcp/`** — Twoje konektory MCP (+ `requirements.txt`)
- **`sandbox/Containerfile`** — dokładny obraz, w którym wykonywane są wywołania Twoich narzędzi

Te pliki zapisują sposób, w jaki naprawdę działa Twoja firma, więc pełna własność
ma znaczenie. Wersjonowana i oparta na otwartych protokołach konfiguracja podąża za
Tobą — zrób jej fork dla każdego zespołu, udostępniaj między organizacjami lub
podłącz do innej platformy obsługującej MCP. Kontrakt:
[`config/default/README.md`](../../config/default/README.md).

Trzy ścieżki na start: **uruchomienie podstawowe** (ogólny pakiet w repozytorium —
dobry na pierwszy rzut oka), **fork publicznego szablonu**
([`example-config`](https://github.com/ElcanoTek/example-config) dla pojedynczego
serwera, [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
dla klastra — równorzędne szablony, nie rodzic i dziecko) albo **wskazanie własnego
prywatnego repozytorium** (serwer potrzebuje tokenu fine-grained PAT tylko do
odczytu, aby je sklonować). `bootstrap --client-config <git-url[#sha-or-tag]|path>`
konfiguruje całość; **przypinaj referencję (ref) na produkcji** — pakiet działa po
stronie hosta z tożsamością usługi ([`SECURITY.md`](../../SECURITY.md)), więc
zmiana pakietu powinna być świadomą decyzją operatora, a nie cichym pullem.

## Rozwój

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Pełny przepływ budowania i testowania (zestawy testów Go oparte na Postgresie,
aplikacja webowa, testy e2e Playwright) oraz mapa struktury katalogów znajdują się
w [`AGENTS.md`](../../AGENTS.md); [`ONBOARDING.md`](../../ONBOARDING.md) opisuje
ścieżkę od klonowania do pierwszej tury.

### Uruchamianie jednego zadania lokalnie (`fleet task run`)

`fleet task run` wykonuje lokalnie **pojedynczy plik YAML zadania** aż do
zakończenia — bez serwera, bez bazy danych — przez **to samo zarządzane środowisko
uruchomieniowe**, którego używa produkcyjny harmonogram (włącznie z piaskownicą i
pośredniczeniem w poświadczeniach). To punkt wejścia do debugowania, nie druga
ścieżka wykonania.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Zobacz [`docs/examples/local-task.yaml`](../examples/local-task.yaml), aby poznać
schemat zadania (lekkie odzwierciedlenie struktury tworzenia zadań zaplanowanych).

## Wdrożenie

fleet działa jako **jeden** proces `fleet` na **pojedynczym, skalowanym pionowo
hoście**: ten sam proces serwuje interfejs webowy — aplikację React SPA
skompilowaną do pliku binarnego — oraz jej trasy `/api/*`, które wywołują backendy
czatu i orkiestratora w ramach tego samego procesu
([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy stoi z przodu z TLS
i kieruje publiczne API `/v1` (oraz `/api-info`, kartę agenta A2A, `/triggers/*` i
`/webhooks/*`) bezpośrednio do tych backendów. Architektura single-host jest
świadomą decyzją — odzyskiwanie po awarii korzysta z dzierżaw DB z jednym
właścicielem, a limit workerów jest semaforem na proces, więc fleet skaluje się
przez przejście na mocniejszy serwer, a nie dokładanie replik.

Na czystej maszynie z Fedora wystarczy jedna linijka — pobiera najnowsze
podpisane wydanie, weryfikuje je i uruchamia interaktywny bootstrap (usługa, UI webowe + domena
TLS, klucz OpenRouter, klucz SSO, administratorzy):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

W trybie nienadzorowanym przekaż flagi bootstrapa:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

W automatyzacji najpierw pobierz skrypt, aby błąd pobierania przerwał krok (potok
do `bash` kończy się kodem 0 przy pustym pobraniu), i przekieruj stdin z
`/dev/null`, żeby runner z przydzielonym TTY nie zawiesił bootstrapa w oczekiwaniu
na odpowiedź:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Następnie korzystaj z `fleet status`, `sudo fleet doctor` i `sudo fleet update`
(repozytorium i zainstalowane pliki binarne należą do root). Nota projektowa:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Pełny przewodnik wdrożeniowy** — dobór zasobów hosta, jednopoleceniowy stos
web + Caddy/TLS, plik env oraz wszystkie opcje:
**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Środowisko Kubernetes?** fleet oferuje także pełnoprawną ścieżkę klastrową
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): wykres Helm
(`deploy/helm/fleet`) dla jednoryplikowej płaszczyzny sterowania, z piaskownicami
agentów działającymi jako **efemeryczne pody** przez
`FLEET_SANDBOX_BACKEND=kubernetes` — ta sama pętla, ten sam model bezpieczeństwa,
jeden przełącznik backendu. Zobacz
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## Zarządzanie fleet

Cykl życia operatora to **bootstrap → update → status** na jednym serwerze. Serwer
działa przez `fleet serve`; każde inne polecenie to idempotentne CLI operatora
(każde jest skryptem powłoki w `scripts/` opakowanym w podpolecenie `fleet`). Każda
usługa przeprowadza migracje samodzielnie przy starcie.

| Polecenie | Co robi |
|---|---|
| `fleet bootstrap` | konfiguruje serwer (Postgres, podpisana binarka wydania, systemd, opcjonalnie web + TLS) — bez Go i Node |
| `fleet update` | instaluje najnowsze podpisane wydanie: weryfikacja, atomowa podmiana, restart, kontrola stanu, automatyczny rollback przy błędzie |
| `fleet release rollback` | przywraca poprzednią binarkę (`fleet.prev`), restartuje, sprawdza stan |
| `fleet status` / `fleet diagnose` | szybki raport stanu / zredagowany pakiet diagnostyczny dla wsparcia |
| `fleet doctor` | diagnozuje **i naprawia** dryf na poziomie serwera (pakiety, wymagania podman, dryf unitów; dostępne także tylko do odczytu w Settings → Admin → System checks) |
| `fleet restart` · `stop` · `logs` | cykl życia usługi |
| `fleet chat [--email you@org]` | terminalowe TUI dla agenta (token odczytywany automatycznie na serwerze) |
| `fleet backup` / `fleet restore` | odzyskiwanie po awarii ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | instaluje i włącza codzienne timery systemd kopii zapasowych/konserwacji na istniejącym serwerze ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | tożsamość kompilacji — wydanie oparte na dacie + rewizja, np. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Pełny podręcznik operatora** — plik env, repozytorium client-config, szczegółowy
opis każdego polecenia, logi procesów oraz kopie zapasowe/odtwarzanie:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Dokumentacja

Szczegółowa dokumentacja znajduje się w [`docs/`](../), dzięki czemu ten plik
README pozostaje przewodnikiem orientacyjnym, a nie instrukcją:

| Dokument | Zakres |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Pełny przewodnik wdrożeniowy — dobór zasobów hosta, jednopoleceniowy stos web + Caddy/TLS, opcje |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Wydania: oparte na dacie (`vYYYY.MM.DD.N`), tagowane automatycznie przy każdym zielonym pushu na `main`, nikt nie wpisuje wersji ręcznie |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Kubernetes jako pełnoprawna ścieżka — wykres Helm, backend piaskownicy `kubernetes` (piaskownice agentów jako efemeryczne pody), instrukcja dla kind + lista kontrolna produkcji |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Podręcznik operatora — plik env, repozytorium client-config, każde polecenie cyklu życia |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Każda zmienna środowiskowa — typ, wartość domyślna, czy jest tajna — generowana z rejestru konfiguracji; `fleet config explain` pokazuje wartości na serwerze |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Mechanika środowiska uruchomieniowego agenta — piaskownica na turę, limity, kompakcja, weryfikator, artefakty |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Środowiska OCI piaskownicy — poziomy izolacji `runc` / Kata / libkrun |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Odzyskiwanie po awarii — kopia zapasowa + odtwarzanie obu magazynów |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Podpisywanie webhooków HMAC · zestaw testów + warstwa fake-LLM |
| [`docs/SCANNING.md`](../SCANNING.md) | Stos skanowania — który skaner odpowiada za co i co faktycznie blokuje merge |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | HTTP API jako warstwa automatyzacji — klucze, uruchamianie zadań, odbieranie ustrukturyzowanych wyników |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | Katalog konektorów — klasy zaufania bundled i third-party |
| [`docs/README.md`](../README.md) | Pełny indeks dokumentacji — każda nota projektowa, podręcznik i ADR według pytań |
| [`docs/adr/`](../adr/) | Architecture Decision Records — *dlaczego* przyjęto nienegocjowalne niezmienniki |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Zgłaszanie podatności · proces współtworzenia + bramki CI |

## Stworzone przez Elcano (wsparcie komercyjne)

fleet jest rozwijane przez **ElcanoTek**. Wszystko w tym repozytorium to kompletna
platforma na licencji MIT — nie ma ukrytej wersji enterprise. **Współpraca z
Elcano** dodaje zespół, który tę platformę zbudował, pracujący bezpośrednio w Twoim
stosie:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Wszystko w tym repozytorium to pełna platforma open-source fleet; współpraca z Elcano dodaje niestandardowe konektory MCP, integracje danych, dodatkowe możliwości, inżynierię wdrożeniową, przepływy gotowe do produkcji oraz wsparcie" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Inżynieria wdrożeniowa (forward-deployed).** Inżynierowie Elcano dołączają do
  Twojego zespołu, biorą przepływy pracy, które Twoi ludzie już uruchamiają w
  czacie, i doprowadzają je do gotowości produkcyjnej: zaplanowane, monitorowane,
  z budżetem i weryfikacją.
- **Niestandardowe konektory MCP i integracje danych.** Dedykowane konektory do
  systemów, w których naprawdę toczy się Twoja praca — zbudowane, z pośrednictwem
  poświadczeń i utrzymywane dla Twojego wdrożenia.
- **Dodatkowe możliwości.** Agenci i usługi, które Elcano buduje i utrzymuje poza
  tym repozytorium — agenci natywnie pracujący z pocztą e-mail, narzędzia do
  monitoringu i analizy oraz inne komponenty dziedzinowe, spakowane do Twojego
  pakietu client-config.
- **Wdrożenie, wsparcie i utrzymanie.** Floty uruchomione na Twojej infrastrukturze
  i utrzymywane w dobrej kondycji — aktualizacje, obrazy piaskownicy i zmiany
  modeli weryfikowane ewaluacjami przed wdrożeniem.

Współpraca nie uszczupla repozytorium: prace specyficzne dla klienta trafiają do
pakietu konfiguracyjnego danego klienta, a ulepszenia platformy lądują tutaj,
otwarcie.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Współtworzenie

Wkład społeczności jest mile widziany — zobacz
[`CONTRIBUTING.md`](../../CONTRIBUTING.md), aby poznać proces budowania i
testowania, konwencje gałęzi/PR oraz bramki CI. Przeczytaj także
[`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md). Aby poufnie zgłosić problem z
bezpieczeństwem, zobacz [`SECURITY.md`](../../SECURITY.md).

## Podziękowania

fleet opiera się na znakomitych projektach open-source i otwartych standardach.
Dziękujemy zespołom i społecznościom, które je tworzą:

- **[Podman](https://github.com/containers/podman)** — bezuprawnieniowe kontenery
  bez demona — domyślny backend piaskownicy, w którym wykonywane jest każde
  wygenerowane przez model wywołanie `bash`, `run_python` oraz operacji na plikach.
- **[Kata Containers](https://katacontainers.io)** oraz
  **[libkrun](https://github.com/containers/libkrun)** — środowiska OCI stojące za
  opcjonalną warstwą izolacji hiperwizorowej fleet: ustaw `sandbox.runtime`, a
  każdy kontener piaskownicy stanie się dedykowaną mikro-VM KVM z własnym jądrem
  gościa, działającą z tym samym wywołaniem Podman bez zmian.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal` jest obrazem bazowym
  domyślnej piaskownicy i uważamy, że to najbezpieczniejsza baza do tego zadania:
  celowo niewielki obraz (mniejsza powierzchnia ataku), wspierany przez jeden z
  najszybszych łańcuchów reagowania na CVE wśród wszystkich dystrybucji, z całym
  stosem danych Pythona instalowanym jako **podpisane pakiety RPM Fedora** zamiast
  `pip` w czasie wykonania — jeden audytowany łańcuch dostaw zamiast tysiąca paczek
  tarball z PyPI. fleet śledzi tag kroczący (rolling), dzięki czemu każda
  przebudowa na serwerze pobiera bieżące poprawki, a skany Grype weryfikują tę
  obietnicę.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** oraz
  **[Agent Plugins](https://agent-plugins.org)** — otwarte standardy dla narzędzi,
  spakowanych możliwości oraz przenośnych pakietów, które je przenoszą. fleet
  obsługuje MCP (stdio + HTTP) przez katalog z pośrednictwem poświadczeń oraz
  ładuje umiejętności i wtyczki prosto z pakietu client-config.
- **[A2A](https://a2a-protocol.org)** oraz
  **[ACP](https://agentclientprotocol.com)** — otwarte specyfikacje agent-to-agent
  i agent-client, których fleet używa do komunikacji z innymi agentami oraz z
  klientami, w których ludzie już pracują.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet korzysta ze stosu
  Charm od początku do końca: **[Fantasy](https://github.com/charmbracelet/fantasy)**
  to framework Go napędzający wielodostawczą pętlę wykonawczą agenta, a klient
  terminalowy `fleet chat` powstał na bazie
  **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** i
  **[Glamour](https://github.com/charmbracelet/glamour)** — z
  **[vhs](https://github.com/charmbracelet/vhs)** nagrywającym demo TUI w README
  oraz **[freeze](https://github.com/charmbracelet/freeze)** renderującym statyczne
  zrzuty ekranu.
- **[OpenRouter](https://openrouter.ai)** — zunifikowany, niezależny od dostawcy
  routing modeli wspierający założenie fleet „dowolny model, właściwy do każdego
  zadania”.

## Licencja

fleet jest udostępniany na [licencji MIT](../../LICENSE).

Interfejs webowy zawiera pliki z **systemu projektowego Flag** — Copyright (c) 2026
ElcanoTek, Inc. — MIT, wymienione wraz z ich skrótami w
[`flag.lock`](../../flag.lock); tekst licencji znajduje się obok nich w pliku
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE). Jego fonty zachowują
własne licencje (Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream Vera), dołączone
do plików fontów w `web/src/app/fonts/`.

Ikony: część glifów w pliku `core-icons.svg` z Flag powstała na wzór Lucide
(https://lucide.dev), licencja ISC — pełna nota licencyjna znajduje się na górze
dołączonego sprite'a (`web/public/icons/core-icons.svg`).
