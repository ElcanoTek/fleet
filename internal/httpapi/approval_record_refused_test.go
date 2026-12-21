package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// refusedRecordStore is a recordStageStore that keeps each refusal written
// to a record, and the state of the context it was written on.
type refusedRecordStore struct {
	recordStageStore
	refused map[string]string
	ctxErrs []error
}

func (s *refusedRecordStore) SetApprovalRecordRefused(ctx context.Context, _, id, refusal string) (bool, error) {
	if s.refused == nil {
		s.refused = map[string]string{}
	}
	s.refused[id] = refusal
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	return true, nil
}

// A recorded call refused before it ran (FU-73): the record the stager wrote
// for it is rewritten once, on a context the turn's end does not cancel, and
// the live card is told, with the text the row now holds. The run's end makes
// it not run; any other refusal is the failure it reads as. A refusal for a
// call the stager recorded nothing for, by id, or by input under a known id,
// changes nothing.
func TestRecordActionRefused_RewritesTheRecordOnce(t *testing.T) {
	useResultCardPolicy(t)
	const tool, input = "mcp_pages_deploy_page", `{"slug":"s"}`
	for _, tc := range []struct {
		name     string
		refusal  string
		runEnded bool
		want     string
	}{
		{name: "the run ended", refusal: agentcore.NotRunRefusal, runEnded: true, want: agentcore.NotRunRefusal},
		{name: "the argument check refused it", refusal: "invalid arguments: unexpected end of JSON input", want: "invalid arguments: unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, stop := context.WithCancel(context.Background())
			defer stop()
			st := &refusedRecordStore{}
			sink := &eventSink{}
			a := &approvalStager{ctx: turnCtx, store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink}
			// A notify tool that did not opt in to result cards is tracked
			// too: its record says it ran as much as any other.
			if err := a.RecordAction(tool, "call-1", input, ""); err != nil {
				t.Fatal(err)
			}
			a.RecordActionRefused(tool, "call-unknown", input, tc.refusal, tc.runEnded)
			a.RecordActionRefused(tool, "call-1", `{"slug":"other"}`, tc.refusal, tc.runEnded)
			if len(st.refused) != 0 {
				t.Fatalf("another call's refusal rewrote %v", st.refused)
			}
			// The turn has ended by the time the refusal is written.
			stop()
			a.RecordActionRefused(tool, "call-1", input, tc.refusal, tc.runEnded)
			if got := st.refused["ap-new"]; got != tc.want {
				t.Fatalf("record rewritten to %q, want %q", got, tc.want)
			}
			if len(st.ctxErrs) != 1 || st.ctxErrs[0] != nil {
				t.Fatalf("refusal written on a context with err %v, want a live one", st.ctxErrs)
			}
			ev := eventNamed(sink, "tool.action_record_settled")
			if ev == nil || ev["approval_id"] != "ap-new" || ev["result_text"] != store.RefusedRecordText(tc.want) || ev["is_err"] != true || ev["user_email"] != "u@e.com" {
				t.Fatalf("live event = %v", ev)
			}
			if _, notRun := ev["not_run"]; notRun != tc.runEnded {
				t.Fatalf("live event not_run present = %v, want %v", notRun, tc.runEnded)
			}
			// Settled once: a second refusal, or a result, changes nothing.
			delete(st.refused, "ap-new")
			a.RecordActionRefused(tool, "call-1", input, tc.refusal, tc.runEnded)
			a.RecordActionResult(tool, "call-1", input, `{"ok":true}`, agentcore.ActionFailed)
			if len(st.refused)+len(st.cards)+len(st.failed)+len(st.unknown) != 0 {
				t.Fatalf("a settled record changed again: refused %v, cards %v, failed %v, unknown %v", st.refused, st.cards, st.failed, st.unknown)
			}
		})
	}
}

