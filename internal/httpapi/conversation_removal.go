package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// An owner's delete stops the chat's work before its rows go (QA #2102):
// every path that deletes the caller's own chats (DELETE /conversations/{id},
// and the bulk DELETE /conversations by ids, all_matching or the bare
// "temporary chats" form) goes through deleteOwnConversations. Before, the
// delete removed the rows and left a turn running in the chat — a reply being
// written, or a patrol or timer run — so the turn called the model again and
// its writes then failed on the deleted rows (its journal, its partial
// history), or, with soft delete, landed in the deleted chat.
//
// The order is:
//
//  1. The caller checks the chats are its own. A delete of a chat that is not
//     the caller's must stop nothing in it.
//  2. beginConversationRemoval marks the chats, in one inflightMu section: no
//     turn registers in them from here on (registerTurnChecked reads the mark
//     under the same lock), so a drained queue row, a message or a patrol run
//     whose turn is being prepared is refused. The chats with a turn running
//     are noted in that section too; nothing can start one afterwards.
//  3. stopWork: each running turn gets the owner's Stop (beginStopSweep, which
//     also holds off the queue drain its end would trigger, then the cancel);
//     everything still queued in the chats (a patrol or timer run waiting its
//     turn among it) and their auto-submits are cancelled in one statement
//     (store.CancelConversationsQueuedWork). Then it waits, up to
//     conversationRemovalWait, for each stopped turn to finish: a stopped turn
//     still commits its partial history, journal and spend, and those writes
//     must land before the rows are deleted, not fail against them.
//  4. The store deletes the chats.
//  5. end (deferred, so a panic cannot leave a chat unable to start a turn):
//     the deleted chats are remembered (removedSeq), so a submission admitted
//     before the delete — it read the chat while it still existed — is
//     refused when its turn would register, and one admitted after re-reads
//     the chat and finds it gone (revalidateMultiplayerTurnAccess). Then the
//     marks and the drain holds are released.
//
// A patrol or timer that fires after the delete finds no chat to deliver to,
// and the scheduler cancels it (store.DeliverChatScheduleFire: "gone").
//
// Not covered:
//   - As for the owner's Stop, an approved action already being carried out
//     (approval_execute.go) runs to its end; a turn it would start afterwards
//     finds the chat gone.
//   - A chat that is stopped but then not deleted keeps the stop: its reply,
//     its queued runs and its auto-submits are cancelled, and a message sent
//     while the delete ran was refused. That happens when the store delete
//     fails, when a chat in a filtered bulk delete was pinned (or otherwise
//     kept) between the read and the delete, and when a delete by ids answers
//     403 because one of the chats went in between (a concurrent delete).
//   - A webhook's turn carries no submission record (steer nil), so only the
//     mark refuses it; it registers right after the webhook made its chat.

// conversationRemovalWait bounds how long a delete waits for the turns it
// stopped to finish. Past it the chats are deleted anyway: the turns are
// cancelled, and only their last writes can still fail. A var so tests can
// shorten it.
//
// "Finished" is finishTurn's finishedAt, set once the turn's buffer is sealed
// (its persister drained, the FinishTurn update written): the chat's own last
// writes. The turn's tail also runs the server-wide maintenance pass
// (runPostTurnMaintenance) before that, at most once per
// FLEET_MAINTENANCE_MIN_INTERVAL (5 minutes by default) across all turns, and
// the wait includes it when it falls to this turn. There is no earlier signal
// that the buffer's writes are done.
var conversationRemovalWait = 10 * time.Second

// conversationDeleteTimeout bounds the whole delete once it has begun:
// stopping the chats' work (the cancellation is one statement on this
// context), the wait (which also ends with it), and the store delete.
const conversationDeleteTimeout = 2 * time.Minute

// removalMemory is how long this process remembers that it deleted a chat
// (removedSeq). A submission takes far less between reading the chat and
// registering its turn; past this the entry is dropped, so the memory is
// bounded by the deletes of the last hour.
const removalMemory = time.Hour

