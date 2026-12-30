package store

// #785 input-queue store tests: idempotent enqueue, atomic FIFO claims,
// lifecycle guards, and boot recovery against the #798 durable record.

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func enqueue(t *testing.T, s *Store, convID, clientID, msg, mode string) InputQueueRow {
	t.Helper()
	row, created, err := s.EnqueueInput(context.Background(), InputQueueRow{
		ID: "iq-" + clientID, ConversationID: convID, UserEmail: "u@example.com",
		ClientInputID: clientID, Message: msg, Attachments: "[]", Mode: mode,
	})
	if err != nil {
		t.Fatalf("EnqueueInput: %v", err)
	}
	if !created {
		t.Fatalf("expected a fresh row for %s", clientID)
	}
	return row
}

func TestEnqueueInput_IdempotentOnClientID(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	first := enqueue(t, s, convID, "cli-1", "hello", InputModeQueued)
	replay, created, err := s.EnqueueInput(ctx, InputQueueRow{
		ID: "iq-other", ConversationID: convID, UserEmail: "u@example.com",
		ClientInputID: "cli-1", Message: "hello", Attachments: "[]", Mode: InputModeQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("replayed client_input_id must not create a second row")
	}
	if replay.ID != first.ID {
		t.Fatalf("replay returned a different row: %s vs %s", replay.ID, first.ID)
	}
	if first.Position != 1 || replay.Position != first.Position {
		t.Fatalf("stored positions = first:%d replay:%d, want 1/1", first.Position, replay.Position)
	}
	items, err := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %d err=%v, want exactly 1", len(items), err)
	}
}

// Position allocation is serialized on the owning conversation. Concurrent
// submissions must therefore receive distinct FIFO keys instead of surfacing a
// unique-index error or leaving drain order dependent on a query plan.
func TestEnqueueInput_ConcurrentPositionsAreUnique(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	const count = 16
	positions := make(chan int64, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			row, created, err := s.EnqueueInput(ctx, InputQueueRow{
				ID: fmt.Sprintf("iq-concurrent-%02d", i), ConversationID: convID,
				UserEmail: "u@example.com", ClientInputID: fmt.Sprintf("cli-%02d", i),
				Message: fmt.Sprintf("message-%02d", i), Attachments: "[]", Mode: InputModeQueued,
			})
			if err != nil {
				errs <- err
				return
			}
			if !created {
				errs <- fmt.Errorf("input %d unexpectedly replayed", i)
				return
			}
			positions <- row.Position
		}(i)
	}
	wg.Wait()
	close(errs)
	close(positions)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := make([]int, 0, count)
	for p := range positions {
		got = append(got, int(p))
	}
	if len(got) != count {
		t.Fatalf("received %d positions, want %d", len(got), count)
	}
	sort.Ints(got)
	for i, p := range got {
		if want := i + 1; p != want {
			t.Fatalf("positions = %v; index %d got %d want %d", got, i, p, want)
		}
	}
}

func TestPromoteQueuedInput_ConcurrentPromotionsBothSucceed(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	a := enqueue(t, s, convID, "promote-a", "a", InputModeQueued)
	b := enqueue(t, s, convID, "promote-b", "b", InputModeQueued)
	anchor := enqueue(t, s, convID, "anchor", "anchor", InputModeQueued)

	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, id := range []string{a.ID, b.ID} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			ok, err := s.PromoteQueuedInput(ctx, "u@example.com", convID, id)
			results <- result{ok: ok, err: err}
		}(id)
	}
	wg.Wait()
	close(results)
	for r := range results {
		if r.err != nil || !r.ok {
			t.Fatalf("concurrent promotion: ok=%v err=%v", r.ok, r.err)
		}
	}

	items, err := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("queue length = %d, want 3", len(items))
	}
	if items[2].ID != anchor.ID {
		t.Fatalf("unpromoted anchor drained before promoted rows: %+v", items)
	}
	seenPositions := map[int64]bool{}
	for _, item := range items {
		if seenPositions[item.Position] {
			t.Fatalf("duplicate position %d after concurrent promotions: %+v", item.Position, items)
		}
		seenPositions[item.Position] = true
	}
}

