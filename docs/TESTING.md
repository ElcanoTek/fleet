# Testing fleet

fleet's test suite is the set of CI lanes that gate every pull request, plus a
non-blocking nightly drift canary. This document is the map of those lanes: what
each one checks, the **exact** command CI runs, and how to reproduce it locally.

The guiding principle is **CI == local**: the convenience `make` targets here
delegate to the same commands the workflows run, so "make it green locally" and
"make CI green" are the same act. The source of truth is, and remains, the
workflow files themselves:

- [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) — the one PR gate,
  on pull requests into `main` and pushes to `main` (every job must be green to
  merge; `CI gate` is the single required check). `main` is the only long-lived
  branch — the `dev` integration branch and its separate fast-lane workflow were
  retired in [ADR-0062](adr/0062-trunk-based-development.md), so the full gate
  runs on every PR; see "Which lanes run where" below.
- [`.github/workflows/codeql.yml`](../.github/workflows/codeql.yml) and
  [`.github/workflows/semgrep.yml`](../.github/workflows/semgrep.yml) — the two
  SAST lanes. Both are **reusable** workflows (`on: workflow_call`) with no
  push/PR triggers of their own: `ci.yml` calls them as jobs, so they land in
  `CI gate`. Each also keeps a weekly `schedule`.
- [`.github/workflows/e2e-canary.yml`](../.github/workflows/e2e-canary.yml) —
  the nightly real-model canary (never a PR gate).
- [`.github/workflows/grype-scheduled.yml`](../.github/workflows/grype-scheduled.yml)
  and
  [`.github/workflows/govulncheck-scheduled.yml`](../.github/workflows/govulncheck-scheduled.yml)
  — scheduled, non-blocking re-scans of unchanged code (never PR gates), because
  a CVE/advisory verdict is a function of the clock as well as the commit.
- [`.github/workflows/mcp-catalog-smoke.yml`](../.github/workflows/mcp-catalog-smoke.yml)
  — the nightly check of the built-in MCP directory: dead documentation links
  and a credential-less handshake against every open entry (never a PR gate).

If a command here ever disagrees with those files, the workflow wins — please
fix this doc (and the `make` targets) to match.

Which layer a new test belongs in, the recorded contracts, and the rules a
test has to meet to be able to fail are in
[`TESTING-STRATEGY.md`](TESTING-STRATEGY.md).

## The lanes at a glance

| Lane | CI job | What it gates | Local |
| --- | --- | --- | --- |
| Secret scan | `gitleaks` | No secrets committed | `gitleaks dir . --redact --exit-code 1` |
| Go build | `go` | Release binary compiles (host executor fenced out) | `make compile` |
| Go vet | `go` | `go vet` clean (tagged) | part of `make ci-go` |
| Go lint | `go` | `golangci-lint` full gate (zero findings) | `make lint-go` |
| Python lint | `python` | `ruff check` **and** `ruff format --check` over the 13 Python files | `make lint-python` |
| Go test | `go` | Unit + integration suites + coverage profile (needs Postgres) | `make test` |
| Go coverage | `go` | Coverage profile summarised in the log + job summary (advisory, no threshold) | `make test-cover` |
| Go test -race | `go-race` (two runners) | Race detector on the same suites, minus `./scripts` (sibling job, overlaps `go`; `internal/agentcore` on one runner, the rest on the other) | `make test-race` |
| govulncheck | `go` | Dependency CVEs reachable from fleet | `make govulncheck` |
| Grype (image) | `grype-scan` | CVEs in the sandbox container image (fail on a fixable CRITICAL or HIGH **Fedora RPM**) | see below |
| CodeQL | `codeql` (called workflow) | `security-extended` taint analysis over go / python / javascript-typescript / actions; fails on an unwaived **High-band** finding | not wrapped (see [`CODEQL.md`](CODEQL.md)) |
| Semgrep | `semgrep` (called workflow) | `p/github-actions` + `p/golang` + `p/javascript` + `p/python`; fails on **any** unsuppressed finding | `semgrep scan --config …` (see [`SCANNING.md`](SCANNING.md)) |
| npm CVE audit | `web` | `npm audit`, lockfile-only, over `web/` — fails on any severity except an entry in the reviewed register `web/npm-audit-accepted.json` (ADR-0113) | `cd web && node tools/npm-audit-gate.cjs` |
| Web lint/test/build | `web` | oxlint + `tsc --noEmit` + vitest + `vite build` + a `fleet` binary that must embed that bundle | `make ci-web` |
| HTTP contracts | `contracts` | `docs/openapi.yaml` and `web/src/api/generated/` regenerate from the router + route catalog with no diff; no route without a catalog entry or the reverse ([`HTTP-CONTRACTS.md`](HTTP-CONTRACTS.md)) | `make api-contracts && git diff --exit-code` |
| Playwright (mocked) | `playwright` | Deterministic browser e2e, no backend | `make ci-e2e-mocked` |
| Playwright (live) | `e2e-live` | Real stack + rootless-Podman sandbox, fake LLM | `npm run test:e2e:live` |
| Playwright (canary) | `canary` (nightly) | Fleet default OpenRouter model, drift detection | `npm run test:e2e:canary` |
| MCP catalog smoke | `links` + `smoke` (weekly) | Built-in directory: dead `docs_url` links; open entries still answer fleet's handshake | `make lint-catalog-links`; `FLEET_CATALOG_LIVE=1 go test -run TestCatalogLive ./internal/remotemcp/` |

The fast PR-gate subset (everything except the browser/sandbox e2e lanes) is one
command: `make ci-local`.

## Which lanes run where — one branch, one gate

The table above is [`ci.yml`](../.github/workflows/ci.yml), and it is the
**only** CI lane: it fires on pull requests into `main` and on pushes to `main`,
and `main` is the only long-lived branch. There is no integration branch, no
"fast lane" that defers the slow jobs, and no promotion step at which a deferred
job would run for the first time — every non-docs-only PR gets the whole table,
`-race`, govulncheck, the Grype image scan, both Playwright suites and both SAST
scanners included, and `CI gate` (which `needs` every other job) is the single
required status check on `main`. Dependabot targets `main` too, see
[`dependabot.yml`](../.github/dependabot.yml), so a version bump meets the same
gate as any other change. PRs are squash-merged, and the squash commit is what
`release.yml` tags. Why the repository moved to this shape, and what it retired,
is [ADR-0062](adr/0062-trunk-based-development.md).

