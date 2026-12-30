package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/webhooks"
	"github.com/google/uuid"
)

// CreateTrigger persists a webhook/email trigger.
func (s *Storage) CreateTrigger(ctx context.Context, t *models.TaskTrigger) error {
	return s.db.CreateTrigger(ctx, t)
}

// GetTriggerBySlug resolves the trigger an ingress route fires: the trigger
// with this slug, only when it is of kind, the one kind the route accepts. A
// trigger of another kind is answered as no trigger (sql.ErrNoRows), so the
// route takes its unknown-slug path. There is deliberately no lookup by slug
// alone: a route has to state which kind it fires (see db.GetTriggerBySlug).
func (s *Storage) GetTriggerBySlug(ctx context.Context, kind models.TriggerKind, slug string) (*models.TaskTrigger, error) {
	return s.db.GetTriggerBySlug(ctx, kind, slug)
}

// GetTrigger looks up a trigger by ID.
func (s *Storage) GetTrigger(ctx context.Context, id uuid.UUID) (*models.TaskTrigger, error) {
	return s.db.GetTrigger(ctx, id)
}

// ListTriggers returns triggers, optionally scoped to one task.
func (s *Storage) ListTriggers(ctx context.Context, taskID *uuid.UUID) ([]*models.TaskTrigger, error) {
	return s.db.ListTriggers(ctx, taskID)
}

// DeleteTrigger removes a trigger by ID.
func (s *Storage) DeleteTrigger(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.db.DeleteTrigger(ctx, id)
}

// RotateTriggerSecret replaces a trigger's HMAC secret.
func (s *Storage) RotateTriggerSecret(ctx context.Context, id uuid.UUID, secret string) (bool, error) {
	return s.db.RotateTriggerSecret(ctx, id, secret)
}

// GetTriggerEventByRunID returns the inbound event a run answers (for reply-back).
func (s *Storage) GetTriggerEventByRunID(ctx context.Context, runID uuid.UUID) (*models.TriggerEvent, error) {
	return s.db.GetTriggerEventByRunID(ctx, runID)
}

// GetTriggerEventByKey returns the recorded event with this idempotency key on
// this trigger, or sql.ErrNoRows. See db.GetTriggerEventByKey.
func (s *Storage) GetTriggerEventByKey(ctx context.Context, triggerID uuid.UUID, idempotencyKey string) (*models.TriggerEvent, error) {
	return s.db.GetTriggerEventByKey(ctx, triggerID, idempotencyKey)
}

// connectorInheritance selects which of the template's write-capable connector
// facets a spawned event run inherits. A connector needs BOTH its MCP selection
// and its credential allowlist to actually write, so #511's opt-in gates both
// together; #177's webhook path predates the gate and inherits its historical
// subset (mcp only) unchanged.
//
// It is a closed three-way enum rather than a pair of booleans because "did not
// inherit" is NOT the same statement as "may reach nothing", and conflating the
// two is exactly how #979 happened: leaving the credential allowlist unset on
// the opted-OUT spawn produced a nil allowlist, and nil means "inherit global"
// — every seat — at every consumer (agentcore.CredentialAllowlist.Permits).
// The secure default therefore has to SET something, not omit it.
type connectorInheritance int

const (
	// connectorsDenied is the secure default for event ingress (#511): the
	// spawned run carries none of the template's connectors and may call no MCP
	// server at all. Encoded EXPLICITLY as a non-nil empty credential allowlist
	// (deny all) — see the type comment for why absent is not an option.
	connectorsDenied connectorInheritance = iota
	// connectorsMCPOnly is #177's historical webhook subset, unchanged: the run
	// inherits the template's MCP selection and its credential allowlist is left
	// to the deployment default (nil ⇒ inherit global). Webhook ingress is
	// HMAC-authenticated against a per-trigger secret, so its trust model is the
	// operator who holds that secret, not an arbitrary inbound sender.
	connectorsMCPOnly
	// connectorsInherited is the allow_event_triggers=true opt-in (#511): the run
	// carries BOTH facets exactly as the template declares them, including a nil
	// credential allowlist when the template itself never scoped one.
	connectorsInherited
)