func TestPurgeTerminalInputs_OnlyOldTerminalRows(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	oldCompleted := enqueue(t, s, convID, "old-completed", "done", InputModeQueued)
	oldCancelled := enqueue(t, s, convID, "old-cancelled", "cancelled", InputModeQueued)
	recentCompleted := enqueue(t, s, convID, "recent-completed", "recent", InputModeQueued)
	oldPending := enqueue(t, s, convID, "old-pending", "pending", InputModeQueued)

	old := time.Now().Add(-48 * time.Hour).Unix()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue
		    SET state = CASE id
		          WHEN $1 THEN 'completed'
		          WHEN $2 THEN 'cancelled'
		          WHEN $3 THEN 'completed'
		          ELSE state END,
		        updated_at = CASE WHEN id IN ($1, $2, $4) THEN $5 ELSE updated_at END
		  WHERE id IN ($1, $2, $3, $4)`,
		oldCompleted.ID, oldCancelled.ID, recentCompleted.ID, oldPending.ID, old); err != nil {
		t.Fatal(err)
	}

	purged, err := s.PurgeTerminalInputs(ctx, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if purged != 2 {
		t.Fatalf("purged = %d, want 2", purged)
	}
	for _, tc := range []struct {
		clientID string
		want     bool
	}{
		{"old-completed", false}, {"old-cancelled", false},
		{"recent-completed", true}, {"old-pending", true},
	} {
		row, err := s.LookupInput(ctx, convID, tc.clientID)
		if err != nil {
			t.Fatal(err)
		}
		if (row != nil) != tc.want {
			t.Errorf("%s present=%v, want %v", tc.clientID, row != nil, tc.want)
		}
	}
	if purged, err := s.PurgeTerminalInputs(ctx, 0); err != nil || purged != 0 {
		t.Fatalf("disabled purge = %d, %v; want no-op", purged, err)
	}
}

func TestClaimNextQueuedInput_FIFOAndExactlyOnce(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	enqueue(t, s, convID, "cli-1", "first", InputModeQueued)
	enqueue(t, s, convID, "cli-2", "second", InputModeQueued)

	a, err := s.ClaimNextQueuedInput(ctx, convID, "turn-a")
	if err != nil || a == nil || a.Message != "first" {
		t.Fatalf("claim 1 = %+v err=%v, want the FIFO head", a, err)
	}
	b, err := s.ClaimNextQueuedInput(ctx, convID, "turn-b")
	if err != nil || b == nil || b.Message != "second" {
		t.Fatalf("claim 2 = %+v err=%v", b, err)
	}
	c, err := s.ClaimNextQueuedInput(ctx, convID, "turn-c")
	if err != nil || c != nil {
		t.Fatalf("claim 3 = %+v err=%v, want empty queue", c, err)
	}
}

// InputsAhead is a place in line, not the position key: terminal rows the
// position allocator still counts (MAX+1 over every retained row) are not
// ahead of anyone, a send-now (MIN-1, so zero or negative) moves a row to the
// front, and injected, claimed and Stop-stamped rows neither run ahead of
// anyone nor have a place of their own.
func TestInputsAhead_CountsOnlyRowsThatDrainFirst(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	ahead := func(id string) int {
		t.Helper()
		n, inLine, err := s.InputsAhead(ctx, id)
		if err != nil || !inLine {
			t.Fatalf("InputsAhead(%s) = %d, inLine=%v, %v; want a place in line", id, n, inLine, err)
		}
		return n
	}
	notInLine := func(id, why string) {
		t.Helper()
		n, inLine, err := s.InputsAhead(ctx, id)
		if err != nil || inLine || n != 0 {
			t.Fatalf("InputsAhead(%s) = %d, inLine=%v, %v; want not in line (%s)", id, n, inLine, err, why)
		}
	}

	// A completed earlier input still holds position 1, so the next one is
	// allocated position 2 — yet nothing is ahead of it (the live repro).
	done := enqueue(t, s, convID, "cli-done", "earlier", InputModeQueued)
	if err := s.MarkInputTerminal(ctx, done.ID, InputStateCompleted); err != nil {
		t.Fatal(err)
	}
	notInLine(done.ID, "completed")
	first := enqueue(t, s, convID, "cli-1", "first", InputModeQueued)
	if first.Position != 2 {
		t.Fatalf("position = %d, want 2 (allocated over the terminal row)", first.Position)
	}
	if got := ahead(first.ID); got != 0 {
		t.Fatalf("ahead of the only queued input = %d, want 0", got)
	}
	second := enqueue(t, s, convID, "cli-2", "second", InputModeSteer)
	third := enqueue(t, s, convID, "cli-3", "third", InputModeQueued)
	if got := ahead(third.ID); got != 2 {
		t.Fatalf("ahead of third = %d, want 2", got)
	}

	// Send-now puts third at the front. Promotion takes MIN(position)-1 over
	// every row the conversation retains — the completed row at position 1
	// included — so third moves to position 0, has nothing ahead, and pushes
	// the others back.
	if ok, err := s.PromoteQueuedInput(ctx, "u@example.com", convID, third.ID); err != nil || !ok {
		t.Fatalf("promote: ok=%v err=%v", ok, err)
	}
	if got := ahead(third.ID); got != 0 {
		t.Fatalf("ahead of the promoted input = %d, want 0", got)
	}
	if got := ahead(second.ID); got != 2 {
		t.Fatalf("ahead of second after promotion = %d, want 2", got)
	}
	fourth := enqueue(t, s, convID, "cli-4", "fourth", InputModeQueued)
	if got := ahead(fourth.ID); got != 3 {
		t.Fatalf("ahead of fourth = %d, want 3", got)
	}

	// An injected steer row went into the running turn: it is neither ahead
	// of anyone nor in line itself.
	if ok, err := s.MarkInputInjected(ctx, second.ID, "t1"); err != nil || !ok {
		t.Fatalf("inject: ok=%v err=%v", ok, err)
	}
	notInLine(second.ID, "injected")
	if got := ahead(fourth.ID); got != 2 {
		t.Fatalf("ahead of fourth past an injected row = %d, want 2", got)
	}

	// A claimed (running) row has left the line.
	if row, err := s.ClaimNextQueuedInput(ctx, convID, "turn-x"); err != nil || row == nil || row.ID != third.ID {
		t.Fatalf("claim = %+v, %v; want the promoted head", row, err)
	}
	notInLine(third.ID, "claimed")
	if got := ahead(fourth.ID); got != 1 {
		t.Fatalf("ahead of fourth past a running row = %d, want 1", got)
	}

	// A queued row a Stop by key stamped is still state 'queued', but the
	// next claim cancels it rather than running it: not in line either.
	if err := s.MarkInputStopRequested(ctx, convID, "cli-1"); err != nil {
		t.Fatal(err)
	}
	notInLine(first.ID, "stamped by a Stop by key")
	if got := ahead(fourth.ID); got != 0 {
		t.Fatalf("ahead of fourth past a stamped row = %d, want 0", got)
	}
	notInLine("no-such-row", "unknown")
}

func TestQueueLifecycleGuards(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	row := enqueue(t, s, convID, "cli-1", "steer me", InputModeSteer)

	// Injected flips only from queued.
	ok, err := s.MarkInputInjected(ctx, row.ID, "t1")
	if err != nil || !ok {
		t.Fatalf("inject: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.MarkInputInjected(ctx, row.ID, "t1"); ok {
		t.Fatal("second inject must lose the guard")
	}
	// Remove only affects queued rows.
	if ok, _ := s.RemoveQueuedInput(ctx, "u@example.com", convID, row.ID); ok {
		t.Fatal("remove of an injected row must refuse")
	}
	// Terminal commit settles injected rows.
	if err := s.CompleteInjectedInputs(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	items, _ := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if len(items) != 0 {
		t.Fatalf("completed rows still listed: %+v", items)
	}
}

// The whole chat's Stop (StopInputsOf with no sender: the owner's, or an
// administrator's) covers every sender's uncommitted input: a queued one is
// cancelled, and a drained one bound to the stopped turn before its user
// entry committed, and a steer injected into that turn, are stamped so the
// turn's settlement cancels them rather than return them to the queue.
func TestStopInputsOf_WholeChatCoversEverySendersUncommittedInputs(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	drained := enqueue(t, s, convID, "cli-drained", "a", InputModeQueued)
	if row, err := s.ClaimNextQueuedInput(ctx, convID, ClaimTurnPrefix+"0"); err != nil || row == nil || row.ID != drained.ID {
		t.Fatalf("ClaimNextQueuedInput = %+v, %v", row, err)
	}
	if ok, err := s.BindInputTurn(ctx, drained.ID, "t1"); err != nil || !ok {
		t.Fatalf("BindInputTurn = %v, %v", ok, err)
	}
	steer := enqueue(t, s, convID, "cli-steer", "b", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, steer.ID, "t1"); err != nil || !ok {
		t.Fatalf("MarkInputInjected = %v, %v", ok, err)
	}
	queued := enqueue(t, s, convID, "cli-queued", "c", InputModeQueued)
	// Another sender's row is covered too: the whole chat's Stop names none.
	if _, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET user_email = 'other@example.com' WHERE id = $1`, queued.ID); err != nil {
		t.Fatal(err)
	}

	n, err := s.StopInputsOf(ctx, "", convID, s.AcceptedInputSeq())
	if err != nil || n != 3 {
		t.Fatalf("stopped %d err=%v, want 3 (queued, drained, steer)", n, err)
	}
	if got := inputByID(t, s, convID, queued.ID); got.State != InputStateCancelled {
		t.Fatalf("queued row is %q, want cancelled", got.State)
	}
	requeued, _, err := s.SettleTurnInputs(ctx, "t1", drained.ID)
	if err != nil || requeued != 0 {
		t.Fatalf("SettleTurnInputs = %d re-queued, %v; want none", requeued, err)
	}
	for _, row := range []InputQueueRow{drained, steer} {
		if got := inputByID(t, s, convID, row.ID); got.State != InputStateCancelled {
			t.Errorf("%s settled %q, want cancelled", row.ClientInputID, got.State)
		}
	}
}

