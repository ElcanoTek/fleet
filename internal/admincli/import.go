package admincli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/cron"
	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
	"github.com/ElcanoTek/fleet/internal/store"
)

// cmdImport implements `fleet import <bundle.json>` — the one-time legacy
// migration ingest (docs/LEGACY-IMPORT.md). The bundle is a versioned JSON
// envelope produced by the deprecated chat repo's `chat-admin export` and the
// deprecated moc repo's `moc -export-fleet`; each exporter owns the mapping
// from ITS legacy schema into this format, so fleet stays generic: it only
// knows how to route the `chat` section into the chat store and the `sched`
// section into the sched store.
//
//	fleet import chat-bundle.json --dry-run
//	fleet import chat-bundle.json
//	fleet import moc-bundle.json --live-only
//
// Every write is keyed on the source identity (email / conversation UUID /
// memory UUID / sched username / task UUID / log task UUID) and SKIPPED when
// that identity already exists in fleet — re-running an import never
// duplicates data and never reverts state fleet has since written (#713: a
// task that already ran in fleet must not flip back to pending, a leased task
// must not lose its lease, fleet-side run history must not be replaced).
// --overwrite restores the old upsert behavior for the restore-from-bundle
// use case, replacing already-present sched tasks and run logs in place — with
// two limits it does NOT lift (#1267, import_policy.go): a task that is
// running/leased on this box is refused per-record, and the bundle's lease
// columns are never written onto an existing row.

// migrationBundleFormat / migrationBundleVersion pin the envelope contract.
// Import rejects an unknown format or version rather than guessing.
const (
	migrationBundleFormat  = "fleet-migration-bundle"
	migrationBundleVersion = 1
)

// migrationBundle is the top-level envelope. Sections are optional: a chat
// export carries only Chat, a moc export only Sched.
type migrationBundle struct {
	Format     string        `json:"format"`
	Version    int           `json:"version"`
	ExportedAt string        `json:"exported_at,omitempty"`
	Source     string        `json:"source,omitempty"`
	Chat       *chatSection  `json:"chat,omitempty"`
	Sched      *schedSection `json:"sched,omitempty"`
}

// chatSection reuses the store's import record types directly — they ARE the
// documented wire shape (timestamps in unix seconds, the chat store's native
// representation).
type chatSection struct {
	Users         []store.ImportedUser         `json:"users,omitempty"`
	Conversations []store.ImportedConversation `json:"conversations,omitempty"`
	Memories      []store.ImportedMemory       `json:"memories,omitempty"`
}

// schedSection carries sched users, tasks (definitions PLUS identity and
// runtime state, unlike the definition-only TaskExportRecord), and raw run
// logs. Timestamps are RFC3339, the sched store's native representation.
type schedSection struct {
	Users []bundleSchedUser `json:"users,omitempty"`
	Tasks []bundleTask      `json:"tasks,omitempty"`
	Logs  []bundleLog       `json:"logs,omitempty"`
}

type bundleSchedUser struct {
	ID           uuid.UUID  `json:"id"`
	Username     string     `json:"username"`
	PasswordHash string     `json:"password_hash"`
	Role         string     `json:"role"`
	CreatedAt    time.Time  `json:"created_at"`
	LastLogin    *time.Time `json:"last_login,omitempty"`
}

type bundleTask struct {
	ID                     uuid.UUID  `json:"id"`
	Prompt                 string     `json:"prompt"`
	Name                   string     `json:"name,omitempty"`
	Description            string     `json:"description,omitempty"`
	Model                  *string    `json:"model,omitempty"`
	FallbackModel          *string    `json:"fallback_model,omitempty"`
	MaxIterations          *int       `json:"max_iterations,omitempty"`
	Priority               int        `json:"priority"`
	InstructionSelfImprove bool       `json:"instruction_self_improve,omitempty"`
	Status                 string     `json:"status"`
	CreatedAt              time.Time  `json:"created_at"`
	StartedAt              *time.Time `json:"started_at,omitempty"`
	CompletedAt            *time.Time `json:"completed_at,omitempty"`
	Result                 *string    `json:"result,omitempty"`
	ErrorMessage           *string    `json:"error_message,omitempty"`
	AgentSessionID         *string    `json:"agent_session_id,omitempty"`
	ScheduledFor           *time.Time `json:"scheduled_for,omitempty"`
	Recurrence             string     `json:"recurrence,omitempty"`
	Timezone               string     `json:"timezone,omitempty"`
	CreatedBy              *uuid.UUID `json:"created_by,omitempty"`
	Files                  []string   `json:"files,omitempty"`
	FileNames              []string   `json:"file_names,omitempty"`
	// SerializationKey is the opaque per-task mutual-exclusion token (#709,
	// #712): at most one task per key is active at a time, enforced at fleet's
	// claim gate exactly as the legacy scheduler enforced it. Carried verbatim
	// so a live recurring task keeps its serialization guarantee across the
	// migration instead of silently losing it.
	SerializationKey *string `json:"serialization_key,omitempty"`
}

