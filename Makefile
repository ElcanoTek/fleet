.PHONY: all build compile bins web check-web-bundle dev stack-check fleet-bench install test test-race test-cover lint lint-go lint-python lint-migrations lint-actions lint-catalog-links fmt tidy sync-guides config-docs api-contracts clean help \
	version helm-package govulncheck ci-go ci-web ci-e2e-mocked ci-local verify-live

# GOTOOLCHAIN=auto — the operator does NOT have to hand-install the pinned Go.
#
# go.mod pins an exact patch release, and that pin moves every time a Go
# security release lands, because govulncheck gates `main` and reports stdlib
# CVEs against whatever toolchain built the code. Distro Go packages lag that by
# days-to-weeks, and Fedora's `golang` additionally ships `GOTOOLCHAIN=local` in
# its go.env — which turns the lag into a hard build failure ("go.mod requires
# go >= 1.27.0 (running go 1.26.2; GOTOOLCHAIN=local)") instead of the download
# Go would otherwise do on its own.
#
# The env var takes precedence over that go.env default, so setting it here is
# what makes `make build` work on a stock Fedora dev machine. It belongs in the
# Makefile rather than in each caller because every build path funnels through
# here — CI, release.yml and developer machines. (A box builds nothing: it
# installs the signed binary release.yml publishes — ADR-0100; the on-box
# `--from-source` path was removed in ADR-0101.)
#
# `?=` so an operator who has deliberately chosen a value — an air-gapped host
# pinned to `local`, or a specific `go1.27.0` — keeps it.
GOTOOLCHAIN ?= auto
export GOTOOLCHAIN

all: build

help:
	@echo "fleet — build/test/lint targets"
	@echo "  make build       compile-check ./... AND emit ./fleet with the web bundle embedded"
	@echo "  make web         build the web SPA (web/ → internal/webui/bundle/dist)"
	@echo "  make bins        emit ./fleet only (embeds whatever bundle make web last built)"
	@echo "  make check-web-bundle  fail unless ./fleet embeds a web bundle"
	@echo "  make dev         fleet (web on :3000) + the Vite dev server with hot reload"
	@echo "  make install     build + install fleet to PREFIX/bin (default /usr/local)"
	@echo "  make compile     go build ./...   (compile-check every package; no artifacts)"
	@echo "  make test        run the Go test suite"
	@echo "  make test-race   run the Go test suite with the race detector"
	@echo "  make test-cover  run the Go test suite with coverage (writes coverage.out)"
	@echo "  make lint        run golangci-lint + ruff (check & format) + the migration DDL linter + stack-check"
	@echo "  make stack-check the Elcano frontend-standard gate (scripts/stack-check.sh)"
	@echo "  make lint-go     golangci-lint only"
	@echo "  make lint-python ruff check + ruff format --check (skips loudly if ruff is absent)"
	@echo "  make lint-migrations  reject dangerous DDL in changed migration files (#256)"
	@echo "  make lint-catalog-links  fetch every docs_url in the built-in MCP catalog; fails on dead links (network)"
	@echo "  make fleet-bench build the load-testing tool (cmd/fleet-bench, #296)"
	@echo "  make version     print this tree's date-based build identity (docs/VERSIONING.md)"
	@echo "  make helm-package package the Helm chart, stamped from the release tags"
	@echo "  make fmt         gofmt the tree"
	@echo "  make tidy        go mod tidy"
	@echo "  make sync-guides copy the user guides into web/ after editing the skill copy"
	@echo "  make config-docs regenerate docs/CONFIGURATION.md + the Helm schema's config.env from the config registry"
	@echo "  make api-contracts regenerate docs/openapi.yaml (router + internal/apispec) and web/src/api/generated (needs web/node_modules)"
	@echo ""
	@echo "CI-mirroring convenience targets (run the SAME commands CI runs — see docs/TESTING.md):"
	@echo "  make govulncheck   dependency-CVE scan (CI 'go' job)"
	@echo "  make ci-go         Go CI jobs locally: build + vet + lint + test + test-race + govulncheck"
	@echo "  make ci-web        the Web CI job: npm ci + lint + vitest + build (in web/)"
	@echo "  make ci-e2e-mocked the mocked Playwright CI job (in web/)"
	@echo "  make ci-local      the fast PR gates locally: ci-go + ci-web (no e2e)"
	@echo "  make verify-live   the real server on a throwaway DB + fake model, chat flows in headless Chrome"
	@echo "                     (FLOW=<spec> adds a live spec; FLOW=all runs the whole live suite)"