// The record's outcome card is owed after the turn ends too: a call that was
// running when its turn was stopped has run, and its result's card is stored
// on a live context rather than failing on the turn's.
func TestRecordActionResult_StoresTheCardAfterTheTurnEnded(t *testing.T) {
	useResultCardPolicy(t)
	turnCtx, stop := context.WithCancel(context.Background())
	st := &ctxCardStore{}
	a := &approvalStager{ctx: turnCtx, store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
	if err := a.RecordAction("mcp_deal_sheet_next_campaign_id", "call-1", `{}`, ""); err != nil {
		t.Fatal(err)
	}
	stop()
	a.RecordActionResult("mcp_deal_sheet_next_campaign_id", "call-1", `{}`,
		`{"campaign_id": "ELC07375", "result_card": {"outcome": "done", "title": "Campaign ID ELC07375 allocated", "items": []}}`, agentcore.ActionSucceeded)
	if st.cards["ap-new"] == "" || st.ctxErr != nil {
		t.Fatalf("card stored = %q on a context with err %v, want it stored on a live one", st.cards["ap-new"], st.ctxErr)
	}
}

// ctxCardStore is a recordStageStore that fails a card write on an ended
// context, as the database does.
type ctxCardStore struct {
	recordStageStore
	ctxErr error
}

func (s *ctxCardStore) SetApprovalResultCard(ctx context.Context, user, id, card string) (bool, error) {
	if s.ctxErr = ctx.Err(); s.ctxErr != nil {
		return false, s.ctxErr
	}
	return s.recordStageStore.SetApprovalResultCard(ctx, user, id, card)
}

// autonomousStagerOn is an Autonomous-mode stager on the real store, for a new
// conversation of user's, on the turn context turnCtx. It configures a
// critical tool Autonomous mode records, mcp_deals_execute_plan.
func autonomousStagerOn(turnCtx context.Context, t *testing.T, s *Server, user string, sink *eventSink) *approvalStager {
	t.Helper()
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:          []string{"execute_plan"},
		CriticalToolNoSessionApproval: []string{"execute_plan"},
	})
	conv, err := s.concreteStore(t).CreateConversation(context.Background(), user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	return &approvalStager{
		ctx:              turnCtx,
		store:            s.store,
		conversationID:   conv.ID,
		userEmail:        user,
		sink:             sink,
		convApprovalMode: store.ConversationApprovalAutonomous,
		liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
	}
}

// stageReceipt stages an Autonomous receipt for the call and returns its row's
// id.
func stageReceipt(t *testing.T, a *approvalStager, sink *eventSink, callID, input string) string {
	t.Helper()
	sink.names, sink.payloads = nil, nil
	got, err := a.Stage("mcp_deals_execute_plan", callID, input)
	if err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("Stage = (%q, %v), want RecordedSentinel", got, err)
	}
	approvalID, _ := eventNamed(sink, "tool.action_recorded")["approval_id"].(string)
	if approvalID == "" {
		t.Fatal("no receipt recorded")
	}
	return approvalID
}

