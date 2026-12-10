package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
)

func TestAutonomousAcceptanceRoundTrip(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()

	ver, ok, err := s.GetAutonomousAcceptance(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("GetAutonomousAcceptance initial: %v", err)
	}
	if ok || ver != 0 {
		t.Fatalf("initial acceptance = (%d, %v), want (0, false)", ver, ok)
	}

	if err := s.AcceptAutonomousPolicy(ctx, "  Alice@Example.com ", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}

	ver, ok, err = s.GetAutonomousAcceptance(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("GetAutonomousAcceptance after accept: %v", err)
	}
	if !ok || ver != CurrentAutonomousPolicyVersion {
		t.Fatalf("after accept = (%d, %v), want (%d, true)", ver, ok, CurrentAutonomousPolicyVersion)
	}
}

func TestUIAutoSubmitStoreLifecycleAndSingleClaimer(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()

	if err := s.AcceptAutonomousPolicy(ctx, "alice@example.com", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	conv, err := s.CreateConversation(ctx, "alice@example.com", "Auto-submit test", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	row1, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_card_1",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"d1"}`,
		DeadlineMs:     nowMs + 10_000,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs,
		UpdatedAtMs:    nowMs,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit row1: %v", err)
	}
	if row1.RemainingMs <= 0 {
		t.Fatalf("expected positive RemainingMs on pending row, got %d", row1.RemainingMs)
	}

	active, err := s.ListActiveUIAutoSubmits(ctx, conv.ID)
	if err != nil || len(active) != 1 || active[0].ID != row1.ID {
		t.Fatalf("ListActiveUIAutoSubmits = (%v, %v), want [%s]", active, err, row1.ID)
	}

	// Pause transitions pending -> paused and keeps it visible in ListActiveUIAutoSubmits.
	paused, err := s.PauseUIAutoSubmits(ctx, conv.ID, "call_card_1")
	if err != nil || len(paused) != 1 || paused[0].Status != UIAutoSubmitStatusPaused {
		t.Fatalf("PauseUIAutoSubmits = (%v, %v), want paused", paused, err)
	}
	// Sweeping past deadline must NOT enqueue a paused row.
	sweptPaused, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs+20_000, 10, 20)
	if err != nil || len(sweptPaused) != 0 {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits on paused row = (%v, %v), want empty", sweptPaused, err)
	}

	// Create a due pending row and hammer SweepAndEnqueueDueUIAutoSubmits from 8 goroutines:
	// atomic tx + FOR UPDATE SKIP LOCKED must enqueue it exactly once!
	dueRow, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_reused",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"d2"}`,
		DeadlineMs:     nowMs - 100,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs - 10_100,
		UpdatedAtMs:    nowMs - 10_100,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit dueRow: %v", err)
	}

	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		enqueuedIDs []string
		sweepErrors []error
	)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, serr := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs, 10, 20)
			mu.Lock()
			defer mu.Unlock()
			if serr != nil {
				sweepErrors = append(sweepErrors, serr)
				return
			}
			for _, item := range got {
				if item.Enqueued {
					enqueuedIDs = append(enqueuedIDs, item.Row.ID)
				}
			}
		}()
	}
	wg.Wait()
	if len(sweepErrors) > 0 {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits errors: %v", sweepErrors)
	}
	if len(enqueuedIDs) != 1 || enqueuedIDs[0] != dueRow.ID {
		t.Fatalf("concurrent SweepAndEnqueueDueUIAutoSubmits enqueued %v, want [%s]", enqueuedIDs, dueRow.ID)
	}

	// Pausing a row that already fired must return status = "fired", NOT overwrite it to paused.
	pauseAfterFire, err := s.PauseUIAutoSubmits(ctx, conv.ID, "call_reused")
	if err != nil || len(pauseAfterFire) != 1 || pauseAfterFire[0].Status != UIAutoSubmitStatusFired {
		t.Fatalf("PauseUIAutoSubmits on fired row = (%v, %v), want status=fired", pauseAfterFire, err)
	}

	// CancelActiveUIAutoSubmits cancels BOTH paused ("call_card_1") AND any queued autosubmit:* row!
	cancelledRows, cancelledQueued, err := s.CancelActiveUIAutoSubmits(ctx, conv.ID, "")
	if err != nil {
		t.Fatalf("CancelActiveUIAutoSubmits: %v", err)
	}
	if len(cancelledRows) != 2 {
		t.Fatalf("expected both paused call_card_1 and queued-fired call_reused cancelled, got %v", cancelledRows)
	}
	if cancelledQueued != 1 {
		t.Fatalf("expected 1 queued autosubmit row cancelled, got %d", cancelledQueued)
	}
	if remActive, _ := s.ListActiveUIAutoSubmits(ctx, conv.ID); len(remActive) != 0 {
		t.Fatalf("expected 0 active autosubmits after CancelActiveUIAutoSubmits, got %v", remActive)
	}

	// Reusing the SAME call_id ("call_reused") on a later turn must allocate a
	// distinct UUID row.ID and enqueue cleanly without colliding on client_input_id!
	verifyReusedCallIDAndNewerUserActivity(ctx, t, s, conv.ID, dueRow.ID)
}

