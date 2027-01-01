package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Chat administration (ADR-0115): the admin-only /admin/chats routes behind
// Settings -> Chats, and the executor that carries out the admin requests
// (send a message, stop, transfer) that `fleet chats` on the host records in
// chat.admin_requests. Both reach the chat through the same code the owner's
// own routes use: a message is a queue row drained by startTurn, a stop is the
// owner's Stop, a transfer is the owner's transfer.

// adminChatStore is the store surface chat administration needs. The real
// store implements it; fakes that do not are told the feature is unavailable.
type adminChatStore interface {
	AdminListChats(ctx context.Context, f store.AdminChatFilter) ([]store.AdminChat, error)
	AdminGetChat(ctx context.Context, idOrPrefix string) (store.AdminChat, error)
	AdminGetChatAny(ctx context.Context, idOrPrefix string) (store.AdminChat, error)
	AdminMoveChatToBin(ctx context.Context, convID, notice string) (int, error)
	AdminRestoreChat(ctx context.Context, convID string) error
	AdminPurgeChat(ctx context.Context, convID string) error
	AdminChatTranscript(ctx context.Context, convID string, o store.AdminTranscriptOptions) ([]store.AdminTranscriptEntry, error)
	AdminAppendNotice(ctx context.Context, a store.AdminActor, convID, text string) error
	AdminUpdateChat(ctx context.Context, a store.AdminActor, convID string, c store.AdminChatChange, reason string) (store.AdminChat, error)
	AdminSetChatScheduleCron(ctx context.Context, a store.AdminActor, in store.AdminChatScheduleCronEdit) (store.AdminChatScheduleCronResult, error)
	ListAdminActions(ctx context.Context, convID string, limit int) ([]store.AdminAction, error)
	CreateAdminRequest(ctx context.Context, in store.AdminRequestInput) (store.AdminRequest, error)
	GetAdminRequest(ctx context.Context, id string) (store.AdminRequest, error)
	ListPendingAdminRequests(ctx context.Context, limit int) ([]store.AdminRequest, error)
	FinishAdminRequest(ctx context.Context, id, state, result string) (bool, error)
	ClaimAdminRequest(ctx context.Context, id string) (bool, error)
	RenewAdminRequestLease(ctx context.Context, id string) (bool, error)
	FailStaleAdminRequests(ctx context.Context, now time.Time, leaseTTL time.Duration, held []string) (int, error)
	AppendAdminRequestNotice(ctx context.Context, convID, text string) error
	QueueAdminMessage(ctx context.Context, requestID string) (store.InputQueueRow, bool, error)
	AdminListChatSchedules(ctx context.Context, f store.AdminChatScheduleFilter) ([]store.AdminChatSchedule, error)
	AdminGetChatSchedule(ctx context.Context, idOrPrefix string) (store.AdminChatSchedule, error)
	AdminSetChatSchedulePrompt(ctx context.Context, in store.AdminChatSchedulePromptEdit) (before, after store.AdminChatSchedule, err error)
	AdminSetChatScheduleStatus(ctx context.Context, a store.AdminActor, idOrPrefix, status, reason string) (store.AdminChatSchedule, error)
	AdminChatOverview(ctx context.Context, f store.AdminChatFilter) (store.AdminChatOverview, error)
	AdminListPendingCards(ctx context.Context, convID string) ([]store.AdminPendingCard, error)
	GetAdminNote(ctx context.Context, convID string) (*store.AdminNote, error)
	AdminSetNoteIfUnchanged(ctx context.Context, a store.AdminActor, convID, text string, expect *int64) (store.AdminNote, error)
	AdminClearNoteIfUnchanged(ctx context.Context, a store.AdminActor, convID string, expect *int64) (bool, error)
	AckAdminNote(ctx context.Context, convID, userEmail string, version int64) (*store.AdminNote, error)
}

func (s *Server) adminChats() (adminChatStore, bool) {
	st, ok := s.store.(adminChatStore)
	return st, ok
}

// unattendedTurn reports a turn nobody is at the owner's keyboard for that
// fleet must not treat as the owner's own: a patrol run, or a turn carrying
// out an administrator's message (adminTurn). Such a turn arms no show_ui
// auto-submit countdown, offers no optional connectors, and reads the
// Autonomous note without them.
func unattendedTurn(ctx context.Context, inputKind string) bool {
	return inputKind == agent.InputKindChatPatrol || adminTurn(ctx, inputKind)
}

// adminTurn reports a turn that carries out an administrator's message
// (ADR-0115): the message's own turn, or a resume turn that carries on work
// one began (its queue row names the administrator, store.resumeAdminEmail).
// Auto and Autonomous are the owner's consent to their own instructions, not
// an administrator's, so such a turn runs in Manual approvals and ignores the
// owner's session approvals, however many resumes deep it is.
func adminTurn(ctx context.Context, inputKind string) bool {
	return inputKind == agent.InputKindAdminMessage || adminSenderFrom(ctx) != ""
}

// adminSenderKey carries the administrator whose message a turn carries out
// from the queue drain to the turn's execution context.
type adminSenderKey struct{}

// withAdminSender returns ctx unchanged for every turn but one carrying out
// an administrator's message.
func withAdminSender(ctx context.Context, email string) context.Context {
	if email == "" {
		return ctx
	}
	return context.WithValue(ctx, adminSenderKey{}, email)
}

// adminSenderFrom is the administrator whose message the turn carries out,
// "" for every other turn and for no context at all (a stager built outside
// a turn).
func adminSenderFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(adminSenderKey{}).(string)
	return v
}

// adminEmailForTurn is the administrator to record on an admin-message
// turn's input; "" for every other turn.
func adminEmailForTurn(ctx context.Context, inputKind string) string {
	if inputKind != agent.InputKindAdminMessage {
		return ""
	}
	return adminSenderFrom(ctx)
}

// ---------------------------------------------------------------------------
// Executing admin requests

// adminRequestBatch bounds how many pending requests one pass carries out.
const adminRequestBatch = 20

