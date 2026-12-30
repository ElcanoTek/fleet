// Package admincli is the operator/admin command dispatch for the unified
// `fleet` CLI (#461). It folds chat's chat-admin (chat users) and moc's
// -create-user/-set-role flags (sched users + API keys) into one tool, plus MCP
// credential-account management and the bootstrap/update/status lifecycle.
// The `fleet` binary calls Run for every verb that is not `serve` (see
// cmd/fleet classifyInvocation); nothing here
// boots the server (that is `fleet serve`). The transitional `fleet-admin`
// binary that also called Run has been removed — ADR-0060.
//
// Subcommands (invoked as `fleet <verb>`):
//
//	fleet bootstrap [--postgres=local|external] [--client-config <url|path>] [--enable-service] [--dry-run]
//	fleet update    [--tag <vYYYY.MM.DD.N>] [--no-pull] [--client-config <dir>] [--service <name>] [--yes] [--dry-run]
//	fleet release   latest | fetch | sandbox | install | rollback
//	fleet status    [--service <name>] [--no-sandbox]
//	fleet doctor    [--check] [--no-restart] [--dry-run]
//	fleet diagnose  [--output <file>] [--service <name>] [--no-sandbox]
//	fleet start|restart|stop [--service <name>]
//	fleet logs      [--service <name>] [-n 50] [-f]   (a.k.a. tail)
//	fleet timers install [--backup] [--maintenance] [--src <dir>] [--dry-run]
//	fleet chat                                        (interactive agent TUI, #457; --message for one-shot)
//	fleet acp                                         (Agent Client Protocol agent on stdio, #984 — for ACP clients to launch)
//	fleet admin add|list|rm                           (one-step full admin across both user planes)
//	fleet account-events export                       (every chat account's membership as JSON Lines, for an identity provider's import)
//	fleet config set-openrouter-key|set-auth-pubkey|set-browserbase-key|set-env|unset-env   (guided credential/env-file writes)
//	fleet config explain [KEY...] [--all] [--json]   (the configuration registry, #2053)
//	fleet env [show|edit]                             (print the env files secrets-masked / open one in an editor)
//	fleet chat user add|update|role|del|list
//	fleet sched user add|update|set-role|del|list
//	fleet sched apikey create|list|revoke|rotate|delete
//	fleet sched task list|export|import|set-model|set-credentials|set-description|set-limits|set-owner|tag|estimate|batch-create
//	fleet patrol list|show|set-prompt|set-schedule|pause|resume    (operator access to chat patrols; set-prompt is diffed, CAS-guarded, backed up, noticed; set-schedule previews the next runs, CAS-guarded, noticed)
//	fleet chats list|people|show|history|note|send|stop|transfer|delete|restore|notice|set|actions|request   (chat administration, ADR-0115)
//	fleet sched trigger create|list|delete|rotate
//	fleet sched dlq list|replay
//	fleet sched budget list|create|delete
//	fleet task run <task.yaml>   (local one-shot through the governed runtime — dispatched by the fleet binary)
//	fleet task export|import    (definition-only #238: portable JSON/YAML, name-based conflict resolution)
//	fleet mcp account set|list|del
//	fleet demo-branding show|set|reset                (rebrand a running demo box; FLEET_DEMO_MODE only)
//	fleet worktree list|prune [--workspace DIR] [--older-than DUR]
//	fleet backup  [--db=chat|sched|all] [--out DIR]
//	fleet restore  [--db=all] <fleet-all dump>
//	fleet import <bundle.json> [--dry-run] [--live-only]
//
// The operator lifecycle is bootstrap → update → status/doctor: bootstrap
// provisions a box, update rolls a new version in place, status reports health
// (quick, read-only, in-process), and doctor diagnoses AND repairs box-level
// drift (wraps scripts/doctor.sh; needs root except --check/--dry-run), and warns
// about removed CHAT_/CUTLASS_ env spellings that are still set (ADR-0106).
// bootstrap + update are thin wrappers over scripts/bootstrap.sh +
// scripts/update.sh. restart/stop/logs are day-2 conveniences over the host
// systemd unit (systemctl/journalctl).
//
// Passwords are NEVER taken on argv — pass `--password -` to read from stdin.
// Email/username normalization, bcrypt.DefaultCost, and the 0-users
// unprovisioned guard are preserved from the source tools.
package admincli

