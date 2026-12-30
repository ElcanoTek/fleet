package httpapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

// supersedeBatchStore records every supersede call (tool and kept card ids) and
// hands out a fresh card id per staged call.
type supersedeBatchStore struct {
	chatStore
	n          int
	tools      []string
	keeps      [][]string
	superseded int64
	failOnce   bool
	// status and tool are each card's, as the real store would hold them:
	// a supersede rejects the tool's pending cards not kept.
	status map[string]string
	tool   map[string]string
}

func (s *supersedeBatchStore) SupersedePendingApprovals(_ context.Context, _, _, tool string, keep ...string) ([]string, error) {
	s.tools = append(s.tools, tool)
	s.keeps = append(s.keeps, slices.Clone(keep))
	if s.failOnce {
		s.failOnce = false
		return nil, errors.New("database unavailable")
	}
	var rejected []string
	for id, st := range s.status {
		if st == "pending" && s.tool[id] == tool && !slices.Contains(keep, id) {
			s.status[id] = "rejected"
			rejected = append(rejected, id)
		}
	}
	// superseded stands for cards from earlier turns this fake never staged.
	for i := int64(1); i <= s.superseded; i++ {
		rejected = append(rejected, fmt.Sprintf("older-%d", i))
	}
	return rejected, nil
}

func (s *supersedeBatchStore) CreateApproval(_ context.Context, conv, user, tool, call, args string, expiry int64, _ store.ApprovalSeat) (*store.Approval, error) {
	s.n++
	id := fmt.Sprintf("ap-%d", s.n)
	if s.status == nil {
		s.status, s.tool = map[string]string{}, map[string]string{}
	}
	s.status[id], s.tool[id] = "pending", tool
	return &store.Approval{ID: id, ConversationID: conv, UserEmail: user, ToolName: tool, ToolCallID: call, ArgsJSON: args, ExpiresAt: expiry, Status: "pending"}, nil
}

func (s *supersedeBatchStore) GetApproval(_ context.Context, _, id string) (*store.Approval, error) {
	st, ok := s.status[id]
	if !ok {
		return nil, nil
	}
	return &store.Approval{ID: id, ToolName: s.tool[id], Status: st}, nil
}