// The server carrying out a claimed stop, transfer, archive, delete, restore
// or purge holds a lease on it, in two halves. In the database it renews the
// lease every adminRequestLeaseRenew while it works (holdAdminRequestLease),
// and a sweep settles a running request as interrupted only once its lease
// has gone unrenewed for adminRequestLeaseTTL, which means the server
// carrying it out stopped. In the process it keeps the request in
// adminRequestsHeld (executeAdminRequest), and its own sweep never settles
// one of those, however
// lapsed the lease: one server owns the database at a time (ADR-0122), so
// that sweep is the one that would otherwise settle a live request whose
// renewals a database outage held up, or whose lease a wall-clock jump
// made look old. How long a request has run counts for nothing: a transfer
// that moves a participant's attachments across volumes can take many
// minutes, and settling a live one would free the chat's next request to
// run alongside it, and could leave the transfer, finishing last, undoing
// it. The TTL spans several renewals, so a slow write does not lose a live
// lease, and is short enough that a request a stopped server left is
// settled, and its chat's next request carried out, within minutes. The
// renewal interval is a var so tests can shorten it.
var adminRequestLeaseRenew = time.Minute

const (
	adminRequestLeaseTTL = 5 * time.Minute
	// adminRequestLeaseWriteTimeout bounds one renewal write.
	adminRequestLeaseWriteTimeout = 15 * time.Second
)

// heldAdminRequests is the set of admin requests this process is carrying
// out, or about to claim. It counts holds: the browser path and the
// scheduler pass may both try to claim one request, and the one that loses
// the claim must not take the winner's hold away. The zero value is ready to
// use. Safe from any goroutine.
type heldAdminRequests struct {
	mu  sync.Mutex
	ids map[string]int
}

func (h *heldAdminRequests) add(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil {
		h.ids = make(map[string]int)
	}
	h.ids[id]++
}

func (h *heldAdminRequests) remove(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids[id]--; h.ids[id] <= 0 {
		delete(h.ids, id)
	}
}

// list returns the requests held now. One added after the call is claimed
// after it too (executeAdminRequest holds before it claims), so its lease is
// no older than a clock read before the call (ExecuteAdminRequests).
func (h *heldAdminRequests) list() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.ids))
	for id := range h.ids {
		out = append(out, id)
	}
	return out
}

// ExecuteAdminRequests carries out pending admin requests. The scheduler's
// chat pass calls it (through KickQueuedChatScheduleTurns) every tick, which
// is how a request `fleet chats` wrote on the host reaches the running
// server; a request made in the browser is executed at once.
func (s *Server) ExecuteAdminRequests(ctx context.Context) {
	st, ok := s.adminChats()
	if !ok || s.shuttingDown.Load() || UpdateDrainActive() {
		return
	}
	// The clock is read before the held requests are listed, so a request
	// missing from the list, claimed after it, has a lease no older than now.
	now := time.Now()
	if n, err := st.FailStaleAdminRequests(ctx, now, adminRequestLeaseTTL, s.adminRequestsHeld.list()); err != nil {
		logging.From(ctx).Error("admin requests: settle stale failed", "err", safe.LogSafe(err.Error()))
	} else if n > 0 {
		logging.From(ctx).Warn("admin requests: settled interrupted requests as failed", "count", n)
	}
	// A listing holds each chat's next request only, so carrying one out
	// makes the one after it in that chat the next: the pass lists again
	// until a listing carries nothing out, within one batch of attempts.
	for budget := adminRequestBatch; budget > 0; {
		reqs, err := st.ListPendingAdminRequests(ctx, budget)
		if err != nil {
			logging.From(ctx).Error("admin requests: list failed", "err", safe.LogSafe(err.Error()))
			return
		}
		carried := 0
		for _, r := range reqs {
			if s.executeAdminRequest(ctx, st, r) {
				carried++
			}
		}
		if carried == 0 {
			return
		}
		budget -= len(reqs)
	}
}

// adminRequestLogger is the logger for the lines about one request. The id,
// kind and chat id come from an administrator's request or from a database
// row, so each passes safe.LogSafe here, where it is logged, rather than
// counting on the checks made when the request was created.
func adminRequestLogger(ctx context.Context, r store.AdminRequest) *slog.Logger {
	return logging.From(ctx).With("admin_request", safe.LogSafe(r.ID), "kind", safe.LogSafe(r.Kind), "conv_id", safe.LogSafe(r.ConversationID))
}

// executeAdminRequest carries out or settles one pending request. It reports
// false when it left the request pending: another server process got there
// first, it waits behind an earlier request for its chat, or the store
// failed (the next pass retries).
func (s *Server) executeAdminRequest(ctx context.Context, st adminChatStore, r store.AdminRequest) bool {
	log := adminRequestLogger(ctx, r).With("actor", safe.LogSafe(r.Actor))
	switch r.Kind {
	case store.AdminRequestMessage:
		// A message recorded by `fleet chats send` went through the store
		// alone, which knows only the chat's own lockdown flag; under
		// FLEET_LOCKDOWN_ONLY every chat is a Lockdown chat (lockdownApplies
		// of a false flag is the switch), and a Lockdown chat takes no admin
		// messages, so the request is settled as failed, not queued, with the
		// store's own result text for that refusal.
		if s.lockdownApplies(false) {
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("the chat is archived or Lockdown"), "")
			return true
		}
		row, ok, err := st.QueueAdminMessage(ctx, r.ID)
		if err != nil {
			log.Error("admin requests: queue message failed", "err", safe.LogSafe(err.Error()))
			return false // stays pending; the next pass retries
		}
		if ok && row.ID != "" {
			s.emitQueueUpdate(ctx, "", r.ConversationID)
			s.maybeDrainQueue(r.ConversationID)
			log.Info("admin requests: message queued", "input_id", row.ID)
		}
		return ok
	case store.AdminRequestStop, store.AdminRequestTransfer, store.AdminRequestArchive,
		store.AdminRequestDelete, store.AdminRequestRestore, store.AdminRequestPurge:
		// Claimed first: the browser path and the scheduler sweep can both
		// reach a pending request, and these act exactly once. Held before
		// the claim, so this process's sweep can never see the claim
		// without the hold (heldAdminRequests.list).
		s.adminRequestsHeld.add(r.ID)
		defer s.adminRequestsHeld.remove(r.ID)
		ok, err := st.ClaimAdminRequest(ctx, r.ID)
		if err != nil {
			log.Error("admin requests: claim failed", "err", safe.LogSafe(err.Error()))
			return false
		}
		if !ok {
			return false
		}
		release := s.holdAdminRequestLease(ctx, st, r)
		defer release()
		s.executeClaimedAdminRequest(ctx, st, r)
		return true
	default:
		s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("unknown request kind"), "")
		return true
	}
}

