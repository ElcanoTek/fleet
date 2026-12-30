package httpapi

// Resume after approval (docs/RESUME-AFTER-APPROVAL.md), end to end against
// the real Postgres store and the real agent loop: every turn below is
// Manager.RunTurn against the fake LLM (internal/fakellm), and the requests
// the fake receives are recorded, so "the result is in context" is checked on
// the bytes the model was sent.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/admission"
	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

const (
	resumeTestUser  = "alice@x.com"
	resumeTestModel = "anthropic/claude-opus-4.8"
	resumeToolA     = "mcp_deals_update_deal"
	resumeToolB     = "mcp_deals_create_deal"
	resumeReply     = "Verified: the change is in place."
	resumeSlowReply = "Long answer to the user's question."
)

// llmRequest is one completion request the fake LLM received.
type llmRequest struct {
	body       string
	start, end time.Time
}

// llmRecorder sits in front of the fake LLM and keeps every request body.
type llmRecorder struct {
	next http.Handler
	mu   sync.Mutex
	reqs []llmRequest
}

func (r *llmRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.HasSuffix(req.URL.Path, "/chat/completions") {
		r.next.ServeHTTP(w, req)
		return
	}
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	start := time.Now()
	r.next.ServeHTTP(w, req)
	r.mu.Lock()
	r.reqs = append(r.reqs, llmRequest{body: string(body), start: start, end: time.Now()})
	r.mu.Unlock()
}

func (r *llmRecorder) requests() []llmRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]llmRequest(nil), r.reqs...)
}

// lastUserText is the text of the request's last user message other than the
// loop's own trailing "## Runtime today" block — i.e. the input of the turn
// that sent it (the JSON-escaped body is decoded first).
func (q llmRequest) lastUserText() string {
	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(q.body), &body) != nil {
		return ""
	}
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role != "user" {
			continue
		}
		text := messageContentText(body.Messages[i].Content)
		if strings.HasPrefix(text, "## Runtime today") {
			continue
		}
		return text
	}
	return ""
}

func messageContentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// resumeEngine is the real agent.Manager with the approval path's MCP call
// seam swapped for a recording broker (the approved call itself is not under
// test; the turn after it is).
type resumeEngine struct {
	*agent.Manager
	broker  agentcore.MCPBroker
	catalog []mcp.ServerTool
}

func (e *resumeEngine) MCPBroker() agentcore.MCPBroker { return e.broker }
func (e *resumeEngine) MCPCatalog() []mcp.ServerTool   { return e.catalog }

// newResumeManager builds a real Manager wired to the fake LLM through h
// (the same seam internal/agent's fake-LLM tests use: OPENROUTER_BASE_URL,
// host-mode sandbox, a minimal prompt bundle).
func newResumeManager(t *testing.T, h http.Handler) *agent.Manager {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	t.Setenv("OPENROUTER_API_KEY", "test-key")
	t.Setenv("OPENROUTER_BASE_URL", ts.URL+"/api/v1")
	dir := t.TempDir()
	workspaceRoot := filepath.Join(dir, "workspace")
	t.Setenv("FLEET_WORKSPACE_ROOT", workspaceRoot)
	for _, d := range []string{workspaceRoot, filepath.Join(dir, "protocols"), filepath.Join(dir, "system_prompts"), filepath.Join(dir, "personas")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "system_prompts", "chat.md"), []byte("# Test system prompt\n\nBe brief.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "personas", "generic.yaml"), []byte("name: Generic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := agent.New(agent.ManagerOptions{
		Config: &config.Config{
			MockMode:         true, // host-mode sandbox pool for the Manager only
			OpenRouterAPIKey: "test-key",
			PersonaDefault:   "generic",
			WorkspaceRoot:    workspaceRoot,
		},
		PersonasDir:      filepath.Join(dir, "personas"),
		ProtocolsDir:     filepath.Join(dir, "protocols"),
		SkillsDir:        filepath.Join(dir, "skills"),
		SystemPromptsDir: filepath.Join(dir, "system_prompts"),
		Limiter:          admission.New(4, 1),
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	return mgr
}

type resumeHarness struct {
	t         *testing.T
	s         *Server
	rec       *llmRecorder
	broker    *budgetBroker
	decisions chan store.ApprovalResumeResult
}

// newResumeHarness wires the server fixture to a real Manager + fake LLM,
// installs policy (zero = no bundle declaration) and shortens the debounce.
func newResumeHarness(t *testing.T, policy agentcore.AgentPolicy, debounce time.Duration) *resumeHarness {
	t.Helper()
	return newResumeHarnessOn(t, fleetdb.New(t), policy, debounce)
}

// newResumeHarnessOn is newResumeHarness on a database the test holds.
func newResumeHarnessOn(t *testing.T, db fleetdb.DB, policy agentcore.AgentPolicy, debounce time.Duration) *resumeHarness {
	t.Helper()
	s := serverFixtureOn(t, db)
	seedUsers(t, s, "alice@x.com")
	agentcore.ConfigureAgentPolicy(policy)
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	prev := approvalResumeDebounce
	approvalResumeDebounce = debounce
	t.Cleanup(func() { approvalResumeDebounce = prev })

	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep(resumeReply)}})
	fake.Scenario("broken", fakellm.Scenario{Steps: []fakellm.Step{{Kind: fakellm.StepStatus, Status: http.StatusBadRequest}}})
	fake.Scenario("slow", fakellm.Scenario{Steps: []fakellm.Step{{Kind: fakellm.StepText, Text: resumeSlowReply, Delay: 1500 * time.Millisecond}}})
	rec := &llmRecorder{next: fake.Handler()}
	broker := &budgetBroker{text: "deal D1 updated: floor 2.50"}
	s.agent = &resumeEngine{
		Manager: newResumeManager(t, rec),
		broker:  broker,
		catalog: []mcp.ServerTool{
			{ServerName: "deals", Tool: mcp.Tool{Name: "update_deal"}},
			{ServerName: "deals", Tool: mcp.Tool{Name: "create_deal"}},
		},
	}
	h := &resumeHarness{t: t, s: s, rec: rec, broker: broker, decisions: make(chan store.ApprovalResumeResult, 16)}
	s.approvalResumeObserver = func(_ string, res store.ApprovalResumeResult, err error) {
		if err != nil {
			t.Errorf("approval resume decision failed: %v", err)
		}
		h.decisions <- res
	}
	return h
}

