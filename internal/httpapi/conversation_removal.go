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
// history). Nothing it did reached anyone, but the model was paid for and the
// log filled with errors.
//
// The order is:
//
//  1. The caller checks the chats are its own. A delete of a chat that is not
//     the caller's must stop nothing in it.
//  2. beginConversationRemoval: no turn registers in the chats from here on
//     (registerTurnChecked reads the mark under inflightMu, the lock the
//     running turn is read under below), and each chat gets the owner's Stop
//     (scope all, beginOwnerStop): the running turn is cancelled, the queued
//     inputs (a patrol or timer run waiting its turn among them) and the
//     auto-submits are cancelled, the queue drain is held off, and a drained
//     row or a keyed submission whose turn is being prepared is refused at
//     registration (the Stop generation). Then it waits, up to
//     conversationRemovalWait, for each cancelled turn to finish: a stopped
//     turn still commits its partial history, journal and spend, and those
//     writes must land before the rows are deleted, not fail against them.
//  3. The store deletes the chats.
//  4. end: the deleted chats' removal epoch moves, so an owner's submission
//     admitted before the delete (it read the chat while it still existed)
//     is refused when its turn would register; one admitted after re-reads
//     the chat and finds it gone (revalidateOwnerTurnAccess). Then the mark
//     and the Stop's drain hold are released. A participant's submission is
//     refused the same way by the multiplayer epoch, which the clean-up after
//     the delete moves (enforceMultiplayerRevocation).
//
// A patrol or timer that fires after the delete finds no chat to deliver to,
// and the scheduler cancels it (store.DeliverChatScheduleFire: "gone").
//
// Not covered, as for the owner's Stop: an approved action already being
// carried out (approval_execute.go) runs to its end; a turn it would start
// afterwards finds the chat gone.

// conversationRemovalWait bounds how long a delete waits for the turns it
// stopped to finish their writes. Past it the chats are deleted anyway: the
// turns are cancelled, and only their last writes can still fail. A var so
// tests can shorten it.
var conversationRemovalWait = 10 * time.Second

// conversationDeleteTimeout bounds a delete once the chats' work is being
// stopped (the wait and the store delete).
const conversationDeleteTimeout = 2 * time.Minute

// deleteOwnConversations deletes ids, conversations the caller has checked
// are its own, through remove, which reports the ones it deleted; their work
// is stopped first (beginConversationRemoval). Once that has begun, the
// delete runs to its end even if the request goes away: an abandoned delete
// would leave the chats stopped but not deleted.
func (s *Server) deleteOwnConversations(ctx context.Context, ids []string, remove func(context.Context) ([]string, error)) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationDeleteTimeout)
	defer cancel()
	removal := s.beginConversationRemoval(ctx, ids)
	deleted, err := remove(ctx)
	removal.end(deleted)
	return deleted, err
}

// conversationRemoval is a delete that beginConversationRemoval prepared;
// end finishes it.
type conversationRemoval struct {
	s   *Server
	ids []string
}

// beginConversationRemoval stops everything running or about to run in ids,
// the caller's own conversations, which it is about to delete (see the order
// above), and waits for the stopped turns to finish. The caller must call end
// once the delete is done, whether or not it succeeded.
func (s *Server) beginConversationRemoval(ctx context.Context, ids []string) *conversationRemoval {
	seen := make(map[string]bool, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	s.inflightMu.Lock()
	if s.removing == nil {
		s.removing = make(map[string]int)
	}
	for _, id := range unique {
		s.removing[id]++
	}
	s.inflightMu.Unlock()

	type stoppedTurn struct {
		convID string
		token  uint64
	}
	var stopped []stoppedTurn
	for _, id := range unique {
		if entry, running := s.beginOwnerStop(ctx, id, "delete"); running {
			stopped = append(stopped, stoppedTurn{id, entry.token})
		}
	}
	deadline := time.Now().Add(conversationRemovalWait)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for _, t := range stopped {
		for !s.turnFinished(t.convID, t.token) {
			if !time.Now().Before(deadline) {
				logging.From(ctx).Warn("delete: a stopped turn has not finished; deleting its chat anyway", "conv_id", safe.LogSafe(t.convID))
				break
			}
			<-tick.C
		}
	}
	return &conversationRemoval{s: s, ids: unique}
}

// end finishes the delete: deleted names the conversations the store deleted
// (none when it failed). Their removal epoch moves before the mark is
// released, in the same inflightMu section, so no turn admitted before the
// delete registers in one of them afterwards. Then the Stop's drain hold ends.
func (r *conversationRemoval) end(deleted []string) {
	s := r.s
	s.inflightMu.Lock()
	if len(deleted) > 0 && s.removalEpochs == nil {
		s.removalEpochs = make(map[string]uint64)
	}
	for _, id := range deleted {
		s.removalEpochs[id]++
	}
	for _, id := range r.ids {
		if s.removing[id] <= 1 {
			delete(s.removing, id)
		} else {
			s.removing[id]--
		}
	}
	s.inflightMu.Unlock()
	for _, id := range r.ids {
		s.endStopSweep(id)
	}
}

// beginOwnerStop is the owner's Stop (scope all) up to its end: the turn
// running in convID is cancelled, then its queued inputs and auto-submits,
// and the queue drain stays held off until the caller's endStopSweep. It
// returns the turn it cancelled (running false when none was). what names the
// caller in its log lines.
func (s *Server) beginOwnerStop(ctx context.Context, convID, what string) (entry inflightEntry, running bool) {
	epoch, entry, running := s.beginStopSweep(convID)
	if running {
		entry.cancel()
	}
	qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer qcancel()
	if n, err := s.store.CancelQueuedInputs(qctx, "", convID, epoch); err != nil {
		logging.From(ctx).Error(what+": cancel queued inputs failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	} else if n > 0 {
		s.emitQueueUpdate(qctx, "", convID)
	}
	if err := s.cancelConversationAutoSubmitsErr(qctx, convID); err != nil {
		logging.From(ctx).Error(what+": cancel auto-submits failed", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	}
	return entry, running
}

// turnFinished reports whether the turn registered for convID under token
// has finished all its writes: finishTurn marks it only after the buffer's
// persister has drained, which the buffer's seal alone (IsRunning) does not
// wait for. A turn no longer in the registry, or replaced, has finished too.
func (s *Server) turnFinished(convID string, token uint64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	cur, ok := s.inflight[convID]
	return !ok || cur.token != token || !cur.finishedAt.IsZero()
}

// removedForTurnLocked reports whether a turn must not register in convID
// because its owner is deleting it, or because it was deleted after the
// submission (steer) was admitted. The caller holds inflightMu.
func (s *Server) removedForTurnLocked(convID string, steer *steerMailbox) bool {
	if s.removing[convID] > 0 {
		return true
	}
	return steer != nil && steer.ownerChecked && s.removalEpochs[convID] != steer.removalEpoch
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

// removedForTurn is removedForTurnLocked, taking inflightMu.
func (s *Server) removedForTurn(convID string, steer *steerMailbox) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removedForTurnLocked(convID, steer)
}

// currentRemovalEpoch returns how many times this process has deleted convID
// (an ID can come back: a create retried with the same client_request_id
// after a hard delete makes the chat again).
func (s *Server) currentRemovalEpoch(convID string) uint64 {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	return s.removalEpochs[convID]
}