// holdAdminRequestLease renews this process's database lease on a request it
// claimed every adminRequestLeaseRenew until the returned release is called,
// which cancels a renewal in flight and waits for it, so none outlives the
// work. Renewals run on a context
// detached from the caller's: the work may outlive it (finishAdminRequest),
// and the lease must last exactly as long as the work does.
func (s *Server) holdAdminRequestLease(ctx context.Context, st adminChatStore, r store.AdminRequest) (release func()) {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer safe.RecoverContext(ctx, "httpapi.admin_request_lease", nil)
		tick := time.NewTicker(adminRequestLeaseRenew)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			rctx, cancel := context.WithTimeout(ctx, adminRequestLeaseWriteTimeout)
			held, err := st.RenewAdminRequestLease(rctx, r.ID)
			cancel()
			if ctx.Err() != nil {
				return // released while the write was in flight
			}
			if err != nil {
				// The next tick tries again; the lease lasts several.
				logging.From(ctx).Warn("admin requests: lease renewal failed", "admin_request", r.ID, "err", safe.LogSafe(err.Error()))
				continue
			}
			if !held {
				// Settled: by this process as the work ended, or by
				// another server's sweep after the lease lapsed (one that
				// took the database over; finishAdminRequest then logs
				// the outcome it could not record).
				return
			}
		}
	}()
	return func() {
		stop()
		<-done
	}
}

// executeClaimedAdminRequest carries out a stop, transfer or archive this
// process has claimed.
func (s *Server) executeClaimedAdminRequest(ctx context.Context, st adminChatStore, r store.AdminRequest) {
	log := adminRequestLogger(ctx, r)
	switch r.Kind {
	case store.AdminRequestStop:
		running := s.adminStopConversation(ctx, r.ConversationID)
		result := adminResult("nothing was running; queued inputs cancelled")
		if running {
			result = adminResult("stopped the running turn; queued inputs cancelled")
		}
		s.finishAdminRequest(ctx, st, r, store.AdminRequestDone, result,
			fmt.Sprintf("An administrator stopped this chat's work. Reason: %s", r.Reason))
	case store.AdminRequestTransfer:
		conv, err := s.store.GetConversationOwnerAndMultiplayer(ctx, r.ConversationID)
		if err != nil {
			log.Error("admin requests: transfer read failed", "err", safe.LogSafe(err.Error()))
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("could not read the chat; ask again"), "")
			return
		}
		if conv == nil {
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("the chat no longer exists"), "")
			return
		}
		res, err := s.transferConversation(ctx, conv, r.Payload)
		if err != nil {
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminRequestFailure(ctx, err), "")
			return
		}
		s.finishAdminRequest(ctx, st, r, store.AdminRequestDone,
			adminTransferResult(res.FromEmail, res.ToEmail, res.PatrolsMoved, res.PatrolsPaused),
			fmt.Sprintf("An administrator transferred this chat from %s to %s. Reason: %s", res.FromEmail, res.ToEmail, r.Reason))
	case store.AdminRequestArchive:
		archive := r.Payload == "archive"
		conv, err := s.store.GetConversationOwnerAndMultiplayer(ctx, r.ConversationID)
		if err != nil {
			log.Error("admin requests: archive read failed", "err", safe.LogSafe(err.Error()))
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("could not read the chat; ask again"), "")
			return
		}
		if conv == nil {
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("the chat no longer exists"), "")
			return
		}
		// The owner's archive path (handleConversationArchive): archiving
		// unshares the chat, so its participants lose their turns, queued
		// inputs, approvals and live streams with it.
		cancelledAutoSubmits, err := s.store.SetArchived(ctx, conv.UserEmail, conv.ID, archive)
		if err != nil {
			log.Error("admin requests: archive failed", "err", safe.LogSafe(err.Error()))
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("archive failed"), "")
			return
		}
		result, what := adminResult("restored the chat from the archive"), "restored this chat from the archive"
		if archive {
			s.enforceMultiplayerRevocation(ctx, conv.ID, &store.Conversation{UserEmail: conv.UserEmail}, nil)
			s.emitCancelledAutoSubmits(ctx, conv.UserEmail, conv.ID, cancelledAutoSubmits, len(cancelledAutoSubmits) > 0)
			result, what = adminResult("archived the chat"), "archived this chat"
		}
		s.finishAdminRequest(ctx, st, r, store.AdminRequestDone, result,
			fmt.Sprintf("An administrator %s. Reason: %s", what, r.Reason))
	case store.AdminRequestDelete:
		s.adminDeleteToBin(ctx, st, r)
	case store.AdminRequestRestore:
		if err := st.AdminRestoreChat(ctx, r.ConversationID); err != nil {
			s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminRequestFailure(ctx, err), "")
			return
		}
		s.finishAdminRequest(ctx, st, r, store.AdminRequestDone, adminResult("restored from the recycle bin; its patrols stay paused"),
			fmt.Sprintf("An administrator restored this chat from the recycle bin. Its patrols are paused until someone resumes them. Reason: %s", r.Reason))
	case store.AdminRequestPurge:
		s.adminPurge(ctx, st, r)
	}
}

// adminDeleteToBin is an administrator's delete: note it in the chat (seen if
// it is restored), move it to the recycle bin (schedules paused, queued
// inputs cancelled and the chat tombstoned, in one transaction), then stop
// its running work. Nothing
// else is taken apart — sharing, participants, their paused patrols and
// pending cards, private attachments — so a restore gives the chat back
// whole; a tombstoned chat is already unreachable to everyone. Only what
// lives in this process is released: the sandbox and session approvals.
func (s *Server) adminDeleteToBin(ctx context.Context, st adminChatStore, r store.AdminRequest) {
	paused, err := s.adminMoveToBin(ctx, st, r)
	if err != nil {
		s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("delete failed: %v", adminRequestFailure(ctx, err)), "")
		return
	}
	s.finishAdminRequest(ctx, st, r, store.AdminRequestDone, adminBinResult(paused), "")
}

