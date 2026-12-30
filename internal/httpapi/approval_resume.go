package httpapi

// Resume after approval (docs/RESUME-AFTER-APPROVAL.md, ADR-0083).
//
// An approval card resolves outside any turn, so its outcome lands in history
// and the model reads it only when the user types again. For a tool the bundle
// lists in agent_policy.critical_tool_resume, the chat server starts ONE new
// turn once the conversation's cards are settled, so the agent can verify what
// was approved and carry on.
//
// The pieces, and why each is where it is:
//
//   - Staging arms the card (approvalStager.Stage → ArmApprovalResume). The
//     intent is durable from the moment the card exists, so no settlement path
//     can forget it and a restart cannot lose it silently.
//   - Every settlement (approve with its outcome recorded, decline, expired
//     click, expiry sweep, a suggestion card) calls noteApprovalSettled, which
//     (re)arms a short per-conversation debounce. Several cards settled close
//     together (one per SSP group, say) therefore produce one turn, not one
//     each.
//   - When the debounce fires, store.ClaimApprovalResume decides in one
//     transaction: wait (another card is still pending or executing — its own
//     settlement re-kicks), skip with a note in the conversation (the hourly
//     cap, a full queue), or claim the settled armed cards and enqueue one
//     input-queue row of mode 'resume'. The claim and the enqueue commit
//     together, so a card resumes at most once.
//   - The row then drains through the ordinary queue (maybeDrainQueue →
//     launchQueuedTurn → startTurn → runTurnAsync → agentcore.Run): same
//     governance, persona, model, connector selection, seat, per-user
//     concurrency cap and ceilings as a turn the user typed, and when a turn
//     is already running it waits behind it rather than running beside it.
//     Its input is marked as fleet's (agent.InputKindApprovalResume), so it
//     is persisted and rendered as a notice, not as the user's words.
//
// A resume never approves anything: the new turn's critical calls stage new
// cards like any turn's.

import (
	"context"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// approvalResumeDebounce is how long the server waits after the last
// settlement in a conversation before it decides on a resume. A var so tests
// can shorten it.
var approvalResumeDebounce = 2 * time.Second

// approvalResumeRetryDelay / approvalResumeRetries bound the retry of a claim
// that failed on a store error. The cards stay armed throughout, so a retry
// that runs out leaves them for the next settlement in the conversation, or for
// the boot sweep, which drops them with a note.
var approvalResumeRetryDelay = 5 * time.Second

const approvalResumeRetries = 3

// approvalResumeScheduler holds the per-conversation debounce. The zero value
// is ready (tests build Server as a struct literal). gen is process-wide, so a
// timer superseded by a later kick can never match a future generation even
// after the conversation's entry is deleted.
type approvalResumeScheduler struct {
	mu     sync.Mutex
	gen    uint64
	latest map[string]uint64
}

// kick records a new settlement and returns its generation.
func (r *approvalResumeScheduler) kick(convID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest == nil {
		r.latest = make(map[string]uint64)
	}
	r.gen++
	r.latest[convID] = r.gen
	return r.gen
}

// take reports whether gen is still the conversation's latest kick, and if so
// clears it: exactly one timer of a burst decides.
func (r *approvalResumeScheduler) take(convID string, gen uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest[convID] != gen {
		return false
	}
	delete(r.latest, convID)
	return true
}

// noteApprovalSettled is called after ANY approval in convID reaches a
// terminal, recorded outcome. A settled card that did not opt in still kicks:
// it may be the card a deferred resume was waiting for. With no tool opted in
// it does nothing at all, so a bundle without critical_tool_resume behaves
// exactly as before — except for a card that was armed under an earlier
// policy (the bundle dropped its tool across a restart), which still settles
// into a decision rather than staying armed for good.
func (s *Server) noteApprovalSettled(convID string, approval *store.Approval) {
	s.kickMessengers()
	if convID == "" || s.store == nil {
		return
	}
	armed := approval != nil && approval.ResumeState == store.ApprovalResumeArmed
	if !armed && !agentcore.ResumeAfterApprovalEnabled() {
		if _, ok := s.store.(*store.Store); ok && s.agent != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			has, err := s.store.HasArmedApprovals(ctx, convID)
			cancel()
			if err == nil && has {
				armed = true
			}
		}
	}
	if !armed && !agentcore.ResumeAfterApprovalEnabled() {
		return
	}
	s.scheduleApprovalResume(convID, approvalResumeDebounce, 0)
}

