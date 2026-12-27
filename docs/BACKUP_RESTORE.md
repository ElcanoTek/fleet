# Backup & restore (disaster recovery)

fleet keeps **two stores in one Postgres database**, each in its own schema
([ONE-DATABASE.md](ONE-DATABASE.md)):

- **chat** (schema `chat`) — conversations, turn events, chat users (the `internal/store` pool).
- **sched** (schema `sched`) — scheduled tasks and the Operations Center's data (the `internal/sched/db` pool).

Losing the chat store loses every conversation; losing the sched store loses
every scheduled task. There is no other copy. Back both up.

The databases are **not** the whole state, though: fleet also persists plain
files on disk that `fleet backup` does **not** capture — attachment/upload
files (`<data dir>/attachments`, whose paths conversation history references
for image replay), task upload files (`<data dir>/temp_uploads`), and the
per-conversation workspaces (`./workspace`), except the connector state that
`--db=all` archives (below). On a systemd deploy these all
live under `/var/lib/fleet` (the unit's `StateDirectory`); a box migrated from
the legacy chat app may additionally serve attachment files from the legacy
data dir at its original path (see [`CUTOVER.md`](CUTOVER.md) step 6). Include
those directories in your file-level backups alongside the DB dumps —
restoring the DBs alone brings back the conversations and tasks but not the
files they reference (history replay silently drops a missing file).

**Neither are the secrets in the env file.** `/etc/fleet/fleet.env` is in no
dump, and one value in it cannot be regenerated:
`FLEET_MCP_OAUTH_ENCRYPTION_KEY` encrypts the credentials the database stores
(remote MCP logins and keys, LLM provider keys, notification secrets, A2A push
secrets). Without the old key they cannot be read, and `bootstrap.sh` gives
every new box a key of its own. Keep a copy of the env file somewhere safe,
**apart from the dumps**: together they hold every credential. Moving to a new
box: [Restoring onto a new box](#restoring-onto-a-new-box).

**Connector state is archived with the dump.** Client-bundle connectors keep
deployment-wide state as files under `<workspace root>/mcp-runs/` (written
host-side only, read-only in every sandbox): a campaign-code counter
(`mcp-runs/campaign-codes`), the team's email templates
(`mcp-runs/email-templates`). No schema holds them, and some cannot be rebuilt
safely (a counter that comes back empty can hand out a code it already gave),
so `fleet backup --db=all` also writes `fleet-files-<stamp>.tar.gz` beside the
dump — see [Connector state](#connector-state).

**API keys are a file too.** Every API key — the Operations Center's keys and
the user keys `fleet chat`, `fleet acp` and fleet-bench sign in with — lives
in `<data dir>/api_keys.json` (with its `audit_log.jsonl`), not in any schema,
and no dump includes it. Back it up beside the dump. A user key is bound to
its account's id ([PRINCIPAL.md](PRINCIPAL.md)), so after restoring an older
database, or rebuilding one whose accounts were created again (new ids), the
user keys of those accounts answer 403 `key_predates_account`; `fleet sched
apikey list` shows which account each key is bound to. The remedy is to mint
new keys for those accounts (`fleet sched apikey create <name> --type user
--user <email>`) and delete the old ones.

`fleet backup` / `fleet restore` wrap `pg_dump -Fc` (PostgreSQL
custom format) and `pg_restore`. (These are operator-CLI verbs of the unified
`fleet` binary; the `fleet-admin` spelling was removed with the shim —
[ADR-0060](adr/0060-remove-the-fleet-admin-shim.md).)
Both stores and the identity schema between them live in the one database:
`chat`, `sched`, and `core` (the one users table, #2049 M4 —
[IDENTITY.md](IDENTITY.md)), which both stores' rows reference.

- **`fleet backup` (`--db=all`, the default and the backup timer's)** writes
  **one** file, `fleet-all-<stamp>.dump`: a single `pg_dump -n chat -n core
  -n sched`, so a single snapshot. The accounts and the chat and sched rows
  that name them are consistent with each other.
- **`--db=chat` / `--db=sched`** still dump one store's schema plus `core`
  (for inspection or a hand migration), but **fleet no longer restores them**.

**Restore is whole-database only** (#2049 M6, [ADR-0107](adr/0107-one-migration-runner.md)).
The two stores and `core` share one migration history (the ledger
`core.schema_versions`, [MIGRATIONS.md](MIGRATIONS.md)), so `fleet restore`
puts back the whole database from a `fleet-all-<stamp>.dump`, in one
transaction. It refuses, before changing anything:

- `--db=chat` / `--db=sched` (single-store restores), with what to do instead;
- a dump that lacks any of `chat`, `core` and `sched` (a per-store dump, an
  older two-file backup, a dump of the removed two-database layout);
- a dump from before the one identity table (no `core.users`);
- a dump from before the one migration ledger (no `core.schema_versions`), into
  any database, an empty one included;
- a dump from before the move to one database (its store in schema `public`).

If one of those old dumps is all there is, restore it with the release that made
it, upgrade that install, and take a `fleet-all` dump from there. The ledger
comes back with the dump.

## Prerequisites

- The PostgreSQL client tools `pg_dump`, `pg_restore` and `psql` on `PATH` (same major
  version as the server, or newer).
- The same DSN resolution every other `fleet` operator verb uses: `DATABASE_URL`
  with the store's schema (a `--chat-database-url` / `--sched-database-url`
  gets the store's schema too, unless it names one itself).

  On a bootstrapped box these live in the env file, so the verbs need no extra
  flags when run from the fleet environment.

Connection parameters — **including the password** — are passed to `pg_dump` /
`pg_restore` through their environment (`PGPASSWORD`, `PGHOST`, …), never on the
command line, so a secret never appears in `ps` output. Any DSN printed in a log
line is redacted.

## Back up

```sh
# The whole fleet (chat, core, sched; one snapshot) into the current directory:
fleet backup
# → fleet-all-20260623T140506Z.dump

# One store (plus core), into a chosen directory:
fleet backup --db=chat  --out /var/backups/fleet
fleet backup --db=sched --out /var/backups/fleet
```

`--db` accepts `chat`, `sched`, or `all` (the default). `--db=all` needs the
chat and sched DSNs to reach the same database (they do unless overridden
with `--chat-database-url` / `--sched-database-url`); otherwise it refuses and
asks for one store at a time. The dump filename is
`fleet-<db>-<UTC timestamp>.dump`, so successive backups never clobber one
another. Each dump path is printed on **stdout** (the human-readable progress
line goes to stderr), so a script can capture the paths.

`--db=all` also writes **`fleet-files-<UTC timestamp>.tar.gz`** (same stamp)
with the [connector state](#connector-state), and prints its path on stdout as
well. With no connector state on the box it writes nothing and says so.

Every dump is **verified** immediately after it is written (`pg_restore --list`
confirms it is a valid custom-format archive); a corrupt dump fails the run
non-zero rather than reporting a false success.

**Output directory** resolves to `--out`, else `FLEET_BACKUP_DIR`, else the
current directory.

**Retention pruning** — `--prune` deletes this tool's own dumps
(`fleet-{all,chat,sched}-*.dump`) and connector-state archives
(`fleet-files-*.tar.gz`) older than `FLEET_BACKUP_RETENTION_DAYS` (default
30) from the output directory after a successful backup. The knob must be a
positive whole number: since #1273 it is a row in the one env-knob registry
(`internal/config/knobs.go`), and a malformed or non-positive value **fails the
prune** with an error naming the variable instead of silently pruning against
the 30-day default — deleting backups off a misread retention is not a
recoverable mistake. The backup itself still succeeds; only the prune step
fails, with the usual config-error exit code 1:

```sh
fleet backup --db=all --out /var/backups/fleet --prune
# backed up whole fleet database (chat, core, sched) → …/fleet-all-…dump (verified)
# pruned 3 old backup(s) older than 30 days
```

## Restore

```sh
fleet restore --db=all /var/backups/fleet/fleet-all-20260623T140506Z.dump
```

(`--db=all` is the default and the only restore; see above for what it
refuses.)

In **one transaction**, restore drops the `chat`, `core` and `sched` schemas with
everything in them, recreates them and loads the dump. So it is idempotent over
an already-migrated database, leaves other schemas alone, and a restore that
fails part way changes nothing. Owners and grants are not restored, so a
differently-owned target (the common cross-box case) works. The database itself
must exist: bootstrap creates it, else `createdb`. `pg_restore` and `psql` must
both be on `PATH`.

Because restore **overwrites a live database**, it first verifies the dump is a
valid archive, then asks for confirmation on an interactive terminal:

```
WARNING: this will OVERWRITE the live whole fleet database (chat, core, sched) from …/fleet-all-….dump. Continue? [y/N]:
```

Pass `--no-confirm` (alias `--yes`) for scripted restores. In a
non-interactive context (a pipe or CI) without it, restore refuses rather than
silently overwriting.

When a restore fails, the last line says which side failed and, unless the
commit had already been sent, that the database was not changed:

| Message | Meaning |
|---|---|
| `integrity check failed for …` | not a `pg_dump -Fc` file, or damaged in its table of contents; nothing was tried |
| `pg_restore could not read … to the end (a damaged dump? …)` | damaged further in, which the integrity check cannot see: use another dump |
| `… is not a whole-fleet dump (it lacks schema …)` | a `--db=chat` / `--db=sched` dump |
| `psql could not restore into …` | the target: the line above it says which (no such database, server not reachable, no such role) |

**Stop the fleet service before restoring** so nothing writes mid-restore:

```sh
fleet stop
fleet restore --db=all fleet-all-….dump
fleet restart
fleet status        # both DBs answer SELECT 1, unit healthy
```

The database self-migrates on connect (one runner, every store open), so a dump
taken from an older schema is brought up to date when the service restarts. A
dump from a **newer** release than the installed one is not: install that
release first.

**Tasks catch up.** A one-time task or timer that fell due between the backup
and the restore is still "scheduled" in the dump, so it runs as soon as the
service starts, even if the old box already ran it (and sent its email). Look at
Operations Center → Tasks after a restore, and never leave the old box running
beside the new one: both would run every schedule.

## Restoring onto a new box

`fleet restore` puts back the database only. On a fresh box, a restore with
nothing else brings back sign-in (accounts and passwords), chats, memories and
schedules, and leaves these broken until you do the matching step:

| Not in the dumps | Without it |
|---|---|
| `FLEET_MCP_OAUTH_ENCRYPTION_KEY` (env file) | No stored credential can be read. Connections still *show* as connected, but their calls fail; admin LLM providers are not loaded at all (one unreadable key takes out every one of them; the boot log says so). |
| `APP_SESSION_SECRET` (env file) | Everyone has to sign in again. Nothing is lost. |
| the rest of the env file (`OPENROUTER_API_KEY`, SSO, connector variables) | whatever each one configures |
| `data/api_keys.json` | Every API key answers 401. |
| `data/attachments/` | Chats load and list the attachment names, but the model no longer sees the images on later turns. No error is shown; the log has a `loadHistoryImageParts` line. |
| `data/temp_uploads/` | A scheduled task with an uploaded file fails when a connector in its run needs the file ("stage task inputs: …"); one that uses no such connector runs without it and can still report success. Re-running or copying the task is refused with "file not found". |
| `workspace/` | Files and charts the assistant made answer 404. `mcp-runs/` in it is the [connector state](#connector-state), which `fleet backup --db=all` does archive. |

Before you need it, copy these from the old box, next to the dumps but off that
box (and the env file apart from them):

```sh
fleet backup --db=all --out /var/backups/fleet
tar -czpf /root/fleet-data.tar.gz -C /var/lib/fleet \
  data/attachments data/temp_uploads data/api_keys.json data/audit_log.jsonl workspace
```

Those are the default paths of a systemd install (`WorkingDirectory=/var/lib/fleet`,
`FLEET_DATA_DIR=./data`, `EMAIL_ATTACHMENT_DIR=./data/attachments`,
`FLEET_WORKSPACE_ROOT=./workspace`); leave out any that does not exist there,
or substitute the paths configured by those variables in `/etc/fleet/fleet.env`.

On the new box, install the **same release or a newer one** (`bootstrap.sh`,
[DEPLOYMENT.md](DEPLOYMENT.md)) with the **same data directory**: chats store the
full path of each image, so a box with another data directory drops them even
when the files are there. Then, as root:

```sh
fleet stop
# 1. In /etc/fleet/fleet.env, set FLEET_MCP_OAUTH_ENCRYPTION_KEY and
#    APP_SESSION_SECRET (and your other settings) to the old box's values.
#    Keep the new box's DATABASE_URL.
# 2. The files, then the connector state as of the dump:
tar -xzpf /root/fleet-data.tar.gz -C /var/lib/fleet
tar -xzpf /var/backups/fleet/fleet-files-….tar.gz -C /var/lib/fleet/workspace
chown -R fleet:fleet /var/lib/fleet/data /var/lib/fleet/workspace
# 3. The database:
fleet restore --db=all /var/backups/fleet/fleet-all-….dump
fleet restart
fleet status
```

Then check: sign in; open a chat with an image and ask about it; run a task that
has a file; call the API with an old key; and in Settings → Admin, test an LLM
provider and use a connected account. "A stored credential cannot be decrypted"
means the old `FLEET_MCP_OAUTH_ENCRYPTION_KEY` is not in place. If that key is
lost, the credentials are too: enter each LLM provider key again, and remove and
re-add each remote connection.

## Connector state

What `fleet backup --db=all` archives in `fleet-files-<stamp>.tar.gz`: every
directory directly under `<workspace root>/mcp-runs/` (the workspace root is
`FLEET_WORKSPACE_ROOT` from the shell or the env file, else `workspace` under
the service home: `/var/lib/fleet/workspace` on a systemd box) **except** the per-run
`task-<task UUID>` directories (matched by that exact name) — one scheduled
occurrence's ledger, removed by the maintenance sweep once its task is done —
with every file and folder inside it. Paths in the archive start with
`mcp-runs/`, relative to the workspace root, and keep their owner and mode.

- **Never followed:** a symlinked `mcp-runs/` fails the archive; symlinks,
  sockets, FIFOs and devices inside it are skipped. Files are opened inside
  `mcp-runs/` only (an `os.Root`), so nothing outside it can be read into the
  archive.
- **No connector lock is taken.** Each file is copied up to the size it had when
  it was opened. A connector whose state is an append-only log plus a counter
  replaced by rename (the campaign-code store) reads such a copy as its state at
  that moment, at worst minus a line torn mid-append, which its reader skips.
- **Bounded:** over 1 GiB of files — counted as they are copied, so a file that
  grows during the run counts at its copied size — fails the archive rather than filling the
  backup disk every night for the retention window; connector state is counters,
  logs and templates.
- **Checked:** the archive is written under a temporary name, read back end to
  end (gzip checksum, every entry), then renamed into place, owner-only (0600).
- **A failure keeps the dump.** The verified database dump stays, the prune
  still runs, and the run exits 5 so the timer, the journal and `fleet doctor`
  show it.

**Restore** with `tar`, as root, with the service stopped so no connector writes
mid-restore, then put the database back as usual:

```sh
fleet stop
tar -xzpf /var/backups/fleet/fleet-files-20261126T020000Z.tar.gz -C /var/lib/fleet/workspace
fleet restore --db=all /var/backups/fleet/fleet-all-20261126T020000Z.dump
fleet restart
```

`tar -x` as root restores the files' owner (the service user) and modes. It
overwrites the files the archive holds and leaves any others in place. A
connector may have its own steps after a restore (the campaign-code store's
"After a restore" in the client bundle's `deal_profiles/README.md`: codes issued
after the archive was taken are not in it).

## Verifying a backup

A backup you have never restored is not a backup. To verify a dump without
touching production, restore it into a throwaway database:

```sh
createdb fleet_verify
pg_restore --exit-on-error --no-owner --no-acl -d fleet_verify fleet-all-….dump
psql -d fleet_verify -c "SELECT
  (SELECT count(*) FROM core.users)         AS accounts,
  (SELECT count(*) FROM chat.conversations) AS chats,
  (SELECT count(*) FROM sched.tasks)        AS tasks"
dropdb fleet_verify
```

Run it as a role that may create databases (`sudo -u postgres` on a bootstrapped
box; pipe the root-owned dump in: `… -d fleet_verify < fleet-all-….dump`). The
counts should look like your fleet's. (`\dt` alone answers "Did not find any
tables": they are in the schemas `chat`, `core` and `sched`, so it takes
`\dt chat.*`.) A `--db=chat` or `--db=sched` dump can be inspected the same way
with its own tables, but `fleet restore` does not take it.

The automated round-trip test (`internal/admincli/backup_all_test.go`,
`TestBackupAllIsOneSnapshot`) does this against scratch databases with the real
backup and restore code: it seeds rows in all three schemas, backs up, restores
over a live database and checks the rows, then restores a damaged dump and
checks that nothing changed.

## Scheduling daily backups

A scheduled backup is a **host** operation — it runs `pg_dump` against the
loopback Postgres and writes to a host directory. It is therefore driven by a
**systemd timer** (or cron), **not** a Fleet scheduled task: a Fleet task runs an
agent inside a network-isolated sandbox that cannot reach the host's Postgres or
filesystem, so it is the wrong mechanism for a host backup.

**`scripts/bootstrap.sh --enable-service` installs and enables the timer by
default.** It creates the backup directory if it is missing (`/var/backups/fleet`,
mode `0700`, root-owned — a dump holds every conversation, task and user row),
writes `FLEET_BACKUP_DIR` and `FLEET_BACKUP_RETENTION_DAYS` into `fleet.env`,
installs the two units, and runs `systemctl enable --now fleet-backup.timer`.
Re-running bootstrap converges rather than duplicating: an already-installed unit
is left alone (unit drift is `fleet doctor`'s job), enabling a live timer is a
no-op, and a backup directory that already exists keeps whatever ownership and
permissions you gave it (bootstrap says so rather than re-moding a shared mount;
the unit's `UMask=0077` keeps the dump *files* owner-only either way). Both
settings resolve **process env > the value already in `fleet.env` > the
default**, so a directory or retention you edited into the env file survives
every later re-run — export `FLEET_BACKUP_DIR` / `FLEET_BACKUP_RETENTION_DAYS`
on the bootstrap command line to change them. `FLEET_BACKUP_DIR` must be
absolute (a relative value would resolve against the unit's `/` working
directory) and the retention a positive integer; bootstrap refuses on the runs
that write those keys.

Pass **`--no-backup-timer`** to opt out — the right choice if you snapshot the
volume or the hypervisor, or ship dumps offsite with your own tooling.

The units live in the repo at [`deploy/fleet-backup.service`](../deploy/fleet-backup.service)
and [`deploy/fleet-backup.timer`](../deploy/fleet-backup.timer), so they are
version-controlled and covered by doctor's unit-drift check like `fleet.service`
and `fleet-web.service`. On an already-provisioned box, install + enable the
pair in one command (it also creates the backup directory; see
[docs/TIMERS.md](TIMERS.md)):

```sh
sudo fleet timers install --backup
```

`fleet update` also offers the install interactively when the pair is missing
(`--no-timers` silences the offer for boxes that back up another way). The
equivalent by hand:

```sh
install -D -m 0644 deploy/fleet-backup.service /etc/systemd/system/fleet-backup.service
install -D -m 0644 deploy/fleet-backup.timer   /etc/systemd/system/fleet-backup.timer
install -d -m 0700 -o root -g root /var/backups/fleet
systemctl daemon-reload && systemctl enable --now fleet-backup.timer
systemctl list-timers fleet-backup.timer   # next + last fire
systemctl start fleet-backup.service       # run one backup now
```

The service reads the same env file as the fleet service, so the DSNs and
`FLEET_BACKUP_DIR` / `FLEET_BACKUP_RETENTION_DAYS` resolve from there; the unit
carries `Environment=FLEET_BACKUP_DIR=/var/backups/fleet` as a fallback default,
which the env file overrides. It runs as **root** — it reads the 0600 root-owned
credential file and writes into the 0700 root-owned backup directory.

The `oneshot` service exits non-zero if any dump fails its integrity check, so a
failed backup surfaces in `systemctl status fleet-backup` and the journal.

## What `fleet doctor` reports

Backups used to be the one operational essential doctor did not check, so a box
with no backups at all could report `38 ok, 0 advisories` (issue #966 — found on
a production deployment five days in). Both halves of doctor
([`scripts/doctor.sh`](../scripts/doctor.sh) and the in-process
`internal/boxdoctor` behind Settings → Admin → System checks) now report:

| State | Verdict |
|---|---|
| the `fleet-backup` timer + service pair not installed (either half missing) | **advisory** — backing up at the volume/hypervisor layer is a valid answer, so this never fails the box, and doctor never installs the timer for you (its hint names the opt-in: `sudo fleet timers install --backup`) |
| installed but not enabled | **advisory** — it will never fire; `systemctl enable --now fleet-backup.timer` |
| enabled but not active | **advisory** — `is-enabled` only reads the install symlink, so a stopped timer fires nothing while the service's `Result` still says `success`; `systemctl start fleet-backup.timer` |
| enabled + active, last run failed | **failure** — the dump did not complete; `journalctl -u fleet-backup -n 50` |
| enabled + active, no failed run recorded | ok |

A timer that has been failing for a week is worse than no timer, because the box
looks covered — hence the failed-run case is the one that fails doctor.

## What this does NOT protect against

Be clear-eyed about the scope of a scheduled `fleet backup`:

- **It is not offsite backup.** The dumps land on the same host — usually the
  same disk — as the databases they came from. They survive a bad migration, an
  accidental delete, or a botched restore; they do not survive losing the host,
  the volume, or the datacenter. Copy them somewhere else (object storage,
  another box, a snapshot of the backup volume) if that matters to you, and
  verify the copy by restoring it.
- **It does not hold the encryption key.** Stored connector and LLM provider
  credentials are in the dump encrypted, and useless without the old env file's
  `FLEET_MCP_OAUTH_ENCRYPTION_KEY`
  ([Restoring onto a new box](#restoring-onto-a-new-box)).
- **It does not capture on-disk files**, apart from the connector state under
  `mcp-runs/`. `fleet backup` dumps the two stores — no attachment/upload files,
  no conversation workspaces, no API key file (see the file list at the top of
  this page). Restoring the dumps brings back conversations
  and tasks but not the files they reference.
- **It is not tested by taking it.** A dump is verified as a readable archive,
  not as a restorable database. Do the round trip described in
  [Verifying a backup](#verifying-a-backup) at least once.