// triggerRunNotCarried enumerates the TaskCreate fields a trigger-spawned run
// must NOT inherit verbatim from its template, each with the reason. It is the
// taskColumnRegistry discipline applied to this seam (#1357): triggerRunCreate
// starts from models.TaskToCreate — the one canonical Task→TaskCreate clone,
// whose own completeness test forces every new definition field into it — and
// then clears exactly this set, so a field added to TaskCreate flows to
// trigger-spawned runs BY DEFAULT instead of silently resetting to its zero
// value (the way Persona, Title, Tags, SandboxLimits, … were dropped before
// #1357). TestTriggerRunProjectionAccountsForEveryField fails on any field
// that is neither carried nor registered here.
var triggerRunNotCarried = map[string]string{
	"Prompt":              "replaced by the rendered trigger prompt (an empty render falls back to the template's own prompt)",
	"Name":                "unique import/export identity key (#238) — a spawned run must not collide with its template row",
	"ScheduledFor":        "the spawned run executes now (NewTask parks it scheduled-for-now itself when a run_if gate needs pre-dispatch evaluation)",
	"Recurrence":          "a spawned run is a one-shot, never another recurring schedule",
	"RecurrenceUntil":     "recurrence end condition — meaningless without Recurrence",
	"RecurrenceRemaining": "recurrence end condition — meaningless without Recurrence",
	"TriggerType":         "the spawned run is a normal claimable task, not another inert trigger template",
	"MCPSelection":        "event-trigger security boundary — set ONLY by the connectorInheritance switch, never the generic copy",
	"CredentialAllowlist": "event-trigger security boundary — set ONLY by the connectorInheritance switch, never the generic copy",
}

// triggerRunCreate is the template→run projection for trigger-spawned runs:
// the full TaskToCreate clone recipe, minus the triggerRunNotCarried set (see
// its doc), with the rendered prompt substituted and the connector facets
// decided exclusively by `inherit`.
func triggerRunCreate(template *models.Task, prompt string, inherit connectorInheritance) models.TaskCreate {
	tc := models.TaskToCreate(template)

	// An empty rendered prompt (no prompt_template configured) falls back to the
	// template task's own prompt, so a trigger can be a pure fire-the-task signal.
	// Judged as it would be stored, without U+0000: a render of nothing but
	// 0x00 bytes falls back too.
	if rendered := pgtext.Content(prompt); strings.TrimSpace(rendered) != "" {
		tc.Prompt = rendered
	}

	// A spawned run is a fresh one-shot that runs now, never another inert
	// trigger template or recurring schedule — and Name is a unique identity
	// key that would collide with the template row it was cloned from.
	tc.Name = ""
	tc.ScheduledFor = nil
	tc.Recurrence = ""
	tc.RecurrenceUntil = nil
	tc.RecurrenceRemaining = nil
	tc.TriggerType = ""

	// Connector inheritance is the event-trigger security boundary: an untrusted
	// inbound event never carries the template's write-capable connectors unless
	// the template explicitly opted in (allow_event_triggers). Off ⇒ native tools
	// only (no MCP selection, no credentials). Both facets are cleared
	// unconditionally first — the generic clone above must never leak them —
	// and only the switch below may set them.
	tc.MCPSelection = nil
	tc.CredentialAllowlist = nil
	switch inherit {
	case connectorsInherited:
		tc.MCPSelection = template.MCPSelection
		tc.CredentialAllowlist = template.CredentialAllowlist
	case connectorsMCPOnly:
		tc.MCPSelection = template.MCPSelection
	default: // connectorsDenied
		// Deny-all, stated explicitly. The credential allowlist is the load-bearing
		// half: it is a NULLABLE column that round-trips nil-vs-empty (#184), so an
		// empty list persists as "deny all" and the scheduled runner refuses to wire
		// ANY connector for the run — local bundle servers and the owner's hosted
		// remote connections alike. The MCP selection is deliberately left nil: the
		// mcp_selection column is coerced to `[]` on write (db.mcpSelectionOrEmpty),
		// so an "explicitly empty" selection is indistinguishable from an absent one
		// and cannot carry the deny by itself. See docs/EVENT-TRIGGERS.md.
		tc.CredentialAllowlist = models.CredentialAllowlist{}
	}
	return tc
}