type bundleLog struct {
	TaskID      uuid.UUID       `json:"task_id"`
	SessionData json.RawMessage `json:"session_data"`
}

// importStats accumulates per-kind outcomes for the final summary.
type importStats struct {
	created map[string]int
	skipped map[string]int
	// filtered counts records excluded by an operator FILTER (--live-only),
	// kept apart from skipped so the summary never mislabels a deliberate
	// exclusion as "already present".
	filtered map[string]int
	errors   int
	// warnings are non-fatal per-record notes (clamped role, dropped
	// conversation reference, unparseable terminal-task cron, …).
	warnings []string
	// tasksWithFiles counts imported tasks referencing attachment files — the
	// operator must copy those from the legacy DATA_DIR (see the runbook).
	tasksWithFiles int
	// liveTasksImported counts live (pending/scheduled) tasks written, which
	// arrive with fleet's runtime defaults (sandbox egress OFF, no MCP
	// selection) rather than the legacy scheduler's — the summary tells the
	// operator to re-scope them (#714).
	liveTasksImported int
}

func newImportStats() *importStats {
	return &importStats{created: map[string]int{}, skipped: map[string]int{}, filtered: map[string]int{}}
}

func (st *importStats) warnf(format string, a ...any) {
	st.warnings = append(st.warnings, fmt.Sprintf(format, a...))
}

func (st *importStats) errorf(format string, a ...any) {
	st.errors++
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", a...)
}

