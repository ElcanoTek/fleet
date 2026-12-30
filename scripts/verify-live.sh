#!/usr/bin/env bash
# verify-live.sh: `make verify-live`, the end-to-end check a change must pass
# before anyone calls it done (AGENTS.md "Build · test · lint").
#
# It boots the REAL fleet server built from this working tree (the same
# scripts/e2e-boot-server.sh the e2e-live CI job uses) against a throwaway
# database, with the fake model provider (cmd/fake-llm) and the real
# rootless-Podman sandbox, then walks the core chat flows in headless Chrome
# with Playwright: sign in, open a chat, send a message, see the reply, answer
# an approval card. FLOW=<spec> adds the spec for the flow a change touched.
#
# Isolation, so it can run next to a developer's own fleet and next to runs in
# other checkouts (runs in the SAME checkout share its build outputs, so they
# take turns on a lock):
#   - free ports for every listener, chosen per run, all on 127.0.0.1;
#   - a database of its own (fleet_verify_<random>), dropped on exit, on
#     E2E_DATABASE_DSN, else FLEET_TEST_DATABASE_URL (the repo's test server),
#     else a throwaway Postgres cluster in the run directory (needs initdb);
#     never a server it merely finds on 127.0.0.1:5432;
#   - a scrubbed environment: only an allowlist of variables reaches the
#     server, so no cloud credential or real model key does, and the model
#     base URL points at the local fake;
#   - logs, the env file, Playwright's results and the sandbox workspaces in a
#     fresh temporary directory, deleted after a pass and kept (path printed)
#     after a failure.
#
# Teardown runs on every exit path: the boot script's EXIT trap (Playwright
# stops it with SIGTERM) stops the server, the fake, this run's sandbox
# containers and the throwaway cluster, and drops the database; this script's
# own trap stops any server still running from the boot script's pid file and
# repeats the container and database cleanup, in case the boot script was
# killed before its trap could run.
#
# Usage:
#   make verify-live
#   make verify-live FLOW=web/e2e/live/turn-lifecycle.spec.ts
#   make verify-live FLOW="conversation-mgmt edit-regenerate"   # spec names in web/e2e/live
#   make verify-live FLOW=all                                   # the whole live suite
#
# Prerequisites: go, node + npm, podman (rootless, with pasta), psql, and
# either a test database URL or initdb/pg_ctl; Google Chrome, or Playwright's
# Chromium (`cd web && npx playwright install chromium`). The sandbox image
# (localhost/fleet-sandbox:latest) is built on first use if absent.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# ── 1. scrub the environment (allowlist, re-exec once) ──
# An allowlist, not a denylist: a credential nobody thought to name must not
# reach the server either. Everything the toolchain, Podman and Playwright need
# is kept, plus the knobs a caller may set (E2E_DATABASE_DSN,
# E2E_BROWSER_CHANNEL, and FLEET_SSE_BUFFER_DURATION, with which
# open-chat-catch-up runs against a server that forgot its turns); other E2E_*
# variables a shell may export (E2E_REUSE_DB, E2E_SKIP_WEB, E2E_CANARY, ...) are
# dropped, since this script sets the ones it needs and any other would change
# what it tests.
if [[ "${VERIFY_LIVE_SCRUBBED:-0}" != "1" ]]; then
  keep=(PATH HOME USER LOGNAME SHELL LANG LC_ALL TERM TMPDIR TZ XDG_RUNTIME_DIR
    XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME DBUS_SESSION_BUS_ADDRESS
    CONTAINER_HOST CONTAINERS_CONF CONTAINERS_STORAGE_CONF
    GOPATH GOROOT GOCACHE GOMODCACHE GOFLAGS GOPROXY GONOSUMDB GOPRIVATE GOTOOLCHAIN
    NPM_CONFIG_CACHE PLAYWRIGHT_BROWSERS_PATH CI FLOW FLEET_SANDBOX_IMAGE
    FLEET_TEST_DATABASE_URL E2E_DATABASE_DSN E2E_BROWSER_CHANNEL
    FLEET_SSE_BUFFER_DURATION
    MISE_DATA_DIR MISE_CONFIG_DIR MISE_SHELL)
  args=()
  for name in "${keep[@]}"; do
    [[ -n "${!name+x}" ]] && args+=("$name=${!name}")
  done
  # FLEET_ENV_FILE=/dev/null: unset, fleet's env-file resolver falls back to
  # /etc/fleet/fleet.env or ./.env.local, a developer's or a box's own settings.
  exec env -i "${args[@]}" VERIFY_LIVE_SCRUBBED=1 FLEET_ENV_FILE=/dev/null \
    AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
    bash "$0" "$@"