import (
	"fmt"
	"os"

	"github.com/ElcanoTek/fleet/internal/acp"
	"github.com/ElcanoTek/fleet/internal/version"
)

var runDispatch = map[string]func([]string) int{
	"bootstrap":      cmdBootstrap,
	"update":         cmdUpdate,
	"release":        cmdRelease,
	"extract-deploy": cmdExtractDeploy,
	"cleanup":        cmdCleanup,
	"status":         cmdStatus,
	"cache-stats":    cmdCacheStats,
	"usage":          cmdCacheStats,
	"doctor":         cmdDoctor,
	"diagnose":       cmdDiagnose,
	"start":          cmdStart,
	"restart":        cmdRestart,
	"stop":           cmdStop,
	"logs":           cmdLogs,
	"tail":           cmdLogs,
	"timers":         cmdTimers,
	"motd":           cmdMOTD,
	"chat":           cmdChat,
	"model":          cmdModel,
	"acp":            acp.Run,
	"sched":          cmdSched,
	"patrol":         cmdPatrol,
	"patrols":        cmdPatrol,
	"sweep":          cmdSweep,
	"chats":          cmdChats,
	"memory":         cmdMemory,
	"admin":          cmdAdmin,
	"account-events": cmdAccountEvents,
	"config":         cmdConfig,
	"env":            cmdEnv,
	"task":           cmdTask,
	"mcp":            cmdMCP,
	"demo-branding":  cmdDemoBranding,
	"worktree":       cmdWorktree,
	"migrate":        cmdMigrate,
	"backup":         cmdBackup,
	"restore":        cmdRestore,
	"import":         cmdImport,
}

// Run dispatches one admin/operator subcommand (argv[0] is the verb) and returns
// the process exit code. It is the single entry point the `fleet` binary calls
// for every non-`serve` verb.
func Run(argv []string) int {
	if len(argv) == 0 {
		Usage()
		return 1
	}
	switch argv[0] {
	case "version", "--version", "-v":
		// Build identity: the date-based release stamped by scripts/version.sh
		// at build time (there is no VERSION file — ADR-0059), plus the VCS
		// revision when the stamp lacks it. Touches no DB/host, so it works
		// anywhere.
		fmt.Println("fleet " + version.String())
		return 0
	case "-h", "--help", "help":
		Usage()
		return 0
	}
	if fn, ok := runDispatch[argv[0]]; ok {
		return fn(argv[1:])
	}
	fmt.Fprintf(os.Stderr, "unknown command %q\n\n", argv[0])
	Usage()
	return 1
}

// Usage prints the top-level help to stderr.
func Usage() {
	fmt.Fprint(os.Stderr, usageText)
}

// UsageText returns the top-level help verbatim. Exported so the cmd/fleet
// tests can check the usage lines of the in-binary verbs (validate-config,
// mcp test) against the FlagSets that actually parse them — this text
// once advertised --client-config and --check-model-api for validate-config,
// two flags that never existed.
func UsageText() string { return usageText }

