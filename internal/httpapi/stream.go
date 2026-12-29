// SSE stream reattach + inflight probe for a conversation's running (or
// recently finished) turn: GET /conversations/{id}/stream and
// /conversations/{id}/inflight, with the DB-fallback replay used when the
// in-memory buffer is gone. Split out of server.go (#1127); the buffer itself
// lives in turn_buffer.go.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// handleStream reattaches an SSE client to an in-flight (or recently
// finished) turn's event buffer. Query param turn_id, if present, must
// match the buffer's turn to guard against stale client retries racing
// a superseding turn. Last-Event-ID tells us how much the client has
// already processed.
//
// Fallback order when the in-memory buffer is gone (evicted after TTL
// or wiped by a restart):
//  1. If the query carries an explicit turn_id we know about in the
//     `turns` table, replay from turn_events.
//  2. Otherwise 204 — client should reload the DB-backed history.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request, convID string) {
	user := userFromCtx(r.Context())
	epoch := s.currentMultiplayerEpoch(convID)
	conv, ok := s.conversationOr404(w, r, user, convID, true, "conversation not found")
	if !ok {
		return
	}
	var allowCheck func() bool
	if conv.UserEmail != "" && !pgtext.SameEmail(user, conv.UserEmail) {
		allowCheck = func() bool {
			if s.currentMultiplayerEpoch(convID) == epoch {
				return true
			}
			c, cerr := s.store.GetMultiplayerConversation(r.Context(), user, convID)
			return cerr == nil && c != nil
		}
	}

	lastEventID := parseLastEventID(r)
	requestedTurnID := r.URL.Query().Get("turn_id")
	// Client's declared SSE capabilities (#194); nil = no filter (full stream).
	// Applied to both the live-buffer reattach and the DB-fallback replay below.
	caps := parseClientCapabilities(r.Header.Get(clientCapabilitiesHeaderName))

	entry, ok := s.getInflight(convID)
	// If the client is asking about a different (older) turn than the one
	// we currently have buffered, fall through to the DB lookup below.
	if ok && entry.buf != nil && (requestedTurnID == "" || requestedTurnID == entry.turnID) {
		metrics.RecordSSEReconnect("within_buffer")
		if err := entry.buf.AttachForViewerChecked(r.Context(), lastEventID, w, caps, user, conv.UserEmail, allowCheck); err != nil && !errors.Is(err, context.Canceled) {
			logging.From(r.Context()).Error("stream Attach failed", "user", user, "conv_id", convID, "err", err)
		}
		return
	}

	// DB fallback. Needs an explicit turn_id so we know which row to
	// look up — without one, the client should just reload history.
	if requestedTurnID == "" {
		metrics.RecordSSEReconnect("no_content")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if allowCheck != nil && !allowCheck() {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	// Conversation scope is in the query (#1112). The equality check
	// below stays as defense in depth.
	turn, err := s.store.LookupTurnInConversation(r.Context(), requestedTurnID, convID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	if turn == nil || turn.ConversationID != convID {
		metrics.RecordSSEReconnect("no_content")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	events, err := s.store.LoadTurnEvents(r.Context(), requestedTurnID, lastEventID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	// The in-memory buffer is gone (evicted after TTL, or wiped by a restart). If
	// the turn already finished, the DB has the full event log including the
	// terminal frame; tag this as buffer_expired and send a synthetic notice so
	// the UI shows an inline "turn completed, refresh" rather than a blank stream.
	// If it's still running, this is a best-effort frozen replay (no live channel).
	outcome := "db_fallback"
	if turn.FinishedAt.Valid {
		outcome = "buffer_expired"
	}
	metrics.RecordSSEReconnect(outcome)
	if err := replayEventsFromDB(w, events, caps, user, conv.UserEmail); err != nil && !errors.Is(err, context.Canceled) {
		logging.From(r.Context()).Error("DB replay failed", "user", user, "conv_id", convID, "turn_id", requestedTurnID, "err", err)
		return
	}
	if outcome == "buffer_expired" {
		writeBufferExpiredFrame(w, requestedTurnID)
	}
}

// writeBufferExpiredFrame emits a synthetic terminal SSE frame telling the
// client the live buffer is gone but the turn finished — the UI can link to the
// transcript via turn_id rather than showing a silently-blank turn. Best-effort:
// flush errors (client already gone) are ignored.
func writeBufferExpiredFrame(w http.ResponseWriter, turnID string) {
	payload, _ := json.Marshal(map[string]any{
		"type":    "buffer_expired",
		"message": "Turn completed. Refresh to see the final result.",
		"turn_id": turnID,
	})
	_, _ = fmt.Fprintf(w, "event: buffer_expired\ndata: %s\n\n", payload)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// replayEventsFromDB writes a slice of persisted events as SSE frames
// using the same framing the live buffer uses. Sets the SSE headers
// + flushes per event. caps filters the replay by the client's declared
// SSE capabilities (#194), matching the live Attach path; nil = no filter.
func replayEventsFromDB(w http.ResponseWriter, events []store.TurnEvent, caps map[SSECapability]bool, viewerEmail, convOwnerEmail string) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("response writer does not support flushing")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	setSupportedCapabilitiesHeader(w)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	_ = writeCapabilitiesFrame(w, flusher)
	// The replayed events that came before each one, for a shown card's input
	// (sanitizeTurnEventForViewerWithCards).
	seen := make([]bufferedEvent, 0, len(events))
	for _, e := range events {
		before := seen
		seen = append(seen, bufferedEvent{ID: e.EventID, Name: e.Name, Data: e.Data})
		if !shouldEmit(caps, e.Name) {
			continue
		}
		sanitizedData, keep := sanitizeTurnEventForViewerWithCards(e.Name, e.Data, viewerEmail, convOwnerEmail, func(callID string) (string, bool) {
			return showUICallInput(before, callID, e.EventID)
		})
		if !keep {
			continue
		}
		if err := writeSSEFrame(w, flusher, bufferedEvent{
			ID:   e.EventID,
			Name: e.Name,
			Data: sanitizedData,
		}); err != nil {
			return err
		}
	}
	return nil
}

// handleInflight is a cheap JSON probe the client calls on mount /
// visibilitychange / online to decide whether to open a reattach
// stream. Returns {inflight, turn_id?, last_event_id?, submission_id?,
// prompt_id?, reply_stored?, history_mark, open_cards}.
//
// The turn fields come from this process's memory: a finished turn is gone
// from them after bufferRetainTTL, and at once after a restart. history_mark
// (store.HistoryMark) and open_cards (store.OpenCards) are read from the
// database, so a client that holds the chat can tell that a turn ran, was
// deleted, or a card was settled elsewhere, however long ago. They are left
// out when the read fails, which a client reads as no evidence.
//
// submission_id names the POST /chat submission this turn was started for
// (#1592). It is what lets a client that never received its acknowledgement
// decide whether the running turn is the one the server started FOR IT — the
// turn id cannot, because a client in that position has no earlier id to
// compare against. Omitted when the turn carries none, so "absent" reads as
// no evidence rather than as "not yours".
//
// prompt_id is the message row the turn's prompt is stored as (left out until
// it is), and reply_stored is true once the rest of its rows are stored. A turn
// reads as inflight until its post-turn work is done, well after its reply is
// stored, so a client that has just loaded that reply knows by these two not
// to replay the turn beside it. A row under the prompt does not say so: the
// outcome of an answered card and a notice are stored while the turn runs.
func (s *Server) handleInflight(w http.ResponseWriter, r *http.Request, convID string) {
	user := userFromCtx(r.Context())
	if _, ok := s.conversationOr404(w, r, user, convID, true, "conversation not found"); !ok {
		return
	}

	probe := map[string]any{"inflight": false}
	if entry, ok := s.getInflight(convID); ok && entry.buf != nil {
		probe["inflight"] = entry.IsRunning()
		probe["turn_id"] = entry.turnID
		probe["last_event_id"] = entry.buf.HighestID()
		if entry.submissionID != "" {
			probe["submission_id"] = entry.submissionID
		}
		if row := entry.buf.promptRow.Load(); row > 0 {
			probe["prompt_id"] = row
		}
		if entry.buf.replyStored.Load() {
			probe["reply_stored"] = true
		}
	}
	s.addStoredMarks(r.Context(), probe, user, convID)
	writeJSON(w, r, probe)
}

// addStoredMarks puts history_mark and open_cards on an /inflight answer. The
// probe's first job is the running turn, so a failed read here costs only
// these two keys.
func (s *Server) addStoredMarks(ctx context.Context, probe map[string]any, user, convID string) {
	mark, err := s.store.HistoryMark(ctx, convID)
	if err == nil {
		var cards store.OpenCards
		if cards, err = s.store.ListOpenCards(ctx, user, convID); err == nil {
			probe["history_mark"] = mark
			probe["open_cards"] = cards
			return
		}
	}
	if ctx.Err() == nil {
		logging.From(ctx).Warn("inflight: stored marks not read", "conv_id", safe.LogSafe(convID), "err", safe.LogSafe(err.Error()))
	}
}

// runningTurn is one row of GET /conversations/inflight.
type runningTurn struct {
	ID string `json:"id"`
	// StartedBy is whose turn it is (the turn's sender); omitted for a turn
	// with no sender, such as a webhook's.
	StartedBy string `json:"started_by,omitempty"`
}

// handleRunningTurns answers GET /conversations/inflight: which of the
// caller's OWN conversations have a turn running now, and whose turn each is.
//
// The owner's confirmations need it. Deleting a chat stops whatever turn is
// running in it, and every way the owner ends a Multiplayer participant's
// access (archive, stop sharing, moving the chat) also stops a turn that
// participant started (enforceMultiplayerRevocation). One read answers a
// confirmation of any size (a bulk delete of hundreds of chats included),
// and covers a turn the browser is not following: one started on another
// device, or by a participant. Only chats the caller owns are listed, so it
// says nothing about a chat the caller only takes part in; the owner already
// sees each participant's messages, so started_by tells them nothing new.
func (s *Server) handleRunningTurns(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	startedBy := map[string]string{}
	s.inflightMu.Lock()
	for id, e := range s.inflight {
		if !e.IsRunning() {
			continue
		}
		sender := ""
		if e.steer != nil {
			sender = e.steer.user
		}
		startedBy[id] = sender
	}
	s.inflightMu.Unlock()

	out := []runningTurn{}
	if len(startedBy) > 0 {
		ids := make([]string, 0, len(startedBy))
		for id := range startedBy {
			ids = append(ids, id)
		}
		owned, err := s.store.OwnedConversationIDs(r.Context(), user, ids)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		slices.Sort(owned)
		for _, id := range owned {
			out = append(out, runningTurn{ID: id, StartedBy: startedBy[id]})
		}
	}
	writeJSON(w, r, map[string]any{"conversations": out})
}

// parseLastEventID extracts the `Last-Event-ID` header, falling back
// to the `last_event_id` query param. Returns 0 for missing/invalid
// values — the caller will replay from the beginning.
func parseLastEventID(r *http.Request) uint64 {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("last_event_id")
	}
	if raw == "" {
		return 0
	}
	// strconv, not Sscanf("%d"): Sscanf accepted trailing garbage ("12abc" →
	// 12) and so resumed a client from an id it never really sent. Anything
	// but a clean unsigned integer falls back to 0 — a full replay, which is
	// always safe (the buffer dedups nothing the client already has, it just
	// re-sends) — rather than a guessed resume point.
	//
	// Width 63, not 64, and that is load-bearing rather than fussy: this value
	// is client-supplied and reaches store.LoadTurnEvents, which passes it to
	// Postgres as int64(afterEventID). At 64 bits an id above MaxInt64 wraps
	// NEGATIVE there, and `WHERE event_id > -1` matches every row — a client
	// could turn a resume into a full replay by sending one large number.
	// Refusing it here keeps the conversion provably in range for every value
	// that gets past this point, and an id that large is nonsense anyway:
	// event ids are small monotonic per-turn counters.
	id, err := strconv.ParseUint(raw, 10, 63)
	if err != nil {
		return 0
	}
	return id
}