func (s *supersedeBatchStore) SetApprovalEmailEditable(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func batchPolicy(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_rtb_rule"}})
}

// Live 2026-11-23 (Raptive): one turn staged four rule updates, one card per
// deal. Each staging superseded the cards before it, so three were rejected
// while the agent told the trader all four were waiting. Cards a turn stages
// for the same critical tool are a batch: later calls keep them pending.
func TestStage_CriticalBatchInOneTurnKeepsEveryCard(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}

	const tool = "mcp_magnite_publisher_mcp_mgpub_update_rtb_rule"
	for i := 1; i <= 4; i++ {
		if _, err := a.StageCritical(tool, fmt.Sprintf("call-%d", i), fmt.Sprintf(`{"deal_id":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{nil, {"ap-1"}, {"ap-1", "ap-2"}, {"ap-1", "ap-2", "ap-3"}}
	for i, keep := range st.keeps {
		if !slices.Equal(keep, want[i]) {
			t.Fatalf("supersede call %d kept %v, want %v (every card this turn staged)", i+1, keep, want[i])
		}
	}
}

// A new turn's stager has staged nothing yet: a pending card from an earlier
// turn is still superseded (the agent re-staged it), and so is a non-critical
// tool's card in the same turn (preview_email's re-stage is a retry), and so is
// a plain-Stage card of a tool outside keepsTurnBatch (e.g. send_email's own
// gate), even for a tool the policy lists as critical.
func TestStage_EarlierTurnAndNonCriticalCardsAreStillSuperseded(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{}
	turn1 := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
	turn2 := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}

	const tool = "mcp_magnite_publisher_mcp_mgpub_update_rtb_rule"
	if _, err := turn1.StageCritical(tool, "call-1", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := turn2.StageCritical(tool, "call-2", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	if len(st.keeps[1]) != 0 {
		t.Fatalf("a new turn kept %v; an earlier turn's card must still be superseded", st.keeps[1])
	}

	if _, err := turn2.Stage("mcp_pages_deploy_page", "call-3", `{"n":1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := turn2.Stage("mcp_pages_deploy_page", "call-4", `{"n":2}`); err != nil {
		t.Fatal(err)
	}
	if got := st.keeps[3]; len(got) != 0 {
		t.Fatalf("a non-critical tool kept %v; its re-stage is a retry and supersedes", got)
	}

	if _, err := turn2.Stage(tool, "call-5", `{"n":1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := turn2.Stage(tool, "call-6", `{"n":2}`); err != nil {
		t.Fatal(err)
	}
	if got := st.keeps[5]; len(got) != 0 {
		t.Fatalf("plain Stage kept %v; a tool outside keepsTurnBatch forms no batch", got)
	}
}

// The critical gate stages through StageCritical whenever the stager offers
// it, so a catalog-critical tool (Tool.Critical, not in the bundle's suffix
// list) gets the same batch treatment as a suffix-listed one (Codex P1, #2231).
func TestStagerOffersCriticalStaging(t *testing.T) {
	var stager any = &approvalStager{}
	if _, ok := stager.(agentcore.CriticalStager); !ok {
		t.Fatal("approvalStager must implement agentcore.CriticalStager, or the critical gate stages through plain Stage and batches are superseded")
	}
	if _, ok := stager.(agentcore.TurnCardReplacer); !ok {
		t.Fatal("approvalStager must implement agentcore.TurnCardReplacer, or the critical gate keeps a replaced card in its turn ledger")
	}
}

// The superseded event names the batch it kept, so clients drop only the
// voided cards and not the ones this turn staged (Codex P2 on #2231).
func TestStage_SupersededEventNamesTheKeptBatch(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{superseded: 1}
	sink := &eventSink{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: sink}
	const tool = "mcp_magnite_publisher_mcp_mgpub_update_rtb_rule"
	for i := 1; i <= 2; i++ {
		if _, err := a.StageCritical(tool, fmt.Sprintf("call-%d", i), fmt.Sprintf(`{"deal_id":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	var evs []map[string]any
	for i, n := range sink.names {
		if n == "tool.approval_superseded" {
			ev, _ := sink.payloads[i].(map[string]any)
			evs = append(evs, ev)
		}
	}
	if len(evs) != 2 {
		t.Fatalf("superseded events = %d, want 2", len(evs))
	}
	if _, ok := evs[0]["kept_approval_ids"]; ok {
		t.Fatalf("first event %v names kept cards; nothing was staged yet", evs[0])
	}
	if got, _ := evs[1]["kept_approval_ids"].([]string); !slices.Equal(got, []string{"ap-1"}) {
		t.Fatalf("second event kept_approval_ids = %v, want [ap-1]", evs[1]["kept_approval_ids"])
	}
	// Each event names the cards it rejected, the ones the store returned, so
	// a client marks those and no card staged after them (a reload replays
	// this event while the newer card is already on screen).
	for i, ev := range evs {
		if got, _ := ev["approval_ids"].([]string); !slices.Equal(got, []string{"older-1"}) {
			t.Fatalf("event %d approval_ids = %v, want [older-1]", i, ev["approval_ids"])
		}
	}
}

// The stager reports how many older cards a staged call replaced, so the gate
// can tell the model those will not run.
func TestStage_ReportsSupersededCount(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{superseded: 2}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
	if _, err := a.StageCritical("mcp_magnite_publisher_mcp_mgpub_update_rtb_rule", "call-9", `{}`); err != nil {
		t.Fatal(err)
	}
	var reporter agentcore.SupersedeReporter = a
	if got := reporter.SupersededCount("call-9"); got != 2 {
		t.Fatalf("SupersededCount = %d, want 2", got)
	}
	if got := reporter.SupersededCount("call-other"); got != 0 {
		t.Fatalf("SupersededCount for another call = %d, want 0", got)
	}
}

// Live 2026-11-30: one turn staged an HTTP probe and a browser probe through
// connector_studio and asked the user to approve both, but the second card had
// already rejected the first. fleet's own gated tools tell the model never to
// retry, so cards one turn stages for them are a batch too; a new turn still
// supersedes them, and preview_email and send_email keep the retry reading.
func TestStage_GatedToolBatchInOneTurnKeepsEveryCard(t *testing.T) {
	for _, tool := range []string{"connector_studio", "playwright_browser", "bash", "chat_patrol", "manage_tasks"} {
		t.Run(tool, func(t *testing.T) {
			st := &supersedeBatchStore{}
			turn1 := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
			for i := 1; i <= 3; i++ {
				if _, err := turn1.Stage(tool, fmt.Sprintf("call-%d", i), fmt.Sprintf(`{"n":%d}`, i)); err != nil {
					t.Fatal(err)
				}
			}
			want := [][]string{nil, {"ap-1"}, {"ap-1", "ap-2"}}
			for i, keep := range st.keeps {
				if !slices.Equal(keep, want[i]) {
					t.Fatalf("supersede call %d kept %v, want %v (every card this turn staged)", i+1, keep, want[i])
				}
			}
			turn2 := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
			if _, err := turn2.Stage(tool, "call-4", `{}`); err != nil {
				t.Fatal(err)
			}
			if got := st.keeps[3]; len(got) != 0 {
				t.Fatalf("a new turn kept %v; an earlier turn's cards must still be superseded", got)
			}
		})
	}
	// Different arguments on purpose: an identical call would supersede its
	// twin whatever the tool.
	for _, tool := range []string{"preview_email", "mcp_sendgrid_send_email"} {
		t.Run(tool, func(t *testing.T) {
			st := &supersedeBatchStore{}
			a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
			for i := 1; i <= 2; i++ {
				if _, err := a.Stage(tool, fmt.Sprintf("call-%d", i), fmt.Sprintf(`{"to":"someone%d@example.com","subject":"Report","content":"Hello"}`, i)); err != nil {
					t.Fatal(err)
				}
			}
			if len(st.keeps) != 2 {
				t.Fatalf("%d supersede calls, want 2", len(st.keeps))
			}
			if got := st.keeps[1]; len(got) != 0 {
				t.Fatalf("%s kept %v; its re-stage is a retry and supersedes", tool, got)
			}
		})
	}
}

// The same call made twice in one turn is a retry, not a second action: its
// earlier card is superseded, so approving both cannot run it twice. Spacing
// and key order do not make a call different; any other argument does. The
// rule is the same for a critical tool's batch.
func TestStage_SameCallTwiceInOneTurnSupersedesItsTwin(t *testing.T) {
	batchPolicy(t)
	for _, tc := range []struct {
		tool     string
		critical bool
	}{
		{"connector_studio", false},
		{"bash", false},
		{"mcp_magnite_publisher_mcp_mgpub_update_rtb_rule", true},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			st := &supersedeBatchStore{}
			a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
			stage := func(call, args string) {
				t.Helper()
				var err error
				if tc.critical {
					_, err = a.StageCritical(tc.tool, call, args)
				} else {
					_, err = a.Stage(tc.tool, call, args)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			stage("call-1", `{"action":"probe_http","url":"https://a.example","n":1e400}`)
			stage("call-2", `{"action":"probe_http","url":"https://b.example"}`)
			// The first call again, respaced and reordered: its twin goes.
			stage("call-3", `{ "n": 1e400, "url": "https://a.example", "action": "probe_http" }`)
			if got, want := st.keeps[2], []string{"ap-2"}; !slices.Equal(got, want) {
				t.Fatalf("a repeat of call-1 kept %v, want %v (its twin superseded, the other action kept)", got, want)
			}
			if got := a.ReplacedTurnCards("call-3"); !slices.Equal(got, []string{"ap-1"}) {
				t.Fatalf("ReplacedTurnCards(call-3) = %v, want [ap-1]", got)
			}
			if got := a.ReplacedTurnCards("call-2"); len(got) != 0 {
				t.Fatalf("ReplacedTurnCards(call-2) = %v, want none", got)
			}
			// A fourth, different call keeps everything still pending this turn.
			stage("call-4", `{"action":"probe_http","url":"https://c.example"}`)
			if got, want := st.keeps[3], []string{"ap-2", "ap-3"}; !slices.Equal(got, want) {
				t.Fatalf("a new action kept %v, want %v", got, want)
			}
		})
	}
}

func TestCanonicalArgs(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{`{"a":1,"b":[1,2]}`, `{ "b": [1, 2], "a": 1 }`},
		{`{"n":12345678901234567890}`, `{"n": 12345678901234567890}`},
	} {
		if canonicalArgs(tc.a) != canonicalArgs(tc.b) {
			t.Errorf("%s and %s differ", tc.a, tc.b)
		}
	}
	for _, tc := range []struct{ a, b string }{
		{`{"n":1.0}`, `{"n":1}`},
		{`{"a":"x"}`, `{"a":"X"}`},
		{`not json`, `not  json`},
		{`{"a":1} {"a":1}`, `{"a":1}`},
		{`{"a":1}}`, `{"a":1}`},
	} {
		if canonicalArgs(tc.a) == canonicalArgs(tc.b) {
			t.Errorf("%s and %s read as the same call", tc.a, tc.b)
		}
	}
}

// When superseding fails, the twin is still pending, so the stager keeps
// knowing it: it is not reported as replaced (the critical gate would forget a
// live card) and a later call still keeps it (Codex P2 on #2261).
func TestStage_FailedSupersedeKeepsTheTwinKnown(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
	const tool = "mcp_magnite_publisher_mcp_mgpub_update_rtb_rule"
	if _, err := a.StageCritical(tool, "call-1", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	st.failOnce = true
	if _, err := a.StageCritical(tool, "call-2", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	if got := a.ReplacedTurnCards("call-2"); len(got) != 0 {
		t.Fatalf("ReplacedTurnCards(call-2) = %v after a failed supersede, want none", got)
	}
	if _, err := a.StageCritical(tool, "call-3", `{"deal_id":3}`); err != nil {
		t.Fatal(err)
	}
	if got, want := st.keeps[2], []string{"ap-1", "ap-2"}; !slices.Equal(got, want) {
		t.Fatalf("a later call kept %v, want %v (the twin was never superseded)", got, want)
	}
}

// A twin the user approved while the turn went on is not pending, so the
// supersede leaves it alone: it is not reported as replaced (the critical gate
// keeps it in its ledger) and later calls keep naming it (Codex P1 on #2261).
func TestStage_ApprovedTwinIsNotForgotten(t *testing.T) {
	batchPolicy(t)
	st := &supersedeBatchStore{}
	a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "u@e.com", sink: &eventSink{}}
	const tool = "mcp_magnite_publisher_mcp_mgpub_update_rtb_rule"
	if _, err := a.StageCritical(tool, "call-1", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	st.status["ap-1"] = "approved"
	if _, err := a.StageCritical(tool, "call-2", `{"deal_id":1}`); err != nil {
		t.Fatal(err)
	}
	if got := a.ReplacedTurnCards("call-2"); len(got) != 0 {
		t.Fatalf("ReplacedTurnCards(call-2) = %v for an approved twin, want none", got)
	}
	if _, err := a.StageCritical(tool, "call-3", `{"deal_id":3}`); err != nil {
		t.Fatal(err)
	}
	if got, want := st.keeps[2], []string{"ap-1", "ap-2"}; !slices.Equal(got, want) {
		t.Fatalf("a later call kept %v, want %v (the approved twin is still this turn's)", got, want)
	}
}
