#!/usr/bin/env bash
# e2e-boot-server.sh — boot the FULL fleet stack for the live Playwright suite.
#
# Everything REAL except the LLM: Postgres, both Go listeners (chat + orchestrator),
# SSE streaming, the scheduler + worker pool, and the Podman sandbox all run for
# real. Only the LLM is stubbed — by the wire-compatible fake (cmd/fake-llm),
# which fleet is pointed at via OPENROUTER_BASE_URL. This keeps the live suite
# deterministic and free while exercising the genuine provider/SSE/tool-loop and
# the real container sandbox.
#
# Stack booted here (in order, each health-gated — no fixed sleeps):
#   1. Postgres        — local instance or $E2E_DATABASE_DSN; fresh chat+sched DBs
#   2. sandbox image   — built locally (or pulled; see CI) → $FLEET_SANDBOX_IMAGE
#   3. fake-llm        — cmd/fake-llm on $FAKE_LLM_ADDR (OpenRouter wire fake)
#                        and fake-mail, a stdio mail connector in the bundle
#   3b. outside services — web/e2e/live/support/outside.mjs: stand-ins for Slack
#                        and Microsoft Teams, and a second email connector,
#                        over HTTP, that records
#   4. fleet           — cmd/fleet: chat :$CHAT_PORT, orchestrator :$ORCH_PORT,
#                        and the browser tier (the embedded SPA + /api) on
#                        :$WEB_PORT — the web bundle is built first and compiled in
# Then it seeds the test users (chat + sched), prints the env Playwright needs,
# and (in --serve mode) blocks until signalled, tearing everything down on exit.
#
# ── Modes ──
#   scripts/e2e-boot-server.sh                 # boot, print env, block (Ctrl-C to stop)
#   scripts/e2e-boot-server.sh --serve         # same as default (explicit)
#   scripts/e2e-boot-server.sh --print-env >env # boot, write env file, KEEP RUNNING in bg? No —
#                                               # --serve blocks; use the env it prints.
#
# Playwright (playwright.config.ts, the "live" project) launches this script as
# its webServer and waits on the web listener's /login. The script writes the resolved env to
# $E2E_ENV_FILE (default web/.e2e-live.env) so the Playwright config / specs can
# source the ports + secrets.
#
# ── Required tools ──
#   go, node, npm, podman, and a Postgres server (local `pg_ctl`/`initdb`, OR a
#   reachable instance via $E2E_DATABASE_DSN).
#
# ── Key env (all have defaults; override to suit local/CI) ──
#   CHAT_PORT            chat listener port            (default 18080)
#   ORCH_PORT            orchestrator listener port    (default 18000)
#   WEB_PORT             browser tier port (FLEET_WEB_ADDR) (default 3100)
#   FAKE_LLM_ADDR        fake LLM listen addr          (default 127.0.0.1:18090)
#   FLEET_SANDBOX_IMAGE  sandbox image ref             (default localhost/fleet-sandbox:latest)
#   E2E_DATABASE_DSN     base Postgres DSN to a server with CREATEDB rights;
#                        the script creates chat + sched DBs on it.
#                        (default: local instance at 127.0.0.1:5432 as the
#                        current user, or a throwaway cluster if none is up)
#   E2E_TEST_EMAIL       test user, a Fleet admin (default e2e@example.com)
#   E2E_TEST_PASSWORD    test password   (default e2e-test-password)
#   ADMIN_API_KEY        orchestrator admin key (default e2e-admin-key)
#   APP_SESSION_SECRET   web HMAC session secret
#   E2E_ENV_FILE         where to write resolved env (default web/.e2e-live.env)
#   E2E_WORKSPACE_BASE   parent for a unique run workspace (default /tmp/fleet-e2e-<uid>)
#   E2E_SKIP_WEB=1       boot only the backend (no web bundle build; FLEET_WEB_ADDR=off)
#   E2E_REUSE_DB=1       do not drop/recreate the chat+sched DBs
#   E2E_DB_NAME          the database the run creates (default fleet_e2e); a
#                        concurrent run on the same server needs its own name
#   E2E_RUN_DIR          logs + throwaway Postgres cluster (default .e2e-run)
#   E2E_PG_THROWAWAY=1   never reuse a server on 127.0.0.1:5432: with no
#                        E2E_DATABASE_DSN, always start a throwaway cluster
#   E2E_PG_PORT          the throwaway cluster's port (default 55433)
#   E2E_DROP_DB=1        drop the run's database on exit (make verify-live)
#   E2E_PID_FILE         file to record the server pids in (make verify-live)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"
# shellcheck source=scripts/e2e-sandbox-cleanup.sh
source "$REPO_ROOT/scripts/e2e-sandbox-cleanup.sh"

