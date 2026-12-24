package httpapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/store"
)

// The running turn's live snapshot and the "finish with what you have" action
// (docs/LIVE-TURN-BAR.md).

// emitProgress keeps payload as the turn's newest progress snapshot and sends
// it to the live subscribers. Snapshots replace each other, so none is appended
// to the event log or persisted: a long turn makes hundreds, and only the last
// one means anything to a viewer who joins later (AttachForViewerChecked).
func (b *turnBuffer) emitProgress(payload any) {
	m, ok := payload.(map[string]any)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.progress = maps.Clone(m)
	b.broadcastProgressLocked()
}

// progressFrameLocked is the snapshot as a viewer should see it now: the
// engine's counters with the turn's clock and finish state, which the buffer
// owns. ok is false when there is nothing to show: no snapshot yet, or the turn
// has ended and its terminal frame carries the final numbers. Caller holds b.mu.
func (b *turnBuffer) progressFrameLocked() (bufferedEvent, bool) {
	finishing := b.finish.Requested()
	if b.closed || b.ended || (b.progress == nil && !finishing) {
		return bufferedEvent{}, false
	}
	m := maps.Clone(b.progress)
	if m == nil {
		m = map[string]any{}
	}
	m["started_at"] = b.startedAt.UnixMilli()
	m["elapsed_ms"] = time.Since(b.startedAt).Milliseconds()
	m["finishing"] = finishing
	// What a turn spends is its sender's to see, like its working trace
	// (sanitizeTurnEventForViewer).
	if _, stamped := m["user_email"]; !stamped && b.sender != "" {
		m["user_email"] = b.sender
	}
	data, err := json.Marshal(m)
	if err != nil {
		return bufferedEvent{}, false
	}
	return bufferedEvent{Name: agentcore.EventTurnProgress, Data: data, Transient: true}, true
}

// broadcastProgressLocked sends the current snapshot to every live subscriber.
// One whose channel is full simply misses it: the next replaces it, and
// dropping the viewer over a disposable frame would cost them real events.
// Caller holds b.mu.
func (b *turnBuffer) broadcastProgressLocked() {
	ev, ok := b.progressFrameLocked()
	if !ok {
		return
	}
	for _, ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

// requestFinish asks the turn to finish with what it has, and reports whether
// it is asked (now or already). false: the turn has ended, so there is nothing
// to ask. Decided under the lock the terminal frame takes, so a request is
// never accepted after the turn's end was announced.
func (b *turnBuffer) requestFinish() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.ended {
		return false
	}
	if b.finish.Request() {
		b.broadcastProgressLocked()
	}
	return true
}

// handleConversationFinish serves POST /conversations/{id}/finish: the running
// turn dispatches no further tool call and answers from what it has gathered.
// Nothing is cancelled, and queued messages run afterwards as usual.
//
// Authorized as Stop is: the conversation's owner, or the sender of the running
// turn. `turn_id` (optional) names the turn the caller is looking at, so a click
// that arrives late cannot cut short the next one. Asking twice is the same as
// asking once; 409 when that turn, or any turn, is not running.
func (s *Server) handleConversationFinish(w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation) {
	var body struct {
		TurnID string `json:"turn_id"`
	}
	if r.Body != nil {
		// An empty or malformed body names no turn, as for /cancel.
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	turnID := strings.TrimSpace(body.TurnID)
	entry, ok := s.getInflight(id)
	if !ok || !entry.stoppable() || entry.buf == nil || (turnID != "" && entry.turnID != turnID) {
		http.Error(w, "this turn is no longer running", http.StatusConflict)
		return
	}
	isOwner := conv == nil || conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user)
	isSender := entry.steer != nil && pgtext.SameEmail(entry.steer.user, user)
	if !isOwner && !isSender {
		http.Error(w, "only the conversation owner or the active turn's sender can finish this turn", http.StatusForbidden)
		return
	}
	if !entry.buf.requestFinish() {
		http.Error(w, "this turn is no longer running", http.StatusConflict)
		return
	}
	logging.From(r.Context()).Info("turn asked to finish with what it has", "conv_id", id, "turn_id", entry.turnID)
	writeJSON(w, r, map[string]any{"finishing": true, "turn_id": entry.turnID})
}