// buildTriggerRun clones the trigger's template task into a fresh one-shot run
// with the rendered prompt substituted — the projection itself is
// triggerRunCreate (see triggerRunNotCarried for what is deliberately NOT
// carried, and why). The spawned run is immediately claimable for an ungated
// template; parked scheduled-for-now when the template carries a run_if gate,
// so the scheduler evaluates the gate before dispatch. The `inherit` flags
// decide whether the run carries the template's write-capable connectors —
// the one place the event-trigger security default is enforced.
//
// It returns the run unsaved: each Spawn*Run writes it.
//
// kind is the trigger kind whose connector rule `inherit` implements. A
// trigger of any other kind is refused before anything is written, so a
// caller that resolved the trigger some other way (by ID, or by a lookup that
// forgot the kind) still cannot run an email trigger under the webhook rule,
// or the reverse.
func (s *Storage) buildTriggerRun(ctx context.Context, trigger *models.TaskTrigger, kind models.TriggerKind, prompt string, inherit connectorInheritance) (*models.Task, error) {
	if trigger == nil {
		return nil, fmt.Errorf("spawn %s trigger run: no trigger", kind)
	}
	if got := trigger.KindOrWebhook(); got != kind {
		return nil, fmt.Errorf("spawn %s trigger run: trigger %s is of kind %q", kind, trigger.ID, got)
	}
	template, err := s.db.GetTask(ctx, trigger.TaskID)
	if err != nil {
		return nil, fmt.Errorf("load template task: %w", err)
	}

	run := models.NewTask(triggerRunCreate(template, prompt, inherit))
	run.CreatedBy = template.CreatedBy
	// Carry the originating API key forward so spawned-run cost keeps counting
	// against the template owner's usage bucket (and any scope=key budget).
	run.CreatedByKeyID = template.CreatedByKeyID
	return run, nil
}

// WebhookReplayed reports whether this webhook delivery already started its run
// within webhooks.ReplayWindow, so that a repeat is answered as one before
// anything that could refuse it is asked. SpawnWebhookRun stays the authority
// for deliveries that race past this read. An empty replayKey is never a
// replay.
func (s *Storage) WebhookReplayed(ctx context.Context, triggerID uuid.UUID, replayKey string) (bool, error) {
	if replayKey == "" {
		return false, nil
	}
	return s.db.WebhookDeliveryRecorded(ctx, triggerID, replayKey, webhooks.ReplayWindow)
}