// removalRecord is one remembered delete, in the order they were made, so
// they can be forgotten in order (pruneRemovalsLocked).
type removalRecord struct {
	convID string
	seq    uint64
	at     time.Time
}

// deleteOwnConversations deletes ids, conversations the caller has checked
// are its own, through remove, which reports the ones it deleted; their work
// is stopped first (see the order above). Once that has begun, the delete
// runs to its end even if the request goes away: an abandoned delete would
// leave the chats stopped but not deleted.
func (s *Server) deleteOwnConversations(ctx context.Context, ids []string, remove func(context.Context) ([]string, error)) (deleted []string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationDeleteTimeout)
	defer cancel()
	removal := s.beginConversationRemoval(ids)
	defer func() { removal.end(deleted) }()
	removal.stopWork(ctx)
	return remove(ctx)
}

// conversationRemoval is a delete under way, from beginConversationRemoval to
// end.
type conversationRemoval struct {
	s *Server
	// ids is the set being deleted, each once.
	ids []string
	// running names the chats that had a turn running when the delete began.
	running []string
	// swept names the chats whose Stop sweep began (stopWork); end releases
	// their drain hold.
	swept []string
}

// beginConversationRemoval marks ids, the caller's own conversations, as being
// deleted, so that no turn registers in them, and notes the ones with a turn
// running. The caller must call end once the delete is done, whether or not it
// succeeded.
func (s *Server) beginConversationRemoval(ids []string) *conversationRemoval {
	r := &conversationRemoval{s: s}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			r.ids = append(r.ids, id)
		}
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.removing == nil {
		s.removing = make(map[string]int)
	}
	for _, id := range r.ids {
		s.removing[id]++
		if entry, ok := s.inflight[id]; ok && entry.IsRunning() {
			r.running = append(r.running, id)
		}
	}
	return r
}

// stopWork stops the turns running in the chats, cancels what is queued in
// them, and waits for the stopped turns to finish (step 3 above).
func (r *conversationRemoval) stopWork(ctx context.Context) {
	s := r.s
	type stoppedTurn struct {
		convID string
		token  uint64
	}
	var stopped []stoppedTurn
	for _, id := range r.running {
		_, entry, running := s.beginStopSweep(id)
		r.swept = append(r.swept, id)
		if running {
			entry.cancel()
			stopped = append(stopped, stoppedTurn{id, entry.token})
		}
	}
	s.cancelRemovedConversationsWork(ctx, r.ids)
	if len(stopped) == 0 {
		return
	}
	deadline := time.NewTimer(conversationRemovalWait)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for _, t := range stopped {
		for !s.turnFinished(t.convID, t.token) {
			select {
			case <-tick.C:
				continue
			case <-deadline.C:
			case <-ctx.Done():
			}
			logging.From(ctx).Warn("delete: a stopped turn has not finished; deleting its chat anyway", "conv_id", safe.LogSafe(t.convID))
			return
		}
	}
}

// cancelRemovedConversationsWork cancels everything queued in ids and their
// auto-submits, and tells the chats' open streams.
func (s *Server) cancelRemovedConversationsWork(ctx context.Context, ids []string) {
	if s.store == nil || len(ids) == 0 {
		return
	}
	changed, autoSubmits, err := s.store.CancelConversationsQueuedWork(ctx, ids)
	if err != nil {
		logging.From(ctx).Error("delete: cancel queued work failed", "chats", len(ids), "err", safe.LogSafe(err.Error()))
		return
	}
	for _, a := range autoSubmits {
		s.emitUIAutoSubmit(nil, a.ConversationID, a)
	}
	for _, id := range changed {
		s.emitQueueUpdate(ctx, "", id)
	}
}