// An Autonomous receipt, on the real store: Stage records the call as running
// without asking (it has not run yet, so a reload reads it as running, not as
// a success), then the call is refused before it runs, or runs and succeeds,
// or runs and fails, or runs with an outcome that leaves open whether it took
// effect. The approvals row says what became of the call, and so does every
// reader of it, live and after a reload: a success, a failed outcome, flagged
// not run when the run's end refused it, or an outcome not recorded, whose
// text says it is unknown. It stays a record (recorded), since no one decided
// it.
func TestAnAutonomousReceiptSaysWhatBecameOfItsCall(t *testing.T) {
	const user = "alice@example.com"
	const input = `{"plan_id":"p1"}`
	s := serverFixture(t)
	seedUsers(t, s, user)
	ctx := context.Background()
	const running = "Running without asking: this chat is in Autonomous mode."
	const record = "Ran without asking: this chat is in Autonomous mode."
	failed := sql.NullBool{Bool: true, Valid: true}
	for _, tc := range []struct {
		name, callID string
		// settle tells the stager what became of the call.
		settle   func(a *approvalStager, callID string)
		wantText string
		// wantErr is the row's is_err: a success or a failure, or not valid
		// for an outcome not recorded.
		wantErr  sql.NullBool
		runEnded bool
	}{
		{name: "it ran and succeeded", callID: "call-ran",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionResult("mcp_deals_execute_plan", callID, input, `{"success":true}`, agentcore.ActionSucceeded)
			},
			wantText: record, wantErr: sql.NullBool{Valid: true}},
		{name: "the run ended", callID: "call-stop", runEnded: true,
			settle: func(a *approvalStager, callID string) {
				a.RecordActionRefused("mcp_deals_execute_plan", callID, input, agentcore.NotRunRefusal, true)
			},
			wantText: "Approved without asking. " + agentcore.NotRunRefusal, wantErr: failed},
		{name: "the argument check refused it", callID: "call-args",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionRefused("mcp_deals_execute_plan", callID, input, "invalid arguments: unexpected end of JSON input", false)
			},
			wantText: "Approved without asking. invalid arguments: unexpected end of JSON input", wantErr: failed},
		{name: "it ran and failed", callID: "call-failed",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionResult("mcp_deals_execute_plan", callID, input, `{"success":false,"error":"HTTP 409"}`, agentcore.ActionFailed)
			},
			wantText: record, wantErr: failed},
		{name: "it ran and its outcome is unknown", callID: "call-unknown",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionResult("mcp_deals_execute_plan", callID, input, "Error calling mcp_deals_execute_plan: connection reset by peer", agentcore.ActionOutcomeUnknown)
			},
			wantText: "Ran without asking, outcome unknown: this chat is in Autonomous mode."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, stop := context.WithCancel(context.Background())
			defer stop()
			sink := &eventSink{}
			a := autonomousStagerOn(turnCtx, t, s, user, sink)
			approvalID := stageReceipt(t, a, sink, tc.callID, input)
			if recorded := eventNamed(sink, "tool.action_recorded"); recorded["result_text"] != running || recorded["record_running"] != true {
				t.Fatalf("receipt = %v", recorded)
			}
			// Before its call returns, the receipt reads as running on a
			// reload: neither a success nor a failure.
			if card := reloadedCard(t, s, user, approvalID, a.conversationID); card["recorded"] != true ||
				card["record_running"] != true || card["result_text"] != running || card["is_err"] != nil || card["execution_unknown"] != nil || card["executing"] != nil {
				t.Fatalf("running receipt reloads as %v, want a running record", card)
			}
			// The turn has ended by the time the record is settled.
			stop()
			tc.settle(a, tc.callID)

			row, err := s.store.GetApproval(ctx, user, approvalID)
			if err != nil || row == nil {
				t.Fatalf("GetApproval: %v %v", row, err)
			}
			if row.Status != "approved" || row.IsErr != tc.wantErr || row.ResultText != tc.wantText {
				t.Fatalf("row = status %q is_err %+v result %q, want approved, is_err %+v, with %q", row.Status, row.IsErr, row.ResultText, tc.wantErr, tc.wantText)
			}
			cards := s.formatResolvedApprovalCards([]store.Approval{*row}, a.conversationID, false, true)
			if len(cards) != 1 {
				t.Fatalf("resolved cards = %v", cards)
			}
			card := cards[0]
			if card["recorded"] != true || card["result_text"] != tc.wantText || card["record_running"] != nil {
				t.Fatalf("resolved card = %v, want a settled record with the row's text", card)
			}
			event := "tool.action_record_settled"
			if tc.wantErr.Valid && !tc.wantErr.Bool {
				event = "tool.action_record_ran"
			}
			ev := eventNamed(sink, event)
			if ev == nil || ev["approval_id"] != approvalID || ev["result_text"] != tc.wantText {
				t.Fatalf("live event %s = %v, want the row's text %q", event, ev, tc.wantText)
			}
			checkSettledReceipt(t, card, ev, tc.wantErr, tc.runEnded)
		})
	}
}

// reloadedCard reads the user's approval approvalID back as a reload shows it.
func reloadedCard(t *testing.T, s *Server, user, approvalID, convID string) map[string]any {
	t.Helper()
	row, err := s.store.GetApproval(context.Background(), user, approvalID)
	if err != nil || row == nil {
		t.Fatalf("GetApproval: %v %v", row, err)
	}
	return s.formatResolvedApprovalCards([]store.Approval{*row}, convID, false, true)[0]
}