// The Stop sweep is bounded to rows accepted BEFORE the Stop began (#1477):
// a follow-up accepted after the Stop recorded the counter's value — in the
// same wall-clock second — must keep its acknowledgement, and the key the
// sweep compares is the acceptance sequence EnqueueInput allocates, not
// created_at.
func TestStopInputsOf_SparesRowsAcceptedAfterStop(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	before := enqueue(t, s, convID, "cli-before", "before stop", InputModeQueued)
	stop := s.AcceptedInputSeq()
	after := enqueue(t, s, convID, "cli-after", "after stop", InputModeQueued)
	if before.AcceptedSeq > stop || after.AcceptedSeq <= stop {
		t.Fatalf("acceptance sequences do not bracket the Stop: before=%d stop=%d after=%d", before.AcceptedSeq, stop, after.AcceptedSeq)
	}
	if before.CreatedAt != after.CreatedAt && after.CreatedAt-before.CreatedAt > 1 {
		t.Fatalf("rows unexpectedly far apart in time: %d vs %d", before.CreatedAt, after.CreatedAt)
	}

	n, err := s.StopInputsOf(ctx, "", convID, stop)
	if err != nil || n != 1 {
		t.Fatalf("cancelled %d err=%v, want 1 (only the pre-Stop row)", n, err)
	}
	items, _ := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if len(items) != 1 || items[0].ID != after.ID || items[0].State != InputStateQueued {
		t.Fatalf("post-Stop row must survive the sweep still queued: %+v", items)
	}
	// The stored key round-trips through every read path.
	if got, err := s.LookupInput(ctx, convID, "cli-after"); err != nil || got == nil || got.AcceptedSeq != after.AcceptedSeq {
		t.Fatalf("LookupInput AcceptedSeq: got=%v err=%v want %d", got, err, after.AcceptedSeq)
	}
	claimed, err := s.ClaimNextQueuedInput(ctx, convID, "turn-b")
	if err != nil || claimed == nil || claimed.AcceptedSeq != after.AcceptedSeq {
		t.Fatalf("ClaimNextQueuedInput AcceptedSeq: got=%v err=%v want %d", claimed, err, after.AcceptedSeq)
	}
}

