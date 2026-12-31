package httpapi

// Driver-side durable turn journal (#798). agentcore calls the TurnJournal
// seam from inside the tool wrappers; this implementation persists each
// record to the chat store with a short bounded retry. After a write is
// exhausted the writer is DEGRADED: every subsequent intent fails (agentcore
// refuses dispatch — no side effect without a durable record) and the
// terminal-commit closure fails the turn's success instead of advertising a
// completed answer whose evidence never persisted.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// journalWriteTimeout bounds one journal INSERT (its own context: the write
// must survive a Stop-cancelled turnCtx — a cancelled turn still owes its
// journal record for whatever already dispatched).
const journalWriteTimeout = 5 * time.Second

// journalWriteAttempts is the bounded retry for one record. Tool calls are
// 100ms+ operations; two quick retries absorb a Postgres hiccup without
// stalling the loop on a real outage.
const journalWriteAttempts = 3

type turnJournalWriter struct {
	store    chatStore
	turnID   string
	mu       sync.Mutex // serializes seq assignment under parallel tool goroutines
	seq      int64
	degraded atomic.Bool
}

func newTurnJournalWriter(st chatStore, turnID string) *turnJournalWriter {
	return &turnJournalWriter{store: st, turnID: turnID}
}

// write assigns the next seq and inserts with bounded retry. Gap-free seq is
// guaranteed by holding mu across assignment AND insert — pairing is by
// call_id, so cross-call interleaving order doesn't matter, only uniqueness.
func (w *turnJournalWriter) write(kind, callID, toolName, content string, isErr bool) error {
	if w.degraded.Load() {
		return fmt.Errorf("turn journal degraded: an earlier journal write failed")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	row := store.TurnJournalRow{
		TurnID: w.turnID, Seq: w.seq, Kind: kind, CallID: callID,
		ToolName: toolName, Content: content, IsErr: isErr,
		CreatedAt: time.Now().Unix(),
	}
	var err error
	for attempt := 1; attempt <= journalWriteAttempts; attempt++ {
		wctx, cancel := context.WithTimeout(context.Background(), journalWriteTimeout)
		err = w.store.InsertTurnJournal(wctx, row)
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
	}
	w.degraded.Store(true)
	logging.From(detachedCtx("", "", w.turnID)).Warn("turn journal degraded", "kind", kind, "tool", toolName, "err", err)
	return err
}

// ToolIntent implements agentcore.TurnJournal: durable before dispatch.
func (w *turnJournalWriter) ToolIntent(_ context.Context, callID, toolName, inputJSON string) error {
	return w.write(store.TurnJournalIntent, callID, toolName, inputJSON, false)
}

// ToolOutcome implements agentcore.TurnJournal: the governed model-visible
// bytes, durable before the next provider step. agentcore ignores the error
// (the side effect already happened); the degraded flag does the enforcement.
func (w *turnJournalWriter) ToolOutcome(_ context.Context, callID, toolName, governedText string, isErr bool) error {
	return w.write(store.TurnJournalResult, callID, toolName, governedText, isErr)
}

// Degraded reports whether any journal write was lost. The terminal-commit
// closure consults it: a turn whose journal is incomplete must not advertise
// success (its canonical history could not be trusted as complete evidence).
func (w *turnJournalWriter) Degraded() bool { return w.degraded.Load() }

// turnCommits is the #798 commit pair runTurnAsync hands the engine, plus the
// row ids the commits captured for the history.persisted dbId backfill. Every
// write uses a fresh context — turnCtx is already dead on Stop, and a
// cancelled turn still owes its partial history.
type turnCommits struct {
	store   chatStore
	convID  string
	turnID  string
	journal *turnJournalWriter

	// onUserCommitted, when set, is told the user row's id as soon as
	// commitUser stores it (runTurnAsync emits it as history.persisted), so a
	// client knows the prompt is stored, and which row it is, even when the
	// turn fails before its terminal commit: Edit and Retry name that row to
	// delete it (store.TruncateUserTurn).
	onUserCommitted func(id int64)

	// onTerminalCommitted, when set, is told that the rest of the turn's rows
	// are stored, however the turn ended. A turn that stored nothing after its
	// prompt never says so.
	onTerminalCommitted func()

	mu      sync.Mutex
	userID  int64
	ids     []int64
	entries []agent.HistoryEntry // what ids are the rows of
}

// commitUser durably persists the user entry BEFORE the first provider call
// (TurnInput.CommitUser).
func (c *turnCommits) commitUser(ctx context.Context, entry agent.HistoryEntry) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	id, err := c.store.CommitUserMessage(cctx, c.convID, c.turnID, entry)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.userID = id
	c.mu.Unlock()
	if c.onUserCommitted != nil {
		c.onUserCommitted(id)
	}
	return nil
}

