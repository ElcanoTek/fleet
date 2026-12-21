package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Every tool.approval_superseded names the cards it rejected (approval_ids,
// supersededEvent): a client marks only those, so a mid-turn reload's replay
// of the event cannot cancel the card staged after it (docs/APPROVAL-CARDS.md).

// supersededIDs returns the approval_ids of the one tool.approval_superseded
// event a sink holds.
func supersededIDs(t *testing.T, sink *eventSink) []string {
	t.Helper()
	ev := eventNamed(sink, "tool.approval_superseded")
	if ev == nil {
		t.Fatalf("no tool.approval_superseded in %v", sink.names)
	}
	ids, _ := ev["approval_ids"].([]string)
	return ids
}

// The connector paths, through the turn's stager or, with none, on the turn's
// buffer tagged with whose cards they were.
func TestConnectorSupersedeNamesTheCards(t *testing.T) {
	t.Parallel()

	sink := &eventSink{}
	a := &approvalStager{ctx: context.Background(), conversationID: "c1", userEmail: "u@e.com", sink: sink}
	emitConnectorsSuperseded(a, nil, "u@e.com", []string{"ap-1", "ap-2"})
	if got := supersededIDs(t, sink); !slices.Equal(got, []string{"ap-1", "ap-2"}) {
		t.Fatalf("through the stager approval_ids = %v, want [ap-1 ap-2]", got)
	}

	buf := newTurnBuffer("c1", "turn-1")
	emitConnectorsSuperseded(nil, buf, "u@e.com", []string{"ap-3"})
	if len(buf.events) != 1 || buf.events[0].Name != "tool.approval_superseded" {
		t.Fatalf("buffer events = %+v, want one tool.approval_superseded", buf.events)
	}
	var ev struct {
		Tool        string   `json:"tool"`
		Count       int      `json:"count"`
		ApprovalIDs []string `json:"approval_ids"`
		UserEmail   string   `json:"user_email"`
	}
	if err := json.Unmarshal(buf.events[0].Data, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Tool != tools.EnableMCPConnectorsToolName || ev.Count != 1 || !slices.Equal(ev.ApprovalIDs, []string{"ap-3"}) || ev.UserEmail != "u@e.com" {
		t.Fatalf("buffered event = %+v, want the connector tool, count 1, [ap-3], tagged u@e.com", ev)
	}

	// Nothing superseded, nothing sent.
	quiet := &eventSink{}
	emitConnectorsSuperseded(&approvalStager{ctx: context.Background(), sink: quiet}, nil, "u@e.com", nil)
	if len(quiet.names) != 0 {
		t.Fatalf("events = %v, want none", quiet.names)
	}
}

// supersedingSuggestionStore reports the older suggestion cards it rejected.
type supersedingSuggestionStore struct {
	frozenSuggestionStore
	superseded []string
}

func (s *supersedingSuggestionStore) SupersedePendingApprovals(context.Context, string, string, string, ...string) ([]string, error) {
	return s.superseded, nil
}

// A new model suggestion replaces the older one and names it.
func TestSuggestionSupersedeNamesTheCards(t *testing.T) {
	original := agentcore.CurrentAdvancedModel()
	t.Cleanup(func() { agentcore.SetAdvancedModel(original) })
	agentcore.SetAdvancedModel("model/approved")
	st := &supersedingSuggestionStore{superseded: []string{"ap-older"}}
	sink := &eventSink{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c", userEmail: "u", sink: sink}
	if _, _, err := a.StageSuggestion("complex task"); err != nil {
		t.Fatal(err)
	}
	if got := supersededIDs(t, sink); !slices.Equal(got, []string{"ap-older"}) {
		t.Fatalf("approval_ids = %v, want [ap-older]", got)
	}
}

// An Autonomous receipt announces itself once: one tool.action_recorded and
// one tool.auto_resolved, both from recordAutonomousAction, before it hands
// the record over. Both writers of a receipt: a bundle critical tool, and an
// email the chat's owner sends to themself.
func TestAnAutonomousReceiptIsAnnouncedOnce(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:          []string{"execute_plan"},
		CriticalToolNoSessionApproval: []string{"execute_plan"},
	})
	for _, tc := range []struct{ name, tool, input string }{
		{"a bundle critical tool", "mcp_openx_ox_execute_plan", `{"plan_id":"p1"}`},
		{"an email to the chat's owner", "mcp_sendgrid_send_email", `{"to_email":"alice@example.com","subject":"Check-in","content":"<p>Status</p>"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &eventSink{}
			a := &approvalStager{
				ctx:              context.Background(),
				store:            &recordStageStore{},
				conversationID:   "c1",
				userEmail:        "alice@example.com",
				sink:             sink,
				convApprovalMode: store.ConversationApprovalAutonomous,
				liveApprovalMode: func(context.Context) string { return store.ConversationApprovalAutonomous },
			}
			got, err := a.Stage(tc.tool, "call-1", tc.input)
			if err != nil || got != agentcore.RecordedSentinel {
				t.Fatalf("Stage = %q, %v; want RecordedSentinel", got, err)
			}
			counts := map[string]int{}
			for _, n := range sink.names {
				counts[n]++
			}
			if counts["tool.action_recorded"] != 1 || counts["tool.auto_resolved"] != 1 {
				t.Fatalf("events = %v, want one tool.action_recorded and one tool.auto_resolved", sink.names)
			}
		})
	}
}