// A participant's own Stop (StopInputsOf) covers every input of theirs that
// was accepted by the Stop and has not committed. One that has not started is
// cancelled: queued, claimed by a drain under its placeholder, or a direct
// claim with no turn id; its launch is then refused at its bind. One the
// Stop's cancelled turn was running (its drained input, before the user entry
// committed, and an injected steer) is stamped, so that turn's settlement
// cancels it rather than return it to the queue. It leaves another sender's
// inputs, a drained input whose user entry committed, and one accepted after
// the Stop.
func TestStopInputsOf_CoversOnlyTheSendersUncommittedInputs(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const owner, part = "owner@x.com", "part@x.com"
	seedAccount(t, s, owner, part)
	conv, err := s.CreateConversation(ctx, owner, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{part}, nil); err != nil {
		t.Fatal(err)
	}
	queue := func(user, key, mode string) InputQueueRow {
		t.Helper()
		row, created, err := s.EnqueueInput(ctx, InputQueueRow{
			ID: "iq-" + key, ConversationID: conv.ID, UserEmail: user, ClientInputID: key,
			Message: key, Attachments: "[]", Mode: mode,
		})
		if err != nil || !created {
			t.Fatalf("EnqueueInput %s = %t, %v", key, created, err)
		}
		return row
	}
	claimHead := func(placeholder string) {
		t.Helper()
		if row, err := s.ClaimNextQueuedInput(ctx, conv.ID, placeholder); err != nil || row == nil {
			t.Fatalf("ClaimNextQueuedInput = %+v, %v", row, err)
		}
	}
	startTurn := func(row InputQueueRow, turnID string) {
		t.Helper()
		if err := s.CreateTurn(ctx, turnID, conv.ID, time.Now().Unix()); err != nil {
			t.Fatalf("CreateTurn: %v", err)
		}
		if ok, err := s.BindInputTurn(ctx, row.ID, turnID); err != nil || !ok {
			t.Fatalf("BindInputTurn %s = %v, %v", row.ClientInputID, ok, err)
		}
	}
	// FIFO: each claim takes the head, so the inputs are queued in claim order.
	committed := queue(part, "part-committed", InputModeQueued)
	claimHead(ClaimTurnPrefix + "0")
	startTurn(committed, "turn-committed")
	if _, err := s.CommitUserMessage(ctx, conv.ID, "turn-committed", userEntry(t, "ran")); err != nil {
		t.Fatalf("CommitUserMessage: %v", err)
	}
	bound := queue(part, "part-bound", InputModeQueued)
	claimHead(ClaimTurnPrefix + "1")
	startTurn(bound, "turn-bound")
	limbo := queue(part, "part-claimed", InputModeQueued)
	claimHead(ClaimTurnPrefix + "2")
	direct, created, err := s.ClaimDirectInput(ctx, InputQueueRow{
		ID: "iq-part-direct", ConversationID: conv.ID, UserEmail: part, ClientInputID: "part-direct",
		Message: "direct", Attachments: "[]",
	})
	if err != nil || !created {
		t.Fatalf("ClaimDirectInput = %t, %v", created, err)
	}
	steer := queue(part, "part-steer", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, steer.ID, "turn-bound"); err != nil || !ok {
		t.Fatalf("MarkInputInjected = %v, %v", ok, err)
	}
	queued := queue(part, "part-queued", InputModeQueued)
	others := queue(owner, "owner-queued", InputModeQueued)
	stop := s.AcceptedInputSeq()
	later := queue(part, "part-after-stop", InputModeQueued)

	n, err := s.StopInputsOf(ctx, part, conv.ID, stop)
	if err != nil || n != 5 {
		t.Fatalf("stopped %d, err %v; want 5 (claimed, direct claim, queued, bound, steer)", n, err)
	}
	for _, c := range []struct {
		row  InputQueueRow
		want string
	}{
		{limbo, InputStateCancelled},
		{direct, InputStateCancelled},
		{queued, InputStateCancelled},
		{bound, InputStateRunning},
		{steer, InputStateInjected},
		{committed, InputStateRunning},
		{others, InputStateQueued},
		{later, InputStateQueued},
	} {
		if got := inputByID(t, s, conv.ID, c.row.ID); got.State != c.want {
			t.Errorf("%s is %q, want %q", c.row.ClientInputID, got.State, c.want)
		}
	}
	for _, id := range []string{limbo.ID, direct.ID} {
		if ok, err := s.BindInputTurn(ctx, id, "turn-"+id); err != nil || ok {
			t.Errorf("BindInputTurn %s after the Stop = %v, %v; want the launch refused", id, ok, err)
		}
	}
	// The stopped turn ends before its user entry commits: its drained input
	// and its steer are cancelled, not returned to the queue.
	requeued, _, err := s.SettleTurnInputs(ctx, "turn-bound", bound.ID)
	if err != nil || requeued != 0 {
		t.Fatalf("SettleTurnInputs = %d re-queued, %v; want none", requeued, err)
	}
	for _, row := range []InputQueueRow{bound, steer} {
		if got := inputByID(t, s, conv.ID, row.ID); got.State != InputStateCancelled {
			t.Errorf("%s settled %q, want cancelled", row.ClientInputID, got.State)
		}
	}
	// The input that had already run is recorded as run.
	if _, _, err := s.SettleTurnInputs(ctx, "turn-committed", committed.ID); err != nil {
		t.Fatal(err)
	}
	if got := inputByID(t, s, conv.ID, committed.ID); got.State != InputStateCompleted {
		t.Errorf("committed input settled %q, want completed", got.State)
	}
}

