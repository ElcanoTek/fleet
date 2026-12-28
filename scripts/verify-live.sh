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
# Isolation, so it can run next to a developer's own fleet and next to other
# runs of itself:
#   - free ports for every listener, chosen per run, all on 127.0.0.1;
#   - a database of its own (fleet_verify_<random>), dropped on exit, on
#     E2E_DATABASE_DSN, else FLEET_TEST_DATABASE_URL (the repo's test server),
#     else a throwaway Postgres cluster in the run directory (needs initdb);
#     never a server it merely finds on 127.0.0.1:5432;
#   - a scrubbed environment: only an allowlist of variables reaches the
#     server, so no cloud credential or real model key does, and the model
#     base URL points at the local fake;
#   - logs, the env file and the sandbox workspaces in a fresh temporary
#     directory, deleted after a pass and kept (path printed) after a failure.
#
# Teardown runs on every exit path: the boot script's EXIT trap (Playwright
# stops it with SIGTERM) stops the server, the fake, this run's sandbox
# containers and the throwaway cluster, and drops the database; this script's
# own trap repeats the container and database cleanup in case the boot script
# was killed before its trap could run.
#
# Usage:
#   make verify-live
#   make verify-live FLOW=web/e2e/live/turn-lifecycle.spec.ts
#   make verify-live FLOW="conversation-mgmt edit-regenerate"   # names in web/e2e/live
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
# is kept; every E2E_* knob and the test database URLs pass through.
if [[ "${VERIFY_LIVE_SCRUBBED:-0}" != "1" ]]; then
  keep=(PATH HOME USER LOGNAME SHELL LANG LC_ALL TERM TMPDIR TZ XDG_RUNTIME_DIR
    XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME DBUS_SESSION_BUS_ADDRESS
    CONTAINER_HOST CONTAINERS_CONF CONTAINERS_STORAGE_CONF
    GOPATH GOROOT GOCACHE GOMODCACHE GOFLAGS GOPROXY GONOSUMDB GOPRIVATE GOTOOLCHAIN
    NPM_CONFIG_CACHE PLAYWRIGHT_BROWSERS_PATH CI FLOW FLEET_SANDBOX_IMAGE
    FLEET_TEST_DATABASE_URL MISE_DATA_DIR MISE_CONFIG_DIR MISE_SHELL)
  args=()
  for name in "${keep[@]}"; do
    [[ -n "${!name+x}" ]] && args+=("$name=${!name}")
  done
  while IFS='=' read -r name _; do
    [[ "$name" == E2E_* ]] && args+=("$name=${!name}")
  done < <(env)
  exec env -i "${args[@]}" VERIFY_LIVE_SCRUBBED=1 \
    AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
    bash "$0" "$@"
fi

# shellcheck source=scripts/e2e-sandbox-cleanup.sh
source "$REPO_ROOT/scripts/e2e-sandbox-cleanup.sh"

START_TS=$(date +%s)
say() { printf '[verify-live] %s\n' "$*" >&2; }

for tool in go node npm podman psql; do
  command -v "$tool" >/dev/null 2>&1 || { say "FAIL: $tool is required and not on PATH"; exit 1; }
done

# ── 2. pick the flows ──
WEB_DIR="$REPO_ROOT/web"
SPECS=(e2e/live/auth.spec.ts e2e/live/chat-approval.spec.ts)
FLOW="${FLOW:-}"
if [[ "$FLOW" == "all" ]]; then
  SPECS=(e2e/live)