# ── config ──
CHAT_PORT="${CHAT_PORT:-18080}"
ORCH_PORT="${ORCH_PORT:-18000}"
WEB_PORT="${WEB_PORT:-3100}"
FAKE_LLM_ADDR="${FAKE_LLM_ADDR:-127.0.0.1:18090}"
# The suite's outside services: a stand-in Slack, a stand-in Teams and a
# recording email connector (web/e2e/live/support/outside.mjs). Never started in canary mode.
E2E_OUTSIDE_PORT="${E2E_OUTSIDE_PORT:-18095}"
E2E_SLACK_BOT_TOKEN="e2e-slack-bot-token"
E2E_SLACK_SIGNING_SECRET="e2e-slack-signing-secret" # web/e2e/live/support/slack.ts signs with it
E2E_TEAMS_APP_ID="e2e00000-0000-4000-8000-00000000000a" # web/e2e/live/support/teams.ts names both ids
E2E_TEAMS_TENANT_ID="e2e00000-0000-4000-8000-00000000000b"
E2E_TEAMS_CLIENT_SECRET="e2e-teams-client-secret"
FLEET_SANDBOX_IMAGE="${FLEET_SANDBOX_IMAGE:-localhost/fleet-sandbox:latest}"
E2E_TEST_EMAIL="${E2E_TEST_EMAIL:-e2e@example.com}"
E2E_TEST_PASSWORD="${E2E_TEST_PASSWORD:-e2e-test-password}"
ADMIN_API_KEY="${ADMIN_API_KEY:-e2e-admin-key}"
APP_SESSION_SECRET="${APP_SESSION_SECRET:-e2e-session-secret-0123456789abcdef}"
# TEST ONLY — throwaway Ed25519 pubkey so the "Use Elcano email" login path
# renders; the live suite never mints/verifies an elcano_auth token, so any
# shape-valid pubkey works. Not used in any deployment.
AUTH_SIGNING_PUBKEY="${AUTH_SIGNING_PUBKEY:-P8Lyn/xy8bS2SWcnPkg2kKiGBctyJZdEMMzNEixh0As=}"
E2E_ENV_FILE="${E2E_ENV_FILE:-$REPO_ROOT/web/.e2e-live.env}"
# CANARY MODE (E2E_CANARY=1): use REAL OpenRouter + Fleet's default model
# instead of the fake LLM. This is the drift canary — it spends a few credits to
# prove fleet still works against a genuine provider. In canary mode we keep the
# operator's OPENROUTER_API_KEY and do NOT set OPENROUTER_BASE_URL (so the real
# upstream is used) and do NOT start the fake. Everything else is identical.
E2E_CANARY="${E2E_CANARY:-0}"
# Empty delegates model selection to Fleet; no separately maintained canary slug.
CANARY_MODEL="${CANARY_MODEL:-}"
# Fake-LLM mode key: must be non-empty + sk-or-* for fleet's scheduled-mode
# validation; the FAKE llm ignores it. NEVER a real key — the live suite must
# not spend credits.
FAKE_OPENROUTER_KEY="sk-or-fake-e2e-do-not-bill"

BIN_DIR="$REPO_ROOT/.e2e-bin"
RUN_DIR="${E2E_RUN_DIR:-$REPO_ROOT/.e2e-run}"
E2E_DB_NAME="${E2E_DB_NAME:-fleet_e2e}"
# The name is interpolated into DROP/CREATE DATABASE, so it must be a plain
# identifier.
[[ "$E2E_DB_NAME" =~ ^[a-z_][a-z0-9_]{0,62}$ ]] || { echo "[e2e-boot] FATAL: E2E_DB_NAME must match ^[a-z_][a-z0-9_]*$" >&2; exit 1; }
E2E_PG_PORT="${E2E_PG_PORT:-55433}"
# fleet serve and `fleet admin add` run with FLEET_ENV_FILE=/dev/null: unset,
# they fall back to /etc/fleet/fleet.env or ./.env.local, so a developer's or a
# box's own settings (and credentials) would leak into the test server.
LOG_DIR="${E2E_LOG_DIR:-$RUN_DIR/logs}"
# The sandbox bind-mounts the workspace at the SAME host path inside the
# container and runs as uid 1000 (--userns=keep-id). If that path traverses a
# non-world-executable parent (e.g. /root is mode 0550 when running as root),
# the container user cannot enter it and run_python's chdir fails. So the
# workspace + bridge live under a world-traversable base, NOT under the repo
# when the repo sits inside a locked-down home. Override with E2E_WORKSPACE_BASE.
# Even an explicit E2E_WORKSPACE_BASE is a parent, never the cleanup scope:
# concurrent runs must have distinct mount sources to prove ownership.
WORKSPACE_BASE="$(e2e_create_workspace "${E2E_WORKSPACE_BASE:-${TMPDIR:-/tmp}/fleet-e2e-$(id -u)}")"
WORKSPACE_DIR="$WORKSPACE_BASE/workspace"
DATA_DIR="$WORKSPACE_BASE/data"
mkdir -p "$BIN_DIR" "$RUN_DIR" "$LOG_DIR" "$WORKSPACE_DIR" "$DATA_DIR"
# Make the base traversable by the container uid (parents must be enterable).
chmod 0755 "$WORKSPACE_BASE" "$WORKSPACE_DIR" "$DATA_DIR" 2>/dev/null || true

log() { printf '[e2e-boot] %s\n' "$*" >&2; }
die() { printf '[e2e-boot] FATAL: %s\n' "$*" >&2; exit 1; }

