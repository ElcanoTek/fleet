#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# install.sh — public one-line installer for fleet. Design note: docs/INSTALLER.md.
#
#   curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
#
# Downloads the newest signed fleet release (or --tag's), verifies it, unpacks
# the scripts it carries and hands off to its scripts/bootstrap.sh. No git
# clone: a box holds the signed binary and the files extracted from it, never
# fleet's source (ADR-0132). With no arguments on a terminal, bootstrap prompts
# for the service / web / domain / key choices. Any arguments are passed
# straight through and bootstrap runs non-interactively on them:
#
#   curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
#     | sudo bash -s -- --postgres=local --enable-web --domain fleet.example.com \
#         --client-config https://github.com/ElcanoTek/example-config.git
#
# --dry-run changes nothing on the host: it downloads and verifies the same
# release into a temporary directory and runs its bootstrap's own dry run.
# Re-running on an installed box re-runs bootstrap (which is idempotent) from
# the newest release. Everything lives inside functions, and the call on the
# last line is wrapped in { …; } so a truncated download is a syntax error
# rather than a partial run.
set -euo pipefail
# Paths to remove on exit (a dry run's download, a scratch file). One global list and
# one trap, so no step can drop another step's cleanup by resetting the trap.
CLEANUP=()
trap 'rm -rf "${CLEANUP[@]}"' EXIT

# Who may sign a release, and the one cosign build that checks it. This script
# runs before anything of fleet is on the box, so it carries its own copy of
# what scripts/lib/release.sh and internal/release/cosign.lock pin;
# scripts/install_sh_test.go fails when they differ, and
# scripts/update-pins.sh moves both cosign pins together.
RELEASE_REPO="ElcanoTek/fleet"
RELEASE_IDENTITY="https://github.com/ElcanoTek/fleet/.github/workflows/release.yml@refs/heads/main"
RELEASE_ISSUER="https://token.actions.githubusercontent.com"
COSIGN_VERSION="v3.1.4"
COSIGN_SHA256_AMD64="424e2c97d0b45fd7a6b608a87f090f35633f4c23ece5f092d48bba11aaf4bbfa"
COSIGN_SHA256_ARM64="ade83b7aac62e131cacfe96d958948b2150cc9efec46a570a2649b8e27dedad2"

usage() {
  cat <<EOF
Usage: curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash [-s -- BOOTSTRAP_FLAGS...]

Downloads and verifies the newest signed fleet release, then runs its
bootstrap.sh with BOOTSTRAP_FLAGS.
With no flags on a terminal, bootstrap asks for everything it needs. With flags
and no terminal on stdin (curl | bash, CI, or </dev/null) it runs unattended; run
directly from a terminal, it still asks about anything the flags leave unset.
For automation, download first so a failed fetch is an error:
  curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \\
    && sudo bash /tmp/fleet-install.sh FLAGS... </dev/null
Common flags: --postgres=local|external  --enable-service  --enable-web --domain <host>
              --client-config <git-url[#ref]|path>  --tag <vYYYY.MM.DD.N>
              --dry-run (changes nothing)
After install: fleet status; sudo fleet doctor; sudo fleet update.
EOF
}

# absolutize FLAG VALUE CALLER_PWD — bootstrap runs from another directory, so a
# local path the caller gave relative to their own directory must be made
# absolute first. URLs, absolute paths and non-path values pass through.
absolutize() {
  local flag="$1" value="$2" base="$3"
  case "$flag" in
    --client-config)
      # Test the whole value first: bootstrap allows "#" in a filesystem path
      # and treats it as a ref separator only for URLs, so bundles/acme#prod
      # may be a directory. Fall back to the part before "#" (path#ref form).
      if [[ "$value" != /* && "$value" != *://* && "$value" != git@* ]] \
         && [[ -e "$base/$value" || -e "$base/${value%%#*}" ]]; then
        value="$base/$value"
      fi ;;
    --auth-pubkey)
      if [[ "$value" == @* && "$value" != @/* ]]; then value="@$base/${value#@}"; fi ;;
  esac
  printf '%s' "$value"
}

# absolutize_env CALLER_PWD — the same for bootstrap's path-valued environment
# settings (the complete set it reads: every other FLEET_* is a URL, name or number). FLEET_CLIENT_CONFIG_DIR keeps bootstrap's own rule (the caller's
# path when it exists there, else relative to its own tree), so it is only
# rewritten when it exists relative to the caller.
absolutize_env() {
  local base="$1" name value
  for name in FLEET_ENV_FILE FLEET_BACKUP_DIR FLEET_INSTALL_DIR FLEET_STATE_DIR FLEET_CLIENT_CONFIG_CHECKOUT FLEET_CLIENT_CONFIG_DIR; do
    value="${!name:-}"
    [[ -n "$value" && "$value" != /* ]] || continue
    if [[ "$name" == FLEET_CLIENT_CONFIG_DIR && ! -e "$base/$value" ]]; then continue; fi
    export "$name=$base/$value"
  done
}

# get URL OUT MAX — download URL to OUT (0600) under a size ceiling; a failed
# or oversized transfer leaves no partial file behind.
get() {
  rm -f "$2"
  curl -fsSL --retry 3 --max-filesize "$3" -o "$2" "$1" || { rm -f "$2"; echo "could not download $1" >&2; return 1; }
  if [[ "$(stat -c %s "$2")" -gt "$3" ]]; then
    rm -f "$2"; echo "${1##*/} is larger than $3 bytes; refusing it" >&2; return 1
  fi
  chmod 0600 "$2"
}

# api_auth URL — a curl config line with GITHUB_TOKEN (else GH_TOKEN) for the
# GitHub API only. Not needed (releases are public); it raises the rate limit.
# On a file descriptor, never argv, where any local user could read it.
api_auth() {
  local tok="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  [[ "$1" == https://api.github.com/* && "$tok" =~ ^[A-Za-z0-9_.-]+$ ]] || return 0
  printf 'header = "Authorization: Bearer %s"\n' "$tok"
}

# latest_tag — the newest PUBLISHED release (never a draft or a prerelease).
latest_tag() {
  local url="${FLEET_RELEASE_LATEST_URL:-https://api.github.com/repos/${RELEASE_REPO}/releases/latest}" json
  json="$(curl -fsSL --retry 3 --max-filesize 4194304 -H 'Accept: application/vnd.github+json' -K <(api_auth "$url") "$url")" || return 1
  printf '%s' "$json" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | head -n1 | sed 's/.*"\([^"]*\)"$/\1/'
}

valid_tag() { [[ "$1" =~ ^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[1-9][0-9]*$ ]]; }

release_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) echo "no fleet release is published for $(uname -m) (amd64 and arm64 are)" >&2; return 1 ;;
  esac
}

