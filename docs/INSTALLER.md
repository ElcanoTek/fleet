# The public one-line installer (`install.sh`)

## What shipped

`install.sh` at the repo root is the public entry point for a single-box install:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

It downloads the newest signed release (or the one `--tag` names), verifies it,
has the verified binary unpack its operator files, and `exec`s the
`scripts/bootstrap.sh` among them. Everything the box ends up with (Postgres,
systemd units, the web UI, TLS) is bootstrap's work. No git clone is made: a box
keeps no fleet source ([ADR-0132](adr/0132-a-box-keeps-no-source-checkout.md)).

- **What is verified, and with what.** The script pins one cosign build by
  SHA-256 and the identity of fleet's release workflow. It checks the signature
  on `SHA256SUMS`, the checksums of the binary and `release.json`, the binary's
  own signature, and that `release.json` names the requested tag. Anything
  missing or different stops the install before a downloaded file runs.
  When bootstrap puts the binary in place, `fleet release install` verifies the
  staged files once more. The pins are copies of
  `internal/release/cosign.lock` and `scripts/lib/release.sh`:
  `scripts/install_sh_test.go` fails when they differ, and
  `scripts/update-pins.sh` moves them together.
- **No token needed.** Releases are public. `GITHUB_TOKEN`, else `GH_TOKEN`, is
  sent when set, to `https://api.github.com` only.
- **Interactive vs unattended.** With no arguments, the installer reattaches
  `/dev/tty` (the `curl | bash` pipe owns stdin) so bootstrap's prompts reach the
  operator. With arguments (`| sudo bash -s -- --postgres=local …`), it leaves stdin
  alone, so bootstrap sees no terminal and runs on its flags and defaults without
  prompting.
- **`--dry-run` changes nothing on the host.** It downloads and verifies the same
  release into a temporary directory, removed on exit, and runs that release's
  bootstrap as a dry run with the same stdin as a real run.
- **Reruns.** Running it again installs the newest release and runs bootstrap
  again, which is idempotent. For a plain upgrade use `sudo fleet update`.
- **Argument handling.** The installer parses flags the way bootstrap does (value-taking
  flags consume the next word), so `--client-config --dry-run` is a bad client-config
  value, not a dry run. A relative local `--client-config` path, an `--auth-pubkey @file`
  and relative path-valued environment settings are made absolute against the
  caller's directory, because bootstrap runs from the install dir.
- **`FLEET_SRC_DIR` and `FLEET_REPO_URL` are refused.** They chose a checkout that
  no longer exists.
- **Truncated downloads.** The body is functions only, and the final call is
  `{ main "$@"; }`. A download cut off anywhere before the closing brace is a syntax
  error: an unterminated function, or an unterminated group. A bare trailing `main`
  would still run with no arguments, so the call is wrapped.

## Deviations and known limits

- **`curl | bash` can't report a failed download.** If `curl` fails before sending any
  bytes, `bash` reads empty input and exits 0. The README and DEPLOYMENT.md tell
  automation to download to a file first (`curl -fsSLo … && sudo bash /tmp/fleet-install.sh …`).
  The script can't fix this itself, because it never runs in that case.
- **Private client bundles** are cloned by bootstrap running as root, so git
  credentials must be cached for root (`sudo git config --global credential.helper store`
  plus one `sudo git clone`). A credential helper configured for the invoking user isn't
  used. **Don't put a token in the `--client-config` URL**: bootstrap echoes the argument, and
  git stores the URL, token included, in the bundle checkout's `.git/config`.
- **Unattended means "whatever the flags leave unset takes bootstrap's default."** A
  flagged run started from a real terminal with `sudo bash /tmp/fleet-install.sh
  FLAGS` (not a pipe) still has a TTY, so bootstrap asks for anything the flags don't cover.
  The documented automation form ends in `</dev/null` for this reason.
- **Fedora/RHEL with dnf only**, the same scope as bootstrap.

## Deliberately deferred

- No checksum or signature check on `install.sh` itself. The trust root is the TLS
  fetch from `raw.githubusercontent.com` of a named branch; everything it
  downloads after that is verified.
