package httpapi

// Regression tests for the #785 queue hardening pass: the pending depth cap,
// the strict Stop-epoch comparison, rune-safe previews, and injected-row
// settlement on the ambiguous-commit replay branch.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// The depth cap bounds unattended LLM spend: once maxPendingInputs rows are
// queued, a fresh submission is refused (429) while an idempotent replay of an
// already-accepted input still answers 200.
func TestQueue_DepthCapRejectsOverflowButAllowsReplay(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "cap@x.com")
	const user = "cap@x.com"
	conv, err := s.store.CreateConversation(t.Context(), user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	eng := &gatedEngine{started: make(chan struct{}, 1), release: make(chan struct{}, 1)}
	s.agent = eng

	go postChatJSON(t, s, user, map[string]any{"message": "long turn", "conversation_id": conv.ID})
	<-eng.started

	for i := 0; i < maxPendingInputs; i++ {
		w := postChatJSON(t, s, user, map[string]any{
			"message": fmt.Sprintf("queued %d", i), "conversation_id": conv.ID,
			"input_id": fmt.Sprintf("cap-%d", i),
		})
		if w.Code != http.StatusAccepted {
			t.Fatalf("submission %d: status=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	// One over the cap: refused, and no row is created.
	w := postChatJSON(t, s, user, map[string]any{
		"message": "one too many", "conversation_id": conv.ID, "input_id": "cap-overflow",
	})
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-cap submission: status=%d, want 429: %s", w.Code, w.Body.String())
	}
	// Idempotent replay of an accepted input still succeeds at the cap.
	w = postChatJSON(t, s, user, map[string]any{
		"message": "queued 0", "conversation_id": conv.ID, "input_id": "cap-0",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("replay at cap: status=%d, want 200: %s", w.Code, w.Body.String())
	}
	if n, err := s.store.CountPendingInputs(context.Background(), conv.ID); err != nil || n != maxPendingInputs {
		t.Fatalf("pending rows = %d (err=%v), want %d", n, err, maxPendingInputs)
	}

	eng.release <- struct{}{}
}

// The Stop gate compares the row's acceptance sequence against the counter
// value the Stop recorded when it began (#1477): a row accepted before the
// Stop (sequence at or below the boundary) is refused, a row accepted after it
// runs, and the generation it carries is the one the Stop bumped, so a further
// Stop refuses it at registration.
func TestQueue_StopGateIsExact(t *testing.T) {
	t.Parallel()

	st := &fakeChatStore{}
	s := &Server{store: st}
	if gen, stopped := s.stopGateForRow("conv-1", "u@x.com", 1); stopped || gen.conv != 0 {
		t.Fatalf("never-stopped conversation gated: gen=%+v stopped=%v", gen, stopped)
	}
	// Two rows accepted before the Stop, none after.
	st.acceptedSeq.Store(2)
	epoch, _, running := s.beginStopSweep("conv-1")
	defer s.endStopSweep("conv-1")
	if running {
		t.Fatal("no turn was running")
	}
	if epoch != 2 {
		t.Fatalf("Stop boundary = %d, want the counter's value 2", epoch)
	}
	if _, stopped := s.stopGateForRow("conv-1", "u@x.com", epoch-1); !stopped {
		t.Fatal("row accepted before the Stop was not gated")
	}
	if _, stopped := s.stopGateForRow("conv-1", "u@x.com", epoch); !stopped {
		t.Fatal("last row accepted before the Stop was not gated")
	}
	gen, stopped := s.stopGateForRow("conv-1", "u@x.com", epoch+1)
	if stopped {
		t.Fatal("row accepted after the Stop was gated — a 202-acknowledged post-Stop input would be silently cancelled")
	}
	if gen.conv != 1 {
		t.Fatalf("post-Stop row carries generation %d, want the Stop's generation 1", gen.conv)
	}
	if _, stopped := s.stopGateForRow("conv-2", "u@x.com", epoch); stopped {
		t.Fatal("un-stopped conversation was gated")
	}
	// A second Stop moves the generation: the row decided above is pre-Stop
	// with respect to it and registerTurnGated must refuse it.
	s.beginStopSweep("conv-1")
	defer s.endStopSweep("conv-1")
	if _, _, _, ok, swept := s.registerTurnGated("conv-1", func() {}, nil, &queuedLaunch{rowID: "r", claimTurnID: "c", sweepGen: gen}, ""); ok || !swept {
		t.Fatalf("registration after a later Stop: ok=%v swept=%v, want refused as swept", ok, swept)
	}
}

// A participant's own Stop gates only that participant's inputs, by the same
// exact comparison: their rows accepted before it are refused and the rest of
// theirs carry its generation, so a further Stop of theirs refuses them at
// registration. Another sender's rows, and the conversation's own Stop
// generation, are untouched by it.
func TestQueue_ParticipantStopGateIsExact(t *testing.T) {
	t.Parallel()

	st := &fakeChatStore{}
	s := &Server{store: st, inflight: make(map[string]inflightEntry)}
	st.acceptedSeq.Store(2)
	epoch, _, running, preparing := s.beginParticipantStopSweep("conv-1", "bob@x.com")
	if running || preparing {
		t.Fatalf("running=%v preparing=%v, want nothing of the participant's under way", running, preparing)
	}
	if !s.stopSweepPending("conv-1") {
		t.Fatal("a participant's Stop does not hold the drain off while it sweeps")
	}
	s.endStopSweep("conv-1")
	if epoch != 2 {
		t.Fatalf("Stop boundary = %d, want the counter's value 2", epoch)
	}
	// Any spelling of the participant's address is the same account.
	if _, stopped := s.stopGateForRow("conv-1", "Bob@X.com", epoch); !stopped {
		t.Fatal("the participant's row accepted before their Stop was not gated")
	}
	aliceGen, stopped := s.stopGateForRow("conv-1", "alice@x.com", epoch)
	if stopped {
		t.Fatal("another sender's row was gated by a participant's Stop")
	}
	if aliceGen.conv != 0 || aliceGen.senderGen != 0 {
		t.Fatalf("another sender's row carries %+v, want no Stop generation moved", aliceGen)
	}
	bobGen, stopped := s.stopGateForRow("conv-1", "bob@x.com", epoch+1)
	if stopped {
		t.Fatal("the participant's row accepted after their Stop was gated")
	}
	if bobGen.conv != 0 || bobGen.senderGen != 1 {
		t.Fatalf("participant's post-Stop row carries %+v, want conv 0 and their generation 1", bobGen)
	}
	// A further Stop by the participant refuses their decided launch, and
	// only theirs, and counts the launches of theirs being prepared.
	_, bobPrep := s.beginTurnPrep("conv-1", "bob@x.com")
	_, alicePrep := s.beginTurnPrep("conv-1", "alice@x.com")
	defer s.endTurnPrep(alicePrep)
	if _, _, _, preparing := s.beginParticipantStopSweep("conv-1", "BOB@x.com"); !preparing {
		t.Fatal("the participant's Stop did not count their launch being prepared")
	}
	defer s.endStopSweep("conv-1")
	s.endTurnPrep(bobPrep)
	s.endTurnPrep(bobPrep) // idempotent
	if _, _, _, preparing := s.beginParticipantStopSweep("conv-1", "bob@x.com"); preparing {
		t.Fatal("a launch that ended is still counted, or another sender's launch counted as the participant's")
	}
	defer s.endStopSweep("conv-1")
	if _, _, _, ok, swept := s.registerTurnGated("conv-1", func() {}, nil, &queuedLaunch{rowID: "r", claimTurnID: "c", sweepGen: bobGen}, ""); ok || !swept {
		t.Fatalf("participant's launch after their later Stop: ok=%v swept=%v, want refused as swept", ok, swept)
	}
	if _, _, _, ok, swept := s.registerTurnGated("conv-1", func() {}, nil, &queuedLaunch{rowID: "r2", claimTurnID: "c2", sweepGen: aliceGen}, ""); !ok || swept {
		t.Fatalf("another sender's launch after a participant's Stop: ok=%v swept=%v, want registered", ok, swept)
	}
}

// message_preview must clamp on a rune boundary — a raw byte slice of a
// multi-byte message emits invalid UTF-8 into every queue snapshot.
func TestQueueItemsPayloadRuneSafePreview(t *testing.T) {
	t.Parallel()

	items := []store.InputQueueRow{{ID: "i1", Message: strings.Repeat("中", 60)}} // 180 bytes; byte 160 splits a rune
	payload := queueItemsPayload(items)
	preview, _ := payload[0]["message_preview"].(string)
	if !utf8.ValidString(preview) {
		t.Fatalf("preview is not valid UTF-8: %q", preview)
	}
	if !strings.HasSuffix(preview, "…") {
		t.Fatalf("long message was not truncated: %q", preview)
	}
}

// An ambiguous-commit retry (ErrTurnHistoryCommitted) must still settle the
// turn's injected steer rows: SettleTurnInputs skips them (history IS
// committed), so without the replay branch completing them they stay
// 'injected' in every queue snapshot until the next boot recovery.
func TestQueue_ReplayCommitCompletesInjectedRows(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	seedUsers(t, s, "replay@x.com")
	ctx := context.Background()
	const user = "replay@x.com"
	conv, err := s.store.CreateConversation(ctx, user, "q", "victoria", "openrouter/auto", false)
	if err != nil {
		t.Fatal(err)
	}
	const turnID = "turn-replay"
	if err := s.store.CreateTurn(ctx, turnID, conv.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	row, _, err := s.store.EnqueueInput(ctx, store.InputQueueRow{
		ID: "steer-1", ConversationID: conv.ID, UserEmail: user,
		ClientInputID: "cli-steer-1", Message: "steer me", Attachments: "[]", Mode: store.InputModeSteer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.store.MarkInputInjected(ctx, row.ID, turnID); err != nil || !ok {
		t.Fatalf("MarkInputInjected: ok=%v err=%v", ok, err)
	}

	entries := []agent.HistoryEntry{{Role: "assistant", Type: "text", Content: []byte(`{"text":"a"}`)}}
	// Project the history directly — the "ambiguous outcome" where the commit
	// landed but the driver never saw the success (crash/timeout between the
	// DB commit and the response).
	stored, err := s.store.CommitTurnHistory(ctx, conv.ID, turnID, entries)
	if err != nil {
		t.Fatalf("direct CommitTurnHistory: %v", err)
	}
	// The driver's retry now hits ErrTurnHistoryCommitted — the replay branch.
	commits := &turnCommits{store: s.store, convID: conv.ID, turnID: turnID,
		journal: newTurnJournalWriter(s.store, turnID)}
	if err := commits.commitTerminal(entries, false); err != nil {
		t.Fatalf("replay commitTerminal: %v", err)
	}
	// The replay knows the reply's rows: the Ready mark waits for them, not for
	// the prompt (docs/READY-REPLIES.md).
	if len(stored) != 1 || commits.lastID() != stored[0] {
		t.Fatalf("after the replay the last row is %d, want the reply's %v", commits.lastID(), stored)
	}
	items, err := s.store.ListQueuedInputs(ctx, user, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID == row.ID {
			t.Fatalf("injected row still visible after replay commit (state=%s)", it.State)
		}
	}
}