# build is the canonical target: it BOTH compile-checks every package (the CI
# gate AGENTS.md documents) AND emits the deployable artifact the README +
# deploy/update path install (./fleet). `go build ./...` alone discards command
# binaries, so the `-o` line is what actually leaves an artifact on disk —
# without it scripts/update.sh would rebuild, report success, and restart the
# UNCHANGED old binary.
#
# The web tier is part of the artifact (ADR-0091): `vite build` writes
# internal/webui/bundle/dist, which the fleet binary embeds with go:embed. So
# `build` builds the bundle first and then checks the binary really carries it
# — a box that runs `fleet update` must never end up serving the 503 "built
# without its web bundle" page. `compile` (go build ./...) needs no bundle.
#
# The order is load-bearing and is a real dependency chain, not a list, so
# `make -j` cannot reorder it: web (writes dist) → compile + bins (embed it)
# → check-web-bundle. A go build that ran while vite was still emptying and
# rewriting dist would embed half a bundle (or none).
build: web
	$(MAKE) compile
	$(MAKE) check-web-bundle

# web builds the SPA into internal/webui/bundle/dist (npm ci for a lockfile-
# exact tree, as the deployed build always did).
web:
	cd web && npm ci && npm run build

# check-web-bundle fails unless ./fleet embeds a web bundle. It depends on
# bins, so it always inspects a binary built after whatever ran before it.
check-web-bundle: bins
	./fleet version --web

# dev runs the whole product with hot reload: the Vite dev server on :5173 and
# `fleet serve` with FLEET_WEB_DEV_SERVER pointing at it, so pages, the gate,
# CSP and /api are the real Go ones while modules hot-reload. Needs the usual
# server env (FLEET_ENV_FILE / .env.local). Open http://127.0.0.1:3000.
dev:
	@(cd web && npm run dev) & vite=$$!; trap 'kill $$vite 2>/dev/null' EXIT INT TERM; \
	  FLEET_WEB_DEV_SERVER=http://127.0.0.1:5173 go run ./cmd/fleet serve

# stack-check is the Elcano frontend-standard gate (scripts/stack-check.sh,
# vendored verbatim from the standard; stack.conf declares this repo's tier).
stack-check:
	scripts/stack-check.sh

# The release version, derived from git by scripts/version.sh and stamped into
# both binaries below via `-ldflags -X` (see internal/version). There is no
# VERSION file and nobody types a version number: releases are date-based
# (vYYYY.MM.DD.N) and tagged automatically by .github/workflows/release.yml on
# every green push to main — see docs/VERSIONING.md and ADR-0059.
#
# `describe` yields the release when HEAD is exactly one (2026.09.04.2), or
# "<release>+<n>.g<sha>" for a tree n commits past it, which is what a box
# tracking main honestly is. `compile` and the CI compile-check intentionally
# DON'T stamp it — a bare `go build` falls back to the "dev" sentinel + VCS
# revision, which is honest for an unstamped build.
#
# Immediate (`:=`) assignment on purpose: one git shell-out per make run, not
# one per reference.
VERSION := $(shell scripts/version.sh describe)
VERSION_PKG := github.com/ElcanoTek/fleet/internal/version
VERSION_LDFLAGS := -X $(VERSION_PKG).version=$(VERSION)

# version answers "what would a build from this tree call itself?" without
# building anything — the same string `fleet version` will print.
version:
	@echo "$(VERSION)"

# helm-package stamps the chart at PACKAGE time instead of carrying a version in
# Chart.yaml. The in-tree file holds 0.0.0 placeholders because the chart is not
# published separately (operators install it from a checkout and build their own
# images), and a hand-maintained chart version is exactly the rotting number
# ADR-0059 removed. Helm PARSES both fields and rejects four dotted components,
# so `version` gets the SemVer rendering while `appVersion` — free-form — gets
# the real release name.
helm-package:
	helm package deploy/helm/fleet \
		--version "$(shell scripts/version.sh semver)" \
		--app-version "$(shell scripts/version.sh current)"

# compile-check every package (no artifacts emitted — `go build ./...` discards
# the command binaries it produces).
compile:
	go build ./...