func verifyReusedCallIDAndNewerUserActivity(ctx context.Context, t *testing.T, s *Store, convID, firstRowID string) {
	t.Helper()
	laterNowMs := time.Now().UnixMilli()
	dueRow2, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: convID,
		UserEmail:      "alice@example.com",
		CallID:         "call_reused",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"d3"}`,
		DeadlineMs:     laterNowMs - 50,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    laterNowMs - 10_050,
		UpdatedAtMs:    laterNowMs - 10_050,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit reused call_id: %v", err)
	}
	if dueRow2.ID == firstRowID {
		t.Fatalf("reused call_id reused old row ID %q", dueRow2.ID)
	}
	swept2, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, laterNowMs, 10, 20)
	if err != nil || len(swept2) != 1 || !swept2[0].Enqueued {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits reused call_id = (%+v, %v), want 1 enqueued", swept2, err)
	}

	// Verify newer user history entry cancels a pending row instead of enqueuing.
	freshNowMs := time.Now().UnixMilli()
	checkRow, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: convID,
		UserEmail:      "alice@example.com",
		CallID:         "call_card_activity",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"d4"}`,
		DeadlineMs:     freshNowMs - 10,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    freshNowMs - 10_010,
		UpdatedAtMs:    freshNowMs - 10_010,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit checkRow: %v", err)
	}
	userPayload, _ := json.Marshal(map[string]string{"text": "Wait, change the floor to 3.00"})
	if _, err := s.AppendHistory(ctx, convID, []agent.HistoryEntry{{
		Role:    "user",
		Type:    "text",
		Content: userPayload,
	}}); err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	newer, err := s.HasNewerUserActivityForAutoSubmit(ctx, checkRow)
	if err != nil || !newer {
		t.Fatalf("HasNewerUserActivityForAutoSubmit after user turn = (%v, %v), want (true, nil)", newer, err)
	}
	sweptAfterUser, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, freshNowMs+100, 10, 20)
	if err != nil || len(sweptAfterUser) != 1 || sweptAfterUser[0].Enqueued || sweptAfterUser[0].Row.Status != UIAutoSubmitStatusCancelled {
		t.Fatalf("sweeper after newer user msg = (%+v, %v), want cancelled without enqueue", sweptAfterUser, err)
	}
}

