# shellcheck shell=bash
# scripts/lib/deploy.sh — where fleet's operator files and its update state
# live on a box, and what is left of the source checkout older releases kept
# (ADR-0132).
#
# Sourced (not executed) by bootstrap.sh, update.sh and doctor.sh.
#
# A box has no fleet source checkout. The scripts, units and generic bundle
# are embedded in the signed binary and extracted, by that binary's
# `fleet extract-deploy`, to FLEET_DEPLOY_ROOT. Nothing here runs git, and
# nothing here deletes the old checkout: the operator does, once it is unused.

# shellcheck disable=SC2034 # read by the scripts that source this
FLEET_DEPLOY_ROOT="${FLEET_DEPLOY_DIR:-/usr/local/lib/fleet}"

# The state directory. Root acts on what it holds (which directory to pull and
# chown, which images to remove), so it is not under /var/lib/fleet, which the
# service user owns and could replace entries in.
FLEET_SYSTEM_STATE_DIR="/etc/fleet/state"

# fleet_state_dir TREE — the state directory: FLEET_STATE_DIR, the system one
# (always, for root), else TREE/.fleet-state for a non-root development run.
fleet_state_dir() {
  if [[ -n "${FLEET_STATE_DIR:-}" ]]; then
    printf '%s' "$FLEET_STATE_DIR"
  elif [[ $EUID -eq 0 || -d "$FLEET_SYSTEM_STATE_DIR" ]]; then
    printf '%s' "$FLEET_SYSTEM_STATE_DIR"
  else
    printf '%s/.fleet-state' "$1"
  fi
}

# fleet_state_read_dir STATE LEGACY… — the directory to READ state from: STATE
# once it exists, else the first LEGACY one that does. For a dry run, which
# migrates nothing. After a migration only STATE counts, so a pin cleared
# there cannot come back from the old copy.
fleet_state_read_dir() {
  local state="$1" d
  for d in "$@"; do
    [[ -d "$d" ]] && { printf '%s' "$d"; return 0; }
  done
  printf '%s' "$state"
}

# fleet_state_migrate STATE LEGACY… — create STATE; the first time, copy the
# files of the first LEGACY directory that exists into it. The copy is staged
# and renamed, so an interrupted run starts over instead of leaving half of it.
# Only regular files are copied, never the lock, and the old copy stays.
fleet_state_migrate() {
  local state="$1" d f tmp
  shift
  [[ -d "$state" ]] && return 0
  mkdir -p "$(dirname "$state")" || return 1
  for d in "$@"; do
    [[ -d "$d" && ! -L "$d" && "$d" != "$state" ]] || continue
    tmp="$(mktemp -d "${state}.XXXXXX")" || return 1
    for f in "$d"/*; do
      [[ -f "$f" && ! -L "$f" && "${f##*/}" != update.lock ]] || continue
      cp "$f" "$tmp/" || { rm -rf "$tmp"; return 1; }
    done
    if ! { chmod 0755 "$tmp" && mv -T "$tmp" "$state"; }; then rm -rf "$tmp"; return 1; fi
    info "update state moved out of the old source checkout: ${d} → ${state}"
    return 0
  done
  mkdir -p "$state"
}

# bundle_is_generic DIR TREE… — DIR is the generic bundle of one of the TREEs
# (or the bare relative config/default an old env file may carry).
bundle_is_generic() {
  local dir="$1" tree
  shift
  [[ "$dir" == "config/default" ]] && return 0
  for tree in "$@"; do
    bundle_is_default_in_checkout "$dir" "$tree" && return 0
  done
  return 1
}

# fleet_legacy_src_users SRC ENV_FILE — print one line per thing on this box
# that still points into the old checkout SRC. Empty output means SRC can go.
# Reads only: the env file's bundle path, the systemd units, and an env file
# a no-service install kept inside the checkout.
fleet_legacy_src_users() {
  local src="$1" env_file="$2" bundle unit env_real env_dir
  bundle="$(env_get FLEET_CLIENT_CONFIG_DIR "$env_file")"
  if [[ -n "$bundle" ]] && { [[ "$bundle" == "$src"/* ]] || bundle_is_in_checkout "$bundle" "$src"; }; then
    printf 'FLEET_CLIENT_CONFIG_DIR in %s is %s\n' "$env_file" "$bundle"
  fi
  for unit in /etc/systemd/system/fleet*.service /etc/systemd/system/fleet*.timer /etc/systemd/system/fleet*.d/*.conf; do
    [[ -f "$unit" ]] || continue
    if grep -vE '^[[:space:]]*(#|;|$)' "$unit" 2>/dev/null | grep -qF -- "${src}/"; then
      printf '%s names a path under it\n' "$unit"
    fi
  done
  if [[ -n "$env_file" ]]; then
    env_dir="$(dirname "$env_file")"
    if env_real="$(cd "$env_dir" 2>/dev/null && printf '%s/%s' "$(pwd -P)" "$(basename "$env_file")")"; then
      if [[ "$env_real" == "$src"/* ]]; then
        printf 'FLEET_ENV_FILE (%s) lives inside the checkout\n' "$env_file"
      fi
    elif [[ "$env_file" == "$src"/* ]]; then
      printf 'FLEET_ENV_FILE (%s) lives inside the checkout\n' "$env_file"
    fi
  fi
  [[ -f "$src/.env.local" && "$env_file" != "$src/.env.local" ]] && printf '%s/.env.local holds settings of an install without a service\n' "$src"
  if [[ -n "${FLEET_STATE_DIR:-}" && "$FLEET_STATE_DIR" == "$src"/* ]]; then
    printf 'FLEET_STATE_DIR is set to %s\n' "$FLEET_STATE_DIR"
  fi
  return 0
}

# fleet_legacy_src_report ENV_FILE SRC… — say what to do with a source checkout
# an older release ran from. Named, never deleted: only its owner knows whether
# anything else is kept there.
fleet_legacy_src_report() {
  local env_file="$1" src seen="" users
  shift
  for src in "$@"; do
    [[ -e "$src/.git" ]] || continue
    src="$(cd "$src" && pwd -P)" || continue
    [[ "$src" == "$seen" ]] && continue
    seen="$src"
    users="$(fleet_legacy_src_users "$src" "$env_file")"
    if [[ -z "$users" ]]; then
      info "fleet no longer uses the source checkout at ${src}; remove it with: sudo rm -rf ${src}"
    else
      warn "fleet no longer needs the source checkout at ${src}, but something on this box still points into it — do NOT remove it yet:"
      printf '%s\n' "$users" | sed 's/^/    /' >&2
    fi
  done
  return 0
}