# ── cleanup trap: kill procs, remove only this run's sandbox containers ──
PIDS=()
FLEET_PID=""
PG_TEMP_DIR=""
PG_TEMP_STARTED=0
ADMIN_DSN=""
DB_CREATED=0
cleanup() {
  local ec=$?
  log "cleanup: tearing down (exit=$ec)"
  # fleet gets SIGINT, its immediate shutdown (SIGTERM is the deployment
  # drain, bounded only by FLEET_SHUTDOWN_GRACE_SECONDS, which start_fleet sets
  # to 0 because Playwright's SIGTERM reaches fleet directly). Every other
  # child gets SIGTERM: a background job of a non-interactive shell starts
  # with SIGINT ignored, and fake-llm installs no handler that would undo it.
  # Then wait against one deadline, so the caller does not return while a
  # server is still running, and kill what is left.
  local pid deadline=$(( $(date +%s) + 30 ))
  for pid in "${PIDS[@]:-}"; do
    [[ -n "$pid" ]] || continue
    if [[ "$pid" == "$FLEET_PID" ]]; then
      kill -INT "$pid" 2>/dev/null || true
    else
      kill -TERM "$pid" 2>/dev/null || true
    fi
  done
  for pid in "${PIDS[@]:-}"; do
    [[ -n "$pid" ]] || continue
    while kill -0 "$pid" 2>/dev/null && (( $(date +%s) < deadline )); do
      sleep 0.2
    done
    if kill -0 "$pid" 2>/dev/null; then
      log "cleanup: pid $pid still running at the 30s deadline; killing it"
      kill -KILL "$pid" 2>/dev/null || true
    fi
  done
  [[ -n "${E2E_PID_FILE:-}" ]] && rm -f "$E2E_PID_FILE"
  # fleet.instance identifies sandbox candidates; their unique bind-mount
  # sources prove they belong to THIS server/probe run. Other fleet instances
  # and concurrent sandbox tests share Podman's container-name namespace.
  e2e_cleanup_sandboxes "$WORKSPACE_BASE" || true
  # FORCE ends any session fleet has not closed yet (it was only just signalled).
  if [[ "${E2E_DROP_DB:-0}" == "1" && "$DB_CREATED" == "1" ]]; then
    if psql "$ADMIN_DSN" -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS $E2E_DB_NAME WITH (FORCE)" >/dev/null 2>&1; then
      log "cleanup: dropped database $E2E_DB_NAME"
    else
      log "cleanup: could not drop database $E2E_DB_NAME"
    fi
  fi
  # Stop the throwaway Postgres cluster if WE started one.
  if [[ "$PG_TEMP_STARTED" == "1" && -n "$PG_TEMP_DIR" ]]; then
    pg_ctl -D "$PG_TEMP_DIR/data" stop -m immediate >/dev/null 2>&1 || true
  fi
  log "cleanup: done"
}
# A signal only exits; the EXIT trap does the teardown. Trapping TERM with
# cleanup itself would return into the blocking loop in main() after cleaning
# up, so the script never exited and its caller (Playwright's webServer
# shutdown) waited out its timeout.
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# record_pid appends "<role> <pid>" to $E2E_PID_FILE (when set), so a caller
# can stop this script and its servers if this script dies, or is still
# booting, when the caller has to leave. The first line is this script.
record_pid() {
  [[ -n "${E2E_PID_FILE:-}" ]] && printf '%s %s\n' "$1" "$2" >>"$E2E_PID_FILE"
  return 0
}
record_pid boot "$$"

wait_http() { # url timeout_secs label
  local url="$1" timeout="${2:-60}" label="${3:-$1}" start now
  start=$(date +%s)
  while true; do
    if curl -fsS -o /dev/null --max-time 3 "$url" 2>/dev/null; then
      log "ready: $label ($url)"
      return 0
    fi
    now=$(date +%s)
    if (( now - start >= timeout )); then
      die "timeout waiting for $label at $url after ${timeout}s"
    fi
    sleep 0.5
  done
}

wait_pg() { # dsn timeout
  local dsn="$1" timeout="${2:-60}" start now
  start=$(date +%s)
  while true; do
    if psql "$dsn" -c 'SELECT 1' >/dev/null 2>&1; then return 0; fi
    now=$(date +%s)
    (( now - start >= timeout )) && die "timeout waiting for Postgres at $dsn"
    sleep 0.5
  done
}

# redact_dsn prints a DSN with any password in its userinfo masked.
redact_dsn() {
  printf '%s' "$1" | sed -E -e 's#^(postgres(ql)?://[^:/@]*):[^@/]*@#\1:***@#' -e 's#([?&]password=)[^&]*#\1***#g'
}

