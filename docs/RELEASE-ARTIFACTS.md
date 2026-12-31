# Signed release artifacts

Design note for #2051 (decision record: [ADR-0100](adr/0100-signed-release-artifacts.md)).
Every green push to `main` is a release (ADR-0059). A release is now the tag
**and** a set of signed artifacts, and boxes install those artifacts instead of
building fleet themselves. No box needs Go or Node.

## What a release publishes

release.yml runs three jobs after CI goes green on a push to `main`:

| Job | Permissions | What it does |
| --- | --- | --- |
| `tag` | `contents: write` | mints `vYYYY.MM.DD.N` on the certified SHA (unchanged) |
| `build` (amd64 on `ubuntu-24.04`, arm64 on `ubuntu-24.04-arm`) | `contents: read` only | web bundle; static `fleet` binary; the host-executor, CGO, version and web-bundle assertions; `fleet-sandbox` and `fleet` images; SPDX SBOMs; the stamped Helm chart |
| `publish` | contents, packages, id-token, attestations: write | scans the image archives with Grype (CI's pin and policy) before anything is pushed, pushes multi-arch images, signs everything, attaches SBOM attestations and SLSA provenance, writes `release.json` + `SHA256SUMS`, publishes the GitHub release |
| `promote-latest` (one at a time: concurrency group `release-promote-latest`) | `contents: read`, `packages: write` | the only writer of the `:latest` image tags: recomputes the newest complete published release, verifies its `SHA256SUMS` signature and `release.json`, and points `fleet:latest` then `fleet-sandbox:latest` at the digests it records (a no-op when they already match) |

The build job is the only one that runs the release's code, and it holds no
write scope. The publish job runs no code from the release: it checks out the
default branch (for `scripts/version.sh` and `internal/release/cosign.lock`)
and handles the build's outputs as data.

Release assets:

| File | What it is |
| --- | --- |
| `fleet-linux-amd64`, `fleet-linux-arm64` | static binaries, web UI embedded, no host executor |
| `fleet-linux-<arch>.sigstore.json` | keyless cosign signature bundle for each binary |
| `fleet-linux-<arch>.spdx.json` | SBOM of each binary (from its Go build info) |
| `fleet-image-linux-<arch>.spdx.json`, `fleet-sandbox-image-linux-<arch>.spdx.json` | SBOMs of each image |
| `fleet-<YYYY>.<MMDD>.<N>.tgz` | the Helm chart, stamped with this release (its images default to it) |
| `fleet-linux.provenance.sigstore.json` | the SLSA provenance bundle for the binaries |
| `release.json` | `{schema, tag, commit, images}` — the image digests this release built |
| `SHA256SUMS` + `SHA256SUMS.sigstore.json` | checksums of every file above, and their signature |

Images, multi-arch (amd64 + arm64) indexes tagged with the release tag (and
`:latest` for the newest release only):

- `ghcr.io/elcanotek/fleet` — `deploy/fleet.Containerfile`: the release's own
  checked binary (copied, not rebuilt), git, python3, chromium-headless, the
  postgres client, the generic bundle at `/opt/fleet/client`.
- `ghcr.io/elcanotek/fleet-sandbox` — the generic bundle's sandbox
  (`config/default/sandbox/Containerfile`).

Each index digest is signed with cosign; each per-architecture image carries a
signed SBOM attestation BY REFERENCE (`cosign attest --type
https://github.com/ElcanoTek/fleet/sbom-reference/v1`,
`scripts/sbom-reference.sh`): it names that image's SPDX SBOM release asset —
file name, SHA-256, download URL — and the asset is covered by the signed
`SHA256SUMS`. Not the SBOM inline: the sandbox image's SBOM is ~28 MB, and a
DSSE envelope that large is refused by Rekor (the upload fails with a 502 on
every attempt, which is how the first releases failed). Both indexes and the
binaries have SLSA build provenance in GitHub's attestation store (pushed to
the registry for the images). release.yml runs on `workflow_run`, where the
job's own commit is the default-branch head when the release ran, possibly a
later commit than the one built, so the publish job writes the predicate
itself (`scripts/slsa-predicate.sh`). Its first dependency
(`resolvedDependencies[0]`) is that workflow source, the default branch at the
run commit, because GitHub's attestation API requires the first dependency to
match the signing certificate and rejects anything else ("values do not
match", which is how v2026.11.07.19 failed). The second dependency is the
release tag at the release commit. The publish job verifies every attestation
with `gh attestation verify` and requires the release commit in the tag's
dependency (`scripts/check-attested-commit.sh`) before it writes
`release.json`. The Sigstore certificate likewise records the workflow's
own run commit: that is the signer, not the source.

## The trust rule

Every signature must carry the certificate identity
`https://github.com/ElcanoTek/fleet/.github/workflows/release.yml@refs/heads/main`
issued by `https://token.actions.githubusercontent.com` — matched exactly. The
publish job verifies its own signatures against that identity before it
publishes, so a mismatch between signer and verifiers fails the release rather
than every box's next update.

Before a box uses anything from a release it checks, in order:

1. the release is not older than the running one (unless `--allow-downgrade`);
2. `SHA256SUMS` is signed by the identity above;
3. the binary and `release.json` match the signed sums;
4. the binary carries its own valid signature;
5. `release.json` names the tag that was asked for (replay guard);
6. the binary is an ELF for this box's architecture;
7. `fleet version --build-info` reports `host_executor: false` and a web bundle.

The sandbox image is used only through the digest in the verified
`release.json`, after `cosign verify` of that digest, and is pulled by digest.
A missing signature anywhere is a failure. There is no unverified mode.

The verifier is the cosign CLI at the version and SHA-256 pinned in
`internal/release/cosign.lock` — downloaded on first use into
`/var/cache/fleet` (root) and re-hashed before every run. Why cosign rather than
the sigstore-go library or `gh attestation verify` is in ADR-0100.

## Install (a new box)

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh
sudo bash /tmp/fleet-install.sh --postgres=local --enable-web --domain fleet.example.com
```

`install.sh` downloads and verifies the release ([INSTALLER.md](INSTALLER.md))
and hands over to the `bootstrap.sh` inside it, which installs runtime packages only (git, curl, jq, rsync, python3, pip,
chromium-headless, gcc, podman, slirp4netns — no Go, no Node). It installs the
newest **published** release — GitHub's "latest", which names a release only
once its assets are uploaded — or the one `--tag vYYYY.MM.DD.N` names; never a
draft or a prerelease. The release is verified with `scripts/lib/release.sh`
(every download size-capped, no partial files left behind) before anything in
it runs. bootstrap then installs the binary to `/opt/fleet/fleet` and its
operator files to `/usr/local/lib/fleet` (below), and sets up the sandbox image as described below. It needs outbound HTTPS to
github.com, ghcr.io and Sigstore's TUF CDN.

**A published release is required.** Nothing builds fleet on a box any more
([ADR-0101](adr/0101-remove-the-on-box-build.md)). A box with no network, or
with no published release to install, stops with a message naming that and
installs nothing; there is no build fallback. `--from-source` and
`FLEET_BOOTSTRAP_FROM_SOURCE=1` are refused with the same explanation.

## What a box keeps

| Path | What |
| --- | --- |
| `/opt/fleet/fleet`, `fleet.prev` | the signed binary and the one before it; `/usr/local/bin/fleet` links to the first |
| `/usr/local/lib/fleet` | the operator files extracted from that binary: `scripts/`, `deploy/` (units, Caddyfile, login banner), `config/default`, `cosign.lock` |
| `/opt/fleet/client` | the client config bundle, a git checkout of its own |
| `/etc/fleet/fleet.env`, `/etc/fleet/state` | settings; what update remembers between runs |
| `/var/lib/fleet`, `/var/cache/fleet` | service state; the private release cache |

There is no fleet source checkout, no Go and no Node
([ADR-0132](adr/0132-a-box-keeps-no-source-checkout.md)). `fleet extract-deploy
<dir>` writes the operator files; update and bootstrap run it, and `fleet
doctor` compares the tree with the binary (`fleet extract-deploy --check`) and
repairs a difference. Do not edit files there: the next update replaces the
tree.

The release list is public, so no token is needed. `GITHUB_TOKEN`, else
`GH_TOKEN`, is sent when set, to `https://api.github.com` only.

**Moving off `/opt/fleet/src`.** Run `sudo fleet update` once. It starts from
the old checkout, installs the release and `/usr/local/lib/fleet`, copies the
update state out, and prints `sudo rm -rf /opt/fleet/src` when nothing points
into the checkout any more. It never deletes the checkout itself. A box already
on the newest release makes the move with `sudo fleet update` too: the same
release is reinstalled.

## Update

```sh
sudo fleet update                       # the newest published release
sudo fleet update --tag v2026.11.07.3   # a specific one (older: add --allow-downgrade)
sudo fleet update --no-pull             # reinstall the installed release; do not pull the bundle
sudo fleet update --dry-run             # the plan, touching nothing
fleet update --check                    # "running vX, vY is published" + bundle freshness
```

What it does, in order (`scripts/update.sh`):

1. drain gate (unchanged: refuses while work is in flight unless `--wait` /
   `--force`);
2. `fleet release fetch` — download and verify (above), using the
   **installed** fleet, after asking (`--yes` skips the question). The verified
   binary then extracts its operator files into the private release cache and
   that release's own `update.sh` does the rest, so an update always runs with
   scripts matching what it installs. Nothing on the box has changed yet. Only
   one update runs per box at a time (a lock under the state dir), and earlier
   releases' staging dirs are removed before a download. A release from before
   ADR-0132 carries no operator files: with `--allow-downgrade` it installs,
   and the current scripts stay. `--no-pull --tag <other release>` refuses;
3. pull the client-config bundle, after the new release has said that it starts
   with the new commit ([below](#the-client-bundle)). It is its own checkout and
   is not moved back on a downgrade;
4. sandbox image (below);
5. host preparation (MCP Python deps, chromium, login banner, retired-shim and
   web-tier housekeeping — unchanged);
6. `fleet release install`, run by the verified new binary, which re-verifies
   the staged files, stages the binary on the install filesystem, keeps the
   running one as `fleet.prev` (hard link), renames the new one over `fleet`
   atomically, restarts the service as `systemctl stop`, remove the update
   drain marker, `systemctl start` (the service migrates on start, as before),
   waits for `/readyz` (`FLEET_HEALTH_TIMEOUT`, default 90 s) to answer `200`,
   or `207` — serving with only a non-critical check degraded, printed as a
   warning naming those checks; both of them (disk headroom, the host's
   container runtime binary) describe the host, which a release does not
   change, and the previous binary would answer the same `207` — and on a
   `503`, any other answer or none in time,
   restores `fleet.prev`, restarts and re-checks — the failed binary is kept
   as `fleet.failed` and the update exits non-zero saying it rolled back. The
   rollback runs under its own bounded context, so a Ctrl-C or SIGTERM that cut
   the readiness wait short still completes it. Reinstalling the binary that is
   already live swaps nothing and leaves `fleet.prev` alone. One install or
   rollback runs per install dir at a time (a lock), and the staging copy is
   refused up front when the filesystem lacks room for it. The readiness URL
   is where the deployment listens: `FLEET_SERVER_ADDR` from the environment or
   the env file, over https when `FLEET_TLS_MODE` is `manual` or `auto` — verified
   in full: the probe dials loopback with `ServerName` = `FLEET_TLS_DOMAIN`
   (or `--probe-server-name`), against the system roots plus, in manual mode,
   `FLEET_TLS_CERT_FILE`; with no domain known it refuses rather than skip the
   check.

   **The drain marker comes off between the stop and the start.** The drain
   gate leaves `<FLEET_ENV_FILE>.update.drain` on disk so the old process
   admits no new work while it is idle-checked and stopped. fleet reads that
   marker on every `/readyz` and every task claim, so a process *started* under
   it answers `503 {"draining":"shutting_down"}` until the marker goes — in
   v2026.11.07.21 update held it through the install, the new binary never
   became ready, and every update without `--force` rolled back. Now
   update.sh hands the marker to `fleet release install` (its path in
   `FLEET_UPDATE_DRAIN_FILE`, its owner in `FLEET_DRAIN_OWNER_TOKEN`), and
   the install (and `fleet release rollback`, and the automatic rollback
   inside an install) removes it after the old process has exited and before
   the new one starts — every start, so a rolled-back binary also comes back
   serving. It removes only a marker that is this update's, or one whose owner
   process is gone; a marker another live `fleet restart`/`stop` holds, or one
   an operator created by hand, is left in place and named in the output.
   Once the stop is issued, a Ctrl-C or SIGTERM cannot cut it short, and a
   start always follows; both run detached from the signal but bounded by the
   install's or rollback's own deadline (at most 7 minutes each), so an
   interrupted stop never leaves fleet down and `FLEET_HEALTH_TIMEOUT` /
   the rollback budget still hold. If `systemctl stop` reports an error, the
   old process may still be running and a plain start would be a no-op the
   old process answers `/readyz` for; so the install restarts the unit
   instead, keeping the marker in place until that restart has replaced the
   old process (it comes off before the readiness probe), and if the restart
   fails too it makes sure fleet runs and fails the install (rolling back as
   usual) rather than report the new release live. Taking the marker's lock
   waits at most 30 seconds, so a stalled holder cannot block the start. The stop error is printed with the result. If the install is
   SIGKILLed between the steps, the update's exit trap still
   clears the marker, and fleet ignores one older than 15 minutes in any case.
   (There is no other restart path: the on-box `--from-source` build that
   restarted itself was removed by ADR-0101.)

   **A rollback first undoes the migrations the new release applied**
   ([ADR-0123](adr/0123-a-release-rollback-undoes-the-new-releases-migrations.md)).
   Every store open migrates, so a release that ships a migration has usually
   applied it by the time its readiness gate fails (a slow boot past
   `FLEET_HEALTH_TIMEOUT`, a later boot step failing, a database that stopped
   answering), and the previous binary refuses a database holding a version
   it does not ship ("Refusing to downgrade", [MIGRATIONS.md](MIGRATIONS.md))
   — swapping binaries alone would leave systemd restarting a binary that
   refuses to boot. So before it restarts, the install reads the versions
   `core.schema_versions` holds and writes them to
   `<install-dir>/fleet.prev.schema`, beside the `fleet.prev` they describe.
   It reaches the database the way `fleet serve` does: `DATABASE_URL` or the
   `DB_*` parts from the environment or the env file, else the localhost
   defaults. If the gate fails it stops the service, puts `fleet.prev` in
   place (so a `fleet` command opening a store meanwhile is refused instead
   of migrating up again), reads the versions again (5 tries, 3 s apart) and,
   when versions appeared since, runs the down migrations of the binary
   running the install back to the newest recorded version — then starts
   `fleet.prev`. That binary is the new release, as `fleet update` runs it,
   so it ships those down migrations. Each down migration's lock waits are
   bounded (60 s), so a `DROP` stuck behind a long reader (a `pg_dump`) fails
   with "lock timeout" naming the migration instead of running out the
   rollback's time. A release that applied nothing has nothing undone; the
   database is still read once more to be sure. A `fleet.failed` left by an
   earlier failed install is removed when an install starts, so a rollback
   only ever puts back the binary it just moved aside.

   - **What the undo drops.** A down migration removes what its up migration
     added (new tables, columns and allowed values), so whatever the failed
     release wrote into those during its readiness window is lost. Data an up
     migration rewrote in place is **not** put back — 0200 backfilled
     `approval_mode` from `auto_approve`, 0201 turned `autonomous` into
     `auto` — and the previous binary runs on it as it is. No backup is taken
     first (`fleet backup --db=all` before an update you are worried about;
     the `fleet-backup.timer` takes one daily).
   - **The install needs the versions before it starts.** With an automatic
     rollback possible (a restart, a binary to go back to, no
     `--no-rollback`), an install that cannot read them refuses before
     changing anything (exit 8) — it could not know what to undo. Fix the
     connection, or install by hand with `--no-rollback`. Without a rollback
     armed (`--no-rollback`, `--no-restart`) the read is a short best effort
     (quiet with `--no-restart`, where Postgres may not be up yet) that only
     feeds the record.
   - **When the undo cannot run, the new binary stays.** If the versions
     cannot be read after the failed gate, a down migration fails, the
     versions that appeared are not all newer than the recorded ones, the
     database recorded none before, the service cannot be stopped on its
     own, or the new binary cannot be kept as `fleet.failed` (its way back)
     or `fleet.prev` cannot be put in place, `fleet.prev` would refuse the
     database (or the rollback cannot proceed safely); the new binary goes back,
     is restarted, and the install exits 7 (ready now) or 10 (still not
     ready). The same happens when the install is run by hand with an older
     binary (`sudo fleet release install` from `/opt/fleet/fleet`): it does
     not ship the new versions' down migrations, so its undo is refused.
     update.sh reports that the box was NOT rolled back.

   | Exit | `fleet release install` / `rollback` |
   | --- | --- |
   | 0 | done |
   | 2 | usage |
   | 4 | install rolled back: the previous binary is live again (any migration the new one applied undone) |
   | 5 | failed — read the message |
   | 6 | another install or rollback holds the install dir |
   | 7 | install NOT rolled back: the new binary was kept, restarted, and is ready |
   | 8 | refused before changing the live binary, `fleet.prev`, the database or the service (verification, free space, unreadable database versions, …); an install may already have removed an earlier failed install's `fleet.failed` |
   | 9 | rollback refused: needs `--migrate-down` (or, with `--no-restart`, a manual `fleet migrate down`) |
   | 10 | install NOT rolled back: the new binary was kept and restarted, and is not ready |

7. swap `/usr/local/lib/fleet` for the new release's files, once the new
   binary is live. After an automatic rollback the old files stay. If the swap
   itself fails, update says so and exits non-zero with the new binary running;
   `sudo fleet doctor` puts the files in place.

**No systemd, or no fleet unit (a custom supervisor).** Update still installs
the verified binary — the same atomic swap, `fleet.prev` kept — but cannot
restart it: `fleet release install --no-restart`. It says so and does not
print the success banner; restart fleet with your supervisor, and if it does
not come up, `fleet release rollback --no-restart` then restart again.

**Where nothing unverified can run.** The release's staging dir lives under
the root-owned release cache (`/var/cache/fleet/release/<tag>`) and must be private — owned by root, mode 0700, every parent
closed to other writers or sticky — or fetch, sandbox and install refuse it.
Every staged file is opened without following links and must be a private
regular file; `SHA256SUMS` and its signature are verified on a private copy of
the exact bytes that are then parsed; the binary is hashed from an open
descriptor and installed by copying from that same descriptor (hashed again
while copying) — it is never reopened by name after it was verified. The
operator scripts come out of that verified binary, so no script of a release
runs before its signature was checked, and none comes from a git tag.
The pinned cosign itself runs only from a private cache (an operator-supplied
`FLEET_COSIGN_BIN` is copied in from the bytes that were hashed), and the
install dir must be writable by root alone.

## The client bundle

An update brings two things, a release and a client bundle commit, and the
service needs both to fit ([ADR-0140](adr/0140-an-update-checks-the-client-bundle-first.md)).

**Before the commit is live**, `fleet update` fetches it, lays it out in a
private copy under the release cache, local edits included, and asks the release
it is about to install:

```sh
fleet validate-config --boot-bundle --bundle-path <dir>   # you can ask too
```

This answers one question: would the server start with this bundle, given the
environment of the fleet unit (its env files included, minus what
`UnsetEnvironment=` removes)? It reads files only: no
network, no database, nothing from the bundle runs, and no value is printed.
Exit 0 yes, 8 no (with the reasons), 9 only the LLM providers cannot be built
from the files (one configured in the admin UI may stand in), 10 not known: a
variable seems to be missing, and fleet is not started by a systemd unit that
says where all its variables come from (or the case below), 1 the check could
not run. It does not test connectors, the sandbox image or keys; that is
`fleet validate-config` and `fleet mcp test`.

The copy is judged as if it were in the checkout's place (`--in-place-of
<checkout>`). A symlink, a `plugin_roots` entry or a `sandbox.containerfile` that
leads into the checkout, by an absolute path or through a variable, means the
new commit's file, and one that leaves it (`../shared`) starts from there. The
symlinks of the copy are rewritten for this, never those of the checkout. One
thing cannot be judged that way: a directory outside the bundle that the bundle
leads to and that leads back into the checkout (or has more than 20000 files to
look through). Then the answer is 10, not known, unless the manifest itself does
not parse.

- **The new commit fails** (or uses a removed variable): it is not taken. The
  update prints the commit and the reason, installs the release with the bundle
  the box already runs, and exits 3. The next update tries again.
- **The bundle the box runs fails** with the new release: the update stops.
  Nothing is installed and the service is not restarted.
- **The check cannot tell** (9, 10 and 1): the update says so and goes on, as it
  does without the check. For providers left to the admin UI it says so only on
  the commit that does it.

The checkout then moves as `git pull --ff-only` moves it: hooks, tags and, with
`submodule.recurse=true`, submodules included. Two things differ. A commit that
brings a file git ignores in the checkout is refused by git, by name, instead of
replacing the file (exit 3). And a local edit in the way of the commit is a
refusal also where git is set to stash it (`merge.autoStash`, `rebase.autoStash`).

A pin (`--pin`) that cannot be checked out for one of these reasons, or because
the ref does not exist, exits 3 too.

The check holds for pins, `--no-pull`, a bundle that is not a git checkout
and the generic bundle: whatever the service would load is checked.
`bootstrap.sh`, re-run on a box that has a checkout, asks before moving it too.

**When the release does not come up**, the bundle goes back together with the
binary, before the previous one starts: the checkout to its earlier commit and
branch, its submodules to theirs, the sandbox image and what `update` recorded about it, the connectors'
Python packages when `mcp/requirements.txt` had changed (best effort, three
minutes), and the generic bundle to the previous release's. That one goes to the
directory the service loads then: an update that moves an old bare install onto
the copy in its state directory leaves the service there after a rollback too,
with the previous release's files in it. The same happens
when the update stops between the pull and the install, and in a reinstall of
the live release that does not come up with a new bundle commit (exit 11).

`fleet release rollback`, run later, does it too, from the record kept as
`/opt/fleet/fleet.prev.bundle`; run twice, it returns to where you were.

**Stopping it.** After Ctrl-C (or `SIGTERM`), `fleet update` says that it is
putting the bundle back and waits for it, 20 minutes at most; pressing it again
does not cut that short. When the SSH session closes, the same happens before
the install. From the install on, the update goes on to its end instead and
writes the rest of its output to `update.log` in its state directory
(`/etc/fleet/state`). `fleet release install` and `fleet release rollback`
finish as well.

After a kill or a power loss nothing goes back by itself: the new bundle commit
may already be in place under the previous release. Run `fleet update` again.
Its own rollback then goes to the bundle from before both runs, as long as it
was fleet that moved the checkout and the service has not become ready since. If
a person moved it, or the service may have come up on the new commit (without a
systemd unit nobody can say), the bundle the box runs now is the one to go back
to.

A `fleet release rollback` that was cut off, while it waits for the service
included, is finished by running it again (`/opt/fleet/fleet.rollback.pending`
says what it was doing). One that ended, well or not, is over: the next one
returns to the release it left. An update after a cut-off rollback keeps what
belongs to the previous binary, the database versions of a
`rollback --migrate-down` included.

**What a person changed is left alone.** The checkout stays where it is when

- a tracked file is edited in it, or in a submodule that would have to move,
- going back would overwrite a file git does not track there, ignored or not,
- it, or a submodule, is at a commit the update did not put there, or
- the service no longer loads it.

The rollback of the binary goes on, and the output says what stayed, why, and how
to move it by hand: what to put aside or keep first, and a command that stops
instead of replacing a file. What an update does write over is its own stamp files
and a staged or built-in copy of the generic bundle, which come from the release.

Limits: the previous sandbox image stays on disk until the next update (tag
`localhost/fleet-sandbox-held`). A rollback run by a release from before
ADR-0140 and a downgrade to a release from before ADR-0132 do not put the bundle
back. A box that was moved off the generic bundle of an old source checkout gets
that one back only while the checkout is there, when its previous release is from
before ADR-0132. The files of a submodule the bundle gained stay behind, untracked. Kubernetes has no `fleet update`, so
none of this applies there.

## Roll back

```sh
sudo fleet release rollback             # fleet.prev ↔ fleet, restart, /readyz gate
sudo fleet update --tag <older> --allow-downgrade   # any release still published
```

`rollback` swaps the two binaries, so running it twice undoes itself, and
gates on the address the deployment listens on (`FLEET_SERVER_ADDR` /
`FLEET_TLS_MODE` from the env file, unless `--server-addr` or `--health-url`
says otherwise). `rollback` also puts that binary's operator files back at `/usr/local/lib/fleet`
(a release from before ADR-0132 has none, so the current ones stay), and the
client bundle back to the commit it was on ([The client bundle](#the-client-bundle)).

**Rolling back past a migration.** When the database holds migrations above
the versions `fleet.prev.schema` records (the release you are leaving
migrated it), `fleet.prev` would refuse the database, so `rollback` refuses
first, changing nothing (exit 9), and names the version. Unlike the automatic
rollback, which undoes what a release that never became ready wrote within
its readiness window, a rollback you run later undoes migrations whose tables
and columns hold real data by then, so it is opt-in:

```sh
sudo fleet backup --db=all              # keep this dump
sudo fleet release rollback --migrate-down
```

`--migrate-down` stops the service, swaps the binaries, runs the down
migrations of the binary running the command (`/opt/fleet/fleet`, the newer
one) to the recorded version, starts and gates.
If a down migration fails, the swap is undone and the newer binary restarted;
if the swap itself fails, the newer binary is restarted. With `--no-restart`
the command never touches the schema (the service is not its to stop): stop
fleet, run `fleet migrate down --to <version>` with the live binary, then
`fleet release rollback --no-restart`. Rolling forward again needs nothing:
the newer binary migrates up on start.

**No record, or a database it cannot read.** Without `fleet.prev.schema`
(a `fleet.prev` installed by a release before the record existed, or an
install that could not write it) nothing says which versions `fleet.prev`
ships, and swapping blind would start a binary that refuses the database if
the release you are leaving applied a migration. So `rollback` refuses (exit
8, nothing changed), as it does when the database cannot be read. Choose
explicitly:

```sh
# the schema is compatible (that release applied no migration):
sudo fleet release rollback --without-schema-check
# it is not: take it down first, with the live (newer) binary
sudo systemctl stop fleet && sudo fleet backup --db=all
sudo /opt/fleet/fleet.prev migrate status        # lists the versions it does not ship (REFUSED)
sudo fleet migrate down --to <the newest version fleet.prev ships>
sudo fleet release rollback --without-schema-check
```

`--without-schema-check` swaps the binaries only — you assert the schema is
compatible — and writes a record for the binary that becomes `fleet.prev`
when it can read the database. It cannot be combined with `--migrate-down`.

What this does **not** cover:

- **`--without-schema-check` is your assertion.** If it was wrong, the
  previous binary refuses the database (`journalctl -u fleet` shows
  "Refusing to downgrade" naming the versions): stop fleet, run
  `fleet migrate down --to <the newest version that binary ships>` with the
  newer binary (now `fleet.prev`, e.g. `sudo /opt/fleet/fleet.prev migrate
  down --to <v>`), and start it again. A rollback by a release before this
  check (the live binary predates it) still swaps binaries only.
- **`fleet update --tag <older> --allow-downgrade` across a migration.** The
  older binary is the one running that install, and it does not ship the down
  migrations of the newer versions, so it fails its gate and the install rolls
  back to the newer binary (which needs no undo). To really go back, run
  `fleet migrate down --to <the older release's newest version>` with the
  current binary first (fleet stopped), then the downgrade.
- **Kubernetes.** `helm rollback` only changes the image; the chart has no
  migration job or hook, so an older image refuses a database a newer one
  migrated and the pod crash-loops. Before `helm rollback` past a release that
  shipped a migration, scale the Deployment to 0 and run `fleet migrate down
  --to <v>` with the **newer** image against the same database (and secret),
  then roll back ([DEPLOYMENT-KUBERNETES.md](DEPLOYMENT-KUBERNETES.md)).

`fleet migrate status`, run with the older binary or image, lists the
versions it does not ship as `REFUSED`; the `--to` version is the newest
applied version below them.

**Retention.** The newest ten GitHub release objects are kept (they carry the
downloadable files); images stay in GHCR for every tag; tags are permanent;
each box keeps one previous binary.

**Releases are immutable.** A re-run of release.yml never rebuilds a tag that
published: the tag job skips a complete release, and REFUSES — loudly, for a
human — a partial one (a draft, a release without `SHA256SUMS`, or GHCR images
under the tag with no complete release), because a rebuild would put different
bytes (a newer base layer or RPM) under a tag boxes already verified. The
publish job checks GHCR again right before it pushes
(`scripts/release-ghcr-gate.sh`), and nothing is ever pushed over an existing
tag: a tag holding another build's image (compared by config digest) refuses
the publish, while one holding THIS run's images is reused as is. That makes
a publish that failed after pushing (a Sigstore outage while signing)
resumable: **"Re-run failed jobs" on the original run** re-runs the publish
job on the same build artifacts, finds its own images, signs them again (a
second signature on the same digest is harmless) and publishes. "Re-run all
jobs" rebuilds, so the tag job refuses it; for anything else, delete the
partial publish and re-run, or let the next green push release. A re-run uses
the workflow file of the ORIGINAL run, so it resumes only on a release.yml
that already has the gate.

**Transient Sigstore and registry failures retry.** Every cosign `sign`,
`attest`, `sign-blob` and image `verify` in the publish job goes through
`scripts/retry-transient.sh`: 5 attempts over about three minutes, ONLY on a
5xx, a timeout or a dropped connection — a refused signature fails at once.
Each SLSA provenance step (an action, which cannot be wrapped) gets one retry
after a minute.

**Tagging.** Tagging retries with jittered backoff until an ordinal is free
(40 attempts as a backstop), so any number of green pushes landing together
all get tagged — but only a rejection that IS contention (the tag already
exists, a non-fast-forward: `scripts/release-push-rejection.sh`) retries; any
other refusal stops at once with its reason. One refusal is expected and
handled: GitHub will not let the job's token create a ref that would add or
change a workflow file relative to the default branch, so once a NEWER commit
on main has changed `.github/workflows/`, an older green commit cannot be
tagged at all. The tag job checks for exactly that before it pushes (the
commit is not main's tip and its workflow files differ from the tip's) and
skips the commit as **superseded**, with a notice: nothing is built or
published for it, and the newer commit's release, which contains it, covers
it. This amends "every built tag publishes" below: a superseded commit is
never tagged, so never built. (Creating the tag through the REST refs API
instead is not attempted: nothing documents it lifting the rule for an App
token.)

Overlapping runs both publish: a tag a newer one overtook while it
was building still gets its release, so no signed image is left without a
release naming it. The Latest mark follows the newest successfully
PUBLISHED release (non-draft, with `SHA256SUMS`;
`scripts/release-newer-published.sh`), checked before and after the create —
not the newest tag, so a newer tag whose build failed does not keep a complete
release from being Latest. The `:latest` image tags follow the same rule but
are moved only by the serialized `promote-latest` job
(`scripts/release-promote-latest.sh`), which never promotes "its own" run's
release: overlapping publish jobs cannot move `:latest` back to an older
digest or leave `fleet:latest` and `fleet-sandbox:latest` on different
releases. Retention counts published releases.

## Sandbox images and client bundles

| Bundle ships | What the box runs |
| --- | --- |
| no Containerfile (none at `sandbox/Containerfile` and none named by `sandbox.containerfile`), or the generic build context unchanged (its Containerfile, `requirements.txt` and `requirements.in`, and no other file) | the release's signed `fleet-sandbox`, pulled by digest and tagged as the bundle's `sandbox.tag` |
| its own Containerfile starting `ARG FLEET_SANDBOX_BASE` / `FROM ${FLEET_SANDBOX_BASE}` | built on the box on top of the verified release image; rebuilt when a release moves the base |
| any other Containerfile | built on the box from its own base, as before (with the max-age freshness backstop) |
| `sandbox.image` in its manifest | that image; nothing is pulled or built here |

The Containerfile is the manifest's `sandbox.containerfile` (relative to the
bundle) when set, else `sandbox/Containerfile` — resolved by one helper
(`scripts/lib/sandbox-bundle.sh`) that `build-sandbox-image.sh`, `bootstrap`
and `update` share. A manifest that names a Containerfile which does not exist
stops the run; the generic image is never used in its place.

A bundle that customizes nothing should ship **no** Containerfile and name
none, keeping only `sandbox.tag`; every fleet box's bundle now does. `update`
and `bootstrap` never build such a bundle's sandbox: they pull the release
image. When it cannot be pulled, `update` keeps the image already in the
service user's store, or stops before installing when there is none, and
`bootstrap` warns that the box has no runnable sandbox image. Only a by-hand
`scripts/build-sandbox-image.sh` run — CI, release.yml, or an operator
rebuilding on purpose — builds fleet's own `config/default` Containerfile
under the bundle's `sandbox.tag`. A copy of the generic Containerfile that has
drifted from fleet's (an old boilerplate) counts as a custom image and is
built on the box, so delete it rather than keeping it in sync.

A bundle that **does** ship its own Containerfile is still a supported
feature, and it is still built on the box (layered on the release image when
it declares `ARG FLEET_SANDBOX_BASE`). That build is of the bundle's sandbox
image, not of fleet, and needs only podman; ADR-0101 left it in place.
`update` rebuilds it when anything in its build context changes — the
Containerfile or any file beside it (a `requirements.txt`, a script it
copies), compared by one hash of the whole directory: relative paths (the
Containerfile's own name included), file contents, directories (an empty one
too) and permission bits (`mode & 0755`, so a
`chmod +x` counts but a umask-dependent group/other write bit does not). A
Containerfile that is a symlink also counts by the bytes it resolves to,
inside the context or not. It
excludes nothing: `.git`, `.containerignore` / `.dockerignore` and the paths
they name all count, even though the build never sends the ignored ones.
Erring that way costs at most an extra rebuild, never a stale image. The
trade-off is a context that holds often-changing files the build ignores (a
Containerfile at the bundle root, beside the bundle's `.git`): it rebuilds
whenever they change. The default `sandbox/` directory holds only the build's
own files and is unaffected. The first update from a release that hashed the
context differently (only the Containerfile, or an earlier context format)
rebuilds once. A context that cannot be hashed completely (an unreadable
file, a root-squashed NFS bundle) fails closed: `update` names the path,
rebuilds, and records no hash, and such a context never counts as the
release image. With a prebuilt `sandbox.image` nothing is built or compared,
so the context is not hashed at all.

After pulling a new release image by digest, `update` removes the previous
one (it keeps its `@sha256` name, so `podman image prune` never would),
without `--force`. The same goes for a custom build's previous
`FLEET_SANDBOX_BASE` digest once a rebuild has moved to a new one, and for
the image left under the old `sandbox.tag` when the bundle renames it. A box
that changes sandbox mode (release image, custom build with or without
`FLEET_SANDBOX_BASE`, prebuilt `sandbox.image`) queues, once, what the mode it
leaves held: the release digest when it stops running the release image, the
base digest when it stops layering on one, and the old tag when it moves to a
prebuilt image. A prebuilt image itself is never removed. When a
container still uses it, the removal is refused and the ref is kept in
`sandbox-image.reclaim` under the state directory; `update`
retries every listed ref after the service restart and on each later run, and
drops it once it is removed or gone. The current release ref, the bundle's
tag, a custom build's base, the manifest's prebuilt `sandbox.image` and their
images are never removed: a listed ref that names one of them is skipped but
stays listed, and is removed once it is no longer current.

A bundle Containerfile that only adds packages should become:

```dockerfile
ARG FLEET_SANDBOX_BASE=ghcr.io/elcanotek/fleet-sandbox:latest
FROM ${FLEET_SANDBOX_BASE}
RUN microdnf install -y <packages> && microdnf clean all
```

The default value is only for building it by hand; update and bootstrap always
pass the verified digest reference. `publish-sandbox-image.yml` still publishes
a bundle's image under its own name, and refuses
`ghcr.io/elcanotek/fleet-sandbox`, which belongs to release.yml.

## Kubernetes

The Helm chart defaults to `ghcr.io/elcanotek/fleet` and
`ghcr.io/elcanotek/fleet-sandbox`. The chart attached to a release is
stamped with that release's signed image digests (`image.signedDigest`,
`sandbox.signedImageDigest` — release.yml runs `scripts/helm-stamp-digests.sh` before
`SHA256SUMS` covers the chart), so it deploys both images BY DIGEST
(`repository@sha256:…`), the exact bytes the release signed, with no image
values. The tag (`image.tag`, defaulting to `v<appVersion>`) is only the
fallback for an unstamped chart from a checkout, which then needs `image.tag`;
CI renders a stamped chart and requires the digest form. The signed digests
apply only to the official repositories: an overridden `image.repository` or
`sandbox.imageRepository` (your own image, a mirror) is deployed by its own
`image.digest` / `sandbox.imageDigest` when set, else by tag, and the install
notes warn that it is not digest-pinned.
See [DEPLOYMENT-KUBERNETES.md](DEPLOYMENT-KUBERNETES.md) for verifying the
images and building a bundle image `FROM` them.

## Verifying by hand

```sh
TAG=v2026.11.07.3
for f in SHA256SUMS SHA256SUMS.sigstore.json fleet-linux-amd64; do
  curl -fsSLO "https://github.com/ElcanoTek/fleet/releases/download/$TAG/$f"; done
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity https://github.com/ElcanoTek/fleet/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
gh attestation verify fleet-linux-amd64 --repo ElcanoTek/fleet      # SLSA provenance
cosign verify-attestation --type https://github.com/ElcanoTek/fleet/sbom-reference/v1 \
  ghcr.io/elcanotek/fleet-sandbox@sha256:<per-arch digest> \
  --certificate-identity https://github.com/ElcanoTek/fleet/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  | jq -r '.payload | @base64d | fromjson | .predicate.sbom'   # names the SBOM asset and its SHA-256
# The SBOM itself: download the named asset, then check its hash against BOTH
# the signed SHA256SUMS and the attested digest (sha256sum -c above skipped it
# with --ignore-missing because it was not downloaded yet).
SBOM=fleet-sandbox-image-linux-amd64.spdx.json   # the asset the attestation names
curl -fsSLO "https://github.com/ElcanoTek/fleet/releases/download/$TAG/$SBOM"
grep " ${SBOM}\$" SHA256SUMS | sha256sum -c -                # matches the signed sums
sha256sum "$SBOM"                                               # compare with .predicate.sbom's sha256
```

The SBOM files are release assets, so they share the release's retention:
when an old release is pruned, its SBOM URLs stop resolving, while its GHCR
images and their attestations remain (the attested SHA-256 still identifies
the SBOM if you kept a copy).

## Knobs

| Variable | Effect |
| --- | --- |
| `FLEET_RELEASE_BASE_URL` | asset mirror (`<base>/<tag>/<file>`); signatures, not the URL, are trusted |
| `FLEET_RELEASE_LATEST_URL` | the "newest release" endpoint (GitHub's API by default) |
| `FLEET_COSIGN_URL` / `FLEET_COSIGN_BIN` | where the pinned cosign is downloaded from / a local copy — either must hash to `cosign.lock` |
| `FLEET_SIGSTORE_TRUSTED_ROOT` | a Sigstore `trusted_root.json` for offline verification |
| `FLEET_RELEASE_CACHE_DIR` | cosign + TUF cache (default `/var/cache/fleet` as root) |
| `FLEET_HEALTH_TIMEOUT` | seconds `fleet update` waits for `/readyz` (default 90) |
| `FLEET_UPDATE_TAG`, `FLEET_UPDATE_ALLOW_DOWNGRADE` | env forms of `--tag`, `--allow-downgrade` |

## How pins are kept current

Every pinned input of the release images and the workflows has an automated
update path, and `scripts/check_pins_test.go` fails CI when one does not.
Dependabot (`.github/dependabot.yml`, monthly, 7-day cooldown) covers what it
can read; `.github/workflows/pins-update.yml` (monthly, after Dependabot) runs
`scripts/update-pins.sh` over `scripts/lib/pins.tsv` for the rest and opens one
PR (or, where Actions may not open PRs, pushes the branch and files an issue
linking it).

| Pin | Where | Updater |
| --- | --- | --- |
| fedora-minimal base, tag + digest | `deploy/fleet.Containerfile`, `config/default/sandbox/Containerfile` | Dependabot `docker` (`/deploy`, `/config/default/sandbox`) |
| Python for the images, hash-locked (`--require-hashes --no-deps`) | `deploy/python/requirements.txt`, `config/default/sandbox/requirements.txt` (compiled from the `requirements.in` beside each) | Dependabot `pip` (re-compiles the lock with hashes) |
| GitHub Actions, by commit SHA | every workflow | Dependabot `github-actions` (`/`) |
| `COSIGN` — the verifier boxes and release.yml run | `internal/release/cosign.lock` | `update-pins.sh`: the new `cosign_checksums.txt` must carry Sigstore's keyless signature, verified by the cosign already pinned; both binaries hash-checked |
| `GRYPE` | `ci.yml`, `grype-scheduled.yml`, `release.yml` | `update-pins.sh`: checksums file, its keyless signature (anchore's release workflow), the asset's SHA-256 |
| `GITLEAKS`, `ACTIONLINT`, `KUBECONFORM`, `GOLANGCI_LINT` | `ci.yml` | `update-pins.sh`: checksums file and the asset's SHA-256 (upstream publishes no signature) |
| `RUFF`, `SEMGREP` (`pip install x==v`) | `ci.yml`, `semgrep.yml` | `update-pins.sh`: newest final PyPI release past the cooldown |
| `CODEQL_BUNDLE` — the CodeQL bundle each Analyze leg runs, per-language SHA-256 | `.github/codeql-bundle.lock`, read by `codeql.yml` | `update-pins.sh`: follows the `github/codeql-action` commit Dependabot pins — that commit's `src/defaults.json` names the version; each bundle must match GitHub's published asset digest. `scripts/check_codeql_bundle_test.go` fails while the lock names a different action commit (fix on a Dependabot PR: `PINS_ONLY=CODEQL_BUNDLE scripts/update-pins.sh`) |

Any tracked file that restates a pin's version (the golangci-lint and gitleaks versions in `ONBOARDING.md`, `docs/TESTING.md`, `docs/PR-STEWARDSHIP.md` and the steward skill; the actionlint and ruff install lines in the `Makefile`) is listed in `scripts/lib/pin-docs.tsv`, and `update-pins.sh` rewrites it in the same PR, so that PR needs no hand edits. `TestPinnedVersionsInDocsAreListedAndCurrent` (`scripts/check_versions_test.go`) fails on a listed copy that disagrees with its pin, and on any tracked file that states a pinned tool's version without being listed, except named historical exemptions.

The Playwright browser is not a pin: the control-plane image never downloads
one (`PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1`); fleet's browser runner launches the
distribution's `chromium-headless`.

**RPMs are not version-pinned, deliberately.** The images install Fedora
packages with `microdnf`, which checks every package's GPG signature against
Fedora's keys; the exact versions each release installed are in its SBOMs.
Pinning NEVRAs would break the release build whenever Fedora's `updates`
repository drops a superseded build (it keeps only the newest), would block
the security fixes the Grype gate demands, and has no updater Dependabot or
`update-pins.sh` could run. The pinned base digest plus immutable releases
(above) is what makes a published release's bytes final.

**CVE scanning.** CI's Grype job scans both release images — the sandbox and,
built around a placeholder binary, the control-plane image (the fleet binary's
Go modules are govulncheck's) — and blocks on a fixable CRITICAL/HIGH finding
in a Fedora RPM or in a package the build pip-installs under `/usr/local`
(Python dist-info that Fedora RPMs ship stays report-only:
`scripts/check-grype-policy.sh`). The release itself scans what it publishes:
the publish job runs the same pinned Grype and policy over all four
`*.oci.tar` archives (both images, amd64 and arm64) before anything is pushed
or signed, and a violation fails the release.

## No on-box build (2026-11-07, ADR-0101)

The `--from-source` path this design first kept for development boxes is gone.
Once all twelve fleet boxes ran signed release v2026.11.07.21 with
artifact-based updates, and Go, Node and their caches had been removed from
every box, [ADR-0101](adr/0101-remove-the-on-box-build.md) deleted it:

- `update.sh --from-source`, `bootstrap.sh --from-source`,
  `FLEET_UPDATE_FROM_SOURCE=1` and `FLEET_BOOTSTRAP_FROM_SOURCE=1` stop with a
  message that names the removal. `FLEET_UPDATE_FROM_SOURCE=0` is still
  accepted, because an `update.sh` from before the removal forwards it when it
  re-executes the new copy. Both variables are listed as retired in
  [CONFIGURATION.md](CONFIGURATION.md).
- `update.sh` no longer verifies a first release with the shell verifier when
  the installed fleet predates `fleet release`. Such a box (a from-source
  install that never took a release) is told to re-run `bootstrap.sh
  --enable-service` with its original flags; bootstrap is idempotent and
  installs the release over the existing install.
- An update that cannot reach origin or GitHub, or finds no published
  release, stops and changes nothing; it has no build to fall back to.
- Doctor's root-cache reclaim covers the dnf cache only; the Go and npm caches
  it also swept came from on-box builds.

`make build` and `make web` are unchanged developer and CI targets. To run
unreleased code, build it on a development machine.

## What shipped

- release.yml: the build/publish split above, multi-arch binaries and images,
  keyless signatures (binaries, `SHA256SUMS`, images), SLSA provenance
  (binaries and both images), SPDX SBOMs (binaries and images; image SBOMs also
  as signed attestations), the host-executor assertion, the stamped chart,
  retention of ten release objects, `:latest` for the newest release only.
- `internal/release` + `fleet release latest|fetch|sandbox|install|rollback`,
  `fleet version --build-info`.
- `fleet update` installs releases by default; `--check` reports releases.
- bootstrap installs from artifacts; no Go or Node on the box.
- `fleet doctor`: no node toolchain or Go/Node package currency; checks the
  installed binary's build info, `fleet.prev`, and installed vs newest release.
- Helm defaults to the published images.
- Deleted: `scripts/lib/node-version.sh`, `scripts/lib/node-release-keys.*`,
  `scripts/update-node-release-keys.sh`, `scripts/fleet-upgrade.sh` (its
  backup/readiness/rollback is `fleet release install`), `doctor --node`,
  `update --no-node-repair`, `docs/NODE-TOOLCHAIN-HANDOFF.md`, and the
  keyring half of the node reminder workflow.
- Fixed on the way: `update.sh --no-pull` on the command line used to fetch
  anyway (only the env var skipped it).

## Deviations from the issue

- **"Move what remains worth keeping into `fleet` subcommands."** The part that
  is the update itself — fetch, verify, swap, health gate, rollback — moved into
  Go (`fleet release`). The rest of `update.sh` (drain gate, the two git
  checkouts, bundle staging, unit/Caddyfile adoption, timers, web-tier
  housekeeping) stays shell: it is host orchestration with its own tests, and
  porting it would be a rewrite with no behaviour change. This is a decision,
  not a deferral.
- **"Substantially smaller."** The operator shell shrinks by about a thousand
  lines net (the node resolver, keyring tooling, `fleet-upgrade.sh`, doctor's
  node repair, the build paths), but `update.sh` and `bootstrap.sh` themselves
  are about the same size: the build paths they lost were replaced by the
  release and sandbox-image steps.
- **Provenance is published and verifiable, but the updater enforces the
  signatures, not the provenance.** Signatures (on `SHA256SUMS`, the binary and
  the image) carry the same workflow identity the provenance would; the
  provenance adds build metadata that operators can check with
  `gh attestation verify`. The provenance is generated in the publish job (the
  one with `id-token`), so its builder is release.yml's run rather than the
  build job specifically; its source is the release commit (above).
- **Retention** changed from one release object to ten (ADR-0059's "newest
  only"): release objects now carry the downloadable files.