func resumePolicy(maxPerHour int) agentcore.AgentPolicy {
	return agentcore.AgentPolicy{
		CriticalToolSuffixes:         []string{"update_deal", "create_deal"},
		CriticalToolResume:           []string{"update_deal", "create_deal"},
		CriticalToolResumeMaxPerHour: maxPerHour,
	}
}

func (h *resumeHarness) conversation() *store.Conversation {
	h.t.Helper()
	conv, err := h.s.store.CreateConversation(context.Background(), resumeTestUser, "deals", "generic", resumeTestModel, false)
	if err != nil {
		h.t.Fatal(err)
	}
	return conv
}

// stage records what a turn that staged a card leaves behind — the user's
// request, the tool call, the APPROVAL_REQUIRED placeholder and the promise
// to verify — and stages the card through the real stager (which arms it
// when the tool opted in).
func (h *resumeHarness) stage(convID, tool, callID string) *store.Approval {
	h.t.Helper()
	return h.stageIn(context.Background(), "", agent.TextContent{Text: "Update the deal floor to 2.50."}, convID, tool, callID)
}

// stageIn is stage from a turn of inputKind, whose input was input and whose
// context is ctx (an administrator's message carries its administrator there).
func (h *resumeHarness) stageIn(ctx context.Context, inputKind string, input agent.TextContent, convID, tool, callID string) *store.Approval {
	h.t.Helper()
	entries := []agent.HistoryEntry{
		histEntry("user", "text", input),
		histEntry("assistant", "tool_call", agent.ToolCallContent{ID: callID, Name: tool, Input: `{"deal_id":"D1"}`}),
		histEntry("tool", "tool_result", agent.ToolResultContent{ID: callID, Name: tool, Text: "APPROVAL_REQUIRED: waiting for the user"}),
		histEntry("assistant", "text", agent.TextContent{Text: "I staged the change. After approval I'll verify it."}),
	}
	if _, err := h.s.store.AppendHistory(ctx, convID, entries); err != nil {
		h.t.Fatal(err)
	}
	stager := &approvalStager{ctx: ctx, store: h.s.store, conversationID: convID, userEmail: resumeTestUser, sink: discardSink{}, inputKind: inputKind}
	args := `{"deal_id":"D1"}`
	if agentcore.IsOutboundEmailTool(tool) {
		args = `{"to_email":"a@client.example","subject":"Numbers","content":"Hi"}`
	}
	id, err := stager.Stage(tool, callID, args)
	if err != nil {
		h.t.Fatalf("Stage: %v", err)
	}
	a, err := h.s.store.GetApproval(ctx, resumeTestUser, id)
	if err != nil || a == nil {
		h.t.Fatalf("GetApproval: %v %v", a, err)
	}
	return a
}

func histEntry(role, typ string, content any) agent.HistoryEntry {
	raw, _ := json.Marshal(content)
	return agent.HistoryEntry{Role: role, Type: typ, Content: raw}
}

type discardSink struct{}

func (discardSink) Emit(string, any) {}