const usageText = `fleet — unified operator CLI  (run "fleet serve" to start the server)

Chat with the agent (TUI, #457):
  fleet chat                                          (interactive Bubble Tea chat with the fleet agent)
  fleet chat --message "<text>" [--no-tui]            (one-shot: stream the reply to stdout; scriptable)
  fleet chat [--conversation <id>] [--model <slug>] [--key-file <path>] [--email …] [--server …]

Serve an ACP client (Agent Client Protocol over stdio — Zed, JetBrains, Neovim, Emacs, …; docs/ACP.md):
  fleet acp [--email …] [--server …] [--model <slug>] [--timeout 4h]

Preflight & diagnostics (in-binary; no server needed):
  fleet validate-config [--bundle-path <dir>] [--skip-network-checks] [--json] [--retired-only] [--boot-bundle]
                                                      (dry-run the boot: every env knob, the bundle manifest, MCP catalog,
                                                       personas; --skip-network-checks omits the DB/MCP/model-API probes;
                                                       exit 0 = would boot, 1 = refused, 2 = usage. --retired-only: only the
                                                       read-only scan for removed CHAT_/CUTLASS_ variables, exit 7 when found.
                                                       --boot-bundle: only whether this release starts with the bundle —
                                                       no network, no database — exit 8 when not,
                                                       10 when that depends on variables it does not know)
  fleet mcp test [--all | <server> ...] [--deep] [--bundle-path <dir>] [--timeout 30s] [--json]
                                                      (per-server smoke: spawn it host-side like the broker, handshake,
                                                       tools/list; --deep also calls its auth-status/probe tool — docs/MCP-TESTING.md)
  fleet generate-vapid-keys                           (mint the Web Push VAPID key pair for the env file — docs/PUSH-NOTIFICATIONS.md)

Operator lifecycle (bootstrap → update → status/doctor):
  fleet bootstrap [--postgres=local|external] [--client-config <url|path>] [--enable-service] [--dry-run]
  fleet update    [--check] [--tag <vYYYY.MM.DD.N> [--allow-downgrade]] [--no-pull] [--client-config <dir>] [--service <name>]
                  [--adopt-units] [--wait] [--force] [--yes] [--dry-run]
                                                             (installs the newest signed release: verify, swap, restart, wait for
                                                              /readyz, roll back automatically — no Go or Node on the box;
                                                              --check: read-only "running vX, vY is published" + whether the client bundle is behind;
                                                              --adopt-units: adopt shipped systemd units that drifted, without the prompt;
                                                              --wait: wait for running tasks/turns to finish; --force: update even if busy)
  fleet release   latest | fetch | sandbox | install | rollback   (the signed-artifact steps fleet update runs — docs/RELEASE-ARTIFACTS.md;
                                                              sudo fleet release rollback: put fleet.prev back, restart, wait for /readyz)
  fleet extract-deploy [--check] <dir>                 (write this binary's operator scripts, units and generic bundle to <dir>;
                                                             update and bootstrap keep them at /usr/local/lib/fleet)
  fleet cleanup   [--dry-run] [--deep]                 (reclaim build cruft: dangling podman layers + Go caches)
  fleet status    [--service <name>] [--no-sandbox]    (quick read-only health report; non-zero exit if unhealthy)
  fleet cache-stats [--days 14] [--by all|day|user] [--json]  (prompt cache hit/miss report by date & user; alias: fleet usage)
  fleet usage     [--days 14] [--by all|day|user] [--json]    (alias for fleet cache-stats)
  fleet doctor    [--check] [--no-restart] [--dry-run]  (deep box pass: diagnose AND repair drift — packages, rootless
                                                             podman prereqs, unit drift, env files, services, sandbox smoke,
                                                             the installed release. Needs root; --check only diagnoses;
                                                             --dry-run prints the checklist)
  fleet diagnose  [--output <file>] [--service <name>] [--no-sandbox]
                                                             (redacted support bundle: status + config names + DB versions + sandbox image → .tar.gz)
  fleet start     [--service <name>]                   (systemctl start; needs root/sudo — distinct from "fleet serve", which runs the daemon in the foreground)
  fleet restart   [--service <name>] [--wait] [--force] (systemctl restart; blocks on running tasks/turns unless --wait or --force)
  fleet stop      [--service <name>] [--wait] [--force] (systemctl stop; blocks on running tasks/turns unless --wait or --force)
  fleet logs      [--service <name>] [-n 50] [-f]      (journalctl tail; -f follows; a.k.a. tail)
  fleet timers install [--backup] [--maintenance] [--dry-run]
                                                        (install + enable the daily fleet-backup / fleet-maintenance
                                                         systemd timers from deploy/; idempotent, never overwrites an
                                                         installed unit. Needs root except --dry-run; on a box without
                                                         systemd it says what to schedule instead)
  fleet motd      [--service <name>] [--no-color]      (login banner: version + service state + commands; no secrets)

Users and credentials:
  fleet admin add <email>                             (ONE step: web login + chat-admin + Operations Center admin; prompts for password)
  fleet admin list                                    (every chat login + whether it's an Operations Center admin)
  fleet admin rm <email> [--no-confirm]               (DELETES the account and everything it owns, admin or not: login,
                                                       Operations Center access, conversations, owned projects, memories,
                                                       remote MCP connections, user API keys, files. Asks first: shows the
                                                       counts and wants the email typed back; without a terminal it refuses
                                                       unless --no-confirm (alias --yes). Refused while the server runs —
                                                       delete from Settings → Admin → Users then, or stop the server)
  fleet account-events export                         (every chat account's membership as JSON Lines, read-only; what central
                                                       Auth's import-teams reads)
  fleet config set-openrouter-key                     (hidden prompt; or --key -; upserts OPENROUTER_API_KEY into the server env file)
  fleet config set-browserbase-key                    (hidden prompt; or --key -; upserts BROWSERBASE_API_KEY into the server env file —
                                                       mints hosted-browser live views; see docs/BROWSERBASE.md)
  fleet config set-auth-pubkey [<key>|--from <file>]  (enable Elcano SSO: validates + writes AUTH_SIGNING_PUBKEY into the server env file;
                                                       accepts the "auth pubkey" output line verbatim; --login-url/--cookie-domain optional)
  fleet config set-env <KEY> [--value -]              (upsert ANY key into the server env file as exactly one line:
                                                       duplicates removed, 0600 + owner kept; value from stdin/hidden prompt, never argv)
  fleet config unset-env <KEY>                        (remove every line for KEY)
  fleet config explain [KEY ...] [--all] [--json] [--no-unit]
                                                      (each setting's CONFIGURED value and its source, from what it can see: the
                                                       systemd unit's environment, your shell, the env file, aliases, defaults
                                                       incl. inherited ones — not the server's in-memory config; secrets redacted.
                                                       No KEY: every set/noted setting; --all: every one — docs/CONFIGURATION.md)
  fleet env [show]                                    (print the server env file with secret values masked)
  fleet env edit [--editor CMD]                       (open the server env file in $EDITOR, or pick
                                                       nano/vim/helix interactively; offered via dnf install if missing.
                                                       Restores 0600 and prints the validate/restart apply hints)
  fleet chat user add <email>    --password -
  fleet chat user update <email> --password -
  fleet chat user role <email>   --role member|viewer|admin [--team <id>]
  fleet chat user del <email> [--no-confirm]          (the same deletion as admin rm: asks first, refused while the server runs)
  fleet chat user list
  fleet chat set-model --model <slug> [--from-model <slug>] [--notify] [--dry-run] [--no-confirm]
  fleet model status [--json]                         (effective workspace model tiers + chat & task counts by model)
  fleet model set [--model <slug>] [--chat-model <slug>] [--task-model <slug>] [--fallback-model <slug>] [--chats=true] [--tasks=true] [--notify=true] [--rollout=true] [--offline] [--dry-run] [--yes] [--json]
                                                      (persist workspace_settings tiers, hot-reload live server, update chats + recurring/scheduled tasks, and post chat upgrade notices)
  fleet model rollout [--model <slug>] [--chat-model <slug>] [--task-model <slug>] [--fallback-model <slug>] [--chats=true] [--tasks=true] [--notify=true] [--set-workspace-tiers] [--dry-run] [--yes] [--json]
                                                      (roll out model upgrades across chats + recurring/scheduled tasks; omit model flags to sync everything to the box's effective tiers)
  fleet model reset [--tier all|default|task|fallback] [--rollout=true] [--notify=true] [--offline] [--dry-run] [--yes] [--json]
                                                      (revert workspace_settings overrides to env/compiled defaults, hot-reload, and sync existing chats + tasks)
  fleet sched user add <username> --role admin|client|readonly --password -
  fleet sched user update <username> --password -
  fleet sched user set-role <username> --role admin|client|readonly
  fleet sched user del <username>                     (ends Operations Center access only; the account and its data stay.
                                                       An admin's access is their role: fleet chat user role <email> --role member)
  fleet sched user list
  fleet sched apikey create <name> [--type admin|task|webhook|readonly] [--rate-limit-per-minute N] [--trigger-slugs a,b] [--role admin]
                                                      (typed keys are fleet_<type>_<base58>, legacy --role keys sk-…; send as X-API-Key.
                                                       Writes the store fleet.service reads — announced as "key store:"; FLEET_DATA_DIR overrides)
  fleet sched apikey list
  fleet sched apikey revoke <key-id>
  fleet sched apikey rotate <key-id> [--grace-hours 24]   (fresh secret, same type/scope; old key valid through the grace window)
  fleet sched apikey delete <key-id>
  fleet chats list|people|show|history|note|send|stop|transfer|delete|restore|notice|set|actions|request   (administer any chat: ADR-0115; fleet chats --help)
  fleet memory summary|list|common|purge-proposals|retire|restore|delete|edit|promote-to-project|allow-team-chats
                                                      (everyone's personal memories: count, clean up, find what people share.
                                                       Changes are a dry run until --apply: ADR-0130; fleet memory --help)
  fleet patrol list [--user EMAIL] [--conversation ID] [--timers] [--all] [--json]   (chat patrols across every user)
  fleet sweep [scan|pause] [--days N] [--kind patrol|task] [--all] [--json]   (dead-task & patrol sweep / cost-overrun protector; fleet sweep --help)
  fleet patrol show <schedule_id> [--json | --prompt-only]   (one patrol: owner, schedule, prompt + its sha256)
  fleet patrol set-prompt <schedule_id> --file <path|-> --expect-sha256 <hex> --reason <text> [--title T] [--notify=false] [--dry-run] [--yes]
                                                      (operator prompt edit: prints the diff, refuses a stale edit, backs the old prompt
                                                       up under /var/backups/fleet/patrol-prompts, notes the change in the chat)
  fleet patrol set-schedule <schedule_id> [--cron EXPR] [--timezone TZ] --expect-def-version N --reason <text> [--dry-run] [--yes] [--json]
                                                      (operator cadence/timezone edit: previews the next runs in the patrol's timezone,
                                                       refuses a stale edit, notes the change in the chat)
  fleet patrol pause|resume <schedule_id> --reason <text>   (as the owner's own pause/resume, recorded and noted in the chat)
  fleet sched task list [--status scheduled] [--limit 50] [--json]   (most recent first; the daily-driver read)
  fleet sched task export > tasks.json    (versioned JSON of scheduled tasks → stdout)
  fleet sched task import [--replace-status] < tasks.json
                                                 (recreate tasks from stdin; upsert on id. An id that already
                                                  exists here is a write over live state: a status collision is
                                                  refused unless --replace-status is passed, a running/leased
                                                  task is never written over, and lease columns are never
                                                  imported onto an existing row — docs/OPERATORS.md)
  fleet sched task batch-create --from-file <file> [--atomic]
                                                 (submit multiple tasks atomically or best-effort from a JSON file)
  fleet sched task set-model --model <slug> [--fallback-model <slug>] [--from-model <slug>] [--dry-run] [--no-confirm]
  fleet sched task set-credentials <task_id> --allow server[:account] ... | --clear   (per-task MCP credential allowlist)
  fleet sched task set-description <task_id> <text>|-    (operator docs; - reads stdin, e.g. < TASK_README.md)
  fleet sched task set-limits <task_id> --memory-mb N --cpus N --pids N | --clear
                                                 (per-task sandbox cgroup override; --clear reverts to global defaults)
  fleet sched task set-owner <task_id> <username>   (reassign a task + the rest of its chain later runs continue from)
  fleet sched task tag <task_id> --add <tag> ... --remove <tag> ...   (organize tasks by label)
  fleet sched task estimate --model <slug> --prompt <text> [--max-iter N] [--mcp-tools N] [--max-cost USD] [--system-prompt <text>] [--json]   (pre-submission cost forecast; no DB, no model call)
  fleet sched trigger create --task <task_id> --slug <slug> [--kind webhook|email] | list | rotate <trigger_id> | delete <trigger_id>   (event triggers; #177/#511)
  fleet sched dlq list [--tag <tag>] [--limit N] [--json] | replay <task_id>   (dead-letter queue review/replay; #253)
  fleet sched budget list | create --scope user|key --principal <id> --window day|week|month [--soft-usd N] [--hard-usd N] [--soft-tokens N] [--hard-tokens N] | delete <budget_id>
  fleet task run <task.yaml> [--log FILE] [--workspace DIR]   (local one-shot through the governed runtime)
  fleet task export [--ids uuid1,uuid2] [--format json|yaml] [--recurrence-only]   (definition-only export → stdout; #238)
  fleet task import [--from tasks.yaml] [--format json|yaml] [--dry-run] [--conflict error|skip|replace]   (definition-only import; #238)
  fleet mcp account set <server> <account> --secret KEY=-   (value via stdin; writes the SERVER env file, like config set-*)
  fleet mcp account list <server>
  fleet mcp account del <server> <account>
  fleet mcp reload [--server <addr>] [--admin-key <key>] [--json]
    (hot-reload the MCP catalog without a restart (#218); re-reads the bundle
     and applies server add/remove/restart to the live agent. Equivalent to
     kill -HUP. Uses ADMIN_API_KEY / FLEET_ORCHESTRATOR_ADDR by default.)
    (account names are canonicalized: hyphen/space fold to underscore and case
     is ignored, so client-a, client_a, and Client_A name ONE seat — use
     distinct base words, not separators, to keep seats apart)
  fleet mcp schema-issues [--server <addr>] [--admin-key <key>] [--json]
    (MCP tools whose input schema Fleet translated for the model or withheld
     from it, as recorded by the running server's turns; fleet doctor reads
     it. Uses ADMIN_API_KEY / FLEET_ORCHESTRATOR_ADDR by default.)

Demo boxes (FLEET_DEMO_MODE=true; docs/BRANDING.md):
  fleet demo-branding show  [--json]
  fleet demo-branding set   [--app-name NAME] [--login-title TITLE] [--login-tagline TEXT] [--primary #rrggbb]
                            [--accent #rrggbb] [--light-bg #rrggbb] [--dark-bg #rrggbb] [--spinner ring|halo|pulse|orbit]
                            [--logo PATH | --clear-logo] [--json]
  fleet demo-branding reset [--json]
    (put a prospect's brand on the running server, sign-in page included, with no restart; an empty
     value goes back to the bundle's. Uses ADMIN_API_KEY / FLEET_ORCHESTRATOR_ADDR by default;
     exit 4 when the server is not in demo mode.)

Git worktree isolation hygiene (#180; tasks with worktree_config enabled):
  fleet worktree list  [--workspace DIR]                       (per-run worktrees and their records)
  fleet worktree prune [--workspace DIR] [--older-than 24h] [--dry-run]
    (remove stale <workspace>/.fleet-worktrees/* dirs and their records; runs no git)

Database migrations (#256):
  fleet migrate status [--database-url <dsn>] [--json]   (read-only: applied vs pending of the one migration sequence, core.schema_versions)
  fleet migrate down --to <version> [--dry-run] [--no-confirm]   (undo migrations above <version> (>= 177), newest first; back up first)
  fleet migrate force <version> [--database-url <dsn>] [--no-confirm]   (repair the ledger after a half-applied migration)

Backup / restore (pg_dump -Fc / pg_restore; --db=all is one file, one snapshot):
  fleet backup  [--db=chat|sched|all] [--out DIR]   (all = one snapshot of chat+core+sched, plus the connectors' state
                                                     folders under <workspace>/mcp-runs as fleet-files-<stamp>.tar.gz; prints the paths)
  fleet restore  [--db=all] [--no-confirm] <fleet-all dump>
                                                     (whole database only, one transaction; drops and reloads the chat, core and sched schemas;
                                                      asks first)

Legacy migration (one-time; docs/LEGACY-IMPORT.md):
  fleet import <bundle.json> [--dry-run] [--live-only]   (ingest a chat/moc migration bundle; idempotent re-runs)

Connection:
  Database: --database-url, else DATABASE_URL / DB_* parts — ONE database, the chat store in
            schema chat and the sched store in schema sched (docs/ONE-DATABASE.md)
  Env file: --env-file, else FLEET_ENV_FILE, else /etc/fleet/fleet.env when /etc/fleet exists, else .env.local
            (one resolution for config set-*, env, mcp account, and the validate-config/mcp test preflights)

bootstrap + update wrap scripts/bootstrap.sh + scripts/update.sh (found via
FLEET_ROOT, ./scripts, or the binary's dir). status runs read-only checks
in-process: both DBs reachable, the sandbox image present + runnable, required
env vars set, the client bundle loads, and the systemd unit state.

Passwords are read from stdin with --password - (never on argv).

These verbs delete or overwrite what nothing else brings back, and ask first on a terminal:
restore, migrate down/force, chat set-model, sched task set-model, model set/rollout/reset,
admin rm, chat user del. Without a terminal they refuse unless --no-confirm (alias --yes) is
passed. (chats delete --permanent never asks: it needs --yes every time.)

  fleet version                                       (print build version + VCS revision; a.k.a. --version)

Exit codes: 0 ok · 1 usage error, refused preflight, or a refused write (ambiguous
  delete, status collision) · 2 not found (user, task, trigger, budget, memory)
  — and usage error on the in-binary verbs (validate-config, mcp test) and
  cleanup/timers · 3 already exists (sched user) · 4 wrong state (task
  not editable / not dead-lettered) · 5 operational failure (DB, filesystem,
  service, a cleanup where every prune failed) · 6 fleet status found the box unhealthy.
`