// A row written without accepted_seq (an older binary mid-deploy) reads back
// as 0 and is inside every Stop's swept set — the pre-#1477 behaviour for it.
func TestStopInputsOf_LegacyRowsAlwaysSwept(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	old := enqueue(t, s, convID, "cli-old", "legacy", InputModeQueued)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET accepted_seq = NULL WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.LookupInput(ctx, convID, "cli-old")
	if err != nil || got == nil || got.AcceptedSeq != 0 {
		t.Fatalf("legacy AcceptedSeq fallback: got=%v err=%v, want 0", got, err)
	}
	// Even a Stop that saw no acceptances at all sweeps it.
	if n, err := s.StopInputsOf(ctx, "", convID, 0); err != nil || n != 1 {
		t.Fatalf("Stop swept %d legacy rows (err=%v), want 1", n, err)
	}
}

// The acceptance counter is seeded from the table at Open, so a restart never
// hands a new row a sequence that a Stop in the previous process would have
// swept — and never one at or below a row the previous process accepted.
func TestAcceptedInputSeq_SeededFromTableAtOpen(t *testing.T) {
	t.Parallel()

	s, dsn := newTestStoreDSN(t)
	convID := seedConvAndTurn(t, s, "t1")
	enqueue(t, s, convID, "cli-1", "a", InputModeQueued)
	last := enqueue(t, s, convID, "cli-2", "b", InputModeQueued)
	if s.AcceptedInputSeq() != last.AcceptedSeq {
		t.Fatalf("counter %d, want the last allocated sequence %d", s.AcceptedInputSeq(), last.AcceptedSeq)
	}
	// Force the table's max above the process counter, as a previous
	// process's rows would be, then "restart".
	if _, err := s.db.ExecContext(context.Background(),
		`UPDATE chat_input_queue SET accepted_seq = $2 WHERE id = $1`, last.ID, last.AcceptedSeq+1000); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(dsn, testPool())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	if got := restarted.AcceptedInputSeq(); got != last.AcceptedSeq+1000 {
		t.Fatalf("restarted counter %d, want the table's max %d", got, last.AcceptedSeq+1000)
	}
	next := enqueue(t, restarted, convID, "cli-3", "c", InputModeQueued)
	if next.AcceptedSeq != last.AcceptedSeq+1001 {
		t.Fatalf("first post-restart sequence %d, want %d", next.AcceptedSeq, last.AcceptedSeq+1001)
	}
}