> **Historical note.** Until 2026-09-07 work landed on a `dev` integration
> branch first, under a separate `dev-ci.yml` "fast lane" that skipped `-race`,
> govulncheck, Grype and both Playwright suites and deferred them to the
> dev→main promotion PR. That lane's aggregate `Dev gate` was never a required
> status check, so a scanner failure there was a red X beside a mergeable PR —
> the "red-but-not-required" gap that earlier revisions of this document and
> [`SCANNING.md`](SCANNING.md) carried as their largest caveat. Retiring `dev`
> closed it: on `main`, `CI gate` is required, so every job in the table blocks
> the merge.

**One more thing worth knowing about `ci.yml`, because it decides whether the
suite runs at all:** a `changes` job classifies each push/PR as docs-only, and the
heavy jobs (`go`, `python`, `codeql`, `semgrep`, `web`, both Playwright lanes,
`grype-scan`) skip when it says yes. That classifier used to match `*.md` at any
depth plus all of `docs/*`, which swallowed compiled product content — the
`go:embed`'d `builtin_skills/*/SKILL.md` files, the shipped
`config/default/system_prompts/*.md`, and `docs/openapi.yaml` (asserted by
`cmd/fleet/openapi_drift_test.go`) — so a PR touching only a shipped system
prompt or the OpenAPI spec skipped the very tests that validate it while
`CI gate` reported green. It is now an explicit prose allow-list, and `ci-gate`
additionally **refuses to pass over a `skipped` job unless the classifier
actually said docs-only**, so a skip produced by any other cause fails the gate
instead of passing silently.

> **Both triggers matter.** `ci.yml` fires on `pull_request` *and* `push`, and
> the pair is deliberate: the PR run is what gates the merge, and the push run
> is the tree-wide verdict (a `pull_request` CodeQL run is diff-informed, see
> [`SCANNING.md`](SCANNING.md)) and the commit `release.yml` tags. The lesson
> behind it is historical but worth keeping: on the old `dev` lane the
> `pull_request` trigger was added only after a period when PRs into `dev` were
> gated by nothing but CodeQL, which made the branch itself the first thing to
> ever build a change. Every Dependabot PR merged unverified, and a `next`
> 16.3.0 bump landed a TypeScript error that only surfaced at the promotion —
> where it was far more expensive to unpick, because several changes were
> already stacked on it. The web lane was missing from that file entirely for
> the same reason: nothing on `dev` ran `web/` at all. A branch whose PRs are
> not built is a branch that finds out late.

## Convenience targets that mirror CI

The Makefile exposes targets that run the same commands as the CI jobs above.
They delegate to the real commands — they do not reimplement them:

```sh
make govulncheck     # the 'go' job's govulncheck step, verbatim
make ci-go           # the Go jobs locally: build → vet → lint → test → test-race → govulncheck
make ci-web          # the 'web' job: npm ci → lint → vitest → build (in web/)
make ci-e2e-mocked   # the 'playwright' job: the mocked Playwright project (in web/)
make ci-local        # the fast PR gates: ci-go + ci-web (no browser/sandbox e2e)
make verify-live     # the live lane's core flows on an isolated stack (see below)
```

`make ci-go` requires a Postgres test server and the env vars below.
`make ci-e2e-mocked` requires the Playwright Chromium browser (see that section).
The canary lane is not wrapped in a `make` target (it needs a real model key).
The live lane is, as `make verify-live` (next section), which boots the real
stack in isolation; the `npm` scripts documented below run it as CI does.

## `make verify-live`

The end-to-end check AGENTS.md requires before a change that touches the server
or the browser is called done. `scripts/verify-live.sh` boots the real fleet
server built from the working tree, through the same
`scripts/e2e-boot-server.sh` the `e2e-live` job uses, and runs the live
Playwright project against it in headless Chrome:

- `auth.spec.ts`: sign-in (and its refusals);
- `chat-approval.spec.ts`: open a chat, send a message, see the fake model's
  reply (still there after a reload), then answer a real approval card (a
  staged `git push`) and see the approved command's output from the sandbox;
- plus `FLOW=<spec>`: a spec in `web/e2e/live/`, by name (`turn-lifecycle`)
  or path (`web/e2e/live/turn-lifecycle.spec.ts`, `./` allowed; several,
  space- or comma-separated), or `FLOW=all` for the whole live suite. A name
  is letters, digits, `-` and `_` and must exist as `<name>.spec.ts`:
  Playwright reads each path as a regular expression, so anything looser
  could match nothing and still pass.

It is built to run next to a developer's own fleet and next to runs in other
checkouts. Runs in the same checkout share its build outputs (`.e2e-bin`, the
embedded web bundle), so a second one waits on a lock
(`.e2e-verify-live.lock`) until the first is done.

| Concern | What it does |
| --- | --- |
| Database | creates `fleet_verify_<random>` (a `dbname=` query parameter in the DSN is dropped, the DSN's own `sslmode` is kept, and the boot checks the run's DSN really connects to that database before migrating) on `E2E_DATABASE_DSN`, else `FLEET_TEST_DATABASE_URL`, else a throwaway Postgres cluster in its run directory (needs `initdb`); never a server it merely finds on 127.0.0.1:5432; the database is dropped on exit |
| Ports | free 127.0.0.1 ports for the web, chat and orchestrator listeners, the fake model, the outside services and the throwaway cluster, picked per run |
| Model | `cmd/fake-llm` only, via `OPENROUTER_BASE_URL`; no real key |
| Outgoing mail | `cmd/fake-mail`, a connector in the run's bundle: it sends nothing and writes each email to `$E2E_ENV_FILE.mail.jsonl` |
| Outside services | `web/e2e/live/support/outside.mjs`: stand-ins for Slack's Web API and the Microsoft services behind a Teams bot, and the bundle's second email connector, over HTTP, that records instead of sending |
| Environment | an allowlist (toolchain, Podman, Playwright, the test database URLs, `E2E_DATABASE_DSN`, `E2E_BROWSER_CHANNEL`, `FLEET_SSE_BUFFER_DURATION`); every other variable is dropped, cloud credentials, model keys and other `E2E_*` knobs (`E2E_REUSE_DB`, `E2E_SKIP_WEB`, `E2E_CANARY`) included; `FLEET_ENV_FILE=/dev/null`, so neither `./.env.local` nor `/etc/fleet/fleet.env` is read, and the AWS config files point at `/dev/null`. A test database DSN must be a `postgres://` URL |
| Files | logs, the env file, Playwright's results and traces, the sandbox workspaces and fleet's data (fleet runs with that data directory as its working directory, so a relative default such as `EMAIL_ATTACHMENT_DIR=./data/attachments` never touches the checkout) in a new `$TMPDIR/fleet-verify-live.*` directory, deleted after a PASS and kept after a FAIL (the summary prints its path) |
| Browser | Google Chrome (`channel: chrome`) when it is where that channel looks (`/opt/google/chrome/chrome` on Linux; PATH does not count), else Playwright's Chromium; `E2E_BROWSER_CHANNEL=""` forces Chromium |
| Server reuse | none: `E2E_FRESH_SERVER=1` makes Playwright refuse a server already on the port |

