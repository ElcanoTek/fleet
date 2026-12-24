package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestDeriveToolCallEntries is a pure (DB-free) check that the audit rows are
// correctly paired from history AND that secret-bearing tool ARGS are redacted
// before they would ever reach the ledger — the core host-side-credentials
// guarantee for this feature.
func TestDeriveToolCallEntries(t *testing.T) {
	t.Parallel()

	mk := func(role, typ string, content any) agent.HistoryEntry {
		raw, _ := json.Marshal(content)
		return agent.HistoryEntry{Role: role, Type: typ, Content: raw}
	}
	history := []agent.HistoryEntry{
		mk("user", "text", agent.TextContent{Text: "hi"}),
		// A normal call + its result.
		mk("assistant", "tool_call", agent.ToolCallContent{ID: "c1", Name: "bash", Input: `{"command":"ls"}`}),
		mk("tool", "tool_result", agent.ToolResultContent{ID: "c1", Name: "bash", Text: "file1", IsErr: false}),
		// A call whose ARGS carry a secret — must be redacted in the summary.
		mk("assistant", "tool_call", agent.ToolCallContent{ID: "c2", Name: "http_get", Input: `{"api_key":"sk-ant-abcdef0123456789abcdef0123"}`}),
		mk("tool", "tool_result", agent.ToolResultContent{ID: "c2", Name: "http_get", Text: "ok", IsErr: false}),
		// A call that errored.
		mk("assistant", "tool_call", agent.ToolCallContent{ID: "c3", Name: "run_python", Input: `{"code":"1/0"}`}),
		mk("tool", "tool_result", agent.ToolResultContent{ID: "c3", Name: "run_python", Text: "ZeroDivisionError", IsErr: true}),
		// A call with NO matching result — interrupted/cancelled.
		mk("assistant", "tool_call", agent.ToolCallContent{ID: "c4", Name: "send_email", Input: `{"to":"x@y.com"}`}),
	}

	// c1 was timed; c3 has no timing (an un-dispatched call); c4 has a stray
	// duration but no result, which must not be attached to an unpaired row.
	timings := map[string]toolTiming{"c1": {durationMS: 1234}, "c2": {}, "c4": {durationMS: 99}}
	got := deriveToolCallEntries(history, "conv-1", "turn-1", "u@x.com", 1000, timings, nil)
	if len(got) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(got))
	}
	for i, e := range got {
		if e.ConversationID != "conv-1" || e.TurnID != "turn-1" || e.UserEmail != "u@x.com" || e.StartedAt != 1000 {
			t.Errorf("entry %d common fields wrong: %+v", i, e)
		}
	}

	// c1: paired, no error.
	if got[0].ToolName != "bash" || got[0].IsError || got[0].ResultSummary != "file1" {
		t.Errorf("c1 wrong: %+v", got[0])
	}

	// c2: secret in args must be scrubbed, NOT stored verbatim.
	if strings.Contains(got[1].ArgsSummary, "sk-ant-") {
		t.Errorf("c2 args leaked a secret: %q", got[1].ArgsSummary)
	}
	if !strings.Contains(got[1].ArgsSummary, "[REDACTED]") {
		t.Errorf("c2 args not redacted: %q", got[1].ArgsSummary)
	}

	// c3: errored.
	if !got[2].IsError || got[2].ResultSummary != "ZeroDivisionError" {
		t.Errorf("c3 wrong: %+v", got[2])
	}

	// c4: no result → flagged error, empty result summary.
	if got[3].ToolName != "send_email" || !got[3].IsError || got[3].ResultSummary != "" {
		t.Errorf("c4 (unpaired) wrong: %+v", got[3])
	}

	// Durations: attached by call id, zero kept as a real measurement, absent
	// stays nil, and an unpaired call never gets one.
	if got[0].DurationMS == nil || *got[0].DurationMS != 1234 {
		t.Errorf("c1 duration = %v, want 1234", got[0].DurationMS)
	}
	if got[1].DurationMS == nil || *got[1].DurationMS != 0 {
		t.Errorf("c2 duration = %v, want 0", got[1].DurationMS)
	}
	if got[2].DurationMS != nil {
		t.Errorf("c3 duration = %v, want nil", *got[2].DurationMS)
	}
	if got[3].DurationMS != nil {
		t.Errorf("c4 (unpaired) duration = %v, want nil", *got[3].DurationMS)
	}
}