func cmdImport(argv []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	chatDB := fs.String("chat-database-url", "", "chat Postgres DSN (default DATABASE_URL, schema chat)")
	schedDB := fs.String("sched-database-url", "", "sched Postgres DSN (default DATABASE_URL, schema sched)")
	dryRun := fs.Bool("dry-run", false, "validate and print the plan without writing")
	liveOnly := fs.Bool("live-only", false, "sched section: import only live (pending/scheduled) tasks; skip terminal tasks and run logs")
	overwrite := fs.Bool("overwrite", false, "restore mode: replace sched tasks and run logs whose UUID already exists in fleet (default is to skip them, so a re-run never reverts live state). A task that is running/leased here is still never overwritten, and lease columns are never imported onto an existing row.")
	// The flag set mixes value flags (--*-database-url) and boolean flags, and
	// the bundle path may come before OR after them — splitPositionalMixed is
	// the only splitter that parses both orders correctly (#714).
	file, flagArgs := splitPositionalMixed(argv, map[string]bool{
		"dry-run": true, "live-only": true, "overwrite": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	if strings.TrimSpace(file) == "" {
		return errf(1, "usage: fleet import <bundle.json> [--dry-run] [--live-only] [--overwrite]")
	}
	// A second positional, or anything after "--" (where fs.Parse stops, so
	// a --dry-run there was never read), is refused rather than ignored.
	if fs.NArg() > 0 {
		return errf(1, "import takes one bundle (got also %q)", fs.Args())
	}

	//nolint:gosec // G304: the bundle path is an operator-supplied CLI positional (like backup/restore's dump paths), never request or LLM input.
	body, err := os.ReadFile(file)
	if err != nil {
		return errf(1, "read bundle: %v", err)
	}
	var bundle migrationBundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return errf(1, "parse bundle: %v", err)
	}
	if bundle.Format != migrationBundleFormat {
		return errf(1, "not a migration bundle: format is %q (want %q)", bundle.Format, migrationBundleFormat)
	}
	if bundle.Version != migrationBundleVersion {
		return errf(1, "unsupported bundle version %d (this build imports version %d)", bundle.Version, migrationBundleVersion)
	}
	if bundle.Chat == nil && bundle.Sched == nil {
		return errf(1, "bundle has neither a chat nor a sched section — nothing to import")
	}

	// The chat and sched stores need DISTINCT schemas. The resolved DSNs
	// always give them that: one database with a chat and a sched schema
	// (config.ResolveDSNs, #2049), and a --*-database-url gets its store's
	// schema (chatDSN / schedDSN). What is left is two flags that name their
	// own schema and land both stores in ONE schema of one database. A
	// dual-section bundle would then mix the two stores' tables in a single
	// run, so it is refused; a single-section bundle's flag names its target
	// explicitly and is honored.
	if bundle.Chat != nil && bundle.Sched != nil {
		cdsn, cerr := chatDSN(*chatDB)
		sdsn, serr := schedDSN(*schedDB)
		if cerr == nil && serr == nil && config.EnsureDistinctStores(cdsn, sdsn) != nil {
			return errf(1, "chat and sched DSNs resolve to the same schema of one database, which would mix the two stores' tables — set only DATABASE_URL (fleet then uses schemas chat and sched), or drop the schema from the --*-database-url flags")
		}
	}

	ctx := context.Background()
	stats := newImportStats()
	if bundle.Source != "" {
		fmt.Printf("bundle source: %s (exported_at %s)\n", bundle.Source, bundle.ExportedAt)
	}
	if *dryRun {
		fmt.Println("dry-run: validating and planning only — nothing will be written")
	}

	if bundle.Chat != nil {
		dsn, err := chatDSN(*chatDB)
		if err != nil {
			return errf(1, "%v", err)
		}
		chatStore, err := openChatStoreDSN(dsn)
		if err != nil {
			return errf(1, "open chat DB: %v", err)
		}
		err = importChatSection(ctx, chatStore, bundle.Chat, *dryRun, stats)
		_ = chatStore.Close()
		if err != nil {
			return errf(5, "chat section: %v", err)
		}
	}

	if bundle.Sched != nil {
		st, code := openSchedStorage(*schedDB)
		if st == nil {
			return code
		}
		importSchedSection(ctx, st, bundle.Sched, schedImportOpts{
			dryRun:    *dryRun,
			liveOnly:  *liveOnly,
			overwrite: *overwrite,
		}, stats)
		_ = st.Close()
	}

	printImportSummary(stats, *dryRun)
	if stats.errors > 0 {
		return 3
	}
	return 0
}

// chatCatalog is the loaded client-config bundle's MCP-server and persona name
// sets, used to WARN (never fail) when an imported conversation references a
// name the target deployment doesn't know: an unknown optional_mcp_servers_enabled
// entry silently never matches the runtime catalog (the opt-in goes dead), and
// a non-empty unknown persona runs that conversation on the default persona —
// or, when the manifest sets a tool policy for it (narrowed), fails every turn
// of it (#714; httpapi.bundlePersonaRunsDefault). Best-effort — when no bundle
// loads, validation is skipped with one warning rather than blocking the
// migration.
type chatCatalog struct {
	loaded  bool
	servers map[string]bool
	// personas is the bundle's persona file names (personas/*.yaml, the
	// extension in any case), exactly as on disk.
	personas map[string]bool
	// narrowed is the persona names (clientconfig.PersonaBaseName) the
	// manifest's personas: block gives a tool policy that narrows something.
	narrowed map[string]bool
}

// loadChatCatalog reads the client-config bundle (FLEET_CLIENT_CONFIG_DIR,
// else the baked-in default dir): server names from the MCP catalog plus the
// curated remote-MCP catalog (the two namespaces conversation opt-ins can
// name), persona file names from personas/*.yaml (what conversation.persona
// resolves against at prompt-build time).
func loadChatCatalog(stats *importStats) chatCatalog {
	b, err := clientconfig.Load("")
	if err != nil {
		stats.warnf("client-config bundle not loadable (%v) — skipped MCP opt-in / persona validation; verify imported conversations' opt-ins and personas against the deployed bundle manually", err)
		return chatCatalog{}
	}
	cat := chatCatalog{loaded: true, servers: map[string]bool{}, personas: map[string]bool{}, narrowed: map[string]bool{}}
	for i := range b.Personas {
		if policy, ok := b.PersonaToolPolicy(b.Personas[i].Name); ok && (len(policy.Allow) > 0 || len(policy.Deny) > 0) {
			cat.narrowed[clientconfig.PersonaBaseName(b.Personas[i].Name)] = true
		}
	}
	for i := range b.MCPCatalog {
		cat.servers[b.MCPCatalog[i].Name] = true
	}
	for i := range b.RemoteMCPCatalog {
		cat.servers[b.RemoteMCPCatalog[i].Name] = true
	}
	// The persona files by exact name: a turn reads only the .yaml file
	// agent.PersonaFileName names, so a .yml one is no persona a chat can run,
	// and "trader" does not read trader.YAML on a case-sensitive file system.
	if entries, err := os.ReadDir(b.PersonasDir); err == nil {
		for _, e := range entries {
			if name := e.Name(); !e.IsDir() && strings.HasSuffix(strings.ToLower(name), ".yaml") {
				cat.personas[name] = true
			}
		}
	}
	return cat
}

// shipsPersona reports whether a turn on a conversation whose persona is p
// finds its file: p in any form the turn loads (agent.PersonaFileName).
func (cat chatCatalog) shipsPersona(p string) bool {
	return cat.personas[agent.PersonaFileName(p)]
}

// unknownPersonaWarning is the import's warning for a persona the loaded
// bundle does not ship, set on n imported conversations: what their turns do
// now (httpapi.bundlePersonaRunsDefault) and how to fix it.
func (cat chatCatalog) unknownPersonaWarning(name string, n int) string {
	narrowed := cat.narrowed[clientconfig.PersonaBaseName(name)]
	switch {
	case narrowed && n == 1:
		return fmt.Sprintf("persona %q (set on 1 conversation) is not in the loaded bundle's personas/, and the manifest sets it a tool policy — every turn on that conversation will fail until the persona file is added or the conversation is reassigned", name)
	case narrowed:
		return fmt.Sprintf("persona %q (set on %d conversations) is not in the loaded bundle's personas/, and the manifest sets it a tool policy — every turn on those conversations will fail until the persona file is added or the conversations are reassigned", name, n)
	case n == 1:
		return fmt.Sprintf("persona %q (set on 1 conversation) is not in the loaded bundle's personas/ — that conversation will run on the default persona until the persona is added or the conversation is reassigned", name)
	}
	return fmt.Sprintf("persona %q (set on %d conversations) is not in the loaded bundle's personas/ — those conversations will run on the default persona until the persona is added or the conversations are reassigned", name, n)
}

// importChatSection applies users → conversations → memories, in that order
// (memories consult which conversations exist). Order within a kind doesn't
// matter — every record is independent, and failures are per-record
// (accumulated in stats) so one bad row never aborts the section mid-run.
func importChatSection(ctx context.Context, chatStore *store.Store, sec *chatSection, dryRun bool, stats *importStats) error {
	for _, u := range sec.Users {
		if dryRun {
			// The plan predicts the real run's refusal (store.ImportUser).
			if _, ok := pgtext.CheckedEmail(u.Email); !ok {
				stats.errorf("import user %q: %s", u.Email, identity.RefusedEmailMessage)
				continue
			}
			exists, err := chatStore.IsUser(ctx, u.Email)
			if err != nil {
				return fmt.Errorf("check user %s: %w", u.Email, err)
			}
			bump(stats, "chat users", !exists)
			continue
		}
		created, err := chatStore.ImportUser(ctx, u)
		if err != nil {
			stats.errorf("%v", err)
			continue
		}
		bump(stats, "chat users", created)
	}

	// Aggregate catalog mismatches per NAME (not per conversation) so a legacy
	// deployment with hundreds of conversations opted into one renamed server
	// yields one actionable warning, not hundreds.
	cat := loadChatCatalog(stats)
	unknownServers := map[string]int{}
	unknownPersonas := map[string]int{}
	noteCatalogMismatches := func(c store.ImportedConversation) {
		if !cat.loaded {
			return
		}
		for _, name := range c.OptionalMCPServersEnabled {
			if !cat.servers[name] {
				unknownServers[name]++
			}
		}
		if p := strings.TrimSpace(c.Persona); p != "" && !strings.HasPrefix(p, store.UserPersonaRefPrefix) && !cat.shipsPersona(p) {
			unknownPersonas[p]++
		}
	}

	imported := make(map[string]bool, len(sec.Conversations))
	for _, c := range sec.Conversations {
		noteCatalogMismatches(c)
		if dryRun {
			// The plan predicts the real run's refusal (store.ImportConversation).
			if _, ok := pgtext.CheckedEmail(c.UserEmail); !ok {
				stats.errorf("import conversation %s: owner %q: %s", c.ID, c.UserEmail, identity.RefusedEmailMessage)
				continue
			}
			exists, err := chatStore.HasConversation(ctx, c.ID)
			if err != nil {
				return fmt.Errorf("check conversation %s: %w", c.ID, err)
			}
			imported[c.ID] = true
			bump(stats, "conversations", !exists)
			if !exists {
				stats.created["messages"] += len(c.Messages)
			} else {
				stats.skipped["messages"] += len(c.Messages)
			}
			continue
		}
		created, err := chatStore.ImportConversation(ctx, c)
		if err != nil {
			stats.errorf("%v", err)
			continue
		}
		imported[c.ID] = true
		bump(stats, "conversations", created)
		if created {
			stats.created["messages"] += len(c.Messages)
		} else {
			stats.skipped["messages"] += len(c.Messages)
		}
	}

	for _, m := range sec.Memories {
		convExists := false
		if m.ConversationID != "" {
			convExists = imported[m.ConversationID]
			if !convExists {
				var err error
				convExists, err = chatStore.HasConversation(ctx, m.ConversationID)
				if err != nil {
					// Per-record, matching the sched section's posture: one
					// failed lookup must not abort the section after users and
					// conversations were already written (#714).
					stats.errorf("memory %s: check conversation %s: %v", m.ID, m.ConversationID, err)
					continue
				}
			}
			if !convExists {
				stats.warnf("memory %s: conversation %s not present — reference dropped", m.ID, m.ConversationID)
			}
		}
		if dryRun {
			// The plan predicts the real run's refusal (store.ImportMemory).
			if _, ok := pgtext.CheckedEmail(m.UserEmail); !ok {
				stats.errorf("import memory %s: owner %q: %s", m.ID, m.UserEmail, identity.RefusedEmailMessage)
				continue
			}
			// Existence check so the plan's created/skipped split matches what
			// the real run will do (#714) — previously every memory was counted
			// "created" even when already present.
			exists, err := chatStore.HasMemory(ctx, m.ID)
			if err != nil {
				stats.errorf("memory %s: %v", m.ID, err)
				continue
			}
			bump(stats, "memories", !exists)
			continue
		}
		created, err := chatStore.ImportMemory(ctx, m, convExists)
		if err != nil {
			stats.errorf("%v", err)
			continue
		}
		bump(stats, "memories", created)
	}

	// Catalog-mismatch warnings (#714), one per distinct name (sorted for a
	// stable summary). Opt-ins go silently dead (the stored name never matches
	// the runtime catalog — legacy chat stored un-suffixed names while bundles
	// use *_mcp); a conversation on an unknown persona runs on the default
	// persona instead, unless the manifest sets that persona a tool policy:
	// then every turn on it fails until the persona file is added or the
	// conversation is reassigned.
	for _, name := range sortedKeys(unknownServers) {
		stats.warnf("optional MCP server %q (enabled on %s) is not in the loaded catalog — the opt-in will be inert until a catalog server with that exact name exists", name, plural.Count(unknownServers[name], "conversation", "conversations"))
	}
	for _, name := range sortedKeys(unknownPersonas) {
		stats.warnf("%s", cat.unknownPersonaWarning(name, unknownPersonas[name]))
	}

	// Make migrated history searchable. BackfillSearchContent pages the whole
	// messages table for rows missing from the FTS side-table — idempotent and
	// batched, exactly what the server runs at startup.
	if !dryRun {
		if n, err := chatStore.BackfillSearchContent(ctx); err != nil {
			stats.warnf("FTS backfill: %v (the server re-runs it at startup)", err)
		} else if n > 0 {
			fmt.Printf("indexed %s for search\n", plural.Count(n, "imported message", "imported messages"))
		}
	}
	return nil
}

// importableTaskStatus is the set of statuses ANY import may write — the
// legacy bundle importer's birth gate and, since #1267, the `sched task
// import` envelope gate (validateImportedTask). The exporters normalize
// anything transient (moc's assigned/leased/running) to a terminal status
// before export; import stays strict rather than guessing — the
// transient/paused states are explicitly rejected because they carry
// lease/pause state no imported row can honor: a row imported as leased or
// running would sit stranded until lease recovery noticed a lease that never
// existed, and one imported as paused would await an answer or a wake nothing
// will deliver.
//
// Pinned to the lifecycle table's legacy-import birth edges (both directions)
// by TestLegacyImportBirthStatusesMatchLifecycle, which also asserts the
// envelope path gates on this same predicate.
func importableTaskStatus(s models.TaskStatus) bool {
	switch s {
	case models.TaskStatusPending, models.TaskStatusScheduled,
		models.TaskStatusSuccess, models.TaskStatusError,
		models.TaskStatusCancelled, models.TaskStatusDeadLettered:
		return true
	case models.TaskStatusLeased, models.TaskStatusRunning,
		models.TaskStatusPausedAwaitingInput,
		models.TaskStatusPausedAwaitingWake:
		return false
	default:
		return false
	}
}

// schedImportOpts carries the operator switches for the sched section.
type schedImportOpts struct {
	dryRun bool
	// liveOnly imports only live (pending/scheduled) tasks, dropping terminal
	// history and run logs.
	liveOnly bool
	// overwrite replaces tasks/logs whose UUID already exists in fleet (restore
	// mode). Default false: already-present rows are skipped so a re-run can
	// never revert live task state or replace fleet-side run history (#713).
	overwrite bool
}

// importSchedSection applies users → tasks → logs. Users first so task
// created_by remapping can consult them; logs last so they attach to imported
// task ids. Every failure here is per-record (accumulated in stats) — nothing
// aborts the section.
func importSchedSection(ctx context.Context, st *storage.Storage, sec *schedSection, opts schedImportOpts, stats *importStats) {
	dryRun := opts.dryRun
	remap := importSchedUsers(ctx, st, sec.Users, dryRun, stats)

	// presentTasks tracks every task UUID that exists (or will exist after this
	// run) in fleet, so the log pass can reject an orphan log — one whose task
	// is neither in the bundle nor in fleet — identically in dry-run and real
	// runs, instead of dry-run passing what the real run's FK would fail (#714).
	presentTasks := make(map[uuid.UUID]bool, len(sec.Tasks))
	for _, bt := range sec.Tasks {
		task, live, err := buildImportedTask(st, bt, remap, stats)
		if err != nil {
			stats.errorf("task %s: %v", bt.ID, err)
			continue
		}
		if opts.liveOnly && !live {
			stats.filtered["tasks"]++
			continue
		}
		// Does fleet already hold this id, and may the bundle write it?
		// (skip-by-default #713 + the #1267 collision policy — see the helper.)
		present, write, err := resolveSchedTaskCollision(ctx, st, task, opts.overwrite)
		if err != nil {
			stats.errorf("task %s: %v", bt.ID, err)
			continue
		}
		// Recorded even when false (a plain map write, so the log pass's
		// lookups read the same as an absent key) — the successful-write case
		// below sets it true.
		presentTasks[bt.ID] = present
		if !write {
			bump(stats, "tasks", false)
			continue
		}
		if len(bt.Files) > 0 {
			stats.tasksWithFiles++
		}
		if !dryRun {
			if _, err := st.AddTaskWithContext(ctx, task); err != nil {
				stats.errorf("task %s: %v", bt.ID, err)
				continue
			}
		}
		presentTasks[bt.ID] = true
		if live {
			stats.liveTasksImported++
		}
		bump(stats, "tasks", true)
	}

	if opts.liveOnly {
		if n := len(sec.Logs); n > 0 {
			stats.filtered["run logs"] += n
		}
		return
	}
	for _, l := range sec.Logs {
		if l.TaskID == uuid.Nil || len(l.SessionData) == 0 || !json.Valid(l.SessionData) {
			stats.errorf("log %s: task_id and valid session_data JSON required", l.TaskID)
			continue
		}
		// Orphan check, identical in dry-run and real runs: a log whose task is
		// neither in the bundle nor already in fleet would fail the logs→tasks
		// FK on write (#714).
		present := presentTasks[l.TaskID]
		if !present {
			var err error
			present, err = st.TaskExists(ctx, l.TaskID)
			if err != nil {
				stats.errorf("log %s: %v", l.TaskID, err)
				continue
			}
		}
		if !present {
			stats.errorf("log %s: no matching task in the bundle or in fleet — run log not importable", l.TaskID)
			continue
		}
		exists, err := st.LogExists(ctx, l.TaskID)
		if err != nil {
			stats.errorf("log %s: %v", l.TaskID, err)
			continue
		}
		if exists && !opts.overwrite {
			// Skip-by-default (#713): fleet may have re-run the task since the
			// last import; its run history must survive a re-import.
			bump(stats, "run logs", false)
			continue
		}
		if !dryRun {
			if err := st.ImportLogRaw(ctx, l.TaskID, l.SessionData); err != nil {
				stats.errorf("log %s: %v", l.TaskID, err)
				continue
			}
		}
		bump(stats, "run logs", true)
	}
}

// resolveSchedTaskCollision decides what the legacy importer may do with one
// bundle task, given whatever row fleet already holds under that id. It reports
// whether the row is already present and whether the bundle may write it, and
// applies the #1267 lease policy to task before an allowed write:
//
//   - no row here: a plain create, nothing to protect.
//   - present WITHOUT --overwrite: skip-by-default (#713). Fleet's row may have
//     progressed (run, been leased, been cancelled) since the last import, and
//     writing the bundle's snapshot over it would flip a completed one-shot
//     back to pending (double execution) or null an active lease.
//   - present WITH --overwrite: restore mode. --overwrite IS this path's
//     explicit status opt-in — replacing an already-present row with the
//     bundle's snapshot is its documented purpose — but it does NOT license
//     writing over a row a worker is running right now (refused as a
//     per-record error), and the bundle's lease columns never land on an
//     existing row (import_policy.go, #1267).
//
// It only reads, so it runs in dry-run too: the printed plan can never pass
// what the real run would refuse.
func resolveSchedTaskCollision(ctx context.Context, st *storage.Storage, task *models.Task, overwrite bool) (present, write bool, err error) {
	existing, err := st.GetTaskWithContext(ctx, task.ID)
	if err != nil {
		return false, false, err
	}
	if existing == nil {
		return false, true, nil
	}
	if !overwrite {
		return true, false, nil
	}
	if err := importCollisionError(task, existing, true); err != nil {
		return true, false, err
	}
	preserveTargetLease(task, existing)
	return true, true, nil
}

// liveImportedStatus reports whether an imported row can dispatch (pending or
// scheduled) — the rows a malformed EXECUTION REQUIREMENTS line would fail.
func liveImportedStatus(s models.TaskStatus) bool {
	return s == models.TaskStatusPending || s == models.TaskStatusScheduled
}

// buildImportedTask converts one bundle task into a models.Task: minted through
// models.NewTask so every normalization (priority clamp, SLA defaults, timezone
// fallback, trigger type) matches a task created through the public API, then
// overlaid with the preserved source identity + runtime state. The bool result
// reports whether the task is live (pending/scheduled) as opposed to history.
func buildImportedTask(st *storage.Storage, bt bundleTask, remap map[uuid.UUID]uuid.UUID, stats *importStats) (*models.Task, bool, error) {
	if bt.ID == uuid.Nil {
		return nil, false, fmt.Errorf("missing id")
	}
	if strings.TrimSpace(pgtext.Content(bt.Prompt)) == "" { // as it will be stored
		return nil, false, fmt.Errorf("empty prompt")
	}
	status := models.TaskStatus(bt.Status)
	// Only a live row can dispatch; history is preserved verbatim (#1601).
	if liveImportedStatus(status) {
		if err := models.ValidateExecutionRequirements(bt.Prompt); err != nil {
			return nil, false, err
		}
	}
	if !importableTaskStatus(status) {
		return nil, false, fmt.Errorf("unsupported status %q (exporters must normalize transient statuses)", bt.Status)
	}
	live := status == models.TaskStatusPending || status == models.TaskStatusScheduled

	tz := strings.TrimSpace(bt.Timezone)
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			stats.warnf("task %s: unknown timezone %q — falling back to UTC", bt.ID, tz)
			tz = ""
		}
	}

	if bt.Recurrence != "" {
		if _, err := cron.ParseStandard(bt.Recurrence); err != nil {
			if live {
				return nil, live, fmt.Errorf("invalid recurrence %q: %w", bt.Recurrence, err)
			}
			// Terminal history: keep the row, the cron spec is never evaluated.
			stats.warnf("task %s: terminal task carries unparseable recurrence %q (kept as history)", bt.ID, bt.Recurrence)
		}
	}

	task := models.NewTask(models.TaskCreate{
		Name:                   bt.Name,
		Prompt:                 bt.Prompt,
		Description:            bt.Description,
		Model:                  bt.Model,
		FallbackModel:          bt.FallbackModel,
		MaxIterations:          bt.MaxIterations,
		Priority:               bt.Priority,
		InstructionSelfImprove: bt.InstructionSelfImprove,
		ScheduledFor:           bt.ScheduledFor,
		Recurrence:             bt.Recurrence,
		Timezone:               tz,
		Files:                  bt.Files,
		FileNames:              bt.FileNames,
		// SerializationKey (#712): carried verbatim (NewTask normalizes
		// empty/whitespace to nil) so a live recurring task keeps its ≤1-active
		// per-key guarantee across the migration.
		SerializationKey: bt.SerializationKey,
	})

	// Overlay the preserved source identity + runtime state.
	task.ID = bt.ID
	task.Status = status
	task.CreatedAt = bt.CreatedAt.UTC()
	task.StartedAt = bt.StartedAt
	task.CompletedAt = bt.CompletedAt
	task.Result = bt.Result
	task.ErrorMessage = bt.ErrorMessage
	task.AgentSessionID = bt.AgentSessionID
	if bt.CreatedBy != nil {
		owner := *bt.CreatedBy
		if mapped, ok := remap[owner]; ok {
			owner = mapped
		}
		task.CreatedBy = &owner
	}

	// Scheduling normalization for LIVE tasks only (history keeps its
	// timestamps verbatim): a recurring task whose next fire time was consumed
	// or is in the past gets the next tick recomputed in ITS timezone — the
	// same thing moc's own importer did. A one-shot with a past scheduled_for
	// stays due and fires shortly after import.
	if live && bt.Recurrence != "" &&
		(task.ScheduledFor == nil || !task.ScheduledFor.After(time.Now())) {
		next, err := st.ComputeNextRun(task)
		if err != nil {
			return nil, live, fmt.Errorf("compute next run: %w", err)
		}
		task.ScheduledFor = &next
		task.Status = models.TaskStatusScheduled
	}

	// Inert-task check (#714): status "scheduled" with no recurrence and no
	// scheduled_for passes every validation but never fires — the scheduler's
	// due query requires a non-NULL scheduled_for. Keep the row (normalizing to
	// pending would surprise the operator by running it immediately) but say so.
	if task.Status == models.TaskStatusScheduled && task.ScheduledFor == nil && bt.Recurrence == "" {
		stats.warnf("task %s: status \"scheduled\" with no recurrence and no scheduled_for — it will never fire; reschedule or cancel it after import", bt.ID)
	}
	return task, live, nil
}

