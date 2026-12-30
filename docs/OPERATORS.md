# Operating fleet

> Operator runbook: the env file, the client-config checkout, and every lifecycle verb in detail. Part of the [fleet README](../README.md).


The operator lifecycle is **bootstrap → update → status**, one box. The server
runs via `fleet serve` (bare `fleet` also serves, for back-compat); all other
verbs are the operator CLI. (The `fleet-admin` shim was removed —
[ADR-0060](adr/0060-remove-the-fleet-admin-shim.md); `fleet update` and
`fleet doctor` delete a copy left on a box by an earlier install.)
Every verb is idempotent and exposed both as a shell script
(`scripts/`) and as a `fleet` subcommand that wraps it, so a re-run converges on
the same state rather than double-applying. None of them ever run application
migrations — the service self-migrates on start (the one migration runner,
[MIGRATIONS.md](MIGRATIONS.md)). `make install` puts the `fleet` binary on PATH.

For a terminal chat with the agent, `fleet chat` opens a Bubble Tea TUI that
streams replies from the running server's chat API (or `fleet chat --message
"…"` for a one-shot, scriptable turn) — same governed run loop and sandbox as the
web chat, just a CLI front-end for power users. **It authenticates with a user
API key** (ADR-0108): mint one on the box with `fleet sched apikey create
my-cli --type user --user you@org` (for an existing account: the key is
bound to it, and a later account under the same email is not its — such a
key is refused with `key_predates_account` and needs a new one), save it to
`~/.config/fleet/api-key` (mode 0600), and run `fleet chat`. The key is read from `--key-file`, else
`$FLEET_API_KEY`, else that file, and is never accepted on argv; the server
acts as the key's account (`--email` only checks it). The server address is
still read from the server's env file (`$FLEET_ENV_FILE`, else `.env.local`,
else `/etc/fleet/fleet.env`) or `--env-file <path>`. The shared
`FLEET_SERVER_TOKEN` it used to read there is retired: `--token-file` is
refused with an error naming the replacement. With no `--model`, a new
conversation starts on the workspace default the server advertises (the same
slug the web picker starts on); resuming with `--conversation <id>` keeps the
model stored on that thread, and `/model <slug>` switches mid-session.
Both interactive and one-shot modes require a terminal SSE lifecycle event:
server-reported turn/model errors and an interrupted stream are failures, and
one-shot mode exits nonzero so automation cannot mistake a partial answer for
success. One-shot mode prints the conversation id to stderr (`conversation:
<id>`) so scripts can resume the thread — stdout carries only the agent's
prose.

`fleet acp` is the same client with a protocol in front of it: an Agent Client
Protocol agent on stdin/stdout, for ACP clients such as Zed or JetBrains to
launch. It resolves the token and `--email` exactly like `fleet chat`, and
each prompt is one turn on the running server. Give it a dedicated bot user,
because every ACP turn runs as that identity. Buzz's `buzz-acp` expects an
agent to post its own replies, so it launches `fleet acp` through
[`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge), a
separate adapter that is not part of fleet (see "Buzz" in
[`docs/ACP.md`](ACP.md)). Details: [`docs/ACP.md`](ACP.md).