# emit just the deployable artifact (used by scripts/update.sh + bootstrap.sh).
# fleet is the ONE binary (#461, ADR-0012): `fleet serve` (or bare `fleet`) runs
# the server, every other verb is the operator CLI. The `fleet-admin` shim that
# used to be emitted alongside it is gone (ADR-0060) — scripts/update.sh and
# scripts/doctor.sh delete any leftover copy from a box they touch.
bins:
	go build -ldflags "$(VERSION_LDFLAGS)" -o ./fleet ./cmd/fleet

# fleet-bench: the load-testing tool (#296). A dev/ops utility, NOT part of the
# deployed runtime — `make build`/`make install` deliberately do not emit it (so
# a benchmarking tool isn't installed on every box). `make compile` still
# compile-checks it via `go build ./...`. Build it on demand for a load run.
fleet-bench:
	go build -ldflags "$(VERSION_LDFLAGS)" -o ./fleet-bench ./cmd/fleet-bench

# install puts the binaries on PATH so `fleet` and `fleet <verb>` (e.g.
# `fleet update`, `fleet status`, `fleet chat`) work without cd-ing into the
# checkout — the fix for "fleet isn't installed" on a dev box (#461). The
# systemd unit can keep ExecStart=$(BINDIR)/fleet (bare fleet still serves) or
# migrate to `fleet serve` on its own schedule; both work. Override the location
# with PREFIX (or BINDIR) and DESTDIR for packaging.
PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
install: web
	$(MAKE) check-web-bundle
	install -d "$(DESTDIR)$(BINDIR)"
	install -m 0755 ./fleet "$(DESTDIR)$(BINDIR)/fleet"
	@echo "installed: $(DESTDIR)$(BINDIR)/fleet"

# Tests run WITH the fleet_host_executor tag so the host-mode fixtures + MockMode
# tests compile. The release binary (`make build`/`bins`) is built WITHOUT it, so
# the unsandboxed host executor never ships (#159).
#
# scripts/go-test.sh is what CI runs: one `go test` over the whole tree at
# default package parallelism. Every Postgres-backed test clones a database of
# its own from a migrated template (internal/testdb, #2049 M2), so no package
# waits for another; FLEET_TEST_DATABASE_URL names the test server.
test:
	scripts/go-test.sh

test-race:
	scripts/go-test.sh --race

# test-cover mirrors the CI 'go test' step's coverage instrumentation (issue
# #249): -coverprofile=coverage.out -covermode=atomic on the SAME tagged test
# run. CI adds -count=1 to defeat the cache; the local target leaves it off so
# repeated runs reuse the cache. Run `go tool cover -func=coverage.out` for a
# per-package table or `go tool cover -html=coverage.out` for a browsable view.
test-cover:
	scripts/go-test.sh --coverprofile=coverage.out
	@go tool cover -func=coverage.out | tail -1

lint: lint-go lint-python lint-migrations lint-actions stack-check

lint-go:
	golangci-lint run

# lint-python: ruff over the 13 Python files (sandbox FileOp helper, python
# bridge, skill scripts, MCP test servers). Rule selection lives in ruff.toml so
# this and the CI job cannot disagree.
#
# Skips LOUDLY when ruff is absent rather than failing: not every contributor has
# it, and CI enforces the gate regardless (ci.yml `python` job). The
# message names the install command so a local skip is a choice, not a surprise —
# a check that quietly does nothing is the failure mode this repo keeps writing
# post-mortems about.
lint-python:
	@if command -v ruff >/dev/null 2>&1; then \
		ruff check . && ruff format --check . ; \
	else \
		echo "ruff not installed — SKIPPING the Python lint (CI still enforces it)."; \
		echo "  install: python3 -m pip install --user 'ruff==0.15.8'"; \
	fi

# lint-migrations: reject dangerous DDL in NEW/CHANGED migration files (#256).
# Diff-scoped (vs the merge-base with origin/main), so the existing corpus is
# untouched; a no-op when no migration files changed or no base ref resolves.
lint-migrations:
	scripts/check-migrations.sh