func TestRecoverUIAutoSubmitsAndAtomicInputCancel(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()

	conv, err := s.CreateConversation(ctx, "alice@example.com", "Boot Recovery", "default", "m1", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := s.AcceptAutonomousPolicy(ctx, "alice@example.com", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	_, err = s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_boot_pending",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"boot"}`,
		DeadlineMs:     nowMs - 5_000,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs - 15_000,
		UpdatedAtMs:    nowMs - 15_000,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit: %v", err)
	}

	recovered, err := s.RecoverUIAutoSubmits(ctx)
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverUIAutoSubmits = (%d, %v), want (1, nil)", recovered, err)
	}
	active, err := s.ListActiveUIAutoSubmits(ctx, conv.ID)
	if err != nil || len(active) != 1 || active[0].Status != UIAutoSubmitStatusPaused {
		t.Fatalf("after RecoverUIAutoSubmits active = (%+v, %v), want 1 paused", active, err)
	}
	// Sweeper must NOT fire a recovered/paused row.
	swept, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs+100, 10, 20)
	if err != nil || len(swept) != 0 {
		t.Fatalf("SweepAndEnqueueDueUIAutoSubmits after boot recovery = (%+v, %v), want empty", swept, err)
	}

	// Enqueueing a human input atomically cancels active ui_autosubmits in the same tx.
	if _, _, err := s.EnqueueInput(ctx, InputQueueRow{
		ID:             "q-atomic-cancel",
		ConversationID: conv.ID,
		UserEmail:      "alice@example.com",
		ClientInputID:  "cli-atomic-1",
		Message:        "Manual follow-up",
		Attachments:    "[]",
		Mode:           InputModeQueued,
	}); err != nil {
		t.Fatalf("EnqueueInput: %v", err)
	}
	activeAfterInput, err := s.ListActiveUIAutoSubmits(ctx, conv.ID)
	if err != nil || len(activeAfterInput) != 0 {
		t.Fatalf("expected EnqueueInput to atomically cancel paused autosubmit, got (%+v, %v)", activeAfterInput, err)
	}

	// Downgrading via SetApprovalMode atomically cancels active ui_autosubmits in the same tx.
	conv2, err := s.CreateConversation(ctx, "alice@example.com", "Atomic Downgrade", "default", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation(conv2): %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv2.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode(autonomous): %v", err)
	}
	if _, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv2.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_downgrade_atomic",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"d"}`,
		DeadlineMs:     nowMs + 10_000,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs,
		UpdatedAtMs:    nowMs,
	}); err != nil {
		t.Fatalf("CreateUIAutoSubmit(conv2): %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv2.ID, ConversationApprovalAuto); err != nil {
		t.Fatalf("SetApprovalMode(auto): %v", err)
	}
	if activeAfterDown, err := s.ListActiveUIAutoSubmits(ctx, conv2.ID); err != nil || len(activeAfterDown) != 0 {
		t.Fatalf("expected SetApprovalMode(auto) to atomically cancel active autosubmit, got (%+v, %v)", activeAfterDown, err)
	}

	// If boot recovery failed transiently at startup (RequireBootAutoSubmitRecovery
	// still armed), SweepAndEnqueueDueUIAutoSubmits must run recovery first and
	// pause pre-restart overdue rows rather than firing them!
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv2.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode(autonomous 2): %v", err)
	}
	if _, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv2.ID,
		UserEmail:      "alice@example.com",
		CallID:         "call_boot_gated",
		ActionID:       "submit",
		ValuesJSON:     `{"deal":"gated"}`,
		DeadlineMs:     nowMs - 2_000,
		Status:         UIAutoSubmitStatusPending,
		CreatedAtMs:    nowMs - 12_000,
		UpdatedAtMs:    nowMs - 12_000,
	}); err != nil {
		t.Fatalf("CreateUIAutoSubmit(call_boot_gated): %v", err)
	}
	s.RequireBootAutoSubmitRecovery(nowMs)
	sweptGated, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs+500, 10, 20)
	if err != nil || len(sweptGated) != 0 {
		t.Fatalf("expected gated SweepAndEnqueueDueUIAutoSubmits to pause pre-boot row instead of firing, got (%+v, %v)", sweptGated, err)
	}
	activeGated, err := s.ListActiveUIAutoSubmits(ctx, conv2.ID)
	if err != nil || len(activeGated) != 1 || activeGated[0].Status != UIAutoSubmitStatusPaused {
		t.Fatalf("expected call_boot_gated paused after deferred recovery, got (%+v, %v)", activeGated, err)
	}
}