// resolve POSTs a decision and returns the decoded answer.
func (h *resumeHarness) resolve(convID, approvalID string, approved bool) map[string]any {
	h.t.Helper()
	w := do(h.t, h.s.Routes(), http.MethodPost, "/conversations/"+convID+"/approvals/"+approvalID,
		map[string]any{"approved": approved, "scope": "once"}, resumeTestUser)
	if w.Code != http.StatusOK {
		h.t.Fatalf("approval POST: %d %s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// decision waits for the next resume decision the server made.
func (h *resumeHarness) decision() store.ApprovalResumeResult {
	h.t.Helper()
	select {
	case res := <-h.decisions:
		return res
	case <-time.After(waitForBudget):
		h.t.Fatal("no resume decision was made")
		return store.ApprovalResumeResult{}
	}
}

// idle waits until no turn is running in the conversation and the queue
// holds nothing still to run.
func (h *resumeHarness) idle(convID string) {
	h.t.Helper()
	waitFor(h.t, "the conversation to go idle", func() bool {
		if e, ok := h.s.getInflight(convID); ok && e.IsRunning() {
			return false
		}
		items, err := h.s.store.ListQueuedInputs(context.Background(), resumeTestUser, convID)
		return err == nil && len(items) == 0
	})
}

// resumeInputs returns the turn inputs fleet wrote itself, in order.
func (h *resumeHarness) resumeInputs(convID string) []agent.TextContent {
	h.t.Helper()
	hist, err := h.s.store.LoadHistory(context.Background(), convID)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []agent.TextContent
	for _, e := range hist {
		if e.Role != "user" || e.Type != "text" {
			continue
		}
		var c agent.TextContent
		_ = json.Unmarshal(e.Content, &c)
		if c.Kind == agent.InputKindApprovalResume {
			out = append(out, c)
		}
	}
	return out
}

// resumeRequests returns the LLM requests whose turn input is a resume input.
func (h *resumeHarness) resumeRequests() []llmRequest {
	var out []llmRequest
	for _, q := range h.rec.requests() {
		if strings.HasPrefix(q.lastUserText(), "[Approval") {
			out = append(out, q)
		}
	}
	return out
}

// Approve → the call runs, its result lands in history, and ONE turn starts
// on its own: the model receives the result and the labelled resume input,
// the input is persisted as fleet's (not the user's), and the reply is
// committed after it.
func TestApprovalResume_ApproveStartsATurnWithTheResultInContext(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	if a.ResumeState != store.ApprovalResumeArmed {
		t.Fatalf("staged card resume_state = %q, want armed", a.ResumeState)
	}

	out := h.resolve(conv.ID, a.ID, true)
	if out["status"] != "approved" || out["resume"] != true || out["is_err"] != false {
		t.Fatalf("approve answer = %v, want approved with resume:true", out)
	}
	res := h.decision()
	if res.Input == nil || len(res.Claimed) != 1 || res.Claimed[0].Outcome != store.ApprovalResumeOutcomeApproved {
		t.Fatalf("decision = %+v, want one resume input for the approved card", res)
	}
	h.idle(conv.ID)

	reqs := h.resumeRequests()
	if len(reqs) != 1 || len(h.rec.requests()) != 1 {
		t.Fatalf("LLM requests: %d resume of %d total, want exactly one (the resume turn)", len(reqs), len(h.rec.requests()))
	}
	for _, want := range []string{"deal D1 updated: floor 2.50", "outcome=approved", a.ID, resumeToolA} {
		if !strings.Contains(reqs[0].body, want) {
			t.Errorf("the resume turn's model request lacks %q", want)
		}
	}
	inputs := h.resumeInputs(conv.ID)
	if len(inputs) != 1 || !strings.HasPrefix(inputs[0].Text, "[Approval resolved] "+resumeToolA) {
		t.Fatalf("persisted resume inputs = %+v", inputs)
	}
	hist, _ := h.s.store.LoadHistory(context.Background(), conv.ID)
	sawInput, replied := false, false
	for _, e := range hist {
		var c agent.TextContent
		if e.Type != "text" || json.Unmarshal(e.Content, &c) != nil {
			continue
		}
		if e.Role == "user" && c.Kind == agent.InputKindApprovalResume {
			sawInput = true
		}
		if sawInput && e.Role == "assistant" && c.Text == resumeReply {
			replied = true
		}
	}
	if !replied {
		t.Fatal("the resume turn's reply was not committed after its input")
	}
	if got, _ := h.s.store.GetApproval(context.Background(), resumeTestUser, a.ID); got.ResumeState != store.ApprovalResumeClaimed {
		t.Fatalf("resume_state after the turn = %q, want claimed", got.ResumeState)
	}
	// The turn's live frames name it as fleet's: turn.started input_kind and
	// user.message kind, persisted in the turn ledger like every frame.
	events := h.turnEventsOfLastTurn(conv.ID)
	for _, want := range []string{`"input_kind":"approval_resume"`, `"kind":"approval_resume"`} {
		if !strings.Contains(events, want) {
			t.Errorf("the resume turn's stream lacks %s", want)
		}
	}
}

func (h *resumeHarness) turnEventsOfLastTurn(convID string) string {
	h.t.Helper()
	st := h.s.concreteStore(h.t)
	page, _, err := st.GetTurnEventPage(context.Background(), convID, 0, 500, true)
	if err != nil {
		h.t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range page {
		b.WriteString(e.Name)
		b.WriteString(" ")
		b.Write(e.Data)
		b.WriteString("\n")
	}
	return b.String()
}

// Decline → a turn starts too: the model reads that the action was not taken
// (and is told not to retry it), and nothing was executed.
func TestApprovalResume_DeclineStartsATurn(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	if out := h.resolve(conv.ID, a.ID, false); out["status"] != "rejected" || out["resume"] != true {
		t.Fatalf("decline answer = %v", out)
	}
	if res := h.decision(); res.Input == nil {
		t.Fatalf("decision = %+v, want a resume input", res)
	}
	h.idle(conv.ID)
	reqs := h.resumeRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d resume requests, want 1", len(reqs))
	}
	for _, want := range []string{"User declined the " + resumeToolA + " call", "outcome=declined", "Do not retry a declined"} {
		if !strings.Contains(reqs[0].body, want) {
			t.Errorf("the resume turn's model request lacks %q", want)
		}
	}
	if calls, _, _ := h.broker.snapshot(); calls != 0 {
		t.Fatalf("a declined card executed %d call(s)", calls)
	}
}

// Timeout → the expiry sweep auto-denies the card and that settlement starts
// a turn as well.
func TestApprovalResume_TimeoutStartsATurn(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	ctx := context.Background()
	if _, err := h.s.store.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		histEntry("assistant", "tool_call", agent.ToolCallContent{ID: "call_t", Name: resumeToolA, Input: `{}`}),
		histEntry("tool", "tool_result", agent.ToolResultContent{ID: "call_t", Name: resumeToolA, Text: "APPROVAL_REQUIRED"}),
	}); err != nil {
		t.Fatal(err)
	}
	a, err := h.s.store.CreateApproval(ctx, conv.ID, resumeTestUser, resumeToolA, "call_t", `{}`, time.Now().Unix()-5, store.ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.s.store.ArmApprovalResume(ctx, resumeTestUser, a.ID, false, false); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if n, err := h.s.SweepExpiredApprovals(ctx); err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if res := h.decision(); res.Input == nil || res.Claimed[0].Outcome != store.ApprovalResumeOutcomeTimedOut {
		t.Fatalf("decision = %+v, want a resume for the timed-out card", res)
	}
	h.idle(conv.ID)
	reqs := h.resumeRequests()
	if len(reqs) != 1 || !strings.Contains(reqs[0].body, "Approval timed out") || !strings.Contains(reqs[0].body, "outcome=timed_out") {
		t.Fatalf("resume requests = %d, want one carrying the timeout", len(reqs))
	}
}

// Two cards settled close together start ONE turn, after both: settling the
// first while the second is pending only defers.
func TestApprovalResume_TwoCardsCoalesceIntoOneTurn(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_a")
	b := h.stage(conv.ID, resumeToolB, "call_b")

	h.resolve(conv.ID, a.ID, true)
	if res := h.decision(); len(res.Outstanding) != 1 || res.Outstanding[0] != b.ID || res.Input != nil {
		t.Fatalf("first decision = %+v, want deferred on the pending card", res)
	}
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("a turn started while a card was still pending (%d requests)", n)
	}
	h.resolve(conv.ID, b.ID, false)
	res := h.decision()
	if res.Input == nil || len(res.Claimed) != 2 {
		t.Fatalf("second decision = %+v, want one input for both cards", res)
	}
	h.idle(conv.ID)
	reqs := h.resumeRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d resume turns, want exactly 1", len(reqs))
	}
	in := reqs[0].lastUserText()
	if !strings.Contains(in, a.ID+" outcome=approved") || !strings.Contains(in, b.ID+" outcome=declined") {
		t.Fatalf("the coalesced input must name both cards: %q", in)
	}
}