// end finishes the delete: deleted names the conversations the store deleted
// (none when it failed). They are remembered before the marks are released,
// in the same inflightMu section, so no submission admitted before the delete
// registers a turn in one of them afterwards. Then the drain holds end.
func (r *conversationRemoval) end(deleted []string) {
	s := r.s
	now := time.Now()
	s.inflightMu.Lock()
	if len(deleted) > 0 {
		s.removalSeq++
		if s.removedSeq == nil {
			s.removedSeq = make(map[string]uint64)
		}
		for _, id := range deleted {
			s.removedSeq[id] = s.removalSeq
			s.removals = append(s.removals, removalRecord{convID: id, seq: s.removalSeq, at: now})
		}
	}
	s.pruneRemovalsLocked(now)
	for _, id := range r.ids {
		if s.removing[id] <= 1 {
			delete(s.removing, id)
		} else {
			s.removing[id]--
		}
	}
	s.inflightMu.Unlock()
	for _, id := range r.swept {
		s.endStopSweep(id)
	}
}

// pruneRemovalsLocked forgets the deletes older than removalMemory. A chat
// deleted again since keeps its newer entry. The caller holds inflightMu.
func (s *Server) pruneRemovalsLocked(now time.Time) {
	n := 0
	for n < len(s.removals) && now.Sub(s.removals[n].at) > removalMemory {
		rec := s.removals[n]
		if s.removedSeq[rec.convID] == rec.seq {
			delete(s.removedSeq, rec.convID)
		}
		n++
	}
	if n == len(s.removals) {
		s.removals = nil
	} else {
		s.removals = s.removals[n:]
	}
}

// turnFinished reports whether the turn registered for convID under token
// has finished: finishTurn marks it only after the buffer's persister has
// drained, which the buffer's seal alone (IsRunning) does not wait for. A turn
// no longer in the registry, or replaced, has finished too.
func (s *Server) turnFinished(convID string, token uint64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	cur, ok := s.inflight[convID]
	return !ok || cur.token != token || !cur.finishedAt.IsZero()
}

// removedForTurnLocked reports whether a turn must not register in convID
// because its owner is deleting it, or because this process deleted it after
// the submission (steer) read the deletes it knew of
// (revalidateMultiplayerTurnAccess). The caller holds inflightMu.
func (s *Server) removedForTurnLocked(convID string, steer *steerMailbox) bool {
	if s.removing[convID] > 0 {
		return true
	}
	return steer != nil && s.removedSeq[convID] > steer.removalSeen
}

// removedForTurn is removedForTurnLocked, taking inflightMu.
func (s *Server) removedForTurn(convID string, steer *steerMailbox) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removedForTurnLocked(convID, steer)
}

// currentRemovalSeq returns how many deletes this process has made: a
// submission records it before it re-reads its chat (steer.removalSeen).
func (s *Server) currentRemovalSeq() uint64 {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removalSeq
}

// removedHere reports whether this process deleted convID within
// removalMemory: an owner's submission then re-reads the chat before its turn
// registers. An ID can come back (a create retried with the same
// client_request_id after a hard delete makes the chat again), so a remembered
// delete only means "look again", never "gone".
func (s *Server) removedHere(convID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removedSeq[convID] != 0
}

// dropTurnOfGoneChat ends a launch whose turn registerTurnGated refused
// because the chat is going away, and reports whether it did. When the
// sender's or the chat owner's account is being deleted, the input goes with
// the account (dropTurnOfClosedAccount). When the owner deleted the chat, or is
// deleting it, while a message's turn was being prepared, the sender is told
// the chat is gone; a drained queue row is left to the Stop's cancellation in
// startTurn, as the delete stopped the chat. Any other refusal is the caller's.
func (s *Server) dropTurnOfGoneChat(w http.ResponseWriter, user string, conv *store.Conversation, steer *steerMailbox, queued *queuedLaunch, directInputID string, releaseSlot func(), turnCancel context.CancelFunc) bool {
	if s.turnAccountClosed(user, conv.UserEmail) {
		turnCancel()
		s.dropTurnOfClosedAccount(w, conv.ID, queued, directInputID, releaseSlot)
		return true
	}
	if queued != nil || !s.removedForTurn(conv.ID, steer) {
		return false
	}
	turnCancel()
	if releaseSlot != nil {
		releaseSlot()
	}
	if directInputID != "" {
		s.settleDirectInput(directInputID, "")
	}
	if w != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
	}
	return true
}