// TestCancelConversationsQueuedWorkTakesOnlyTheChatsGiven: the owner's
// delete cancels, in one statement, every queued input and every pending
// auto-submit in the chats it is about to remove, and nothing in any other
// chat. (A chat holds one or the other here: a queued input supersedes a
// pending auto-submit.)
func TestCancelConversationsQueuedWorkTakesOnlyTheChatsGiven(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	if err := s.AcceptAutonomousPolicy(ctx, "alice@example.com", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	// Chats 0 and 2 hold a queued input, 1 and 3 a pending auto-submit; the
	// delete takes 0 and 1.
	var ids []string
	for i := 0; i < 4; i++ {
		c, err := s.CreateConversation(ctx, "alice@example.com", "chat", "victoria", "m", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if err := s.SetApprovalMode(ctx, "alice@example.com", c.ID, ConversationApprovalAutonomous); err != nil {
			t.Fatalf("SetApprovalMode: %v", err)
		}
		if i%2 == 0 {
			if _, _, err := s.EnqueueInput(ctx, InputQueueRow{
				ID: fmt.Sprintf("q-%d", i), ConversationID: c.ID, UserEmail: "alice@example.com", ClientInputID: fmt.Sprintf("cli-%d", i),
				Message: "queued", Attachments: "[]", Mode: InputModeQueued,
			}); err != nil {
				t.Fatalf("EnqueueInput: %v", err)
			}
		} else {
			nowMs := time.Now().UnixMilli()
			if _, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
				ConversationID: c.ID, UserEmail: "alice@example.com", CallID: fmt.Sprintf("call_%d", i), ActionID: "submit",
				ValuesJSON: `{}`, DeadlineMs: nowMs + 60_000, Status: UIAutoSubmitStatusPending, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
			}); err != nil {
				t.Fatalf("CreateUIAutoSubmit: %v", err)
			}
		}
		ids = append(ids, c.ID)
	}

	changed, autoSubmits, err := s.CancelConversationsQueuedWork(ctx, ids[:2])
	if err != nil {
		t.Fatalf("CancelConversationsQueuedWork: %v", err)
	}
	if len(changed) != 1 || changed[0] != ids[0] {
		t.Fatalf("queues changed %v, want only chat 0's", changed)
	}
	if len(autoSubmits) != 1 || autoSubmits[0].ConversationID != ids[1] || autoSubmits[0].Status != UIAutoSubmitStatusCancelled {
		t.Fatalf("cancelled auto-submits %+v, want chat 1's", autoSubmits)
	}
	for i, id := range ids {
		items, err := s.ListQueuedInputs(ctx, "", id)
		if err != nil {
			t.Fatal(err)
		}
		queued := 0
		for _, it := range items {
			if it.State == InputStateQueued {
				queued++
			}
		}
		active, err := s.ListActiveUIAutoSubmits(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		wantQueued, wantActive := 0, 0
		if i == 2 {
			wantQueued = 1
		}
		if i == 3 {
			wantActive = 1
		}
		if queued != wantQueued || len(active) != wantActive {
			t.Fatalf("chat %d: %d queued, %d active auto-submits; want %d and %d", i, queued, len(active), wantQueued, wantActive)
		}
	}
	if changed, autoSubmits, err := s.CancelConversationsQueuedWork(ctx, nil); err != nil || changed != nil || autoSubmits != nil {
		t.Fatalf("an empty set: %v %v %v", changed, autoSubmits, err)
	}
}

// TestCancelConversationsQueuedWorkCancelsAClaimNotYetStarted: an input a
// drain has claimed but not bound to a turn is cancelled with the rest of a
// chat being deleted, whatever kind it is, so the drain cannot put it back
// after the delete's stop; an input bound to its turn is left to that turn,
// and another chat's claim is untouched.
func TestCancelConversationsQueuedWorkCancelsAClaimNotYetStarted(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	var ids []string
	for i := 0; i < 3; i++ {
		c, err := s.CreateConversation(ctx, "alice@example.com", "chat", "victoria", "m", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		if _, _, err := s.EnqueueInput(ctx, InputQueueRow{
			ID: fmt.Sprintf("q-%d", i), ConversationID: c.ID, UserEmail: "alice@example.com", ClientInputID: fmt.Sprintf("cli-%d", i),
			Message: "queued", Attachments: "[]", Mode: InputModePatrol,
		}); err != nil {
			t.Fatalf("EnqueueInput: %v", err)
		}
		if row, err := s.ClaimNextQueuedInput(ctx, c.ID, ClaimTurnPrefix+fmt.Sprint(i)); err != nil || row == nil {
			t.Fatalf("ClaimNextQueuedInput: %+v, %v", row, err)
		}
		ids = append(ids, c.ID)
	}
	// Chat 1's input has started: its turn is bound.
	if bound, err := s.BindInputTurn(ctx, "q-1", "turn-1"); err != nil || !bound {
		t.Fatalf("BindInputTurn: %v, %v", bound, err)
	}

	changed, _, err := s.CancelConversationsQueuedWork(ctx, ids[:2])
	if err != nil {
		t.Fatalf("CancelConversationsQueuedWork: %v", err)
	}
	if len(changed) != 1 || changed[0] != ids[0] {
		t.Fatalf("queues changed %v, want only chat 0's", changed)
	}
	for i, want := range []string{InputStateCancelled, InputStateRunning, InputStateRunning} {
		row, err := s.LookupInput(ctx, ids[i], fmt.Sprintf("cli-%d", i))
		if err != nil || row == nil || row.State != want {
			t.Fatalf("chat %d's input = %+v, %v; want %s", i, row, err, want)
		}
	}
}

// An archived chat starts no turn of its own, so archiving cancels its
// Autonomous auto-submits in the same transaction: a countdown still running
// and one that already fired whose queued input has not started. Neither
// reaches a turn once the countdown runs out, and unarchiving does not bring
// them back.
func TestSetArchivedCancelsUIAutoSubmits(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	if err := s.AcceptAutonomousPolicy(ctx, "alice@example.com", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	conv, err := s.CreateConversation(ctx, "alice@example.com", "Archived countdown", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}

	// One countdown ran out and the sweep queued its input, which no drain
	// has started yet.
	nowMs := time.Now().UnixMilli()
	fired, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID, UserEmail: "alice@example.com", CallID: "call_fired", ActionID: "submit",
		ValuesJSON: `{"deal":"d1"}`, DeadlineMs: nowMs - 100, Status: UIAutoSubmitStatusPending,
		CreatedAtMs: nowMs - 10_100, UpdatedAtMs: nowMs - 10_100,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit fired: %v", err)
	}
	if swept, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs, 10, 20); err != nil || len(swept) != 1 || !swept[0].Enqueued {
		t.Fatalf("sweep before the archive = (%+v, %v), want 1 enqueued", swept, err)
	}
	// Another is still counting down.
	pending, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID, UserEmail: "alice@example.com", CallID: "call_pending", ActionID: "submit",
		ValuesJSON: `{"deal":"d2"}`, DeadlineMs: nowMs + 10_000, Status: UIAutoSubmitStatusPending,
		CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit pending: %v", err)
	}

	cancelled, err := s.SetArchived(ctx, "alice@example.com", conv.ID, true)
	if err != nil {
		t.Fatalf("SetArchived: %v", err)
	}
	got := map[string]string{}
	for _, r := range cancelled {
		got[r.ID] = r.Status
	}
	if len(cancelled) != 2 || got[fired.ID] != UIAutoSubmitStatusCancelled || got[pending.ID] != UIAutoSubmitStatusCancelled {
		t.Fatalf("archive cancelled %+v; want both auto-submits cancelled", cancelled)
	}
	items, err := s.ListQueuedInputs(ctx, "alice@example.com", conv.ID)
	if err != nil {
		t.Fatalf("ListQueuedInputs: %v", err)
	}
	for _, q := range items {
		if q.ClientInputID == UIAutoSubmitClientInputPrefix+fired.ID {
			t.Fatalf("the fired auto-submit's input is still %q after the archive, want it cancelled", q.State)
		}
	}

	// The countdown's deadline passes: nothing is queued.
	swept, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs+20_000, 10, 20)
	if err != nil {
		t.Fatalf("sweep after the archive: %v", err)
	}
	for _, item := range swept {
		if item.Enqueued {
			t.Fatalf("sweep after the archive queued %+v", item.Row)
		}
	}

	if _, err := s.SetArchived(ctx, "alice@example.com", conv.ID, false); err != nil {
		t.Fatalf("unarchive: %v", err)
	}
	if active, err := s.ListActiveUIAutoSubmits(ctx, conv.ID); err != nil || len(active) != 0 {
		t.Fatalf("active auto-submits after unarchive = (%+v, %v), want none", active, err)
	}
}