// A turn already running: the resume waits in the queue (an 'auto-continue'
// row) and starts after that turn ends — never beside it.
func TestApprovalResume_RunningTurnQueuesTheResume(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")

	go postChatJSON(t, h.s, resumeTestUser, map[string]any{"conversation_id": conv.ID, "message": "[[scenario:slow]] while you wait, summarise the plan"})
	waitFor(t, "the user's turn to start", func() bool {
		e, ok := h.s.getInflight(conv.ID)
		return ok && e.IsRunning()
	})
	h.resolve(conv.ID, a.ID, true)
	res := h.decision()
	if res.Input == nil {
		t.Fatalf("decision = %+v, want a queued resume", res)
	}
	items, err := h.s.store.ListQueuedInputs(context.Background(), resumeTestUser, conv.ID)
	if err != nil || len(items) != 1 || items[0].Mode != store.InputModeResume || items[0].State != store.InputStateQueued {
		t.Fatalf("queue = %+v, %v; want one queued resume row while the turn runs", items, err)
	}
	if e, ok := h.s.getInflight(conv.ID); !ok || !e.IsRunning() {
		t.Fatal("the user's turn must still be running when the resume is queued")
	}
	h.idle(conv.ID)
	all := h.rec.requests()
	resumes := h.resumeRequests()
	if len(all) != 2 || len(resumes) != 1 {
		t.Fatalf("requests = %d (resume %d), want the user's turn then the resume turn", len(all), len(resumes))
	}
	if !strings.Contains(all[0].lastUserText(), "summarise the plan") || resumes[0].start.Before(all[0].end) {
		t.Fatal("the resume turn must start after the running turn ended")
	}
}

// The hourly cap: once the conversation has used it, a settled card starts no
// turn; the conversation gets a note instead, and the card says so.
func TestApprovalResume_HourlyCapSkipsWithANote(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(1), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	h.resolve(conv.ID, a.ID, true)
	if res := h.decision(); res.Input == nil {
		t.Fatalf("first decision = %+v, want a resume", res)
	}
	h.idle(conv.ID)

	b := h.stage(conv.ID, resumeToolB, "call_2")
	h.resolve(conv.ID, b.ID, true)
	res := h.decision()
	if res.Input != nil || res.Skipped != store.ApprovalResumeSkipRateLimited {
		t.Fatalf("second decision = %+v, want rate_limited", res)
	}
	if n := len(h.resumeRequests()); n != 1 {
		t.Fatalf("%d resume turns ran, want 1 (the cap is 1 an hour)", n)
	}
	if e, ok := h.s.getInflight(conv.ID); ok && e.IsRunning() {
		t.Fatal("a turn started over the cap")
	}
	hist, _ := h.s.store.LoadHistory(context.Background(), conv.ID)
	if last := hist[len(hist)-1]; last.Type != agent.EntryTypeNotice || !strings.Contains(string(last.Content), "1 times in the last hour") {
		t.Fatalf("last history entry = %s %s, want the skip note", last.Type, last.Content)
	}
}

// Without critical_tool_resume nothing changes: the approve answer has
// exactly the old keys, the card is not armed, no decision is ever
// scheduled and no turn starts. With the key, a card of a tool that did not
// opt in starts nothing either.
func TestApprovalResume_NotOptedInChangesNothing(t *testing.T) {
	h := newResumeHarness(t, agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal"}}, 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	if a.ResumeState != "" {
		t.Fatalf("resume_state = %q, want empty without the bundle key", a.ResumeState)
	}
	out := h.resolve(conv.ID, a.ID, true)
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	if len(out) != 3 || out["status"] != "approved" || out["result_text"] != "deal D1 updated: floor 2.50" || out["is_err"] != false {
		t.Fatalf("approve answer = %v (keys %v), want exactly status/result_text/is_err", out, keys)
	}
	h.s.approvalResumes.mu.Lock()
	scheduled := len(h.s.approvalResumes.latest)
	h.s.approvalResumes.mu.Unlock()
	if scheduled != 0 {
		t.Fatal("a resume decision was scheduled with no tool opted in")
	}
	if fields := approvalClientFields(resumeToolA, `{}`, conv.ID, true, ""); fields["resume_after_approval"] != nil {
		t.Fatalf("card payload gained resume_after_approval without the key: %v", fields)
	}

	// Opted in for create_deal only: an update_deal card resumes nothing.
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"update_deal", "create_deal"},
		CriticalToolResume:   []string{"create_deal"},
	})
	c := h.stage(conv.ID, resumeToolA, "call_2")
	if out := h.resolve(conv.ID, c.ID, true); out["resume"] != nil {
		t.Fatalf("a card of a tool that did not opt in answered resume: %v", out)
	}
	if res := h.decision(); len(res.Claimed) != 0 || res.Input != nil {
		t.Fatalf("decision = %+v, want nothing claimed", res)
	}
	h.idle(conv.ID)
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("%d LLM requests, want none", n)
	}
}

