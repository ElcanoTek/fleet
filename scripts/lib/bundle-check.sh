# shellcheck shell=bash
# scripts/lib/bundle-check.sh — ask a release binary whether it starts with a
# client bundle, for the bundle as it is on disk and for a commit that is not
# there yet (ADR-0140).
#
# Sourced by update.sh and bootstrap.sh, after retired-bundle.sh. The checks
# are read-only: no network, no database, nothing from the bundle runs. The
# running service re-reads the live folder, so a commit is checked in a private
# copy and never by moving the checkout.
#
# A commit is held, and an update refused, only on a certain no. Where the
# check cannot know (it did not run, the service's variables are not known, an
# LLM provider may be in the admin UI) the caller warns and goes on.
#
# The caller sets FLEET_BUNDLE_CHECK_BIN (the release asked), and may set
# FLEET_BUNDLE_CHECK_ENV (the service's env file) and FLEET_BUNDLE_CHECK_SERVICE.

# fleet_bundle_starts DIR [PLACE] — would the service start with the bundle in
# DIR? With PLACE, DIR is a private copy, asked about as if it were there: its
# symlinks, and paths that lead into or out of the bundle, count as they would in
# PLACE (the links of the copy are rewritten). Returns 0 yes (or the binary
# predates the check); 1 no, for certain; 2 not known; 3 only its LLM providers
# cannot be built, which one configured in the admin UI may make up for.
# FLEET_BUNDLE_WHY holds the reasons, with DIR shown as PLACE.
fleet_bundle_starts() {
  local dir="$1" place="${2:-}" out rc=0
  FLEET_BUNDLE_WHY=""
  out="$(env ${FLEET_BUNDLE_CHECK_ENV:+FLEET_ENV_FILE="$FLEET_BUNDLE_CHECK_ENV"} \
    FLEET_SERVICE_NAME="${FLEET_BUNDLE_CHECK_SERVICE:-fleet}" \
    "$FLEET_BUNDLE_CHECK_BIN" validate-config --boot-bundle --bundle-path "$dir" ${place:+--in-place-of "$place"} 2>&1)" || rc=$?
  FLEET_BUNDLE_WHY="${out//"$dir"/"${place:-$dir}"}"
  case "$rc" in
    0) return 0 ;;
    8) return 1 ;;
    9) return 3 ;;
    10) return 2 ;;
  esac
  if [[ "$rc" == 2 && "$out" == *"flag provided but not defined: -boot-bundle"* ]]; then
    printf '! %s predates the client bundle check (no --boot-bundle) — skipping it\n' "$FLEET_BUNDLE_CHECK_BIN" >&2
    FLEET_BUNDLE_WHY=""
    return 0
  fi
  FLEET_BUNDLE_WHY="the check itself failed (exit ${rc}): ${FLEET_BUNDLE_WHY}"
  return 2
}

# fleet_bundle_recurses DIR — does git move the submodules with the checkout?
fleet_bundle_recurses() {
  [[ "$(git -C "$1" config --type=bool --get submodule.recurse 2>/dev/null || true)" == "true" ]]
}

# fleet_bundle_state DIR — the commits checked out: the checkout's, and every
# submodule's.
fleet_bundle_state() {
  git -C "$1" rev-parse HEAD 2>/dev/null || true
  [[ ! -e "$1/.gitmodules" ]] || git -C "$1" submodule status --recursive 2>/dev/null || true
}