func TestRecoverInputQueue_ResolvesAgainstDurableRecord(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	// Row A: claimed by a turn whose user entry committed (#798) — its text
	// is durably in history, so recovery completes it.
	a := enqueue(t, s, convID, "cli-a", "landed", InputModeQueued)
	if _, err := s.ClaimNextQueuedInput(ctx, convID, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitUserMessage(ctx, convID, "t1", userEntry(t, "landed")); err != nil {
		t.Fatal(err)
	}

	// Row B: claimed by a turn that died before the user entry committed —
	// recovery re-queues it.
	if err := s.CreateTurn(ctx, "t2", convID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	b := enqueue(t, s, convID, "cli-b", "lost turn", InputModeQueued)
	if _, err := s.ClaimNextQueuedInput(ctx, convID, "t2"); err != nil {
		t.Fatal(err)
	}

	requeued, completed, cancelled, err := s.RecoverInputQueue(ctx)
	if err != nil {
		t.Fatalf("RecoverInputQueue: %v", err)
	}
	if requeued != 1 || completed != 1 || cancelled != 0 {
		t.Fatalf("requeued=%d completed=%d cancelled=%d, want 1/1/0", requeued, completed, cancelled)
	}
	items, _ := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if len(items) != 1 || items[0].ID != b.ID || items[0].State != InputStateQueued {
		t.Fatalf("recovery state wrong: %+v", items)
	}
	_ = a
}

// steerIntent journals one pre-dispatch tool intent on turn t1 (the
// turn_journal_test.go journalIntent helper with the fields the watermark
// tests don't vary).
func steerIntent(t *testing.T, s *Store, seq int64, callID string) {
	t.Helper()
	journalIntent(t, s, "t1", seq, callID, "send_email", "{}")
}

// #823: an injected steer of a failed (history-uncommitted) turn re-queues
// ONLY when nothing dispatched after the injection. Tools that ran BEFORE the
// steer was injected are below the watermark and must not block the requeue —
// the durable next-turn fallback stays intact where it is provably safe.
func TestSettleTurnInputs_SteerRequeuedWhenNoPostInjectionIntent(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	// Two tools dispatched BEFORE the steer was injected.
	steerIntent(t, s, 1, "call-1")
	steerIntent(t, s, 2, "call-2")
	row := enqueue(t, s, convID, "cli-steer", "change of plans", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, row.ID, "t1"); err != nil || !ok {
		t.Fatalf("inject: ok=%v err=%v", ok, err)
	}

	requeued, cancelled, err := s.SettleTurnInputs(ctx, "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 1 || cancelled != 0 {
		t.Fatalf("requeued=%d cancelled=%d, want 1/0", requeued, cancelled)
	}
	items, _ := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if len(items) != 1 || items[0].ID != row.ID || items[0].State != InputStateQueued {
		t.Fatalf("safe steer was not re-queued: %+v", items)
	}
}

// #823: a tool intent journaled AFTER the injection watermark proves the model
// dispatched with the steer in context — its committed side effects survive
// the failed turn (#820), so re-queuing would re-execute the instruction
// (at-least-once "send that email"). The row must cancel instead.
func TestSettleTurnInputs_SteerCancelledAfterPostInjectionIntent(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	steerIntent(t, s, 1, "call-1")
	row := enqueue(t, s, convID, "cli-steer", "actually, email Bob instead", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, row.ID, "t1"); err != nil || !ok {
		t.Fatalf("inject: ok=%v err=%v", ok, err)
	}
	// Dispatched after the model saw the steer; then the turn fails without a
	// history commit (guardrail block, terminal-commit failure, …).
	steerIntent(t, s, 2, "call-2")

	requeued, cancelled, err := s.SettleTurnInputs(ctx, "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || cancelled != 1 {
		t.Fatalf("requeued=%d cancelled=%d, want 0/1", requeued, cancelled)
	}
	got, err := s.LookupInput(ctx, convID, "cli-steer")
	if err != nil || got == nil {
		t.Fatalf("LookupInput: %+v err=%v", got, err)
	}
	if got.State != InputStateCancelled {
		t.Fatalf("steer state = %s, want cancelled (a requeue would double-execute)", got.State)
	}
}

// #823 at boot: RecoverInputQueue applies the same watermark split to rows a
// dead process left injected on turns that never committed history.
func TestRecoverInputQueue_SteerWatermarkSplit(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")

	// Unsafe: a tool dispatched after this steer's injection.
	steerIntent(t, s, 1, "call-1")
	unsafe := enqueue(t, s, convID, "cli-unsafe", "send it to Bob", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, unsafe.ID, "t1"); err != nil || !ok {
		t.Fatalf("inject unsafe: ok=%v err=%v", ok, err)
	}
	steerIntent(t, s, 2, "call-2")

	// Safe: injected into a turn that never dispatched afterwards.
	if err := s.CreateTurn(ctx, "t2", convID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	safe := enqueue(t, s, convID, "cli-safe", "one more thing", InputModeSteer)
	if ok, err := s.MarkInputInjected(ctx, safe.ID, "t2"); err != nil || !ok {
		t.Fatalf("inject safe: ok=%v err=%v", ok, err)
	}

	requeued, completed, cancelled, err := s.RecoverInputQueue(ctx)
	if err != nil {
		t.Fatalf("RecoverInputQueue: %v", err)
	}
	if requeued != 1 || completed != 0 || cancelled != 1 {
		t.Fatalf("requeued=%d completed=%d cancelled=%d, want 1/0/1", requeued, completed, cancelled)
	}
	items, _ := s.ListQueuedInputs(ctx, "u@example.com", convID)
	if len(items) != 1 || items[0].ID != safe.ID || items[0].State != InputStateQueued {
		t.Fatalf("recovery split wrong: %+v", items)
	}
}

// A Stop by key records its intent durably (MarkInputStopRequested), so an
// uncommitted row it named is cancelled — not re-queued for a later drain to
// run — both by turn-end settlement and by boot recovery after the process
// died with the Stop's in-memory record. A row the Stop did not name keeps
// the old behaviour (re-queued), a row whose input committed completes, and
// a finished row is not marked at all.
func TestStopRequested_CancelsInsteadOfRequeuing(t *testing.T) {
	t.Parallel()

	for _, recover := range []bool{false, true} {
		t.Run(map[bool]string{false: "settlement", true: "boot recovery"}[recover], func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			convID := seedConvAndTurn(t, s, "t1")
			drained := enqueue(t, s, convID, "cli-drained", "stopped drain", InputModeQueued)
			if _, err := s.ClaimNextQueuedInput(ctx, convID, "t1"); err != nil {
				t.Fatal(err)
			}
			steer := enqueue(t, s, convID, "cli-steer", "stopped steer", InputModeSteer)
			if ok, err := s.MarkInputInjected(ctx, steer.ID, "t1"); err != nil || !ok {
				t.Fatalf("inject: ok=%v err=%v", ok, err)
			}
			other := enqueue(t, s, convID, "cli-other", "not stopped", InputModeSteer)
			if ok, err := s.MarkInputInjected(ctx, other.ID, "t1"); err != nil || !ok {
				t.Fatalf("inject: ok=%v err=%v", ok, err)
			}
			for _, key := range []string{"cli-drained", "cli-steer"} {
				if err := s.MarkInputStopRequested(ctx, convID, key); err != nil {
					t.Fatal(err)
				}
			}
			if recover {
				if _, _, _, err := s.RecoverInputQueue(ctx); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := s.SettleTurnInputs(ctx, "t1", drained.ID); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"cli-drained": InputStateCancelled,
				"cli-steer":   InputStateCancelled,
				"cli-other":   InputStateQueued,
			} {
				if got, _ := s.LookupInput(ctx, convID, key); got == nil || got.State != want {
					t.Fatalf("%s = %+v, want %s", key, got, want)
				}
			}
		})
	}

	t.Run("committed input completes; finished rows are not marked", func(t *testing.T) {
		s := newTestStore(t)
		ctx := context.Background()
		convID := seedConvAndTurn(t, s, "t1")
		ran := enqueue(t, s, convID, "cli-ran", "landed", InputModeQueued)
		if _, err := s.ClaimNextQueuedInput(ctx, convID, "t1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitUserMessage(ctx, convID, "t1", userEntry(t, "landed")); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkInputStopRequested(ctx, convID, "cli-ran"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.SettleTurnInputs(ctx, "t1", ran.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.LookupInput(ctx, convID, "cli-ran"); got == nil || got.State != InputStateCompleted {
			t.Fatalf("committed row = %+v, want completed", got)
		}
		done := enqueue(t, s, convID, "cli-done", "finished", InputModeQueued)
		if err := s.MarkInputTerminal(ctx, done.ID, InputStateCompleted); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkInputStopRequested(ctx, convID, "cli-done"); err != nil {
			t.Fatal(err)
		}
		var marked bool
		if err := s.db.QueryRowContext(ctx, `SELECT stop_requested_at IS NOT NULL FROM chat_input_queue WHERE id = $1`, done.ID).Scan(&marked); err != nil || marked {
			t.Fatalf("a finished row was marked (%v, %v)", marked, err)
		}
	})
}

// A queued row a Stop by key stamped is never launched — not injected into
// a running turn as a steer, and not claimed by a drain, which cancels it
// instead (its Stop would have withdrawn it; skipped, it would sit queued for
// good) and claims the row behind it. Boot recovery cancels one a process
// died holding, before any drain runs.
func TestStopRequested_QueuedRowIsNeverLaunched(t *testing.T) {
	t.Parallel()

	for _, recover := range []bool{false, true} {
		t.Run(map[bool]string{false: "drain", true: "boot recovery"}[recover], func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			convID := seedConvAndTurn(t, s, "t1")
			stamped := enqueue(t, s, convID, "cli-stamped", "stopped", InputModeSteer)
			next := enqueue(t, s, convID, "cli-next", "next", InputModeQueued)
			if err := s.MarkInputStopRequested(ctx, convID, "cli-stamped"); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.MarkInputInjected(ctx, stamped.ID, "t1"); err != nil || ok {
				t.Fatalf("a stamped steer was injected (ok=%v err=%v)", ok, err)
			}
			if recover {
				if _, _, _, err := s.RecoverInputQueue(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				row, err := s.ClaimNextQueuedInput(ctx, convID, ClaimTurnPrefix+"x")
				if err != nil || row == nil || row.ID != next.ID {
					t.Fatalf("claim = %+v, %v; want the unstamped row behind the stamped one", row, err)
				}
			}
			if got, _ := s.LookupInput(ctx, convID, "cli-stamped"); got == nil || got.State != InputStateCancelled {
				t.Fatalf("stamped row = %+v, want cancelled", got)
			}
		})
	}
}

// A row's view context (migration 094) is kept as given and comes back on the
// claim that drains it; a row without one reads back as "".
func TestEnqueueInput_ViewContextRoundTrips(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	const vc = `{"view":"dashboard","board":[{"title":"Revenue","card_id":"c1","panel":"revenue"}]}`
	if _, _, err := s.EnqueueInput(ctx, InputQueueRow{
		ID: "iq-vc", ConversationID: convID, UserEmail: "u@example.com",
		ClientInputID: "cli-vc", Message: "refresh revenue", Attachments: "[]", Mode: InputModeQueued, ViewContext: vc,
	}); err != nil {
		t.Fatal(err)
	}
	enqueue(t, s, convID, "cli-plain", "plain", InputModeQueued)

	a, err := s.ClaimNextQueuedInput(ctx, convID, "turn-a")
	if err != nil || a == nil || a.ViewContext != vc {
		t.Fatalf("claim 1 = %+v err=%v, want its view context", a, err)
	}
	b, err := s.ClaimNextQueuedInput(ctx, convID, "turn-b")
	if err != nil || b == nil || b.ViewContext != "" {
		t.Fatalf("claim 2 = %+v err=%v, want no view context", b, err)
	}
}

// A chat-wide stop that promises nothing queued in the chat runs (a transfer
// to another person, an administrator's move to the recycle bin) cancels an
// input a drain has claimed but not launched, as it cancels a waiting one,
// whatever its mode. The drain claims its input (queued -> running, under a
// ClaimTurnPrefix placeholder) before it registers a turn, so the chat looks
// idle in between; left running, the input's launch binds it once the stop
// has succeeded and runs it: after a transfer, on the connectors of a sender
// who is now the owner. Cancelled, the bind (BindInputTurn) finds it no
// longer running and the launch is refused. An input bound to its turn has
// started and is left to it.
func TestChatWideStopsCancelClaimedInputs(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const owner, next = "owner@x.com", "next@x.com"
	seedAccount(t, s, owner, next)

	// queuedInput queues one input of next's, in mode, in a Multiplayer chat
	// of owner's in which next takes part.
	queuedInput := func(t *testing.T, mode string) (string, InputQueueRow) {
		t.Helper()
		conv, err := s.CreateConversation(ctx, owner, "Deals", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{next}, nil); err != nil {
			t.Fatal(err)
		}
		row, created, err := s.EnqueueInput(ctx, InputQueueRow{
			ID: "iq-" + uuid.NewString(), ConversationID: conv.ID, UserEmail: next,
			ClientInputID: "cli-" + uuid.NewString(), Message: "next's " + mode, Attachments: "[]", Mode: mode,
		})
		if err != nil || !created {
			t.Fatalf("EnqueueInput = %t, %v", created, err)
		}
		return conv.ID, row
	}
	// claimedInput queues an input and claims it the way the drain does.
	claimedInput := func(t *testing.T, mode string) (string, InputQueueRow) {
		t.Helper()
		convID, row := queuedInput(t, mode)
		claimed, err := s.ClaimNextQueuedInput(ctx, convID, ClaimTurnPrefix+uuid.NewString())
		if err != nil || claimed == nil || claimed.ID != row.ID {
			t.Fatalf("ClaimNextQueuedInput = %+v, %v; want the input %s", claimed, err, row.ID)
		}
		return convID, *claimed
	}
	refused := func(t *testing.T, stop, convID, id string) {
		t.Helper()
		if bound, err := s.BindInputTurn(ctx, id, "turn-"+uuid.NewString()); err != nil || bound {
			t.Fatalf("BindInputTurn after the %s = %v, %v; want the launch refused", stop, bound, err)
		}
		if got := inputByID(t, s, convID, id); got.State != InputStateCancelled {
			t.Fatalf("claimed input after the %s is %q, want cancelled", stop, got.State)
		}
	}
	stops := []struct {
		name string
		stop func(convID string) error
	}{
		{"transfer", func(convID string) error {
			_, err := s.TransferConversation(ctx, owner, convID, next)
			return err
		}},
		{"recycle bin", func(convID string) error {
			_, err := s.AdminMoveChatToBin(ctx, convID, "")
			return err
		}},
	}
	for _, stop := range stops {
		// A queued message, a patrol's run and the turn fleet starts after an
		// approval card is settled all wait in, and drain from, the one queue.
		for _, mode := range []string{InputModeQueued, InputModePatrol, InputModeResume} {
			t.Run(stop.name+"/claimed "+mode+" input is cancelled", func(t *testing.T) {
				convID, row := claimedInput(t, mode)
				if err := stop.stop(convID); err != nil {
					t.Fatal(err)
				}
				refused(t, stop.name, convID, row.ID)
			})
		}
		t.Run(stop.name+"/claim committing meanwhile is cancelled", func(t *testing.T) {
			convID, row := queuedInput(t, InputModeQueued)
			// The drain's claim, written and not yet committed: the stop
			// meets the row locked, waits, and re-checks it as claimed.
			claim, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = claim.Rollback() }()
			if _, err := claim.ExecContext(ctx,
				`UPDATE chat_input_queue SET state = 'running', turn_id = $2, updated_at = $3
				  WHERE id = $1 AND state = 'queued'`,
				row.ID, ClaimTurnPrefix+uuid.NewString(), time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- stop.stop(convID) }()
			deadline := time.Now().Add(10 * time.Second)
			for waiting := 0; waiting == 0; {
				select {
				case err := <-done:
					t.Fatalf("the %s finished (err %v) while the claim was still in flight, instead of waiting for it", stop.name, err)
				default:
				}
				if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting == 0 && time.Now().After(deadline) {
					t.Fatalf("the %s never waited on the claimed input", stop.name)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := claim.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			refused(t, stop.name, convID, row.ID)
		})
		t.Run(stop.name+"/started input is left to its turn", func(t *testing.T) {
			convID, row := claimedInput(t, InputModeQueued)
			turnID := "turn-" + uuid.NewString()
			if bound, err := s.BindInputTurn(ctx, row.ID, turnID); err != nil || !bound {
				t.Fatalf("BindInputTurn = %v, %v", bound, err)
			}
			if err := stop.stop(convID); err != nil {
				t.Fatal(err)
			}
			if got := inputByID(t, s, convID, row.ID); got.State != InputStateRunning || got.TurnID != turnID {
				t.Fatalf("started input after the %s = %q on %q, want running on its turn", stop.name, got.State, got.TurnID)
			}
		})
	}
}
