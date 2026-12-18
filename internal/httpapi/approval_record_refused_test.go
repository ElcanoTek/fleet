package httpapi

import (
	"context"
	"fmt"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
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
// it not run; any other refusal is the failure it reads as. A call the stager
// recorded nothing for changes nothing.
func TestRecordActionRefused_RewritesTheRecordOnce(t *testing.T) {
	useResultCardPolicy(t)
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
			if err := a.RecordAction("mcp_pages_deploy_page", "call-1", `{"slug":"s"}`, ""); err != nil {
				t.Fatal(err)
			}
			a.RecordActionRefused("mcp_pages_deploy_page", "call-unknown", tc.refusal, tc.runEnded)
			if len(st.refused) != 0 {
				t.Fatalf("an unknown call id rewrote %v", st.refused)
			}
			// The turn has ended by the time the refusal is written.
			stop()
			a.RecordActionRefused("mcp_pages_deploy_page", "call-1", tc.refusal, tc.runEnded)
			if got := st.refused["ap-new"]; got != tc.want {
				t.Fatalf("record rewritten to %q, want %q", got, tc.want)
			}
			if len(st.ctxErrs) != 1 || st.ctxErrs[0] != nil {
				t.Fatalf("refusal written on a context with err %v, want a live one", st.ctxErrs)
			}
			ev := eventNamed(sink, "tool.action_record_failed")
			if ev == nil || ev["approval_id"] != "ap-new" || ev["result_text"] != store.RefusedRecordText(tc.want) || ev["is_err"] != true || ev["user_email"] != "u@e.com" {
				t.Fatalf("live event = %v", ev)
			}
			if _, notRun := ev["not_run"]; notRun != tc.runEnded {
				t.Fatalf("live event not_run present = %v, want %v", notRun, tc.runEnded)
			}
			// Settled once: a second refusal, or a result, changes nothing.
			delete(st.refused, "ap-new")
			a.RecordActionRefused("mcp_pages_deploy_page", "call-1", tc.refusal, tc.runEnded)
			a.RecordActionResult("mcp_pages_deploy_page", "call-1", `{"ok":true}`, false)
			if len(st.refused)+len(st.cards)+len(st.failed) != 0 {
				t.Fatalf("a settled record changed again: refused %v, cards %v, failed %v", st.refused, st.cards, st.failed)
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
	a.RecordActionResult("mcp_deal_sheet_next_campaign_id", "call-1",
		`{"campaign_id": "ELC07375", "result_card": {"outcome": "done", "title": "Campaign ID ELC07375 allocated", "items": []}}`, true)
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

// An Autonomous receipt, on the real store: Stage records the call as run
// without asking, then the call is refused before it runs, or runs and fails.
// The approvals row stops saying the action ran, and so does every reader of
// it, live and after a reload: a failed outcome, flagged not run when the
// run's end refused it. It stays a record (recorded), since no one decided
// it, and a refused row says so in its text, which keeps a record's prefix.
func TestAnAutonomousReceiptRefusedBeforeItRanSaysSo(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:          []string{"execute_plan"},
		CriticalToolNoSessionApproval: []string{"execute_plan"},
	})
	const user = "alice@example.com"
	s := serverFixture(t)
	seedUsers(t, s, user)
	ctx := context.Background()
	conv, err := s.concreteStore(t).CreateConversation(ctx, user, "t", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	const record = "Ran without asking: this chat is in Autonomous mode."
	for _, tc := range []struct {
		name, callID string
		// settle tells the stager what became of the call.
		settle   func(a *approvalStager, callID string)
		wantText string
		runEnded bool
	}{
		{name: "the run ended", callID: "call-stop", runEnded: true,
			settle: func(a *approvalStager, callID string) {
				a.RecordActionRefused("mcp_deals_execute_plan", callID, agentcore.NotRunRefusal, true)
			},
			wantText: "Approved without asking. " + agentcore.NotRunRefusal},
		{name: "the argument check refused it", callID: "call-args",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionRefused("mcp_deals_execute_plan", callID, "invalid arguments: unexpected end of JSON input", false)
			},
			wantText: "Approved without asking. invalid arguments: unexpected end of JSON input"},
		{name: "it ran and failed", callID: "call-failed",
			settle: func(a *approvalStager, callID string) {
				a.RecordActionResult("mcp_deals_execute_plan", callID, `{"error":"upstream 500"}`, false)
			},
			wantText: record},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, stop := context.WithCancel(context.Background())
			defer stop()
			sink := &eventSink{}
			a := &approvalStager{
				ctx:              turnCtx,
				store:            s.store,
				conversationID:   conv.ID,
				userEmail:        user,
				sink:             sink,
				convApprovalMode: store.ConversationApprovalAutonomous,
				liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
			}
			got, err := a.Stage("mcp_deals_execute_plan", tc.callID, `{"plan_id":"p1"}`)
			if err != nil || got != agentcore.RecordedSentinel {
				t.Fatalf("Stage = (%q, %v), want RecordedSentinel", got, err)
			}
			recorded := eventNamed(sink, "tool.action_recorded")
			approvalID, _ := recorded["approval_id"].(string)
			if approvalID == "" || recorded["result_text"] != record {
				t.Fatalf("no receipt recorded: %v", recorded)
			}
			// The turn has ended by the time the record is settled.
			stop()
			tc.settle(a, tc.callID)

			row, err := s.store.GetApproval(ctx, user, approvalID)
			if err != nil || row == nil {
				t.Fatalf("GetApproval: %v %v", row, err)
			}
			if row.Status != "approved" || !row.IsErr.Valid || !row.IsErr.Bool || row.ResultText != tc.wantText {
				t.Fatalf("row = status %q is_err %+v result %q, want approved, failed, with %q", row.Status, row.IsErr, row.ResultText, tc.wantText)
			}
			cards := s.formatResolvedApprovalCards([]store.Approval{*row}, conv.ID, false, true)
			if len(cards) != 1 {
				t.Fatalf("resolved cards = %v", cards)
			}
			card := cards[0]
			if card["recorded"] != true || card["is_err"] != true || card["result_text"] != tc.wantText {
				t.Fatalf("resolved card = %v, want a failed outcome that is still a record", card)
			}
			if _, notRun := card["not_run"]; notRun != tc.runEnded {
				t.Fatalf("resolved card not_run present = %v, want %v (card %v)", notRun, tc.runEnded, card)
			}
			ev := eventNamed(sink, "tool.action_record_failed")
			if ev == nil || ev["approval_id"] != approvalID || ev["is_err"] != true {
				t.Fatalf("live event = %v", ev)
			}
			if text, ok := ev["result_text"]; ok && text != tc.wantText {
				t.Fatalf("live event result_text = %q, want the row's %q", text, tc.wantText)
			}
			if _, notRun := ev["not_run"]; notRun != tc.runEnded {
				t.Fatalf("live event not_run present = %v, want %v", notRun, tc.runEnded)
			}
		})
	}
}

