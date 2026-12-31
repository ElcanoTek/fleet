#!/usr/bin/env bash
# scripts/update.sh — in-place update for an existing fleet install.
#
# SIGNED RELEASE ARTIFACTS (docs/RELEASE-ARTIFACTS.md, ADR-0100). No Go, no
# Node, no web build and no fleet source checkout on the box (ADR-0132). In
# order:
#
#   1. download this box's binary of the release being installed — the newest
#      PUBLISHED one, or --tag — and verify it BEFORE anything uses it
#      (`fleet release fetch`: signature by fleet's release workflow, checksums,
#      release tag, architecture, no host executor, no downgrade). Then extract
#      the operator files it carries (`fleet extract-deploy`: these scripts, the
#      systemd units, the generic bundle) to a private staging dir and continue
#      from THAT release's update.sh, so scripts, units and binary always match;
#   2. pull the client-config bundle checkout. The new commit is checked first,
#      in a private copy, by the release being installed: a commit that release
#      does not start with is not taken (the update goes on with the bundle the
#      box runs, and exits 3). When the bundle the box runs would not start
#      either, the update stops with nothing installed (ADR-0140);
#   3. sandbox image: a bundle that ships no Containerfile, or the generic one,
#      gets the release's signed image (`fleet release sandbox`, then a podman
#      pull BY DIGEST and a retag to the bundle's sandbox.tag); a bundle with its
#      own Containerfile is built on the box, layered FROM that verified image
#      when it declares `ARG FLEET_SANDBOX_BASE`; a bundle naming sandbox.image
#      uses that image and nothing is pulled or built here;
#   4. prepare the host: login banner, unit and Caddyfile drift, timers;
#   5. swap the binary in atomically (`fleet release install`: the previous one is
#      kept as fleet.prev), restart — the service runs its own migrations on
#      start; this script runs none — wait for /readyz, and roll back to
#      fleet.prev automatically when the new binary does not become ready
#      (the install first undoes any migration the new binary applied, with
#      its down migrations, since fleet.prev refuses a newer schema, and puts the
#      client bundle back to the commit it was on). Once it is
#      live, its operator files replace /usr/local/lib/fleet in one rename; a
#      release that was rolled back leaves that directory alone.
#
# The sandbox step runs BEFORE the install on purpose: its fail-closed abort
# (missing image, failed build) must leave the box coherent — old binary, old
# service — rather than half-updated.
#
# There is no on-box build of fleet: the --from-source path ADR-0100 kept for
# the migration was removed once every box ran signed releases (ADR-0101). A box
# that cannot reach a published release stops with a message; it never falls
# back to building. (A bundle's own sandbox Containerfile is still built on the
# box — step 3 above; that is the bundle's image, not fleet.)
#
# Invoked by `fleet update`, but also runnable directly on the host.
#
# The hand-over in step 1 is why a fix to this script reaches a box in the same
# update that ships it: the copy that started the run only fetches and verifies,
# and everything after that is the new release's own copy, run with
# FLEET_UPDATE_STAGED=1 and every setting restated in its environment.
#
# Flags / env (flags win over env):
#   --client-config <dir>  client bundle checkout  (env FLEET_CLIENT_CONFIG_DIR,
#                          else the dir bootstrap persisted under the state dir,
#                          default the release's own generic bundle, which has no
#                          separate checkout to pull, so its pull is skipped)
#   --service <name>       systemd unit to restart (env FLEET_SERVICE_NAME, default fleet)
#   --pin <sha-or-tag>     advance the client bundle ONLY to this ref instead of
#                          tracking its branch (env FLEET_CLIENT_CONFIG_PIN; else
#                          the pin bootstrap persisted under the state dir). Set
#                          FLEET_CLIENT_CONFIG_VERIFY=1 to verify-tag/-commit the
#                          ref (fail-closed) when a signing key is configured.
#   --tag <vYYYY.MM.DD.N>  install this release instead of the newest published
#                          one (env FLEET_UPDATE_TAG). Older than the running
#                          release needs --allow-downgrade.
#   --allow-downgrade      permit --tag to name an older release — a deliberate
#                          roll back (env FLEET_UPDATE_ALLOW_DOWNGRADE=1). For
#                          "undo the last update", `fleet release rollback` is
#                          faster: it swaps fleet.prev back without a download.
#   --artifact             the only mode; accepted so existing scripts keep working.
#                          (--from-source and FLEET_UPDATE_FROM_SOURCE=1 were
#                          removed, ADR-0101: they now stop with a message.)
#   --no-pull              do not pull the client bundle, and reinstall the
#                          release that is installed now (or --tag's)
#   --sandbox-max-age <d>  rebuild the sandbox image when the installed one is
#                          <d> or more days old, even if nothing else changed
#                          (env FLEET_SANDBOX_MAX_AGE_DAYS, default 7; 0 disables).
#                          An age-triggered rebuild runs with --no-cache so the
#                          base image AND the package layers actually refresh.
#   --adopt-units          adopt a shipped deploy/*.service that differs
#                          functionally from the installed unit, WITHOUT the
#                          interactive prompt (env FLEET_UPDATE_ADOPT_UNITS=1).
#                          Also rewrites a fleet-managed /etc/caddy/Caddyfile
#                          whose layout drifted from scripts/lib/caddyfile.sh
#                          (e.g. one that predates the /v1 API routes) and
#                          reloads caddy — same consent rule, same prompt.
#                          Likewise sets FLEET_TRUSTED_PROXIES=127.0.0.1,::1
#                          in the env file behind a fleet-managed Caddyfile
#                          when the key is absent and both backends are on
#                          loopback (never replaces a value).
#                          (--src and --branch were removed with the source
#                          checkout, ADR-0132: they now stop with a message.)
#   --yes / -y             skip the confirm prompt (env FLEET_UPDATE_YES=1)
#   --no-timers            don't offer to install a missing fleet-backup /
#                          fleet-maintenance timer pair, and don't hint about
#                          it (env FLEET_UPDATE_OFFER_TIMERS=0) — for boxes
#                          that deliberately run without them
#   --wait                 wait up to --wait-timeout seconds for running
#                          scheduled tasks, chat turns, or approval executions
#                          to finish before starting the update (env
#                          FLEET_UPDATE_WAIT=1). Even without --wait, if a task
#                          or turn starts while the release is being fetched, update.sh
#                          waits up to --wait-timeout before installing the new
#                          binary and restarting the service. (Pre-restart
#                          admission quiescing via the drain sentinel requires
#                          the running daemon to be on a release that includes
#                          this gate; on the one-time upgrade from an older
#                          daemon, Postgres active-work checks still guard
#                          build/install/restart while full admission quiescing
#                          takes effect once the updated daemon is running.)
#   --wait-timeout <sec>   maximum seconds to wait for in-flight work to finish
#                          (env FLEET_UPDATE_WAIT_SECONDS, default 5400)
#   --force                skip the active-work blocker and update/restart
#                          immediately even when a task or turn is running
#                          (env FLEET_UPDATE_FORCE=1)
#   --dry-run              print the plan; download/build/restart nothing.
#                          Always exits 0 — it reports whether the plan is
#                          BLOCKED (e.g. work in flight) in the plan itself, the
#                          same contract bootstrap/doctor follow. Use
#                          `fleet update --check` (a Go verb — this script has
#                          no --check) when you want an answer as an exit code.
#   -h | --help            this help
#
# GITHUB_TOKEN (else GH_TOKEN), when set, is sent to api.github.com for the
# newest-release lookup. Fleet's releases are public: no token is needed.
#
# Exit status: 0 = updated (a bundle held back on purpose — --no-pull, --pin, a
# chosen branch — is a warning, not a failure); 3 = fleet was installed but the
# client-config bundle pull failed (or the pin could not be checked out), left it behind its upstream, or brought a
# commit this release does not start with, which was not taken (the warning
# above the exit says why); any other non-zero = the update stopped, including
# a new release that did not become ready and was rolled back (message above).
#
# Re-run safe (idempotent): re-installing the release that is already live is a
# verified no-op swap and restart; the published sandbox image is pulled only
# when its digest changed or the service user's store lacks it; an on-box
# sandbox build is gated on the build-context hash (the Containerfile and the
# files beside it) + resolved image tag + base digest (and the tag's presence
# in the store) — except the max-age freshness
# backstop above, which deliberately re-fires once an on-box image ages past
# the threshold.

set -euo pipefail

# ── locate this script + the tree it runs from ──
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Signed-release download + verification for a box whose installed fleet
# predates `fleet release` (ADR-0100).
# shellcheck source=lib/release.sh
. "$SCRIPT_DIR/lib/release.sh"
# shellcheck source=lib/sandbox-bundle.sh
. "$SCRIPT_DIR/lib/sandbox-bundle.sh"
# shellcheck source=lib/retired-bundle.sh
. "$SCRIPT_DIR/lib/retired-bundle.sh"
# shellcheck source=lib/bundle-check.sh
. "$SCRIPT_DIR/lib/bundle-check.sh"
# The fleet-managed Caddyfile (marker, renderer, drift helpers) — the same
# implementation bootstrap.sh writes from and doctor.sh repairs against.
# shellcheck source=lib/caddyfile.sh
. "$SCRIPT_DIR/lib/caddyfile.sh"
# The tree this script runs from. In the staged run that is the extracted tree
# of the release being installed; units, banner and generic bundle come from it.
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source=lib/bundle.sh
. "$SCRIPT_DIR/lib/bundle.sh"
# Where the operator files and the update state live (ADR-0132).
# shellcheck source=lib/deploy.sh
. "$SCRIPT_DIR/lib/deploy.sh"
# Idempotent safe.directory trust for the root-run git calls below.
# shellcheck source=lib/git.sh
. "$SCRIPT_DIR/lib/git.sh"
# Counted words that agree with their count ("1 commit", "2 commits").
# shellcheck source=lib/plural.sh
. "$SCRIPT_DIR/lib/plural.sh"

# Retiring the Next.js web tier on an upgraded box (ADR-0091).
# shellcheck source=lib/web-tier.sh
. "$SCRIPT_DIR/lib/web-tier.sh"
# Active-work inspection + drain helpers (sched tasks, chat turns, approvals).
# shellcheck source=lib/idle.sh
. "$SCRIPT_DIR/lib/idle.sh"

# FLEET_UPDATE_STAGED is an INTERNAL marker, set only by step 1's hand-over:
# "the release is downloaded and verified, and you are its own update.sh".
STAGED="${FLEET_UPDATE_STAGED:-0}"
# The tree the run was STARTED from. The staged run needs it to recognise a
# generic bundle an older release loaded, or staged, from a source checkout.
STARTED_FROM="${FLEET_UPDATE_STARTED_FROM:-$REPO_ROOT}"
# Client bundle dir: env/flag wins; else the dir bootstrap persisted under the
# state dir (resolved after arg parsing, alongside the pin); else the
# generic bundle. Without the state-file fallback, an interactive `fleet
# update` on a box whose FLEET_CLIENT_CONFIG_DIR lives only in the 0600
# systemd env file (which this script deliberately does NOT source) would
# silently update against the generic bundle instead of the client checkout.
CLIENT_DIR="${FLEET_CLIENT_CONFIG_DIR:-}"
# Was the bundle dir named EXPLICITLY (this shell's env, or --client-config), or
# resolved from a fallback? It decides who wins when the service's own env file
# names a different bundle: an explicit operator choice is honoured (with a
# warning), a fallback is corrected to whatever the running service actually
# reads. Without that reconcile, `fleet update` happily pulls one checkout while
# fleet loads another and the operator is told the update succeeded.
# The hand-over to the staged copy ALWAYS exports FLEET_CLIENT_CONFIG_DIR (it
# has to — it passes no argv), so the env var alone would read as "explicit" on
# the staged run even when the first run merely fell back to that dir. The
# hand-over therefore carries the original answer in FLEET_CLIENT_CONFIG_EXPLICIT
# and it wins over the inference below.
CLIENT_DIR_EXPLICIT=0
[[ -n "$CLIENT_DIR" ]] && CLIENT_DIR_EXPLICIT=1
[[ -n "${FLEET_CLIENT_CONFIG_EXPLICIT:-}" ]] && CLIENT_DIR_EXPLICIT="$FLEET_CLIENT_CONFIG_EXPLICIT"
SERVICE_NAME="${FLEET_SERVICE_NAME:-fleet}"
# Where the running unit's binaries live. Resolved (in order): --install-dir /
# $FLEET_INSTALL_DIR, else the dir of the unit's ExecStart, else /opt/fleet.
# The verified release binary is swapped in here so the restart actually
# runs the new code (a download alone leaves the live ExecStart untouched).
INSTALL_DIR="${FLEET_INSTALL_DIR:-}"
NO_PULL="${FLEET_UPDATE_NO_PULL:-0}"
ASSUME_YES="${FLEET_UPDATE_YES:-0}"
# Fleet has no source checkout to select a branch in or point at (ADR-0132).
# The flags are refused by name; FLEET_UPDATE_BRANCH is ignored, because an
# update.sh from before the removal forwards it into this copy.
NO_CHECKOUT="boxes no longer keep a fleet source checkout, so there is nothing for it to act on (ADR-0132). Every update installs a signed release — run plain \`sudo fleet update\`, or name one with --tag vYYYY.MM.DD.N."
# Client-config bundle pin: an explicit env/flag pin wins; otherwise the pin
# bootstrap persisted under the state dir is used (update.sh does NOT source the
# 0600 env file, so the state file is the durable bootstrap→update channel).
# When set, the bundle checkout advances ONLY to this ref instead of tracking
# the remote default branch. FLEET_CLIENT_CONFIG_VERIFY=1 additionally
# verify-tag/verify-commit the ref (fail-closed) when a signing key is set up.
CLIENT_CONFIG_PIN="${FLEET_CLIENT_CONFIG_PIN:-}"
CLIENT_CONFIG_VERIFY="${FLEET_CLIENT_CONFIG_VERIFY:-}"
# Adopt a shipped deploy/*.service that drifted from the installed unit WITHOUT
# prompting. Interactive runs ask instead (see the drift check below); this env/
# flag is the unattended opt-in for automation. `--yes` alone never adopts units
# (it only skips the commit-range confirm) so an unattended update can't silently
# clobber an operator's hand-edited unit.
ADOPT_UNITS="${FLEET_UPDATE_ADOPT_UNITS:-0}"
# Offer to install a MISSING fleet-backup / fleet-maintenance timer pair after
# the drift check (interactive y/N; see below). --no-timers / the env var
# silences the offer AND the non-interactive hint for boxes that deliberately
# run without them (volume-layer backups, an external prune) so a declined
# timer doesn't nag on every update.
OFFER_TIMERS="${FLEET_UPDATE_OFFER_TIMERS:-1}"

# Which release to install (empty = the newest published one), and whether an
# older one is allowed.
RELEASE_TAG="${FLEET_UPDATE_TAG:-}"
ALLOW_DOWNGRADE="${FLEET_UPDATE_ALLOW_DOWNGRADE:-0}"
# The on-box build is gone (ADR-0101). Refuse a request for it by name rather
# than quietly installing a release instead: whoever asked expected a build.
# FLEET_UPDATE_FROM_SOURCE=0 is accepted and ignored — an update.sh from before
# the removal forwards it on its re-exec into this copy.
FROM_SOURCE_RETIRED="update.sh no longer builds fleet on the box: --from-source / FLEET_UPDATE_FROM_SOURCE=1 were removed (ADR-0101). Every box installs a signed release — run plain \`sudo fleet update\` (or --tag vYYYY.MM.DD.N). To run unreleased code, build it on a development machine with \`make build\`."
case "${FLEET_UPDATE_FROM_SOURCE:-0}" in
  0|"") ;;
  *) echo "error: ${FROM_SOURCE_RETIRED}" >&2; exit 1 ;;
esac
# Sandbox image freshness backstop (on-box builds only — the published image is
# rebuilt by every release): rebuild the on-box sandbox image when the
# one in the service user's store is this many days old or older, even when the
# Containerfile and tag are unchanged. Without it a box whose bundle goes quiet
# serves the same image for months — stale base layers, unpatched package CVEs
# (the Grype CI gate scans a FRESH build; only a rebuild brings a deployed box
# up to what CI vouched for). 0 disables the backstop. Age-triggered rebuilds
# pass --no-cache through to build-sandbox-image.sh so every layer re-runs —
# a cached rebuild against an unmoved base would produce the same image with
# the same old creation date and the gate would spin forever doing nothing.
SANDBOX_MAX_AGE_DAYS="${FLEET_SANDBOX_MAX_AGE_DAYS:-7}"
WAIT_FOR_IDLE="${FLEET_UPDATE_WAIT:-}"
WAIT_SECONDS="${FLEET_UPDATE_WAIT_SECONDS:-}"
FORCE_UPDATE="${FLEET_UPDATE_FORCE:-}"
DRY_RUN=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --src|--src=*|--branch|--branch=*) echo "error: ${1%%=*} was removed: ${NO_CHECKOUT}" >&2; exit 1 ;;
    --client-config)  shift; [[ $# -gt 0 ]] || { echo "error: --client-config needs a dir" >&2; exit 1; }; CLIENT_DIR="$1"; CLIENT_DIR_EXPLICIT=1 ;;
    --client-config=*) CLIENT_DIR="${1#*=}"; CLIENT_DIR_EXPLICIT=1 ;;
    --service)        shift; [[ $# -gt 0 ]] || { echo "error: --service needs a name" >&2; exit 1; }; SERVICE_NAME="$1" ;;
    --service=*)      SERVICE_NAME="${1#*=}" ;;
    --install-dir)    shift; [[ $# -gt 0 ]] || { echo "error: --install-dir needs a dir" >&2; exit 1; }; INSTALL_DIR="$1" ;;
    --install-dir=*)  INSTALL_DIR="${1#*=}" ;;
    --pin)            shift; [[ $# -gt 0 ]] || { echo "error: --pin needs a sha-or-tag" >&2; exit 1; }; CLIENT_CONFIG_PIN="$1" ;;
    --pin=*)          CLIENT_CONFIG_PIN="${1#*=}" ;;
    --sandbox-max-age)   shift; [[ $# -gt 0 ]] || { echo "error: --sandbox-max-age needs a day count" >&2; exit 1; }; SANDBOX_MAX_AGE_DAYS="$1" ;;
    --sandbox-max-age=*) SANDBOX_MAX_AGE_DAYS="${1#*=}" ;;
    --wait)           WAIT_FOR_IDLE=1 ;;
    --wait-timeout)   shift; [[ $# -gt 0 ]] || { echo "error: --wait-timeout needs a second count" >&2; exit 1; }; WAIT_SECONDS="$1" ;;
    --wait-timeout=*) WAIT_SECONDS="${1#*=}" ;;
    --force)          FORCE_UPDATE=1 ;;
    --no-pull)        NO_PULL=1 ;;
    --yes|-y)         ASSUME_YES=1 ;;
    --dry-run)        DRY_RUN=1 ;;
    --adopt-units)    ADOPT_UNITS=1 ;;
    --no-timers)      OFFER_TIMERS=0 ;;
    --tag)            shift; [[ $# -gt 0 ]] || { echo "error: --tag needs a release tag" >&2; exit 1; }; RELEASE_TAG="$1" ;;
    --tag=*)          RELEASE_TAG="${1#*=}" ;;
    --allow-downgrade) ALLOW_DOWNGRADE=1 ;;
    --artifact)       ;;
    --from-source)    echo "error: ${FROM_SOURCE_RETIRED}" >&2; exit 1 ;;
    -h|--help)        awk 'NR>1 && /^#/ { sub(/^# ?/, ""); print; next } NR>1 { exit }' "$0"; exit 0 ;;
    *) echo "error: unknown argument: $1" >&2; exit 1 ;;
  esac
  shift