# fleet_bundle_fetched DIR — the commit `git pull` would merge after the
# `git fetch` that just ran, empty when that is not one commit (detached HEAD, no
# upstream): then git pull has the message.
fleet_bundle_fetched() {
  local file
  git -C "$1" rev-parse --verify --quiet HEAD >/dev/null || return 0
  file="$(git -C "$1" rev-parse --git-path FETCH_HEAD)" || return 0
  [[ "$file" == /* ]] || file="$1/$file"
  awk -F'\t' '$2 != "not-for-merge" { n++; c = $1 } END { if (n == 1) print c }' "$file" 2>/dev/null || true
}

# fleet_bundle_advance DIR COMMIT — the second half of `git pull --ff-only`, on a
# commit that is already fetched: the merge, then the submodules when
# submodule.recurse asks for them. Unlike git pull it never replaces an ignored
# file with one the commit brings, and never stashes a local edit that is in the
# way (merge.autoStash, rebase.autoStash): git refuses instead, and says so.
# The reflog names fleet: that tells the move from a person's pull.
# Returns 1 when nothing moved, 2 when the submodules did not follow.
fleet_bundle_advance() {
  GIT_REFLOG_ACTION="fleet update" git -C "$1" merge --ff-only --no-autostash --no-overwrite-ignore "$2" || return 1
  fleet_bundle_recurses "$1" || return 0
  git -C "$1" submodule update --recursive --checkout || return 2
}

# fleet_bundle_stage SRC COMMIT DST [RECURSE] — make DST what SRC would be with
# COMMIT checked out, untracked files and local edits included, and with RECURSE=1
# its submodules at the commits it names. Nothing under SRC is written: git works
# on a copy of the index. Returns 1 when the copy cannot be made; 2 when git would
# refuse the move (a local edit or an untracked file in the way); 3 the same for a
# submodule, with FLEET_BUNDLE_WHY.
fleet_bundle_stage() {
  local src="$1" commit="$2" dst="$3" recurse="${4:-0}" gitdir rc sub to
  gitdir="$(git -c safe.directory="$src" -C "$src" rev-parse --absolute-git-dir)" || return 1
  rm -rf "$dst" "$dst.index"
  mkdir -p "$dst" || return 1
  # tar's 1 is a file that changed or went while it was read (a log, an editor).
  rc="$(set +o pipefail; { tar -C "$src" --exclude=.git -cf - . && echo 0 >&3 || echo $? >&3; } 3>"$dst.tar" | tar -C "$dst" -xf - || echo 9; cat "$dst.tar")"
  rm -f "$dst.tar"
  [[ "$rc" == 0 || "$rc" == 1 ]] || return 1
  if [[ -f "$gitdir/index" ]]; then cp "$gitdir/index" "$dst.index" || return 1; fi
  local g=(--git-dir="$gitdir" --work-tree="$dst" -c core.hooksPath=/dev/null -c core.fsmonitor=false -c submodule.recurse=false)
  (
    export GIT_INDEX_FILE="$dst.index"
    cd "$dst" || exit 1
    git "${g[@]}" update-index -q --refresh >/dev/null 2>&1 || true # the copies are new files to it
    git "${g[@]}" read-tree -m -u HEAD "$commit" >/dev/null 2>&1 || exit 2
  ) || { rc=$?; rm -f "$dst.index"; return "$rc"; }
  rm -f "$dst.index"
  [[ "$recurse" == 1 ]] || return 0
  while IFS=$'\t' read -r -d '' to sub; do
    [[ "$to" == "160000 "* && -e "$src/$sub/.git" ]] || continue
    to="${to##* }"
    rc=0
    # A commit that is not here yet is fetched by the real move.
    git -c safe.directory="$src/$sub" -C "$src/$sub" cat-file -e "$to^{commit}" 2>/dev/null || return 1
    fleet_bundle_stage "$src/$sub" "$to" "$dst/$sub" 1 || rc=$?
    case "$rc" in
      0) ;;
      2) FLEET_BUNDLE_WHY="git cannot move its submodule ${sub} to ${to:0:12}: a local edit, or a file git does not track, is in the way (git -C ${src}/${sub} status --ignored)"; return 3 ;;
      *) return "$rc" ;;
    esac
  done < <(git --git-dir="$gitdir" ls-tree -r -z --full-tree "$commit")
}

# fleet_bundle_vet SRC COMMIT TMP — may the checkout at SRC move to COMMIT?
# TMP is a private directory. Returns 0 yes — or git will refuse the move
# itself, with its own message; 1 no, this release does not start with it; 2 not
# known; 3 no, a submodule cannot follow. FLEET_BUNDLE_WHY has the reason.
# FLEET_BUNDLE_NEW_GAP is 1 when COMMIT is the one that takes its LLM providers
# out of the files.
fleet_bundle_vet() {
  local src="$1" commit="$2" stage rc=0 scan=0 recurse=0 retired why
  FLEET_BUNDLE_WHY=""
  # shellcheck disable=SC2034 # read by update.sh
  FLEET_BUNDLE_NEW_GAP=0
  stage="$(cd "$3" && pwd -P)/bundle" # as the check names it
  if fleet_bundle_recurses "$src"; then recurse=1; fi
  fleet_bundle_stage "$src" "$commit" "$stage" "$recurse" || rc=$?
  case "$rc" in
    0) ;;
    2) rm -rf "$stage"; return 0 ;;
    3) rm -rf "$stage"; return 3 ;;
    *)
      rm -rf "$stage"
      FLEET_BUNDLE_WHY="it could not be laid out in $3 to check it (disk full? a submodule commit that is not fetched?)"
      return 2 ;;
  esac
  rc=0
  fleet_bundle_starts "$stage" "$src" || rc=$?
  # After it: the manifest may be a symlink, which leads to the right file now. A
  # scan that fails says nothing for certain; the load above did.
  retired="$(fleet_retired_bundles_check "$FLEET_BUNDLE_CHECK_BIN" "$stage" 2>&1)" || scan=$?
  rm -rf "$stage"
  if [[ "$scan" == 1 ]]; then
    FLEET_BUNDLE_WHY="${retired//"$stage"/"$src"}"
    return 1
  fi
  if [[ "$rc" == 3 ]]; then
    why="$FLEET_BUNDLE_WHY"
    rc=0
    fleet_bundle_starts "$src" || rc=$?
    # shellcheck disable=SC2034 # read by update.sh
    [[ "$rc" == 3 ]] || FLEET_BUNDLE_NEW_GAP=1
    FLEET_BUNDLE_WHY="$why"
    return 0
  fi
  return "$rc"
}
