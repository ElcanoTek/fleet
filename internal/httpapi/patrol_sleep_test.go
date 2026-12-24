package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestNextPatrolWake(t *testing.T) {
	t.Parallel()
	sched := func(status string, at int64, full bool) store.ChatSchedule {
		return store.ChatSchedule{Status: status, NextRunAt: at, FullHistory: full}
	}
	const active, paused = store.ChatScheduleStatusActive, store.ChatScheduleStatusPaused
	for _, tc := range []struct {
		name string
		list []store.ChatSchedule
		want int64
	}{
		{"none", nil, 0},
		{"paused", []store.ChatSchedule{sched(paused, 50, false)}, 0},
		{"the first of several", []store.ChatSchedule{sched(active, 90, false), sched(active, 70, false), sched(paused, 10, false)}, 70},
		{"the first one is sent everything", []store.ChatSchedule{sched(active, 90, false), sched(active, 70, true)}, 0},
		{"a later one is sent everything", []store.ChatSchedule{sched(active, 90, true), sched(active, 70, false)}, 70},
	} {
		at, ok := nextPatrolWake(tc.list)
		if ok != (tc.want != 0) || (ok && at.Unix() != tc.want) {
			t.Errorf("%s: %v %v, want %d", tc.name, at, ok, tc.want)
		}
	}
}

func TestJournalActionLines(t *testing.T) {
	t.Parallel()
	isCritical := func(tool string) bool { return tool == "mcp_dsp_update_deal" }
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Unix()
	intent := func(id, tool, input string) store.TurnJournalRow {
		return store.TurnJournalRow{Kind: store.TurnJournalIntent, CallID: id, ToolName: tool, Content: input, CreatedAt: at}
	}
	result := func(id, text string, isErr bool) store.TurnJournalRow {
		return store.TurnJournalRow{Kind: store.TurnJournalResult, CallID: id, Content: text, IsErr: isErr, CreatedAt: at}
	}
	got := journalActionLines([]store.TurnJournalRow{
		intent("c1", "mcp_dsp_update_deal", `{"deal_id":"D7","floor":1.2}`), result("c1", `{"change_id":"ch-9"}`, false),
		intent("c2", "mcp_dsp_update_deal", `{"deal_id":"D8"}`), result("c2", "rejected by the DSP", true),
		intent("c3", "mcp_dsp_update_deal", `{"deal_id":"D9"}`),
		intent("c4", "mcp_dsp_update_deal", `{"deal_id":"D1"}`), result("c4", "APPROVAL_REQUIRED: staged (approval_id=a1)", true),
		intent("c5", "bash", `{"command":"ls"}`), result("c5", "ok", false),
		intent("c6", "bash", `{"command":"x"}`), result("c6", "no", true),
		intent("c7", tools.ChatPatrolToolName, `{"action":"list"}`), result("c7", "none", false),
	}, isCritical)
	all := strings.Join(got, "\n")
	if len(got) != 5 {
		t.Fatalf("%d lines, want 5:\n%s", len(got), all)
	}
	for i, wants := range [][]string{
		{"mcp_dsp_update_deal", "D7", "call_id c1", "succeeded", "ch-9"},
		{"call_id c2", "failed", "rejected by the DSP"},
		{"call_id c3", "outcome unknown"},
		{tools.ChatPatrolToolName, "call_id c7"},
		{"other tool calls in that run: bash ×2 (1 failed)"},
	} {
		for _, want := range wants {
			if !strings.Contains(got[i], want) {
				t.Errorf("line %d lacks %q: %s", i, want, got[i])
			}
		}
	}
	if strings.Contains(all, "D1") {
		t.Errorf("a staged call is listed as an action:\n%s", all)
	}
}

func TestSettledApprovalLines(t *testing.T) {
	t.Parallel()
	settled := func(id, status, result string, isErr sql.NullBool) store.Approval {
		return store.Approval{ID: id, ToolName: "mcp_dsp_update_deal", ArgsJSON: `{"deal_id":"D7"}`, Status: status, ResultText: result, IsErr: isErr, ResolvedAt: 1}
	}
	ran, failed := sql.NullBool{Valid: true}, sql.NullBool{Valid: true, Bool: true}
	got := settledApprovalLines([]store.Approval{
		settled("a1", "approved", "change ch-1", ran),
		settled("a2", "approved", "DSP said no", failed),
		settled("a3", "approved", approvalExecutingSentinel, sql.NullBool{}),
		settled("a4", "approved", "", sql.NullBool{}),
		settled("a5", "rejected", "too low", sql.NullBool{}),
		{ID: "a6", ToolName: previewEmailToolName, Status: "approved"},
	})
	if len(got) != 5 {
		t.Fatalf("%d lines, want 5: %v", len(got), got)
	}
	for i, wants := range [][]string{
		{"approval_id a1", "ran", "ch-1"}, {"approval_id a2", "failed", "DSP said no"}, {"approval_id a3", "still running"},
		{"approval_id a4", "outcome not recorded"}, {"approval_id a5", "rejected", "not run"},
	} {
		for _, want := range wants {
			if !strings.Contains(got[i], want) {
				t.Errorf("line %d lacks %q: %s", i, want, got[i])
			}
		}
	}
	many := make([]store.Approval, maxLedgerDecisions+3)
	for i := range many {
		many[i] = settled("a", "rejected", "", sql.NullBool{})
	}
	many[len(many)-1].ID = "newest"
	if got := settledApprovalLines(many); len(got) != maxLedgerDecisions || !strings.Contains(got[len(got)-1], "newest") {
		t.Errorf("%d lines ending %q", len(got), got[len(got)-1])
	}
}