done

if [[ -t 1 && "${TERM:-}" != "dumb" ]]; then
  c_reset=$'\033[0m'; c_dim=$'\033[2m'; c_red=$'\033[0;31m'
  c_green=$'\033[0;32m'; c_yellow=$'\033[0;33m'; c_cyan=$'\033[0;36m'; c_bold=$'\033[1m'
else
  c_reset=''; c_dim=''; c_red=''; c_green=''; c_yellow=''; c_cyan=''; c_bold=''
fi
say()  { printf '%s\n' "$*"; }
step() { printf '\n%s▸ %s%s\n' "$c_bold" "$*" "$c_reset"; }
ok()   { printf '%s✓ %s%s\n' "$c_green" "$*" "$c_reset"; }
warn() { printf '%s! %s%s\n' "$c_yellow" "$*" "$c_reset" >&2; }
info() { printf '%s» %s%s\n' "$c_dim" "$*" "$c_reset"; }
die()  { printf '%s✗ %s%s\n' "$c_red" "$*" "$c_reset" >&2; exit 1; }
run()  { if [[ "$DRY_RUN" == "1" ]]; then info "[dry-run] $*"; else "$@"; fi; }

DRY_RUN_BLOCKED=0
if [[ -n "$RELEASE_TAG" && ! "$RELEASE_TAG" =~ ^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[1-9][0-9]*$ ]]; then
  die "--tag must be a release tag like v2026.11.07.3, got: ${RELEASE_TAG}"
fi

# Fall back to the deployment env file for lifecycle wait knobs when neither
# command-line flags nor exported environment variables supplied them.
_update_env_file="${FLEET_ENV_FILE:-/etc/fleet/fleet.env}"
[[ -n "$WAIT_FOR_IDLE" ]] || WAIT_FOR_IDLE="$(fleet_env_or_file FLEET_UPDATE_WAIT "$_update_env_file")"
[[ -n "$WAIT_FOR_IDLE" ]] || WAIT_FOR_IDLE="0"
[[ -n "$WAIT_SECONDS" ]] || WAIT_SECONDS="$(fleet_env_or_file FLEET_UPDATE_WAIT_SECONDS "$_update_env_file")"
[[ -n "$WAIT_SECONDS" ]] || WAIT_SECONDS="5400"
[[ -n "$FORCE_UPDATE" ]] || FORCE_UPDATE="$(fleet_env_or_file FLEET_UPDATE_FORCE "$_update_env_file")"
[[ -n "$FORCE_UPDATE" ]] || FORCE_UPDATE="0"

# Validate up front: the value gates a multi-GB rebuild, so a typo must die
# here, not silently disable the backstop (or arithmetic-error mid-update).
[[ "$SANDBOX_MAX_AGE_DAYS" =~ ^[0-9]+$ ]] \
  || die "--sandbox-max-age / FLEET_SANDBOX_MAX_AGE_DAYS must be a non-negative integer day count (0 disables), got: ${SANDBOX_MAX_AGE_DAYS}"