# ── 1. Postgres: reuse a reachable instance, else stand up a throwaway one ──
ensure_postgres() {
  local admin_dsn
  if [[ -n "${E2E_DATABASE_DSN:-}" ]]; then
    admin_dsn="$E2E_DATABASE_DSN"
    # The run's DSN is derived by swapping the URL's database; a libpq
    # key=value string has no URL path to swap, so it would leave fleet on the
    # admin database. Refuse it rather than write there.
    [[ "$admin_dsn" =~ ^postgres(ql)?:// ]] || die "E2E_DATABASE_DSN must be a postgres:// URL (a key=value DSN is not supported)"
    log "postgres: using provided E2E_DATABASE_DSN"
  elif [[ "${E2E_PG_THROWAWAY:-0}" != "1" ]] && PGCONNECT_TIMEOUT=2 psql "postgres://127.0.0.1:5432/postgres" -c 'SELECT 1' >/dev/null 2>&1; then
    admin_dsn="postgres://127.0.0.1:5432/postgres"
    log "postgres: using local instance at 127.0.0.1:5432"
  elif [[ "${E2E_PG_THROWAWAY:-0}" != "1" ]] && PGCONNECT_TIMEOUT=2 psql "postgres://postgres@127.0.0.1:5432/postgres" -c 'SELECT 1' >/dev/null 2>&1; then
    admin_dsn="postgres://postgres@127.0.0.1:5432/postgres"
    log "postgres: using local instance (postgres role) at 127.0.0.1:5432"
  else
    log "postgres: no reachable instance; starting a throwaway cluster"
    command -v initdb >/dev/null 2>&1 || die "no Postgres reachable and initdb not found"
    PG_TEMP_DIR="$RUN_DIR/pg"
    rm -rf "$PG_TEMP_DIR"; mkdir -p "$PG_TEMP_DIR/data"
    # Drop to the postgres user if we are root (initdb refuses to run as root).
    if [[ "$(id -u)" == "0" ]] && id postgres >/dev/null 2>&1; then
      chown -R postgres "$PG_TEMP_DIR"
      su postgres -c "initdb -D '$PG_TEMP_DIR/data' -A trust -U postgres" >"$LOG_DIR/pg-init.log" 2>&1
      su postgres -c "pg_ctl -D '$PG_TEMP_DIR/data' -o '-p $E2E_PG_PORT -k \"$PG_TEMP_DIR\" -h 127.0.0.1' -l '$LOG_DIR/pg.log' start" >/dev/null 2>&1
    else
      initdb -D "$PG_TEMP_DIR/data" -A trust -U postgres >"$LOG_DIR/pg-init.log" 2>&1
      pg_ctl -D "$PG_TEMP_DIR/data" -o "-p $E2E_PG_PORT -k '$PG_TEMP_DIR' -h 127.0.0.1" -l "$LOG_DIR/pg.log" start >/dev/null 2>&1
    fi
    PG_TEMP_STARTED=1
    admin_dsn="postgres://postgres@127.0.0.1:$E2E_PG_PORT/postgres"
    wait_pg "$admin_dsn" 60
  fi

  # Never print a password the DSN may carry.
  log "postgres: admin=$(redact_dsn "$admin_dsn")"

  if [[ "${E2E_REUSE_DB:-0}" != "1" ]]; then
    log "postgres: (re)creating a fresh database (both stores, schemas chat + sched)"
    psql "$admin_dsn" -v ON_ERROR_STOP=1 >/dev/null 2>&1 <<SQL || true
DROP DATABASE IF EXISTS $E2E_DB_NAME;
SQL
    psql "$admin_dsn" -v ON_ERROR_STOP=1 <<SQL >>"$LOG_DIR/pg.log" 2>&1
CREATE DATABASE $E2E_DB_NAME;
SQL
    ADMIN_DSN="$admin_dsn"
    DB_CREATED=1
  fi

  # The run's DSN is the admin DSN with its database swapped: userinfo, host,
  # port and query (a Unix-socket ?host=/dir, an sslmode) carry over as given.
  # A dbname= (or database=) query parameter overrides the URL path in libpq
  # and pgx, so it is dropped; the check below catches any other override.
  local base query="" kept="" param
  base="${admin_dsn%%\?*}"
  [[ "$admin_dsn" == *\?* ]] && query="${admin_dsn#*\?}"
  local -a params=()
  IFS='&' read -r -a params <<<"$query"
  for param in "${params[@]}"; do
    case "$param" in
      ""|dbname=*|database=*) ;;
      *) kept="${kept:+$kept&}$param" ;;
    esac
  done
  # The TLS setting stays the admin DSN's own: with no sslmode= there, psql
  # created the database under libpq's default (prefer), and forcing
  # sslmode=disable here would fail against a server that requires TLS.
  DB_DSN="$(printf '%s' "$base" | sed -E "s#^(postgres(ql)?://[^/]*)(/.*)?\$#\\1/$E2E_DB_NAME#")${kept:+?$kept}"
  log "postgres: DSN = $(redact_dsn "$DB_DSN")"
  # For a spec that checks what is in the database, or moves a schedule's due
  # time instead of waiting for it (e2e/live/liveDb.ts). It may hold a
  # password: readable by this user only, and never logged.
  ( umask 077 && printf '%s' "$DB_DSN" >"$RUN_DIR/db.dsn" )
  # The whole point of the run's DSN is that it names the run's database, not
  # the admin one: prove it before fleet migrates and seeds through it.
  local got err
  err="$LOG_DIR/pg-dsn-check.log"
  got="$(psql "$DB_DSN" -Atc 'SELECT current_database()' 2>"$err" || true)"
  if [[ "$got" != "$E2E_DB_NAME" ]]; then
    [[ -s "$err" ]] && log "postgres: $(tail -n 1 "$err")"
    die "the run's DSN connects to database '${got:-<none>}', not $E2E_DB_NAME; refusing to migrate or seed it (a database override in the test DSN, or the error above)"
  fi
}

# ── 2. build Go binaries ──
# A transient module-proxy failure is a real CI outcome here, not a hypothetical:
# a `read: connection reset by peer` while fetching ONE module zip
# (google.golang.org/api) failed the whole live suite on a push to main. This
# build is the first thing in the boot sequence that needs the FULL module graph
# — the sandbox-invariant `go test` step ahead of it in CI pulls only part of it
# — so a proxy hiccup lands exactly here and reads as "the live stack is broken".
#
# So retry, but ONLY on a failure that looks like a fetch/network error: a
# compile error is deterministic, and retrying it just burns minutes before
# reporting the same red. Deliberately NOT in the pattern: `checksum mismatch`
# and `SECURITY ERROR` — a go.sum mismatch is a supply-chain signal, and
# retrying it is exactly the wrong reflex.
BUILD_TRANSIENT_RE='connection reset by peer|i/o timeout|TLS handshake|unexpected EOF|connection refused|no such host|server misbehaving|Client\.Timeout|dial tcp|Bad Gateway|Service Unavailable|Gateway Timeout'