# lint-actions: actionlint over .github/workflows/*.yml — the ~3.1k lines of
# workflow YAML that decide what every other gate on this list even runs.
#
# It is the one checker here whose subject is CI itself, and it covers ground
# no other lane does: expression syntax and type errors inside ${{ }}, unknown
# contexts, invalid `needs:`/`runs-on:`/cron, deprecated action syntax, and —
# via shellcheck — the bash inside every `run:` block. Semgrep's
# p/github-actions pack overlaps on ONE axis only (mutable action tags); it
# does not parse expressions and does not shellcheck run blocks.
#
# Skips LOUDLY when actionlint is absent, same contract as lint-python: CI
# enforces the gate regardless (ci.yml `actions` job), so a local
# skip is a choice, not a surprise.
lint-actions:
	@if command -v actionlint >/dev/null 2>&1; then \
		actionlint; \
	else \
		echo "actionlint not installed — SKIPPING the workflow lint (CI still enforces it)."; \
		echo "  install: go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.7"; \
	fi
	@if command -v shellcheck >/dev/null 2>&1; then \
		git ls-files '*.sh' | xargs shellcheck -S warning; \
	else \
		echo "shellcheck not installed — SKIPPING the shell lint (CI still enforces it)."; \
		echo "  install: dnf install ShellCheck   # or: apt-get install shellcheck"; \
	fi

# lint-catalog-links: fetch every docs_url in the built-in remote MCP catalog
# and fail on an obviously dead one (404/410/unresolvable host); bot walls and
# rate limits are reported, not failed. Hits ~250 vendor hosts, so it is NOT
# part of `make lint` and nothing in the PR gate calls it — it is meant for a
# scheduled lane or a deliberate sweep (docs/TESTING.md). Extra fields:
#   scripts/mcp-catalog-lint.sh --fields docs_url,setup_url,repo_url
lint-catalog-links:
	scripts/mcp-catalog-lint.sh

fmt:
	gofmt -w .

tidy:
	go mod tidy

# The user guides (docs/USER-GUIDES.md) are one document with two readers: the
# built-in fleet-guide skill hands them to the agent, and /help renders them in
# the app. The SPA bundles them at build time from web/src/app/help/guides, a
# verbatim copy kept inside the web root — this target refreshes it, and
# scripts/check_guides_sync_test.go fails on drift.
sync-guides:
	@mkdir -p web/src/app/help/guides
	@cp internal/clientconfig/builtin_skills/fleet-guide/chat.md \
	    internal/clientconfig/builtin_skills/fleet-guide/operations-center.md \
	    web/src/app/help/guides/
	@echo "synced: web/src/app/help/guides/ ← internal/clientconfig/builtin_skills/fleet-guide/"

# The configuration registry (internal/config/envreg/table.go, #2053) is the
# one declaration of every env var; docs/CONFIGURATION.md and the config.env
# subtree of the Helm values schema are generated from it. This target
# regenerates both; TestGeneratedFilesAreUpToDate (run by `make test` / CI)
# fails on drift.
config-docs:
	go test ./internal/config/envreg -run TestGeneratedFilesAreUpToDate -count=1 -update
	@echo "generated: docs/CONFIGURATION.md, deploy/helm/fleet/values.schema.json (config.env), scripts/lib/retired-env.sh"

# The HTTP contracts (ADR-0109, docs/HTTP-CONTRACTS.md): docs/openapi.yaml is
# generated from the orchestrator router plus its route catalog
# (internal/apispec/orchestrator), and web/src/api/generated/ from
# docs/openapi.yaml by openapi-typescript. TestOpenAPIGenerated (make test)
# and the CI `contracts` job fail on drift. The web half needs `npm ci` in
# web/ first.
api-contracts:
	go test -tags fleet_host_executor ./cmd/fleet -run TestOpenAPIGenerated -count=1 -update
	cd web && npm run gen:api
	@echo "generated: docs/openapi.yaml, web/src/api/generated/orchestrator.ts"

clean:
	go clean ./...
	rm -f coverage.out

# ---------------------------------------------------------------------------
# CI-mirroring convenience targets
#
# These delegate to the EXACT commands .github/workflows/ci.yml runs so a
# contributor can reproduce "the same thing CI runs" locally. docs/TESTING.md
# documents each CI lane and how these targets map onto it, including the one
# Postgres DSN the Go suites need (FLEET_TEST_DATABASE_URL: any database on a
# server whose role can CREATE DATABASE; every DB test clones its own)
# and FLEET_CLIENT_CONFIG_DIR=config/default. Set those in your environment
# before `make ci-go` / `make ci-local`; see docs/TESTING.md for the values.
# ---------------------------------------------------------------------------

# GO_PINNED is go.mod's exact toolchain (e.g. "go1.27.0"), derived from the pin
# rather than copied, so it cannot drift from it.
GO_PINNED := go$(shell awk '/^go /{print $$2; exit}' go.mod)