func (s *Server) scheduleApprovalResume(convID string, after time.Duration, attempt int) {
	gen := s.approvalResumes.kick(convID)
	s.background.After("httpapi.approval_resume", after, func() {
		if !s.approvalResumes.take(convID, gen) {
			return // a later settlement re-armed the debounce; its timer decides
		}
		s.decideApprovalResume(convID, attempt)
	})
}

// decideApprovalResume runs the claim and acts on what it decided.
func (s *Server) decideApprovalResume(convID string, attempt int) {
	if s.shuttingDown.Load() {
		// No new turns while shutting down. The cards stay armed; the next boot
		// drops them with a note (DropApprovalResumesAtBoot), never runs them.
		return
	}
	if UpdateDrainActive() {
		// External update/lifecycle drain may be cancelled or time out without
		// restarting the process; re-arm without consuming retry attempts.
		s.scheduleApprovalResume(convID, approvalResumeRetryDelay, attempt)
		return
	}
	ctx, cancel := context.WithTimeout(detachedCtx("", convID, ""), 10*time.Second)
	defer cancel()
	maxPerHour := agentcore.ResumeMaxPerHour()
	res, err := s.store.ClaimApprovalResume(ctx, store.ApprovalResumeRequest{
		ConversationID: convID,
		MaxPerHour:     maxPerHour,
		MaxPending:     maxPendingInputs,
		IgnoreOutstanding: func(id string) bool {
			// A card whose executing sentinel stands only because this
			// process failed to write its outcome is not still running.
			_, failed := s.approvalPersistenceFailures.Load(id)
			return failed
		},
	})
	if s.approvalResumeObserver != nil {
		defer s.approvalResumeObserver(convID, res, err)
	}
	if err != nil {
		logging.From(ctx).Error("approval resume: claim failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		if attempt < approvalResumeRetries {
			s.scheduleApprovalResume(convID, approvalResumeRetryDelay, attempt+1)
		}
		return
	}
	switch {
	case len(res.Outstanding) > 0:
		// Another card is still pending or executing; its settlement kicks
		// again. Nothing was claimed.
		return
	case len(res.Claimed) == 0:
		return
	case res.Input == nil:
		metrics.RecordApprovalResume(res.Skipped)
		if res.Skipped == store.ApprovalResumeSkipRateLimited || res.Skipped == store.ApprovalResumeSkipQueueFull {
			// The task now waits for the person: tell them, in case they
			// walked away expecting it to carry on (approval_progress.go).
			s.notifyResumeSkipped(res.Owner, convID)
		}
		logging.From(ctx).Info("audit: approval resume skipped", "conv_id", safe.LogSafe(convID), "reason", safe.LogSafe(res.Skipped), "recent_resumes", res.RecentResumes, "max_per_hour", maxPerHour, "claimed", approvalResumeIDs(res.Claimed))
		if res.Skipped != store.ApprovalResumeSkipConversationGone {
			if armed, err := s.store.HasArmedApprovals(ctx, convID); err == nil && armed {
				s.scheduleApprovalResume(convID, approvalResumeDebounce, 0)
			}
		}
		return
	}
	metrics.RecordApprovalResume("queued")
	logging.From(ctx).Info("audit: approval resume queued", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(res.Input.ID), "claimed", approvalResumeIDs(res.Claimed))
	s.emitQueueUpdate(ctx, res.Input.UserEmail, convID)
	// Idle → the drain launches it now; a running turn → it waits in the
	// queue and that turn's completion tail drains it.
	s.maybeDrainQueue(convID)
	// If another multiplayer participant also had settled armed cards in this
	// conversation, ClaimApprovalResume claimed only the earliest participant's
	// batch; re-arm the debounce so the remaining participant gets their own
	// resume turn.
	if armed, err := s.store.HasArmedApprovals(ctx, convID); err == nil && armed {
		s.scheduleApprovalResume(convID, approvalResumeDebounce, 0)
	}
}