// sortedKeys returns a map's keys in ascending order, so aggregated warnings
// print deterministically.
func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func bump(stats *importStats, kind string, created bool) {
	if created {
		stats.created[kind]++
	} else {
		stats.skipped[kind]++
	}
}

// printImportSummary emits the per-kind outcome table plus accumulated
// warnings, in a stable order.
func printImportSummary(stats *importStats, dryRun bool) {
	verb := "imported"
	if dryRun {
		verb = "would import"
	}
	order := []string{"chat users", "conversations", "messages", "memories", "sched users", "tasks", "run logs"}
	for _, kind := range order {
		c, s, f := stats.created[kind], stats.skipped[kind], stats.filtered[kind]
		if c == 0 && s == 0 && f == 0 {
			continue
		}
		line := fmt.Sprintf("%-12s %s %d, skipped %d (already present)", kind+":", verb, c, s)
		if f > 0 {
			line += fmt.Sprintf(", skipped %d (--live-only)", f)
		}
		fmt.Println(line)
	}
	if stats.tasksWithFiles > 0 {
		fmt.Printf("note: %s %s attachment files — copy them from the legacy DATA_DIR (docs/LEGACY-IMPORT.md step 4)\n", plural.Count(stats.tasksWithFiles, "task", "tasks"), plural.Word(stats.tasksWithFiles, "references", "reference"))
	}
	if stats.liveTasksImported > 0 {
		fmt.Printf("note: %s imported with fleet's runtime defaults — sandbox egress OFF (allow_network=false) and no MCP server selection. v1 runs had full egress and prompt-driven MCP loading, so re-scope tasks that need network or connectors before their next run (docs/LEGACY-IMPORT.md).\n", plural.Count(stats.liveTasksImported, "live task", "live tasks"))
	}
	for _, w := range stats.warnings {
		fmt.Printf("warning: %s\n", w)
	}
	if stats.errors > 0 {
		fmt.Printf("%s failed — fix and re-run; records already present in fleet are skipped on re-import (pass --overwrite to replace them)\n", plural.Count(stats.errors, "record", "records"))
	}
}