// A turn still running when its chat is archived can show a card and arm a
// countdown after the archive committed, and the auto-archive files chats
// away without going through SetArchived. The sweep re-checks the archive
// when the countdown runs out and cancels instead of queueing the turn.
func TestUIAutoSubmitSweepCancelsInArchivedChat(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "alice@example.com")
	ctx := context.Background()
	if err := s.AcceptAutonomousPolicy(ctx, "alice@example.com", CurrentAutonomousPolicyVersion); err != nil {
		t.Fatalf("AcceptAutonomousPolicy: %v", err)
	}
	conv, err := s.CreateConversation(ctx, "alice@example.com", "Archived mid-turn", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := s.SetApprovalMode(ctx, "alice@example.com", conv.ID, ConversationApprovalAutonomous); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}
	if _, err := s.SetArchived(ctx, "alice@example.com", conv.ID, true); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	row, err := s.CreateUIAutoSubmit(ctx, UIAutoSubmit{
		ConversationID: conv.ID, UserEmail: "alice@example.com", CallID: "call_late", ActionID: "submit",
		ValuesJSON: `{"deal":"d1"}`, DeadlineMs: nowMs - 100, Status: UIAutoSubmitStatusPending,
		CreatedAtMs: nowMs - 10_100, UpdatedAtMs: nowMs - 10_100,
	})
	if err != nil {
		t.Fatalf("CreateUIAutoSubmit: %v", err)
	}
	swept, err := s.SweepAndEnqueueDueUIAutoSubmits(ctx, nowMs, 10, 20)
	if err != nil || len(swept) != 1 || swept[0].Row.ID != row.ID || swept[0].Enqueued || swept[0].Row.Status != UIAutoSubmitStatusCancelled {
		t.Fatalf("sweep in an archived chat = (%+v, %v), want %s cancelled without a queued input", swept, err, row.ID)
	}
	items, err := s.ListQueuedInputs(ctx, "alice@example.com", conv.ID)
	if err != nil {
		t.Fatalf("ListQueuedInputs: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("queued inputs in the archived chat = %+v, want none", items)
	}
}