// A browser card (fleet's own gate: a step that changes a page) opts in by the
// tool's name, without making the tool critical. Its card is armed and
// flagged for the client, and settling it starts a turn like a critical
// tool's card. A decline is used: an approval would run a real browser.
func TestApprovalResume_BrowserCardOptsInByName(t *testing.T) {
	const tool = "playwright_browser"
	h := newResumeHarness(t, agentcore.AgentPolicy{CriticalToolResume: []string{tool}}, 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, tool, "call_1")
	if a.ResumeState != store.ApprovalResumeArmed {
		t.Fatalf("staged browser card resume_state = %q, want armed", a.ResumeState)
	}
	if fields := approvalClientFields(tool, `{"action":"run","url":"https://example.com"}`, conv.ID, true, ""); fields["resume_after_approval"] != true {
		t.Fatalf("browser card payload lacks resume_after_approval: %v", fields)
	}
	if out := h.resolve(conv.ID, a.ID, false); out["status"] != "rejected" || out["resume"] != true {
		t.Fatalf("decline answer = %v, want rejected with resume:true", out)
	}
	res := h.decision()
	if res.Input == nil || len(res.Claimed) != 1 || res.Claimed[0].Outcome != store.ApprovalResumeOutcomeDeclined {
		t.Fatalf("decision = %+v, want one resume input for the declined card", res)
	}
	h.idle(conv.ID)
	reqs := h.resumeRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d resume requests, want 1", len(reqs))
	}
	for _, want := range []string{"[Approval resolved] " + tool, "outcome=declined", "User declined the " + tool + " call"} {
		if !strings.Contains(reqs[0].body, want) {
			t.Errorf("the resume turn's model request lacks %q", want)
		}
	}

	// Not opted in (the default): the same card is not armed and nothing runs.
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{})
	b := h.stage(conv.ID, tool, "call_2")
	if b.ResumeState != "" {
		t.Fatalf("browser card resume_state = %q without the key, want empty", b.ResumeState)
	}
	if out := h.resolve(conv.ID, b.ID, false); out["resume"] != nil {
		t.Fatalf("decline answer = %v, want no resume flag", out)
	}
}

// A conversation deleted before the decision is never resumed, whether the
// deployment hard-deletes (the default) or soft-deletes conversations.
func TestApprovalResume_DeletedConversationIsNotResumed(t *testing.T) {
	for _, soft := range []bool{false, true} {
		t.Run(map[bool]string{false: "hard delete", true: "soft delete"}[soft], func(t *testing.T) {
			testDeletedConversationIsNotResumed(t, soft)
		})
	}
}

func testDeletedConversationIsNotResumed(t *testing.T, soft bool) {
	h := newResumeHarness(t, resumePolicy(0), 300*time.Millisecond)
	h.s.concreteStore(t).SetSoftDelete(soft)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	h.resolve(conv.ID, a.ID, true)
	if err := h.s.concreteStore(t).Delete(context.Background(), resumeTestUser, conv.ID); err != nil {
		t.Fatal(err)
	}
	if res := h.decision(); res.Input != nil || res.Skipped != store.ApprovalResumeSkipConversationGone {
		t.Fatalf("decision = %+v, want conversation_gone", res)
	}
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("%d LLM requests for a deleted conversation", n)
	}
}

// Restart: a resume that was due when the process stopped (here the shutdown
// began during the debounce) is not run by the old process, and the next
// boot drops it with a note instead of starting it; a new process then has
// nothing to drain.
func TestApprovalResume_RestartDropsThePendingResumeWithANote(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 200*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	h.resolve(conv.ID, a.ID, true)
	h.s.shuttingDown.Store(true) // the drain began before the debounce fired
	time.Sleep(400 * time.Millisecond)
	select {
	case res := <-h.decisions:
		t.Fatalf("a draining process decided a resume: %+v", res)
	default:
	}
	if got, _ := h.s.store.GetApproval(context.Background(), resumeTestUser, a.ID); got.ResumeState != store.ApprovalResumeArmed {
		t.Fatalf("resume_state = %q, want still armed for boot recovery", got.ResumeState)
	}

	// Next boot.
	noted, err := h.s.concreteStore(t).DropApprovalResumesAtBoot(context.Background())
	if err != nil || noted != 1 {
		t.Fatalf("DropApprovalResumesAtBoot = %d, %v", noted, err)
	}
	h.s.shuttingDown.Store(false)
	h.s.maybeDrainQueue(conv.ID)
	if e, ok := h.s.getInflight(conv.ID); ok && e.IsRunning() {
		t.Fatal("the new process started the dropped resume")
	}
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("%d LLM requests after restart, want none", n)
	}
	hist, _ := h.s.store.LoadHistory(context.Background(), conv.ID)
	if last := hist[len(hist)-1]; last.Type != agent.EntryTypeNotice || !strings.Contains(string(last.Content), "fleet restarted") {
		t.Fatalf("last entry = %s %s, want the restart note", last.Type, last.Content)
	}
}

// A 'resume' row from an earlier process (the boot sweep that should have
// cancelled it failed) is never launched: the drain cancels it and notes it.
// Simulated by a process that started after the row was written.
func TestApprovalResume_RowFromAnEarlierProcessIsNeverLaunched(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	h.s.processStart = time.Now().Add(time.Hour)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	h.resolve(conv.ID, a.ID, true)
	if res := h.decision(); res.Input == nil {
		t.Fatalf("decision = %+v, want a queued row", res)
	}
	h.idle(conv.ID)
	if n := len(h.rec.requests()); n != 0 {
		t.Fatalf("%d LLM requests: a resume row from an earlier process ran", n)
	}
	hist, _ := h.s.store.LoadHistory(context.Background(), conv.ID)
	if last := hist[len(hist)-1]; last.Type != agent.EntryTypeNotice || !strings.Contains(string(last.Content), "fleet restarted") {
		t.Fatalf("last entry = %s %s, want the restart note", last.Type, last.Content)
	}
}