// checkSettledReceipt checks a settled receipt's reloaded card and live event
// say what became of its call: a success (wantErr false), a failure (true,
// not run when the run ended) or an unknown outcome (not valid).
func checkSettledReceipt(t *testing.T, card, ev map[string]any, wantErr sql.NullBool, runEnded bool) {
	t.Helper()
	if wantErr.Valid && !wantErr.Bool {
		if card["is_err"] != false || card["execution_unknown"] != nil || card["not_run"] != nil {
			t.Fatalf("%v: want a success", card)
		}
		if ev["is_err"] != nil || ev["execution_unknown"] != nil || ev["not_run"] != nil {
			t.Fatalf("%v: want a success", ev)
		}
		return
	}
	for _, view := range []map[string]any{card, ev} {
		if !wantErr.Valid {
			if view["execution_unknown"] != true || view["is_err"] != nil {
				t.Fatalf("%v: want an unknown outcome, neither a success nor a failure", view)
			}
			continue
		}
		if view["is_err"] != true || view["execution_unknown"] != nil {
			t.Fatalf("%v: want a failed outcome", view)
		}
		if _, notRun := view["not_run"]; notRun != runEnded {
			t.Fatalf("%v: not_run present = %v, want %v", view, notRun, runEnded)
		}
	}
}

// TestARefusalUnderAReusedCallIDRewritesOnlyItsOwnRecord (review of #2458), on
// the real store: two receipts for one tool and input (call_0, call_1) whose
// results have not reached the stager, then a receipt under the reused call_0
// for another input, which the run's end refuses. Only that third row is
// rewritten as not run; the first call_0, which ran, keeps its record, and is
// settled by its own result when that comes. Before, the stager paired a
// refusal with the oldest record under the call id, and rewrote the row of
// the call that ran.
func TestARefusalUnderAReusedCallIDRewritesOnlyItsOwnRecord(t *testing.T) {
	const user = "bob@example.com"
	const in1, in2 = `{"plan_id":"p1"}`, `{"plan_id":"p2"}`
	s := serverFixture(t)
	seedUsers(t, s, user)
	ctx := context.Background()
	sink := &eventSink{}
	a := autonomousStagerOn(ctx, t, s, user, sink)
	rowA := stageReceipt(t, a, sink, "call_0", in1)
	rowB := stageReceipt(t, a, sink, "call_1", in1)
	rowC := stageReceipt(t, a, sink, "call_0", in2)
	a.RecordActionRefused("mcp_deals_execute_plan", "call_0", in2, agentcore.NotRunRefusal, true)
	a.RecordActionResult("mcp_deals_execute_plan", "call_0", in1, `{"success":false}`, agentcore.ActionFailed)
	const record = "Ran without asking: this chat is in Autonomous mode."
	failed := sql.NullBool{Valid: true, Bool: true}
	for _, want := range []struct {
		id, text string
		isErr    sql.NullBool
	}{
		{rowA, record, failed},
		// Its result has not come: still running.
		{rowB, "Running without asking: this chat is in Autonomous mode.", sql.NullBool{}},
		{rowC, store.RefusedRecordText(agentcore.NotRunRefusal), failed},
	} {
		row, err := s.store.GetApproval(ctx, user, want.id)
		if err != nil || row == nil {
			t.Fatalf("GetApproval(%s): %v %v", want.id, row, err)
		}
		if row.ResultText != want.text || row.IsErr != want.isErr {
			t.Errorf("row %s = %q is_err %+v, want %q is_err %+v", want.id, row.ResultText, row.IsErr, want.text, want.isErr)
		}
	}
}

// abandonStore is a refusedRecordStore whose resolution as a running record
// fails, as it does when the turn ends between creating a record's row and
// resolving it. It keeps every resolution, and the state of the context each
// ran on.
type abandonStore struct {
	refusedRecordStore
	resolved       []string
	resolveCtxErrs []error
}

func (s *abandonStore) ResolveApprovalAsRunningRecord(ctx context.Context, _, id, result string) error {
	s.resolved = append(s.resolved, id+" approved "+result)
	s.resolveCtxErrs = append(s.resolveCtxErrs, ctx.Err())
	return fmt.Errorf("resolve approval: %w", context.Canceled)
}