// TestToolAuditIsErrorFollowsOutcome: a gated call that staged its card is not a
// failure in the ledger, and the same words without a card of this turn are.
// The buffer's own record is the proof, and survives the window's eviction.
func TestToolAuditIsErrorFollowsOutcome(t *testing.T) {
	t.Parallel()

	b := newTurnBuffer("conv", "turn")
	b.maxBytes = 1
	b.Emit("tool.approval_required", map[string]any{"approval_id": "a1", "tool": "schedule_task"})
	b.Emit("tool.approval_required", map[string]any{"approval_id": "p1", "tool": "preview_email"})
	b.Emit("tool.approval_required", map[string]any{"tool": "x"}) // no id proves nothing
	b.Emit("text.delta", map[string]any{"approval_id": "z9"})

	const staged = "APPROVAL_REQUIRED: the change has been staged for explicit user approval (approval_id=%s). Do NOT retry."
	cases := []struct {
		tool, text string
		isErr      bool
		notRun     bool
		want       bool
	}{
		{tool: "schedule_task", text: strings.ReplaceAll(staged, "%s", "a1"), isErr: true, want: false},
		{tool: "manage_tasks", text: strings.ReplaceAll(staged, "%s", "z9"), isErr: true, want: true},
		{tool: "manage_tasks", text: strings.ReplaceAll(staged, "%s", ""), isErr: true, want: true},
		{tool: "preview_email", text: "PREVIEW_DISPLAYED: shown (preview_id=p1).", isErr: true, want: false},
		{tool: "preview_email", text: "PREVIEW_FAILED: could not render (down).", isErr: true, want: true},
		{tool: "mcp_mail_send", text: `{"error":"EI003: Image src is a data: URI"}`, isErr: true, want: true},
		{tool: "bash", text: "", notRun: true, want: true},
		{tool: "bash", text: "APPROVAL_REQUIRED: printed by a command that worked", want: false},
	}
	var history []agent.HistoryEntry
	add := func(role, typ string, content any) {
		raw, _ := json.Marshal(content)
		history = append(history, agent.HistoryEntry{Role: role, Type: typ, Content: raw})
	}
	for i, tc := range cases {
		id := string(rune('a' + i))
		add("assistant", "tool_call", agent.ToolCallContent{ID: id, Name: tc.tool, Input: "{}"})
		add("tool", "tool_result", agent.ToolResultContent{ID: id, Name: tc.tool, Text: tc.text, IsErr: tc.isErr, NotRun: tc.notRun})
	}
	got := deriveToolCallEntries(history, "conv", "turn", "u@x.com", 1, nil, b.cardStaged)
	if len(got) != len(cases) {
		t.Fatalf("got %d rows, want %d", len(got), len(cases))
	}
	for i, tc := range cases {
		if got[i].IsError != tc.want {
			t.Errorf("%s %q: is_error = %v, want %v", tc.tool, tc.text, got[i].IsError, tc.want)
		}
	}
}

// TestTurnBufferToolTimings checks the buffer keeps every tool.result's
// timing by call id, even after the sliding window evicts the frame.
func TestTurnBufferToolTimings(t *testing.T) {
	t.Parallel()

	b := newTurnBuffer("conv", "turn")
	b.maxBytes = 1 // evict everything but the newest frame
	b.Emit("tool.call", map[string]any{"id": "a", "name": "bash"})
	b.Emit("tool.result", map[string]any{"id": "a", "name": "bash", "duration_ms": int64(42),
		"started_at_ms": int64(5000), "queue_wait_ms": int64(9), "inner_tool_name": "mcp_x_read"})
	b.Emit("tool.result", map[string]any{"id": "b", "name": "bash"}) // untimed
	b.Emit("text.delta", map[string]any{"id": "c", "duration_ms": int64(7)})
	got := b.toolTimingsSnapshot()
	want := toolTiming{startedAtMS: 5000, durationMS: 42, queueWaitMS: 9, innerTool: "mcp_x_read"}
	if len(got) != 1 || got["a"] != want {
		t.Fatalf("toolTimingsSnapshot = %+v, want only a: %+v", got, want)
	}
}