# GOVULN_TOOLCHAIN — which toolchain BUILDS the scanner (not the code).
#
# `go run <tool>@latest` resolves its toolchain from the TOOL's go.mod, and
# GOTOOLCHAIN=auto only upgrades past the local Go, never past what the tool
# asks for. govulncheck's module tracks latest-1, so on the configuration this
# repo explicitly supports — a distro Go that lags go.mod, with GOTOOLCHAIN
# fetching the pin — the scanner gets BUILT with the older Go and then refuses
# the tree it was pointed at:
#
#   package requires newer Go version go1.27 (application built with go1.26)
#
# Naming go.mod's toolchain fixes that, and is a no-op in CI, where setup-go
# installs `go-version-file: go.mod` so the local Go already IS the pin. This
# is the same coupling that forces the golangci-lint pin to move with go.mod
# (see .golangci.yml): a Go-analysing tool must be built with a Go at least as
# new as the code it reads.
#
# `$(origin ...)` keeps the deliberate-operator escape hatch that GOTOOLCHAIN's
# `?=` above promises: "file" means our own default won, so we may substitute;
# anything else (environment, command line) is a choice — an air-gapped host
# pinned to `local` — and is passed through untouched rather than turned into a
# download.
#
# A recursive `$(MAKE) govulncheck` (ci-go) must be handed the parent's value:
# the parent EXPORTS GOTOOLCHAIN, so in the sub-make its origin reads
# "environment" and the scanner would be built with the lagging Go again.
GOVULN_TOOLCHAIN ?= $(if $(filter file,$(origin GOTOOLCHAIN)),$(GO_PINNED),$(GOTOOLCHAIN))

# Dependency-CVE scan — the CI 'go' job's govulncheck step. Tracks @latest
# exactly as CI does, deliberately: both the scanner and its advisory database
# are meant to float, so this can fail on an unchanged tree when a new advisory
# lands. See docs/TESTING.md ("govulncheck") for why neither is pinned.
govulncheck:
	GOTOOLCHAIN=$(GOVULN_TOOLCHAIN) go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# The Go CI jobs, locally and sequentially: build (release config, host executor
# NOT compiled in) → vet (tagged) → lint → test → test-race → govulncheck.
# CI splits `test` and `test-race` into sibling jobs so they overlap on
# separate runners (they cannot overlap here: they share the same two DSNs).
# `compile` is `go build ./...`, the same release-config compile-check CI runs
# as its "go build" step.
ci-go: compile
	go vet -tags fleet_host_executor ./...
	$(MAKE) lint
	$(MAKE) test
	$(MAKE) test-race
	$(MAKE) govulncheck GOVULN_TOOLCHAIN=$(GOVULN_TOOLCHAIN)

# The Web CI job, verbatim: npm audit (tools/npm-audit-gate.cjs) → npm ci → lint → typecheck → vitest →
# build → a binary that embeds the build. It once said "verbatim" while running
# only half of those steps, which is the wrong half of a CI==local promise: the
# `npm audit` CVE gate and the explicit `npm run typecheck` were missing, so a
# contributor could go green locally and red on the PR. `vite build` does not
# type-check at all, so the explicit gate is the only one. (web/ is the only npm
# tree since ADR-0063 removed scripts/rampart-service.)
ci-web:
	cd web && node tools/npm-audit-gate.cjs
	cd web && npm ci && npm run lint && npm run typecheck && npx vitest run && npm run build
	$(MAKE) check-web-bundle

# The mocked Playwright CI job, run from web/. Assumes browsers are installed
# (`cd web && npx playwright install --with-deps chromium`); CI installs them in
# a dedicated step. Uses the npm script that pins --project=mocked; the
# Playwright config builds the bundle and cmd/web-e2e-server (the Go gateway
# alone) and drives that.
ci-e2e-mocked:
	cd web && npm run test:e2e:mocked

# The end-to-end check (AGENTS.md says when it is required): the real fleet
# server built from this tree, on free local ports, against a throwaway
# database, with the fake model and the real rootless-Podman sandbox, walked in
# headless Chrome by the live Playwright project (sign in, chat, reply,
# approval card). FLOW=<spec> adds the live spec for the flow a change touched.
# One PASS/FAIL line at the end; non-zero exit on failure. docs/TESTING.md.
verify-live:
	FLOW="$(FLOW)" scripts/verify-live.sh

# The fast PR gates, locally: the Go job + the Web job. Excludes the Playwright
# and live/e2e lanes (they need browsers / a real sandbox); run those explicitly
# with ci-e2e-mocked or the e2e scripts documented in docs/TESTING.md.
ci-local: ci-go ci-web