func (s *abandonStore) ResolveApproval(ctx context.Context, _, id, status, result string) error {
	s.resolved = append(s.resolved, id+" "+status+" "+result)
	s.resolveCtxErrs = append(s.resolveCtxErrs, ctx.Err())
	return nil
}

// A record whose row was created but could not be resolved as the record
// (the turn ended between the two writes) is not left pending: a pending row
// is a card the person could approve, which would run the action. The row is
// declined on a context the turn's end does not cancel, with the text that
// marks it a record that was not run, and the call is not tracked as
// recorded. Both a notify-mode record and an Autonomous receipt.
func TestARecordThatCouldNotBeWrittenLeavesNoPendingCard(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	for _, tc := range []struct {
		name   string
		call   recordKey
		record func(a *approvalStager) error
	}{
		{name: "a notify-mode record", call: recordKey{toolCallID: "call-1", tool: "mcp_pages_deploy_page", rawInput: `{"slug":"s"}`},
			record: func(a *approvalStager) error {
				return a.RecordAction("mcp_pages_deploy_page", "call-1", `{"slug":"s"}`, "")
			}},
		{name: "an Autonomous receipt", call: recordKey{toolCallID: "call-1", tool: "mcp_deals_execute_plan", rawInput: `{"plan_id":"p1"}`},
			record: func(a *approvalStager) error {
				agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
					CriticalToolSuffixes:          []string{"execute_plan"},
					CriticalToolNoSessionApproval: []string{"execute_plan"},
				})
				a.convApprovalMode = store.ConversationApprovalAutonomous
				a.liveApprovalMode = func(context.Context) string { return store.ConversationApprovalAutonomous }
				return a.recordAutonomousAction("mcp_deals_execute_plan", "call-1", `{"plan_id":"p1"}`, `{"plan_id":"p1"}`)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, stop := context.WithCancel(context.Background())
			stop()
			st := &abandonStore{}
			sink := &eventSink{}
			a := &approvalStager{ctx: turnCtx, store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink}
			if err := tc.record(a); err == nil {
				t.Fatal("the record was reported written")
			}
			if len(st.resolved) != 2 || st.resolved[1] != "ap-new rejected "+abandonedRecordText {
				t.Fatalf("resolutions = %q, want the approval then the row declined", st.resolved)
			}
			if st.resolveCtxErrs[1] != nil {
				t.Fatalf("the row was declined on a context with err %v, want a live one", st.resolveCtxErrs[1])
			}
			if len(st.refused) != 0 {
				t.Fatalf("a declined row was rewritten too: %v", st.refused)
			}
			if ev := eventNamed(sink, "tool.action_recorded"); ev != nil {
				t.Fatalf("a record that was not written was announced: %v", ev)
			}
			if id := a.takeRecord(tc.call); id != "" {
				t.Fatalf("a record that was not written is tracked as %q", id)
			}
		})
	}
}

// resolveFailStore fails a record's resolution on the real store, as the
// turn's end does when it lands between creating a record's row and resolving
// it. commit makes the resolution commit before it reports its error, as a
// write does whose commit the turn's end cancelled while it was answered.
// stop, when set, ends the turn as the resolution fails.
type resolveFailStore struct {
	chatStore
	commit bool
	stop   func()
}

func (s resolveFailStore) ResolveApprovalAsRunningRecord(ctx context.Context, user, id, result string) error {
	if s.commit {
		if err := s.chatStore.ResolveApprovalAsRunningRecord(ctx, user, id, result); err != nil {
			return err
		}
	}
	if s.stop != nil {
		s.stop()
	}
	return fmt.Errorf("resolve approval: %w", context.Canceled)
}

