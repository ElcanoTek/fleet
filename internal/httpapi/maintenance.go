package httpapi

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The chat plane's reclamation pass, and the two ways it is driven.
//
// Every sweep below already existed; what did not exist was a driver that runs
// them independently of chat traffic. They were called from exactly one place —
// the tail of a completed turn — which made reclamation a function of how busy
// the box was, in both directions and both wrong:
//
//   - An idle box never reclaimed at all. A scheduler-only deployment (no
//     interactive users), or any box whose chat goes quiet for a week, kept
//     every expired conversation, every terminal input-queue row, every
//     aged-out turn ledger and every orphaned workspace directory forever. The
//     hourly disk sweep in cmd/fleet covered attachments and temp uploads only,
//     so the DB-side growth had no bound at all.
//   - A busy box reclaimed far too often. Ten concurrent turns each finished by
//     running three global DB sweeps plus a full recursive walk of the
//     attachment tree and a readdir of the workspace root — the same work, N
//     times an hour, contending on the same rows, inline on the turn goroutine
//     so it landed in the user's turn-completion latency.
//
// So the pass now has ONE implementation (RunMaintenance) and TWO drivers:
//
//  1. cmd/fleet's maintenance ticker calls RunMaintenance on a fixed interval.
//     That is the guarantee: reclamation happens whether or not anyone chats.
//  2. The post-turn path calls runPostTurnMaintenance, which is the same pass
//     behind a rate gate. It is now an optimization — it reclaims promptly
//     after the turn that produced the garbage — rather than the only driver.
//
// The gate is a compare-and-swap on a single timestamp, so concurrent turns
// cannot all pass it: exactly one wins the interval and the rest return
// immediately.

// maintenanceMinInterval bounds how often the OPPORTUNISTIC post-turn pass
// actually does work. It does not bound the ticker in cmd/fleet — that one is
// the guarantee and always runs.
//
// Five minutes is deliberately much shorter than the ticker: a busy box still
// reclaims promptly after the turns that produce the garbage, it just stops
// doing it once per turn. FLEET_MAINTENANCE_MIN_INTERVAL overrides it; a
// non-positive value disables the gate entirely (every turn sweeps, the
// pre-existing behaviour) for operators who want it back.
//
// Held in an atomic so a reader on a post-turn goroutine and a writer that
// swaps the width (the tests do; production sets it once at init) never race.
var maintenanceMinInterval = newAtomicDuration(envDuration("FLEET_MAINTENANCE_MIN_INTERVAL", 5*time.Minute))

// atomicDuration is a time.Duration readable and writable without a lock.
type atomicDuration struct{ ns atomic.Int64 }

func newAtomicDuration(d time.Duration) *atomicDuration {
	a := &atomicDuration{}
	a.Store(d)
	return a
}

func (a *atomicDuration) Load() time.Duration   { return time.Duration(a.ns.Load()) }
func (a *atomicDuration) Store(d time.Duration) { a.ns.Store(int64(d)) }

// DefaultMaintenanceInterval is how often cmd/fleet's ticker runs the full
// pass. Hourly matches the disk sweep it replaces and is frequent enough that
// no single interval accumulates a meaningful amount of garbage, while being
// far cheaper than the per-turn cadence it supersedes.
const DefaultMaintenanceInterval = time.Hour

// RunMaintenance runs the chat plane's full reclamation pass: the database
// retention sweeps (expired conversations, terminal input-queue rows, aged-out
// turn ledgers), the attachment-file sweep, and the orphan-workspace sweep.
//
// Every step is best-effort and independent: one failing logs and the rest
// still run, because a sweep that cannot complete must never block the sweeps
// that can. Each step's own store method treats a non-positive TTL as
// "disabled", so an operator who has turned a retention knob off gets a no-op
// rather than a surprise deletion.
//
// Safe to call concurrently with itself and with a post-turn pass — the
// underlying sweeps are all idempotent set-based deletions — though the rate
// gate means that is rare in practice. Exported so cmd/fleet can drive it.
func (s *Server) RunMaintenance(ctx context.Context) {
	s.maintenancePass(ctx, true)
}

