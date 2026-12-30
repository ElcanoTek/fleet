# shellcheck shell=bash
# scripts/lib/bundle-check.sh — ask a release binary whether it starts with a
# client bundle, for the bundle as it is on disk and for a commit that is not
# there yet (ADR-0139).
#
# Sourced by update.sh and bootstrap.sh, after retired-bundle.sh. The checks
# are read-only: no network, no database, nothing from the bundle runs. The
# running service re-reads the live folder, so a commit is checked in a private
# copy and never by moving the checkout.
#
# The caller sets FLEET_BUNDLE_CHECK_BIN (the release asked), and may set
# FLEET_BUNDLE_CHECK_ENV (the service's env file) and FLEET_BUNDLE_CHECK_SERVICE.

# fleet_bundle_starts DIR [SHOWN] — would the service start with the bundle in
# DIR? Returns 0 yes (or the binary predates the check); 1 no; 2 the check
# could not run; 3 only its LLM providers cannot be built, which one configured
# in the admin UI may make up for. FLEET_BUNDLE_WHY holds the reasons, with DIR
# shown as SHOWN.
fleet_bundle_starts() {
  local dir="$1" shown="${2:-$1}" out rc=0
  FLEET_BUNDLE_WHY=""
  out="$(env ${FLEET_BUNDLE_CHECK_ENV:+FLEET_ENV_FILE="$FLEET_BUNDLE_CHECK_ENV"} \
    FLEET_SERVICE_NAME="${FLEET_BUNDLE_CHECK_SERVICE:-fleet}" \
    "$FLEET_BUNDLE_CHECK_BIN" validate-config --boot-bundle --bundle-path "$dir" 2>&1)" || rc=$?
  FLEET_BUNDLE_WHY="${out//"$dir"/"$shown"}"
  case "$rc" in
    0) return 0 ;;
    8) return 1 ;;
    9) return 3 ;;
  esac
  if [[ "$rc" == 2 && "$out" == *"flag provided but not defined: -boot-bundle"* ]]; then
    printf '! %s predates the client bundle check (no --boot-bundle) — skipping it\n' "$FLEET_BUNDLE_CHECK_BIN" >&2
    FLEET_BUNDLE_WHY=""
    return 0
  fi
  FLEET_BUNDLE_WHY="the check itself failed (exit ${rc}): ${FLEET_BUNDLE_WHY}"
  return 2
}

# fleet_bundle_stage SRC COMMIT DST — make DST what SRC would be with COMMIT
# checked out, untracked files and local edits included. Nothing under SRC is
# written: git works on a copy of the index. Returns 1 when the copy cannot be
# made, 2 when git would refuse the move (a local edit in the way).
fleet_bundle_stage() {
  local src="$1" commit="$2" dst="$3" gitdir
  gitdir="$(git -C "$src" rev-parse --absolute-git-dir)" || return 1
  rm -rf "$dst" "$dst.index"
  mkdir -p "$dst" || return 1
  tar -C "$src" --exclude=./.git -cf - . | tar -C "$dst" -xf - || return 1
  if [[ -f "$gitdir/index" ]]; then cp "$gitdir/index" "$dst.index" || return 1; fi
  local -x GIT_INDEX_FILE="$dst.index"
  local g=(-C "$dst" --git-dir="$gitdir" --work-tree="$dst" -c core.hooksPath=/dev/null -c core.fsmonitor=false)
  git "${g[@]}" update-index -q --refresh >/dev/null 2>&1 || true # the copies are new files to it
  git "${g[@]}" read-tree -m -u HEAD "$commit" >/dev/null 2>&1 || return 2
}

# fleet_bundle_vet SRC COMMIT TMP — may the checkout at SRC move to COMMIT?
# TMP is a private directory. Returns 0 yes — or git will refuse the move
# itself, with its own message; 1 no, FLEET_BUNDLE_WHY says why.
fleet_bundle_vet() {
  local src="$1" commit="$2" stage="$3/bundle" rc=0 ok=1
  fleet_bundle_stage "$src" "$commit" "$stage" || rc=$?
  case "$rc" in
    0) ;;
    2) rm -rf "$stage" "$stage.index"; return 0 ;;
    *)
      rm -rf "$stage" "$stage.index"
      FLEET_BUNDLE_WHY="it could not be copied to $3 to check it (disk full?)"
      return 1 ;;
  esac
  local retired
  if ! retired="$(fleet_retired_bundles_check "$FLEET_BUNDLE_CHECK_BIN" "$stage" 2>&1)"; then
    FLEET_BUNDLE_WHY="${retired//"$stage"/"$src"}"
    ok=0
  else
    rc=0
    fleet_bundle_starts "$stage" "$src" || rc=$?
    case "$rc" in
      0) ;;
      3)
        # Not a regression when the bundle in place has the same gap: the
        # service runs on it.
        local why="$FLEET_BUNDLE_WHY"
        rc=0
        fleet_bundle_starts "$src" || rc=$?
        [[ "$rc" == 3 ]] || ok=0
        FLEET_BUNDLE_WHY="$why" ;;
      *) ok=0 ;;
    esac
  fi
  rm -rf "$stage" "$stage.index"
  [[ "$ok" == 1 ]]
}