SANDBOX_MAX_AGE_DAYS=$(( 10#$SANDBOX_MAX_AGE_DAYS ))
if [[ "$FORCE_UPDATE" != "1" ]]; then
  [[ "$WAIT_SECONDS" =~ ^[0-9]+$ ]] \
    || die "--wait-timeout / FLEET_UPDATE_WAIT_SECONDS must be a non-negative integer second count, got: ${WAIT_SECONDS}"
  WAIT_SECONDS=$(( 10#$WAIT_SECONDS ))
elif [[ "$WAIT_SECONDS" =~ ^[0-9]+$ ]]; then
  WAIT_SECONDS=$(( 10#$WAIT_SECONDS ))
else
  WAIT_SECONDS=5400
fi

# upsert_env_file FILE KEY VALUE — update one key without sourcing the secrets
# file or disturbing operator-managed entries. Encoded by lib/envfile.sh so
# systemd, fleet's own parser and env_get all read back the exact bytes; a value
# no encoding can carry is refused, never written mangled.
upsert_env_file() {
  fleet_upsert_env_file "$1" "$2" "$3" && return 0
  warn "could not write ${2} to ${1}: the value has a line break, or a ' together with a \" or \\, which no env-file quoting carries — set it by hand"
  return 1
}
# env_get KEY [FILE] — read one key from an env file without sourcing it (the
# file holds secrets; sourcing would execute arbitrary content on a tampered
# box). Last assignment wins, surrounding quotes stripped. Same helper as
# doctor.sh's env_get; keep the copies in sync (callers here always pass FILE
# explicitly — update.sh has no $ENV_FILE default).
env_get() {
  local key="$1" file="${2:-$ENV_FILE}"
  [[ -r "$file" ]] || return 0
  grep -E "^${key}=" "$file" 2>/dev/null | tail -n1 | cut -d= -f2- | sed -e 's/^["'\'']//' -e 's/["'\'']$//' || true
}
# Print a unit diff indented under the warning, capped so a pathological
# divergence can't flood the terminal (functional bodies are tiny in practice).
show_unit_diff() {
  printf '%s\n' "$1" | head -n 80 | sed 's/^/    /'
  [[ "$(printf '%s\n' "$1" | wc -l)" -gt 80 ]] && info "    … (diff truncated; run the review command below for the full diff)"
  say
}
# Emit the FUNCTIONAL body of a unit file — comments and blank lines stripped —
# so cosmetic header churn between releases is not mistaken for a real change.
unit_functional_body() { grep -vE '^[[:space:]]*(#|$)' "$1" 2>/dev/null || true; }

resolve_install_dir() {
  [[ -n "$INSTALL_DIR" ]] && return 0
  # `systemctl show -p ExecStart --value` prints an exec-command struct
  # ("{ path=/opt/fleet/fleet ; argv[]=... }"), NOT a bare path — extract the
  # path= field. `|| true`: a box without systemd as PID 1 falls through to
  # the /opt/fleet default instead of aborting under set -e + pipefail.
  local exec_start
  exec_start="$(systemctl show -p ExecStart --value "${SERVICE_NAME}.service" 2>/dev/null \
    | sed -n 's/.*path=\([^ ;]*\).*/\1/p' | head -n1 || true)"
  if [[ "$exec_start" == /* && -x "$(dirname "$exec_start")" ]]; then
    INSTALL_DIR="$(dirname "$exec_start")"
  else
    INSTALL_DIR="/opt/fleet"
  fi
}
resolve_install_dir

# ── where the state lives ──
# Until ADR-0132 it sat in the source checkout (.fleet-state). The first real
# run copies it out; a dry run only reads it where it still is.
STATE_DIR="$(fleet_state_dir "$REPO_ROOT")"
STATE_LEGACY=("$STARTED_FROM/.fleet-state" "$INSTALL_DIR/src/.fleet-state")
if [[ "$DRY_RUN" == "1" ]]; then
  STATE_DIR="$(fleet_state_read_dir "$STATE_DIR" "${STATE_LEGACY[@]}")"
else
  fleet_state_migrate "$STATE_DIR" "${STATE_LEGACY[@]}" \
    || die "cannot create the state directory ${STATE_DIR} (need root? run: sudo fleet update) — nothing was changed"
fi

# The generic bundle, as THIS tree has it, and the trees an installed service
# or a staged copy may name it from: the live operator tree, and the source
# checkout an older release ran from.
GENERIC_BUNDLE="$REPO_ROOT/config/default"
GENERIC_TREES=("$REPO_ROOT" "$FLEET_DEPLOY_ROOT" "$STARTED_FROM" "$INSTALL_DIR/src")
# Where REPO_ROOT's files will be once this update is live: what the staged
# bundle's marker and the hints below name, never the staging dir.
LIVE_TREE="$REPO_ROOT"
[[ "$STAGED" == "1" ]] && LIVE_TREE="$FLEET_DEPLOY_ROOT"

# Fall back to the bootstrap-persisted pin (state file) when none was passed
# explicitly.
if [[ -z "$CLIENT_CONFIG_PIN" && -f "$STATE_DIR/client-config.pin" ]]; then
  CLIENT_CONFIG_PIN="$(tr -d '[:space:]' < "$STATE_DIR/client-config.pin")"
fi
# Fall back to the bootstrap-persisted client bundle dir (state file) when none
# was passed via env or --client-config, then to the generic bundle.
if [[ -z "$CLIENT_DIR" && -f "$STATE_DIR/client-config.dir" ]]; then
  CLIENT_DIR="$(tr -d '[:space:]' < "$STATE_DIR/client-config.dir")"
fi
CLIENT_DIR="${CLIENT_DIR:-$GENERIC_BUNDLE}"

# One update at a time: two concurrent runs would race on the bundle checkout,
# the staging dirs and the sandbox image. The staged run inherits fd 9, and its
# `exec 9>` here closes that copy and takes the lock again on a fresh one. That
# retake works only while no other process still holds the lock: flock belongs
# to the open file, and every child inherits fd 9 (bash cannot mark it
# close-on-exec). git is the child that outlives us: fetch and pull start `git
# maintenance run --auto`, which detaches into the background
# (maintenance.autoDetach, on by default) still holding fd 9, so the next
# update found the lock taken and died with "another fleet update is running"
# (seen on a box due for repacking, 2026-12-18). So every git this script runs,
# including those in the sourced helpers, closes fd 9 first; maintenance still
# runs, just without the lock.
if [[ "$DRY_RUN" != "1" ]] && command -v flock >/dev/null 2>&1; then
  exec 9>"$STATE_DIR/update.lock"
  flock -n 9 || die "another fleet update is running on this box (${STATE_DIR}/update.lock) — wait for it to finish"
  git() { command git "$@" 9>&-; }
fi

if [[ "$STAGED" == "1" ]]; then
  step "fleet update (${RELEASE_TAG}'s own update.sh, client=${CLIENT_DIR}, service=${SERVICE_NAME})"
else
  step "fleet update (client=${CLIENT_DIR}, service=${SERVICE_NAME}, no-pull=${NO_PULL}, dry-run=${DRY_RUN})"
fi

# The service's env file (the unit's EnvironmentFile=). Never sourced — read
# key-by-key via env_get. Resolved before step 1 so both the pre-update idle
# check and step 2's bundle reconcile can read it.
backend_env_file="${FLEET_ENV_FILE:-/etc/fleet/fleet.env}"
# The client bundle as this run found it (`fleet release bundle save`, step 2),
# handed to the install in step 5. Until then a run that stops puts it back. The
# file is in the state directory: when this run is killed, the next one goes on
# with it instead of taking the half-updated bundle for the one from before.
BUNDLE_RECORD=""
BUNDLE_HANDED=0 # `release install` ended on its own: it dealt with the bundle
BUNDLE_MOVING=0
BUNDLE_TOUCHED=0 # step 2 fetched; what follows can have changed something
BUNDLE_FETCHED=0 # git wrote to the checkout as root, and it was not given back yet
CHECK_TMP=""
on_exit() {
  trap '' INT TERM HUP
  set +e # a line that cannot be printed (the terminal is gone) must not end this
  fleet_clear_drain "${backend_env_file:-/etc/fleet/fleet.env}"
  if [[ -n "$BUNDLE_RECORD" && -f "$BUNDLE_RECORD" && "$BUNDLE_HANDED" != "1" ]]; then
    [[ "$BUNDLE_MOVING" != "1" ]] || "$NEW_FLEET" release bundle moved --file "$BUNDLE_RECORD" || true
    [[ "$BUNDLE_TOUCHED" == "0" ]] || printf '%s\n' "» putting back what this update changed (the client bundle, its sandbox image and connector packages) — up to 5 minutes, please wait" >&2
    "$NEW_FLEET" release bundle restore --file "$BUNDLE_RECORD" --install-dir "$INSTALL_DIR" || true
  fi
  [[ "$BUNDLE_FETCHED" == "0" ]] || bundle_give_back >/dev/null
  [[ -z "$CHECK_TMP" ]] || rm -rf "$CHECK_TMP"
}
trap on_exit EXIT
trap 'fleet_clear_drain "${backend_env_file:-/etc/fleet/fleet.env}"; exit 130' INT TERM

# ── active-work gate (before downloading or pulling) ──────────────────────────
# Refuse to start an update while a scheduled task, chat turn, or detached
# approval execution is in flight unless --wait or --force was passed.
if [[ "$DRY_RUN" == "1" ]]; then
  if [[ "$FORCE_UPDATE" == "1" ]]; then
    info "[dry-run] --force set: skipping the active-work blocker"
  elif ! _active_summary="$(fleet_active_work_summary "$backend_env_file")"; then
    if [[ "$WAIT_FOR_IDLE" == "1" ]]; then
      info "[dry-run] active work in flight (${_active_summary}) — would wait up to ${WAIT_SECONDS}s before updating"
    else
      warn "[dry-run] BLOCKER: active work in flight (${_active_summary}) — a real run would refuse to update until idle (or pass --wait / --force)"
      DRY_RUN_BLOCKED=1
    fi
  else
    info "[dry-run] would check that ${SERVICE_NAME} has no running tasks or active chat turns before updating and before restarting"
  fi
elif [[ "$FORCE_UPDATE" == "1" ]]; then
  if ! _active_summary="$(fleet_active_work_summary "$backend_env_file")"; then
    warn "--force set: proceeding despite active work in flight (${_active_summary})"
  fi
else
  _pre_wait=0
  [[ "$WAIT_FOR_IDLE" == "1" ]] && _pre_wait="$WAIT_SECONDS"
  if ! _active_summary="$(fleet_wait_for_idle "$backend_env_file" "$_pre_wait" "${FLEET_UPDATE_POLL_SECONDS:-5}")"; then
    die "refusing to update while work is in flight (${_active_summary}) — wait for it to finish, pass --wait (FLEET_UPDATE_WAIT=1), or pass --force (FLEET_UPDATE_FORCE=1)"
  fi
  # Release the pre-check drain fence while the download and the bundle pull run; step 4
  # re-establishes the drain fence before installing the new binary and holds it
  # until step 5 has stopped the old process (it is cleared before the new one
  # starts, so the new process does not come up draining).
  fleet_clear_drain "$backend_env_file"
fi

# ── 1. fetch + verify the release, hand over to its own scripts ─────────────
# Before anything on the box changes, so a refusal here leaves it untouched:
# old binary, old service, old image, bundle not pulled. The binary is verified
# by the INSTALLED fleet (`fleet release fetch`) — the code doing the trusting
# is code already trusted — and the install re-verifies the staged files rather
# than taking that on its word.
#
# Staging lives under the root-owned release cache: it must be private — see
# internal/release CheckPrivateDir — or the verified files could be swapped.
CACHE_ROOT="${FLEET_RELEASE_CACHE_DIR:-/var/cache/fleet}"
RELEASE_ROOT="$CACHE_ROOT/release"
NEW_FLEET=""       # the verified binary this update installs
RELEASE_DIR=""     # its staging dir (SHA256SUMS, signatures, release.json, binary)
CARRIES_TREE=1     # 0: a release from before `fleet extract-deploy`

# installed_release — the release tag of the installed binary, or nothing (no
# binary, or a development build).
installed_release() {
  local tag
  tag="$("$INSTALL_DIR/fleet" version 2>/dev/null | sed -n '1s/^fleet \([0-9][0-9.]*\).*/v\1/p' || true)"
  [[ "$tag" =~ ^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[1-9][0-9]*$ ]] && printf '%s' "$tag"
  return 0
}

if [[ "$STAGED" == "1" ]]; then
  step "1/5  Fetching + verifying release ${RELEASE_TAG} (signed artifacts)"
  RELEASE_DIR="$RELEASE_ROOT/$RELEASE_TAG"
  NEW_FLEET="$RELEASE_DIR/fleet-linux-$(fleet_release_arch)"
  [[ -n "$RELEASE_TAG" && -x "$NEW_FLEET" ]] \
    || die "FLEET_UPDATE_STAGED is set but no verified release is staged at ${RELEASE_DIR} — it is internal to update.sh; run: sudo fleet update"
  ok "verified and staged: $("$NEW_FLEET" version 2>/dev/null || echo "$NEW_FLEET"); continuing with its own scripts"
else
  _installed="$(installed_release)"
  _wanted="${RELEASE_TAG:-<newest published>}"
  [[ -z "$RELEASE_TAG" && "$NO_PULL" == "1" ]] && _wanted="${_installed:-<the installed one>}"
  step "1/5  Fetching + verifying release ${_wanted} (signed artifacts)"
  if [[ -n "${FLEET_UPDATE_BRANCH:-}" ]]; then
    warn "FLEET_UPDATE_BRANCH=${FLEET_UPDATE_BRANCH} is ignored: ${NO_CHECKOUT}"
  fi
  if [[ -z "$RELEASE_TAG" && "$NO_PULL" == "1" ]]; then
    RELEASE_TAG="$_installed"
    if [[ -z "$RELEASE_TAG" ]]; then
      if [[ "$DRY_RUN" == "1" ]]; then
        warn "[dry-run] BLOCKER: ${INSTALL_DIR}/fleet is not a released fleet, so --no-pull has no release to reinstall — the real run stops here (name one: --tag vYYYY.MM.DD.N)"
        DRY_RUN_BLOCKED=1
      else
        die "${INSTALL_DIR}/fleet is not a released fleet, so --no-pull has no release to reinstall — name one: fleet update --no-pull --tag vYYYY.MM.DD.N"
      fi
    fi
  fi
  RELEASE_DIR="$RELEASE_ROOT/${RELEASE_TAG:-latest}"
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] installed: ${_installed:-not a released fleet}; would install ${RELEASE_TAG:-the newest published release}"
    info "[dry-run] would download fleet-linux-$(fleet_release_arch 2>/dev/null || echo '<arch>'), SHA256SUMS and release.json for ${RELEASE_TAG:-the newest release} into ${RELEASE_DIR}"
    info "[dry-run] would verify them before use: the signature by ${FLEET_RELEASE_IDENTITY}, checksums, the release tag, the architecture, no host executor, no downgrade (fleet release fetch)"
    info "[dry-run] would continue from that release's own scripts and units (fleet extract-deploy); this plan is printed by the installed ones"
  else
    # The installed binary verifies the next one. A box whose fleet predates
    # those verbs — a from-source install that never took a release — is sent
    # to bootstrap.sh, which installs a first release and converges an
    # existing box in place (ADR-0101). Checked before anything is asked of
    # the network.
    fleet_release_capable "$INSTALL_DIR/fleet" \
      || die "${INSTALL_DIR}/fleet is missing or predates \`fleet release\`, so it cannot verify a release — install one by running sudo bash ${SCRIPT_DIR}/bootstrap.sh --enable-service with the flags this box was installed with (bootstrap is idempotent and converges an existing install), then use fleet update. Nothing was installed and ${SERVICE_NAME} was not restarted"
    if [[ -z "$RELEASE_TAG" ]]; then
      RELEASE_TAG="$(fleet_release_latest_tag)" \
        || die "could not ask GitHub which release is newest (offline? rate-limited? none published yet?) — an update installs only a published, signed release and has no on-box build to fall back to (ADR-0101); retry, or name one: fleet update --tag vYYYY.MM.DD.N. Nothing was changed"
      RELEASE_DIR="$RELEASE_ROOT/$RELEASE_TAG"
    fi
    if [[ "$_installed" == "$RELEASE_TAG" ]]; then
      ok "already on ${RELEASE_TAG} — reinstalling it"
    else
      ok "release to install: ${RELEASE_TAG} (installed: ${_installed:-not a released fleet})"
      if [[ "$ASSUME_YES" != "1" ]]; then
        printf '%s?%s Update fleet %s%s → %s%s? %s(y/N)%s ' \
          "$c_cyan" "$c_reset" "$c_bold" "${_installed:-unreleased}" "$RELEASE_TAG" "$c_reset" "$c_dim" "$c_reset"
        read -r answer || answer=""
        case "${answer,,}" in
          y|yes) ;;
          *) warn "cancelled"; exit 1 ;;
        esac
      fi
    fi
    # Only the release being installed is staged: earlier releases' staging
    # dirs (~100 MB each) are dropped first — the previous binary lives on as
    # fleet.prev in the install dir, which is all a rollback needs.
    rm -rf "$RELEASE_ROOT"
    install -d -m 0700 "$RELEASE_ROOT" "$RELEASE_DIR"
    _fetch_flags=()
    [[ "$ALLOW_DOWNGRADE" == "1" ]] && _fetch_flags+=(--allow-downgrade)
    NEW_FLEET="$("$INSTALL_DIR/fleet" release fetch --tag "$RELEASE_TAG" --dir "$RELEASE_DIR" "${_fetch_flags[@]}")" \
      || die "release ${RELEASE_TAG} did not verify (above) — nothing was installed and ${SERVICE_NAME} was not restarted"
    ok "verified ${RELEASE_TAG}: $("$NEW_FLEET" version 2>/dev/null || echo "$NEW_FLEET")"

    # From here on the release's OWN update.sh runs, from the tree inside the
    # binary that was just verified. It passes NO argv, so EVERY setting a
    # command-line flag can change must be restated here as its env
    # equivalent: a flag left out of this list is silently reset to its
    # default. (--dry-run never reaches here. Env-only knobs — FLEET_ENV_FILE,
    # FLEET_RELEASE_CACHE_DIR, FLEET_DEPLOY_DIR — are inherited by `env`
    # without being named. FLEET_STATE_DIR is named: the staged copy must not
    # derive it from the staging dir it runs in.)
    if "$NEW_FLEET" extract-deploy --help >/dev/null 2>&1; then
      rm -rf "$CACHE_ROOT/operator-tree"
      _tree="$("$NEW_FLEET" extract-deploy "$CACHE_ROOT/operator-tree/$RELEASE_TAG")" \
        || die "${RELEASE_TAG} could not unpack its operator files (above) — nothing was installed and ${SERVICE_NAME} was not restarted"
      info "continuing with ${RELEASE_TAG}'s own update.sh"
      exec env FLEET_UPDATE_STAGED=1 \
        FLEET_UPDATE_STARTED_FROM="$STARTED_FROM" \
        FLEET_STATE_DIR="$STATE_DIR" \
        FLEET_CLIENT_CONFIG_DIR="$CLIENT_DIR" \
        FLEET_CLIENT_CONFIG_EXPLICIT="$CLIENT_DIR_EXPLICIT" \
        FLEET_CLIENT_CONFIG_PIN="$CLIENT_CONFIG_PIN" \
        FLEET_CLIENT_CONFIG_VERIFY="$CLIENT_CONFIG_VERIFY" \
        FLEET_SERVICE_NAME="$SERVICE_NAME" \
        FLEET_INSTALL_DIR="$INSTALL_DIR" \
        FLEET_SANDBOX_MAX_AGE_DAYS="$SANDBOX_MAX_AGE_DAYS" \
        FLEET_UPDATE_YES="$ASSUME_YES" \
        FLEET_UPDATE_NO_PULL="$NO_PULL" \
        FLEET_UPDATE_ADOPT_UNITS="$ADOPT_UNITS" \
        FLEET_UPDATE_OFFER_TIMERS="$OFFER_TIMERS" \
        FLEET_UPDATE_TAG="$RELEASE_TAG" \
        FLEET_UPDATE_ALLOW_DOWNGRADE="$ALLOW_DOWNGRADE" \
        FLEET_UPDATE_WAIT="$WAIT_FOR_IDLE" \
        FLEET_UPDATE_WAIT_SECONDS="$WAIT_SECONDS" \
        FLEET_UPDATE_FORCE="$FORCE_UPDATE" \
        bash "$_tree/scripts/update.sh"
    fi
    # A downgrade to a release from before ADR-0132: it carries no operator
    # files, so this copy finishes the job and stays where it is.
    CARRIES_TREE=0
    warn "${RELEASE_TAG} predates \`fleet extract-deploy\` and carries no scripts or units — continuing with the ones at ${REPO_ROOT}"
  fi
fi

# ── 2. pull the client-config bundle checkout ─────────────────────────────
# The service's env file (the unit's EnvironmentFile=). Never sourced — read
# key-by-key via env_get. Resolved HERE, before the bundle step, because the
# reconcile below needs it: it is the only place that records which bundle the
# RUNNING service actually loads.
backend_env_file="${FLEET_ENV_FILE:-/etc/fleet/fleet.env}"

# Normalize a path for comparison: resolve symlinks when we can, else just drop
# a trailing slash. Comparison only — never used as the path we operate on.
norm_dir() {
  local d="${1%/}"
  [[ -z "$d" ]] && { printf '%s' ""; return 0; }
  if command -v realpath >/dev/null 2>&1; then
    realpath -m "$d" 2>/dev/null || printf '%s' "$d"
  else
    printf '%s' "$d"
  fi
}

# Reconcile against the service's configured bundle. fleet reads
# FLEET_CLIENT_CONFIG_DIR from the 0600 env file; this script deliberately does
# not source that file, so its own resolution (env → --client-config → state
# file → the generic bundle) can land on a DIFFERENT checkout. When it
# does, `fleet update` pulls a bundle nobody loads, prints "✓ client config
# pulled", and the operator sees stale connector copy in the UI with no error
# anywhere. Fallback-resolved → adopt what the service reads. Explicitly named →
# the operator wins, but never silently.
svc_client_dir="$(env_get FLEET_CLIENT_CONFIG_DIR "$backend_env_file")"
if [[ -n "$svc_client_dir" && "$(norm_dir "$svc_client_dir")" != "$(norm_dir "$CLIENT_DIR")" ]]; then
  if [[ "$CLIENT_DIR_EXPLICIT" == "1" ]]; then
    warn "bundle mismatch: you asked to update ${CLIENT_DIR}, but ${SERVICE_NAME} loads ${svc_client_dir} (${backend_env_file})."
    warn "  honouring your explicit choice — the service will NOT see changes pulled into ${CLIENT_DIR}."
  elif [[ -d "$svc_client_dir" ]]; then
    info "bundle dir reconciled: ${SERVICE_NAME} loads ${svc_client_dir} (${backend_env_file}), not the ${CLIENT_DIR} this script resolved."
    CLIENT_DIR="$svc_client_dir"
    ok "updating the bundle the service actually reads: ${CLIENT_DIR}"
  else
    warn "${SERVICE_NAME} is configured for bundle ${svc_client_dir} (${backend_env_file}), but that directory does not exist on this box."
    warn "  continuing with ${CLIENT_DIR} — fix FLEET_CLIENT_CONFIG_DIR or the checkout, or the service is loading a bundle you cannot update."
  fi
fi

# bundle_save — write the record; _recorded is the commit it goes back to.
bundle_save() {
  local file="$STATE_DIR/client-bundle.before"
  BUNDLE_RECORD=""
  _recorded="$("$NEW_FLEET" release bundle save --file "$file" --bundle-dir "$_record_dir" --state-dir "$STATE_DIR" \
    --service "$SERVICE_NAME" --install-dir "$INSTALL_DIR" 2>"$CHECK_TMP/save.log")" && [[ -s "$file" ]] || return 1
  BUNDLE_RECORD="$file"
  [[ ! -s "$CHECK_TMP/save.log" ]] || info "$(cat "$CHECK_TMP/save.log")"
}
# Record the bundle before anything below changes it: what a rollback puts back
# (ADR-0140). A release from before that does without.
if [[ "$DRY_RUN" != "1" ]]; then
  rm -rf "$CACHE_ROOT"/bundle-check.* # of a run that was killed; update.lock is held
  CHECK_TMP="$(mktemp -d "$CACHE_ROOT/bundle-check.XXXXXX")" || die "cannot create a temporary directory in ${CACHE_ROOT} — nothing was changed"
  # shellcheck disable=SC2034 # read by lib/bundle-check.sh
  FLEET_BUNDLE_CHECK_BIN="$NEW_FLEET" FLEET_BUNDLE_CHECK_ENV="$backend_env_file" FLEET_BUNDLE_CHECK_SERVICE="$SERVICE_NAME"
  _record_dir="$CLIENT_DIR"
  if bundle_is_generic "$CLIENT_DIR" "${GENERIC_TREES[@]}"; then
    # The one the service loads: this run may have started from another copy, and
    # the operator tree is not there yet on a box that runs from a checkout.
    _record_dir="$LIVE_TREE/config/default"
    for _tree in "$FLEET_DEPLOY_ROOT" "$STARTED_FROM" "$INSTALL_DIR/src"; do
      [[ -d "$_record_dir" ]] || _record_dir="$_tree/config/default"
    done
    if [[ "$svc_client_dir" == /* && -d "$svc_client_dir" ]] && bundle_is_generic "$svc_client_dir" "${GENERIC_TREES[@]}"; then
      _record_dir="$svc_client_dir"
    fi
  fi
  bundle_save || warn "the client bundle at ${_record_dir} could not be recorded, so a rollback of this update will not put it back: $(head -n 1 "$CHECK_TMP/save.log")"
fi

# bundle_staging — the service is about to load $_stage: noted first, so that a
# rollback puts the previous bundle there, wherever this run ends.
bundle_staging() {
  BUNDLE_TOUCHED=1
  [[ -z "$BUNDLE_RECORD" ]] || "$NEW_FLEET" release bundle staging --file "$BUNDLE_RECORD" --bundle-dir "$_stage" \
    || warn "could not note that ${SERVICE_NAME} moves to ${_stage}, so a rollback of this update will not put the previous generic bundle there"
}

# A bare install runs on a staged, service-owned copy of the generic bundle
# (scripts/lib/bundle.sh, #1655). Refresh it from the release step 1 verified;
# and a box installed before staging existed — its service still pointed at a
# source checkout's config/default, where the sandbox's relabel fails on an SELinux host — is moved onto a staged copy here,
# which is what `fleet update` is for. Only the generic bundle is ever staged,
# and never over an explicit --client-config (the operator's choice stands).
# _restaged records what actually happened, so step 2 never reports a refresh
# that did not run: 1 = staged now, dry = planned under --dry-run, 0 = not.
_restaged=0
if [[ -n "$svc_client_dir" && "$CLIENT_DIR_EXPLICIT" != "1" ]]; then
  _stage_owner="$(systemctl show -p User --value "${SERVICE_NAME}.service" 2>/dev/null || true)"
  [[ -n "$_stage_owner" ]] || _stage_owner="fleet"
  # The unit's StateDirectory, not the account's passwd home: the shipped
  # unit fixes HOME and StateDirectory at /var/lib/fleet and runs with
  # ProtectHome=yes, so a pre-existing account whose passwd home is
  # /home/fleet would otherwise be staged somewhere the service cannot read.
  _state_dir="$(systemctl show -p StateDirectory --value "${SERVICE_NAME}.service" 2>/dev/null || true)"
  _state_dir="${_state_dir%% *}"
  _stage="$(default_bundle_stage "/var/lib/${_state_dir:-fleet}")"
  _restage=0
  if bundle_is_generic "$svc_client_dir" "${GENERIC_TREES[@]}"; then
    _restage=1 # pre-#1655 bare install: the service still loads the checkout
  elif _staged_src="$(bundle_marker_source "$svc_client_dir" "$_stage_owner")" \
       && bundle_is_generic "$_staged_src" "${GENERIC_TREES[@]}"; then
    _restage=1 # a staged copy of this fleet's generic bundle: refresh it
  elif [[ "$(norm_dir "$svc_client_dir")" == "$(norm_dir "$_stage")" && ! -e "$svc_client_dir" ]]; then
    # The service points at the staging path but the copy is gone (deleted by
    # hand, a wiped state dir): nothing there to protect, and leaving it would
    # restart the service onto a bundle that does not exist.
    _restage=1
  fi
  if [[ "$_restage" == "1" ]]; then
    if [[ "$DRY_RUN" == "1" ]]; then
      info "[dry-run] would stage ${LIVE_TREE}/config/default → ${_stage} (owned by ${_stage_owner}) and point FLEET_CLIENT_CONFIG_DIR at it"
      _restaged=dry
    elif ! id -u "$_stage_owner" >/dev/null 2>&1; then
      warn "service user ${_stage_owner} does not exist on this box — cannot stage the default bundle; ${SERVICE_NAME} keeps loading ${svc_client_dir}"
    elif ! command -v rsync >/dev/null 2>&1; then
      # Boxes bootstrapped before staging existed may lack rsync, which the
      # in-place refresh needs. update.sh is an updater, not a provisioner, so
      # it names the package rather than installing it.
      warn "rsync is not installed, so the default bundle cannot be staged — ${SERVICE_NAME} keeps loading ${svc_client_dir}, where the sandbox's SELinux relabel fails on an enforcing host."
      warn "  fix it:  sudo dnf install rsync   (or: sudo apt-get install rsync), then re-run: sudo fleet update"
    elif bundle_staging; stage_default_bundle "$GENERIC_BUNDLE" "$_stage" "$_stage_owner" "$LIVE_TREE/config/default"; then
      if [[ "$(norm_dir "$svc_client_dir")" != "$(norm_dir "$_stage")" ]]; then
        upsert_env_file "$backend_env_file" FLEET_CLIENT_CONFIG_DIR "$_stage"
        ok "default bundle staged: ${LIVE_TREE}/config/default → ${_stage}; ${SERVICE_NAME} now loads it (was ${svc_client_dir}, where the sandbox's SELinux relabel fails)"
      else
        ok "default bundle refreshed: ${LIVE_TREE}/config/default → ${_stage}"
      fi
      CLIENT_DIR="$_stage"
      svc_client_dir="$_stage"
      _restaged=1
      # Record it where `fleet update --check` and the next update's fallback
      # resolution look, as bootstrap does.
      printf '%s\n' "$_stage" > "$STATE_DIR/client-config.dir" || true
    else
      _rc=$?
      if [[ "$_rc" == "2" ]]; then
        warn "${_stage} holds a bundle that is not a staged copy — leaving it alone; ${SERVICE_NAME} keeps loading ${svc_client_dir}"
      elif [[ "$_rc" == "3" ]]; then
        # Neither the refresh nor the rollback completed: the copy the service
        # loads is half-written. Restarting onto it is worse than stopping.
        die "the staged bundle at ${_stage} is partly updated and could not be restored (see above) — not restarting ${SERVICE_NAME}; restore the kept copy, free the space, and re-run: sudo fleet update"
      else
        warn "could not stage the default bundle to ${_stage} — ${SERVICE_NAME} keeps loading ${svc_client_dir}"
      fi
    fi
  fi
fi

# Still on a generic bundle after all that (none configured, or staging was not
# possible): use this release's copy, not the older one the run started with.
if [[ "$CLIENT_DIR_EXPLICIT" != "1" ]] && bundle_is_generic "$CLIENT_DIR" "${GENERIC_TREES[@]}"; then
  CLIENT_DIR="$GENERIC_BUNDLE"
fi

# Bundle freshness is reported at the END alongside fleet's own SHA. A stale
# bundle is not a build failure, so it must not abort the update — but it is the
# difference between "fleet updated" and "your deployment updated", and burying
# it in step 2 of 5 is how it goes unnoticed.
BUNDLE_STALE=0
BUNDLE_STALE_WHY=""
# Set only when this run TRIED to advance the bundle and it did not move to
# its upstream (a refused pull, or still behind after one). The deliberate holds
# above and below (--no-pull, a pin, a branch the operator chose, a staged or
# generic bundle) stay warnings; this one ends the run with
# BUNDLE_PULL_FAILED_EXIT so a caller that only reads the exit code (a
# `systemd-run … ; echo $? > rc` launch) sees it. The fleet binary is still
# installed and live when it fires.
BUNDLE_PULL_FAILED=0
BUNDLE_PULL_FAILED_EXIT=3
# A commit that failed the check and was not taken.
BUNDLE_HELD=0
bundle_sha_before=""
_state_before=""
if [[ -e "$CLIENT_DIR/.git" ]]; then
  # Trusted before the first read: root reads a checkout the service user owns.
  git_trust_dir "$CLIENT_DIR"
  bundle_sha_before="$(git -C "$CLIENT_DIR" rev-parse HEAD 2>/dev/null || true)"
  # An earlier run that was killed may have moved it already.
  if [[ -n "$BUNDLE_RECORD" && "$_record_dir" == "$CLIENT_DIR" ]]; then bundle_sha_before="${_recorded:-$bundle_sha_before}"; fi
  _state_before="$(fleet_bundle_state "$CLIENT_DIR")"
fi

# The unit's User= — the rootless account whose podman image store the running
# service reads (root's rootful store is a separate namespace), and who owns the
# bundle. Empty when the unit (or systemd) is absent, in which case podman runs
# as the invoking user — the same rule build-sandbox-image.sh applies to the
# build itself.
service_user=""
if command -v systemctl >/dev/null 2>&1; then
  service_user="$(systemctl show -p User --value "${SERVICE_NAME}.service" 2>/dev/null || true)"
fi

# bundle_give_back — re-apply service-user ownership after the pull, mirroring
# bootstrap.sh: this script runs as root, so every file the pull creates/rewrites
# comes out root-owned — and the sandbox bind-mounts bundle dirs with an SELinux
# relabel (:z), which rootless podman may only apply to files the service user
# OWNS. One root-owned protocols/*.yaml is enough to kill every container start
# with `lsetxattr … operation not permitted` (exit 126) until the next chown. A
# run that stops after the fetch does it too (on_exit): git's new objects are
# root's then. Skipped for the generic bundle (the operator tree stays root's).
bundle_owned_by_service() { [[ -d "$CLIENT_DIR/.git" && "$CLIENT_DIR" != "$REPO_ROOT"/* && "$CLIENT_DIR" != "config/default" ]]; }
bundle_give_back() {
  bundle_owned_by_service || return 0
  if chown -R "${service_user:-fleet}": "$CLIENT_DIR" 2>/dev/null; then
    BUNDLE_FETCHED=0
    ok "bundle ${CLIENT_DIR} owned by ${service_user:-fleet} (so the rootless sandbox :z relabel is permitted)"
  else
    warn "could not chown ${CLIENT_DIR} to ${service_user:-fleet} — sandbox relabel may fail (EPERM) on files the pull rewrote"
  fi
}

# bundle_hold COMMIT WHY — COMMIT is not taken, for FLEET_BUNDLE_WHY in full and
# WHY in short: say so, and end the run as a failed pull, with the box on the
# bundle it already runs.
bundle_hold() {
  warn "client bundle commit ${1:0:12} was NOT taken: ${2}."
  printf '%s\n' "$FLEET_BUNDLE_WHY" | sed 's/^/    /' >&2
  warn "  ${CLIENT_DIR} stays at ${bundle_sha_before:0:12}. Fix the bundle and re-run: sudo fleet update"
  BUNDLE_HELD=1
  BUNDLE_STALE=1
  BUNDLE_PULL_FAILED=1
  BUNDLE_STALE_WHY="its commit ${1:0:12} was not taken (${2}; the reason is above), so ${CLIENT_DIR} stays at ${bundle_sha_before:0:12}"
}

# bundle_unknown WHAT — the check has no certain answer: say so and go on, as an
# update without the check does. What is left is the readiness gate, where
# there is one, and the rollback, which takes the bundle back too.
bundle_unknown() {
  warn "could not check whether ${RELEASE_TAG} starts with ${1} — going on without knowing:"
  printf '%s\n' "$FLEET_BUNDLE_WHY" | sed 's/^/    /' >&2
}

# bundle_may_move COMMIT — the check of a commit the checkout is not on yet, and
# the note, for a run that is cut off, that it is about to go there. Returns 1
# when it is not taken.
bundle_may_move() {
  local rc=0
  if [[ "$1" != "$(git -C "$CLIENT_DIR" rev-parse HEAD 2>/dev/null || true)" ]] || fleet_bundle_recurses "$CLIENT_DIR"; then
    fleet_bundle_vet "$CLIENT_DIR" "$1" "$CHECK_TMP" || rc=$?
  fi
  case "$rc" in
    0) ;;
    2) bundle_unknown "client bundle commit ${1:0:12}" ;;
    3) bundle_hold "$1" "a submodule cannot follow it"; return 1 ;;
    *) bundle_hold "$1" "${RELEASE_TAG} does not start with it"; return 1 ;;
  esac
  bundle_moving "$1"
}
bundle_moving() { [[ -z "$BUNDLE_RECORD" ]] || "$NEW_FLEET" release bundle moving --file "$BUNDLE_RECORD" --commit "$1" || true; }

# bundle_pull — git pull --ff-only, with the check between the fetch and the
# move (scripts/lib/bundle-check.sh lists how it differs). git's messages go to
# $1. Returns 1 when git refused, 2 when the check did, 3 when the submodules
# did not follow.
bundle_pull() {
  local target rc=0
  BUNDLE_FETCHED=1 BUNDLE_TOUCHED=1
  git -C "$CLIENT_DIR" fetch >"$1" 2>&1 || return 1
  target="$(fleet_bundle_fetched "$CLIENT_DIR")"
  if [[ -z "$target" ]]; then
    # git has the message. Should it move after all, the bundle in place is
    # checked below like every other.
    GIT_REFLOG_ACTION="fleet update" git -C "$CLIENT_DIR" pull --ff-only >"$1" 2>&1 || return 1
    bundle_moving "$(git -C "$CLIENT_DIR" rev-parse HEAD)"
    return 0
  fi
  # Nothing newer (or local commits on top): only submodules can move.
  if git -C "$CLIENT_DIR" merge-base --is-ancestor "$target" HEAD 2>/dev/null; then
    target="$(git -C "$CLIENT_DIR" rev-parse HEAD)"
  fi
  bundle_may_move "$target" || return 2
  fleet_bundle_advance "$CLIENT_DIR" "$target" >"$1" 2>&1 || rc=$?
  case "$rc" in
    0) ;;
    2) return 3 ;;
    *) return 1 ;;
  esac
}

step "2/5  Updating the client-config bundle"
BUNDLE_MOVING=1
if bundle_is_generic "$CLIENT_DIR" "${GENERIC_TREES[@]}"; then
  info "using the generic bundle (config/default) — no separate checkout to pull."
  # Only a finding when the box is SUPPOSED to run a client bundle. A generic
  # install legitimately has none; a client box that fell back to it here is
  # about to update against content its service never loads.
  if [[ -n "$svc_client_dir" ]]; then
    BUNDLE_STALE=1
    BUNDLE_STALE_WHY="fell back to the generic bundle while ${SERVICE_NAME} loads ${svc_client_dir}"
  fi
elif [[ -f "$(bundle_staged_marker "$CLIENT_DIR")" ]]; then
  if [[ "$_restaged" == "1" ]]; then
    info "staged copy of the generic bundle — refreshed from ${LIVE_TREE}/config/default above."
  elif [[ "$_restaged" == "dry" ]]; then
    info "[dry-run] staged copy of the generic bundle — would be refreshed from ${LIVE_TREE}/config/default above."
  else
    # The marker names a tree this box's fleet never ran from, or
    # staging was refused or failed above: the copy did not move.
    _staged_from="$(bundle_marker_source "$CLIENT_DIR" "${_stage_owner:-fleet}" || true)"
    info "staged copy of a generic bundle (staged from ${_staged_from:-an unknown tree}) — NOT refreshed by this update."
    BUNDLE_STALE=1
    BUNDLE_STALE_WHY="${CLIENT_DIR} was staged from ${_staged_from:-an unknown tree} and this update did not refresh it from ${LIVE_TREE}/config/default (re-run bootstrap to restage it)"
  fi
elif [[ ! -e "$CLIENT_DIR/.git" ]]; then
  info "client config at ${CLIENT_DIR} is not a git checkout — leaving as-is."
  BUNDLE_STALE=1
  BUNDLE_STALE_WHY="${CLIENT_DIR} is not a git checkout, so nothing can be pulled into it"
elif [[ "$NO_PULL" == "1" ]]; then
  info "no-pull mode — skipping client-config pull."
  BUNDLE_STALE=1
  BUNDLE_STALE_WHY="--no-pull / FLEET_UPDATE_NO_PULL skipped the bundle pull"
elif [[ "$DRY_RUN" == "1" ]]; then
  if [[ -n "$CLIENT_CONFIG_PIN" ]]; then
    info "[dry-run] pinned: would git -C ${CLIENT_DIR} fetch --tags && checkout ${CLIENT_CONFIG_PIN}"
  else
    info "[dry-run] would: git -C ${CLIENT_DIR} pull --ff-only"
  fi
  info "[dry-run] would first check the new commit in a private copy (fleet validate-config --boot-bundle of ${RELEASE_TAG:-the new release}) and keep the current one if that release does not start with it"
elif [[ -n "$CLIENT_CONFIG_PIN" ]]; then
  # Pinned: advance ONLY to the configured ref (a deliberate operator action),
  # never a silent fast-forward to whatever HEAD became.
  git_trust_dir "$CLIENT_DIR"
  BUNDLE_FETCHED=1 BUNDLE_TOUCHED=1
  if ! git -C "$CLIENT_DIR" fetch --quiet --tags origin; then
    warn "git fetch failed in ${CLIENT_DIR} — checking out the pinned ref from the existing objects"
  fi
  if [[ -n "$CLIENT_CONFIG_VERIFY" ]]; then
    # Opt-in supply-chain verification: fail CLOSED if the pinned tag/commit is
    # not validly signed (requires a configured signing key / allowed-signers).
    if git -C "$CLIENT_DIR" verify-tag "$CLIENT_CONFIG_PIN" 2>/dev/null \
      || git -C "$CLIENT_DIR" verify-commit "$CLIENT_CONFIG_PIN" 2>/dev/null; then
      ok "verified signature on pinned ref ${CLIENT_CONFIG_PIN}"
    else
      die "FLEET_CLIENT_CONFIG_VERIFY is set but ${CLIENT_CONFIG_PIN} is not a validly signed tag/commit — refusing to advance the bundle"
    fi
  fi
  _target="$(git -C "$CLIENT_DIR" rev-parse --verify --quiet "${CLIENT_CONFIG_PIN}^{commit}" || true)"
  if [[ -n "$_target" ]] && ! bundle_may_move "$_target"; then
    : # said why; the checkout stays
  elif GIT_REFLOG_ACTION="fleet update" git -C "$CLIENT_DIR" checkout --quiet --no-overwrite-ignore "$CLIENT_CONFIG_PIN"; then
    ok "client config pinned to ${CLIENT_CONFIG_PIN} (${CLIENT_DIR})"
    # A pin is a deliberate hold, but it is ALSO the most common reason a
    # bundle never picks up a change the operator just merged, so say when the
    # pin is behind its own upstream rather than only that it was applied.
    if git -C "$CLIENT_DIR" rev-parse --abbrev-ref '@{upstream}' >/dev/null 2>&1; then
      _pin_behind="$(git -C "$CLIENT_DIR" rev-list --count 'HEAD..@{upstream}' 2>/dev/null || echo 0)"
      if [[ "${_pin_behind:-0}" != "0" ]]; then
        BUNDLE_STALE=1
        BUNDLE_STALE_WHY="pinned to ${CLIENT_CONFIG_PIN}, which is $(plural "$_pin_behind" commit) behind its upstream"
      fi
    fi
  else
    warn "could not check out pinned ref ${CLIENT_CONFIG_PIN} in ${CLIENT_DIR} — leaving the existing checkout"
    BUNDLE_STALE=1
    BUNDLE_PULL_FAILED=1
    BUNDLE_STALE_WHY="pinned ref ${CLIENT_CONFIG_PIN} could not be checked out"
  fi
else
  git_trust_dir "$CLIENT_DIR"
  # NOT --quiet: when a fast-forward is refused, git's own message is the whole
  # diagnosis (detached HEAD, no upstream, diverged, local edits, wrong branch).
  # Swallowing it left the operator a bare "could not fast-forward" and no way
  # to tell which of those it was.
  _pull_err_file="$(mktemp 2>/dev/null || printf '/dev/null')"
  _pull_rc=0
  bundle_pull "$_pull_err_file" || _pull_rc=$?
  if [[ "$_pull_rc" == "0" ]]; then
    ok "client config pulled (${CLIENT_DIR})"
  elif [[ "$_pull_rc" == "2" ]]; then
    : # said why; the checkout stays
  elif [[ "$_pull_rc" == "3" ]]; then
    warn "${CLIENT_DIR} moved, but not all of its submodules did. git said:"
    [[ -s "$_pull_err_file" ]] && sed 's/^/    /' "$_pull_err_file" >&2
    BUNDLE_STALE=1
    BUNDLE_PULL_FAILED=1
    BUNDLE_STALE_WHY="git submodule update failed in ${CLIENT_DIR}"
  else
    warn "could not fast-forward ${CLIENT_DIR} — leaving the existing checkout. git said:"
    [[ -s "$_pull_err_file" ]] && sed 's/^/    /' "$_pull_err_file" >&2
    warn "  usual causes: the checkout is on a feature branch or detached HEAD, has local edits,"
    warn "  or has commits the remote does not. Inspect: git -C ${CLIENT_DIR} status -sb"
    BUNDLE_STALE=1
    BUNDLE_PULL_FAILED=1
    BUNDLE_STALE_WHY="git pull --ff-only was refused in ${CLIENT_DIR}"
  fi
  [[ "$_pull_err_file" != "/dev/null" ]] && rm -f "$_pull_err_file"
fi

# The bundle the restarted service loads, as it is on disk now, whichever way it
# got there: --no-pull, a plain folder, a refused commit, the generic copy. If
# this run moved it, it goes back and is asked about again; if the release does
# not start with what the box runs, stop here.
bundle_moved() { [[ -z "$BUNDLE_RECORD" ]] || "$NEW_FLEET" release bundle moved --file "$BUNDLE_RECORD" || true; }
fleet_update_boot_check() {
  local dir rc=0 now
  dir="$(env_get FLEET_CLIENT_CONFIG_DIR "$backend_env_file")"
  dir="${dir:-$CLIENT_DIR}"
  fleet_bundle_starts "$dir" || rc=$?
  if [[ "$rc" == 1 && -n "$BUNDLE_RECORD" && -n "$bundle_sha_before" && "$(norm_dir "$dir")" == "$(norm_dir "$CLIENT_DIR")" ]]; then
    now="$(git -C "$CLIENT_DIR" rev-parse HEAD 2>/dev/null || true)"
    if [[ "$now" != "$bundle_sha_before" || "$(fleet_bundle_state "$CLIENT_DIR")" != "$_state_before" ]] \
       && "$NEW_FLEET" release bundle restore --file "$BUNDLE_RECORD" --install-dir "$INSTALL_DIR"; then
      bundle_save || true # restoring used the record up
      bundle_hold "$now" "${RELEASE_TAG} does not start with it"
      rc=0
      fleet_bundle_starts "$dir" || rc=$?
    fi
  fi
  case "$rc" in
    0) ok "${RELEASE_TAG} starts with the client bundle at ${dir}" ;;
    2) bundle_unknown "the client bundle at ${dir}" ;;
    3)
      if [[ "${FLEET_BUNDLE_NEW_GAP:-0}" == "1" ]]; then
        warn "this bundle commit leaves the LLM providers to the admin UI: ${SERVICE_NAME} starts only with one configured there (Settings), which this check cannot see:"
        printf '%s\n' "$FLEET_BUNDLE_WHY" | sed 's/^/    /' >&2
      else
        info "the client bundle at ${dir} loads; its LLM providers come from the admin UI, as before"
      fi ;;
    *)
      printf '%s\n' "$FLEET_BUNDLE_WHY" | sed 's/^/    /' >&2
      die "${RELEASE_TAG} does not start with the client bundle this box runs, ${dir} (above) — nothing was installed and ${SERVICE_NAME} was not restarted; fix the bundle and re-run: sudo fleet update" ;;
  esac
}
if [[ "$DRY_RUN" == "1" ]]; then
  info "[dry-run] would stop before installing if ${RELEASE_TAG:-the new release} does not start with the client bundle ${SERVICE_NAME} loads"
else
  bundle_moved
  BUNDLE_MOVING=0
  fleet_update_boot_check
fi

# Report what the bundle actually IS now, and whether it moved. "✓ client config
# pulled" on an already-current checkout and on one that advanced 40 commits are
# the same line; the SHA pair is what lets an operator confirm the change they
# just merged is on the box.
if [[ -e "$CLIENT_DIR/.git" ]]; then
  bundle_sha_after="$(git -C "$CLIENT_DIR" rev-parse HEAD 2>/dev/null || true)"
  bundle_branch="$(git -C "$CLIENT_DIR" rev-parse --abbrev-ref HEAD 2>/dev/null || echo '?')"
  if [[ -n "$bundle_sha_before" && "$bundle_sha_before" != "$bundle_sha_after" ]]; then
    ok "bundle ${bundle_branch}: ${bundle_sha_before:0:12} → ${bundle_sha_after:0:12}"
  else
    info "bundle ${bundle_branch}: unchanged at ${bundle_sha_after:0:12}"
  fi
  # Behind its upstream after all of the above → the pull did not take, whatever
  # it printed.
  if [[ "$BUNDLE_STALE" == "0" ]] && git -C "$CLIENT_DIR" rev-parse --abbrev-ref '@{upstream}' >/dev/null 2>&1; then
    _bundle_behind="$(git -C "$CLIENT_DIR" rev-list --count 'HEAD..@{upstream}' 2>/dev/null || echo 0)"
    if [[ "${_bundle_behind:-0}" != "0" ]]; then
      BUNDLE_STALE=1
      BUNDLE_PULL_FAILED=1
      BUNDLE_STALE_WHY="${CLIENT_DIR} is still $(plural "$_bundle_behind" commit) behind its upstream after the pull"
    fi
  fi

  # On a NON-DEFAULT branch. This is the case an "is it behind its upstream?"
  # check cannot see and the one that actually bit us: a bundle parked on a
  # feature branch tracks that branch, so `git pull --ff-only` SUCCEEDS, the
  # step prints "client config pulled", and the checkout is nonetheless dozens
  # of commits behind the branch every merge lands on. Deliberately tracking a
  # branch is a legitimate operator choice, so this names the situation and the
  # distance rather than treating it as an error — but it never stays silent,
  # because indistinguishable-from-current is precisely the failure.
  if [[ "$BUNDLE_HELD" == "0" ]]; then
    _bundle_default="$(git -C "$CLIENT_DIR" symbolic-ref --quiet --short refs/remotes/origin/HEAD 2>/dev/null || true)"
    _bundle_default="${_bundle_default#origin/}"
    if [[ -n "$_bundle_default" && -n "$bundle_branch" && "$bundle_branch" != "$_bundle_default" && "$bundle_branch" != "HEAD" ]]; then
      _behind_default="$(git -C "$CLIENT_DIR" rev-list --count "HEAD..origin/${_bundle_default}" 2>/dev/null || echo 0)"
      if [[ "${_behind_default:-0}" != "0" ]]; then
        BUNDLE_STALE=1
        BUNDLE_STALE_WHY="${CLIENT_DIR} is on branch ${bundle_branch}, not ${_bundle_default} — current with its own branch but $(plural "$_behind_default" commit) behind ${_bundle_default}"
      else
        info "bundle is on ${bundle_branch}, not ${_bundle_default} (not behind it — deliberate branch tracking)"
      fi
    fi
  fi
fi

# Runs even in no-pull mode, to heal a checkout a previous root-run pull broke.
# Idempotent.
if [[ "$DRY_RUN" != "1" ]]; then
  bundle_give_back
elif bundle_owned_by_service; then
  info "[dry-run] would chown -R ${service_user:-fleet}: ${CLIENT_DIR} (rootless sandbox relabel needs service-user ownership)"
fi

# ── record the pre-build sandbox gate inputs (build-context hash + tag) ──
# Compare a stored hash of the bundle's sandbox build context AND the image tag
# the build would produce so the ~2-3min image build only runs when either
# changed. The hash covers the whole context directory, not just the
# Containerfile (fleet_sandbox_context_hash): a bundle that edits only its
# sandbox/requirements.txt changes the image as surely as one that edits the
# Containerfile. The stamp file keeps its historical name; a stamp written by
# an earlier release (a bare Containerfile sha256) never equals a context hash,
# so the first update after the switch rebuilds once — through the same
# survivable path as any other rebuild.
# The tag matters as much as the content: a bundle that renames sandbox.tag
# with an unchanged Containerfile still needs a build, or the service resolves
# a tag that exists nowhere and every sandboxed tool call fails at runtime
# (fleet does not verify the image at boot). The tag is resolved by
# build-sandbox-image.sh --print-tag — the same manifest read the build uses.
# The manifest's sandbox.containerfile when set, as build-sandbox-image.sh
# resolves it (scripts/lib/sandbox-bundle.sh).
sandbox_cf="$(fleet_sandbox_containerfile "$CLIENT_DIR")"
hash_file() { [[ -f "$1" ]] && sha256sum "$1" | awk '{print $1}' || printf 'absent'; }
STAMP_FILE="$STATE_DIR/sandbox-containerfile.sha256"
REF_FILE="$STATE_DIR/sandbox-image.ref"
MCP_REQS_STAMP="$STATE_DIR/mcp-requirements.sha256"
mcp_reqs="$CLIENT_DIR/mcp/requirements.txt"
mcp_reqs_now="$(hash_file "$mcp_reqs")"
mcp_reqs_prev="absent"
[[ -f "$MCP_REQS_STAMP" ]] && mcp_reqs_prev="$(tr -d '[:space:]' < "$MCP_REQS_STAMP")"
# (cf_now / cf_prev — the build-context hash and its stamp — are computed
# below, once sandbox.image is resolved: a prebuilt image needs neither.)
# Keep the resolver's stderr instead of discarding it. --print-tag ALWAYS
# prints a name:tag when it runs at all (it falls back to
# localhost/fleet-sandbox:latest when the manifest names no sandbox.tag), so an
# EMPTY answer means the script itself could not run — missing, not executable,
# unreadable bundle path. That blinds both store-aware gates in step 3, so the
# operator needs the reason, not just the symptom.
# (/dev/null fallback: a box that cannot mktemp still resolves the tag — the
# reason string is a nicety, never a reason to abort an update.)
ref_err_file="$(mktemp 2>/dev/null || printf '/dev/null')"
ref_now="$(FLEET_CLIENT_CONFIG_DIR="$CLIENT_DIR" "$SCRIPT_DIR/build-sandbox-image.sh" --print-tag 2>"$ref_err_file" || true)"
ref_err=""
if [[ "$ref_err_file" != "/dev/null" ]]; then
  ref_err="$(head -n 1 "$ref_err_file" 2>/dev/null || true)"
  rm -f "$ref_err_file"
fi
ref_prev=""
[[ -f "$REF_FILE" ]] && ref_prev="$(tr -d '[:space:]' < "$REF_FILE")"

# resolve_sandbox_image MANIFEST — print the bundle's resolved sandbox.image,
# the SAME way the running SERVICE does (fleet_sandbox_resolve_scalar, shared
# with bootstrap.sh and doctor.sh), interpolating a bare ${VAR:-default} /
# ${VAR} reference against the service's env file (env_get), NOT this shell's
# environment. The service resolves the var from
# EnvironmentFile=$backend_env_file, which update.sh deliberately never
# sources — resolving from the shell diverged both ways: a var set only in the
# env file forced a pointless on-box build every update (and could trip the
# missing-image die spuriously), while a var exported only in the operator's
# shell skipped the sandbox gate entirely, absence probe included. A spelling
# ADR-0106 removed reads as unset, as it does in the service, so a stale
# CHAT_SANDBOX_IMAGE line cannot make update skip the pull/build.
# A non-empty result means the service pulls/uses that prebuilt ref (image WINS
# over tag) and never reads an on-box build, so the sandbox step skips
# entirely; empty — the generic bundle's "${FLEET_SANDBOX_IMAGE:-}" with the
# var absent from the env file — means build-on-box.
service_env_value() { env_get "$1" "$backend_env_file"; }
# A reference the service would refuse (unset ${X}, or ${X:?m}) stops the
# update BEFORE anything is installed, with the loader's reason.
resolve_sandbox_image() {
  [[ -f "$1" ]] || return 0
  fleet_sandbox_resolve_scalar image "$1" service_env_value || die "client bundle $1: fleet would refuse this sandbox.image at startup (see above) — nothing was installed"
}
sandbox_image_ref="$(resolve_sandbox_image "$CLIENT_DIR/manifest.yaml")"

# The build-context hash, only when something will read it: with a prebuilt
# sandbox.image step 3 neither builds nor compares, so hashing a context
# (possibly a whole bundle root) would be wasted work — and a context that
# cannot be read would print errors about a build that never happens.
# A context that cannot be hashed COMPLETELY (an unreadable file, a
# root-squashed NFS bundle — the hash names the path on stderr) is "unknown":
# step 3 rebuilds (or takes the build's own failure path) and records no stamp,
# since a hash of part of the tree must never vouch for the image. It never
# aborts the update by itself.
if [[ -n "$sandbox_image_ref" ]]; then
  cf_now="prebuilt"   # never compared, never recorded
else
  cf_now="$(fleet_sandbox_context_hash "$sandbox_cf")" || cf_now="unknown"
  [[ -n "$cf_now" ]] || cf_now="unknown"
fi
cf_prev="absent"
[[ -f "$STAMP_FILE" ]] && cf_prev="$(tr -d '[:space:]' < "$STAMP_FILE")"
[[ -n "$cf_prev" ]] || cf_prev="absent"

# sandbox_podman CMD… — podman against the image store the service actually
# reads: as the unit's User= when running as root and that user exists, else
# the invoking user (matching where build-sandbox-image.sh lands the build).
# cd first: rootless podman re-execs inside its user namespace and chdir()s
# back to the inherited cwd, which the service user may not be able to enter
# (e.g. /root).
sandbox_podman() {
  local home
  if [[ $EUID -eq 0 && -n "$service_user" && "$service_user" != "root" ]] && id -u "$service_user" >/dev/null 2>&1; then
    home="$(getent passwd "$service_user" | cut -d: -f6)"
    # /run/<user> is tmpfs and only exists while the unit runs (its
    # RuntimeDirectory= recreates it) — pre-create it the way
    # build-sandbox-image.sh does before the build, or probing a STOPPED
    # unit's store fails environmentally during exactly the maintenance
    # windows updates run in.
    install -d -o "$service_user" -g "$service_user" -m 0700 "/run/${service_user}"
    ( cd "$home" 2>/dev/null || cd /
      runuser -u "$service_user" -- env HOME="$home" XDG_RUNTIME_DIR="/run/${service_user}" podman "$@" )
  else
    podman "$@"
  fi
}

# sandbox_image_state REF — print "present", "absent", or "error". `podman
# image exists` distinguishes these by exit code (0 = found, 1 = not found,
# 125 = could not access the store at all); collapsing them into one boolean
# made every environmental failure read as a missing image. Callers must act
# only on a POSITIVE answer: "error" justifies neither a multi-GB rebuild nor
# a restart into an unverified store.
sandbox_image_state() {
  local rc=0
  sandbox_podman image exists "$1" >/dev/null 2>&1 || rc=$?
  case "$rc" in
    0) printf 'present' ;;
    1) printf 'absent' ;;
    *) printf 'error' ;;
  esac
}

# sandbox_image_age_days REF — print the whole days since the image was built,
# or nothing when the creation time can't be read (missing image, template
# unsupported, store unreachable). Callers treat empty as "unknown" and skip
# the age gate — an unanswerable probe must not trigger a rebuild, the same
# only-act-on-a-positive-answer rule sandbox_image_state applies.
sandbox_image_age_days() {
  local created now
  created="$(sandbox_podman image inspect --format '{{.Created.Unix}}' "$1" 2>/dev/null | tr -d '[:space:]')"
  [[ "$created" =~ ^[0-9]+$ ]] || return 0
  now="$(date +%s)"
  (( now >= created )) || { printf '0'; return 0; }
  printf '%s' $(( (now - created) / 86400 ))
}

# fleet_update_retired_scan — refuse, before anything is installed, when a
# bundle the restarted service could load uses a removed CHAT_/CUTLASS_
# variable (ADR-0106), or when the new binary's scan of one fails.
fleet_update_retired_scan() {
  local svc_bundle rc=0
  svc_bundle="$(env_get FLEET_CLIENT_CONFIG_DIR "$backend_env_file")"
  fleet_retired_bundles_check "$NEW_FLEET" "$svc_bundle" "$CLIENT_DIR" || rc=$?
  case "$rc" in
    0) ;;
    1) die "a client bundle ${SERVICE_NAME} could load uses removed CHAT_/CUTLASS_ variables (above) — nothing was installed and ${SERVICE_NAME} was not restarted; rename these in the client bundle and re-run fleet update" ;;
    *) die "the removed-variable check of the client bundle failed (above) — nothing was installed and ${SERVICE_NAME} was not restarted" ;;
  esac
}

# Removed CHAT_/CUTLASS_ variables (ADR-0106): the NEW binary reads them as
# unset, so a bundle that still uses one could fail to load after the
# restart. Ask the new binary's read-only scan (no load, no writes) and
# refuse BEFORE installing anything (scripts/lib/retired-bundle.sh).
# Every bundle the restarted service could load is scanned: the one the
# service env file names (re-read now: step 2 may have repointed it) and
# the one this run updated when it differs (an explicit --client-config).
if [[ "$DRY_RUN" == "1" ]]; then
  info "[dry-run] would refuse before installing if the client bundle uses a removed CHAT_/CUTLASS_ variable (fleet validate-config --retired-only, ADR-0106)"
else
  fleet_update_retired_scan
fi

# ── 3. rebuild the sandbox image when its gate inputs changed ───────────────
step "3/5  Sandbox image (the release's signed image, or an on-box build for a custom Containerfile)"
# The release publishes the GENERIC bundle's sandbox image, signed. A bundle
# that ships no Containerfile, or ships the generic one unchanged, runs that
# image: verified by digest, pulled by digest, tagged as the bundle's
# sandbox.tag so the service resolves it exactly as before. A bundle with its
# own Containerfile is still built here — layered on the verified image when it
# declares `ARG FLEET_SANDBOX_BASE` (docs/RELEASE-ARTIFACTS.md).
sandbox_published=0
# (Not asked with a prebuilt sandbox.image: it wins, and the check would hash
# both contexts for nothing.)
if [[ -z "$sandbox_image_ref" ]] && fleet_sandbox_uses_release_image "$CLIENT_DIR" "$GENERIC_BUNDLE"; then
  sandbox_published=1
fi
sandbox_base=""   # the verified release image a custom Containerfile layers on
SANDBOX_DIGEST_FILE="$STATE_DIR/sandbox-image.digest"
SANDBOX_BASE_FILE="$STATE_DIR/sandbox-base.ref"
# Superseded release image refs whose removal podman refused (still in use),
# one per line; fleet_sandbox_reclaim_release_images retries them.
SANDBOX_RECLAIM_FILE="$STATE_DIR/sandbox-image.reclaim"

# ── leaving a sandbox mode: queue what it left behind, once ──
# Three modes, each persisting the images it holds: the published release
# image (its digest in SANDBOX_DIGEST_FILE), a custom build (the
# FLEET_SANDBOX_BASE digest it layered on in SANDBOX_BASE_FILE), and — for
# both, as REF_FILE — the sandbox.tag they wrote; a prebuilt sandbox.image
# holds none of ours. Whenever this update stops using one of those, every
# transition included (published ↔ custom ↔ prebuilt, base ↔ no base), the
# images it names are nobody's, and nothing on the new path would ever name
# them again (a digest pull keeps its @sha256 name, so no prune removes it).
# Queue each on the reclaim list and clear its file, so it is queued exactly
# once. Nothing is removed here — the old service may still run on it — but by
# this update's own reclaim call or the retry after the restart, under the
# usual rules: protected refs and anything sharing their image ID stay listed,
# nothing is forced, a refusal stays listed.
sandbox_mode=custom
if [[ -n "$sandbox_image_ref" ]]; then
  sandbox_mode=prebuilt
elif [[ "$sandbox_published" == "1" ]]; then
  sandbox_mode=published
fi
sandbox_uses_base=0
if [[ "$sandbox_mode" == "custom" ]] && grep -q 'FLEET_SANDBOX_BASE' "$sandbox_cf" 2>/dev/null; then
  sandbox_uses_base=1
fi
# sandbox_queue_leftover FILE [PREFIX] — queue the ref FILE names (as
# PREFIX+ref, e.g. tag:NAME) for reclaim and clear FILE.
sandbox_queue_leftover() {
  local file="$1" prefix="${2:-}" ref=""
  [[ -f "$file" ]] && ref="$(tr -d '[:space:]' < "$file")"
  [[ -n "$ref" ]] || return 0
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] would queue ${prefix}${ref} (left by the previous sandbox mode) for removal after the restart"
  elif fleet_sandbox_reclaim_enqueue "$SANDBOX_RECLAIM_FILE" "${prefix}${ref}"; then
    rm -f "$file"
    info "queued ${prefix}${ref} (left by the previous sandbox mode) for removal after the restart"
  else
    warn "could not queue ${prefix}${ref} for removal (${SANDBOX_RECLAIM_FILE}) — the next update tries again"
  fi
  return 0
}
# (Not for a bundle that names a missing Containerfile: step 3 stops this
# update on it, and the box keeps running what it ran.)
if [[ "$sandbox_mode" == "custom" && "$cf_now" == "absent" ]]; then
  :
else
  if [[ "$sandbox_mode" != "published" ]]; then
    sandbox_queue_leftover "$SANDBOX_DIGEST_FILE"
  fi
  if [[ "$sandbox_uses_base" != "1" ]]; then
    sandbox_queue_leftover "$SANDBOX_BASE_FILE"
  fi
  if [[ "$sandbox_mode" == "prebuilt" ]]; then
    # The tag the release image or the custom build was written under.
    sandbox_queue_leftover "$REF_FILE" "tag:"
  fi
fi

if [[ -n "$sandbox_image_ref" ]]; then
  # image wins over tag (internal/clientconfig): the service pulls/uses the
  # prebuilt ref and never reads an on-box build, so gating on sandbox.tag
  # here would burn one pointless multi-GB build the first update after a
  # client switches to registry images. Same skip bootstrap.sh applies.
  info "manifest resolves sandbox.image=${sandbox_image_ref} — using a prebuilt/registry image; skipping the on-box build."
elif [[ "$sandbox_published" == "1" ]]; then
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] would verify the release's signed sandbox image (fleet release sandbox: its digest from the verified release.json, its cosign signature), pull it BY DIGEST into ${service_user:-the invoking user}'s store and tag it ${ref_now:-<sandbox.tag>}"
  elif ! command -v podman >/dev/null 2>&1; then
    warn "podman not found — cannot pull the sandbox image; install podman and re-run: sudo fleet update --no-pull"
  elif [[ -z "$ref_now" ]]; then
    die "the bundle's sandbox.tag could not be resolved${ref_err:+ (${ref_err})} — nothing was installed and ${SERVICE_NAME} was not restarted"
  else
    pub_ref="$("$NEW_FLEET" release sandbox --tag "$RELEASE_TAG" --dir "$RELEASE_DIR")" \
      || die "the release's sandbox image did not verify (above) — nothing was installed and ${SERVICE_NAME} was not restarted"
    pub_prev=""
    [[ -f "$SANDBOX_DIGEST_FILE" ]] && pub_prev="$(tr -d '[:space:]' < "$SANDBOX_DIGEST_FILE")"
    if [[ "$pub_ref" == "$pub_prev" && "$ref_prev" == "$ref_now" && "$(sandbox_image_state "$ref_now")" == "present" ]]; then
      ok "sandbox image up to date (${ref_now} = ${pub_ref##*@})"
    elif sandbox_podman pull "$pub_ref" && sandbox_podman tag "$pub_ref" "$ref_now"; then
      mkdir -p "$STATE_DIR"
      printf '%s\n' "$pub_ref" > "$SANDBOX_DIGEST_FILE"
      printf '%s\n' "$ref_now" > "$REF_FILE"
      # Not the Containerfile hash: the tag now holds the RELEASE image, so a
      # bundle that later turns custom (its own requirements, say, under an
      # unchanged Containerfile) must not read as "already built".
      printf 'release-image\n' > "$STAMP_FILE"
      ok "sandbox image ${ref_now} = ${pub_ref} (verified, pulled by digest)"
      # The previous release image keeps its own @sha256 name from its pull, so
      # it is never dangling and `image prune` alone never reclaims it (~1.5 GB
      # per release). Remove it by that name, with any earlier one whose
      # removal was refused — never the image just tagged, never forced, so an
      # image a container still uses stays listed in SANDBOX_RECLAIM_FILE and
      # is retried after the restart below and on the next update. A renamed
      # sandbox.tag leaves the previous image under the OLD tag too (so
      # dropping its digest name only untags it): queue that tag as well.
      sandbox_superseded=""
      [[ -n "$pub_prev" && "$pub_prev" != "$pub_ref" ]] && sandbox_superseded="$pub_prev"
      [[ -n "$ref_prev" && "$ref_prev" != "$ref_now" ]] && sandbox_superseded+=" tag:${ref_prev}"
      fleet_sandbox_reclaim_release_images "$SANDBOX_RECLAIM_FILE" "$sandbox_superseded" "$pub_ref" "$ref_now" "$sandbox_image_ref"
      sandbox_podman image prune -f >/dev/null 2>&1 || true
    elif [[ "$(sandbox_image_state "$ref_now")" == "present" ]]; then
      warn "pulling ${pub_ref} failed — the restarted service keeps the existing ${ref_now}; re-run: sudo fleet update --no-pull"
    else
      die "could not pull ${pub_ref} and ${ref_now} is not in the service user's store — refusing to install an update whose every sandboxed tool call would fail"
    fi
  fi
elif [[ "$cf_now" == "absent" ]] && fleet_sandbox_containerfile_named "$CLIENT_DIR"; then
  die "the bundle's manifest names sandbox.containerfile ${sandbox_cf}, which does not exist — fix the bundle (the generic release image is never used in place of a bundle's own Containerfile)"
elif [[ "$cf_now" == "absent" ]]; then
  info "no ${sandbox_cf} — bundle ships no sandbox Containerfile; skipping (set sandbox.image or add one)."
elif [[ "$DRY_RUN" == "1" ]]; then
  if grep -q 'FLEET_SANDBOX_BASE' "$sandbox_cf" 2>/dev/null; then
    info "[dry-run] the bundle's Containerfile declares FLEET_SANDBOX_BASE — the build would layer on the release's verified sandbox image (fleet release sandbox), and a new base digest triggers a rebuild"
  fi
  info "[dry-run] would rebuild if the build-context hash (the Containerfile and every file beside it) or resolved tag (${ref_now:-unresolved}) changed, the tag is missing from the service user's store, or the installed image is ${SANDBOX_MAX_AGE_DAYS}+ days old (FLEET_SANDBOX_MAX_AGE_DAYS; 0 disables the freshness backstop)"
  if [[ "$cf_now" == "unknown" ]]; then
    warn "[dry-run] the sandbox build context could not be hashed completely (see above) — a real run would rebuild and record no build-context hash"
  fi
  info "[dry-run] would run: FLEET_CLIENT_CONFIG_DIR=${CLIENT_DIR} scripts/build-sandbox-image.sh (--no-cache when age-triggered)"
  info "[dry-run] would record the new build-context hash + tag under ${STATE_DIR}"
elif ! command -v podman >/dev/null 2>&1; then
  warn "podman not found — skipping sandbox build (install podman, then run scripts/build-sandbox-image.sh)."
else
  build_reason=""
  # Age-triggered rebuilds run --no-cache (via FLEET_SANDBOX_BUILD_NO_CACHE):
  # with a cached build against an unmoved base, podman would emit the SAME
  # image with the same old creation date and the backstop would re-fire every
  # update while refreshing nothing. Every other reason keeps the layer cache —
  # there the trigger itself guarantees a real change.
  sandbox_build_no_cache=0
  # Set when a gate could not reach an answer (as opposed to answering "no
  # rebuild needed"). It must never read as "up to date" at the end of this
  # step: nothing here learned whether the service's image exists, or how old
  # it is.
  sandbox_unverified=""
  # A custom Containerfile that layers on the release image: verify that image
  # and pass its digest reference to the build. A new release (new base
  # digest) is a reason to rebuild on its own.
  base_prev=""
  [[ -f "$SANDBOX_BASE_FILE" ]] && base_prev="$(tr -d '[:space:]' < "$SANDBOX_BASE_FILE")"
  if grep -q 'FLEET_SANDBOX_BASE' "$sandbox_cf" 2>/dev/null; then
    sandbox_base="$("$NEW_FLEET" release sandbox --tag "$RELEASE_TAG" --dir "$RELEASE_DIR")" \
      || die "the release's sandbox image (this bundle's FLEET_SANDBOX_BASE) did not verify — nothing was installed and ${SERVICE_NAME} was not restarted"
  fi
  if [[ "$cf_now" == "unknown" ]]; then
    # Fail closed: an incomplete hash proves nothing about the image.
    build_reason="the sandbox build context could not be hashed completely (see above) — rebuilding, and recording no build-context hash"
  elif [[ -n "$sandbox_base" && "$sandbox_base" != "$base_prev" ]]; then
    build_reason="the release's sandbox base moved to ${sandbox_base##*@} — rebuilding the bundle's layers on it"
  elif [[ "$cf_prev" == "absent" ]]; then
    build_reason="no stored build-context hash yet — establishing the baseline"
  elif [[ "$cf_prev" =~ ^[0-9a-f]{64}$ ]]; then
    # A stamp from before the context hash: it covered the Containerfile only,
    # so it cannot say whether the files beside it changed. Rebuild once.
    build_reason="the stored hash covers the Containerfile only (an earlier release) — rebuilding once to record the whole build context"
  elif [[ "$cf_now" != "$cf_prev" ]]; then
    build_reason="sandbox build context changed (${cf_prev:0:17} → ${cf_now:0:17})"
  elif [[ -n "$ref_now" && -n "$ref_prev" && "$ref_now" != "$ref_prev" ]]; then
    # An empty ref_prev is a pre-tag-stamp box, not a rename — the store probe
    # below still covers it without forcing a fleet-wide rebuild.
    build_reason="image tag renamed (${ref_prev} → ${ref_now})"
  elif [[ -n "$ref_now" ]]; then
    # Catches what the stamp files cannot see: a pruned/lost store, a renamed
    # tag never built, or a pre-fix build that landed in root's store. Only a
    # positive "absent" answer forces the build — a probe that failed
    # environmentally proves nothing about the image and must not trigger a
    # spurious full rebuild.
    case "$(sandbox_image_state "$ref_now")" in
      absent) build_reason="${ref_now} missing from the sandbox image store" ;;
      error)
        # Reported once, below: an inconclusive probe is the same blind spot as
        # an unresolvable tag, and it must not be followed by an "up to date".
        sandbox_unverified="podman could not read the image store for ${ref_now} as ${service_user:-$(id -un)}"
        ;;
      present)
        # Freshness backstop: an unchanged bundle must not mean a frozen
        # image — the base layers and packages inside it keep aging (and
        # accumulating published CVEs) no matter how stable the Containerfile
        # is. Only a readable creation time triggers (empty = unknown = skip).
        if (( SANDBOX_MAX_AGE_DAYS > 0 )); then
          image_age_days="$(sandbox_image_age_days "$ref_now")"
          if [[ -n "$image_age_days" ]] && (( image_age_days >= SANDBOX_MAX_AGE_DAYS )); then
            build_reason="${ref_now} was built ${image_age_days} days ago (max age ${SANDBOX_MAX_AGE_DAYS}d) — refreshing the base image + package layers"
            sandbox_build_no_cache=1
          fi
        fi
        ;;
    esac
  else
    # ref_now empty: the resolver never produced a tag, so the two gates that
    # need one — the store-presence probe and the max-age freshness backstop —
    # were both unreachable. This used to fall out of the chain with no reason
    # set and print a reassuring "up to date" line that showed the tag as
    # unresolved right there in the same breath, which is how a weeks-old image
    # sits on a box that updates cleanly every day. Not fatal: an unresolvable
    # tag is no evidence the running image is broken, and dying here would
    # strand an otherwise good update.
    sandbox_unverified="the image tag could not be resolved${ref_err:+ (${ref_err})}"
  fi
  if [[ -z "$build_reason" ]]; then
    if [[ -n "$sandbox_unverified" ]]; then
      warn "sandbox image NOT verified and NOT rebuilt — ${sandbox_unverified}."
      warn "  neither the store-presence check nor the ${SANDBOX_MAX_AGE_DAYS}-day freshness backstop reached an answer, so the ${SERVICE_NAME} service keeps whatever image its store already holds, of unknown age."
      if [[ -z "$ref_now" ]]; then
        warn "  diagnose the tag: FLEET_CLIENT_CONFIG_DIR=${CLIENT_DIR} ${SCRIPT_DIR}/build-sandbox-image.sh --print-tag"
      fi
      warn "  check the box: fleet doctor   —   rebuild by hand: sudo FLEET_CLIENT_CONFIG_DIR=${CLIENT_DIR} FLEET_SERVICE_NAME=${SERVICE_NAME} ${SCRIPT_DIR}/build-sandbox-image.sh"
    else
      ok "sandbox image up to date (build context ${cf_now:0:17}, ${ref_now}) — skipping the image build."
    fi
  else
    info "${build_reason} — building the sandbox image."
    if FLEET_CLIENT_CONFIG_DIR="$CLIENT_DIR" FLEET_SERVICE_NAME="$SERVICE_NAME" FLEET_SANDBOX_BASE="$sandbox_base" \
       FLEET_SANDBOX_BUILD_NO_CACHE="$sandbox_build_no_cache" "$SCRIPT_DIR/build-sandbox-image.sh"; then
      mkdir -p "$STATE_DIR"
      printf '%s\n' "$sandbox_base" > "$SANDBOX_BASE_FILE"
      [[ -n "$ref_now" ]] && printf '%s\n' "$ref_now" > "$REF_FILE"
      if [[ "$cf_now" == "unknown" ]]; then
        # No stamp from a partial hash: the stored one (if any) stays, and the
        # next update that cannot hash the context rebuilds again.
        warn "sandbox image rebuilt (${ref_now:-see build output}), but no build-context hash was recorded — the context could not be hashed completely (see above); fix its permissions so updates can skip unneeded rebuilds"
      else
        printf '%s\n' "$cf_now" > "$STAMP_FILE"
        ok "sandbox image rebuilt (${ref_now:-see build output}); recorded build-context hash ${cf_now:0:17}"
      fi
      # Each rebuild strands the previous image's layers as dangling cruft
      # (~1.3 GB per rebuild) in the store the build targeted; prune THAT
      # store so regular updates can't fill the disk. Dangling-only: any
      # still-tagged image is untouched. Best-effort.
      if sandbox_podman image prune -f >/dev/null 2>&1; then
        ok "pruned dangling image layers left by the rebuild (fleet cleanup does more)."
      fi
      # A base that moved leaves the previous release image behind under its
      # own @sha256 name, which no prune removes. Reclaimed AFTER the prune,
      # so the old bundle image built on it (dangling now) is gone first; the
      # new base, the tag and a prebuilt sandbox.image (and their image IDs)
      # are protected, nothing is forced, and a refusal stays listed for the
      # retry after the restart and on the next update. A renamed sandbox.tag
      # leaves the previous bundle image under the old tag (not dangling, so
      # the prune kept it): queue that tag too — only with the new tag
      # resolved, so it can never be the one this build just wrote.
      sandbox_superseded=""
      [[ -n "$base_prev" && "$base_prev" != "$sandbox_base" ]] && sandbox_superseded="$base_prev"
      [[ -n "$ref_now" && -n "$ref_prev" && "$ref_prev" != "$ref_now" ]] && sandbox_superseded+=" tag:${ref_prev}"
      fleet_sandbox_reclaim_release_images "$SANDBOX_RECLAIM_FILE" "$sandbox_superseded" "$sandbox_base" "$ref_now" "$sandbox_image_ref"
    else
      # A failed build is survivable ONLY while the resolved ref still exists
      # in the service user's store — the Containerfile-changed-under-the-
      # same-tag case, where the previous image is stale but serviceable.
      # Anything else (tag renamed, store pruned/lost, probe unanswerable)
      # means the step-5 restart would bring the box up reporting healthy
      # while every sandboxed tool call fails, so refuse to continue. This
      # gate runs BEFORE the install step on purpose: dying here leaves the
      # box coherent — old binaries on disk, old service running — instead of
      # new code installed with the update claiming nothing changed.
      if [[ -n "$ref_now" && "$(sandbox_image_state "$ref_now")" == "present" ]]; then
        warn "sandbox image build failed — the restarted service keeps running the existing (now stale) ${ref_now}; rebuild soon: sudo FLEET_CLIENT_CONFIG_DIR=${CLIENT_DIR} FLEET_SERVICE_NAME=${SERVICE_NAME} ${SCRIPT_DIR}/build-sandbox-image.sh"
      else
        warn "nothing was installed and the ${SERVICE_NAME} service was NOT restarted — the box keeps running the pre-update binaries with the bundle it loaded at boot."
        warn "recover: fix the build error above, then run: sudo FLEET_CLIENT_CONFIG_DIR=${CLIENT_DIR} FLEET_SERVICE_NAME=${SERVICE_NAME} ${SCRIPT_DIR}/build-sandbox-image.sh"
        warn "finish:  sudo fleet update   (pulls the client bundle again, which goes back with this run, then installs and restarts)"
        die "sandbox image build failed and ${ref_now:-the resolved image} is not known to exist in the service user's store — refusing to install an update whose every sandboxed tool call would fail"
      fi
    fi
  fi
fi

# ── 4. build the fleet binary (the web app is compiled into it) ────────────
step "4/5  Preparing the host for the new binary"
# Reconcile the backend's OAuth callback origin from the public, non-secret web
# build stamp an older bootstrap persisted in the retired web tier's env file.
# FLEET_PUBLIC_BASE_URL is also the browser tier's canonical origin now
# (ADR-0091). The encryption key is generated once when absent.
web_env_file="/etc/fleet/fleet-web.env"
web_origin=""
if [[ -r "$web_env_file" ]]; then
  web_origin="$(grep '^NEXT_PUBLIC_PUBLIC_ORIGIN=' "$web_env_file" | cut -d= -f2- || true)"
fi
if [[ -n "$web_origin" ]]; then
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] would reconcile FLEET_PUBLIC_BASE_URL + MCP encryption key in ${backend_env_file}"
  else
    grep -q '^FLEET_PUBLIC_BASE_URL=' "$backend_env_file" 2>/dev/null \
      || upsert_env_file "$backend_env_file" FLEET_PUBLIC_BASE_URL "$web_origin"
    if ! grep -q '^FLEET_MCP_OAUTH_ENCRYPTION_KEY=' "$backend_env_file"; then
      upsert_env_file "$backend_env_file" FLEET_MCP_OAUTH_ENCRYPTION_KEY \
        "$(head -c 32 /dev/urandom | base64 | tr -d '\n')"
    fi
    ok "remote-MCP callback origin reconciled → ${web_origin}"
  fi
fi
if [[ "$DRY_RUN" == "1" ]]; then
  info "[dry-run] would install fleet ${RELEASE_TAG:-<release>} → ${INSTALL_DIR:-<unit ExecStart dir, else /opt/fleet>}/fleet in step 5 (atomic swap; the running binary kept as fleet.prev)"
  info "[dry-run] would remove a leftover fleet-admin shim from the install dir and /usr/local/bin, if present"
  info "[dry-run] would refresh /etc/profile.d/fleet-motd.sh (login banner) if it differs from deploy/fleet-motd.sh"
  if [[ -f "$web_env_file" ]]; then
    info "[dry-run] would copy the browser-tier keys (APP_SESSION_SECRET, AUTH_*, FLEET_OIDC_*, CATWALK_URL) absent from ${backend_env_file} out of ${web_env_file} (ADR-0091)"
  fi
  if [[ "$mcp_reqs_now" != "absent" ]]; then
    info "[dry-run] would run: python3 -m pip install --break-system-packages -r ${mcp_reqs} if its hash (${mcp_reqs_now:0:12}) changed from ${MCP_REQS_STAMP}"
  fi
else
  resolve_install_dir
  # If a scheduled task or chat turn started while the release was being
  # fetched and the sandbox image prepared, wait up to WAIT_SECONDS for it to finish before overwriting the live
  # binary or restarting the service.
  if [[ "$FORCE_UPDATE" != "1" ]]; then
    if ! _active_summary="$(fleet_wait_for_idle "$backend_env_file" "$WAIT_SECONDS" "${FLEET_UPDATE_POLL_SECONDS:-5}")"; then
      die "refusing to install the new binary and restart ${SERVICE_NAME} while work is still in flight after waiting ${WAIT_SECONDS}s (${_active_summary}) — live binary left in place; retry once idle or pass --force"
    fi
  fi
  # Refresh host-side MCP Python deps AFTER the post-build idle check has
  # re-established the drain fence, alongside the binary install and restart,
  # so pip never mutates the live system Python while Fleet is accepting new
  # turns that could spawn an MCP subprocess mid-upgrade.
  if [[ "$mcp_reqs_now" != "absent" ]]; then
    if ! command -v python3 >/dev/null 2>&1; then
      warn "python3 not found — install ${mcp_reqs} manually."
    else
      mcp_reqs_reason=""
      if [[ "$NO_PULL" == "1" ]]; then
        mcp_reqs_reason="no-pull mode"
      elif [[ "$mcp_reqs_prev" == "absent" ]]; then
        mcp_reqs_reason="no stored mcp/requirements.txt hash yet — establishing the baseline"
      elif [[ "$mcp_reqs_now" != "$mcp_reqs_prev" ]]; then
        mcp_reqs_reason="mcp/requirements.txt changed (${mcp_reqs_prev:0:12} → ${mcp_reqs_now:0:12})"
      fi
      if [[ -z "$mcp_reqs_reason" ]]; then
        ok "bundle MCP Python deps up to date (requirements.txt ${mcp_reqs_now:0:12}) — skipping pip install."
      else
        info "${mcp_reqs_reason} — installing host-side MCP Python deps (${mcp_reqs})."
        if python3 -m pip install --break-system-packages -r "$mcp_reqs"; then
          mkdir -p "$STATE_DIR"
          printf '%s\n' "$mcp_reqs_now" > "$MCP_REQS_STAMP"
          ok "bundle MCP Python deps installed (${mcp_reqs}); recorded hash ${mcp_reqs_now:0:12}"
        else
          warn "pip install of ${mcp_reqs} failed — host-side MCP servers may not start."
        fi
      fi
    fi
  fi
  # Ensure host-side headless Chromium + Python playwright are present on
  # single-box installations upgraded from before Connector Studio / built-in
  # browser automation shipped.
  if ! command -v chromium-browser >/dev/null 2>&1 && ! command -v chromium >/dev/null 2>&1 && ! [[ -x /usr/lib64/chromium-browser/headless_shell ]]; then
    if command -v dnf >/dev/null 2>&1; then
      dnf install -y chromium-headless >/dev/null 2>&1 || warn "dnf install chromium-headless failed — install chromium-headless for built-in browser automation."
    elif command -v apt-get >/dev/null 2>&1; then
      apt-get install -y chromium >/dev/null 2>&1 || apt-get install -y chromium-browser >/dev/null 2>&1 || warn "apt-get install chromium failed — install chromium for built-in browser automation."
    fi
  fi
  if command -v python3 >/dev/null 2>&1 && ! python3 -c "import playwright" >/dev/null 2>&1; then
    python3 -m pip install --break-system-packages playwright >/dev/null 2>&1 || warn "pip install playwright failed — install python3 playwright for built-in browser automation."
  fi
  # Python Playwright >= 1.65 ships a Node 26 driver that links libatomic.so.1.
  # A minimal Fedora host does not carry it, and then every driver start fails
  # ("error while loading shared libraries: libatomic.so.1") while
  # `import playwright` still succeeds: the browser tools and every
  # Playwright-based connector break on the next pip upgrade with no other sign.
  if command -v dnf >/dev/null 2>&1 && ! rpm -q libatomic >/dev/null 2>&1; then
    dnf install -y libatomic >/dev/null 2>&1 || warn "dnf install libatomic failed — Python Playwright >= 1.65 cannot start its driver without libatomic.so.1."
  elif command -v apt-get >/dev/null 2>&1 && ! dpkg -s libatomic1 >/dev/null 2>&1; then
    apt-get install -y libatomic1 >/dev/null 2>&1 || warn "apt-get install libatomic1 failed — Python Playwright >= 1.65 cannot start its driver without libatomic.so.1."
  fi
  info "the verified ${RELEASE_TAG} binary is swapped in at step 5, inside the drain fence, with a readiness gate and automatic rollback"

  # Evict the retired `fleet-admin` shim (ADR-0060). Deleting it from the repo
  # is not what removes it from a BOX: a copy installed by an earlier update
  # keeps sitting on PATH, still runs, and — because it is never rebuilt again —
  # answers `fleet-admin update` with however old the code was on the day it was
  # last installed. A stale operator CLI that silently does the wrong thing is
  # worse than a missing one, so the update that retires the shim is also the
  # update that removes it. `fleet <verb>` has been the supported spelling since
  # #461 and does everything it did.
  # `-e || -L` and not just `-e`: bootstrap.sh symlinked /usr/local/bin/fleet-admin
  # at $INSTALL_DIR/fleet-admin, so removing the target first leaves a DANGLING
  # symlink — for which `-e` is false. Testing only `-e` would leave the broken
  # link on PATH, which is the one outcome worse than leaving the stale binary.
  for stale in "$INSTALL_DIR/fleet-admin" /usr/local/bin/fleet-admin; do
    [[ -e "$stale" || -L "$stale" ]] || continue
    if rm -f "$stale" 2>/dev/null; then
      ok "removed the retired fleet-admin shim: ${stale} (use \`fleet <verb>\`)"
    else
      warn "could not remove the retired fleet-admin shim at ${stale} (need root?) — it is stale, will never be rebuilt, and should be deleted by hand"
    fi
  done

  # The login banner hook (#461). `fleet motd` renders dynamically from the
  # installed binary, so the BANNER was never stale — but the /etc/profile.d
  # shim that invokes it is shipped content that only scripts/bootstrap.sh ever
  # installed. A box provisioned before the hook existed never got one, and an
  # edit to deploy/fleet-motd.sh reached no existing box: the one file in the
  # deploy set with no refresh path. Shipped content with no operator-tunable parts, refreshed unconditionally,
  # and never fatal: a login banner must not be able to fail an update.
  #
  # cmp-gated so a re-run is silent rather than announcing a no-op every time.
  # The MODE is part of "current", not just the bytes: profile.d is sourced by
  # every login shell as the logging-in user, so a hook that drifted to 0600 is
  # unreadable to everyone but root and the banner stays broken — while a
  # content-only comparison would report it current and never reinstall it.
  if [[ -f "$REPO_ROOT/deploy/fleet-motd.sh" ]] && [[ -d /etc/profile.d ]]; then
    if cmp -s "$REPO_ROOT/deploy/fleet-motd.sh" /etc/profile.d/fleet-motd.sh \
      && [[ "$(stat -c '%a' /etc/profile.d/fleet-motd.sh 2>/dev/null)" == "644" ]]; then
      : # already current
    elif install -D -m 0644 "$REPO_ROOT/deploy/fleet-motd.sh" /etc/profile.d/fleet-motd.sh 2>/dev/null; then
      ok "refreshed /etc/profile.d/fleet-motd.sh (login banner)"
    else
      warn "could not refresh /etc/profile.d/fleet-motd.sh (need root?) — the login banner may be stale or missing"
    fi
  fi

  # The browser tier used to be a separate Next.js service (fleet-web) with its
  # own env file. Its keys are read by the fleet binary now; carry over the ones
  # fleet.env lacks so sign-in keeps working across the upgrade — the same
  # APP_SESSION_SECRET keeps every existing session valid. Never overwrites a
  # key fleet.env already sets. The unit itself is retired in step 5, right
  # before fleet restarts onto its port.
  # One key list for update and bootstrap: scripts/lib/web-tier.sh
  # (FLEET_WEB_ENV_CARRY_KEYS, fleet_migrate_web_env).
  fleet_migrate_web_env "$web_env_file" "$backend_env_file"
fi

# ── unit-file drift check + optional adoption ───────────────────────────────
# bootstrap installs deploy/*.service only when absent and this script never
# rewrites them, so a unit fix shipped in a new release does NOT reach an
# already-provisioned box on its own. We compare FUNCTIONAL lines only (comments
# and blank lines stripped) so a reworded header never nags. On real drift an
# interactive run shows the diff and offers to adopt the shipped unit in ONE step
# (prerequisites + install + daemon-reload here; the step-5 restart applies it);
# a non-interactive run falls back to the actionable manual hint unless
# --adopt-units is set. Overwriting is always gated on explicit consent (a y/N
# answer, or --adopt-units) so an update can never silently clobber an operator
# hand-edit. Drop-ins under /etc/systemd/system/<unit>.d/ survive either path.
# The backup + maintenance timer pairs adopt the same way but need NO restart
# (see below); a box without one installed — bootstrap's --no-backup-timer /
# --no-maintenance-timer, or volume-layer backups — is skipped by the
# both-files-exist check, never force-installed (a MISSING pair gets an
# explicit install offer after this loop instead).
NEED_DAEMON_RELOAD=0
if command -v systemctl >/dev/null 2>&1; then
  for unit in fleet.service fleet-backup.service fleet-backup.timer fleet-maintenance.service fleet-maintenance.timer; do
    installed="/etc/systemd/system/$unit"
    shipped="$REPO_ROOT/deploy/$unit"
    shown="$LIVE_TREE/deploy/$unit" # where it is once this update is live
    [[ -f "$installed" && -f "$shipped" ]] || continue
    # Adopting a timer-pair unit must not add any restart: each oneshot runs
    # only when its timer fires it, and the step-5 daemon-reload is all systemd
    # needs to re-arm a rewritten timer's schedule — the same rule doctor.sh
    # applies. (Restarting the backup oneshot would even run a backup right now.)
    is_timer_unit=0
    case "$unit" in fleet-backup.*|fleet-maintenance.*) is_timer_unit=1 ;; esac
    # Migrate the pre-2111 shipped TimeoutStopSec=60s floor in place even when
    # --adopt-units is not set, so a 300s default FLEET_SHUTDOWN_GRACE_SECONDS
    # is never truncated by an un-adopted 60s unit stop timeout (an operator who
    # customized TimeoutStopSec= to any other value keeps theirs untouched).
    if [[ "$unit" == "fleet.service" && "$DRY_RUN" != "1" ]] && grep -q '^TimeoutStopSec=60s$' "$installed" 2>/dev/null; then
      if sed -i 's/^TimeoutStopSec=60s$/TimeoutStopSec=330s/' "$installed" 2>/dev/null; then
        ok "migrated $installed TimeoutStopSec=60s → 330s (matches 300s default drain grace)"
        NEED_DAEMON_RELOAD=1
      fi
    fi
    # Add KillMode=mixed to a unit that sets no KillMode=, even when
    # --adopt-units is not set: under systemd's default a leftover `podman`
    # child can hold the stop for twice TimeoutStopSec (deploy/fleet.service
    # says how). An operator's own KillMode= is kept.
    if [[ "$unit" == "fleet.service" && "$DRY_RUN" != "1" ]] \
      && grep -q '^TimeoutStopSec=' "$installed" 2>/dev/null \
      && ! grep -q '^KillMode=' "$installed" 2>/dev/null; then
      if sed -i 's/^TimeoutStopSec=.*$/&\nKillMode=mixed/' "$installed" 2>/dev/null; then
        ok "migrated $installed: added KillMode=mixed (a stop no longer waits for leftover child processes)"
        NEED_DAEMON_RELOAD=1
      fi
    fi
    # Migrate pre-subgroup fleet.service units in place even when --adopt-units is
    # not set, so DelegateSubgroup=supervisor reaches existing boxes on `fleet update --yes`
    # and per-sandbox cgroup v2 memory/cpu/pids caps are enforced after step 5's restart.
    if [[ "$unit" == "fleet.service" && "$DRY_RUN" != "1" ]] \
      && grep -q '^Delegate=yes$' "$installed" 2>/dev/null \
      && ! grep -q '^DelegateSubgroup=' "$installed" 2>/dev/null; then
      if sed -i 's/^Delegate=yes$/Delegate=yes\nDelegateSubgroup=supervisor/' "$installed" 2>/dev/null; then
        ok "migrated $installed: added DelegateSubgroup=supervisor under Delegate=yes"
        NEED_DAEMON_RELOAD=1
      fi
    fi
    # Byte-identical → nothing to do.
    cmp -s "$shipped" "$installed" && continue
    # Empty functional diff → only comments/whitespace changed; note it and move
    # on rather than raising a scary "a unit fix may not be live" on doc churn.
    funcdiff="$(diff -u --label "$installed (installed)" --label "$shipped (shipped)" \
      <(unit_functional_body "$installed") <(unit_functional_body "$shipped") 2>/dev/null || true)"
    if [[ -z "$funcdiff" ]]; then
      info "$unit differs from deploy/$unit only in comments/whitespace — no functional change, leaving as-is."
      continue
    fi

    warn "$unit differs functionally from the shipped deploy/$unit — a unit fix in this release may not be live."


    # Decide whether to adopt: --adopt-units adopts unattended; otherwise an
    # interactive TTY (and not --yes, which means "don't ask me") gets a y/N
    # prompt. Everything else falls through to the warn-only manual hint.
    do_adopt=0
    if [[ "$DRY_RUN" == "1" ]]; then
      info "[dry-run] would offer to adopt $shipped → $installed"
      show_unit_diff "$funcdiff"
    elif [[ "$ADOPT_UNITS" == "1" ]]; then
      do_adopt=1
    elif [[ -t 0 && "$ASSUME_YES" != "1" ]]; then
      show_unit_diff "$funcdiff"
      _then="restart in step 5"
      case "$unit" in
        fleet-backup.timer|fleet-maintenance.timer)     _then="no restart — the reload re-arms the timer" ;;
        fleet-backup.service|fleet-maintenance.service) _then="no restart — the next timer fire uses the new definition" ;;
      esac
      printf '%s?%s Adopt the shipped %s%s%s? %s(install, daemon-reload, %s) (y/N)%s ' \
        "$c_cyan" "$c_reset" "$c_bold" "$unit" "$c_reset" "$c_dim" "$_then" "$c_reset"
      read -r answer
      case "${answer,,}" in y|yes) do_adopt=1 ;; esac
    fi

    if [[ "$do_adopt" == "1" ]]; then
      if install -m 0644 "$shipped" "$installed" 2>/dev/null; then
        ok "adopted $shipped → $installed"
        NEED_DAEMON_RELOAD=1
      else
        die "could not install $shipped → $installed (need root? re-run with sudo, or adopt manually) — live unit left in place"
      fi
    else
      # Declined, non-interactive, or --yes: keep the actionable manual hint so
      # nothing is lost and the operator can adopt out of band.
      warn "  review: diff $installed $shown"
      if [[ "$is_timer_unit" == "1" ]]; then
        # No restart in this hint: the reload alone re-arms the timer, and
        # restarting the backup oneshot would run a backup immediately.
        warn "  adopt:  install -m 0644 $shown $installed && systemctl daemon-reload"
      else
        warn "  adopt:  install -m 0644 $shown $installed && systemctl daemon-reload && systemctl restart ${unit%.service}"
      fi
      warn "  or re-run: fleet update --adopt-units   (adopts every drifted unit)"
    fi
  done
  # ── Caddyfile drift (the fleet-managed TLS front) ──
  # bootstrap renders /etc/caddy/Caddyfile from scripts/lib/caddyfile.sh and
  # this script never rewrote it, so a routing fix in a new release (the /v1
  # API + inbound webhooks proxied to the Go backends instead of 404ing at the
  # web tier) did not reach an already-provisioned box on its own — the same
  # gap the unit loop above closes for deploy/*.service, and the same consent
  # rule: adopt under --adopt-units or an interactive yes, else hint. The
  # domain + ACME email are read back from the installed file so a rewrite
  # keeps them. A Caddyfile fleet did not write (no marker) is never touched.
  CADDYFILE="${FLEET_CADDYFILE:-/etc/caddy/Caddyfile}"
  if [[ -f "$CADDYFILE" ]] && caddyfile_is_managed "$CADDYFILE"; then
    caddy_domain="$(caddyfile_domain "$CADDYFILE")"
    if [[ -z "$caddy_domain" ]]; then
      warn "$CADDYFILE is fleet-managed but has no site block — rerun: sudo fleet bootstrap --enable-web --domain <fqdn>"
    else
      caddy_rendered="$(render_fleet_caddyfile "$caddy_domain" "$(caddyfile_acme_email "$CADDYFILE")" \
        "$(env_get FLEET_SERVER_ADDR "$backend_env_file")" "$(env_get FLEET_ORCHESTRATOR_ADDR "$backend_env_file")" \
        "$(caddy_web_upstream "$(env_get FLEET_WEB_ADDR "$backend_env_file")")")"
      caddy_diff="$(diff -u --label "$CADDYFILE (installed)" --label "scripts/lib/caddyfile.sh (shipped)" \
        <(caddyfile_functional_body "$CADDYFILE") <(printf '%s\n' "$caddy_rendered" | caddyfile_functional_body) 2>/dev/null || true)"
      if [[ -n "$caddy_diff" ]]; then
        warn "$CADDYFILE differs functionally from the layout this release ships — the /v1 API + inbound webhooks may not be routed to the Go backends (API clients get the web tier's 404)."
        do_adopt=0
        if [[ "$DRY_RUN" == "1" ]]; then
          info "[dry-run] would offer to rewrite $CADDYFILE for ${caddy_domain} from scripts/lib/caddyfile.sh (timestamped backup, caddy validate) and reload caddy"
          show_unit_diff "$caddy_diff"
        elif [[ "$ADOPT_UNITS" == "1" ]]; then
          do_adopt=1
        elif [[ -t 0 && "$ASSUME_YES" != "1" ]]; then
          show_unit_diff "$caddy_diff"
          printf '%s?%s Rewrite %s%s%s for %s from the shipped layout? %s(timestamped backup, caddy validate, systemctl reload caddy) (y/N)%s ' \
            "$c_cyan" "$c_reset" "$c_bold" "$CADDYFILE" "$c_reset" "$caddy_domain" "$c_dim" "$c_reset"
          read -r answer
          case "${answer,,}" in y|yes) do_adopt=1 ;; esac
        fi
        if [[ "$do_adopt" == "1" ]]; then
          caddy_backup="${CADDYFILE}.fleet-backup.$(date -u +%Y%m%dT%H%M%SZ)"
          if cp -p "$CADDYFILE" "$caddy_backup" 2>/dev/null && printf '%s\n' "$caddy_rendered" > "$CADDYFILE" 2>/dev/null; then
            if command -v caddy >/dev/null 2>&1 && ! caddy validate --adapter caddyfile --config "$CADDYFILE" >/dev/null 2>&1; then
              cp -p "$caddy_backup" "$CADDYFILE"
              warn "the rendered Caddyfile failed \`caddy validate\` — restored ${caddy_backup}; run: caddy validate --adapter caddyfile --config $CADDYFILE"
            else
              if systemctl is-active --quiet caddy.service 2>/dev/null; then
                systemctl reload caddy.service >/dev/null 2>&1 || systemctl restart caddy.service >/dev/null 2>&1 \
                  || warn "caddy reload failed — journalctl -u caddy -n 50"
              fi
              ok "rewrote $CADDYFILE for ${caddy_domain} (previous file: ${caddy_backup}); caddy reloaded — the /v1 API + webhooks now route to the Go backends"
            fi
          else
            warn "could not rewrite $CADDYFILE (need root?) — previous file left in place"
          fi
        elif [[ "$DRY_RUN" != "1" ]]; then
          warn "  review: diff $CADDYFILE <(bash -c '. $LIVE_TREE/scripts/lib/caddyfile.sh; render_fleet_caddyfile ${caddy_domain}')"
          warn "  adopt:  sudo fleet update --adopt-units   (or: sudo fleet doctor, which rewrites a drifted fleet-managed Caddyfile without asking)"
        fi
      fi
    fi
    # The front's other half: Caddy proxies the public API (/v1/*, /a2a,
    # /triggers/*, /webhooks/*) straight to the Go listeners, so the backends
    # need FLEET_TRUSTED_PROXIES naming it or every API caller looks like
    # Caddy's address (one shared rate-limit bucket; the IP allow/deny filter
    # judging Caddy). Browser traffic goes through the fleet web listener,
    # which calls the backends in-process with no X-Forwarded-For, so it keys
    # on 127.0.0.1 either way. bootstrap writes
    # 127.0.0.1,::1 with the Caddyfile; a box provisioned before it did has
    # none. Same consent rule as the Caddyfile above, and only when the key is
    # ABSENT — a value the operator set (even an empty one) is theirs — and
    # both upstreams are loopback: Caddy dials a listener moved to an interface
    # address from that interface, so then this only says what to set. The
    # step-5 restart (which dies loudly on failure) makes the process read it.
    if [[ -r "$backend_env_file" && "$(caddy_trusted_proxies_state "$backend_env_file")" == "unset" ]] \
        && ! caddy_upstreams_loopback "$(env_get FLEET_SERVER_ADDR "$backend_env_file")" "$(env_get FLEET_ORCHESTRATOR_ADDR "$backend_env_file")"; then
      warn "FLEET_TRUSTED_PROXIES is unset in ${backend_env_file}, and Caddy proxies to a non-loopback backend — it connects from this host's interface address, which update does not guess; nothing written."
      warn "  set it: sudo fleet config set-env FLEET_TRUSTED_PROXIES --value <address Caddy connects from>"
    elif [[ -r "$backend_env_file" && "$(caddy_trusted_proxies_state "$backend_env_file")" == "unset" ]]; then
      warn "FLEET_TRUSTED_PROXIES is unset in ${backend_env_file} behind the fleet-managed Caddy front — every API caller looks like 127.0.0.1 to the backends (shared rate limits; the IP allow/deny filter judges Caddy)."
      do_adopt=0
      if [[ "$DRY_RUN" == "1" ]]; then
        info "[dry-run] would offer to set FLEET_TRUSTED_PROXIES=${CADDY_TRUSTED_PROXIES} in ${backend_env_file} (applied by the step-5 restart)"
      elif [[ "$ADOPT_UNITS" == "1" ]]; then
        do_adopt=1
      elif [[ -t 0 && "$ASSUME_YES" != "1" ]]; then
        printf '%s?%s Set %sFLEET_TRUSTED_PROXIES=%s%s in %s? %s(Caddy is the loopback proxy in front of both backends; applied by the step-5 restart) (y/N)%s ' \
          "$c_cyan" "$c_reset" "$c_bold" "$CADDY_TRUSTED_PROXIES" "$c_reset" "$backend_env_file" "$c_dim" "$c_reset"
        read -r answer
        case "${answer,,}" in y|yes) do_adopt=1 ;; esac
      fi
      if [[ "$do_adopt" == "1" ]]; then
        if upsert_env_file "$backend_env_file" FLEET_TRUSTED_PROXIES "$CADDY_TRUSTED_PROXIES" 2>/dev/null \
            && [[ "$(caddy_trusted_proxies_state "$backend_env_file")" == "ok" ]]; then
          ok "set FLEET_TRUSTED_PROXIES=${CADDY_TRUSTED_PROXIES} in ${backend_env_file} — the backends read X-Forwarded-For from Caddy (and only from Caddy) after the restart"
        else
          warn "could not set FLEET_TRUSTED_PROXIES in ${backend_env_file} (need root?) — add: FLEET_TRUSTED_PROXIES=${CADDY_TRUSTED_PROXIES}"
        fi
      elif [[ "$DRY_RUN" != "1" ]]; then
        warn "  adopt:  sudo fleet update --adopt-units   (or: sudo fleet doctor, which adds it without asking; or: sudo fleet config set-env FLEET_TRUSTED_PROXIES --value ${CADDY_TRUSTED_PROXIES})"
      fi
    fi
  fi
fi

# ── offer to install missing scheduled-maintenance timer pairs ──────────────
# The drift loop above reconciles only units that are ALREADY installed; a box
# provisioned before the timers shipped (or with bootstrap's --no-*-timer
# opt-outs) has none, and until now the only path to them was copy-pasting the
# install hint out of `fleet doctor`. An interactive update asks once per
# missing pair, defaulting to No — an operator who backs up at the volume layer
# or prunes the container store another way is not misconfigured — and a
# non-interactive run just prints the one-liner. --no-timers (env
# FLEET_UPDATE_OFFER_TIMERS=0) silences both so a deliberate decline never
# nags. The install itself is `fleet timers install` — the binary this update
# just installed — so there is ONE install implementation, shared with the
# doctor hint, not a second copy here.
if command -v systemctl >/dev/null 2>&1 && [[ "$OFFER_TIMERS" != "0" ]]; then
  # The verified binary; the installed one (else PATH) in a dry run, which never
  # executes it anyway.
  fleet_bin="${NEW_FLEET:-${INSTALL_DIR:-/opt/fleet}/fleet}"
  [[ -x "$fleet_bin" ]] || fleet_bin="fleet"
  for _pair in \
    "backup|daily database dumps at 02:00|skip if you back up at the volume/hypervisor layer" \
    "maintenance|daily podman layer + build-cache prune at 03:30|skip if you prune the container store yourself"; do
    IFS='|' read -r _name _what _skip <<<"$_pair"
    # Only a fully-missing pair is offered: a half-installed or drifted pair
    # was already handled (or hinted about) by the drift loop above.
    if systemctl cat "fleet-${_name}.service" >/dev/null 2>&1 || systemctl cat "fleet-${_name}.timer" >/dev/null 2>&1; then
      continue
    fi
    if [[ "$DRY_RUN" == "1" ]]; then
      info "[dry-run] would offer to install + enable the fleet-${_name} service/timer pair (${_what}) via: fleet timers install --${_name}"
    elif [[ -t 0 && "$ASSUME_YES" != "1" ]]; then
      printf '%s?%s Install + enable %sfleet-%s.timer%s? %s(%s; %s) (y/N)%s ' \
        "$c_cyan" "$c_reset" "$c_bold" "$_name" "$c_reset" "$c_dim" "$_what" "$_skip" "$c_reset"
      read -r answer
      case "${answer,,}" in
        y|yes)
          if "$fleet_bin" timers install "--${_name}" --src "$REPO_ROOT"; then
            ok "fleet-${_name}.timer installed + enabled (${_what})"
          else
            warn "could not install the fleet-${_name} pair — try by hand: sudo fleet timers install --${_name}"
          fi
          ;;
        *) info "skipped — install later with: sudo fleet timers install --${_name} (or silence this offer: fleet update --no-timers)" ;;
      esac
    else
      info "no fleet-${_name}.timer on this box (${_what}) — install with: sudo fleet timers install --${_name} (${_skip}; --no-timers silences this)"
    fi
  done
fi

# ── 5. restart the service (services self-migrate on start) ────────────────
step "5/5  Restarting the ${SERVICE_NAME} service onto the new binary"
info "application migrations run inside each service on start — update.sh runs none."
# Reload systemd once if we adopted any unit above, so the restarts below run the
# freshly-installed unit rather than the cached old definition.
if [[ "$NEED_DAEMON_RELOAD" == "1" ]] && command -v systemctl >/dev/null 2>&1; then
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] would run: systemctl daemon-reload (to load what was adopted)"
  elif systemctl daemon-reload 2>/dev/null; then
    ok "systemctl daemon-reload — what was adopted is now live"
  else
    warn "systemctl daemon-reload failed (need root?) — run it before the restart, or the old unit stays cached"
  fi
fi
INSTALL_STATE=none   # none | swapped (not restarted) | restarted
TREE_FAILED=0
# install_operator_tree — once the new binary is the live one, its scripts,
# units and generic bundle replace FLEET_DEPLOY_ROOT in one rename. Never
# before: after a rollback the box keeps the scripts of the release it runs.
# Written by the live binary itself, from its own embedded copy.
install_operator_tree() {
  [[ "$CARRIES_TREE" == "1" ]] || return 0
  if "$INSTALL_DIR/fleet" extract-deploy "$FLEET_DEPLOY_ROOT" >/dev/null; then
    ok "operator scripts + units of ${RELEASE_TAG} installed at ${FLEET_DEPLOY_ROOT}"
  else
    TREE_FAILED=1
    warn "could not install ${RELEASE_TAG}'s operator scripts at ${FLEET_DEPLOY_ROOT} (above) — fix that, then run: sudo ${INSTALL_DIR}/fleet extract-deploy ${FLEET_DEPLOY_ROOT}"
  fi
}
# before_install — from here on a terminal that closes does not stop the update:
# `release install` finishes, and so does what belongs to it. The rest of the
# output goes to a file then.
before_install() { trap 'exec >>"$STATE_DIR/update.log" 2>&1' HUP; }
# bundle_handed RC — `release install` ended with RC. Killed, it left the record:
# on_exit then puts the bundle back, unless the new binary is live already.
bundle_handed() { [[ "$1" -ge 128 ]] || BUNDLE_HANDED=1; }
# artifact_swap_only WHY — install the verified binary with an atomic swap but
# no restart (no systemd here, or no unit): the supervisor that runs fleet is
# the operator's, so is the restart. Never reported as a finished update.
artifact_swap_only() {
  local record=(${BUNDLE_RECORD:+--bundle-record "$BUNDLE_RECORD"}) rc=0
  before_install
  "$NEW_FLEET" release install --tag "$RELEASE_TAG" --dir "$RELEASE_DIR" \
    --install-dir "$INSTALL_DIR" --service "$SERVICE_NAME" --no-restart "${record[@]}" || rc=$?
  bundle_handed "$rc"
  if [[ "$rc" == 0 ]]; then
    INSTALL_STATE=swapped
    install_operator_tree
    warn "$1 — ${RELEASE_TAG} is installed at ${INSTALL_DIR}/fleet but NOT running: restart fleet with your supervisor now."
    warn "  if it does not come up: sudo fleet release rollback --install-dir ${INSTALL_DIR} --no-restart, then restart it again"
    warn "  (if ${RELEASE_TAG} migrated the database, that rollback refuses and says how: stop fleet, fleet migrate down --to <version> with this binary, then the rollback)"
  else
    die "could not install ${RELEASE_TAG} into ${INSTALL_DIR} (above) — the previous binary is unchanged"
  fi
}
if [[ "$DRY_RUN" != "1" ]] && { ! command -v systemctl >/dev/null 2>&1 || ! systemctl cat "${SERVICE_NAME}.service" >/dev/null 2>&1; }; then
  if command -v systemctl >/dev/null 2>&1; then
    artifact_swap_only "${SERVICE_NAME}.service is not installed"
  else
    artifact_swap_only "no systemd on this box"
  fi
elif ! command -v systemctl >/dev/null 2>&1; then
  if [[ "$DRY_RUN" == "1" ]]; then
    info "[dry-run] no systemd: would install ${RELEASE_TAG:-<release>} with an atomic swap and NO restart (fleet release install --no-restart) — you restart fleet with your supervisor"
  else
    warn "systemctl not found — restart ${SERVICE_NAME} manually (no systemd on this box)."
  fi
elif [[ "$DRY_RUN" == "1" ]]; then
  if [[ -f /etc/systemd/system/fleet-web.service ]] || systemctl cat fleet-web.service >/dev/null 2>&1; then
    info "[dry-run] would retire the Next.js web tier (ADR-0091): stop + disable fleet-web, remove its unit, drop-in, start shim and /opt/fleet/web — fleet serves the web UI on 127.0.0.1:3000 itself"
  fi
  if ! systemctl cat "${SERVICE_NAME}.service" >/dev/null 2>&1; then
    info "[dry-run] ${SERVICE_NAME}.service is not installed: would install ${RELEASE_TAG:-<release>} with an atomic swap and NO restart (fleet release install --no-restart) — you restart fleet with your supervisor; the run would not report it as running"
  else
    info "[dry-run] would run: fleet release install --tag ${RELEASE_TAG:-<release>} — re-verify the staged files, swap the binary in atomically (the running one kept as fleet.prev), stop ${SERVICE_NAME}, clear the update drain marker, start it (it migrates on start), wait for $(fleet_release_health_url "$(env_get FLEET_SERVER_ADDR "$backend_env_file")" "$(env_get FLEET_TLS_MODE "$backend_env_file")"), and roll back to fleet.prev automatically if it is not ready"
  fi
elif ! systemctl cat "${SERVICE_NAME}.service" >/dev/null 2>&1; then
  warn "${SERVICE_NAME}.service is not installed — start fleet manually or run scripts/bootstrap.sh --enable-service."
else
  # The web UI is served by the fleet binary now (ADR-0091), on the port the
  # retired Next.js unit held (127.0.0.1:3000), so that unit must be gone
  # before fleet restarts or the new listener cannot bind.
  # Stopped and disabled here, removed only once fleet is back up: if the new
  # binary fails to start, the old tier's files are still there to restore.
  # update.sh has no rollback of the binary, so on a failure the old tier is
  # NOT restarted (it would hold :3000 against the new fleet, which systemd
  # keeps retrying); it stays stopped with its files intact, and the run stops.
  if [[ "$FORCE_UPDATE" != "1" ]]; then
    if ! _active_summary="$(fleet_wait_for_idle "$backend_env_file" "$WAIT_SECONDS" "${FLEET_UPDATE_POLL_SECONDS:-5}")"; then
      die "refusing to restart ${SERVICE_NAME} while work is still in flight after waiting ${WAIT_SECONDS}s (${_active_summary}) — retry once idle or pass --force"
    fi
  fi
  fleet_stop_web_tier || true
  _install_rc=0
  # The drain marker fleet_wait_for_idle left on disk fences the OLD process
  # until it exits, and must be gone before the NEW one starts: fleet reads it
  # at every /readyz and on every task claim, so a process started under it
  # answers 503 "draining" and claims nothing (v2026.11.07.21: every non
  # --force update failed its readiness gate and rolled back). So: stop, clear
  # the marker, start — never a plain restart while it is held.
  # (scripts/update_drain_order_test.go pins this order.)
  #
  # Swap + restart + readiness gate + automatic rollback, in one verb of the
  # VERIFIED new binary, which re-verifies the staged files before it trusts
  # them. Its exit codes: 0 live and ready; 4 rolled back to the previous
  # binary (any migration the new one applied undone first); 7 / 10 NOT rolled
  # back — those migrations could not be undone and the previous binary
  # refuses a newer schema, so the new binary was kept and restarted (7 ready,
  # 10 not ready); 11 the release was already live and did not come up with the
  # new client bundle, which was put back; 8 refused before changing anything
  # (the previous binary still runs); 5 anything else (docs/RELEASE-ARTIFACTS.md). The drain is handed
  # to it (the marker's path and this run's owner token): it stops the old
  # process, removes the marker, and only then starts the new binary — and
  # does the same for the previous binary if it has to roll back.
  _record=(${BUNDLE_RECORD:+--bundle-record "$BUNDLE_RECORD"})
  before_install
  FLEET_UPDATE_DRAIN_FILE="$(fleet_drain_file "$backend_env_file")" \
  FLEET_DRAIN_OWNER_TOKEN="$FLEET_DRAIN_OWNER_TOKEN" \
  "$NEW_FLEET" release install --tag "$RELEASE_TAG" --dir "$RELEASE_DIR" \
    --install-dir "$INSTALL_DIR" --service "$SERVICE_NAME" \
    --server-addr "$(env_get FLEET_SERVER_ADDR "$backend_env_file")" \
    --health-timeout "${FLEET_HEALTH_TIMEOUT:-90}s" "${_record[@]}" || _install_rc=$?
  bundle_handed "$_install_rc"
  fleet_clear_drain "$backend_env_file"
  if [[ "$_install_rc" == "0" ]]; then
    INSTALL_STATE=restarted
    install_operator_tree
    ok "${SERVICE_NAME} is active${RELEASE_TAG:+ and ready on ${RELEASE_TAG}}"
    fleet_remove_web_tier "$STARTED_FROM" || true
    # The restart ended the old process's sandbox containers, so a superseded
    # release image step 3 could not remove (in use then) may be free now.
    # Same rules as there: the current release ref, the tag, a custom
    # build's base and the manifest's prebuilt sandbox.image (the image fleet
    # just restarted with) are protected, nothing is forced, a refusal stays listed.
    if [[ -f "$SANDBOX_RECLAIM_FILE" ]] && command -v podman >/dev/null 2>&1; then
      # The digest file names the image fleet runs only on the published path;
      # on a custom build it is a leftover, and the base is protected instead
      # (a base that moved on must be reclaimable even when it equals it).
      sandbox_current=""
      if [[ "$sandbox_published" == "1" && -z "$sandbox_image_ref" && -f "$SANDBOX_DIGEST_FILE" ]]; then
        sandbox_current="$(tr -d '[:space:]' < "$SANDBOX_DIGEST_FILE")"
      fi
      # The tag is what fleet runs only when the sandbox resolves through it
      # (the release or custom-build path). With a prebuilt sandbox.image the
      # tag is a leftover too, and protecting it would pin a superseded release
      # that shares its image ID on the list forever.
      sandbox_current_tag=""
      [[ -z "$sandbox_image_ref" ]] && sandbox_current_tag="$ref_now"
      fleet_sandbox_reclaim_release_images "$SANDBOX_RECLAIM_FILE" "" "$sandbox_current" "$sandbox_current_tag" "$sandbox_base" "$sandbox_image_ref"
    fi
  else
    # 7 / 10: the new binary stays (it serves the web UI itself), so the old
    # web tier must stay stopped; every other outcome leaves the previous
    # binary in place, which the old tier fronted.
    if [[ "$FLEET_WEB_TIER_STOPPED" == "1" && "$_install_rc" != "7" && "$_install_rc" != "10" ]]; then
      warn "the old web tier (fleet-web) was stopped but NOT removed; with fleet back on the previous binary, restore it with: sudo systemctl enable --now fleet-web"
    fi
    # 7 / 10 keep the new binary live, so its scripts belong with it.
    if [[ "$_install_rc" == "7" || "$_install_rc" == "10" ]]; then install_operator_tree; fi
    case "$_install_rc" in
      4)
        die "${RELEASE_TAG} did not become ready, so ${SERVICE_NAME} was rolled back to the previous binary (now live again, with any database migration ${RELEASE_TAG} applied undone, and on the client bundle it ran before unless a line above says otherwise; the failed one is ${INSTALL_DIR}/fleet.failed) — journalctl -u ${SERVICE_NAME} -n 100"
        ;;
      7)
        die "${RELEASE_TAG} failed its first readiness check and was NOT rolled back: the rollback could not take the database back to the schema the previous binary runs on (above), and that binary refuses a newer one. ${SERVICE_NAME} was restarted on ${RELEASE_TAG} and is ready now — journalctl -u ${SERVICE_NAME} -n 100; docs/RELEASE-ARTIFACTS.md (Roll back)"
        ;;
      10)
        die "${RELEASE_TAG} did not become ready and was NOT rolled back: the rollback could not take the database back to the schema the previous binary runs on (above), and that binary refuses a newer one. ${SERVICE_NAME} stays on ${RELEASE_TAG}, which is still not ready — journalctl -u ${SERVICE_NAME} -n 100; docs/RELEASE-ARTIFACTS.md (Roll back)"
        ;;
      11)
        die "${RELEASE_TAG} did not become ready with the client bundle this update pulled, so ${CLIENT_DIR} was put back and ${SERVICE_NAME} runs on it again — journalctl -u ${SERVICE_NAME} -n 100"
        ;;
      8)
        die "the install of ${RELEASE_TAG} was refused before anything changed (above): ${SERVICE_NAME} still runs the binary it ran before"
        ;;
    esac
    die "${SERVICE_NAME} did not come back up — journalctl -u ${SERVICE_NAME} -n 50"
  fi

fi

say
# Reported before the dry-run early exit below: --dry-run is what a cautious
# operator runs FIRST, and "is my bundle actually current?" is exactly the
# question it should answer. Printing this only on a real run would hide the
# finding from the run most likely to be looking for it.
report_bundle_state() {
  if [[ "$BUNDLE_STALE" == "1" ]]; then
    warn "the client-config bundle did NOT advance: ${BUNDLE_STALE_WHY}."
    warn "  fleet is new, your bundle is not — connector names/descriptions, personas, protocols and"
    warn "  the MCP catalog all come from the bundle, so the UI will still show the old ones."
    warn "  Inspect: git -C ${CLIENT_DIR} status -sb"
    warn "  If it is on the wrong branch, put it back on the default and re-run: sudo fleet update"
    say
  elif [[ -n "${bundle_sha_after:-}" ]]; then
    if [[ -n "$bundle_sha_before" && "$bundle_sha_before" != "${bundle_sha_after:-}" ]]; then
      say "  ${c_green}✓${c_reset} bundle ${CLIENT_DIR} updated ${bundle_sha_before:0:12} → ${bundle_sha_after:0:12}"
    else
      say "  ${c_dim}» bundle ${CLIENT_DIR} already current at ${bundle_sha_after:0:12}${c_reset}"
    fi
    say
  fi
}
if [[ "$DRY_RUN" == "1" ]]; then
  report_bundle_state
fi
# A dry run must not sign off with the same green "installed" banner a
# real run prints — it installed nothing, and a box the plan would stop has
# reported a blocker above. Saying so here is the difference between
# a plan and a claim.
if [[ "$DRY_RUN" == "1" ]]; then
  if [[ "$DRY_RUN_BLOCKED" == "1" ]]; then
    printf '%s═══════════════════════════════════════════════%s\n' "$c_yellow" "$c_reset"
    printf '%s ! dry run: plan printed, and a BLOCKER above would stop the real run%s\n' "$c_bold" "$c_reset"
    printf '%s═══════════════════════════════════════════════%s\n' "$c_yellow" "$c_reset"
  else
    printf '%s═══════════════════════════════════════════════%s\n' "$c_dim" "$c_reset"
    printf '%s » dry run: plan only — nothing was built, installed or restarted%s\n' "$c_bold" "$c_reset"
    printf '%s═══════════════════════════════════════════════%s\n' "$c_dim" "$c_reset"
  fi
  say
  exit 0
fi
printf '%s═══════════════════════════════════════════════%s\n' "$c_green" "$c_reset"
if [[ "$INSTALL_STATE" == "swapped" ]]; then
  printf '%s ! fleet %s installed (signed release, verified) — NOT restarted: restart it with your supervisor%s\n' "$c_bold" "$RELEASE_TAG" "$c_reset"
elif [[ "$INSTALL_STATE" != "restarted" ]]; then
  die "${RELEASE_TAG} was verified but not installed — see the warnings above"
else
  printf '%s ✓ fleet %s installed (signed release, verified) and ready%s\n' "$c_bold" "$RELEASE_TAG" "$c_reset"
fi
printf '%s═══════════════════════════════════════════════%s\n' "$c_green" "$c_reset"
say
# The banner above reports FLEET's sha. A deployment is fleet + its bundle, and
# connector copy, personas, protocols and the MCP catalog all live in the
# bundle — so an update that advanced fleet while the bundle stood still is a
# half-update, and saying "✓ fleet updated" alone is how that goes unnoticed.
report_bundle_state
if [[ "$TREE_FAILED" == "0" && "$CARRIES_TREE" == "1" ]]; then
  fleet_legacy_src_report "$backend_env_file" "$INSTALL_DIR/src" "$STARTED_FROM"
fi
say "  Health:    ${c_dim}fleet status${c_reset}"
say "  Logs:      ${c_dim}journalctl -u ${SERVICE_NAME} -n 50${c_reset}"
say "  Roll back: ${c_dim}sudo fleet release rollback${c_reset}   (swaps ${INSTALL_DIR}/fleet.prev back in, restarts, waits for /readyz)"
if [[ "$TREE_FAILED" == "1" ]]; then
  die "fleet ${RELEASE_TAG} is live, but its operator scripts could not be installed at ${FLEET_DEPLOY_ROOT} (see above)"
fi
if [[ "$BUNDLE_PULL_FAILED" == "1" ]]; then
  say
  warn "exiting ${BUNDLE_PULL_FAILED_EXIT}: fleet ${RELEASE_TAG} is live, but its client bundle did not advance (see above)."
  exit "$BUNDLE_PULL_FAILED_EXIT"
fi