# private_dir DIR — verify DIR is owned by the current user, mode 0700, not a
# symlink, and every ancestor up to / is owned by root or this user and is not
# group/world-writable without the sticky bit. Mirrors fleet_release_private_dir
# in scripts/lib/release.sh so no other local user can swap verified downloads
# before root runs them.
private_dir() {
  local dir me owner mode p
  [[ -d "$1" && ! -L "$1" ]] || { echo "staging dir $1 must be a real directory — refusing it" >&2; return 1; }
  dir="$(readlink -f "$1")" || return 1
  me="$(id -u)"
  read -r owner mode < <(stat -c '%u %a' "$dir") || return 1
  if [[ ! -d "$dir" || -L "$dir" || "$owner" != "$me" || "$mode" != "700" ]]; then
    echo "staging dir $dir must be a directory owned by uid $me with mode 0700 — refusing it" >&2
    return 1
  fi
  p="$dir"
  while [[ "$p" != "/" ]]; do
    p="$(dirname "$p")"
    read -r owner mode < <(stat -c '%u %a' "$p") || return 1
    if [[ "$owner" != "0" && "$owner" != "$me" ]]; then
      echo "staging dir $dir sits under $p, owned by uid $owner — another user could replace it" >&2
      return 1
    fi
    if (( (8#$mode & 8#022) != 0 && (8#$mode & 8#1000) == 0 )); then
      echo "staging dir $dir sits under $p (mode $mode), which others can write to — they could replace it" >&2
      return 1
    fi
  done
}

# pinned_cosign CACHE ARCH — print the path of the pinned cosign, downloading
# it when the cached copy is absent or is not the pinned bytes.
pinned_cosign() {
  local cache="$1" arch="$2" want="$COSIGN_SHA256_AMD64" path
  [[ -d "$cache" && ! -L "$cache" ]] || { echo "staging dir $cache must be a real directory — refusing it" >&2; return 1; }
  chmod 0700 "$cache" || return 1
  private_dir "$cache" || return 1
  [[ "$arch" == arm64 ]] && want="$COSIGN_SHA256_ARM64"
  path="$cache/cosign-${COSIGN_VERSION}-linux-${arch}"
  if [[ ! -f "$path" || "$(sha256sum "$path" | cut -d' ' -f1)" != "$want" ]]; then
    get "${FLEET_COSIGN_URL:-https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}}/cosign-linux-${arch}" "$path" 536870912 || return 1
    if [[ "$(sha256sum "$path" | cut -d' ' -f1)" != "$want" ]]; then
      rm -f "$path"; echo "downloaded cosign ${COSIGN_VERSION} does not match its pinned digest; refusing to run it" >&2; return 1
    fi
  fi
  chmod 0755 "$path"
  private_dir "$cache" || return 1
  printf '%s' "$path"
}

# verify_blob COSIGN FILE — FILE's .sigstore.json must be a signature by
# fleet's release workflow on main.
verify_blob() {
  local extra=()
  [[ -n "${FLEET_SIGSTORE_TRUSTED_ROOT:-}" ]] && extra=(--trusted-root "$FLEET_SIGSTORE_TRUSTED_ROOT")
  "$1" verify-blob --bundle "$2.sigstore.json" --certificate-identity "$RELEASE_IDENTITY" \
    --certificate-oidc-issuer "$RELEASE_ISSUER" ${extra[@]+"${extra[@]}"} "$2" >/dev/null 2>&1 \
    || { echo "signature verification FAILED for ${2##*/} (signer must be ${RELEASE_IDENTITY}); refusing this release" >&2; return 1; }
}

# fetch_release TAG CACHE — download TAG's files into CACHE/release/TAG and
# verify them: the signature on SHA256SUMS and on the binary, both files
# against the signed sums, and that the signed manifest names TAG. Nothing
# downloaded is run before that. Prints the binary's path. The staged files are
# the ones bootstrap installs, which verifies them again.
fetch_release() {
  local tag="$1" cache="$2" arch bin dir cosign name max want
  arch="$(release_arch)" || return 1
  bin="fleet-linux-${arch}"
  dir="$cache/release/$tag"
  cosign="$(pinned_cosign "$cache" "$arch")" || return 1
  rm -rf "$dir"
  install -d -m 0700 "$cache/release" "$dir"
  private_dir "$cache/release" || return 1
  private_dir "$dir" || return 1
  for name in SHA256SUMS SHA256SUMS.sigstore.json release.json "$bin.sigstore.json" "$bin"; do
    max=4194304; [[ "$name" == "$bin" ]] && max=536870912
    get "${FLEET_RELEASE_BASE_URL:-https://github.com/${RELEASE_REPO}/releases/download}/$tag/$name" "$dir/$name" "$max" || return 1
  done
  verify_blob "$cosign" "$dir/SHA256SUMS" || return 1
  for name in release.json "$bin"; do
    want="$(awk -v n="$name" '$2==n || $2=="*"n {print $1}' "$dir/SHA256SUMS")"
    [[ ${#want} -eq 64 && "$want" == "$(sha256sum "$dir/$name" | cut -d' ' -f1)" ]] \
      || { echo "$name does not match the signed SHA256SUMS; refusing it" >&2; return 1; }
  done
  grep -Eq "\"tag\"[[:space:]]*:[[:space:]]*\"${tag//./\\.}\"" "$dir/release.json" \
    || { echo "release.json does not name $tag; refusing a release served under another tag" >&2; return 1; }
  verify_blob "$cosign" "$dir/$bin" || return 1
  chmod 0755 "$dir/$bin"
  printf '%s' "$dir/$bin"
}

main() {
  local arg want="" dry_run=0 caller_pwd="$PWD"
  local tag="${FLEET_RELEASE_TAG:-}" cache bin tree dir
  local -a args=()
  # Parse the way bootstrap does, so a value-taking flag consumes the next word:
  # "--client-config --dry-run" is a (bad) client-config value, not a dry run.
  for arg in "$@"; do
    if [[ -n "$want" ]]; then
      args+=("$(absolutize "$want" "$arg" "$caller_pwd")"); [[ "$want" == --tag ]] && tag="$arg"; want=""; continue
    fi
    case "$arg" in
      --help|-h) usage; exit 0 ;;
      --dry-run) dry_run=1; args+=("$arg") ;;
      --client-config|--auth-pubkey|--domain|--admin|--db-name|--db-user|--tag)
        want="$arg"; args+=("$arg") ;;
      --client-config=*|--auth-pubkey=*)
        args+=("${arg%%=*}=$(absolutize "${arg%%=*}" "${arg#*=}" "$caller_pwd")") ;;
      --tag=*) tag="${arg#*=}"; args+=("$arg") ;;
      *) args+=("$arg") ;;
    esac
  done
  set -- ${args[@]+"${args[@]}"}
  absolutize_env "$caller_pwd"

  [[ $EUID == 0 ]] || { echo 'Run as root: curl -fsSL …/install.sh | sudo bash' >&2; exit 1; }
  command -v dnf >/dev/null || { echo 'fleet installs on Fedora/RHEL with dnf' >&2; exit 1; }

  if [[ -n "${FLEET_SRC_DIR:-}${FLEET_REPO_URL:-}" ]]; then
    echo 'FLEET_SRC_DIR / FLEET_REPO_URL were removed: this installer no longer clones fleet, it installs a signed release (ADR-0132). Unset them, and pick a release with --tag.' >&2
    exit 1
  fi
  if ! command -v curl >/dev/null; then
    [[ "$dry_run" == 1 ]] && { echo "[dry-run] would: dnf install -y curl ca-certificates (curl is needed for the rest of the plan)"; exit 0; }
    dnf install -y curl ca-certificates
  fi

  if [[ -z "$tag" ]]; then
    tag="$(latest_tag)" || { echo 'Could not ask GitHub which fleet release is newest (offline? rate-limited?). Retry, or name one with --tag vYYYY.MM.DD.N. Nothing was installed.' >&2; exit 1; }
  fi
  valid_tag "$tag" || { echo "not a fleet release tag: ${tag:-none} (want vYYYY.MM.DD.N)" >&2; exit 1; }

  # The root-owned cache `fleet update` uses too. A dry run gets a temporary one.
  cache="${FLEET_RELEASE_CACHE_DIR:-/var/cache/fleet}"
  if [[ "$dry_run" == 1 ]]; then
    cache="$(mktemp -d)"
    CLEANUP+=("$cache")
    echo "[dry-run] would download and verify fleet $tag into /var/cache/fleet (rehearsed in a temp dir)"
  else
    echo "Downloading and verifying fleet $tag"
    install -d -m 0700 "$cache"
  fi
  bin="$(fetch_release "$tag" "$cache")" || { echo "fleet $tag was not verified; nothing was installed." >&2; exit 1; }
  "$bin" extract-deploy --help >/dev/null 2>&1 \
    || { echo "fleet $tag predates this installer (it carries no install scripts); use a newer release. Nothing was installed." >&2; exit 1; }
  rm -rf "$cache/operator-tree"
  tree="$("$bin" extract-deploy "$cache/operator-tree/$tag")" || { echo "fleet $tag could not unpack its scripts; nothing was installed." >&2; exit 1; }
  # "Verified and unpacked; you are that release's own bootstrap.sh."
  export FLEET_BOOTSTRAP_STAGED=1 FLEET_RELEASE_TAG="$tag"

  # Run from one stable, root-owned directory so relative paths (a no-service
  # install's .env.local) land in the same place across reruns, whatever
  # directory curl was started from. Older installers ran from the source
  # checkout: its .env.local is carried over once.
  dir="${FLEET_INSTALL_DIR:-/opt/fleet}"
  if [[ "$dry_run" == 1 ]]; then
    cd "$dir" 2>/dev/null || cd /
    # Same stdin rule as the real run below, so a terminal-attached dry run is
    # asked the same questions and prints the plan those answers produce. Not
    # exec'd: the temporary directory is removed when it returns.
    if [[ $# == 1 && ! -t 0 ]] && { : </dev/tty; } 2>/dev/null; then
      bash "$tree/scripts/bootstrap.sh" --dry-run </dev/tty
    else
      bash "$tree/scripts/bootstrap.sh" "$@"
    fi
    return
  fi
  mkdir -p "$dir"
  if [[ -f "$dir/src/.env.local" && ! -e "$dir/.env.local" ]]; then
    cp -p "$dir/src/.env.local" "$dir/.env.local"
    echo "Copied $dir/src/.env.local to $dir/.env.local (fleet no longer keeps a source checkout)"
  fi
  cd "$dir"
  # curl | bash leaves stdin on the pipe. Only the no-argument form is the
  # interactive install, so only then reattach the terminal for bootstrap's
  # prompts; with flags, stdin stays non-interactive and bootstrap never asks.
  if [[ $# == 0 && ! -t 0 ]] && { : </dev/tty; } 2>/dev/null; then
    exec bash "$tree/scripts/bootstrap.sh" </dev/tty
  fi
  exec bash "$tree/scripts/bootstrap.sh" "$@"
}
# The call sits inside a group whose closing brace is the last byte that matters:
# a download cut off anywhere before it is a syntax error, never a bare "main".
{ main "$@"; }