// adminResult is the result line an administrator's request records, which
// the admin chats page shows in the reader's language (Settings → Admin →
// Chats). scripts/check_localizations_test.go reads each format given here
// into the browser's message inventory, as it does an HTTP error's, so every
// result is built here from a literal format, with a message that agrees
// with a count written once for 1 and once for more. A %v value that is
// itself a known message (a failure's text) is translated in turn; a name
// stays as it is.
func adminResult(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

// adminTransferResult is a carried-out transfer's result line, its words
// agreeing with the count of patrols moved.
func adminTransferResult(from, to string, moved, paused int) string {
	if moved == 1 {
		return adminResult("transferred from %s to %s (1 patrol moved, %d paused)", from, to, paused)
	}
	return adminResult("transferred from %s to %s (%d patrols moved, %d paused)", from, to, moved, paused)
}

// adminBinResult is a carried-out delete's result line, its words agreeing
// with the count of patrols it paused.
func adminBinResult(paused int) string {
	switch paused {
	case 0:
		return adminResult("moved to the recycle bin; deleted for good after %d days unless restored", store.AdminRecycleBinDays)
	case 1:
		return adminResult("moved to the recycle bin (1 patrol paused); deleted for good after %d days unless restored", store.AdminRecycleBinDays)
	}
	return adminResult("moved to the recycle bin (%d patrols paused); deleted for good after %d days unless restored", paused, store.AdminRecycleBinDays)
}

// adminMoveToBin carries out adminDeleteToBin's move through the delete
// lifecycle (conversation_removal.go, "An administrator's delete"). Nothing
// is stopped until the move has succeeded: a failed delete leaves the chat
// as it was, but for a message refused while the move ran. The chat's rows
// stay, so the turn stopped after the move still lands its last writes; the
// move waits for it, then releases the sandbox it used.
func (s *Server) adminMoveToBin(ctx context.Context, st adminChatStore, r store.AdminRequest) (paused int, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationDeleteTimeout)
	defer cancel()
	removal, err := s.beginAdminConversationRemoval(ctx, r.ConversationID)
	if err != nil {
		return 0, err
	}
	var moved []string
	defer func() { removal.end(moved) }()
	paused, err = st.AdminMoveChatToBin(ctx, r.ConversationID,
		fmt.Sprintf("An administrator moved this chat to the recycle bin; it is deleted for good after %d days unless restored. Reason: %s", store.AdminRecycleBinDays, r.Reason))
	if err != nil {
		return 0, err
	}
	moved = removal.ids
	// The chat is in the bin: stop whatever was running in it.
	removal.stopWork(ctx)
	s.releasePersistentSandbox(r.ConversationID)
	s.revokeChatWideDecisions(ctx, chatAccessChange{Gone: []string{r.ConversationID}})
	return paused, nil
}

// adminPurge deletes a chat permanently at once: the emergency path for a
// full disk. Its work is stopped first and the stopped turn waited for, so
// its last writes land before the row goes and nothing of it still runs when
// the chat's files are taken away (adminPurgeStopped). Then the owner's
// delete clean-up runs (handleConversationDelete: participants' turns and
// streams, the private stash, the sandbox, session approvals), and the orphan
// sweep reclaims the workspace right away. A failed delete takes none of
// that away; the chat stays stopped, as an owner's failed delete leaves it.
func (s *Server) adminPurge(ctx context.Context, st adminChatStore, r store.AdminRequest) {
	owner, err := s.adminPurgeStopped(ctx, st, r.ConversationID)
	if err != nil {
		s.finishAdminRequest(ctx, st, r, store.AdminRequestFailed, adminResult("permanent delete failed: %v", adminRequestFailure(ctx, err)), "")
		return
	}
	s.enforceMultiplayerRevocation(ctx, r.ConversationID, &store.Conversation{UserEmail: owner}, nil)
	s.removeConversationPrivateStash(r.ConversationID)
	s.releasePersistentSandbox(r.ConversationID)
	s.revokeChatWideDecisions(ctx, chatAccessChange{Gone: []string{r.ConversationID}})
	s.finishAdminRequest(ctx, st, r, store.AdminRequestDone, adminResult("deleted permanently; its files are reclaimed by the workspace sweep"), "")
	s.background.Go("httpapi.admin_purge_sweep", func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if n, err := s.store.SweepOrphanWorkspaces(sctx, tools.WorkspaceDirForConversation("")); err != nil {
			logging.From(sctx).Error("admin purge: workspace sweep failed", "err", safe.LogSafe(err.Error()))
		} else if n > 0 {
			logging.From(sctx).Info("admin purge: reclaimed workspaces", "count", n)
		}
	})
}

// adminPurgeStopped stops convID's work, waits for its stopped turn, and
// deletes the chat for good, through the delete lifecycle
// (conversation_removal.go, "An administrator's delete"). It returns the
// owner the chat had, read once no transfer of it can begin.
func (s *Server) adminPurgeStopped(ctx context.Context, st adminChatStore, convID string) (owner string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationDeleteTimeout)
	defer cancel()
	removal, err := s.beginAdminConversationRemoval(ctx, convID)
	if err != nil {
		return "", err
	}
	var purged []string
	defer func() { removal.end(purged) }()
	if c, err := st.AdminGetChatAny(ctx, convID); err == nil {
		owner = c.OwnerEmail
	}
	removal.stopWork(ctx)
	if err := st.AdminPurgeChat(ctx, convID); err != nil {
		return "", err
	}
	purged = removal.ids
	return owner, nil
}