// importSchedUsers maps the bundle's Operations Center users onto accounts of
// the one identity table and returns the old-UUID → account-UUID remap the
// task pass attributes creators with.
func importSchedUsers(ctx context.Context, st *storage.Storage, users []bundleSchedUser, dryRun bool, stats *importStats) map[uuid.UUID]uuid.UUID {
	// Users: matched by email (the lowercased username) in the one identity
	// table (#2049 M4). An existing account wins and imported tasks are
	// re-attributed to its UUID; its Operations Center access is raised to
	// the bundle's role when it has none (a Fleet admin is never made by an
	// import: an imported admin without the admin role here gets run, as the
	// identity merge does). A new username becomes a new account — role
	// viewer, the mapped scope — with its source UUID and hash, so the
	// person can sign in with their old password.
	remap := make(map[uuid.UUID]uuid.UUID, len(users))
	ids := st.Identity()
	for _, u := range users {
		// Checked as written in the bundle before it is lowercased
		// (pgtext.CheckedEmail): a look-alike would otherwise be merged into
		// the ASCII account it lowercases to.
		username, ok := pgtext.CheckedEmail(u.Username)
		if !ok {
			stats.errorf("sched user %q (%s): %s", u.Username, u.ID, identity.RefusedEmailMessage)
			continue
		}
		if username == "" || u.ID == uuid.Nil || strings.TrimSpace(u.PasswordHash) == "" {
			stats.errorf("sched user %q (%s): username, id, and password_hash are all required", u.Username, u.ID)
			continue
		}
		role := u.Role
		if !validRole(role) {
			stats.warnf("sched user %q: unknown role %q clamped to readonly", username, role)
			role = "readonly"
		}
		scope, admin, _ := identity.ParseOpsRole(role)
		if admin {
			scope = identity.OpsRun
		}
		existing, err := ids.GetByEmail(ctx, username)
		if err == nil && existing != nil {
			remap[u.ID] = existing.ID
			if admin && existing.Role != identity.RoleAdmin {
				stats.warnf("sched user %q: Operations Center admin in the bundle but not a Fleet admin here: given ops_scope run (grant admin with `fleet admin add %s`)", username, username)
			}
			if !dryRun && existing.Role != identity.RoleAdmin && existing.OpsScope == identity.OpsNone {
				if _, err := ids.SetOpsScope(ctx, username, scope); err != nil {
					stats.errorf("sched user %q: %v", username, err)
					continue
				}
			}
			bump(stats, "sched users", false)
			continue
		}
		if !errors.Is(err, identity.ErrNotFound) && err != nil {
			stats.errorf("sched user %q: %v", username, err)
			continue
		}
		if admin {
			stats.warnf("sched user %q: Operations Center admin in the bundle, created as a viewer with ops_scope run (grant admin with `fleet admin add %s`)", username, username)
		}
		if !dryRun {
			if _, err := ids.CreateAccount(ctx, identity.NewAccount{
				ID: u.ID, Email: username, PasswordHash: u.PasswordHash,
				Role: identity.RoleViewer, OpsScope: scope,
				// The source's account history, not the import's moment.
				CreatedAt: u.CreatedAt, LastLogin: u.LastLogin,
			}); err != nil {
				stats.errorf("sched user %q: %v", username, err)
				continue
			}
		}
		bump(stats, "sched users", true)
	}
	return remap
}