Teardown runs on every exit, pass, fail, Ctrl-C or a SIGTERM to the script:
Playwright stops the boot script with SIGTERM (`gracefulShutdown` in
`playwright.config.ts`; its default, SIGKILL, skipped the boot script's
cleanup), whose EXIT trap stops fleet and the fake (SIGINT, fleet's immediate
shutdown, then a bounded wait and SIGKILL; the test server runs with
`FLEET_SHUTDOWN_GRACE_SECONDS=0`, so a turn still running cannot hold it in the
deployment drain; the fake gets SIGTERM), removes this run's sandbox
containers, drops the database and stops the throwaway cluster. Playwright runs
in a process group of its own, so Ctrl-C reaches only `verify-live.sh`, which
passes exactly one signal on (a second SIGINT makes Playwright skip that
shutdown). `verify-live.sh` then stops the boot script's process group if it is
still there (Ctrl-C during the build), kills any server left in its pid file,
and repeats the container, database and cluster cleanup. The last line is
`verify-live: PASS · <specs> · <seconds>s` or `verify-live: FAIL (exit N) …`
with where the logs are, and the exit code is non-zero on FAIL. Teardown that
does not finish is a FAIL too: if a sandbox container still mounts this run's
workspace after cleanup, the database cannot be dropped, the throwaway
cluster is still running or the run directory cannot be removed, a passing run
prints `verify-live: teardown left …` for each and exits 1.

Prerequisites: go, node + npm, rootless Podman with pasta, psql, a test
database URL or `initdb`/`pg_ctl` (found under `/usr/lib/postgresql/*/bin` on
Debian and Ubuntu too), and Chrome or Playwright's Chromium
(`cd web && npx playwright install chromium`). The sandbox image
(`localhost/fleet-sandbox:latest`) is built on first use if absent, which takes
several minutes once; after that a run takes about a minute.

CI does not run `make verify-live` as a job of its own: the `e2e-live` job
already boots the same stack on every PR and runs the whole live suite,
`chat-approval.spec.ts` included, so a separate job would run the same flows
twice.

## Prerequisites

- **Go** — 1.21 or newer. You do not need the exact patch release pinned in
  `go.mod` (CI reads `go-version-file: go.mod`): the Makefile exports
  `GOTOOLCHAIN=auto`, so the
  pinned toolchain is downloaded on demand. 1.21 is the floor only because
  that is when `GOTOOLCHAIN` — and therefore the ability to fetch — landed.