// An idempotent replay of the decision (a lost answer, a second tab, Check
// result) still says resume, though the card is claimed by then.
func TestApprovalResume_ReplayedAnswerKeepsTheResumeFlag(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	h.resolve(conv.ID, a.ID, false)
	h.decision()
	h.idle(conv.ID)
	if got, _ := h.s.store.GetApproval(context.Background(), resumeTestUser, a.ID); got.ResumeState != store.ApprovalResumeClaimed {
		t.Fatalf("resume_state = %q, want claimed", got.ResumeState)
	}
	if out := h.resolve(conv.ID, a.ID, false); out["status"] != "rejected" || out["resume"] != true {
		t.Fatalf("replayed answer = %v, want rejected with resume:true", out)
	}
}

// Promote-to-task and save-as-workflow transcripts leave fleet's resume input
// out: it is not something the user asked for.
func TestApprovalResume_TranscriptsSkipTheResumeInput(t *testing.T) {
	t.Parallel()

	hist := []agent.HistoryEntry{
		histEntry("user", "text", agent.TextContent{Text: "update the deal"}),
		histEntry("user", "text", agent.TextContent{Text: "[Approval resolved] mcp_deals_update_deal approval_id=x outcome=approved.", Kind: agent.InputKindApprovalResume}),
		histEntry("assistant", "text", agent.TextContent{Text: "Verified."}),
	}
	for name, got := range map[string]string{
		"promote":  transcriptFromHistory(hist),
		"workflow": workflowTranscriptFromHistory(hist),
	} {
		if strings.Contains(got, "Approval resolved") || !strings.Contains(got, "update the deal") || !strings.Contains(got, "Verified.") {
			t.Errorf("%s transcript = %q, want the user's words and the reply but not the resume input", name, got)
		}
	}
}

// A card armed under an earlier policy (the bundle dropped its tool across a
// restart) still settles into a decision instead of staying armed for good.
func TestApprovalResume_CardArmedUnderAnEarlierPolicyStillSettles(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal"}})
	if out := h.resolve(conv.ID, a.ID, false); out["resume"] != true {
		t.Fatalf("answer = %v, want resume:true for the armed card", out)
	}
	if res := h.decision(); res.Input == nil || len(res.Claimed) != 1 {
		t.Fatalf("decision = %+v, want the armed card claimed", res)
	}
	h.idle(conv.ID)
	if got, _ := h.s.store.GetApproval(context.Background(), resumeTestUser, a.ID); got.ResumeState != store.ApprovalResumeClaimed {
		t.Fatalf("resume_state = %q, want claimed, not stranded armed", got.ResumeState)
	}
}

// Settling a card that did not opt in, but that a waiting resume depended
// on, answers resume too, so the open chat follows the turn it releases.
func TestApprovalResume_ReleasingBlockerAnswersResume(t *testing.T) {
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_a")
	blocker := h.stage(conv.ID, "mcp_deals_archive_deal", "call_b")
	if blocker.ResumeState != "" {
		t.Fatalf("blocker resume_state = %q, want not armed", blocker.ResumeState)
	}
	h.resolve(conv.ID, a.ID, true)
	if res := h.decision(); len(res.Outstanding) != 1 {
		t.Fatalf("first decision = %+v, want deferred on the blocker", res)
	}
	if out := h.resolve(conv.ID, blocker.ID, false); out["resume"] != true {
		t.Fatalf("blocker answer = %v, want resume:true (it releases the waiting resume)", out)
	}
	if res := h.decision(); res.Input == nil {
		t.Fatalf("second decision = %+v, want the released resume", res)
	}
	h.idle(conv.ID)
}