# go_build_retry OUT PKG LABEL — build PKG to OUT, retrying a transient fetch
# error up to 3 times, and tail the log to stderr on the way out. The tail
# matters: build.log is an uploaded artifact in CI and lives under .e2e-run/
# locally, so "FATAL: go build fleet failed (see …)" alone means every
# diagnosis starts with downloading a zip. Put the reason in the job output.
go_build_retry() {
  local out="$1" pkg="$2" label="$3" attempt=1 max=3
  local attempt_log="$LOG_DIR/build-attempt.log"
  while true; do
    if GOTOOLCHAIN=auto go build -o "$out" "$pkg" >"$attempt_log" 2>&1; then
      cat "$attempt_log" >>"$LOG_DIR/build.log"
      return 0
    fi
    cat "$attempt_log" >>"$LOG_DIR/build.log"
    if [[ "$attempt" -ge "$max" ]] || ! grep -Eq "$BUILD_TRANSIENT_RE" "$attempt_log"; then
      log "build: $label FAILED (attempt $attempt/$max) — last 40 lines:"
      tail -n 40 "$attempt_log" >&2
      return 1
    fi
    log "build: $label hit a transient module-fetch error (attempt $attempt/$max); retrying in $((attempt * 5))s"
    sleep "$((attempt * 5))"
    attempt=$((attempt + 1))
  done
}

build_binaries() {
  # The web bundle first: the fleet binary embeds it (internal/webui, ADR-0091).
  if [[ "${E2E_SKIP_WEB:-0}" != "1" ]]; then
    log "web: npm ci + vite build (embedded into the fleet binary below)"
    ( cd "$REPO_ROOT/web" && { [[ -d node_modules ]] || npm ci >>"$LOG_DIR/web-build.log" 2>&1; } ) || die "npm ci failed (see $LOG_DIR/web-build.log)"
    ( cd "$REPO_ROOT/web" && npm run build >>"$LOG_DIR/web-build.log" 2>&1 ) || die "web build failed (see $LOG_DIR/web-build.log)"
  fi
  log "build: go build fleet + fake-llm"
  # One unified `fleet` binary (#461): `fleet serve` runs the server, `fleet <verb>`
  # is the operator CLI (user provisioning below). No separate admin binary needed.
  go_build_retry "$BIN_DIR/fleet"    ./cmd/fleet    fleet    || die "go build fleet failed (see $LOG_DIR/build.log)"
  go_build_retry "$BIN_DIR/fake-llm" ./cmd/fake-llm fake-llm || die "go build fake-llm failed (see $LOG_DIR/build.log)"
  go_build_retry "$BIN_DIR/fake-mail" ./cmd/fake-mail fake-mail || die "go build fake-mail failed (see $LOG_DIR/build.log)"
}