func (s *Server) finishAdminRequest(ctx context.Context, st adminChatStore, r store.AdminRequest, state, result, notice string) {
	// Settled on a fresh, bounded context: the work may have outlived the
	// caller's (the scheduler pass gives a minute; a transfer moving a
	// participant's attachments can take longer), and a request that was
	// carried out must never be reported as interrupted for that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	ok, err := st.FinishAdminRequest(ctx, r.ID, state, result)
	if err != nil {
		logging.From(ctx).Error("admin requests: settle failed", "admin_request", r.ID, "err", safe.LogSafe(err.Error()))
		return
	}
	if !ok {
		// Settled already: another server process got there first, or one
		// that took the database over settled it as interrupted after this
		// process's lease went unrenewed, though the work ran on. This line
		// is then the only record of how the work ended.
		logging.From(ctx).Warn("admin requests: already settled; this outcome was not recorded",
			"admin_request", safe.LogSafe(r.ID), "kind", safe.LogSafe(r.Kind), "conv_id", safe.LogSafe(r.ConversationID), "state", state)
		return
	}
	if notice != "" {
		if err := st.AppendAdminRequestNotice(ctx, r.ConversationID, notice); err != nil {
			logging.From(ctx).Warn("admin requests: notice failed", "admin_request", r.ID, "err", safe.LogSafe(err.Error()))
		}
	}
}