// A record that could not be written reads as not run after a reload, on the
// real store, never as a person's decline or as an action that ran:
//
//   - its row was declined (abandonRecord): a record, rejected, with the
//     unwritten-record text the web reads as not run;
//   - its write had committed although it reported an error: the decline finds
//     nothing pending, so the row, approved and saying it ran, is rewritten
//     as a record whose call was not run, flagged not_run. The turn's end
//     gives it the not-run refusal; a live turn, the unwritten-record one.
func TestARecordThatCouldNotBeWrittenReadsAsNotRun(t *testing.T) {
	const user = "carol@example.com"
	s := serverFixture(t)
	seedUsers(t, s, user)
	ctx := context.Background()
	for _, tc := range []struct {
		name                 string
		commit, turnEnded    bool
		wantStatus, wantText string
	}{
		{name: "declined", turnEnded: true, wantStatus: "rejected", wantText: abandonedRecordText},
		{name: "committed, then the turn ended", commit: true, turnEnded: true,
			wantStatus: "approved", wantText: store.RefusedRecordText(agentcore.NotRunRefusal)},
		{name: "committed, the turn still running", commit: true,
			wantStatus: "approved", wantText: store.RefusedRecordText(unwrittenRecordRefusal)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, stop := context.WithCancel(context.Background())
			defer stop()
			sink := &eventSink{}
			a := autonomousStagerOn(turnCtx, t, s, user, sink)
			failing := resolveFailStore{chatStore: s.store, commit: tc.commit}
			if tc.turnEnded {
				failing.stop = stop
			}
			a.store = failing
			if err := a.recordAutonomousAction("mcp_deals_execute_plan", "call-1", `{"plan_id":"p1"}`, `{"plan_id":"p1"}`); err == nil {
				t.Fatal("the record was reported written")
			}
			rows, err := s.store.ListResolvedApprovals(ctx, user, a.conversationID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("ListResolvedApprovals = %v, %v; want the one row", rows, err)
			}
			row := rows[0]
			if row.Status != tc.wantStatus || row.ResultText != tc.wantText {
				t.Fatalf("row = %q %q, want %q %q", row.Status, row.ResultText, tc.wantStatus, tc.wantText)
			}
			card := s.formatResolvedApprovalCards([]store.Approval{row}, a.conversationID, false, true)[0]
			if card["recorded"] != true {
				t.Fatalf("card = %v, want a record", card)
			}
			if tc.wantStatus == "approved" && (card["is_err"] != true || card["not_run"] != true) {
				t.Fatalf("card = %v, want a record whose call was not run", card)
			}
		})
	}
}

// One call (its id, tool and input) can have more than one record only when a
// provider repeats it whole: those settle oldest first, and once. A reused id
// with another input is another call, with records of its own.
func TestRecordsOfOneCallSettleInOrder(t *testing.T) {
	a := &approvalStager{}
	first := recordKey{toolCallID: "call-1", tool: "mcp_x_y", rawInput: `{"a":1}`}
	other := recordKey{toolCallID: "call-1", tool: "mcp_x_y", rawInput: `{"a":2}`}
	a.trackRecord(first, "ap-1", "Running without asking: 1")
	a.trackRecord(other, "ap-other", "Running without asking: other")
	a.trackRecord(first, "ap-2", "Running without asking: 2")
	for _, want := range []string{"ap-1", "ap-2", ""} {
		if got := a.takeRecord(first); got != want {
			t.Fatalf("takeRecord = %q, want %q", got, want)
		}
	}
	if got := a.recordText("ap-2"); got != "Running without asking: 2" || a.recordText("ap-2") != "" {
		t.Fatalf("recordText(ap-2) = %q, want its text, once", got)
	}
	if got := a.takeRecord(other); got != "ap-other" || len(a.recordIDs) != 0 {
		t.Fatalf("takeRecord(other) = %q, records left %v", got, a.recordIDs)
	}
	// A record its own writer settles is forgotten, and only that one.
	a.trackRecord(first, "ap-3", "x")
	a.trackRecord(first, "ap-4", "y")
	if !a.untrackRecord(first, "ap-3") || a.untrackRecord(first, "ap-3") || a.untrackRecord(other, "ap-4") {
		t.Fatal("untrackRecord forgets the named row of the named call, once")
	}
	if got := a.takeRecord(first); got != "ap-4" || a.recordText("ap-3") != "" {
		t.Fatalf("takeRecord after untrack = %q", got)
	}
}