- **TypeScript 7 and oxlint, not TypeScript 6 and ESLint.** The web tier runs
  TypeScript 7 — the native Go compiler — everywhere: `npm run typecheck` and
  editors. Nothing keeps a TS 6 around. (The history below was written under
  Next.js; since [ADR-0091](adr/0091-go-serves-the-browser-tier.md) the web
  tier is a Vite SPA, oxlint's `nextjs` plugin and the
  `no-html-link-for-pages` override are gone, and `vite build` does no type
  checking at all.)

  That required replacing ESLint, and it is worth recording why, because
  "just upgrade TypeScript" does not work. On TS 7 `npm ci` succeeds,
  `tsc --noEmit` is clean and `next build` succeeds — only ESLint failed, with
  an explicit refusal: *"typescript-eslint does not support TS 7.0"*. TS 7 is
  the native Go rewrite (a ~3.6 MB shim around a platform binary, shipping
  `tsc` but no `tsserver`), so the JS compiler API typescript-eslint is built
  on is not there. typescript-eslint targets TS >= 7.1, skipping 7.0
  ([#10940](https://github.com/typescript-eslint/typescript-eslint/issues/10940)),
  and reached this repo only via `eslint-config-next`. The documented
  workaround — keep TS 6 for the linter, add TS 7 under an alias for
  compilation — was rejected: two TypeScripts can disagree about the same code.

  [oxlint](https://oxc.rs) has no such coupling: it is a Rust linter with its
  own TS parser, so the TypeScript version is irrelevant to it. Coverage was
  compared rule by rule before switching, not assumed:

  | plugin | eslint-config-next | oxlint |
  | --- | --- | --- |
  | nextjs | 22 | 21 |
  | typescript | 20 | 39 |
  | react (incl. hooks) | 33 | 42 |
  | jsx-a11y | 6 | 35 |
  | import | 1 | 8 |

  The **one** rule lost is `@next/next/no-location-assign-relative-destination`
  (using `window.location` for internal navigation). Its 17 findings were
  long-standing warnings, and oxlint's `nextjs/no-html-link-for-pages` — which
  it enforces more aggressively than ESLint's config did, catching 8 real cases
  ESLint reported none of — covers the adjacent `<a href>` form of the same
  mistake. Net coverage is up, and that single gap is the honest cost.

  Two consequences to know:

  - **`npm run lint` is no longer type-aware.** oxlint works on TS 7 precisely
    because it does not use the type checker, so the type rules
    `@typescript-eslint` used to contribute now come from `npm run typecheck`,
    which is its own CI step ahead of the build. Types are still gated, just
    by the compiler instead of the linter.
  - **The burn-down is finished — there are no `warn` rules left.** oxlint's
    a11y and Next coverage is far wider than the old gate's, so turning it all
    on at `error` at adoption time would have failed the build on ~121
    pre-existing findings. Eleven rules were set to `warn` instead, covering 55
    findings, so they stayed visible without conflating "adopt TS 7" with "fix
    every a11y issue". All 55 have since been fixed and every one of those rules
    is now `error`; `npm run lint` runs `oxlint --deny-warnings`, so a rule
    re-introduced at `warn` fails the build rather than quietly re-opening the
    backlog. The PR that landed the fixes (in the repository history) records
    what they actually changed. It also passes
    `--report-unused-disable-directives`, so a disable comment that no longer
    silences anything fails the build too instead of lingering.

    Two things worth knowing when reading `.oxlintrc.json`:

    - **It is parsed as JSONC.** `//` comments are accepted and the config is
      still fully applied (verified by running a commented copy through
      `oxlint --config` and confirming a promoted rule still errors), which is
      why the reasoning for each decision lives in the file itself.
    - **`nextjs/no-html-link-for-pages` is scoped off for `*.test.*`**, via an
      `overrides` entry that argues the case on its merits. oxlint's port of the
      rule does not resolve hrefs against the route tree the way upstream
      `@next/next` does — measured, it flags a nonexistent route, an `/api`
      route handler and a `/files/*.pdf` document alike — so in this codebase it
      is a syntactic check on root-relative `<a href>`. That is useful in app
      code and meaningless inside a `vi.mock` factory, which is where the two
      test-file findings were. The override is narrow: in a `.test.tsx` every
      a11y rule still errors and only this one rule drops out.

  Measured on this app: lint **30,418 ms → 607 ms** (~50×), and the typecheck
  step costs ~2 s.

- **golangci-lint `v2.14.0`** — CI pins this exact binary version; a different
  version may flag or miss findings. [`.golangci.yml`](../.golangci.yml) no
  longer sets `run.go`: golangci-lint's documented default is the go.mod Go
  version, so that stays a single declaration too.
- **Node.js** — the major in [`web/.nvmrc`](../web/.nvmrc) (currently 26) — and npm, for the
  `web/` lanes. CI reads the same file via `node-version-file`.
- **PostgreSQL 18** for the Go suites that touch the chat/scheduler stores, with
  a role that can `CREATE DATABASE` (every DB test clones its own). CI starts a
  `postgres:18` container with test-speed settings.
- **Podman (rootless) + pasta** for the live e2e and sandbox-invariant tests.
  Most unit tests self-skip when podman is absent; `ci.yml`'s `go` job actively
  masks podman so the container-sandbox tests self-skip there (the real sandbox
  is exercised by the `e2e-live` job in the same run).
- **gitleaks** for the secret-scan lane (CI pins `8.30.1`).

---

## Secret scan (gitleaks) — CI job `gitleaks`

Scans the working tree for committed secrets. Fails on any new, un-ignored
finding. It reads [`.gitleaks.toml`](../.gitleaks.toml) (the full default ruleset
plus a path allowlist) and [`.gitleaksignore`](../.gitleaksignore) (fingerprints
of confirmed **fake** test fixtures) from the repo root automatically.

Reproduce locally (run from the repo root):

```sh
gitleaks dir . --redact --exit-code 1
```

`--redact` keeps any match out of the log; `--exit-code 1` makes a finding fail
the command.

---

## Go build / vet / lint / test — CI job `go`

This is the largest lane. It runs against a Postgres 18 container started with
test-speed settings (see below). Locally the full sequence is wrapped by
**`make ci-go`**. CI splits the race suite into a sibling `go-race` job so it
overlaps this one.

### The test database server (one DSN)

Every Postgres-backed test gets a **database of its own**: `internal/testdb`
clones it (`CREATE DATABASE … TEMPLATE`) from a template that holds the fully
migrated stores and drops it when the test ends (#2049 M2,
[TEST-DATABASES.md](TEST-DATABASES.md)). No two tests share a database, so
nothing is truncated between tests, no package waits for another, and the DB
tests run in parallel like the rest. The suites need one variable:

```sh
# Any database on a server whose role can CREATE DATABASE. testdb only
# creates and drops fleet_tmpl_* / fleet_t_* databases through it.
export FLEET_TEST_DATABASE_URL="postgres://fleet:fleet@localhost:5432/postgres?sslmode=disable"
# Point the binaries at the in-repo default bundle.
export FLEET_CLIENT_CONFIG_DIR="$(pwd)/config/default"
```

Unset, every DB test **skips** (a laptop without Postgres still passes
`make test`); set, every connection, privilege, clone or migration problem is
a **failure** — including a role without `CREATEDB`, which the failure names
the fix for (`ALTER ROLE fleet CREATEDB`). `scripts/test-db-setup.sh` checks
the server and the role and prints the export line.

- **Templates** are keyed by a hash of the embedded migration files
  (`fleet_tmpl_<kind>_<hash>`), built once under an advisory lock and reused
  across runs. Checkouts and agent worktrees on **different migration sets
  share one server safely**: each gets its own template, and the newest three
  of each kind are kept. There are no per-branch database pairs any more.
- **Three kinds:** `fleet` — both stores in one database, the chat store in
  schema `chat` and the scheduler in schema `sched`, the production layout
  (ADR-0098), cloned through `internal/testdb/fleetdb`; and `chat` / `sched`,
  one store each, for the stores' own internal tests (`internal/store`,
  `internal/sched/db`), which cannot import `fleetdb`.
- **Cleanup.** A test's database is dropped `WITH (FORCE)` when it ends. A DB
  package's `TestMain` calls `testdb.Run`, which clones ahead and drops in the
  background, and waits for every drop before the process exits, so a finished
  run leaves nothing behind. A **killed** run's databases are dropped by the
  next run (each test process holds an owner lock; a database whose owner is
  gone is garbage), or by hand with `scripts/test-db-setup.sh --gc`
  (`--templates` drops the templates too). Neither ever touches a database
  that does not start with `fleet_t_` / `fleet_tmpl_`, or one a live run owns.
- **The identity table** (`core.users`, #2049 M4) is created by the chat
  migrations, so it is in the `fleet` and `chat` templates. The scheduler's
  own `sched` template migrates the chat store first, for the same reason.
- **The legacy two-database layout** is gone (#2049 phase 2); what is tested
  is its refusal — a retired per-store DSN key fails resolution, bootstrap
  and doctor, and `fleet restore` refuses an old `public`-schema dump.

How to write a DB test is in
[TESTING-STRATEGY.md](TESTING-STRATEGY.md#database-tests).

**CI's server.** Not a `services:` container — a service cannot pass server
flags — but `docker run … postgres:18 -c max_connections=300 -c fsync=off
-c synchronous_commit=off -c full_page_writes=off`, started right after
checkout. Dozens of tests and their pools run at once, and creating and
dropping databases is most of a DB test's server cost; durability is pointless
on a throwaway server. A local server works with its defaults (100
connections is enough for one run); the same flags make it faster.

### The steps (and their local equivalents)

1. **go build** (release config — the host executor must NOT be compiled in).
   No `fleet_host_executor` tag, so the unsandboxed host executor is fenced out
   and the `host_disabled.go` stub stands in (issue #159).

   ```sh
   go build ./...        # or: make compile
   ```

   `web/go.mod` is an intentional empty module boundary. It prevents root
   `./...` patterns from discovering Go source that an npm dependency happens
   to ship under `web/node_modules`, so Go gates cover the same Fleet-owned
   packages before and after `npm ci`.

2. **go vet** — tagged so `host.go` (gated behind `fleet_host_executor`) is
   vetted too:

   ```sh
   go vet -tags fleet_host_executor ./...
   ```

3. **golangci-lint** — the **full gate**: it fails on **any** finding (the
   backlog is at zero; `only-new-issues` is intentionally off). Fix the finding
   or add a `//nolint` with a reason (`nolintlint` requires the reason).

   ```sh
   golangci-lint run     # or: make lint
   ```

4. **go test** — tagged, so the host-mode fixtures and MockMode tests compile.
   Both CI and `make test` call `scripts/go-test.sh`: one `go test` over the
   whole tree, with `-p`/`-parallel` capped to fit the test server's free
   connections (docs/TEST-DATABASES.md) — every DB test has a
   database of its own, so there are no serial groups. Each Go CI lane (`go`, `go-race`)
   keeps its own build cache, saved from `main` and restored by PRs, so a PR
   compiles only what changed. CI also adds `-count=1` to defeat the test cache and
   instruments this step with `-coverprofile=coverage.out -covermode=atomic`
   (issue #249); the sibling `go-race` job is intentionally NOT instrumented —
   the non-race profile is enough for trend tracking, and `-coverprofile`
   under `-race` would double its run.

   ```sh
   scripts/go-test.sh --count=1   # `make test` runs this without -count=1
   # with coverage (matches CI's 'go test' step):
   make test-cover   # writes coverage.out, prints the project total
   ```

   **Test-only knobs.** A few production timings are package-level `var`s
   (or carry a setter) purely so the test binary can shorten them — the tests
   assert a *decision* (retry in place, give up, kill the group, deliver the
   webhook), never the length of the pause, and at production values the
   pauses alone were most of the suite's wall-clock. Each is set once, in an
   `init()` of a `*_test.go` file, so nothing races on it:

   | Knob | Production | In tests | Set by |
   |---|---|---|---|
   | `store.SetPasswordHashCostForTests` (bcrypt work factor; refuses to run outside `go test`) | `bcrypt.DefaultCost` | `bcrypt.MinCost` | `internal/store/hashcost_test.go`, `internal/httpapi/hashcost_test.go` |
   | `agentcore.streamBlipRetryDelay` / `terminalRetryBaseDelay` | 3s / 500ms | 10ms / 5ms | `internal/agentcore/retry_delays_test.go` |
   | `sandbox.BashWaitDelay` | 10s | 500ms | `internal/tools/wait_delay_test.go` |
   | `scheduler.runIfWaitDelay` | 10s | per case | `TestEvalRunIfBackgroundChildDoesNotHang` |
   | `handlers.a2aStreamPollInterval` | 1s | 50ms | `internal/sched/handlers/a2a_poll_test.go` |
   | `(*push.Dispatcher).SetScanInterval` | 1s | 50ms | the A2A push tests |
   | `mcp.stdioCloseGrace` | 3s | 200ms | the stdio transport tests |

   Before these, a cost-10 bcrypt hash per fixture user made hashing — not
   Postgres — the dominant cost of the `store` and `httpapi` suites (and the
   race detector inflates that pure-Go work several-fold), and six agentcore
   tests each sat through the 3s blip delay. When you add a test that waits on
   a production timing, reach for one of these rather than a longer sleep; when
   you need a new one, keep the production value where it is, make the
   override test-only, and add a row here.

   **Do not assert on wall-clock.** A bound like "finished in under 60% of the
   sequential sum" measures the CI box, not the code: with packages running in
   parallel under `-race`, `TestSpawn_ParallelExecutionWallClock` tripped its
   480ms limit at 486ms while the children were provably concurrent. Assert
   the property instead (peak in-flight count, the group is empty, the frame
   sequence) and log the elapsed time for information.

   **Do not *manufacture* a condition with a sleep either — use a barrier.**
   The mirror image of the rule above, and the subtler one: a test that needs a
   slow dependency in order to provoke some behaviour must not get it by
   sleeping and hoping the producer wins the race.
   `TestPersister_BackfillHealsDropsUnderLatency` (now
   `…UnderBackpressure`, renamed because the mechanism is the point) stalled
   every `InsertTurnEvents` for 40ms so the bounded `persistCh` would saturate
   and the live path would drop events. That is two clocks racing, and on a loaded
   runner it lost: the `-race` lane went red on a PR whose diff touched no Go
   code at all, while the same commit passed the non-race lane and passed
   locally. That asymmetry is the tell — such a test is green on an idle box
   and only fails where it costs you a CI cycle, so it cannot be dismissed as
   "just a flake" and cannot be reproduced on demand either. Block instead —
   the fake persister now parks every insert on a channel the test closes when
   it is ready — and the condition becomes structural rather than
   probabilistic: while a flush is parked the persister can absorb at most
   `flushBatchSize + persistChanDepth` events, so emitting more than that sum
   overflows at any speed. Deleting the sleeps also took the test from ~1.1s to
   ~0.3s; a barrier is not just steadier than a sleep, it is faster, because it
   waits exactly as long as it must.

   Two habits make such a test honest. Name the capacities the guarantee rests
   on (that is why those two constants are package-level rather than literals
   at their use sites) so the margin is checkable instead of a magic number,
   and **assert the precondition you engineered** — the test fails loudly if no
   event was dropped, so it can never quietly decay into "persist 2000 events
   happily" while still reporting PASS.

5. **go test -race** — the race detector is the gate for fleet's in-process
   coordination (worker pool, SSE fan-out, single-owner DB leases, the admission
   semaphore). Same DSN and tag, but a **sibling CI job** (`go-race`) so the
   race suite overlaps the `go` job instead of running after it on the same
   runner. Locally `make ci-go` runs them one after the other; running both at
   once against one server is safe too (every test has its own database).

   In CI the lane is **two runners**. One package sets its floor:
   `internal/agentcore` takes about 290 s under `-race`, more than a third of
   what the whole tree took in one run. It has a runner to itself
   (`scripts/go-test.sh --race --only='/internal/agentcore$'`) and the rest
   of the tree shares the other (`--skip='/internal/agentcore$|/scripts$'`), so
   the lane ends when agentcore does. `./scripts` is left out of the race lane
   on purpose: its tests run shell scripts and read repo files, there is no
   fleet goroutine in them for the detector to watch, and the `go` job runs
   all of them on every PR. `TestRaceLaneHalvesCoverTheTree` fails if any other
   package is in neither half, or in both. `make test-race` still runs the
   whole tree, `./scripts` included.

   ```sh
   scripts/go-test.sh --race --count=1   # or: make test-race
   ```

6. **govulncheck** — call-graph-aware scan of the dependency tree for known CVEs
   reachable from fleet's code:

   ```sh
   go run golang.org/x/vuln/cmd/govulncheck@latest ./...   # or: make govulncheck
   ```

   **This gate is time-varying on purpose, and that is worth understanding
   before you treat a red run as a flake.** Both halves float, unlike the pinned
   gitleaks and Grype releases:

   - **The database is live.** govulncheck fetches advisories from
     <https://vuln.go.dev> on every run (`govulncheck -version` prints the DB and
     its last-updated timestamp; `-db` overrides the URL). Pinning it would blind
     the gate to everything disclosed after the pin, which is the whole point of
     the check — so it stays live, and the same commit can pass today and fail
     tomorrow. That is the gate working.

     The worked example: `GO-2026-6166`, `GO-2026-6168`–`GO-2026-6173` were
     published against `github.com/lib/pq`, a dependency fleet already had. CI on
     `main` went red with nothing in the diff to blame. All seven were
     `Fixed in: N/A` (lib/pq is unmaintained), so no bump could clear them and
     the correct fix was to remove the dependency — not to quiet the scanner.

   - **The scanner stays `@latest`**, which is upstream Go's own documented
     invocation and effectively what `golang/govulncheck-action` does (it exposes
     no govulncheck version input). A pin here could only be a hand-maintained
     string — Dependabot does not rewrite versions inside a `run:` block, and the
     go.mod `tool` directive is worse, because tool dependencies share the main
     module's build list and the scanner would start dictating the product's
     `x/net` version. A pin nobody bumps quietly costs detection as the
     reachability analysis improves, which is the wrong trade for a security
     gate. If a bad govulncheck release ever blocks every PR at once, pinning
     this one line is the rollback.

   ### Daily scheduled scan — `.github/workflows/govulncheck-scheduled.yml`

   Because the database floats, the only thing that would otherwise tell this
   project a new advisory applies to it is an unrelated PR turning red. A
   **non-blocking** daily scan (08:00 UTC; also `workflow_dispatch`) runs the
   same command against the tip of `main` and reports to the Security tab
   (category `govulncheck-scheduled`), so an advisory is found on a schedule
   instead of ambushing the next contributor. This is the only govulncheck
   upload (the PR gate uploads no SARIF), so the cron-only category does not
   trigger the missing-configuration check that `grype-scheduled.yml`'s did
   (see the Grype weekly-scan subsection). It makes nothing greener — the gate
   still blocks a reachable vulnerability.

   It also sees strictly more than the gate does: `-format sarif` reports
   vulnerabilities in modules the build merely *requires* but never calls, at
   SARIF level `note`, which the blocking text-mode step ignores entirely. Those
   notes are the leading indicator — an unmaintained dependency accumulating
   advisories is worth knowing about before a refactor makes one reachable.

> **Coverage (CI-only steps).** After the `go test` step CI runs two coverage
> steps (issue #249): `Coverage summary` (prints the project total + writes
> `coverage.html`) and `Per-package coverage summary` (writes the
> `go tool cover -func` table to `$GITHUB_STEP_SUMMARY`). Both are advisory:
> **no coverage threshold gates a merge**, and there is no external coverage
> service — the `Upload coverage to Codecov` step and `codecov.yml` were removed
> because the repo has no `CODECOV_TOKEN`, so the upload only ever emitted a
> missing-token warning. Locally `make test-cover` produces the same
> `coverage.out`; the two summary steps are CI-side presentation on top of it.

> **Podman in this lane.** CI masks `podman` so the container-sandbox
> integration tests in `internal/sandbox` cleanly self-skip (building the
> ~1.3 GB sandbox image per unit-test run would dominate the `go` job; the real
> sandbox is exercised in `e2e-live`, which runs in the same `ci.yml` run). The host-backend sandbox tests (bash /
> python3 via `os/exec`) still run. Locally, the container tests self-skip when
> podman is absent or when you run as root (an euid guard). To run the container
> invariants for real, see the live lane below.

Run the whole job locally:

```sh
make ci-go
```

---

## Web lint / test / build — CI job `web`

Runs from `web/`. The job is: `node tools/npm-audit-gate.cjs` (npm audit) → `npm ci` →
`npm run lint` (**oxlint**, not ESLint — see the TypeScript 7 section above,
which explains why ESLint was replaced) → `npm run typecheck` (`tsc --noEmit`)
→ `npx vitest run` (unit tests) → `npm run build` (`vite build`, into
`internal/webui/bundle/dist`) → `make bins` + `fleet version --web` (the
binary must embed the bundle just built — ADR-0091).

The audit runs **before** `npm ci`, deliberately: it is lockfile-only, so it
costs seconds and fails before the expensive install. The explicit typecheck
is the only type check: `vite build` strips types without checking them.

```sh
cd web
npm ci
npm run lint
npx vitest run
npm run build
```

Or, from the repo root:

```sh
make ci-web
```

---

## Web e2e (Playwright, mocked) — CI job `playwright`

The mocked suite drives the **real** browser tier — the Go gateway
(`internal/webui`, run alone by `cmd/web-e2e-server`) serving the production
bundle — but route-intercepts every backend call, so it needs no chat-server,
orchestrator, OpenRouter, or Podman: it is fully deterministic on a bare
runner. It runs the `mocked` Playwright project (`web/e2e/mocked`);
`playwright.config.ts` builds the bundle and the harness first unless
`E2E_SKIP_BUILD=1` (CI builds them in their own step).

In CI the job is **three runners**, each running a third of the specs
(`npx playwright test --shard=N/3`). The suite is serial by design (one worker
against one gateway), and on one runner it had grown to 7 minutes of test time.
Every spec still runs on every PR; a failing shard fails the job and uploads
its own report (`playwright-report-N`). Locally, `make ci-e2e-mocked` runs the
whole suite in one go.

```sh
cd web
npm ci
npx playwright install --with-deps chromium   # CI does this in its own step
npm run test:e2e:mocked                        # = playwright test --project=mocked
```

Or, once browsers and deps are installed, from the repo root:

```sh
make ci-e2e-mocked
```

---

## Container image vulnerability scan (Grype) — CI job `grype-scan`

`govulncheck` only sees Go modules; it cannot see the ~400 RPMs (and the Python
packages they ship) the sandbox image installs via `microdnf` from
`config/default/sandbox/Containerfile` (Python 3, the scientific Python stack,
ImageMagick, pandoc, git, …). That large image attack surface is what this scan
covers. The job runs in parallel with `e2e-live` (it used to wait for it, which
only lengthened the critical path: it never reused that job's image), builds
the default-bundle sandbox image on its own runner, `podman save`s it to a docker-archive
tarball, and scans the tarball — so the scan is self-contained and needs no
running container daemon or socket.

**Why Grype and not Trivy.** The sandbox base is
`registry.fedoraproject.org/fedora-minimal:latest`, and **Trivy has no Fedora
advisory feed**: it detects the OS but then logs `WARN Unsupported os
family="fedora"` and scans **0** of the image's packages — a gate that always
passes regardless of what CVEs ship (a false green). Grype matches the image's
RPM **and** Python packages against NVD/GHSA, so it actually covers this image.
Grype is pinned to a release version and verified by `sha256sum` (the same
supply-chain discipline as the gitleaks gate) rather than run as a third-party
action on a mutable ref — the scanner is part of the merge gate, so its own
supply chain matters as much as what it scans.

The per-PR scan collects and uploads **all** findings, including unfixed and
non-blocking language-package records. A separate repository-owned policy
(`scripts/check-grype-policy.sh`) fails on a **CRITICAL *or* HIGH** finding with a
non-empty fix version in a package the image's build can move forward — that is,
`severity in {critical, high}` **and** a non-empty `fix.versions` **and** either
`.artifact.type == "rpm"` or a `python` record found under `/usr/local/` (where
the build's hash-locked `pip install` puts packages: `deploy/python/requirements.txt`
— Playwright and its dependencies — and the sandbox's requirements). MEDIUM and
below are reported, not blocking, and a Python record found only under the
distro's `/usr/lib*/python3*/site-packages` (dist-info a Fedora RPM ships) never
blocks whatever its severity.

Both halves of that filter are deliberate. HIGH was added to the gate *after*
measuring rather than before: the published image at the time carried zero fixable
Critical or High RPM findings (its only fixable findings were two Medium openssh
advisories), so the tightened gate started clean instead of arming over a backlog.
And the RPM restriction is there because Fedora RPMs also ship Python
`dist-info`, which Grype catalogs as a second, independent PyPI artifact using
upstream versions and advisories — so such a record can claim a fix exists when
Fedora has already backported it or has not published an RPM update yet. Treating
those language records as a merge gate previously led to hand-maintained pip
replacements layered over a coherent distro package set. They are still uploaded
to SARIF; they just do not gate. The generic image follows Fedora latest, so an
actionable failure should be fixed by rebuilding/updating the RPM rather than by
layering a pip wheel over files owned by the distro; a fixable finding in a
`/usr/local` pip package is fixed by bumping its hash-locked pin. The weekly scan uses the same
complete reporting model (see below). Narrow, reviewed suppressions live in [`.grype.yaml`](../.grype.yaml)
(one `ignore:` entry per CVE, with a rationale comment); Grype auto-reads it from
the repository root.

Findings are uploaded as SARIF to **GitHub Security → Code scanning** (category
`grype-sandbox-image`) so CVE details, affected packages, and fix versions are
visible without parsing log output. (Secret scanning stays with `gitleaks`, the
authoritative gate; misconfig/IaC scanning is out of scope for this lane. Grype
downloads its vulnerability DB from Anchore's CDN at scan time, so a transient CDN
outage can redden the gate independent of any code change.)

It needs `security-events: write` (scoped to the job, not the workflow) to upload
SARIF. Reproduce locally (needs podman + the Grype binary):

```sh
# Build the same image the job scans, and export it to a docker-archive tarball.
IMAGE_NAME=localhost/fleet-sandbox scripts/build-sandbox-image.sh latest
podman save --format docker-archive -o sandbox-image.tar localhost/fleet-sandbox:latest
# Install grype first (see .github/workflows/ci.yml for the pinned version+sha).
# The CI job scans with NO --fail-on and NO --only-fixed: it reports everything,
# then hands the JSON to the policy script, which is where the gate lives.
grype docker-archive:sandbox-image.tar \
  --output table \
  --output json=grype-results.json \
  --output sarif=grype-results.sarif
# The gate itself — fixable CRITICAL/HIGH Fedora RPMs only:
scripts/check-grype-policy.sh grype-results.json
```

There is no `make` target for this lane because it boots a podman image build;
run it in CI or with the commands above.

### Weekly scheduled scan — `.github/workflows/grype-scheduled.yml`

A **non-blocking** weekly scan (Mondays 09:00 UTC; also `workflow_dispatch`)
rebuilds the image against the latest unpinned `fedora-minimal:latest` base and
reports **all** findings — including unfixed ones, with no `--fail-on` /
`--only-fixed` — so a newly-disclosed CVE against the existing image surfaces as
an informational alert rather than blocking `main`. It is never a PR gate.
Findings upload under the same `grype-sandbox-image` category as the per-PR gate:
a category GitHub has seen on `main` is expected on every PR, and a category
published only by this cron lane made Advanced Security report a missing
configuration on each one. GitHub keeps one result set per `(tool, category,
commit)`, so the weekly upload for the tip of `main` replaces the push-run's
results for that commit, and a rebuilt image or refreshed advisory data can
therefore change alert state on `main` without a source change; weekly results
are no longer retained as a separate configuration. (One-time cleanup: renaming
the category does not retire the configuration GitHub already recorded, so the
existing `grype-scheduled` analyses on `main` must be deleted once through the
code-scanning API — newest first, the last with `confirm_delete=true` — before
the missing-configuration check disappears from PRs.)

---

## Web e2e (Playwright, live) — CI job `e2e-live`

The full real stack: Postgres, both Go listeners, SSE, the scheduler + worker
pool, and the **real rootless-Podman sandbox**. Only the LLM is stubbed — by the
wire-compatible fake (`cmd/fake-llm`, reached via `OPENROUTER_BASE_URL`) — and
outgoing mail (`cmd/fake-mail`), so
there is no OpenRouter spend and the suite stays deterministic.

This lane also asserts the project's #1 invariant: it runs the
sandbox-isolation tests in `internal/sandbox` for real (non-root, rootless
podman, against the locally-built default-bundle image) and treats a **SKIP as a
failure** (issue #34) — the only always-on lane that does so.

`playwright.config.ts` (with `E2E_LIVE=1`) launches
[`scripts/e2e-boot-server.sh`](../scripts/e2e-boot-server.sh) as its
`webServer`; the script boots everything health-gated (no sleeps), then the
`live` project runs against it. Locally:

```sh
cd web
npm ci
npx playwright install --with-deps chromium
npm run test:e2e:live          # = E2E_LIVE=1 playwright test --project=live
```

See [`web/e2e/live/README.md`](../web/e2e/live/README.md) for the boot script's
prerequisites (podman + pasta, a Postgres reachable via `E2E_DATABASE_DSN`, and
the sandbox image it builds from `config/default/sandbox/Containerfile`).

---

## Web e2e (Playwright, canary, real model) — nightly, `e2e-canary.yml`

A **non-blocking** drift canary, never a PR gate. It boots the same live stack
but swaps the fake LLM for Fleet's default OpenRouter model to catch
upstream/provider drift the deterministic `e2e-live` lane cannot see. It runs on
a nightly schedule and on manual dispatch, and is secret-gated: without the
`OPENROUTER_API_KEY` repo secret it skips cleanly (green), never failing for a
missing secret.

The workflow's optional `model` input (locally, `CANARY_MODEL`) overrides the
chat default via `FLEET_DEFAULT_MODEL`, as well as the title/task models.
Leaving it blank delegates to Fleet's own default resolution, so model updates
need no canary edit. Local `FLEET_DEFAULT_MODEL` overrides are honored too.
The failure upload includes the Playwright HTML report; backend logs remain
excluded. This does not prevent genuine upstream provider outages: the
2026-09-16 failure reported repeated provider failures for the actual chat
model, Gemini 3.8 Flash, despite the old harness logging GPT-5.2 (which only
configured title/task models). Subsequent runs passed before this correction.

To run it locally you supply a real key (this **does** spend on OpenRouter):

```sh
cd web
export OPENROUTER_API_KEY="…"        # your real key — kept outside the repo
npm run test:e2e:canary              # = E2E_CANARY=1 playwright test --project=canary
```

## Catalog link lint — `scripts/mcp-catalog-lint.sh`

The built-in remote MCP directory sends users to a vendor `docs_url` before
they connect, and those pages move. `make lint-catalog-links` fetches every
one (other link fields with `--fields docs_url,setup_url,repo_url`) and
reports each as **OK** (2xx/3xx), **DEAD** (404 or 410 at the URL itself, or
a host that still does not resolve after retries — these fail the run) or
**WARN** (401/403/405/406/429, 5xx, TLS or timeout errors, and a 404 reached
only after a redirect — reported, not failing, because a curl-shaped request
being refused or rerouted is not evidence the page is gone; `--strict`
promotes them). Links are grouped by host; hosts run in parallel
while each host's links run one at a time with a delay, and a 429/503 waits
for `Retry-After` before anything else is asked of that host. It needs only
bash, awk and curl. It is **not** part of `make lint` and nothing in the PR
gate calls it: it touches ~250 third-party hosts, and a vendor's bot wall must
never redden a PR. Exit 0 clean, 1 dead links (or warnings under `--strict`),
2 a usage or setup error, including a link that produced no result.

```sh
make lint-catalog-links                                   # every docs_url
scripts/mcp-catalog-lint.sh --only stripe,linear          # a few entries
scripts/mcp-catalog-lint.sh --list                        # what would be checked; no network
scripts/mcp-catalog-lint.sh --report links.tsv            # machine-readable
```

`scripts/check_mcp_catalog_lint_test.go` drives the script against a local
server that plays every verdict, and pins that the extraction yields exactly
one `docs_url` per catalog entry.

## Weekly MCP catalog smoke — `mcp-catalog-smoke.yml`

A **non-blocking** weekly lane, for the built-in remote MCP directory
rather than the product. It runs the catalog link lint above over every
entry's `docs_url`, and the live catalog tests in `internal/remotemcp`, which
run fleet's own add-time handshake against every `open` entry plus any
`api_key` fixture whose `FLEET_CATALOG_KEY_<ENTRY>` secret is set. A
scheduled failure files an issue. Nothing here gates a PR — a vendor's outage
must never redden one. Locally:

```sh
make lint-catalog-links
FLEET_CATALOG_LIVE=1 go test -tags fleet_host_executor -run TestCatalogLive -v ./internal/remotemcp/
```

Design note: [`docs/MCP-CATALOG-SMOKE.md`](MCP-CATALOG-SMOKE.md).

---

## What to run before opening a PR

- **Always:** `gitleaks dir . --redact --exit-code 1`.
- **If you touched Go:** `make ci-go` (build, vet, lint, test, -race,
  govulncheck) — with `FLEET_TEST_DATABASE_URL` and `FLEET_CLIENT_CONFIG_DIR` set
  as above.
- **If you touched `web/`:** `make ci-web`, plus `make ci-e2e-mocked` if you
  changed UI behavior the mocked suite covers.
- **Fast everything-but-e2e:** `make ci-local`.

CI runs the rest (the live and canary browser/sandbox lanes) for you, but they
are not local-only — `e2e-live` is an always-on PR gate.