type ledgerStore struct {
	*scheduleFakeStore
	turnID  string
	pending []store.Approval
}

func (s *ledgerStore) LoadTurnJournal(_ context.Context, turnID string) ([]store.TurnJournalRow, error) {
	s.turnID = turnID
	return []store.TurnJournalRow{{Kind: store.TurnJournalIntent, CallID: "c1", ToolName: tools.ChatPatrolToolName}}, nil
}

func (s *ledgerStore) ListPendingApprovals(context.Context, string, string) ([]store.Approval, error) {
	return s.pending, nil
}

// The setting reaches the run and the next wake, whichever way it is made,
// and the hooks read the run's own journal and the chat's cards.
func TestPatrolRunIsGivenItsSleepHooksAndFullHistorySetting(t *testing.T) {
	t.Parallel()
	const user = "trader@elcanotek.com"
	st := &ledgerStore{scheduleFakeStore: newScheduleFakeStore()}
	eng := &patrolRecordingEngine{}
	srv := newDefaultChatServer(t, eng, st)
	srv.chatSchedules = &fakeChatScheduleEngine{st: st.scheduleFakeStore, srv: srv}
	defer srv.StopBackground()
	h := srv.Routes()
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, user, "Pacing", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	st.pending = []store.Approval{{ID: "ap-1", ConversationID: conv.ID, UserEmail: user, ToolName: "mcp_dsp_update_deal", ArgsJSON: `{}`, Status: "pending", CreatedAt: time.Now().Unix()}}
	do := func(method, path, body string) store.ChatSchedule {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req = req.WithContext(asUser(req.Context(), user))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
		}
		var out struct {
			Schedule store.ChatSchedule `json:"schedule"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Schedule
	}
	base := "/conversations/" + conv.ID + "/schedules"
	sc := do(http.MethodPost, base, `{"title":"Pacing","prompt":"Check pacing.","cron":"0 9 * * *","timezone":"UTC"}`)
	launch := func(fireID string) TurnInput {
		t.Helper()
		fire := models.ChatScheduleFire{ScheduleID: sc.ID, ConversationID: conv.ID, UserEmail: user, RunNumber: 1, FireID: fireID, Trigger: models.ChatScheduleTriggerSchedule}
		if _, _, err := st.EnqueueInput(ctx, store.InputQueueRow{
			ID: "q-" + fireID, ConversationID: conv.ID, UserEmail: user, ClientInputID: store.ChatScheduleInputKey(fire),
			Message: "stale", Attachments: "[]", Mode: store.InputModePatrol,
		}); err != nil {
			t.Fatal(err)
		}
		srv.maybeDrainQueue(conv.ID)
		srv.DrainTurns(ctx)
		eng.mu.Lock()
		defer eng.mu.Unlock()
		return eng.lastInput
	}

	in := launch("f1")
	if in.InputKind != agent.InputKindChatPatrol || in.PatrolFullHistory || in.PatrolSleep == nil {
		t.Fatalf("patrol run input: kind %q, full history %v, hooks %v", in.InputKind, in.PatrolFullHistory, in.PatrolSleep != nil)
	}
	if at, ok, err := in.PatrolSleep.NextWake(ctx); err != nil || !ok || at.Unix() != st.schedules[sc.ID].NextRunAt {
		t.Errorf("NextWake = %v %v %v", at, ok, err)
	}
	ledger, err := in.PatrolSleep.Ledger(ctx, agentcore.IsCriticalTool)
	if err != nil || len(ledger.Actions) != 1 || len(ledger.Pending) != 1 || !strings.Contains(ledger.Pending[0], "ap-1") || st.turnID == "" {
		t.Errorf("Ledger = %+v, %v (journal of turn %q)", ledger, err, st.turnID)
	}

	do(http.MethodPatch, base+"/"+sc.ID, `{"full_history":true}`)
	in = launch("f2")
	if !in.PatrolFullHistory {
		t.Error("the run was not told its patrol keeps the full history")
	}
	if _, ok, err := in.PatrolSleep.NextWake(ctx); ok || err != nil {
		t.Errorf("NextWake = %v, %v; want no record for a next run that is sent everything", ok, err)
	}
	if srv.patrolSleep(user, conv.ID, "t", "", nil) != nil || srv.patrolSleep("", conv.ID, "t", agent.InputKindChatPatrol, nil) != nil {
		t.Error("a turn that is not a patrol run, or has no user, got the hooks")
	}
}

// Replay for another participant keeps the record and the measured rate, which
// decide the bytes; what the browser of one is sent has neither.
func TestTurnSummaryOfOtherSenderKeepsTheReplayFields(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(agent.TurnSummaryContent{Model: "m", TokenRate: 2, PromptTokens: 99, CarryForward: &agent.CarryForward{Text: "[context compaction] secret plan"}})
	if err != nil {
		t.Fatal(err)
	}
	var got agent.TurnSummaryContent
	if err := json.Unmarshal(replayTurnSummaryOfOtherSender(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.CarryForward == nil || got.TokenRate != 2 || got.PromptTokens != 0 {
		t.Errorf("replay copy = %+v", got)
	}
	if shown, _ := redactTurnSummaryForOtherParticipant(raw); strings.Contains(string(shown), "secret plan") {
		t.Errorf("another participant's browser is sent the record: %s", shown)
	}
}