# ── 3. ensure the sandbox image, then probe it ──
ensure_sandbox() {
  command -v podman >/dev/null 2>&1 || die "podman is required for the live sandbox"
  if ! podman image exists "$FLEET_SANDBOX_IMAGE" 2>/dev/null; then
    log "sandbox: image $FLEET_SANDBOX_IMAGE not present; building locally"
    # FLEET_SERVICE_NAME points at a unit that does not exist ON PURPOSE: the
    # builder delegates a root build to the fleet unit's User= so `sudo fleet
    # update` lands the image where the SERVICE reads it — the right call for
    # a deployment, the wrong one here, because this harness probes and boots
    # fleet as the INVOKING user, whose store is a separate namespace. On a
    # provisioned box a root run would otherwise build into the service user's
    # store, find nothing in its own, and rebuild-then-fail on every run. Do
    # NOT "fix" that by removing the builder's delegation — it protects the
    # real deployment path.
    IMAGE_NAME="${FLEET_SANDBOX_IMAGE%%:*}" FLEET_SERVICE_NAME="fleet-e2e-no-delegation" \
      "$REPO_ROOT/scripts/build-sandbox-image.sh" "${FLEET_SANDBOX_IMAGE##*:}" \
      >>"$LOG_DIR/sandbox-build.log" 2>&1 || die "sandbox image build failed (see $LOG_DIR/sandbox-build.log)"
  fi
  # Pay podman's one-time keep-id id-remapped layer copy BEFORE the probe —
  # the same thing fleet does at boot, for the same reason (#1358).
  #
  # The FIRST keep-id start of a given image makes podman build an id-remapped
  # copy of every layer into the rootless store: ~12s on a fast disk, minutes
  # on a slow one. fleet absorbs that in sandbox.PrewarmKeepIDImage under a
  # 15-minute budget, but that runs inside `fleet serve` — which this script
  # does not start until AFTER the probe. So the probe was paying the copy
  # itself, under NewContainer's plain 30s StartTimeout, on an image built
  # seconds earlier and never once started. That is a coin flip on runner
  # speed, and it is how the 2026-09-11 nightly canary died: the probe burned
  # 33.8s — one expired 30s start — and reported only "the container sandbox
  # is not working", while the same commit on the same runner image passed in
  # 13s hours later.
  #
  # The idmap string must stay VERBATIM identical to sandbox.keepIDUserns:
  # podman keys the cached copy on (image, idmap), so a different string
  # primes the wrong entry and buys nothing.
  #
  # Best-effort, exactly as fleet's pre-warm is: if this fails the probe still
  # runs and now reports why, and its own timeout remains the backstop.
  log "sandbox: pre-warming the keep-id id-remapped copy of $FLEET_SANDBOX_IMAGE (one-time; minutes on slow disks)"
  prewarm_start=$(date +%s)
  prewarm_cmd=(podman run --rm "--userns=keep-id:uid=1000,gid=1000" "$FLEET_SANDBOX_IMAGE" true)
  # `timeout` bounds a wedged podman without depending on it: not every dev box
  # (macOS) ships coreutils' timeout, and the harness must run there too.
  if command -v timeout >/dev/null 2>&1; then
    prewarm_cmd=(timeout 900 "${prewarm_cmd[@]}")
  fi
  if "${prewarm_cmd[@]}" >>"$LOG_DIR/sandbox-prewarm.log" 2>&1; then
    log "sandbox: keep-id copy ready in $(( $(date +%s) - prewarm_start ))s"
  else
    log "sandbox: keep-id pre-warm FAILED after $(( $(date +%s) - prewarm_start ))s (continuing — the probe below pays the copy under its own start timeout and will report the error):"
    tail -n 20 "$LOG_DIR/sandbox-prewarm.log" >&2 || true
  fi
  log "sandbox: probing $FLEET_SANDBOX_IMAGE (bash + run_python, normal + lockdown)"
  go_build_retry "$BIN_DIR/sandbox-probe" ./cmd/sandbox-probe sandbox-probe \
    || die "go build sandbox-probe failed (see $LOG_DIR/build.log)"
  mkdir -p "$WORKSPACE_BASE/probe-workspace" "$WORKSPACE_BASE/probe-bridge"
  chmod 0755 "$WORKSPACE_BASE/probe-workspace" "$WORKSPACE_BASE/probe-bridge" 2>/dev/null || true
  if ! FLEET_SANDBOX_IMAGE="$FLEET_SANDBOX_IMAGE" \
    SANDBOX_WORKSPACE="$WORKSPACE_BASE/probe-workspace" \
    SANDBOX_BRIDGE_DIR="$WORKSPACE_BASE/probe-bridge" \
    SANDBOX_SUPPORTING="" \
    "$BIN_DIR/sandbox-probe" >>"$LOG_DIR/sandbox-probe.log" 2>&1; then
    # Put the reason in the job output, for the same reason go_build_retry
    # tails build.log: "see .e2e-run/logs/sandbox-probe.log" is a dead end in
    # CI. The e2e-canary lane uploads NOTHING from that directory on purpose —
    # it is the one job that boots with a real OPENROUTER_API_KEY, and an
    # artifact on a public repo is world-downloadable — so before this tail a
    # red canary reported only "the container sandbox is not working" and the
    # podman error underneath it was unrecoverable after the runner was gone.
    # stderr is the channel that is safe to say it on: Actions masks registered
    # secrets in the log stream, and does not mask inside an artifact.
    log "sandbox: probe FAILED — last 60 lines of sandbox-probe.log:"
    tail -n 60 "$LOG_DIR/sandbox-probe.log" >&2 || true
    # The rootless network stack is the part of this that drifts underneath us
    # (a hosted-runner image bump, a podman major that changes the default
    # backend), and it is invisible in a probe failure otherwise. Name the
    # backend and whether each helper binary is actually on PATH.
    log "sandbox: podman diagnostics —"
    podman version >&2 || true
    podman info --format 'networkBackend={{.Host.NetworkBackend}} rootless={{.Host.Security.Rootless}}' >&2 || true
    for helper in pasta slirp4netns netavark crun conmon; do
      printf '[e2e-boot]   %-12s %s\n' "$helper" "$(command -v "$helper" || echo 'NOT ON PATH')" >&2
    done
    die "sandbox probe FAILED — the container sandbox is not working (see $LOG_DIR/sandbox-probe.log)"
  fi
  log "sandbox: probe OK"
}

# ── 4. start fake-llm (skipped in canary mode) ──
start_fake_llm() {
  if [[ "$E2E_CANARY" == "1" ]]; then
    log "fake-llm: SKIPPED (canary mode → real OpenRouter)"
    return
  fi
  log "fake-llm: starting on $FAKE_LLM_ADDR"
  "$BIN_DIR/fake-llm" -addr "$FAKE_LLM_ADDR" >"$LOG_DIR/fake-llm.log" 2>&1 &
  PIDS+=("$!")
  record_pid server "$!"
  wait_http "http://$FAKE_LLM_ADDR/healthz" 30 "fake-llm"
}

# ── 4b. start the outside services ──
start_outside() {
  if [[ "$E2E_CANARY" == "1" ]]; then
    log "outside services: SKIPPED (canary mode)"
    return
  fi
  log "outside services: starting on 127.0.0.1:$E2E_OUTSIDE_PORT"
  E2E_SLACK_BOT_TOKEN="$E2E_SLACK_BOT_TOKEN" \
  E2E_TEAMS_APP_ID="$E2E_TEAMS_APP_ID" \
  E2E_TEAMS_TENANT_ID="$E2E_TEAMS_TENANT_ID" \
  E2E_TEAMS_CLIENT_SECRET="$E2E_TEAMS_CLIENT_SECRET" \
    node "$REPO_ROOT/web/e2e/live/support/outside.mjs" "$E2E_OUTSIDE_PORT" >"$LOG_DIR/outside.log" 2>&1 &
  PIDS+=("$!")
  record_pid server "$!"
  wait_http "http://127.0.0.1:$E2E_OUTSIDE_PORT/healthz" 30 "outside services"
}