Critical tools (send an email, schedule a task, a bundle-declared deploy) stage
an approval card, and the TUI is a full participant in that flow: the card's
summary renders in the transcript with the pending count in the status bar,
`/approve` runs the oldest staged action and `/deny` refuses it (the staged
tool's own outcome — task id, send confirmation — prints on approve), and a
staged call's tool line reads `⏸ awaiting approval` rather than a misleading
failure. Scripts settle cards without a terminal: one-shot mode prints every
staged approval id to stderr, and `fleet chat --conversation <id> --approve
<approval-id>` (or `--deny`) resolves it and prints the outcome.

A memory fleet saves by itself is announced in the transcript, and `/undo-memory`
takes back the latest one (repeat it for earlier ones); one-shot mode prints the
notice to stderr.

`/approvals` reviews full summaries and expiry deadlines; `/approvals reload`
refreshes them from the server. `/edit {"name":"...","prompt":"...","cron":"..."}`
edits the oldest scheduled-task proposal before approval. `/approve [id] session`
and `/deny [id] session` apply to future calls to that tool in this conversation;
`pattern arg=glob` narrows that policy; a tool the bundle lists in
`agent_policy.critical_tool_no_session_approval` refuses both (the server
answers 400 and the card stays pending). `/resume <conversation-id>` switches
threads and reloads pending cards. Network failures retain cards for retry;
expired or failed actions are reported as errors. See
[Terminal approvals](TERMINAL-APPROVALS.md) for the complete command contract.

Every staged tool automatically prints its complete frozen execution arguments
as escaped JSON before `/approve`; in the interactive terminal an email card
shortens a long body and workspace paths, and `/approvals full [id]` prints the
complete arguments. Truncated or missing snapshots are refused.
One-shot approval retrieves and prints that review before submitting. Patterns match original string argument names
(for example `to_email`, not the summary's `to` label); matching denies win.
Handler-only policies live for the terminal session and settle each server card
individually. Handler-only patterns require the server's `pattern_args` metadata.

```
fleet bootstrap   →   fleet update   →   fleet status / fleet doctor
  (provision a box)   (roll a new version)   (check health / repair drift)
```

> **`bootstrap` and `update` install one signed release; a box keeps no fleet
> source checkout** ([ADR-0132](adr/0132-a-box-keeps-no-source-checkout.md)). They download the
> release's `fleet` binary, verify it (signature by fleet's release workflow,
> checksums, architecture, no host executor) and install it to
> `FLEET_INSTALL_DIR` (default `/opt/fleet`, the unit's `ExecStart` dir); its
> scripts, units and generic bundle are extracted from that binary to
> `/usr/local/lib/fleet`. No Go or Node on the box
> ([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md)). `status`, `restart`, `stop`,
> and `logs` work off the installed binary alone.

## The env file (the one source of credentials)

**Every variable fleet reads is listed in [CONFIGURATION.md](CONFIGURATION.md)**
— its type, default, which section it belongs to, whether it is a secret,
and whether fleet's own env-file loader admits it. That page is generated from
the configuration registry ([CONFIG-REGISTRY.md](CONFIG-REGISTRY.md)), so it
cannot fall behind the code; this section covers how the file is used.

On a box, `fleet config explain [KEY…]` reports each setting's *configured*
value and its source. It draws from the sources it can see:
- the systemd unit's own environment, which outranks your shell
  (`--no-unit` leaves it out);
- your shell's environment;
- the env file;
- alias spellings (the bare `PERSONA` / `PERSONA_DEFAULT`);
- defaults, including one inherited from another setting.

It is not the running server's in-memory configuration: admin overrides made
in the app and values not yet reloaded are not shown. Secrets are always
redacted. With no KEY it lists every setting that is set or carries a note,
and `--all` lists every one, with its default.

**The legacy `CHAT_<X>`/`CUTLASS_<X>` spellings of `FLEET_<X>` settings were
removed** ([ADR-0106](adr/0106-remove-the-chat-cutlass-env-aliases.md)):
nothing reads them, so a setting spelled only that way falls back to its
default. When one is still set, `fleet serve` logs a warning at boot and
`fleet doctor` warns, each naming the `FLEET_` key to rename it to (with
`fleet env edit`, or `fleet config set-env` then `fleet config unset-env`);
`fleet config explain` notes it, and `fleet config set-env` refuses to write
one. The `CHAT_`/`CUTLASS_` names listed in [CONFIGURATION.md](CONFIGURATION.md)
(the chat rate limits, connector wire keys, script inputs) are settings of
their own and keep working.

A single **0600** env file (`FLEET_ENV_FILE`, default `.env.local`; on a box
typically `/etc/fleet/fleet.env`) carries every secret and connection string.
`deploy/fleet.service` `EnvironmentFile`s it, `fleet` parses the same file via
`config.Load`, and the `fleet` operator CLI reads it for MCP account secrets — so process
env and config-loaded values stay in sync. `bootstrap` writes/refreshes the
machine-managed keys in place (preserving your hand-edited lines and comments):

```
DATABASE_URL=postgres://fleet:…@127.0.0.1:5432/fleet?sslmode=disable
FLEET_CLIENT_CONFIG_DIR=/opt/fleet/client      # the client bundle checkout
FLEET_ENV_FILE=/etc/fleet/fleet.env            # so config.Load reads this same file
```

**One database.** fleet keeps both of its stores in the ONE database
`DATABASE_URL` names: the chat store in schema `chat`, the scheduler in schema
`sched` ([ADR-0098](adr/0098-one-database-two-schemas.md),
[ONE-DATABASE.md](ONE-DATABASE.md)). Each store's connections get its schema as
their only `search_path`, and each store creates its schema on first start.
`fleet serve`, `fleet validate-config`, the doctor and every operator CLI verb
resolve the DSN the same way (`config.ResolveDSNs`): `DATABASE_URL`, else the
`DB_*` parts (`DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME`,
`DB_SSLMODE`; with `DB_NAME` set, user `fleet` and `localhost:5432`,
`sslmode=disable` by default). A CLI verb's `--*-database-url` flag wins, and a
flag naming the one database is given the store's schema. A verb refuses to
fall through to the bare localhost defaults when nothing is set.

**The two-database layout is gone (#2049).** The per-store keys
`FLEET_CHAT_DATABASE_URL`, `FLEET_SCHED_DATABASE_URL` and `SCHED_DATABASE_URL`
are no longer read: when one of them is still set (in the environment or the
env file), `fleet serve`, `fleet validate-config` and every DSN-using CLI verb
refuse with an error naming `DATABASE_URL`, `fleet doctor` fails the box, and
`bootstrap.sh` refuses to run. Set `DATABASE_URL` to the one database and
delete the old keys. With nothing configured at all, the bare default is one
database, user and database `fleet` on `localhost:5432`.

`fleet config set-env KEY` upserts one variable as exactly one line (value from
stdin or a hidden prompt; duplicates removed; `0600` and owner kept) — prefer
it over hand-editing. `fleet env` prints this file (the only one — the web UI reads it too) with
secret values masked, and `fleet env edit` opens it in an editor — `$EDITOR`, or an interactive
nano/vim/helix pick — restoring the 0600 mode afterwards; see
[ENV-CLI.md](ENV-CLI.md).

You then add `OPENROUTER_API_KEY`, any listener/admin tokens, the client
bundle's MCP connector credentials, and per-account MCP secrets
(`fleet mcp account set <server> <account> --secret KEY=-`, value via
stdin — never on argv). Account names are **canonicalized**: hyphens and spaces
fold to underscore and case is ignored, so `client-a`, `client_a`, and
`Client_A` all resolve to one credential seat (`<VAR>_CLIENT_A`). Use distinct
base words — not separator tricks — to keep seats apart.

Optional tuning knobs live in the same env file. `FLEET_DISABLE_PROMPT_CACHE=true`
turns off Anthropic prompt-cache breakpoints; leave it unset to keep caching on
(it serves repeated system-prompt tokens from cache at ~10% of input cost). The
breakpoints are only ever emitted for `anthropic/`- and `google/`-prefixed model
slugs — other providers are unaffected by the setting. Cache efficiency is
visible per user in `/admin/stats` (`total_cached_tokens`,
`total_cache_creation_tokens`, `cache_hit_rate_pct`). The legacy
`CHAT_DISABLE_PROMPT_CACHE` / `CUTLASS_DISABLE_PROMPT_CACHE` spellings were
removed (ADR-0106) and are not read.

**Value parsing rules.** Env-file values follow standard dotenv semantics: an
`export ` prefix is tolerated; an **unquoted** value ends at the first ` #`
(inline comment) — quote any value that must contain a literal ` #`, e.g.
`DB_PASSWORD="p@ss #1"`; one layer of matching surrounding quotes is stripped
and the interior kept verbatim (`fleet mcp account set` quotes such values for
you). Quotes are also stripped from process-env values, so a
podman/docker `--env-file` deployment that keeps quotes in place behaves the
same. **Every** numeric/bool/duration knob fleet parses is strict — not just the ones
the config loader consumes (#1119 covered those; #1273 finished the job for the
knobs parsed elsewhere in the binary, such as the scheduler rate limits, the
Kata memory overhead, the agent-runtime thresholds and the SSE/notify/webpush
knobs). An **unset** knob gets its default, but a **set, malformed, or
out-of-range** value refuses to boot with one error naming every offending
variable, its value, the expected format, and — for a knob parsed outside the
loader — the package that reads it (`FLEET_LOCKDOWN_ONLY=enabled`,
`FLEET_MAX_COST_USD=5O` and `FLEET_SANDBOX_KATA_OVERHEAD_MB=lots` all refuse
rather than silently falling back to defaults). Booleans take `1/0, true/false,
yes/no, on/off`; durations take Go syntax (`30s`, `5m`, `1h30m` — a bare
number is an error).

Two things to know about that strictness:

- **A few kill-switches take the narrower Go `strconv.ParseBool` token set**
  (`1/0/t/f/true/false`, plus `TRUE`/`True`) because that is what their reader
  honors: `FLEET_DISABLE_PROMPT_CACHE`, `FLEET_DISABLE_OPENROUTER_MODELS`,
  `FLEET_SCHEDULED_AUTO_COMPACT`, `FLEET_PUSH_ON_TASK_COMPLETE`,
  `FLEET_PUSH_ON_APPROVAL_REQUEST`. `…=on` or `…=yes` is refused with a message
  saying so, instead of being read as `false` the way it used to be.
  `FLEET_CONTEXT_ELIDE_BEFORE_SUMMARY` takes the same token set and is refused
  the same way; it is on unless set to a false value.
- **One knob is deliberately lenient:** `FLEET_OTEL_SAMPLE_RATIO`. A malformed
  ratio does not stop the service (unset/unparseable/`NaN`/`≥1` all mean "sample
  everything", `≤0` means "sample nothing"), because refusing to boot over a
  tracing dial is worse than tracing too much. `fleet validate-config` still
  preflights it and reports a typo as a **warning** rather than a blocking
  failure.

Run `fleet validate-config` to preflight every knob — loader and
out-of-loader, blocking and advisory — before starting the service; config
hot-reload applies the same rules to the knobs it can reload (see
[CONFIG-RELOAD.md](CONFIG-RELOAD.md)).

**It reads the deployment the way the service does, not the way your shell
does.** On a provisioned box the unit's `UnsetEnvironment=` keeps
`FLEET_ENV_FILE` and `FLEET_CLIENT_CONFIG_DIR` out of an operator's shell, so
the preflight verbs (`validate-config`, `mcp test`) resolve the env
file themselves and take the bundle directory from it — `--bundle-path` still
wins, then anything already in your environment, then the file. And because
rootless podman keeps one image store **per user**, **every** sandbox probe —
`podman info`, the image lookup, the OCI-runtime resolution, the allowlisted-egress
network helper, and the `/dev/kvm` gate — runs as the unit's `User=`, exactly as
`fleet status` and `fleet doctor` do, and says whose store the verdict is about.
That matters past the image: a runtime or network helper registered only in the
service user's `containers.conf` boots fine and would otherwise fail a check run
as root. Without both of those, a healthy
box preflighted as two blocking failures — a bundle that "does not exist" and a
sandbox image that was present all along.

**Less-travelled knobs** — the turn timeout, conversation retention, the
connection-pool sizing, the lockdown model list, the verifier and pinned
models and the rest — are in [CONFIGURATION.md](CONFIGURATION.md) with their
defaults; every one is optional, and the default is what an unset value means.

## The client-config checkout

fleet ships **no** client content; it loads a **client config bundle** from
`FLEET_CLIENT_CONFIG_DIR` (default `config/default`, the generic bundle; an
`--enable-service` install with no client bundle runs on a service-owned copy
of it staged at `/var/lib/fleet/bundle`, which `fleet update` refreshes — the
sandbox's SELinux relabel needs a source the unit can write, and the checkout
is not one). A real deployment checks out a client repo and points the
variable at it. `bootstrap
--client-config <git-url[#<sha-or-tag>]|path>` automates this: a **git URL** is
cloned to a stable location (`/opt/fleet/client`, or `./.fleet-client` when
`/opt` is not writable); a **path** is pointed at directly. Either way the
resolved dir is written to `FLEET_CLIENT_CONFIG_DIR` in the env file. An
unpinned URL tracks the remote default branch and `update` fast-forwards it; a
`#<sha-or-tag>` pin (recorded under the state dir, so `update` re-applies it
without sourcing the env file) makes `update` advance only to that exact ref —
or repin at update time with `update --pin <ref>`. Set
`FLEET_CLIENT_CONFIG_VERIFY=1` to additionally `git verify-tag`/`verify-commit`
the pinned ref (fail-closed) when a signing key / allowed-signers is configured.
The bundle also owns the **sandbox** — see below.

## bootstrap — provision a box

```
fleet bootstrap --postgres=local                     # dnf+initdb+pg_hba+\gexec, sslmode=disable
fleet bootstrap --postgres=external                  # validate the DSNs with SELECT 1, sslmode=require
fleet bootstrap --client-config <git-url|path>       # check out / point at a client bundle
fleet bootstrap --enable-service                     # systemctl enable --now the fleet unit at the end
fleet bootstrap --enable-web [--domain <fqdn>]       # also enable the web tier (+ Caddy TLS with --domain); implies --enable-service
fleet bootstrap --tag vYYYY.MM.DD.N                  # install this signed release (default: the release the checkout contains)
fleet bootstrap --dry-run                            # print the plan; touch nothing
```

Under `--enable-service` (and `--enable-web`, which implies it) the credential env
file defaults to `/etc/fleet/fleet.env` — the path `deploy/fleet.service` reads —
so the one-command deploy writes secrets where the unit picks them up. Set
`FLEET_ENV_FILE` to override; plain local/dev runs still default to `.env.local`.

End to end, every run: uninstall Cockpit when `cockpit-ws` is installed
(`dnf -y remove 'cockpit*'`: the Vultr Fedora image ships its root-capable web
login on :9090, and fleet boxes are administered over ssh only;
`FLEET_KEEP_COCKPIT=1` keeps it; never fatal) → make SSH key-only (below) →
**download and verify the signed release** (runtime packages only — no Go or
Node; [RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md)) → ensure the 0600 env file →
resolve the client bundle (`--client-config`) → **the sandbox image** (the
release's signed image for a bundle with no Containerfile or the generic one;
otherwise built on the box with `scripts/build-sandbox-image.sh`, on top of the
verified release image when the Containerfile declares `FLEET_SANDBOX_BASE`;
skipped when the manifest pins a prebuilt `sandbox.image`) → provision the one
role and database (default `fleet`/`fleet`) idempotently via `\gexec` (local)
or validate `DATABASE_URL` (external) → write `DATABASE_URL` +
`FLEET_CLIENT_CONFIG_DIR` into the env file → optionally `enable --now` the
systemd unit. The local-mode role password is generated on the first run and
reused from the env file's `DATABASE_URL` afterwards.

With `--enable-web --domain <fqdn>`, bootstrap also names the box after that
domain, so prompts stop reading `root@vultr`. It renames only when the current
static hostname is an unset cloud-image default (`vultr.guest`, `localhost`,
`localhost.localdomain`); any other name, a short one like a laptop's included,
is left alone and bootstrap prints the `hostnamectl set-hostname <fqdn>` to run.
`FLEET_SET_HOSTNAME=1` forces the rename, `FLEET_SET_HOSTNAME=0` skips the step.
A rename runs `hostnamectl set-hostname`, writes
`/etc/cloud/cloud.cfg.d/99-preserve-hostname.cfg` (`preserve_hostname: true`,
`manage_etc_hosts: false`) when `/etc/cloud` exists so cloud-init does not undo
it, and replaces the old hostname on the `127.0.0.1`/`::1` lines in `/etc/hosts`
with `<fqdn> <short>`, keeping every other alias on the line (localhost names
are never replaced). When no line names the FQDN, it appends both loopback lines. It is idempotent,
honours `--dry-run`, never fails the bootstrap, and `fleet update` never renames
a box. (`scripts/lib/hostname.sh`; design note:
[`BOOTSTRAP-HOST-HYGIENE.md`](BOOTSTRAP-HOST-HYGIENE.md))

Bootstrap also makes SSH key-only. Vultr's cloud-init writes
`PasswordAuthentication yes`, so a fresh box takes root password guesses. When
`sshd` and `/etc/ssh/sshd_config.d` exist, bootstrap installs
`/etc/ssh/sshd_config.d/01-no-password-login.conf` (0600:
`PasswordAuthentication no`, `KbdInteractiveAuthentication no`,
`PermitRootLogin prohibit-password`), checks it with `sshd -t`, and reloads
`sshd` (or `ssh`). It skips with a warning when root and `/home/*` have no
authorized key, since that would lock everyone out; it removes the file again
when `sshd -t` fails, and warns when `sshd -T` still says passwords are on (an
earlier directive in `sshd_config` wins). `FLEET_KEEP_SSH_PASSWORDS=1` skips it.
It is idempotent, honours `--dry-run`, never fails the bootstrap, and
`fleet update` never touches sshd (`scripts/lib/ssh.sh`). Run as root,
`fleet status` and `fleet doctor` warn when sshd still accepts passwords.

## version — which build is this box running?

```
fleet version             # e.g. 2026.09.04.2 (a1b2c3d4e5f6)
fleet --version           # identical
```

Releases are **date-based** and tagged automatically on every green push to
`main` (`vYYYY.MM.DD.N`, several a day being normal), so the version string both
names a release and says how far past it this box is:

| Output | Meaning |
| --- | --- |
| `2026.09.04.2 (…)` | exactly that release |
| `2026.09.04.2+3.g<sha> (…)` | 3 commits past it — a binary built with `make build` on a development machine between releases (a box only ever runs a release) |
| `dev+g<sha> (…)` | the checkout has no release tags (fetched with `--no-tags`, or shallow) |
| `dev (…)` | an unstamped binary — built with a bare `go build` rather than `make build` |

Quote it verbatim in an issue or a security report; do not parse it. The same
full string appears in the login banner and in `fleet_version` on the admin
health summary (`GET /admin/health-summary`). `/api-info`'s `fleet_version`
carries the **version only**, without the revision, and `/healthz` carries no
version at all — it is a status endpoint (see
[health endpoints](#health-endpoints--which-one-answers-what)). Full contract:
[`VERSIONING.md`](VERSIONING.md).

## update — install a new release in place

```
sudo fleet update                       # the newest published release: verify, swap, restart, gate, roll back on failure
sudo fleet update --tag v2026.11.07.3   # a specific release (older than running: add --allow-downgrade)
sudo fleet update --no-pull             # reinstall the installed release; do not pull the bundle
fleet update --dry-run                  # print the plan
fleet update --check                    # read-only: running vs newest release, bundle freshness
sudo fleet release rollback             # put the previous binary (fleet.prev) back, restart, gate
```

`update` (ported from the `moc`/`gig` pattern) asks before
it installs a new release (`--yes` skips the question), `git pull`s the
client-config checkout, and runs the new release's own `update.sh`. In detail it:

1. **verifies the release before anything uses it** (`fleet release fetch`):
   `SHA256SUMS` signed by fleet's release workflow on `main` (keyless cosign,
   pinned identity), the binary's checksum and own signature, `release.json`
   naming the requested tag, the binary's architecture, no host executor, a web
   bundle — and no downgrade unless `--allow-downgrade`;
2. **checks the client bundle commit it is about to take**, before the
   checkout moves: the new release is asked whether it starts with it (`fleet validate-config --boot-bundle`). If
   not, the box keeps the bundle it runs and the update exits 3; if it does not
   start with the bundle the box runs either, nothing is installed. A rollback
   puts the bundle back with the binary
   ([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md#the-client-bundle));
3. **sandbox image**: a bundle with no Containerfile, or the generic one, runs
   the release's signed image (verified, pulled by digest, tagged as the
   bundle's `sandbox.tag`); a bundle with its own `sandbox/Containerfile` is
   rebuilt on the box when the Containerfile or resolved tag changed, the tag is
   missing from the service user's store, the release's base digest moved (for
   a `FROM ${FLEET_SANDBOX_BASE}` Containerfile), or the image is older than
   `FLEET_SANDBOX_MAX_AGE_DAYS` (default 7; `--sandbox-max-age <d>`; `0`
   disables) — the max-age backstop rebuilds with `--no-cache` so an unchanged
   Containerfile cannot freeze its packages; a bundle that pins
   `sandbox.image` skips this step;
4. **installs** (`fleet release install`): the running binary is kept as
   `fleet.prev`, the new one renamed over `fleet` atomically, `systemctl
   restart` (the service migrates on start — `update` itself migrates nothing
   up; the only schema change of the install is the rollback's undo below), then
   a wait for `/readyz` (`FLEET_HEALTH_TIMEOUT`, default 90 s). If it is not
   ready, the service is stopped, `fleet.prev` goes back, the migrations the
   new binary applied on start are undone with its own down migrations (the
   previous binary refuses a newer schema), the service starts on
   `fleet.prev`, and `update` exits non-zero saying it rolled back (the failed binary is kept as
   `fleet.failed`). Whatever the failed release wrote into the tables and
   columns those migrations added is dropped; if they cannot be undone, the
   new binary stays live and `update` says it was not rolled back
   ([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md)).

The sandbox step runs before the install on purpose: if the image cannot be
verified, pulled or built and the resolved ref is absent from the service
user's store, `update` stops with the old binary and old service untouched.

`update` also refreshes the one shipped host file that no unit owns:
`/etc/profile.d/fleet-motd.sh` (the login-banner hook). It is shipped content
with no operator-tunable parts, rewritten only when it differs from
`deploy/`, and never fatal — a box that cannot write them keeps updating and
says so. (`fleet doctor` repairs the same file — see below — so either verb
converges it.)

**A box from before ADR-0132** still has `/opt/fleet/src`. Its next `fleet
update` runs from there one last time, installs `/usr/local/lib/fleet`, copies
the update state to `/etc/fleet/state` and ends by printing
`sudo rm -rf /opt/fleet/src`. Update never deletes it, and names what still
points into it if something does. `/opt/fleet/client` stays.

**The drain is the binary's.** `systemctl restart` sends `SIGTERM`, and
`cmd/fleet` handles it gracefully — it flips `/healthz` and `/readyz` to `503`,
lets in-flight chat turns **and** running scheduled tasks finish within
`FLEET_SHUTDOWN_GRACE_SECONDS` (default 300s, bounded by the unit's
`TimeoutStopSec`), then force-cancels stragglers and exits 0. `update`'s own
drain gate (above the steps) refuses to start while work is in flight unless
`--wait` or `--force`. While it waits it holds the update drain marker
(`<FLEET_ENV_FILE>.update.drain`), which stops the old process admitting new
work; the install stops the old process, removes the marker, and only then
starts the new binary, so the new process does not come up draining (and fail
its `/readyz` gate). See [RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md).

> **Honest about "zero-downtime."** This is *zero-downtime-ish* / brief-blip, not
> truly zero-downtime. fleet is a **single process on one box**, so there is an
> unavoidable window from when the old process finishes draining and exits until
> the new one binds its listeners and passes `/readyz`, during which new requests
> get a `503` (while draining) or a connection refusal (during the swap). What
> *is* graceful: **in-flight work is drained, not killed**, and a release that
> cannot become ready is rolled back automatically.

**Rolling back on purpose.** `sudo fleet release rollback` swaps `fleet.prev`
and `fleet` and restarts behind the same `/readyz` gate (running it twice undoes
itself). When the release you are leaving migrated the database past the
version `fleet.prev` ran on, it refuses until you take a backup
(`fleet backup --db=all`) and pass `--migrate-down`, which undoes those
migrations — and what they stored — first. To go back further, or to put the older release's scripts back exactly, install an older
release: `sudo fleet update --tag <tag> --allow-downgrade` (the newest ten
releases stay downloadable).

**There is no on-box build.** `fleet update` installs a published, signed
release and nothing else; `--from-source` was removed
([ADR-0101](adr/0101-remove-the-on-box-build.md)) and is refused with a message.
A box that cannot reach GitHub, or finds no published release, stops without
changing anything: retry once the network is back, or name a release with
`--tag`. A box whose installed fleet predates `fleet release` is told to run
`install.sh` ([INSTALLER.md](INSTALLER.md)) with `--enable-service` and the
flags it was installed with: bootstrap is idempotent and installs the release over the
existing install. To run unreleased code, build it on a development machine
with `make build`.

## status — is the box healthy? (quick, read-only)

```
fleet status                # ✓/✗ report; exits non-zero if unhealthy
fleet status --no-sandbox   # skip the podman run check
```

`status` runs read-only checks and prints a ✓/✗ line per check, exiting non-zero
(6) if any required check fails: the client bundle loads + validates, required
env vars are set, **both** databases answer `SELECT 1` (a lightweight ping — no
migrations), the **sandbox image is present + runnable** (a throwaway
`podman run --rm <ref> true`, where `<ref>` is resolved exactly as the running
process resolves it — `FLEET_SANDBOX_IMAGE` env wins, else the bundle's
`ResolvedImageRef()`), and the systemd unit state when a unit is installed.
Run as root on a box with `sshd`, it also warns (never fails) when `sshd -T`
reports `passwordauthentication yes` or `permitrootlogin yes`.
DSN passwords are redacted in the output.

> **Sandbox check + the dedicated service user.** The systemd unit runs `fleet`
> as a dedicated **`fleet`** user with **rootless Podman** (its own subuid range +
> image store), so the sandbox image lives in *that* user's store. `fleet
> status` run as **root** therefore reports the sandbox image as not runnable
> (root's Podman can't see it) even though the service runs it fine — a false
> negative. Verify the sandbox as the service user instead, e.g.
> `sudo -u fleet env XDG_RUNTIME_DIR=/run/fleet podman run --rm <ref> true`, or
> just confirm a chat turn executes a `run_python` tool call. Use `--no-sandbox`
> to skip the check when running `status` as root. (`fleet doctor` below does
> not have this false negative — it runs its sandbox smoke *as the service
> user*.)

## health endpoints — which one answers what

Four unauthenticated `GET` endpoints report health, and they answer different
questions. Point each consumer at the one whose question it asks.

| Endpoint | Served on | Answers | Depends on |
| --- | --- | --- | --- |
| `/livez` | chat (`FLEET_SERVER_ADDR`) and orchestrator listeners | `200 {"status":"ok","uptime_seconds":N}` whenever the process serves HTTP, draining included | nothing else: no database, no model provider |
| `/readyz` | chat and orchestrator listeners | `200 ready`; `207 degraded` when only the `sandbox` or `disk` check fails (still serving); `503 not_ready` when a database ping fails, or while draining | `chat_db` and `sched_db` (critical; each pings over a connection of its own, so a busy pool does not fail it), `sandbox`, `disk`; the body reports each check |
| `/healthz` | chat listener | `200 ok`; `503 {"status":"shutting_down"}` while draining; `503 {"status":"degraded","model":…}` while any model's circuit breaker is open | draining and the model circuits, **not** the databases; carries `X-Fleet-Active-Turns` and `X-Fleet-Active-Approvals` |
| `/health`, `/v1/health` | orchestrator listener; `/v1/health` also on the web listener | always `200 {"status":"healthy",…}` | nothing: it answers when the orchestrator router does |

**Point probes and monitors at the chat listener, never at the public
address.** `/livez`, `/readyz` and `/healthz` are not served on the web
listener (`FLEET_WEB_ADDR`), which is what Caddy and an Ingress send the site
to: there the web UI answers those paths, so a monitor on
`https://<domain>/healthz` sees the web UI and never alerts. On a box the chat
listener is `127.0.0.1:8080` (`FLEET_SERVER_ADDR`, loopback by default), so run
the monitor or its agent on the box; in a cluster it is the Service's `chat`
port (`<release>.<namespace>.svc:8080`), not the Ingress host.

- **Liveness** (restart the process when it fails): `/livez`. A restart fixes
  neither a database outage nor a provider incident, and it kills every
  in-flight turn and task.
- **Readiness, or a load balancer's gate** (stop sending traffic when it
  fails): `/readyz`. Treat `207` as ready, as Kubernetes (any 200–399
  passes) and `fleet release install` do. Its database checks each hold one
  connection to Postgres outside the stores' pools (replaced on the pool's
  `FLEET_*_DB_MAX_CONN_LIFETIME`), so `/readyz` does not report pool
  saturation: alert on `fleet_db_pool_saturated` and
  `fleet_db_pool_wait_total` on the orchestrator's `/metrics` (admin API key)
  for that. Behind a PgBouncer in
  transaction mode a ping still needs a server connection, so a saturated
  PgBouncer server pool can fail the checks.
- **Monitoring a degraded model**: `/healthz`. A model's circuit opens after
  five provider errors in five minutes — a provider incident, or a delisted
  model a recurring task keeps calling — and while it is open runs fall back
  to another model, so chat keeps working. That deserves an alert, not a
  restart or a drain, so never gate traffic on `/healthz`. The opening is
  also logged (`event=circuit_open`).

What fleet's own tooling uses: the Helm chart's startup and liveness probes
`/livez` and its readiness probe `/readyz`
([DEPLOYMENT-KUBERNETES.md](DEPLOYMENT-KUBERNETES.md#health-probes));
`fleet release install` and `fleet release rollback` wait for `/readyz` to
answer `200` or `207` (a `207` is printed as a warning naming the degraded
checks); `fleet doctor` checks `/livez` and `/readyz` and advises when
`/healthz` names a model with an open circuit; the update idle gate reads the
`/healthz` work counters; `fleet chat` and `fleet acp` ping `/healthz` and
count the open-circuit `503` as reachable.

## doctor — diagnose AND repair box-level drift

```
sudo fleet doctor              # diagnose + fix + restart services if needed
sudo fleet doctor --check      # diagnose only, change nothing; exit 1 if anything is off
sudo fleet doctor --no-restart # fix but never restart services
fleet doctor --dry-run         # print the checklist; touch nothing (no root needed)
```

Where `status` only *reports*, `doctor` (a wrapper over `scripts/doctor.sh`)
walks every box-level prerequisite fleet depends on and **fixes what it can in
place** — it exists to kill the version lottery, where boxes provisioned at
different times drift apart and each drift surfaces later as a confusing
production-only bug. The pass covers, in order:

1. **Toolchain** — `git`/`curl`/`jq`/`podman`/`psql`/`python3` present
   (installed via dnf when missing). No Go or Node: the box installs signed
   release binaries.
2. **Package currency** — disables dnf repos whose metadata is unreachable
   (they abort *every* transaction on strict dnf builds), then upgrades the
   fleet-critical set (`podman crun passt conmon containers-common caddy`)
   to the box's repo-latest. Rootless-podman behavior differs
   meaningfully across versions; holding boxes at repo-latest beats debugging
   per-box combinations.
3. **Rootless podman for the `fleet` service user** — subuid/subgid ranges,
   `/var/lib/fleet` + `~/.config/containers` ownership (root-owned leftovers
   from debugging break every podman call), the cgroupfs `containers.conf`,
   `/run/fleet`, and a `podman info` probe **as the service user**. A stale
   pause process is reported with the exact repair (see below); doctor never
   runs `podman system migrate` itself.
4. **Installed artifacts** — functional drift of `fleet.service` / the
   `fleet-backup` and `fleet-maintenance` service + timer pairs vs `deploy/`
   (reinstall + `daemon-reload`), the retired Next.js tier (`fleet-web.service`,
   its drop-in, start shim and `/opt/fleet/web` — stopped, disabled and removed
   when still present, since fleet serves the web UI on its port; ADR-0091), the `/etc/profile.d/fleet-motd.sh` login-banner
   hook (installed from `deploy/` when missing or drifted; the banner itself is
   rendered live by `fleet motd`, so only the hook can go stale), and the
   `/usr/local/bin/fleet` symlink (a stale *copy* there shadows every update).
5. **Configuration** — `/etc/fleet/fleet.env` exists, root-owned `0600`, with
   `OPENROUTER_API_KEY` + both DB DSNs; `APP_SESSION_SECRET` for the web UI
   (carried over from the retired `fleet-web.env`, else generated); and the
   fleet-managed `/etc/caddy/Caddyfile` matches the shipped layout
   (`scripts/lib/caddyfile.sh`: the `/v1` API, `/api-info`, the A2A agent
   card and `/triggers/*` to the orchestrator, `/webhooks/*` to chat, the
   rest to the web tier). A drifted fleet-managed file — typically one written
   before the API routes shipped, which 404s every API call at the web tier —
   is rewritten (timestamped backup, `caddy validate`, `systemctl reload
   caddy`); `--check` reports it; a Caddyfile fleet did not write is never
   touched (advisory only when it routes no `/v1`).
6. **Services** — `postgresql` (when a local unit exists), `fleet`,
   `caddy` active; then the `/livez` + `/readyz` probes (a model whose
   circuit breaker is open, read from `/healthz`, is advised, not failed), and
   `https://<domain>/api-info` fetched **through** Caddy (pinned to this box
   with `--resolve`) — the proof that the API is routed, not just that the
   process is up. Then the TLS certificate for the Caddyfile's public hostname:
   an advisory under 21 days left, a failure once expired, and an advisory
   when Caddy's journal shows ACME errors in the last 24 hours with no success
   since (`invalidContact` means the Caddyfile's `email` is not a usable
   address). Doctor only reads; Caddy does the renewing.
7. **Scheduled backups** — `fleet-backup.timer` installed, enabled *and
   active*, and its last run succeeded. A missing timer is an *advisory*, never
   a failure (an operator who backs up at the volume or hypervisor layer is not
   misconfigured) and doctor never installs it for you — its hint names the
   opt-in, `sudo fleet timers install --backup`
   ([docs/TIMERS.md](TIMERS.md)); a timer whose last run
   **failed** is a failure, because a box that looks covered and is not is the
   worse state. See [`docs/BACKUP_RESTORE.md`](BACKUP_RESTORE.md).
   The same step checks disk headroom and **disk hygiene**. It reclaims root's
   package cache (dnf) once it passes 1 GiB: dnf fills it as root, and the
   maintenance timer runs as `fleet`, so the timer never reaches it. (The Go
   and npm caches it once also swept came from on-box builds, which are gone —
   ADR-0101.) It caps the journal at 1G
   (`/etc/systemd/journald.conf.d/60-fleet-journal-cap.conf`) unless you set
   `SystemMaxUse`/`RuntimeMaxUse` yourself, and it *reports* images left in root's podman
   store. Doctor never deletes those images itself. `--check` only reports.
   See [`docs/DOCTOR.md`](DOCTOR.md), "Disk hygiene".
8. **Sandbox smoke** — `podman run --rm --network=none <image> true` **as the
   `fleet` user** (the image lives in *that* user's rootless store).
9. **Release + checkout** — reports the installed release against the newest
   published one (`fleet release latest`) and against the release the checkout
   is at (they differ after a `fleet release rollback`, or a hand edit), and the
   modified/untracked paths in the checkout. Report-only: installing stays
   `fleet update`'s job; doctor never deploys. (Step 4 also reads the installed
   binary's build info: a host executor compiled in, or a missing web bundle,
   is a failure.)

Exit codes: `0` healthy (or everything fixed) · `1` problems remain.

### Stale podman pause process

Rootless podman keeps a small "pause process" per user, found through
`/run/fleet`. When that process is gone or belongs to an old session — most
often after a podman/crun upgrade, a `pkill -u fleet`, or root-side debugging
in the fleet user's podman dirs; a reboot clears it — every podman call as
`fleet` fails with podman's own hint:

```
Error: invalid internal status, try resetting the pause process with "podman system migrate"
```

Doctor (step 3's `podman info`, or the step-8 sandbox smoke) reports this as a
failure — and holds any service restart that run wanted, since fleet could not
start its sandboxes on that store — but **never resets it itself**. The reset
is `podman system migrate` as the `fleet` user, and it stops every running
container of that user; the sandboxes run `--rm`, so under a live fleet it
deletes the whole warm sandbox pool while the process keeps handing out the
dead handles, and every chat turn and task fails with `no such container`
until fleet restarts. (Doctor used to run it on every pass; that is how
fleetdev lost its pool.)

So the fix is: **when nothing is running, stop fleet, run `podman system
migrate` as the `fleet` user, and start fleet again**, then re-run `sudo fleet
doctor --check`. When is "safe" is a judgment call for whoever is on the box —
check `sudo fleet sched task list --status running` (and `leased`) first.
Things that bite:

- Stopping the unit removes `/run/fleet` (its `RuntimeDirectory=`), which
  podman needs as `XDG_RUNTIME_DIR` — recreate it (`0700`, owned by `fleet`)
  before migrating.
- `/var/lib/fleet` is `0700`: change into it as `fleet` (inside the `sudo -u
  fleet` shell), not before `sudo`.
- Stopping `fleet` also stops the web UI (the same process serves it).
- Make sure fleet has really stopped (no `fleet` process left, including one
  under another supervisor) before migrating, and start it again even if the
  migrate fails.

Admins also get a **read-only** version of this report in the web UI —
**Settings → Admin → System checks** — run from inside the fleet process (DBs, disk
headroom, subuid ranges, sandbox image, unit states), with the on-box fix
command shown next to every failing check and an explicit "Run deep checks"
button for the sandbox smoke. See [`docs/DOCTOR.md`](DOCTOR.md).

## diagnose — a redacted support bundle for issue reports

```
fleet diagnose                       # write fleet-diagnose-<UTC>.tar.gz to the cwd
fleet diagnose --output /tmp/bundle.tar.gz
fleet diagnose --no-sandbox          # skip the podman image inspection
```

`diagnose` collects a single gzipped tar you can attach to an issue. It bundles
four text sections: `status.txt` (the **exact** `fleet status` ✓/✗ report —
the same checks, not a copy), `config.txt` (the **names** of the set
`FLEET_*`/`CHAT_*`/`DATABASE_URL`/`OPENROUTER_API_KEY` env vars — never their
values — plus the loaded bundle's app name, model hints, and MCP server names),
`db.txt` (the migration version of **both** databases via read-only SQL — no
migrations run), and `sandbox.txt` (the resolved sandbox image ref and, when
podman is present, that image's id/size).

It **never uploads anything** — it only writes a local file — and it **never
writes a secret value**: every section is run through fleet's centralized
scrubber (`internal/redact`, seeded with the values of secret-named env vars) and
DSN passwords are stripped before anything is added to the archive. A section that
can't be collected (e.g. a DB is unreachable) becomes an `ERROR …` line; the rest
of the bundle is still written. Review the tarball before sharing it.

## service lifecycle — restart · stop · logs

Day-2 conveniences over the host systemd unit, so you never drop to raw
`systemctl`/`journalctl`:

```
fleet start                   # systemctl start the fleet unit
fleet restart                 # systemctl restart the fleet unit
fleet stop                    # systemctl stop the fleet unit
fleet logs                    # tail the last 50 journal lines (a.k.a. `tail`)
fleet logs -n 200             # last 200 lines
fleet logs -f                 # follow (stream) until Ctrl-C
fleet restart --service foo   # target a non-default unit name
```

The unit is resolved from `--service`, else `$FLEET_SERVICE_NAME`, else `fleet`.
`restart`/`stop` manage a **system** unit, so — like the systemd unit itself —
they need root/sudo; systemctl's own permission error surfaces via the exit code.
`logs` reads the journal (usually permitted unprivileged) and exits non-zero if
the unit isn't installed.

## process logs — stderr by default, optional rotating file

fleet writes its process log (startup diagnostics + operational lines) to
**stderr**. Under the shipped systemd unit that goes to **journald**, which
already rotates it — so the default needs no configuration and is unchanged.

For a **container / non-systemd** deployment where nothing else rotates the log,
set `FLEET_LOG_FILE` to **also** tee those lines to a rotating file (the file
sink is OFF until you set it):

```
FLEET_LOG_FILE=/var/log/fleet/fleet.log   # opt in; empty (default) = stderr only
FLEET_LOG_MAX_SIZE_MB=100                 # rotate when the file reaches this size (default 100)
FLEET_LOG_MAX_BACKUPS=7                   # keep this many rotated files (default 7)
FLEET_LOG_MAX_AGE_DAYS=0                  # delete rotated files older than this; 0 = no age limit (default)
FLEET_LOG_COMPRESS=true                   # gzip rotated files (default true)
```

With the file sink on, lines still go to stderr **as well** — it tees, it does
not replace — so journald/Docker log drivers keep working alongside the file. The
file directory must be writable by the service user (the systemd unit's
`StateDirectory`/`ReadWritePaths` model); a bad path fails loudly at startup.

### structured format and correlation ids (#178, #2052)

The `fleet serve` process log is **structured `log/slog`** — by default one JSON
object per line (`time`/`level`/`msg` plus attributes), which log aggregators
(Loki, Datadog, CloudWatch, journald JSON mode) ingest and index natively. This
applies to both stderr and the rotating file above, and to the MCP broker
child's lines, which the parent pipes into the same destination.

```
FLEET_LOG_FORMAT=json                      # default; one JSON object per line. "text" = logfmt (key=value), for reading by eye
FLEET_LOG_LEVEL=info                        # debug|info|warn|error (default info)
```

Every line about a request, turn or task run carries the ids that tie it
together — `request_id`, `user_id`, `conv_id`, `turn_id`, `task_id`, `run_id`,
and `trace_id`/`span_id` when tracing is on — so
`journalctl -u fleet -o cat | jq 'select(.turn_id=="…")'` is the whole story of
one turn. Secret-shaped values are redacted by the same rules that scrub tool
output. Tracing (OTLP over TLS, `FLEET_OTEL_*`) and a local Collector setup:
[`TELEMETRY.md`](TELEMETRY.md).

Operator notes:

- **`FLEET_LOG_FORMAT=text`** emits slog's logfmt lines —
  `time=… level=WARN msg="remote-mcp: skipping server — token unavailable" reg_name=github user=…` —
  for an operator reading `journalctl` by eye. It is **not** the plaintext of
  releases before #2052: every call site is now structured, so a value that was
  part of the old message (an id, an error) is a `key=value` attribute, and the
  message texts themselves changed in that release. Point log-parsing tooling
  (alerts, grep pipelines, dashboards) at the **JSON** format and its stable
  `msg` plus attribute keys, not at text-mode lines.
- **`FLEET_LOG_LEVEL`** gates every fleet log line, in both formats. Warnings
  about unsafe or degraded configuration (a disabled seccomp filter, a relaxed
  SSRF guard, a fallback in effect) log at `warn`, so `FLEET_LOG_LEVEL=warn`
  still shows them. Lines a third-party library writes through Go's standard
  `log` package are bridged at info and are not gated, since their true
  severity is unknown.
- The `fleet mcp-broker` child logs at the parent's level, as JSON on its
  stderr. The parent re-logs each child record through its own handler (your
  `FLEET_LOG_FORMAT`, `FLEET_LOG_LEVEL`, redactor and sinks), adding
  `child=mcp-broker`. Any other child line (a panic trace, a library's raw
  print, JSON without a valid slog `level`) is logged as `msg="child stderr"`
  with the redacted text in `line`, labelled `warn` but not gated by
  `FLEET_LOG_LEVEL`, since its real severity is unknown. A PEM private-key block in subprocess output is replaced by one
  `[REDACTED PEM block]` line.
- A number under a secret-named key (`password`, `api_token`, …) is redacted
  like a string. Only count-like keys keep their numbers: keys ending in
  `tokens`, `count`, `ms`, `bytes`, `seconds`, `size`, `len`, `limit`, `total`
  and similar (`prompt_tokens=1200`).
- A failing log sink (a full disk under `FLEET_LOG_FILE`, a failed rotation)
  is reported once with a `logging: a log sink write failed` warning on the
  sinks that still work; its lines are dropped until it recovers. It never
  blocks logging or the broker.
- Recovered panics (`msg="panic recovered"`) use the same format, redactor and
  sinks as every other line, so they reach `FLEET_LOG_FILE` too. If that
  handler itself fails, the panic is still written to stderr as a JSON line.
- Every record reaches stderr in a single write under one process-wide lock,
  so a long line forwarded from the broker never interleaves with a parent
  line in the journald pipe.
- A subprocess stderr line longer than 64 KiB is cut. The kept part ends
  early by a safety margin, so a secret that straddles the cut is not shown
  at all, and the line ends with `…[truncated: line was N bytes]`.
- A stdio MCP connector's stderr (a Python traceback, a startup banner), and
  the sandbox bridge's (`subprocess=sandbox-bridge`), is logged one line per
  record — `msg="subprocess stderr"`, the text in `line`, the server in
  `connector` — after secret redaction, labelled `info` but not gated by
  `FLEET_LOG_LEVEL`, since its real severity is unknown. It is never copied to
  the log verbatim. Lines longer than 64 KiB are cut and marked `truncated`.
- Lines a library writes through Go's standard `log` package carry
  `stdlib_log=true`, in fleet serve and in the MCP broker alike; the parent
  keeps a broker's such lines ungated too.

CLI verbs (`fleet status`, `fleet migrate status`, …) are unaffected — they keep
human-readable plaintext output.

### what the process log never contains

Every line passes through two layers of redaction before it reaches stderr
or `FLEET_LOG_FILE`. The first works on each attribute: secret-named keys,
structured values, and objects that describe themselves. The second scrubs
the finished, encoded line. As a result, the log never contains:

- **A registered secret, in any position**: a value, a key, a group name, a
  message, an error's text, or a self-marshalled field, whether written raw or
  JSON- or Go-escaped. Before the first line goes out (and before a fatal
  startup error is logged), fleet registers the value of every variable in
  its environment and env file whose name contains `KEY`, `TOKEN`, `SECRET`,
  `PASSWORD`, `PASSWD` or `CREDENTIAL`, and of every setting the
  configuration registry marks *secret* (under any of its spellings)
  whatever its name. For a DSN or URL value, such as `DATABASE_URL`, that
  includes its userinfo, its password and its `password`/`sslpassword`
  parameters, as written and percent-decoded, even when the DSN does not
  parse. Afterwards it registers connector and header values taken from the
  host (whatever their names), brokered account values, and OAuth and
  API-key secrets as they are acquired or rotated. A rotated secret stays
  registered for 15 minutes after its last holder replaces it. Values shorter
  than 8 bytes are not registered.
- **A recognised vendor credential shape**: PEM private-key blocks (also when a
  subprocess prints one line by line), `sk-…`, `github_pat_…`/`gh?_…`,
  `glpat-…`, `xox?-…`, Stripe `sk_/rk_` keys, `AIza…`, `AKIA…`, and the value
  of an `Authorization: Bearer|Basic` header.
- **The value of a secret-named field** (`token`, `password`, `secret`,
  `api_key`, `authorization`, `credential`, `cookie`, …) in a plain struct, a
  map, or a group, at any depth. A number under such a key is redacted too,
  unless the key is one of the token metrics fleet itself logs, named exactly
  (`prompt_tokens`, `token_count`, `max_total_tokens`, …); a count-like
  suffix alone (`api_key_num`, `password_length`) does not keep it.
- **The output of a self-describing type that carries a secret-named field.**
  This covers a `String()`, `Error()`, `LogValue()`, `MarshalJSON` or `MarshalText` on a
  type with such a field, exported or not, nested or wrapped, in a map key
  (by the key's type or its name), or anywhere below it at run time (a
  struct held in an `any` field or a map). Such a value is walked field by
  field, or logged as `[unloggable value: <type>]`.
- **A request's path or query.** A panic recovered while serving a request
  (log line and Sentry tag) names the matched route pattern
  (`/shared/{token}`, `/shared/`), never the path itself: a share, invite or
  reset token in a path segment, or an OAuth `code`/`state` or `?token=` in
  the query, is a live credential. Before routing, only the path's first
  segment is kept (`/shared/{…}`).

The limit: an unregistered value with no secret-like name and no recognisable
shape cannot be told apart from ordinary text. That is why fleet registers
every credential it loads.

## backup · restore — disaster recovery

fleet keeps every conversation in schema **chat**, every scheduled task in schema
**sched**, and the accounts both name in schema **core** — all three in the one
database (`DATABASE_URL`). `fleet backup` takes them with `pg_dump -Fc` /
`pg_restore`:

```
fleet backup                          # ONE dump of chat, core and sched (one snapshot): fleet-all-<UTC>.dump
fleet backup --db=chat --out /backups # dump just chat (+ core) into /backups
fleet restore --db=all FILE.dump      # restore the whole fleet from a fleet-all dump (one transaction)
```

`backup` prints each dump path on stdout. `restore` puts back the whole
database from a `fleet-all` dump (`--db=all`, the only restore since #2049
M6; single-store restores are refused) — see BACKUP_RESTORE.md. Connection params,
including the password, are passed to the child processes through the
environment, never argv.

A **daily timer** (`deploy/fleet-backup.timer`, one whole-fleet dump to
`/var/backups/fleet` with a 30-day prune) is installed and enabled by
`bootstrap --enable-service` unless you pass `--no-backup-timer`, `fleet
doctor` advises when no timer is present, and `sudo fleet timers install
--backup` sets it up on an existing box in one command
([docs/TIMERS.md](TIMERS.md)). A same-host dump protects against
logical loss — a bad migration, an accidental delete — **not** against losing
this host or volume, and it does not capture attachment/upload files. See
**[`docs/BACKUP_RESTORE.md`](BACKUP_RESTORE.md)** for the full recovery runbook,
the honest scope, and the round-trip verification procedure.

## sched task export · import — moving scheduled tasks between boxes

`fleet sched task export > tasks.json` writes a versioned envelope of the box's
`scheduled` tasks; `fleet sched task import < tasks.json` writes them back,
**preserving ids** (so a re-import of the same envelope is idempotent) and the
full row, not just the portable definition. That is what makes it the cross-box
migration tool — for definition-only, name-keyed moves (git-tracked job
definitions) use `fleet task export|import` instead.

Because ids are preserved, an import can land on a row this box already has,
which is a write over **live** state rather than a create. The policy (#1267):

```
fleet sched task import < tasks.json                    # definition restore; refuses a status collision
fleet sched task import --replace-status < tasks.json   # restore surgery: the envelope's status wins
```

- A task id that does **not** exist here is inserted verbatim, status included.
- A task id that **does** exist, whose status differs from the envelope's, is
  refused — the whole import aborts before writing anything, naming the task.
  Without that, re-importing an envelope exported while a task was `scheduled`,
  after that task ran to `success`, would rewrite `success` → `scheduled` with
  the stale `scheduled_for`; the due sweep would re-queue it and the task's
  external side effects (emails, MCP writes) would run again.
- `--replace-status` is the explicit opt-in to that rewrite. Use it to restore a
  wiped box from an envelope; know that re-queueing a finished task re-runs its
  side effects.
- A task that is **running or leased** here is refused under either flag, and
  `lease_owner` / `lease_expires_at` are never importable onto an existing row.
  An import cannot null, steal, or fabricate a lease.
- An envelope carrying a transient status (`leased`, `running`, either paused
  state) is rejected at validation: those name lease/pause state no import can
  honor.

## sched task set-owner — giving a task an owner

A task's owner (`created_by`) decides whose hosted connections its runs can
mount, who gets its runs' browser push notifications, and who may edit it. To
reassign one — for example a task an admin-key clone left ownerless before
that clone kept the source's owner:

```
fleet sched task set-owner <task_id> <username>   # also: PUT /tasks/{task_id}/owner {"username": "..."}
```

The task, the not-yet-finished later occurrences of its recurrence chain and
the chain's last occurrence (which a parked chain is replayed from) change
owner. Occurrences spawned afterwards inherit it, and finished occurrences in
between keep theirs. The API form also refuses an owner for whom the
`mcp_selection` of any of those rows cannot resolve. The CLI writes the
database directly, so it cannot run that check. See
[`docs/TASK-OWNERSHIP.md`](TASK-OWNERSHIP.md).

## Chat administration — fleet chats and fleet patrol

An administrator can look after any chat on the box, from the host or from
**Settings → Admin → Chats** in the browser
([ADR-0115](adr/0115-chat-administration.md)). Never use a hand-written
`UPDATE` on chat or schedule tables instead: these commands keep the chat's
bookkeeping right, record who did what and why, and note every change in the
chat itself.

```
fleet chats list [--user EMAIL] [--search TEXT] [--state attention|running|patrols|noted|archived] [--active-days N] [--archived]
fleet chats list --attention                   # only chats that need attention (= --state attention)
fleet chats people [--user EMAIL] [--search TEXT] [--active-days N] [--archived]   # who needs help
fleet chats show <chat_id>                     # owner, model, approvals, attention, pinned note, waiting cards, patrols, queue, recent admin changes
fleet chats history <chat_id> [--tail 30] [--before ID] [--tools]
fleet chats note <chat_id>                     # show the note pinned to the chat
fleet chats note <chat_id> --text "..."        # pin or replace it (--file PATH|- reads it from a file or stdin)
fleet chats note <chat_id> --clear             # remove it
fleet chats send <chat_id> --message "..." --reason "..." [--wait]
fleet chats stop <chat_id> --reason "..." [--wait]
fleet chats transfer <chat_id> --to EMAIL --reason "..." [--wait]
fleet chats delete <chat_id> --reason "..."                       # to the recycle bin (restorable 30 days)
fleet chats list --deleted                                        # the recycle bin
fleet chats restore <chat_id> --reason "..."
fleet chats delete <chat_id> --permanent --yes --reason "..."     # emergency: gone now, files reclaimed
fleet chats notice <chat_id> --text "..."
fleet chats set <chat_id> [--title T] [--model SLUG] [--approval-mode manual] [--archive|--unarchive] --reason "..."
fleet chats actions [<chat_id>]                # the record of admin changes
fleet chats request <request_id>               # progress of a send / stop / transfer
```

A chat or patrol id may be shortened to its first 8 characters. Every change
takes `--reason`, is recorded in `chat.admin_actions` as `--as` (default
`<unix user>@<host>`), and is noted in the chat. `notice` and `note` take no
`--reason` (their text is the record), and a pinned note is shown above the
conversation rather than written into it. Every `fleet chats` subcommand
above takes `--json`.

- **Who needs help.** `fleet chats people` counts each owner's chats (needing
  attention, approval cards waiting, running, with active patrols, with a
  note) and lists the people with chats needing attention first, then prints
  the totals, including archived chats and the recycle bin.
  `fleet chats list --attention` lists the chats themselves; add
  `--user EMAIL` for one person's. A chat **needs attention** in exactly two
  cases: an approval card is waiting, or the chat's latest turn ended in an
  error. A failed turn counts until the chat's next turn, or until its record is swept (`FLEET_TURN_EVENT_RETENTION_DAYS`, 14 days by default). The STATE column shows which
  (`attention:cards_waiting`, `attention:turn_failed`,
  `attention:cards_waiting+turn_failed`), and `show` lists the waiting cards:
  tool, for whom, since when, and when they expire. `--search` matches the
  title, the owner's email or the id.
- **note** pins a note to a chat. The chat's owner and its Multiplayer
  participants see it above the conversation. It is never part of the chat's
  history, so the model never reads it. A chat carries one note, at most 2000
  characters: `--text` or `--file` replaces the one already there and marks it
  unread again. "Seen" (`note:seen` in the listing; who and when in `note` and
  `show`) records the first person in the chat who pressed **Got it**, not
  everyone who read it. `notice`, by contrast, writes a UI-only line into the
  conversation itself (the model does not see that either).
- **history** prints the latest `--tail` entries. When the page is full it
  ends with the command for the page before it
  (`fleet chats history <chat_id> --before <entry id>`); entry ids are in
  `--json`.

- **send** runs as the chat's owner, with the owner's connectors. It always
  runs in Manual approvals, whatever the chat is set to: anything that needs
  approval stages a card for the owner. The chat shows it as a message from
  the administrator, and the model is told the owner did not write it. Archived and Lockdown chats take no admin
  messages.
- **send, stop and transfer** are carried out by the running server: the CLI
  records an admin request and the server executes it on its next scheduler
  pass (`FLEET_SCHED_TICK_SECONDS`, 30 s by default). `--wait` follows it to
  the end; for a message it waits for the turn and prints the reply. A chat's
  requests are carried out one at a time, in the order they were made (even
  within one second, and from the browser too): two `send`s reach the chat
  in the order they were sent, and `--archive` then `--unarchive` leaves the
  chat restored. A request waits while an earlier one for the same chat is
  still waiting or being carried out, and expires like any other if that
  takes more than 15 minutes.
- **set** can turn the approval mode down to `manual` only. Auto-approve and
  Autonomous are the owner's own decision. A Lockdown chat keeps its model. `--archive` /
  `--unarchive` are carried out by the server like `stop` (archiving also
  revokes a shared chat's participants); follow them with `fleet chats request`.
- **Prefer archiving.** `delete` moves a chat to the recycle bin: it stops,
  disappears, has its patrols paused, and is deleted for good after 30 days
  unless restored (whatever `FLEET_CONVERSATION_SOFT_DELETE` says).
  `delete --permanent --yes` is for emergencies such as a full disk: the chat
  and its files go now and cannot be restored
  ([ADR-0116](adr/0116-admin-chat-delete-recycle-bin.md)).
  `show`, `history`, `note` (reading it) and `actions` work on a chat in the
  recycle bin too, so you can look before you restore or purge it; `show`
  says when it is purged. A purged chat's record of admin changes stays:
  `fleet chats actions <chat_id>` still finds it by the chat's id or its
  first 8 characters.
- Answering someone else's approval cards is not an administrator action.

### Changing a patrol's instructions

```
fleet patrol list [--user EMAIL] [--conversation ID] [--timers] [--all] [--json]
fleet patrol show <schedule_id> --prompt-only > /tmp/patrol.txt   # edit this copy
fleet patrol show <schedule_id>                                   # note the prompt's sha256
fleet patrol set-prompt <schedule_id> --file /tmp/patrol.txt \
    --expect-sha256 <sha256 from show> --reason "why it changed" --dry-run
fleet patrol set-prompt <schedule_id> --file /tmp/patrol.txt \
    --expect-sha256 <sha256 from show> --reason "why it changed" --yes
fleet patrol pause|resume <schedule_id> --reason "..."
```

`set-prompt`:

- prints the diff first; `--dry-run` stops there;
- refuses when the prompt changed after you read it (the sha256 no longer
  matches), so an owner's newer edit is never overwritten — read it again and
  rebuild the edit;
- saves the old prompt, byte for byte, to
  `/var/backups/fleet/patrol-prompts/<id>-<time>-v<def_version>.txt`
  (`--backup-dir` to change), and prints the command that restores it;
- changes only the prompt (and the title with `--title`): the owner, status,
  cron and next run stay as they are;
- bumps `def_version` like the owner's own edit, so a run already claimed under
  the old prompt is superseded and the next run uses the new one, and any run
  already waiting in the chat's queue starts with the new prompt (the command
  counts them; one that had already started may finish with the old prompt);
- writes a notice into the chat (`An administrator updated the instructions of
  the patrol "…". Reason: …`). The notice is UI-only: it never reaches the
  model or the prompt cache. `--notify=false` skips it.

Tell the patrol's owner as well: the notice says the instructions changed, not
what they now say.

### Changing a patrol's schedule

```
fleet patrol show <schedule_id>                                   # note schedule and def_version
fleet patrol set-schedule <schedule_id> --cron "30 6 * * *" \
    --expect-def-version <def_version from show> --reason "why it changed" --dry-run
fleet patrol set-schedule <schedule_id> --cron "30 6 * * *" [--timezone America/New_York] \
    --expect-def-version <def_version from show> --reason "why it changed" --yes
```

The same is **Change schedule** on a patrol in **Settings → Admin → Chats**.
`set-schedule`:

- takes `--cron`, `--timezone` (an IANA name), or both; the one you leave out
  stays as it is;
- validates exactly as the owner's own edit does: a 5-field cron (or
  `@daily`-style descriptor), a known timezone, at least 5 minutes between
  runs;
- prints the old and new schedule and the next five runs in the patrol's
  timezone; `--dry-run` stops there;
- refuses when the patrol changed after you read it (its `def_version` moved:
  the owner or another administrator edited its prompt, title or schedule) —
  read it again and rebuild the edit;
- changes only the cron and timezone: the owner, prompt, title and status stay
  as they are. A paused patrol stays paused and runs on the new schedule once
  resumed;
- bumps `def_version` like the owner's own edit, so a run the scheduler had
  already claimed under the old schedule is superseded, and recomputes the
  next run;
- writes a notice into the chat (`An administrator changed the schedule of the
  patrol "…" from "30 6 * * 1-5" (America/New_York) to "30 6 * * *"
  (America/New_York). Reason: …`) and records `patrol_schedule` in
  `fleet chats actions`;
- refuses a one-shot timer, and a cancelled or completed patrol.

The running server picks the new next run up on its next scheduler pass.

## Memory administration — fleet memory

Look after people's personal memories from the host
([ADR-0130](adr/0130-operators-look-after-memories-from-the-host.md); every
subcommand and flag is in [`MEMORY.md`](MEMORY.md#admin-cli)). On a
single-box install, with `sudo`; on Kubernetes,
`kubectl -n fleet exec deploy/fleet -- fleet memory …`.

```
sudo fleet memory summary                                        # who has how many, waiting suggestions first
sudo fleet memory purge-proposals --user EMAIL --older-than 30d  # what would go
sudo fleet memory purge-proposals --user EMAIL --older-than 30d --apply
sudo fleet memory common                                         # what several people have each saved
sudo fleet memory common --markdown                              # as bullets for a persona
sudo fleet memory retire --id ID ID --apply
```

Every change is a dry run until `--apply`, and is then recorded with the chat
changes (`fleet chats actions`). Memories are what people told the assistant
about themselves: read them only when you have to. The people are not told of a change.

## Where the sandbox build fits

The execution sandbox is a **per-client bundle artifact**: each bundle ships its
own `sandbox/Containerfile` — or none. Each release publishes the generic
bundle's image, signed (`ghcr.io/elcanotek/fleet-sandbox`); a bundle with no
Containerfile, or the generic one, runs it — `bootstrap` and `update` verify it
and pull it by digest. A bundle with its own Containerfile is built on the box,
on that verified image when it declares `FLEET_SANDBOX_BASE`
([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md)); `update` rebuilds it when the
Containerfile, the manifest's `sandbox.tag` or the release base changed, the tag
is missing from the service user's image store, or the installed image aged past
`FLEET_SANDBOX_MAX_AGE_DAYS` (default 7 — see
[`docs/SANDBOX-IMAGE-FRESHNESS.md`](SANDBOX-IMAGE-FRESHNESS.md)); `status`
verifies the resolved image runs.
Registry
publish stays opt-in — set `sandbox.image` in the bundle manifest to a prebuilt
ref and all three steps consume that instead of building.