// maintenancePass is the pass itself. hourly is true for the ticker's run
// (RunMaintenance) and false for the opportunistic post-turn one, which skips
// the steps that only need the hourly cadence: the sweep of what deleted
// accounts left.
func (s *Server) maintenancePass(ctx context.Context, hourly bool) {
	s.sweepRetention(ctx)

	// Attachment files older than the conversation window that nothing kept
	// still uses: an upload stays while a conversation that still exists
	// refers to it, and the Multiplayer private stash goes with its
	// conversation (store.AttachmentKeeper). Ordered after sweepRetention so
	// the uploads of chats that expired on THIS pass go on the same pass.
	// Walks the tree, so this is the expensive step and the main reason the
	// per-turn cadence was worth removing.
	// A partial failure still reports what WAS removed.
	removedFiles, err := store.SweepAttachments(s.cfg.EmailAttachmentDir,
		time.Duration(s.cfg.ConversationTTL)*24*time.Hour,
		store.AttachmentKeeper(ctx, s.store, s.cfg.EmailAttachmentDir))
	if err != nil {
		logging.From(ctx).Error("maintenance: attachment sweep failed", "err", err)
	}
	if removedFiles > 0 {
		logging.From(ctx).Info("maintenance: attachment sweep removed files", "removed", removedFiles)
	}

	// Per-conversation workspace dirs whose conversation row is gone (TTL,
	// cap-evict, or a user-account delete that cascaded). Anything the agent
	// downloaded into <root>/<convID>/ goes with them. Ordered after
	// sweepRetention so rows that expired on THIS pass have their directories
	// reclaimed on the same pass rather than the next one.
	// A partial failure still reports what WAS removed: the error names
	// only the dirs that could not be.
	removed, err := s.store.SweepOrphanWorkspaces(ctx, tools.WorkspaceDirForConversation(""))
	if err != nil {
		logging.From(ctx).Error("maintenance: workspace sweep failed", "err", err)
	}
	if removed > 0 {
		logging.From(ctx).Info("maintenance: workspace sweep removed orphan dirs", "removed", removed)
	}
	s.sweepOrphanPrivateWorkspaceStashes(ctx, true)
	// What deleted accounts left: rows, upload and private workspace trees,
	// in-memory approvals (account_delete.go). Hourly only: it lists every
	// account and reads the live rows of three tables, and nothing it removes
	// needs removing sooner.
	if hourly {
		s.sweepDeletedAccounts(ctx)
	}
	if s.sweepTaskWorkspaces != nil {
		if taskRemoved, terr := s.sweepTaskWorkspaces(ctx, tools.WorkspaceDirForConversation(""), time.Duration(s.cfg.ConversationTTL)*24*time.Hour); terr != nil {
			logging.From(ctx).Error("maintenance: task workspace sweep failed", "err", terr)
		} else if taskRemoved > 0 {
			logging.From(ctx).Info("maintenance: task workspace sweep removed dirs", "removed", taskRemoved)
		}
	}

	// download_url partial files a cancelled turn left behind (the sandbox
	// was retired before the download could abort its own partial). Without
	// this, one that no later download into the same directory sweeps would
	// sit on disk until its conversation is deleted.
	if n, freed, err := store.SweepStaleDownloadPartials(tools.WorkspaceDirForConversation(""), store.DownloadPartialMaxAge); err != nil {
		logging.From(ctx).Error("maintenance: download partial sweep failed", "err", err)
	} else if n > 0 {
		logging.From(ctx).Info("maintenance: download partial sweep removed files", "removed", n, "freed_bytes", freed)
	}

	// Recorded downloads that can be fetched again and were not used for
	// FLEET_DOWNLOAD_RETENTION_DAYS (off by default), and the rows of folders
	// that are gone. Hourly only: it hashes every file it is about to remove.
	if hourly {
		s.sweepWorkspaceDownloads(ctx, tools.WorkspaceDirForConversation(""))
	}

	// Reconcile the shared file library's staged tree against its manifest
	// (docs/SHARED-FILES.md): re-stage anything missing or wrong-sized, remove
	// strays. This is what makes the mutating endpoints' staging "best-effort,
	// self-healing" an honest claim rather than a hope.
	if err := s.SyncSharedFiles(ctx); err != nil {
		logging.From(ctx).Error("maintenance: shared files sync failed", "err", err)
	}
}

// downloadRetention is the policy the download sweep runs with: the
// configured window and the hosts an operator declared fetchable again.
func (s *Server) downloadRetention() store.DownloadRetention {
	if s.cfg == nil {
		return store.DownloadRetention{}
	}
	return store.DownloadRetention{
		MaxAge:           s.cfg.DownloadRetention(),
		RefetchableHosts: s.cfg.DownloadRefetchableHosts,
		Busy:             s.downloadScopeBusy,
	}
}