fi

# shellcheck source=scripts/e2e-sandbox-cleanup.sh
source "$REPO_ROOT/scripts/e2e-sandbox-cleanup.sh"

START_TS=$(date +%s)
say() { printf '[verify-live] %s\n' "$*" >&2; }

# Debian and Ubuntu keep the Postgres server tools out of PATH.
if ! command -v initdb >/dev/null 2>&1; then
  for d in /usr/lib/postgresql/*/bin; do
    [[ -x "$d/initdb" && -x "$d/pg_ctl" ]] && PG_BIN="$d"
  done
  [[ -n "${PG_BIN:-}" ]] && PATH="$PATH:$PG_BIN"
fi

for tool in go node npm podman psql; do
  command -v "$tool" >/dev/null 2>&1 || { say "FAIL: $tool is required and not on PATH"; exit 1; }
done

# Runs in one checkout share .e2e-bin and the embedded web bundle (a second
# vite build empties the directory the first go build is embedding), so they
# take turns; runs in other checkouts are independent.
if command -v flock >/dev/null 2>&1; then
  exec 9>"$REPO_ROOT/.e2e-verify-live.lock"
  if ! flock -n 9; then
    say "another make verify-live is running in this checkout; waiting for it"
    flock 9
  fi
else
  say "flock not found: not guarding against a second run in this checkout"
fi

# ── 2. pick the flows ──
WEB_DIR="$REPO_ROOT/web"
SPECS=(e2e/live/auth.spec.ts e2e/live/chat-approval.spec.ts)
FLOW="${FLOW:-}"
if [[ "$FLOW" == "all" ]]; then
  SPECS=(e2e/live)
elif [[ -n "$FLOW" ]]; then
  for f in ${FLOW//,/ }; do
    # Accept a path from the repo root, from web/, or a bare name in e2e/live,
    # with or without a leading ./ and the .spec.ts suffix.
    f="${f#./}"
    f="${f#web/}"
    f="${f#e2e/live/}"
    f="${f%.spec.ts}"
    # Playwright reads each path argument as a regular expression and runs
    # whatever matches, so a name outside this set, or one with a directory
    # in it, could quietly match nothing (or something else) and still PASS.
    [[ "$f" =~ ^[A-Za-z0-9_-]+$ ]] || { say "FAIL: FLOW names $f; give a spec name in web/e2e/live (letters, digits, - and _), e.g. FLOW=turn-lifecycle"; exit 1; }
    [[ -f "$WEB_DIR/e2e/live/$f.spec.ts" ]] || { say "FAIL: FLOW names $f, but web/e2e/live/$f.spec.ts does not exist"; exit 1; }
    SPECS+=("e2e/live/$f\\.spec\\.ts")
  done
fi

# ── 3. per-run state: database, directory, ports ──
# The database checks come first: a refusal here leaves nothing behind.
ADMIN_DSN="${E2E_DATABASE_DSN:-${FLEET_TEST_DATABASE_URL:-}}"
if [[ -n "$ADMIN_DSN" ]]; then
  [[ "$ADMIN_DSN" =~ ^postgres(ql)?:// ]] || { say "FAIL: the test database DSN must be a postgres:// URL (a key=value DSN is not supported)"; exit 1; }
elif ! command -v initdb >/dev/null 2>&1 || ! command -v pg_ctl >/dev/null 2>&1; then
  say "FAIL: no test database: set FLEET_TEST_DATABASE_URL (or E2E_DATABASE_DSN) to a server whose role may CREATE DATABASE, or install the Postgres server (initdb, pg_ctl) for a throwaway cluster"
  exit 1
fi
# Canonical (pwd -P): the backstop matches sandbox containers by their bind
# mount source, which Podman reports with symlinks resolved and no "//".
RUN_DIR="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/fleet-verify-live.XXXXXXXX")" && pwd -P)"
# The sandbox container user must be able to traverse to its workspace.
chmod 0755 "$RUN_DIR"
mkdir -p "$RUN_DIR/ws" && chmod 0755 "$RUN_DIR/ws"

free_ports() { # n → n distinct free 127.0.0.1 ports, one per line
  node -e '
    const net = require("net");
    const n = Number(process.argv[1]); const servers = [];
    (async () => {
      for (let i = 0; i < n; i++) {
        const srv = net.createServer(); servers.push(srv);
        await new Promise((ok, bad) => srv.once("error", bad).listen(0, "127.0.0.1", ok));
        console.log(srv.address().port);
      }
      servers.forEach((srv) => srv.close());
    })().catch((e) => { console.error(e); process.exit(1); });
  ' "$1"
}
mapfile -t PORTS < <(free_ports 6)
[[ "${#PORTS[@]}" == 6 ]] || { say "FAIL: could not reserve free ports"; exit 1; }

DB_NAME="fleet_verify_$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"

export E2E_LIVE=1 E2E_FRESH_SERVER=1 E2E_DROP_DB=1 E2E_PG_THROWAWAY=1
export E2E_DB_NAME="$DB_NAME" E2E_RUN_DIR="$RUN_DIR/run" E2E_ENV_FILE="$RUN_DIR/e2e-live.env"
export E2E_WORKSPACE_BASE="$RUN_DIR/ws" E2E_PID_FILE="$RUN_DIR/server.pids"
export WEB_PORT="${PORTS[0]}" CHAT_PORT="${PORTS[1]}" ORCH_PORT="${PORTS[2]}"
export FAKE_LLM_ADDR="127.0.0.1:${PORTS[3]}" E2E_PG_PORT="${PORTS[4]}"
export E2E_OUTSIDE_PORT="${PORTS[5]}"
if [[ -n "$ADMIN_DSN" ]]; then
  export E2E_DATABASE_DSN="$ADMIN_DSN"
  say "database: $DB_NAME on the test server (dropped on exit)"
else
  say "database: $DB_NAME on a throwaway cluster in $RUN_DIR (port $E2E_PG_PORT)"
fi

# Real headless Chrome when installed where Playwright's "chrome" channel
# looks for it (not on PATH: the channel ignores PATH), else Playwright's
# bundled Chromium. An E2E_BROWSER_CHANNEL the caller set, even to "", wins.
if [[ -x /opt/google/chrome/chrome || -x "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ]]; then
  export E2E_BROWSER_CHANNEL="${E2E_BROWSER_CHANNEL-chrome}"
fi

# ── 4. teardown backstop + summary ──
finish() {
  local ec=$?
  trap - EXIT INT TERM
  # The boot script's trap normally did all of this; repeat it in case that
  # script died before its trap could run. Each step is idempotent.
  local role pid pgid cmd ws i
  if [[ -f "$RUN_DIR/server.pids" ]]; then
    # The boot script first, as a process group (Playwright starts it in one
    # of its own): SIGTERM reaches whatever it is running (a go build, the
    # sandbox probe) as well as the script, whose EXIT trap then stops the
    # servers. Up to 45s, then SIGKILL for the group.
    while read -r role pid; do
      [[ "$role" == boot && -r "/proc/$pid/cmdline" ]] || continue
      cmd="$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null || true)"
      [[ "$cmd" == *e2e-boot-server.sh* ]] || continue
      # Field 5 of /proc/<pid>/stat, read after the ")" that ends the command
      # name; no ps, and an empty answer (the script just exited) is no error.
      pgid="$(sed -E 's/^.*\) [A-Za-z] [0-9]+ ([0-9]+) .*$/\1/' "/proc/$pid/stat" 2>/dev/null || true)"
      [[ "$pgid" =~ ^[0-9]+$ ]] || continue
      [[ -n "$pgid" ]] || continue
      kill -TERM -- "-$pgid" 2>/dev/null || true
      for (( i = 0; i < 225; i++ )); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.2
      done
      kill -KILL -- "-$pgid" 2>/dev/null || true
    done <"$RUN_DIR/server.pids"
  fi
  if [[ -f "$RUN_DIR/server.pids" ]]; then
    # Then any server it left: only a process still running one of this
    # checkout's harness binaries, since a pid may have been reused.
    while read -r role pid; do
      [[ "$role" == server && -r "/proc/$pid/cmdline" ]] || continue
      cmd="$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null || true)"
      if [[ "$cmd" == "$REPO_ROOT/.e2e-bin/"* || "$cmd" == *"$REPO_ROOT/web/e2e/live/support/outside.mjs"* ]]; then
        kill -KILL "$pid" 2>/dev/null || true
      fi
    done <"$RUN_DIR/server.pids"
  fi
  # Teardown that did not finish is a failure, never a quiet PASS: whatever
  # is left behind is named and the run exits non-zero.
  local -a leftover=()
  for ws in "$RUN_DIR"/ws/run.*; do
    [[ -d "$ws" ]] || continue
    e2e_cleanup_sandboxes "$ws" || leftover+=("sandbox cleanup for $ws (refused the workspace path)")
  done
  # The helper removes containers one by one and does not report a failed
  # removal, so check afterwards: no sandbox container may still mount a path
  # under this run's workspaces.
  local ctr src listing
  if ! listing="$(podman ps -aq --filter 'label=fleet.instance' 2>&1)"; then
    leftover+=("sandbox containers unknown (podman ps failed: ${listing##*$'\n'})")
  else
    while IFS= read -r ctr; do
      [[ -n "$ctr" ]] || continue
      while IFS= read -r src; do
        if [[ "$src" == "$RUN_DIR/ws/"* ]]; then
          leftover+=("sandbox container $ctr (mounts $src)")
          break
        fi
      done < <(podman inspect --format '{{range .Mounts}}{{println .Source}}{{end}}' "$ctr" 2>/dev/null)
    done <<<"$listing"
  fi
  if [[ -n "$ADMIN_DSN" ]]; then
    # IF EXISTS already covers a database the run never created; any other
    # error (no connection, a session that will not end) means it is still there.
    if ! psql "$ADMIN_DSN" -v ON_ERROR_STOP=1 -qc "DROP DATABASE IF EXISTS $DB_NAME WITH (FORCE)" >"$RUN_DIR/drop-db.log" 2>&1; then
      leftover+=("database $DB_NAME (could not drop it: $RUN_DIR/drop-db.log)")
    fi
  elif [[ -d "$RUN_DIR/run/pg/data" ]]; then
    # stop fails on a cluster the boot script already stopped, so judge by
    # status afterwards: 0 means a postmaster is still running.
    pg_ctl -D "$RUN_DIR/run/pg/data" stop -m immediate >"$RUN_DIR/pg-stop.log" 2>&1 || true
    if pg_ctl -D "$RUN_DIR/run/pg/data" status >/dev/null 2>&1; then
      leftover+=("throwaway Postgres in $RUN_DIR/run/pg/data (still running: $RUN_DIR/pg-stop.log)")
    fi
  fi
  if [[ "$ec" == 0 && ${#leftover[@]} -eq 0 ]]; then
    # Sandbox files may belong to a subordinate uid; podman unshare removes
    # those. Judge by whether the directory is gone, not by either exit code.
    rm -rf "$RUN_DIR" 2>/dev/null || podman unshare rm -rf "$RUN_DIR" 2>/dev/null || :
    [[ -e "$RUN_DIR" ]] && leftover+=("run directory $RUN_DIR (could not remove it)")
  fi
  if [[ "$ec" == 0 && ${#leftover[@]} -gt 0 ]]; then
    ec=1
  fi
  local took=$(( $(date +%s) - START_TS ))
  local item
  for item in "${leftover[@]}"; do
    printf 'verify-live: teardown left %s\n' "$item"
  done
  if [[ "$ec" == 0 ]]; then
    printf '\nverify-live: PASS · %s · %ss\n' "${SPECS[*]}" "$took"
  else
    printf '\nverify-live: FAIL (exit %s) · %s · %ss\n' "$ec" "${SPECS[*]}" "$took"
    if [[ -d "$RUN_DIR" ]]; then
      printf 'verify-live: server, build and sandbox logs: %s/run/logs\n' "$RUN_DIR"
      printf 'verify-live: Playwright traces: %s/test-results\n' "$RUN_DIR"
    fi
  fi
  exit "$ec"
}
trap finish EXIT
# Playwright runs in the background, in a process group of its own, and is
# waited on. In its own group the terminal's Ctrl-C does not reach it
# directly; this script's trap passes exactly one signal on (a second SIGINT
# makes Playwright exit at once, skipping its web server's graceful shutdown),
# and runs at once because bash defers a trap only for a foreground child.
# Playwright then stops the web server, whose trap tears the stack down.
PW_PID=""
SIGNALLED=0
on_signal() {
  local sig="$1" code="$2"
  if [[ -n "$PW_PID" && "$SIGNALLED" == 0 ]]; then
    SIGNALLED=1
    kill "-$sig" -- "-$PW_PID" 2>/dev/null || true
    wait "$PW_PID" 2>/dev/null || true
  fi
  exit "$code"
}
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM

# ── 5. run ──
cd "$WEB_DIR"
[[ -d node_modules ]] || { say "npm ci (web/)"; npm ci >"$RUN_DIR/npm-ci.log" 2>&1; }
say "booting fleet from this tree on 127.0.0.1:$WEB_PORT (fake model, real sandbox), then: ${SPECS[*]}"
set -m # the next background job gets its own process group
node_modules/.bin/playwright test --project=live --reporter=list --output "$RUN_DIR/test-results" "${SPECS[@]}" &
PW_PID=$!
set +m
wait "$PW_PID"
