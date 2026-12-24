# ADR-0132: A box keeps no fleet source checkout

- **Status:** Accepted
- **Date:** 2026-12-24
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0100](0100-signed-release-artifacts.md),
  [ADR-0101](0101-remove-the-on-box-build.md)
- **Design note:** [`RELEASE-ARTIFACTS.md`](../RELEASE-ARTIFACTS.md)

## Context

ADR-0100 made the binary a signed release and ADR-0101 removed the on-box
build. A box still kept a git checkout of fleet at `/opt/fleet/src`, for the
operator scripts, the systemd units and the generic bundle. That checkout was a
second artifact with its own trust: git had to be moved to the release's tag,
the tag compared with the signed manifest, and local commits protected, all so
that root ran scripts matching the binary.

## Decision

- **The binary carries its operator files.** `embed.go` embeds the scripts, the
  units, the Caddyfile, the login banner, the generic bundle and
  `cosign.lock`. The signature that covers the binary covers them.
- **`fleet extract-deploy <dir>` writes them out**, to `/usr/local/lib/fleet`
  on a box (`FLEET_DEPLOY_DIR`), owned by whoever runs it (root). The tree is
  staged beside the target and swapped in by rename. The command refuses a
  symlink, a path with `..`, a directory it did not write, and a parent that
  another user can write to.
- **Update and bootstrap verify, then extract, then run.** The fleet already
  installed (or, on a first install, the pinned cosign) verifies the release;
  the verified binary extracts its files into the root-private cache; and that
  release's own script does the rest. `/usr/local/lib/fleet` is replaced only
  after the new binary is live, so a release that rolls back leaves the old
  scripts in place.
- **No git runs on fleet's source on a box.** The client bundle at
  `/opt/fleet/client` is not fleet's source: it stays a git checkout, pulled as
  before.
- **Update state lives in `/etc/fleet/state`** (`FLEET_STATE_DIR`), not in the
  checkout. It is copied out of an old checkout once.
- **Nothing deletes an old checkout.** Update and doctor name it, and print
  `sudo rm -rf /opt/fleet/src` once nothing on the box still points into it. A
  person removes it.
- `--src` and `--branch` on `fleet update`, and `FLEET_SRC_DIR` and
  `FLEET_REPO_URL` for `install.sh`, acted on the checkout. They are refused
  with this reason.

Releases come from GitHub's public API with no token. `GITHUB_TOKEN`, else
`GH_TOKEN`, is sent when set, to `https://api.github.com` only, which raises
the rate limit.

## Consequences

- One artifact to verify. The check that a tag names the signed commit is gone
  from the box, because no code comes from a tag.
- The binary grows by the size of those files.
- A new file a box needs must be added to `embed.go`;
  `internal/deployfiles` tests fail when an embedded script uses a file that is
  not embedded.
- Editing a script under `/usr/local/lib/fleet` does not last: the next update
  replaces the tree, and doctor reports and repairs a difference.
- A release from before this decision cannot extract anything. Update can still
  install one with `--allow-downgrade`, keeping the current scripts; bootstrap
  refuses it.
- The Kubernetes install is unaffected: its image never had a checkout.

## Enforced by

`internal/deployfiles/deployfiles_test.go`,
`internal/admincli/update_handover_test.go` (the transition, with a git shim
that fails the test on any call against the old checkout),
`internal/admincli/deploy_lib_test.go` and `scripts/install_sh_test.go`.