func (c *turnCommits) hasCommittedUser() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userID > 0
}

// errJournalIncomplete: the journal lost a write, so it cannot say what ran.
var errJournalIncomplete = errors.New("the turn journal lost a write; refusing to record success for an incompletely journaled turn")

// commitTerminal transactionally projects the turn's transcript before the
// terminal event is advertised (TurnInput.CommitTerminal). A degraded journal
// refuses success outright: the turn's side-effect record is incomplete.
func (c *turnCommits) commitTerminal(entries []agent.HistoryEntry, _ bool) error {
	if c.journal.Degraded() {
		return errJournalIncomplete
	}
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var ids []int64
		ids, err = c.store.CommitTurnHistory(cctx, c.convID, c.turnID, entries)
		cancel()
		if err == nil {
			c.mu.Lock()
			c.ids, c.entries = ids, entries
			c.mu.Unlock()
			c.terminalCommitted()
			// Steered inputs became canonical with this commit (#785): settle
			// their queue rows now, so injected-but-uncommitted rows keep
			// their durable next-turn fallback on crash. Fresh context — the
			// commit's cctx was just cancelled.
			qctx, qcancel := context.WithTimeout(detachedCtx("", c.convID, c.turnID), 5*time.Second)
			if cerr := c.store.CompleteInjectedInputs(qctx, c.turnID); cerr != nil {
				logging.From(qctx).Error("complete injected inputs failed", "turn_id", safe.LogSafe(c.turnID), "err", cerr)
			}
			qcancel()
			return nil
		}
		if errors.Is(err, store.ErrTurnHistoryCommitted) {
			// A retry after an ambiguous commit outcome: the projection landed,
			// and the store names its rows.
			if len(ids) == len(entries) {
				c.mu.Lock()
				c.ids, c.entries = ids, entries
				c.mu.Unlock()
			}
			c.terminalCommitted()
			// The injected queue rows still need settling — SettleTurnInputs
			// skips them (history IS committed), so without this they stay
			// 'injected' in every queue snapshot until the next boot recovery.
			qctx, qcancel := context.WithTimeout(detachedCtx("", c.convID, c.turnID), 5*time.Second)
			if cerr := c.store.CompleteInjectedInputs(qctx, c.turnID); cerr != nil {
				logging.From(qctx).Error("complete injected inputs failed", "turn_id", safe.LogSafe(c.turnID), "err", cerr)
			}
			qcancel()
			return nil
		}
		time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
	}
	return err
}

// terminalCommitted says the turn's rows are stored, the moment they are: a
// failure to settle its queue rows after that does not take them back.
func (c *turnCommits) terminalCommitted() {
	if c.onTerminalCommitted != nil {
		c.onTerminalCommitted()
	}
}

// persisted returns the captured row ids (user entry id, terminal ids).
func (c *turnCommits) persisted() (int64, []int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userID, c.ids
}

// lastID is the newest row the turn stored: the reply's last, or the prompt's
// when a retried commit could not read the reply's back.
func (c *turnCommits) lastID() int64 {
	userID, ids := c.persisted()
	last := userID
	for _, id := range ids {
		last = max(last, id)
	}
	return last
}

// failedTurnEntries is the history.persisted payload of a turn that failed
// after its terminal commit stored rows (commitPartialSideEffects), nil when
// it stored none: such a turn returns no NewHistory to pair the ids with.
func (c *turnCommits) failedTurnEntries() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userID == 0 || len(c.ids) == 0 {
		return nil
	}
	return append([]map[string]any{{"id": c.userID, "role": "user"}}, historyPersistedEntries(c.entries, c.ids)...)
}