// adminStopConversation is the owner's Stop (scope all) for an
// administrator: cancel the running turn, then stop every input accepted
// before the Stop that has not committed (StopInputsOf) and the chat's
// auto-submits. It reports whether a turn was running.
func (s *Server) adminStopConversation(ctx context.Context, convID string) bool {
	epoch, entry, running := s.beginStopSweep(convID)
	defer s.endStopSweep(convID)
	if running {
		entry.cancel()
	}
	qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer qcancel()
	if n, err := s.store.StopInputsOf(qctx, "", convID, epoch); err != nil {
		logging.From(ctx).Error("admin stop: stop inputs failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	} else if n > 0 {
		s.emitQueueUpdate(qctx, "", convID)
	}
	if err := s.cancelConversationAutoSubmitsErr(qctx, convID); err != nil {
		logging.From(ctx).Error("admin stop: cancel auto-submits failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	}
	return running
}

// ---------------------------------------------------------------------------
// HTTP: /admin/chats (Settings -> Chats)

func (s *Server) adminActor(r *http.Request) store.AdminActor {
	return store.AdminActor{Email: userFromCtx(r.Context()), Via: store.AdminViaWeb}
}

// adminChatError maps a store error to a status and a message the browser
// can show.
func adminChatError(w http.ResponseWriter, r *http.Request, err error) {
	var stale *store.ChatSchedulePromptChangedError
	var staleDef *store.ChatScheduleDefinitionChangedError
	var partial *store.AdminPartialChangeError
	switch {
	case errors.As(err, &partial):
		// First: it unwraps to the step that failed (a chat deleted
		// mid-change reads as not found), which must not hide that part of
		// the change was applied. What did change is recorded in the chat;
		// the failed step is logged.
		logInternalError(r.Context(), r, err, 1)
		http.Error(w, fmt.Sprintf("the change was partly applied: %s; reload", strings.Join(partial.Did, "; ")), http.StatusInternalServerError)
	case errors.Is(err, store.ErrConversationNotFound), errors.Is(err, store.ErrChatScheduleNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.As(err, &stale):
		http.Error(w, "the patrol's instructions changed since you opened them; reload and edit again", http.StatusConflict)
	case errors.As(err, &staleDef):
		http.Error(w, "the patrol changed since you opened it; reload and edit again", http.StatusConflict)
	case errors.Is(err, store.ErrAdminNoteChanged):
		http.Error(w, "the pinned note changed since you opened it; reload and edit again", http.StatusConflict)
	case errors.Is(err, store.ErrAdminReasonRequired):
		http.Error(w, "a reason is required: it is recorded and shown in the chat", http.StatusBadRequest)
	case isAdminChatRefusal(err):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeInternalErrorFromHelper(w, r, err)
	}
}

// isAdminChatRefusal reports whether err is one of the store's typed refusals
// of an administrator's request (a sentinel, or a store.InputError such as
// "nothing to change"), whose text is written for the admin.
func isAdminChatRefusal(err error) bool {
	if store.IsInputError(err) {
		return true
	}
	for _, refusal := range []error{
		store.ErrAdminChatNotAllowed, store.ErrInvalidChatSchedule, store.ErrAdminChatAmbiguous,
		store.ErrChatScheduleAmbiguous, store.ErrAdminChatState, store.ErrAdminNoteEmpty, store.ErrAdminNoteTooLong,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// adminRequestFailure is the stored result of an administrator's request
// that failed with err, which the admin chats page shows: a typed refusal
// (the store's, or a transfer's) keeps its text; anything else is an internal
// error, logged and recorded as internalErrorMessage.
func adminRequestFailure(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, store.ErrConversationNotFound):
		return adminResult("the chat no longer exists")
	case errors.Is(err, errDeleteTransferring):
		return err.Error()
	case isAdminChatRefusal(err):
		return err.Error()
	}
	return failureTextSkip(ctx, nil, transferErrorStatus(err), err, 1)
}

// adminChatFilterFromQuery reads the filter the chat listing and the overview
// share: owner, q, active_days, archived, deleted, state, limit.
func adminChatFilterFromQuery(r *http.Request) store.AdminChatFilter {
	q := r.URL.Query()
	on := func(k string) bool { return q.Get(k) == "1" || q.Get(k) == "true" }
	days, _ := strconv.Atoi(q.Get("active_days"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	return store.AdminChatFilter{
		OwnerEmail: q.Get("owner"), Search: q.Get("q"), ActiveWithinDays: days,
		IncludeArchived: on("archived"), Deleted: on("deleted"), State: q.Get("state"), Limit: limit,
	}
}

// handleAdminChats serves GET /admin/chats: every user's chats.
func (s *Server) handleAdminChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	chats, err := st.AdminListChats(r.Context(), adminChatFilterFromQuery(r))
	if errors.Is(err, store.ErrAdminChatState) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	for i := range chats {
		chats[i] = s.presentAdminChat(chats[i])
	}
	writeJSON(w, r, map[string]any{"chats": chats})
}

// handleAdminChatOverview serves GET /admin/chat-overview: the chats a filter
// covers, counted as a whole and per owner (ADR-0117). It is how the Chats
// page answers "who needs help?" without listing every chat.
func (s *Server) handleAdminChatOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	overview, err := st.AdminChatOverview(r.Context(), adminChatFilterFromQuery(r))
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"overview": overview})
}

// handleAdminChatItem serves the /admin/chats/{id}[/...] item routes:
//
//	GET   /admin/chats/{id}                 the chat, its patrols, its queued
//	                                        inputs, its waiting approval cards,
//	                                        its pinned note and its recent
//	                                        admin changes
//	PATCH /admin/chats/{id}                 title, model, approval mode, archive
//	GET   /admin/chats/{id}/history         the transcript's latest entries
//	POST  /admin/chats/{id}/requests        send a message, stop, or transfer
//	POST  /admin/chats/{id}/notice          a notice in the chat
//	PUT   /admin/chats/{id}/note            pin a note to the chat (ADR-0117;
//	                                        expect_version makes it a
//	                                        compare-and-swap)
//	DELETE /admin/chats/{id}/note           remove the pinned note
//
// (An admin request's progress is GET /admin/chat-requests/{id}; the record of
// admin changes across every chat is GET /admin/chat-actions.)
func (s *Server) handleAdminChatItem(w http.ResponseWriter, r *http.Request) {
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/chats/"), "/")
	parts := strings.Split(rest, "/")
	if parts[0] == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Any chat, including one in the recycle bin: it can be read, restored or
	// purged there; everything that changes a live chat refuses it.
	chat, err := st.AdminGetChatAny(r.Context(), parts[0])
	if err != nil {
		adminChatError(w, r, err)
		return
	}
	sub := ""
	if len(parts) > 1 {
		sub = strings.Join(parts[1:], "/")
	}
	switch {
	case sub == "" && r.Method == http.MethodGet:
		s.adminChatDetail(w, r, st, chat)
	case sub == "" && r.Method == http.MethodPatch:
		s.adminChatPatch(w, r, st, chat)
	case sub == "history" && r.Method == http.MethodGet:
		q := r.URL.Query()
		tail, _ := strconv.Atoi(q.Get("tail"))
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		maxChars, _ := strconv.Atoi(q.Get("max_chars"))
		if maxChars > adminTranscriptMaxChars {
			maxChars = adminTranscriptMaxChars
		}
		entries, err := st.AdminChatTranscript(r.Context(), chat.ID, store.AdminTranscriptOptions{
			Tail: tail, IncludeTools: q.Get("tools") == "1" || q.Get("tools") == "true",
			BeforeID: max(before, 0), MaxTextRunes: maxChars,
		})
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, map[string]any{"entries": entries})
	case sub == "requests" && r.Method == http.MethodPost:
		s.adminChatRequest(w, r, st, chat)
	case sub == "notice" && r.Method == http.MethodPost:
		var body struct {
			Text string `json:"text"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if err := st.AdminAppendNotice(r.Context(), s.adminActor(r), chat.ID, body.Text); err != nil {
			adminChatError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "note" && r.Method == http.MethodPut:
		var body struct {
			Text string `json:"text"`
			// ExpectVersion names the note this edit was made from: its
			// version, or 0 for "no note was pinned". Sent, a note that has
			// changed since answers 409 instead of being replaced; omitted,
			// the note is pinned unconditionally.
			ExpectVersion *int64 `json:"expect_version"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		note, err := st.AdminSetNoteIfUnchanged(r.Context(), s.adminActor(r), chat.ID, body.Text, body.ExpectVersion)
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		writeJSON(w, r, map[string]any{"note": note})
	case sub == "note" && r.Method == http.MethodDelete:
		// ?expect_version= makes the removal a compare-and-swap, like the
		// PUT's field of the same name (a DELETE carries no body).
		var expect *int64
		if raw := r.URL.Query().Get("expect_version"); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				http.Error(w, "expect_version must be a number", http.StatusBadRequest)
				return
			}
			expect = &v
		}
		if _, err := st.AdminClearNoteIfUnchanged(r.Context(), s.adminActor(r), chat.ID, expect); err != nil {
			adminChatError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

// adminTranscriptMaxChars bounds how much of one entry's text a transcript
// read may ask for (the default is the store's 4000).
const adminTranscriptMaxChars = 50_000

// adminNoteForConversation is the pinned note a chat's people are shown, or
// nil. It is display data: a failed read is logged and shows no note.
func (s *Server) adminNoteForConversation(ctx context.Context, convID string) *store.AdminNote {
	st, ok := s.adminChats()
	if !ok {
		return nil
	}
	note, err := st.GetAdminNote(ctx, convID)
	if err != nil {
		logging.From(ctx).Warn("conversation get: pinned note lookup failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
		return nil
	}
	return note
}

// handleConversationAdminNoteGet serves GET /conversations/{id}/admin-note:
// the note pinned to the chat as it stands now, or null. A chat that is open
// and idle re-reads it with this, so a note pinned, replaced or removed while
// its owner is looking at the chat appears without a reload; it reads one row
// and none of the history.
func (s *Server) handleConversationAdminNoteGet(w http.ResponseWriter, r *http.Request, _, id string, _ *store.Conversation) {
	writeJSON(w, r, map[string]any{"admin_note": s.adminNoteForConversation(r.Context(), id)})
}

// handleConversationAdminNoteAck serves POST /conversations/{id}/admin-note:
// someone in the chat pressed "Got it" on the note an administrator pinned to
// it (ADR-0117). The body names the text they read (version), so a note
// replaced meanwhile stays unread. It answers with the note as it stands.
func (s *Server) handleConversationAdminNoteAck(w http.ResponseWriter, r *http.Request, user, id string, _ *store.Conversation) {
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var body struct {
		Version int64 `json:"version"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	note, err := st.AckAdminNote(r.Context(), id, user, body.Version)
	if err != nil {
		http.Error(w, "could not record that", http.StatusInternalServerError)
		return
	}
	writeJSON(w, r, map[string]any{"admin_note": note})
}

func (s *Server) adminChatDetail(w http.ResponseWriter, r *http.Request, st adminChatStore, chat store.AdminChat) {
	ctx := r.Context()
	patrols, err := st.AdminListChatSchedules(ctx, store.AdminChatScheduleFilter{ConversationID: chat.ID, PatrolsOnly: false})
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	actions, err := st.ListAdminActions(ctx, chat.ID, 20)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	queue, err := s.store.ListQueuedInputs(ctx, "", chat.ID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	type queued struct {
		ID        string `json:"id"`
		Mode      string `json:"mode"`
		State     string `json:"state"`
		User      string `json:"user_email"`
		Sender    string `json:"sender_email,omitempty"`
		CreatedAt int64  `json:"created_at"`
	}
	qs := make([]queued, 0, len(queue))
	for _, q := range queue {
		qs = append(qs, queued{ID: q.ID, Mode: q.Mode, State: q.State, User: q.UserEmail, Sender: q.SenderEmail, CreatedAt: q.CreatedAt})
	}
	if patrols == nil {
		patrols = []store.AdminChatSchedule{}
	}
	cards, err := st.AdminListPendingCards(ctx, chat.ID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	note, err := st.GetAdminNote(ctx, chat.ID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{
		"chat": s.presentAdminChat(chat), "patrols": patrols, "queue": qs, "actions": actions,
		"pending_cards": cards, "note": note,
	})
}

func (s *Server) adminChatPatch(w http.ResponseWriter, r *http.Request, st adminChatStore, chat store.AdminChat) {
	var body struct {
		Title        *string `json:"title"`
		Model        *string `json:"model"`
		ApprovalMode *string `json:"approval_mode"`
		Archived     *bool   `json:"archived"`
		Reason       string  `json:"reason"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	change := store.AdminChatChange{Title: body.Title, Model: body.Model, ApprovalMode: body.ApprovalMode}
	archive := body.Archived != nil && *body.Archived != chat.Archived
	if archive && strings.TrimSpace(body.Reason) == "" {
		http.Error(w, "a reason is required: it is recorded and shown in the chat", http.StatusBadRequest)
		return
	}
	// The store keeps a Lockdown chat's model by the chat's own flag, which
	// is still false on a chat created before FLEET_LOCKDOWN_ONLY was turned
	// on; the server-wide switch makes that chat a Lockdown chat all the same.
	if change.Model != nil && s.lockdownApplies(chat.Lockdown) && strings.TrimSpace(*change.Model) != chat.Model {
		adminChatError(w, r, store.ErrAdminLockdownKeepsModel)
		return
	}
	after := chat
	if change.Title != nil || change.Model != nil || change.ApprovalMode != nil {
		var err error
		if after, err = st.AdminUpdateChat(r.Context(), s.adminActor(r), chat.ID, change, body.Reason); err != nil {
			adminChatError(w, r, err)
			return
		}
	}
	if archive {
		payload := "unarchive"
		if *body.Archived {
			payload = "archive"
		}
		req, err := st.CreateAdminRequest(r.Context(), store.AdminRequestInput{
			Actor: s.adminActor(r), Kind: store.AdminRequestArchive, ConversationID: chat.ID, Payload: payload, Reason: body.Reason,
		})
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		ctx := context.WithoutCancel(r.Context())
		s.executeAdminRequest(ctx, st, req)
		got, gerr := st.GetAdminRequest(ctx, req.ID)
		if gerr == nil && got.State == store.AdminRequestFailed {
			http.Error(w, "archive failed: "+got.Result, http.StatusConflict)
			return
		}
		if fresh, gerr := st.AdminGetChat(ctx, chat.ID); gerr == nil {
			after = fresh
		}
		if gerr == nil && (got.State == store.AdminRequestPending || got.State == store.AdminRequestRunning) {
			// Not carried out yet: it waits behind an earlier request for
			// this chat (the next scheduler pass carries it out after that
			// one), or another server process is carrying it out. The page
			// follows the request, as for a stop or a transfer.
			writeJSONStatus(w, r, http.StatusAccepted, map[string]any{"chat": s.presentAdminChat(after), "request": got})
			return
		}
	}
	writeJSON(w, r, map[string]any{"chat": s.presentAdminChat(after)})
}

// presentAdminChat is chat as the admin pages are sent it: Lockdown is
// whether the chat runs under Lockdown (lockdownApplies), not the chat's own
// flag alone, so a chat created before FLEET_LOCKDOWN_ONLY was turned on gets
// a Lockdown chat's controls (no admin message, no model switch, no
// transfer).
func (s *Server) presentAdminChat(chat store.AdminChat) store.AdminChat {
	chat.Lockdown = s.lockdownApplies(chat.Lockdown)
	return chat
}

func (s *Server) adminChatRequest(w http.ResponseWriter, r *http.Request, st adminChatStore, chat store.AdminChat) {
	var body struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		ToEmail string `json:"to_email"`
		Reason  string `json:"reason"`
		// Confirm must repeat the chat's title (or id) for a permanent
		// delete, so it is never one stray click.
		Confirm string `json:"confirm"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	payload := ""
	switch body.Kind {
	case store.AdminRequestMessage:
		// The store refuses a message to a Lockdown chat by the chat's own
		// flag, which is still false on a chat created before
		// FLEET_LOCKDOWN_ONLY was turned on; the server-wide switch makes
		// that chat a Lockdown chat all the same.
		if s.lockdownApplies(chat.Lockdown) {
			adminChatError(w, r, store.ErrAdminChatNoMessages)
			return
		}
		payload = body.Message
	case store.AdminRequestTransfer:
		payload = body.ToEmail
	case store.AdminRequestStop, store.AdminRequestDelete, store.AdminRequestRestore:
	case store.AdminRequestPurge:
		// The title; the id only for a chat that has none.
		want := strings.TrimSpace(chat.Title)
		if want == "" {
			want = chat.ID
		}
		if strings.TrimSpace(body.Confirm) != want {
			http.Error(w, "type the chat's title to confirm a permanent delete", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "kind must be message, stop, transfer, delete, restore or purge (archive through PATCH)", http.StatusBadRequest)
		return
	}
	req, err := st.CreateAdminRequest(r.Context(), store.AdminRequestInput{
		Actor: s.adminActor(r), Kind: body.Kind, ConversationID: chat.ID, Payload: payload, Reason: body.Reason,
	})
	if err != nil {
		adminChatError(w, r, err)
		return
	}
	// Carried out now, on a context that outlives the request, rather than
	// on the next scheduler pass.
	ctx := context.WithoutCancel(r.Context())
	s.executeAdminRequest(ctx, st, req)
	if got, gerr := st.GetAdminRequest(ctx, req.ID); gerr == nil {
		req = got
	}
	status := http.StatusAccepted
	if req.State == store.AdminRequestFailed {
		status = http.StatusConflict
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"request": req})
}

// handleAdminPatrolItem serves PATCH /admin/patrols/{id}: an administrator
// edits a patrol's instructions (compare-and-swap on the prompt's sha256),
// changes its schedule (cron and/or timezone, compare-and-swap on its
// def_version; dry_run previews the next runs and changes nothing), or
// pauses / resumes it. One change per request.
func (s *Server) handleAdminPatrolItem(w http.ResponseWriter, r *http.Request) {
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/patrols/"), "/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method == http.MethodGet {
		p, err := st.AdminGetChatSchedule(r.Context(), id)
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		writeJSON(w, r, map[string]any{"patrol": p})
		return
	}
	if r.Method != http.MethodPatch {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Prompt           *string `json:"prompt"`
		ExpectSHA256     string  `json:"expect_sha256"`
		Title            *string `json:"title"`
		Status           *string `json:"status"`
		Cron             *string `json:"cron"`
		Timezone         *string `json:"timezone"`
		ExpectDefVersion *int64  `json:"expect_def_version"`
		DryRun           bool    `json:"dry_run"`
		Reason           string  `json:"reason"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	actor := s.adminActor(r)
	var out store.AdminChatSchedule
	schedule := body.Cron != nil || body.Timezone != nil
	changes := 0
	for _, set := range []bool{body.Prompt != nil, body.Status != nil, schedule} {
		if set {
			changes++
		}
	}
	if body.DryRun && !schedule {
		http.Error(w, "dry_run previews a schedule change: send cron and/or timezone", http.StatusBadRequest)
		return
	}
	var nextRuns []int64
	switch {
	case changes > 1:
		http.Error(w, "change the instructions, the schedule or the status, one at a time", http.StatusBadRequest)
		return
	case schedule:
		in := store.AdminChatScheduleCronEdit{ID: id, ExpectDefVersion: body.ExpectDefVersion, Reason: body.Reason, DryRun: body.DryRun}
		if body.Cron != nil {
			in.CronExpr = *body.Cron
		}
		if body.Timezone != nil {
			in.Timezone = *body.Timezone
		}
		res, err := st.AdminSetChatScheduleCron(r.Context(), actor, in)
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		if res.DryRun {
			writeJSON(w, r, map[string]any{"patrol": res.Before, "preview": res.After, "changed": res.Changed, "next_runs": res.NextRuns})
			return
		}
		if res.Changed && res.After.Status == store.ChatScheduleStatusActive {
			s.armShortScheduleTimer(res.After.NextRunAt)
		}
		out, nextRuns = res.After, res.NextRuns
	case body.Prompt != nil:
		why := strings.Join(strings.Fields(body.Reason), " ")
		if why == "" {
			http.Error(w, "a reason is required: it is recorded and shown in the chat", http.StatusBadRequest)
			return
		}
		cur, err := st.AdminGetChatSchedule(r.Context(), id)
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		title := cur.Title
		if body.Title != nil && strings.TrimSpace(*body.Title) != "" {
			title = strings.TrimSpace(*body.Title)
		}
		_, after, err := st.AdminSetChatSchedulePrompt(r.Context(), store.AdminChatSchedulePromptEdit{
			ID: cur.ID, ExpectSHA256: body.ExpectSHA256, Prompt: *body.Prompt, Title: body.Title,
			Notice: fmt.Sprintf("An administrator updated the instructions of the patrol %q. Reason: %s", title, why),
			Actor:  &actor, Reason: why,
		})
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		out = after
	case body.Status != nil:
		after, err := st.AdminSetChatScheduleStatus(r.Context(), actor, id, strings.TrimSpace(*body.Status), body.Reason)
		if err != nil {
			adminChatError(w, r, err)
			return
		}
		if after.Status == store.ChatScheduleStatusActive {
			s.armShortScheduleTimer(after.NextRunAt)
		}
		out = after
	default:
		http.Error(w, "nothing to change: send prompt (with expect_sha256), cron and/or timezone (with expect_def_version), or status", http.StatusBadRequest)
		return
	}
	if conv, cerr := s.store.Get(r.Context(), out.UserEmail, out.ConversationID); cerr == nil && conv != nil {
		s.emitPatrolUpdate(r.Context(), out.UserEmail, out.ConversationID, nil, conv.AutoApprove, conv.EffectiveApprovalMode())
	}
	if nextRuns != nil {
		writeJSON(w, r, map[string]any{"patrol": out, "next_runs": nextRuns})
		return
	}
	writeJSON(w, r, map[string]any{"patrol": out})
}

// handleAdminChatRequest serves GET /admin/chat-requests/{id}: an admin
// request's progress (pending, done or failed; for a message, its queue row's
// state and turn).
func (s *Server) handleAdminChatRequest(w http.ResponseWriter, r *http.Request) {
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/chat-requests/"), "/")
	req, err := st.GetAdminRequest(r.Context(), id)
	if id == "" || err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, r, map[string]any{"request": req})
}

// handleAdminChatActions serves GET /admin/chat-actions: the record of admin
// changes across every chat, newest first.
func (s *Server) handleAdminChatActions(w http.ResponseWriter, r *http.Request) {
	st, ok := s.adminChats()
	if !ok {
		http.Error(w, "chat administration is not available", http.StatusNotImplemented)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	actions, err := st.ListAdminActions(r.Context(), "", limit)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"actions": actions})
}