// TestConversationAuditEndpoint exercises GET /conversations/{id}/audit against a
// real store: the owner gets 200 + paginated rows, a different user gets 404
// (membership scope), and the tool filter narrows results.
func TestConversationAuditEndpoint(t *testing.T) {
	t.Parallel()

	s := serverFixture(t)
	h := s.Routes()
	st := s.concreteStore(t)

	seedUser(t, st, "owner@x.com")
	seedUser(t, st, "intruder@x.com")

	conv, err := st.CreateConversation(context.Background(), "owner@x.com", "t", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	now := time.Now().Unix()
	if err := st.RecordToolCalls(context.Background(), []store.ToolCallEntry{
		{ConversationID: conv.ID, TurnID: "tr-1", UserEmail: "owner@x.com", ToolName: "bash", ArgsSummary: `{"command":"ls"}`, ResultSummary: "ok", StartedAt: now},
		{ConversationID: conv.ID, TurnID: "tr-1", UserEmail: "owner@x.com", ToolName: "run_python", ArgsSummary: `{"code":"x"}`, IsError: true, StartedAt: now + 1},
	}); err != nil {
		t.Fatalf("RecordToolCalls: %v", err)
	}

	// Owner: 200 + both rows, newest first.
	w := do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/audit", nil, "owner@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("owner audit: %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		ToolCalls []map[string]any `json:"tool_calls"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("expected 2 tool_calls, got %d (%s)", len(resp.ToolCalls), w.Body.String())
	}
	if resp.ToolCalls[0]["tool_name"] != "run_python" {
		t.Errorf("expected newest-first, got %v", resp.ToolCalls[0]["tool_name"])
	}

	// Intruder: 404 (conversation not visible — membership scope).
	w = do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/audit", nil, "intruder@x.com")
	if w.Code != http.StatusNotFound {
		t.Fatalf("intruder audit: expected 404, got %d body=%s", w.Code, w.Body.String())
	}

	// Malformed paging / filter params are 400s (mirroring /events), never a
	// silently unfiltered or default-sized page.
	for _, q := range []string{"?limit=abc", "?limit=0", "?limit=-5", "?limit=12abc", "?from=yesterday", "?from=2024-13-45"} {
		w = do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/audit"+q, nil, "owner@x.com")
		if w.Code != http.StatusBadRequest {
			t.Errorf("audit%s: expected 400, got %d body=%s", q, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "must be") {
			t.Errorf("audit%s: 400 body should name the accepted shape, got %q", q, w.Body.String())
		}
	}
	// Well-formed values (both `from` shapes, an in-range limit, an over-cap
	// limit that clamps) still answer 200.
	for _, q := range []string{"?limit=1", "?limit=999", "?from=2000-01-01", "?from=2000-01-01T00:00:00Z"} {
		w = do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/audit"+q, nil, "owner@x.com")
		if w.Code != http.StatusOK {
			t.Errorf("audit%s: expected 200, got %d body=%s", q, w.Code, w.Body.String())
		}
	}

	// Tool filter.
	w = do(t, h, http.MethodGet, "/conversations/"+conv.ID+"/audit?tool=bash", nil, "owner@x.com")
	if w.Code != http.StatusOK {
		t.Fatalf("filtered audit: %d", w.Code)
	}
	resp.ToolCalls = nil
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0]["tool_name"] != "bash" {
		t.Fatalf("tool filter failed: %s", w.Body.String())
	}
}

// TestDeriveToolCallEntries_ParallelOverlap checks two parallel calls get rows
// whose [start, start+duration] intervals overlap, each with its own queue
// wait and inner tool, and a call that never ran keeps the turn's start.
func TestDeriveToolCallEntries_ParallelOverlap(t *testing.T) {
	t.Parallel()

	var history []agent.HistoryEntry
	add := func(role, typ string, content any) {
		raw, _ := json.Marshal(content)
		history = append(history, agent.HistoryEntry{Role: role, Type: typ, Content: raw})
	}
	for _, id := range []string{"a", "b", "invalid"} {
		add("assistant", "tool_call", agent.ToolCallContent{ID: id, Name: "tool_call", Input: "{}"})
		add("tool", "tool_result", agent.ToolResultContent{ID: id, Name: "tool_call", Text: "ok"})
	}
	got := deriveToolCallEntries(history, "c", "t", "u@x.com", 1000, map[string]toolTiming{
		"a": {startedAtMS: 1_005_100, durationMS: 900, innerTool: "mcp_x_read"},
		"b": {startedAtMS: 1_005_300, durationMS: 900, queueWaitMS: 200, innerTool: "mcp_x_list"},
	}, nil)
	a, b, invalid := got[0], got[1], got[2]
	if a.StartedAt != 1005 || b.StartedAt != 1005 || *a.QueueWaitMS != 0 || *b.QueueWaitMS != 200 {
		t.Errorf("start or queue wait wrong: %+v %+v", a, b)
	}
	if *b.StartedAtMS >= *a.StartedAtMS+*a.DurationMS {
		t.Errorf("rows do not overlap: a=%d+%d b=%d", *a.StartedAtMS, *a.DurationMS, *b.StartedAtMS)
	}
	if a.InnerToolName != "mcp_x_read" || b.InnerToolName != "mcp_x_list" {
		t.Errorf("inner tools = %q, %q", a.InnerToolName, b.InnerToolName)
	}
	if invalid.StartedAt != 1000 || invalid.StartedAtMS != nil || invalid.QueueWaitMS != nil || invalid.DurationMS != nil {
		t.Errorf("a call that never ran must keep the turn start and no timing: %+v", invalid)
	}
}