func approvalResumeIDs(items []store.ApprovalResumeItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ToolName+"/"+it.ID+"="+it.Outcome)
	}
	return out
}

// armApprovalResume arms a freshly staged card of an opted-in tool (or any
// non-handler-only card staged during an unattended in-chat patrol turn so
// approving the card automatically resumes the patrol conversation). Best
// effort: a failed write leaves the card unarmed, which is exactly the
// behaviour without the feature (no turn starts on its own).
func (a *approvalStager) armApprovalResume(approval *store.Approval) {
	if approval == nil || handlerOnlyApproval(approval.ToolName) {
		return
	}
	if !agentcore.ResumeAfterApproval(approval.ToolName) && !a.isPatrolOrPatrolResume() {
		return
	}
	grantsApply := a.mayUseEmailGrants != nil && a.mayUseEmailGrants()
	ok, err := a.store.ArmApprovalResume(a.ctx, a.userEmail, approval.ID, a.inputKind == agent.InputKindApprovalResume, grantsApply)
	if err != nil || !ok {
		logging.From(a.ctx).Error("approval resume: arm failed", "approval_id", safe.LogSafe(approval.ID), "ok", ok, "err", err)
		return
	}
	if grantsApply && !a.mayUseEmailGrants() {
		// Lost while this card was written, perhaps after steerMailbox.offer
		// had been over the others.
		if err := a.store.EndGrantsOfWaitingCards(a.ctx, a.userEmail, a.conversationID); err != nil {
			logging.From(a.ctx).Error("approval resume: could not end the email grants of a card", "approval_id", safe.LogSafe(approval.ID), "err", err)
		}
	}
	approval.ResumeState = store.ApprovalResumeArmed
}

// resumeReplyFlag is approvalResumeReplyFlag plus the case where this card did
// not opt in but its settlement may release a resume that was waiting on it:
// another card of the conversation is still armed.
func (s *Server) resumeReplyFlag(ctx context.Context, out map[string]any, approval *store.Approval) map[string]any {
	out = approvalResumeReplyFlag(out, approval)
	if out["resume"] == true || approval == nil || s.store == nil {
		return out
	}
	_, realStore := s.store.(*store.Store)
	if !agentcore.ResumeAfterApprovalEnabled() && (!realStore || s.agent == nil) {
		return out
	}
	if armed, err := s.store.HasArmedApprovals(ctx, approval.ConversationID); err == nil && armed {
		out["resume"] = true
	}
	return out
}

// approvalResumeReplyFlag adds "resume": true to an approval POST answer when
// the card is armed, or already claimed into a resume, so the client knows to
// look for the turn fleet is about to start, has started, or (while the call
// is still executing) will start once it lands. Idempotent replays (a lost
// answer, a second tab, Check result) carry it too: by then the card is often
// already claimed.
func approvalResumeReplyFlag(out map[string]any, approval *store.Approval) map[string]any {
	if approval != nil && (approval.ResumeState == store.ApprovalResumeArmed || approval.ResumeState == store.ApprovalResumeClaimed) {
		out["resume"] = true
	}
	return out
}

// resumeRowFromEarlierProcess reports a 'resume' queue row created before
// this process started.
func (s *Server) resumeRowFromEarlierProcess(row *store.InputQueueRow) bool {
	return row != nil && row.Mode == store.InputModeResume &&
		!s.processStart.IsZero() && row.CreatedAt <= s.processStart.Unix()
}

// noteDroppedResume records, in the conversation, a resume that the launch
// guard refused because it predates this process.
func (s *Server) noteDroppedResume(convID, rowID string) {
	ctx, cancel := context.WithTimeout(detachedCtx("", convID, ""), 5*time.Second)
	defer cancel()
	if err := s.store.AppendApprovalResumeDroppedNotice(ctx, convID); err != nil {
		logging.From(ctx).Error("approval resume: could not note the dropped resume", "conv_id", safe.LogSafe(convID), "row_id", safe.LogSafe(rowID), "err", err)
	}
	logging.From(ctx).Info("audit: approval resume predates this process; cancelled, not run", "row_id", safe.LogSafe(rowID), "conv_id", safe.LogSafe(convID))
}