// SpawnWebhookRun creates one fresh run cloned from a webhook trigger's
// template task, with the rendered prompt substituted (#177). Behavior is
// unchanged: the spawned run inherits the template's MCP selection (its
// historical connector subset). A trigger of another kind is refused.
//
// replayKey, when not empty, is the delivery's replay key (built from the
// bytes its signature covers, webhooks.HMACReplayKey): it is recorded in
// trigger_events in the same transaction that creates the run, so a replay of
// a delivery accepted within webhooks.ReplayWindow returns duplicate=true and
// creates nothing, and a delivery whose run is not created leaves no record
// (the sender's retry runs). An empty replayKey (a caller authorized by a
// slug-scoped webhook key, which holds a credential rather than a captured
// signature) records nothing, as before.
func (s *Storage) SpawnWebhookRun(ctx context.Context, trigger *models.TaskTrigger, prompt, replayKey string) (runID uuid.UUID, duplicate bool, err error) {
	run, err := s.buildTriggerRun(ctx, trigger, models.TriggerKindWebhook, prompt, connectorsMCPOnly)
	if err != nil {
		return uuid.Nil, false, err
	}
	// Route every spawned run through the same schema/contract gate as public
	// enqueue paths. Event triggers must not create a task the API would reject.
	if replayKey == "" {
		if _, err := s.AddTaskWithContext(ctx, run); err != nil {
			return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
		}
		return run.ID, false, nil
	}
	if err := validateStoredOutputContract(run); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	// The delivery goes first: its unique key is where concurrent replays of
	// one request meet, so a replay is turned away before a task row is written.
	ev := &models.TriggerEvent{TriggerID: trigger.ID, IdempotencyKey: replayKey, RunID: &run.ID}
	recorded, err := s.db.RecordWebhookDeliveryTx(ctx, tx, ev, webhooks.ReplayWindow)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("record webhook delivery: %w", err)
	}
	if !recorded {
		return uuid.Nil, true, nil
	}
	if err := s.addTaskInTx(ctx, tx, run); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	return run.ID, false, nil
}

// SpawnEmailRun creates one fresh run from an email trigger's template (#511)
// and records the delivery ev that started it, in one transaction: ev's
// trigger_events row (the Message-ID dedup ledger, written already linked to
// the run) and the run's task row commit together or not at all. A delivery
// whose run is not created — a failed insert, a dropped connection, a crash —
// therefore leaves no record, and the sender's retry of it starts the run. A
// delivery that is already recorded returns duplicate=true and creates nothing.
// Two deliveries of the same key at once create one run: the second waits for
// the first's transaction, and is a duplicate if it committed or starts the run
// itself if it did not. ev is recorded against trigger (its TriggerID and RunID
// are set here) and, on success, carries the stored ID and CreatedAt.
//
// inheritConnectors reflects the template's allow_event_triggers opt-in: false
// (the secure default) spawns a native-tools-only run whose credential allowlist
// is an explicit deny-all, so an untrusted inbound email can never auto-escalate
// through a connector; true inherits both the MCP selection and its credential
// allowlist (a connector needs both to write). A trigger of another kind is
// refused.
func (s *Storage) SpawnEmailRun(ctx context.Context, trigger *models.TaskTrigger, ev *models.TriggerEvent, prompt string, inheritConnectors bool) (runID uuid.UUID, duplicate bool, err error) {
	if ev == nil {
		return uuid.Nil, false, errors.New("spawn email trigger run: no event to record")
	}
	inherit := connectorsDenied
	if inheritConnectors {
		inherit = connectorsInherited
	}
	run, err := s.buildTriggerRun(ctx, trigger, models.TriggerKindEmail, prompt, inherit)
	if err != nil {
		return uuid.Nil, false, err
	}
	// Checked before the transaction too, as AddTaskWithContext does, so a bad
	// contract is refused without a database round trip; addTaskInTx checks it
	// again.
	if err := validateStoredOutputContract(run); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	// The event goes first: its unique key is where concurrent deliveries of
	// one email meet, so a duplicate is turned away before a task row is written.
	rec := *ev
	rec.TriggerID, rec.RunID = trigger.ID, &run.ID
	recorded, err := s.db.RecordTriggerEventTx(ctx, tx, &rec)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("record trigger event: %w", err)
	}
	if !recorded {
		return uuid.Nil, true, nil
	}
	// Route the run through the same schema/contract gate and insert as
	// AddTaskWithContext (addTaskInTx), inside the transaction that recorded
	// the event. Event triggers must not create a task the API would reject.
	if err := s.addTaskInTx(ctx, tx, run); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return uuid.Nil, false, fmt.Errorf("create trigger run: %w", err)
	}
	*ev = rec
	return run.ID, false, nil
}