// downloadScopeBusy reports whether work is running in a download scope's
// folder now: a turn of the conversation, or a run of the job. The sweep
// removes nothing from such a folder. A lookup that fails counts as busy.
func (s *Server) downloadScopeBusy(ctx context.Context, scope string) bool {
	if lineage, ok := strings.CutPrefix(scope, "tasks/"); ok {
		if s.taskLineageRunning == nil {
			return false
		}
		running, err := s.taskLineageRunning(ctx, lineage)
		if err != nil {
			logging.From(ctx).Warn("maintenance: download retention could not ask whether a job is running; its folder is left alone", "err", err)
			return true
		}
		return running
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	entry, ok := s.inflight[scope]
	return ok && entry.finishedAt.IsZero()
}

// sweepWorkspaceDownloads runs the download retention pass
// (store.SweepWorkspaceDownloads) and logs one summary line when it removed a
// file or dropped a record; like the other reclaimers it is silent when there
// was nothing to do. A partial failure still reports what was removed.
func (s *Server) sweepWorkspaceDownloads(ctx context.Context, workspaceRoot string) store.DownloadSweepResult {
	res, err := s.store.SweepWorkspaceDownloads(ctx, workspaceRoot, s.downloadRetention())
	if err != nil {
		logging.From(ctx).Error("maintenance: download retention sweep failed", "err", err)
	}
	if res.RemovedFiles > 0 || res.ForgottenRecords > 0 {
		logging.From(ctx).Info("maintenance: download retention sweep done",
			"removed", res.RemovedFiles, "freed_bytes", res.FreedBytes, "forgotten_records", res.ForgottenRecords)
	}
	return res
}

// runPostTurnMaintenance runs the pass at most once per maintenanceMinInterval,
// no matter how many turns finish in that window.
//
// The claim is a compare-and-swap rather than a load-then-store: N turns
// finishing at the same instant all read the same stale timestamp, so a
// non-atomic check would let every one of them through and reintroduce exactly
// the stampede the gate exists to prevent. Only the CAS winner sweeps.
func (s *Server) runPostTurnMaintenance(ctx context.Context) {
	if !s.claimMaintenanceSlot(time.Now()) {
		return
	}
	s.maintenancePass(ctx, false)
}

// claimMaintenanceSlot reports whether the caller may run the pass now, and
// claims the interval if so. A non-positive maintenanceMinInterval disables the
// gate (always true), restoring the pre-gate every-turn behaviour.
func (s *Server) claimMaintenanceSlot(now time.Time) bool {
	minInterval := maintenanceMinInterval.Load()
	if minInterval <= 0 {
		return true
	}
	nowUnix := now.UnixNano()
	for {
		last := s.lastMaintenance.Load()
		// A zero timestamp means "never swept" — the first turn after boot
		// always sweeps, so a short-lived process still reclaims once.
		if last != 0 && now.Sub(time.Unix(0, last)) < minInterval {
			return false
		}
		if s.lastMaintenance.CompareAndSwap(last, nowUnix) {
			return true
		}
		// Lost the race to another turn; loop to re-read. The re-read sees the
		// winner's timestamp and returns false.
	}
}

// NoteMaintenanceRun records that an EXTERNAL driver (cmd/fleet's ticker) just
// completed a pass, so the post-turn gate counts it too. Without this the
// ticker and the post-turn path would each keep their own idea of "recently
// swept" and the box would do roughly twice the work it needs to.
func (s *Server) NoteMaintenanceRun(at time.Time) {
	s.lastMaintenance.Store(at.UnixNano())
}

// sweepRetention runs the database retention sweeps — expired
// conversations, terminal input-queue rows, webhook delivery records past
// their 24 h idempotency window, and finished turns' durable SSE
// ledgers (turns + turn_events + turn_journal, which otherwise outlive their
// usefulness as reattach/recovery state and grow without bound in long-lived
// conversations). It is RunMaintenance's database half; a mock-mode turn
// also calls it directly after its scripted stream. Best-effort: each sweep
// logs and moves on, and the store treats a non-positive TTL as "disabled".
func (s *Server) sweepRetention(ctx context.Context) {
	if expired, evicted, err := s.store.SweepExpired(ctx,
		time.Duration(s.cfg.ConversationTTL)*24*time.Hour, s.cfg.UnpinnedCap); err != nil {
		logging.From(ctx).Error("post-turn sweep error", "err", err)
	} else if expired > 0 || evicted > 0 {
		logging.From(ctx).Info("post-turn sweep: done", "expired", expired, "evicted", evicted)
		s.sweepOrphanPrivateWorkspaceStashes(ctx, false)
	}
	// Chat-wide decisions in a chat the sweep just moved to the recycle bin
	// or deleted, or of an account another process (the CLI) demoted,
	// disabled or deleted, go: every chat holding one is checked against the
	// stored state (revokeChatWideDecisions).
	s.reconcileEveryChatWideDecision(ctx)
	if purged, err := s.store.PurgeTerminalInputs(ctx,
		time.Duration(s.cfg.InputQueueRetentionDays)*24*time.Hour); err != nil {
		logging.From(ctx).Error("post-turn input-queue purge error", "err", err)
	} else if purged > 0 {
		logging.From(ctx).Info("input-queue purge: terminal rows removed", "purged", purged)
	}
	if swept, err := s.store.SweepWebhookDeliveries(ctx, store.WebhookDeliveryTTL); err != nil {
		logging.From(ctx).Error("post-turn webhook-delivery sweep error", "err", err)
	} else if swept > 0 {
		logging.From(ctx).Info("webhook-delivery sweep: expired records removed", "swept", swept)
	}
	if swept, err := s.store.SweepTurnEvents(ctx,
		time.Duration(s.cfg.TurnEventRetentionDays)*24*time.Hour); err != nil {
		logging.From(ctx).Error("post-turn turn-ledger sweep error", "err", err)
	} else if swept > 0 {
		logging.From(ctx).Info("turn-ledger sweep: aged-out turns removed", "swept", swept)
	}
}
