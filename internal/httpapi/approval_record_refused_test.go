package httpapi

import (
	"context"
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
// the live card is told. The run's end makes it not run; any other refusal
// is the failure it reads as. A call the stager recorded nothing for changes
// nothing.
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
			ev := eventNamed(sink, "tool.action_record_refused")
			if ev == nil || ev["approval_id"] != "ap-new" || ev["result_text"] != tc.want || ev["is_err"] != true || ev["user_email"] != "u@e.com" {
				t.Fatalf("live event = %v", ev)
			}
			if _, notRun := ev["not_run"]; notRun != tc.runEnded {
				t.Fatalf("live event not_run present = %v, want %v", notRun, tc.runEnded)
			}
			// Settled once: a second refusal, or a result, changes nothing.
			delete(st.refused, "ap-new")
			a.RecordActionRefused("mcp_pages_deploy_page", "call-1", tc.refusal, tc.runEnded)
			a.RecordActionResult("mcp_pages_deploy_page", "call-1", `{"ok":true}`, true)
			if len(st.refused)+len(st.cards) != 0 {
				t.Fatalf("a settled record changed again: refused %v, cards %v", st.refused, st.cards)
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
// without asking, then the call is refused before it runs. The approvals row
// stops saying it ran, and so does every reader of it: a reload's resolved
// card is a failed outcome, not a record, flagged not run when the run's end
// refused it.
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
	for _, tc := range []struct {
		name, callID, refusal string
		runEnded              bool
	}{
		{name: "the run ended", callID: "call-stop", refusal: agentcore.NotRunRefusal, runEnded: true},
		{name: "the argument check refused it", callID: "call-args", refusal: "invalid arguments: unexpected end of JSON input"},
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
			if approvalID == "" {
				t.Fatalf("no receipt recorded: %v", recorded)
			}
			if tc.runEnded {
				stop()
			}
			a.RecordActionRefused("mcp_deals_execute_plan", tc.callID, tc.refusal, tc.runEnded)

			row, err := s.store.GetApproval(ctx, user, approvalID)
			if err != nil || row == nil {
				t.Fatalf("GetApproval: %v %v", row, err)
			}
			if row.Status != "approved" || !row.IsErr.Valid || !row.IsErr.Bool || row.ResultText != tc.refusal {
				t.Fatalf("row = status %q is_err %+v result %q, want approved, failed, with the refusal", row.Status, row.IsErr, row.ResultText)
			}
			cards := s.formatResolvedApprovalCards([]store.Approval{*row}, conv.ID, false, true)
			if len(cards) != 1 {
				t.Fatalf("resolved cards = %v", cards)
			}
			card := cards[0]
			if card["recorded"] != false || card["is_err"] != true || card["result_text"] != tc.refusal {
				t.Fatalf("resolved card = %v, want a failed outcome, not a record", card)
			}
			if _, notRun := card["not_run"]; notRun != tc.runEnded {
				t.Fatalf("resolved card not_run present = %v, want %v (card %v)", notRun, tc.runEnded, card)
			}
			ev := eventNamed(sink, "tool.action_record_refused")
			if ev == nil || ev["approval_id"] != approvalID {
				t.Fatalf("live event = %v", ev)
			}
		})
	}
}