# ── 5. boot fleet (both listeners) ──

# client_bundle prints the client bundle fleet runs with: the generic one,
# plus two connectors that send nothing: the fake outgoing mail service
# (cmd/fake-mail), whose emails land in $E2E_ENV_FILE.mail.jsonl, and the outbox
# of the outside services (start_outside), whose emails a spec reads over HTTP
# from there. The canary keeps the generic bundle: it checks the real provider.
client_bundle() {
  if [[ "$E2E_CANARY" == "1" ]]; then
    printf '%s' "$REPO_ROOT/config/default"
    return
  fi
  local bundle="$WORKSPACE_BASE/bundle" outbox
  outbox="$(cd "$(dirname "$E2E_ENV_FILE")" && pwd)/$(basename "$E2E_ENV_FILE").mail.jsonl"
  : >"$outbox"
  rm -rf "$bundle"
  cp -R "$REPO_ROOT/config/default" "$bundle"
  grep -qx 'mcp_servers: \[\]' "$bundle/manifest.yaml" || die "config/default/manifest.yaml has no 'mcp_servers: []' line to add the fake mail service to"
  awk -v cmd="$BIN_DIR/fake-mail" -v outbox="$outbox" -v outside="http://127.0.0.1:$E2E_OUTSIDE_PORT/mail/mcp" '
    $0 == "mcp_servers: []" {
      print "mcp_servers:"
      print "  - name: fakemail"
      print "    type: stdio"
      print "    command: \"" cmd "\""
      print "    args: [\"-outbox\", \"" outbox "\"]"
      print "    always: true"
      print "  - name: outbox"
      print "    type: http"
      print "    url: \"" outside "\""
      print "    always: true"
      print "    display_name: Outbox"
      print "    tools: [send_email]"
      print "    approved_call_timeout_seconds: 5"
      next
    }
    { print }' "$REPO_ROOT/config/default/manifest.yaml" >"$bundle/manifest.yaml"
  printf '%s' "$bundle"
}

start_fleet() {
  mkdir -p "$DATA_DIR" "$WORKSPACE_DIR"
  local web_addr="127.0.0.1:$WEB_PORT"
  [[ "${E2E_SKIP_WEB:-0}" == "1" ]] && web_addr="off"
  # LLM wiring: fake by default (deterministic, free); REAL OpenRouter in canary.
  local llm_key llm_base default_model
  local chat_model="${FLEET_DEFAULT_MODEL:-}"
  if [[ "$E2E_CANARY" == "1" ]]; then
    [[ -n "${OPENROUTER_API_KEY:-}" ]] || die "canary mode requires a real OPENROUTER_API_KEY in env"
    llm_key="$OPENROUTER_API_KEY"
    llm_base=""  # empty → fleet uses the hardcoded upstream OpenRouter URL
    default_model="${CANARY_MODEL:-$chat_model}"
    chat_model="$default_model"
    log "fleet: booting chat :$CHAT_PORT + orchestrator :$ORCH_PORT (LLM → REAL OpenRouter, model=${chat_model:-Fleet default})"
  else
    llm_key="$FAKE_OPENROUTER_KEY"
    llm_base="http://$FAKE_LLM_ADDR"
    default_model="anthropic/claude-opus-4.8"
    log "fleet: booting chat :$CHAT_PORT + orchestrator :$ORCH_PORT (LLM → fake)"
  fi
  local bundle
  bundle="$(client_bundle)"
  # The agent loop runs in-process on the host (the only runtime); tool calls run
  # in the real podman sandbox. The host-local fake LLM is reachable directly.
  #
  # fleet runs with the run's data directory as its working directory, so any
  # path setting left at a relative default (EMAIL_ATTACHMENT_DIR is
  # ./data/attachments) lands in this run, not in the checkout: there the
  # server's attachment sweep would prune a developer's own files against this
  # run's empty database. The attachment directory is also set outright. exec
  # keeps the background job's pid fleet's own.
  local slack_token="" slack_secret="" slack_api=""
  local teams_app="" teams_tenant="" teams_secret="" teams_api=""
  if [[ "$E2E_CANARY" != "1" ]]; then
    slack_token="$E2E_SLACK_BOT_TOKEN" slack_secret="$E2E_SLACK_SIGNING_SECRET"
    slack_api="http://127.0.0.1:$E2E_OUTSIDE_PORT/slack/api"
    teams_app="$E2E_TEAMS_APP_ID" teams_tenant="$E2E_TEAMS_TENANT_ID" teams_secret="$E2E_TEAMS_CLIENT_SECRET"
    teams_api="http://127.0.0.1:$E2E_OUTSIDE_PORT/teams"
  fi
  ( cd "$DATA_DIR" && \
  FLEET_CLIENT_CONFIG_DIR="$bundle" \
  FLEET_SLACK_BOT_TOKEN="$slack_token" \
  FLEET_SLACK_SIGNING_SECRET="$slack_secret" \
  FLEET_SLACK_API_URL="$slack_api" \
  FLEET_TEAMS_APP_ID="$teams_app" \
  FLEET_TEAMS_TENANT_ID="$teams_tenant" \
  FLEET_TEAMS_CLIENT_SECRET="$teams_secret" \
  FLEET_TEAMS_API_URL="$teams_api" \
  FLEET_PUBLIC_URL="http://127.0.0.1:$WEB_PORT" \
  FLEET_SERVER_ADDR="127.0.0.1:$CHAT_PORT" \
  FLEET_ORCHESTRATOR_ADDR="127.0.0.1:$ORCH_PORT" \
  FLEET_WEB_ADDR="$web_addr" \
  APP_SESSION_SECRET="$APP_SESSION_SECRET" \
  FLEET_ENV_FILE=/dev/null \
  DATABASE_URL="$DB_DSN" \
  OPENROUTER_API_KEY="$llm_key" \
  OPENROUTER_BASE_URL="$llm_base" \
  FLEET_SANDBOX_IMAGE="$FLEET_SANDBOX_IMAGE" \
  FLEET_WORKSPACE_ROOT="$WORKSPACE_DIR" \
  FLEET_DATA_DIR="$DATA_DIR" \
  EMAIL_ATTACHMENT_DIR="$DATA_DIR/attachments" \
  ADMIN_API_KEY="$ADMIN_API_KEY" \
  AUTH_SIGNING_PUBKEY="$AUTH_SIGNING_PUBKEY" \
  FLEET_DEFAULT_MODEL="$chat_model" \
  FLEET_TITLE_MODEL="$default_model" \
  FLEET_TASK_MODEL="$default_model" \
  FLEET_TIMEZONE="UTC" \
  FLEET_SCHED_TICK_SECONDS=2 \
  FLEET_SHUTDOWN_GRACE_SECONDS=0 \
    exec "$BIN_DIR/fleet" ) >"$LOG_DIR/fleet.log" 2>&1 &
  PIDS+=("$!")
  record_pid server "$!"
  FLEET_PID="$!"
  # /readyz: booted and its databases answer. Not /healthz, which reports
  # model-provider state (503 while a model's circuit breaker is open).
  wait_http "http://127.0.0.1:$CHAT_PORT/readyz" 90 "fleet chat"
  wait_http "http://127.0.0.1:$ORCH_PORT/health" 90 "fleet orchestrator"
}