// abandonStore is a recordStageStore whose approved resolution fails, as it
// does when the turn ends between creating a record's row and resolving it.
// It keeps every resolution, and the state of the context each ran on.
type abandonStore struct {
	recordStageStore
	resolved []string
	ctxErrs  []error
}

func (s *abandonStore) ResolveApproval(ctx context.Context, _, id, status, result string) error {
	s.resolved = append(s.resolved, id+" "+status+" "+result)
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	if status == "approved" {
		return fmt.Errorf("resolve approval: %w", context.Canceled)
	}
	return nil
}

// A record whose row was created but could not be resolved as the record
// (the turn ended between the two writes) is not left pending: a pending row
// is a card the person could approve, which would run the action. The row is
// declined on a context the turn's end does not cancel, and the call is not
// tracked as recorded. Both a notify-mode record and an Autonomous receipt.
func TestARecordThatCouldNotBeWrittenLeavesNoPendingCard(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	for _, tc := range []struct {
		name   string
		record func(a *approvalStager) error
	}{
		{name: "a notify-mode record", record: func(a *approvalStager) error {
			return a.RecordAction("mcp_pages_deploy_page", "call-1", `{"slug":"s"}`, "")
		}},
		{name: "an Autonomous receipt", record: func(a *approvalStager) error {
			agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
				CriticalToolSuffixes:          []string{"execute_plan"},
				CriticalToolNoSessionApproval: []string{"execute_plan"},
			})
			a.convApprovalMode = store.ConversationApprovalAutonomous
			a.liveApprovalMode = func(context.Context) string { return store.ConversationApprovalAutonomous }
			return a.recordAutonomousAction("mcp_deals_execute_plan", "call-1", `{"plan_id":"p1"}`)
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
			if st.ctxErrs[1] != nil {
				t.Fatalf("the row was declined on a context with err %v, want a live one", st.ctxErrs[1])
			}
			if isNotifyRecordResult(abandonedRecordText) {
				t.Fatalf("the declined row reads as a record: %q", abandonedRecordText)
			}
			if ev := eventNamed(sink, "tool.action_recorded"); ev != nil {
				t.Fatalf("a record that was not written was announced: %v", ev)
			}
			if id := a.takeRecord("call-1"); id != "" {
				t.Fatalf("a record that was not written is tracked as %q", id)
			}
		})
	}
}

// A provider may reuse a call id: each record under it is settled by its own
// call, oldest first, and once.
func TestRecordsUnderOneCallIDSettleInOrder(t *testing.T) {
	a := &approvalStager{}
	a.trackRecord("call-1", "ap-1")
	a.trackRecord("call-1", "ap-2")
	a.trackRecord("", "ap-none")
	for _, want := range []string{"ap-1", "ap-2", ""} {
		if got := a.takeRecord("call-1"); got != want {
			t.Fatalf("takeRecord = %q, want %q", got, want)
		}
	}
	if len(a.recordIDs) != 0 {
		t.Fatalf("records left tracked: %v", a.recordIDs)
	}
}