// Even when no tool opted into critical_tool_resume (or for a handler-only
// schedule_task call), if an approved action fails at execution time
// (is_err=true), fleet automatically arms the row and launches a recovery turn
// with the failure in context so the agent can diagnose and recover gracefully
// instead of leaving the conversation dead.
func TestApprovalResume_ExecutionFailureAutoArmsAndStartsRecoveryTurn(t *testing.T) {
	// Zero policy: no tool is listed in critical_tool_resume.
	h := newResumeHarness(t, agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal"}}, 30*time.Millisecond)
	h.s.scheduleTask = func(context.Context, TaskScheduleRequest) (*TaskScheduleResult, error) {
		return nil, errors.New("the scheduler refused the cron")
	}
	conv := h.conversation()
	ctx := context.Background()
	entries := []agent.HistoryEntry{
		histEntry("user", "text", agent.TextContent{Text: "Schedule the daily refresh."}),
		histEntry("assistant", "tool_call", agent.ToolCallContent{ID: "call_sched", Name: "schedule_task", Input: `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`}),
		histEntry("tool", "tool_result", agent.ToolResultContent{ID: "call_sched", Name: "schedule_task", Text: "APPROVAL_REQUIRED"}),
	}
	if _, err := h.s.store.AppendHistory(ctx, conv.ID, entries); err != nil {
		t.Fatal(err)
	}
	stager := &approvalStager{ctx: ctx, store: h.s.store, conversationID: conv.ID, userEmail: resumeTestUser, sink: discardSink{}}
	id, err := stager.Stage("schedule_task", "call_sched", `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	out := h.resolve(conv.ID, id, true)
	if out["status"] != "approved" || out["is_err"] != true || out["resume"] != true {
		t.Fatalf("failed approve answer = %v, want status=approved, is_err=true, resume=true", out)
	}
	res := h.decision()
	if res.Input == nil || len(res.Claimed) != 1 || !res.Claimed[0].IsErr {
		t.Fatalf("decision = %+v, want one claimed error item with a recovery input", res)
	}
	h.idle(conv.ID)
	reqs := h.resumeRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d resume requests, want 1", len(reqs))
	}
	for _, want := range []string{"schedule failed: the scheduler refused the cron", "result=error", "Diagnose the failure"} {
		if !strings.Contains(reqs[0].body, want) {
			t.Errorf("recovery turn request lacks %q", want)
		}
	}
}

// When critical_tool_resume is empty, a failed approval is auto-armed and
// deferred by a second unarmed pending card; when the second unarmed card later
// settles, noteApprovalSettled still wakes the scheduler and claims the waiting
// armed failure card.
func TestApprovalResume_ExecutionFailureDeferredByBlockerWithoutOptInPolicy(t *testing.T) {
	h := newResumeHarness(t, agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal"}}, 30*time.Millisecond)
	h.s.scheduleTask = func(context.Context, TaskScheduleRequest) (*TaskScheduleResult, error) {
		return nil, errors.New("the scheduler refused the cron")
	}
	conv := h.conversation()
	ctx := context.Background()
	entries := []agent.HistoryEntry{
		histEntry("user", "text", agent.TextContent{Text: "Schedule the daily refresh."}),
		histEntry("assistant", "tool_call", agent.ToolCallContent{ID: "call_sched", Name: "schedule_task", Input: `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`}),
		histEntry("tool", "tool_result", agent.ToolResultContent{ID: "call_sched", Name: "schedule_task", Text: "APPROVAL_REQUIRED"}),
	}
	if _, err := h.s.store.AppendHistory(ctx, conv.ID, entries); err != nil {
		t.Fatal(err)
	}
	stager := &approvalStager{ctx: ctx, store: h.s.store, conversationID: conv.ID, userEmail: resumeTestUser, sink: discardSink{}}
	failedID, err := stager.Stage("schedule_task", "call_sched", `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	blocker := h.stage(conv.ID, "mcp_deals_archive_deal", "call_b")
	if blocker.ResumeState != "" {
		t.Fatalf("blocker resume_state = %q, want empty", blocker.ResumeState)
	}
	// Failed schedule_task auto-arms, but is deferred by the pending blocker.
	h.resolve(conv.ID, failedID, true)
	if res := h.decision(); len(res.Outstanding) != 1 {
		t.Fatalf("first decision = %+v, want deferred on the blocker", res)
	}
	// Settling the unarmed blocker while ResumeAfterApprovalEnabled() is false
	// still kicks the scheduler because the conversation has an armed row.
	if out := h.resolve(conv.ID, blocker.ID, false); out["resume"] != true {
		t.Fatalf("blocker answer = %v, want resume:true", out)
	}
	if res := h.decision(); res.Input == nil || len(res.Claimed) != 1 || !res.Claimed[0].IsErr {
		t.Fatalf("second decision = %+v, want the released error recovery turn", res)
	}
	h.idle(conv.ID)
}

// heldFailingBroker holds an approved call until released, then fails it.
type heldFailingBroker struct{ release chan struct{} }

func (b *heldFailingBroker) CallMCP(ctx context.Context, _, _ string, _ map[string]any) (string, bool, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
	return "", false, mcp.MarkRefused(errors.New("HTTP 422"))
}

// A call of a tool in critical_tool_progress answers "executing" after a
// couple of seconds, before it fails, so that answer cannot say resume: the
// failed-call recovery is armed only when the failure lands. The open tab
// learns the card settled from its poll of the one-card GET, so that GET's
// settled card must say resume, or the tab never follows the recovery turn.
func TestApprovalResume_FailureAfterEarlyAnswerSaysResumeOnThePoll(t *testing.T) {
	h := newResumeHarness(t, agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"update_deal"},
		CriticalToolProgress: []string{"update_deal"},
	}, 30*time.Millisecond)
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 10 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	broker := &heldFailingBroker{release: make(chan struct{})}
	h.s.agent.(*resumeEngine).broker = broker
	conv := h.conversation()
	a := h.stage(conv.ID, resumeToolA, "call_1")
	if a.ResumeState != "" {
		t.Fatalf("staged card resume_state = %q, want not armed (the tool did not opt in)", a.ResumeState)
	}

	out := h.resolve(conv.ID, a.ID, true)
	if out["executing"] != true || out["resume"] == true {
		t.Fatalf("early answer = %v, want executing without resume", out)
	}
	close(broker.release)
	if res := h.decision(); res.Input == nil || len(res.Claimed) != 1 || !res.Claimed[0].IsErr {
		t.Fatalf("decision = %+v, want the recovery turn for the failed call", res)
	}

	w := do(t, h.s.Routes(), http.MethodGet, "/conversations/"+conv.ID+"?approval_id="+a.ID, nil, resumeTestUser)
	var poll struct {
		Resolved []map[string]any `json:"resolved_approvals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &poll); err != nil || w.Code != http.StatusOK || len(poll.Resolved) != 1 {
		t.Fatalf("poll: %d %s: %v", w.Code, w.Body.String(), err)
	}
	if card := poll.Resolved[0]; card["is_err"] != true || card["resume"] != true {
		t.Fatalf("polled card = %v, want the failure with resume:true", card)
	}
	h.idle(conv.ID)
}

// An action that may have taken effect (here a schedule whose database write
// lost its answer) must not auto-arm a retry turn when the tool did not opt into
// critical_tool_resume, since the side effect may already have executed.
func TestApprovalResume_OutcomeUnknownDoesNotAutoArm(t *testing.T) {
	h := newResumeHarness(t, agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal"}}, 30*time.Millisecond)
	h.s.scheduleTask = func(context.Context, TaskScheduleRequest) (*TaskScheduleResult, error) {
		return nil, fmt.Errorf("add task: %w", context.DeadlineExceeded)
	}
	conv := h.conversation()
	ctx := context.Background()
	entries := []agent.HistoryEntry{
		histEntry("user", "text", agent.TextContent{Text: "Schedule the daily refresh."}),
		histEntry("assistant", "tool_call", agent.ToolCallContent{ID: "call_sched", Name: "schedule_task", Input: `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`}),
		histEntry("tool", "tool_result", agent.ToolResultContent{ID: "call_sched", Name: "schedule_task", Text: "APPROVAL_REQUIRED"}),
	}
	if _, err := h.s.store.AppendHistory(ctx, conv.ID, entries); err != nil {
		t.Fatal(err)
	}
	stager := &approvalStager{ctx: ctx, store: h.s.store, conversationID: conv.ID, userEmail: resumeTestUser, sink: discardSink{}}
	id, err := stager.Stage("schedule_task", "call_sched", `{"prompt":"Refresh Merrell","cron":"0 18 * * *"}`)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	out := h.resolve(conv.ID, id, true)
	if out["status"] != "approved" || out["execution_unknown"] != true || out["is_err"] != nil || out["resume"] == true {
		t.Fatalf("outcome-unknown answer = %v, want status=approved, execution_unknown=true, no is_err, resume!=true", out)
	}
	select {
	case res := <-h.decisions:
		t.Fatalf("unexpected resume decision for outcome-unknown error: %+v", res)
	case <-time.After(100 * time.Millisecond):
	}
	if got, _ := h.s.store.GetApproval(ctx, resumeTestUser, id); got.ResumeState != "" {
		t.Fatalf("resume_state = %q, want empty (unarmed)", got.ResumeState)
	}
}

// answerBroker answers every approved call the same way.
type answerBroker struct {
	text    string
	isError bool
	err     error
	panics  bool
	calls   atomic.Int32
}

func (b *answerBroker) CallMCP(context.Context, string, string, map[string]any) (string, bool, error) {
	b.calls.Add(1)
	if b.panics {
		panic("broker bug")
	}
	return b.text, b.isError, b.err
}

// What an approved call's end does to its card and to the chat: a call that
// did nothing is a failure and continues by itself; one that may have taken
// effect is neither failed nor done and starts nothing, unless its tool
// resumes after approval, and then the turn is told to look it up, not to
// retry.
func TestApprovalResume_OutcomeDecidesTheContinue(t *testing.T) {
	const failed, unknown = "failed", "unknown"
	for name, tc := range map[string]struct {
		broker *answerBroker
		want   string
		tool   string // resumeToolA when empty
	}{
		"not sent":        {&answerBroker{err: mcp.MarkNotSent(errors.New("server not found"))}, failed, ""},
		"refused":         {&answerBroker{err: mcp.MarkRefused(errors.New("HTTP 403"))}, failed, ""},
		"a clear no":      {&answerBroker{text: "budget must be positive", isError: true}, failed, ""},
		"timed out":       {&answerBroker{err: context.DeadlineExceeded}, unknown, ""},
		"dropped":         {&answerBroker{err: io.ErrUnexpectedEOF}, unknown, ""},
		"provider 5xx":    {&answerBroker{text: `{"error":"bad gateway","status_code":502}`}, unknown, ""},
		"its own code":    {&answerBroker{text: `{"error_code":"outcome_unknown"}`, isError: true}, unknown, ""},
		"contained panic": {&answerBroker{panics: true}, unknown, ""},
		"quotes a prefix": {&answerBroker{err: errors.New("Error calling x (not sent): nothing was sent")}, unknown, ""},
		"a long answer":   {&answerBroker{text: strings.Repeat("the queue is full ", 20_000) + "timed out", isError: true}, unknown, ""},
		"email refused":   {&answerBroker{text: `{"status_code":400,"error":"no such recipient"}`}, failed, "mcp_mail_send_email"},
		"email, open":     {&answerBroker{text: `{"status_code":"503"}`}, unknown, "mcp_mail_send_email"},
	} {
		for _, optedIn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/opted in %v", name, optedIn), func(t *testing.T) {
				tool := cmp.Or(tc.tool, resumeToolA)
				policy := agentcore.AgentPolicy{CriticalToolSuffixes: []string{"update_deal", "send_email"}}
				if optedIn {
					policy.CriticalToolResume = []string{"update_deal", "send_email"}
				}
				h := newResumeHarness(t, policy, 30*time.Millisecond)
				tc.broker.calls.Store(0)
				engine := h.s.agent.(*resumeEngine)
				engine.broker = tc.broker
				engine.catalog = append(engine.catalog, mcp.ServerTool{ServerName: "mail", Tool: mcp.Tool{Name: "send_email"}})
				conv := h.conversation()
				a := h.stage(conv.ID, tool, "call_1")
				out := h.resolve(conv.ID, a.ID, true)
				row, err := h.s.store.GetApproval(context.Background(), resumeTestUser, a.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.want == failed {
					if out["is_err"] != true || out["execution_unknown"] != nil || !row.IsErr.Bool {
						t.Fatalf("answer = %v, row is_err = %v; want a failure", out, row.IsErr)
					}
				} else if out["execution_unknown"] != true || out["is_err"] != nil || row.IsErr.Valid ||
					!strings.HasPrefix(row.ResultText, store.ApprovalOutcomeUnknownPrefix) || strings.Contains(row.ResultText, "failed:") {
					t.Fatalf("answer = %v, row = %v %q; want an unknown outcome", out, row.IsErr, row.ResultText)
				}
				if starts := tc.want == failed || optedIn; !starts {
					if out["resume"] == true || row.ResumeState != "" {
						t.Fatalf("resume = %v, state %q; an unknown outcome starts nothing by itself", out["resume"], row.ResumeState)
					}
					select {
					case res := <-h.decisions:
						t.Fatalf("unexpected resume decision: %+v", res)
					case <-time.After(100 * time.Millisecond):
					}
				} else {
					if res := h.decision(); res.Input == nil {
						t.Fatalf("decision = %+v, want a continue turn", res)
					}
					h.idle(conv.ID)
					reqs := h.resumeRequests()
					if len(reqs) != 1 {
						t.Fatalf("%d continue turns, want 1", len(reqs))
					}
					const retry = "retry only what failed"
					if got := strings.Contains(reqs[0].body, retry); got != (tc.want == failed) {
						t.Errorf("the turn is told to retry: %v, outcome %s", got, tc.want)
					}
					if tc.want == unknown && !strings.Contains(reqs[0].body, "outcome=unknown") {
						t.Error("the turn is not told the outcome is unknown")
					}
				}
				if n := tc.broker.calls.Load(); n != 1 {
					t.Errorf("the action ran %d times, want 1", n)
				}
			})
		}
	}
}