# ── seed the test user ──
# One identity table (#2049 M4, ADR-0105): a person is one account, and
# Operations Center admin IS the Fleet admin role. `fleet admin add` makes the
# test email that account — password login for chat, and the Operations
# Center through the same session cookie (the gateway's session principal,
# resolved against core.users; ADR-0108). Idempotent, so E2E_REUSE_DB=1 re-runs are fine.
seed_users() {
  log "seed: Fleet admin $E2E_TEST_EMAIL (chat + Operations Center)"
  ( cd "$DATA_DIR" && \
  FLEET_ENV_FILE=/dev/null \
  EMAIL_ATTACHMENT_DIR="$DATA_DIR/attachments" \
  DATABASE_URL="$DB_DSN" \
    exec "$BIN_DIR/fleet" admin add "$E2E_TEST_EMAIL" --password - ) <<<"$E2E_TEST_PASSWORD" \
    >>"$LOG_DIR/seed.log" 2>&1 || die "seed: fleet admin add $E2E_TEST_EMAIL failed (see $LOG_DIR/seed.log)"
}

# ── 6. web: the fleet binary's own browser tier ──
start_web() {
  [[ "${E2E_SKIP_WEB:-0}" == "1" ]] && { log "web: skipped (E2E_SKIP_WEB=1)"; return; }
  wait_http "http://127.0.0.1:$WEB_PORT/login" 90 "web (fleet browser tier)"
}

# ── write the env Playwright + specs need ──
write_env() {
  cat >"$E2E_ENV_FILE" <<EOF
# Generated by scripts/e2e-boot-server.sh — resolved live-stack endpoints.
E2E_LIVE=1
WEB_PORT=$WEB_PORT
E2E_BASE_URL=http://127.0.0.1:$WEB_PORT
CHAT_PORT=$CHAT_PORT
ORCH_PORT=$ORCH_PORT
FAKE_LLM_ADDR=$FAKE_LLM_ADDR
E2E_OUTSIDE_PORT=$E2E_OUTSIDE_PORT
CHAT_SERVER_URL=http://127.0.0.1:$CHAT_PORT
ORCHESTRATOR_SERVER_URL=http://127.0.0.1:$ORCH_PORT
ADMIN_API_KEY=$ADMIN_API_KEY
APP_SESSION_SECRET=$APP_SESSION_SECRET
AUTH_SIGNING_PUBKEY=$AUTH_SIGNING_PUBKEY
E2E_TEST_EMAIL=$E2E_TEST_EMAIL
E2E_TEST_PASSWORD=$E2E_TEST_PASSWORD
FLEET_SANDBOX_IMAGE=$FLEET_SANDBOX_IMAGE
EOF
  log "env: wrote $E2E_ENV_FILE"
  log "==== LIVE STACK READY ===="
  cat "$E2E_ENV_FILE" >&2
}

main() {
  ensure_postgres
  build_binaries
  ensure_sandbox
  start_fake_llm
  start_outside
  start_fleet
  seed_users
  start_web
  write_env

  case "${1:-}" in
    --print-env-only)
      # Used by callers that manage the lifecycle externally; this script still
      # holds the procs, so this mode just blocks like --serve.
      ;;
  esac

  log "stack up. Blocking until signalled (Ctrl-C to tear down)."
  # Block forever; the EXIT trap tears everything down on signal.
  while true; do sleep 3600 & wait $!; done
}

main "$@"