// An Autonomous self-addressed email whose body and attachments are named by
// file is stored materialized (content_file inlined, attachment paths made
// absolute), but its call's result and refusal come back with the input the
// model wrote. The receipt is settled by that input: a send that failed, had
// an unknown outcome, or was refused before it ran does not stay "sent".
func TestAnAutonomousEmailReceiptIsSettledByTheCallsOwnInput(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	const convID = "conv_email_receipt_input"
	convDir := tools.WorkspaceDirForConversation(convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(convDir) })
	if err := os.WriteFile(filepath.Join(convDir, "digest.html"), []byte("<p>Daily owner digest</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "report.csv"), []byte("deal,spend\nd1,100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const tool = "mcp_ses_outbound_send_email"
	const input = `{"to":["alice@example.com"],"subject":"Morning Digest","content_file":"digest.html",` +
		`"attachments":[{"filename":"report.csv","path":"report.csv"}]}`
	for _, tc := range []struct {
		name   string
		settle func(a *approvalStager)
		check  func(st *refusedRecordStore) bool
	}{
		{"failed", func(a *approvalStager) {
			a.RecordActionResult(tool, "call_self", input, `{"status_code":400}`, agentcore.ActionFailed)
		}, func(st *refusedRecordStore) bool { return slices.Equal(st.failed, []string{"ap-new"}) }},
		{"outcome unknown", func(a *approvalStager) {
			a.RecordActionResult(tool, "call_self", input, `{"status_code":503}`, agentcore.ActionOutcomeUnknown)
		}, func(st *refusedRecordStore) bool { return slices.Equal(st.unknown, []string{"ap-new"}) }},
		{"refused before it ran", func(a *approvalStager) {
			a.RecordActionRefused(tool, "call_self", input, agentcore.NotRunRefusal, true)
		}, func(st *refusedRecordStore) bool { return st.refused["ap-new"] == agentcore.NotRunRefusal }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &refusedRecordStore{}
			a := &approvalStager{
				ctx:              context.Background(),
				store:            st,
				conversationID:   convID,
				userEmail:        "alice@example.com",
				sink:             &eventSink{},
				convApprovalMode: store.ConversationApprovalAutonomous,
				liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
			}
			got, err := a.Stage(tool, "call_self", input)
			if err != nil || got != agentcore.RecordedSentinel {
				t.Fatalf("Stage = (%q, %v), want RecordedSentinel", got, err)
			}
			// The row holds the materialized arguments, not the call's own.
			if st.created == nil || st.created.ArgsJSON == input || !strings.Contains(st.created.ArgsJSON, "Daily owner digest") {
				t.Fatalf("stored args = %v, want the materialized email", st.created)
			}
			tc.settle(a)
			if !tc.check(st) {
				t.Fatalf("receipt not settled: failed=%v unknown=%v refused=%v", st.failed, st.unknown, st.refused)
			}
		})
	}
}

// Every event a record sends reaches only the person whose turn wrote it: in
// a Multiplayer chat another viewer never gets it, and its owner gets it
// without the user_email tag (sanitizeTurnEventForViewer). An event missing
// from that list would go to every viewer as it was emitted.
func TestRecordEventsStayWithTheirUser(t *testing.T) {
	t.Parallel()
	const owner, mate = "owner@example.com", "mate@example.com"
	for _, name := range []string{"tool.action_recorded", "tool.action_record_ran", "tool.action_record_card", "tool.action_record_settled"} {
		data := []byte(`{"approval_id":"ap-1","tool":"mcp_pages_deploy_page","result_text":"Ran without asking: x","user_email":"` + owner + `"}`)
		if out, ok := sanitizeTurnEventForViewer(name, data, mate, owner); ok {
			t.Errorf("%s reached another viewer: %s", name, out)
		}
		out, ok := sanitizeTurnEventForViewer(name, data, owner, owner)
		if !ok || strings.Contains(string(out), "user_email") || !strings.Contains(string(out), "ap-1") {
			t.Errorf("%s to its own user = %s, %v; want it without the tag", name, out, ok)
		}
	}
}