elif [[ -n "$FLOW" ]]; then
  for f in ${FLOW//,/ }; do
    # Accept a path from the repo root, from web/, or a bare name in e2e/live.
    cand=""
    for c in "$f" "${f#web/}" "e2e/live/$f" "e2e/live/$f.spec.ts"; do
      if [[ -f "$WEB_DIR/$c" ]]; then cand="$c"; break; fi
    done
    [[ -n "$cand" ]] || { say "FAIL: FLOW names $f, which is not a spec under web/ (try web/e2e/live/<name>.spec.ts)"; exit 1; }
    [[ "$cand" == e2e/live/* ]] || { say "FAIL: FLOW spec $cand must live in web/e2e/live (the live project)"; exit 1; }
    SPECS+=("$cand")
  done
fi

# ── 3. per-run state: directory, ports, database ──
RUN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/fleet-verify-live.XXXXXXXX")"
# The sandbox container user must be able to traverse to its workspace.
chmod 0755 "$RUN_DIR"
mkdir -p "$RUN_DIR/ws" && chmod 0755 "$RUN_DIR/ws"

free_ports() { # n → n distinct free 127.0.0.1 ports, one per line
  node -e '
    const net = require("net");
    const n = Number(process.argv[1]); const servers = [];
    (async () => {
      for (let i = 0; i < n; i++) {
        const s = net.createServer(); servers.push(s);
        await new Promise((ok, bad) => s.once("error", bad).listen(0, "127.0.0.1", ok));
        console.log(s.address().port);
      }
      servers.forEach((s) => s.close());
    })().catch((e) => { console.error(e); process.exit(1); });
  ' "$1"
}
mapfile -t PORTS < <(free_ports 5)
[[ "${#PORTS[@]}" == 5 ]] || { say "FAIL: could not reserve free ports"; exit 1; }

DB_NAME="fleet_verify_$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
ADMIN_DSN="${E2E_DATABASE_DSN:-${FLEET_TEST_DATABASE_URL:-}}"

export E2E_LIVE=1 E2E_FRESH_SERVER=1 E2E_DROP_DB=1 E2E_PG_THROWAWAY=1
export E2E_DB_NAME="$DB_NAME" E2E_RUN_DIR="$RUN_DIR/run" E2E_ENV_FILE="$RUN_DIR/e2e-live.env"
export E2E_WORKSPACE_BASE="$RUN_DIR/ws"
export WEB_PORT="${PORTS[0]}" CHAT_PORT="${PORTS[1]}" ORCH_PORT="${PORTS[2]}"
export FAKE_LLM_ADDR="127.0.0.1:${PORTS[3]}" E2E_PG_PORT="${PORTS[4]}"
if [[ -n "$ADMIN_DSN" ]]; then
  export E2E_DATABASE_DSN="$ADMIN_DSN"
  say "database: $DB_NAME on the test server (dropped on exit)"
else
  command -v initdb >/dev/null 2>&1 || {
    say "FAIL: no test database: set FLEET_TEST_DATABASE_URL (or E2E_DATABASE_DSN) to a server whose role may CREATE DATABASE, or install initdb for a throwaway cluster"
    exit 1
  }
  say "database: $DB_NAME on a throwaway cluster in $RUN_DIR (port $E2E_PG_PORT)"
fi

# Real headless Chrome when installed, else Playwright's bundled Chromium.
if command -v google-chrome >/dev/null 2>&1 || command -v google-chrome-stable >/dev/null 2>&1; then
  export E2E_BROWSER_CHANNEL="${E2E_BROWSER_CHANNEL:-chrome}"
fi

# ── 4. teardown backstop + summary ──
finish() {
  local ec=$?
  trap - EXIT INT TERM
  # The boot script's trap normally did all of this; repeat it in case that
  # script died before its trap could run. Each step is idempotent.
  local ws
  for ws in "$RUN_DIR"/ws/run.*; do
    [[ -d "$ws" ]] && e2e_cleanup_sandboxes "$ws" || true
  done
  if [[ -n "$ADMIN_DSN" ]]; then
    psql "$ADMIN_DSN" -c "DROP DATABASE IF EXISTS $DB_NAME WITH (FORCE)" >/dev/null 2>&1 || true
  elif [[ -d "$RUN_DIR/run/pg/data" ]]; then
    pg_ctl -D "$RUN_DIR/run/pg/data" stop -m immediate >/dev/null 2>&1 || true
  fi
  local took=$(( $(date +%s) - START_TS ))
  if [[ "$ec" == 0 ]]; then
    # Sandbox files may belong to a subordinate uid; podman unshare can remove them.
    rm -rf "$RUN_DIR" 2>/dev/null || podman unshare rm -rf "$RUN_DIR" 2>/dev/null || true
    printf '\nverify-live: PASS · %s · %ss\n' "${SPECS[*]}" "$took"
  else
    printf '\nverify-live: FAIL (exit %s) · %s · %ss\n' "$ec" "${SPECS[*]}" "$took"
    printf 'verify-live: server, build and sandbox logs: %s/run/logs\n' "$RUN_DIR"
    printf 'verify-live: Playwright traces: %s/test-results\n' "$WEB_DIR"
  fi
  exit "$ec"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# ── 5. run ──
cd "$WEB_DIR"
[[ -d node_modules ]] || { say "npm ci (web/)"; npm ci >"$RUN_DIR/npm-ci.log" 2>&1; }
say "booting fleet from this tree on 127.0.0.1:$WEB_PORT (fake model, real sandbox), then: ${SPECS[*]}"
npx --no-install playwright test --project=live --reporter=list "${SPECS[@]}"
