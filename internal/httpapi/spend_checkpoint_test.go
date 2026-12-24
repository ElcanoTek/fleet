package httpapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/store"
)

func TestChatRequestAttended(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		req  chatRequest
		want bool
	}{
		"typed":                 {chatRequest{Message: "hi"}, true},
		"card the user pressed": {chatRequest{Message: uiSubmissionPrefix + " x"}, true},
		"card a countdown sent": {chatRequest{Message: uiSubmissionPrefix + " x", autoSubmitted: true}, false},
		"patrol or timer":       {chatRequest{inputKind: agent.InputKindChatPatrol}, false},
		"approval resume":       {chatRequest{inputKind: agent.InputKindApprovalResume}, false},
		"administrator message": {chatRequest{inputKind: agent.InputKindAdminMessage, adminSender: "a@x.com"}, false},
	} {
		if got := tc.req.attended(); got != tc.want {
			t.Errorf("%s: attended = %v, want %v", name, got, tc.want)
		}
	}
}

// TestQueuedTurnAttended: what the queue drains carries whether a person sent
// it, so a patrol, an admin message or an auto-submitted card never gets the
// spend checkpoint's question.
func TestQueuedTurnAttended(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode, key string
		want      bool
	}{
		"queued by the user": {store.InputModeQueued, "k-1", true},
		"auto-submitted":     {store.InputModeQueued, store.UIAutoSubmitClientInputPrefix + "row", false},
		"patrol":             {store.InputModePatrol, "k-2", false},
		"admin":              {store.InputModeAdmin, "k-3", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := newFakeChatStore()
			eng := &fakeEngine{lastAttended: !tc.want}
			srv := newDefaultChatServer(t, eng, st)
			conv, err := st.CreateConversation(ctx, "u@x.com", "c", "generic", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.EnqueueInput(ctx, store.InputQueueRow{
				ID: "row", ConversationID: conv.ID, UserEmail: "u@x.com", ClientInputID: tc.key,
				Message: "go", Attachments: "[]", Mode: tc.mode,
			}); err != nil {
				t.Fatal(err)
			}
			srv.maybeDrainQueue(conv.ID)
			srv.DrainTurns(ctx)
			eng.mu.Lock()
			defer eng.mu.Unlock()
			if eng.turns != 1 || eng.lastAttended != tc.want {
				t.Fatalf("turns=%d attended=%v, want 1 turn, attended=%v", eng.turns, eng.lastAttended, tc.want)
			}
		})
	}
}

// reasoningProxy records request bodies and adds a reasoning_tokens detail to
// every usage chunk of the fake LLM, as OpenRouter reports it.
type reasoningProxy struct {
	next   http.Handler
	mu     sync.Mutex
	bodies []string
}

func (p *reasoningProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if strings.HasSuffix(r.URL.Path, "/chat/completions") {
		p.mu.Lock()
		p.bodies = append(p.bodies, string(body))
		p.mu.Unlock()
	}
	p.next.ServeHTTP(&reasoningWriter{w}, r)
}

type reasoningWriter struct{ http.ResponseWriter }

func (w *reasoningWriter) Write(b []byte) (int, error) {
	out := bytes.ReplaceAll(b, []byte(`"completion_tokens":5,`), []byte(`"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":3},`))
	if _, err := w.ResponseWriter.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (w *reasoningWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// TestChatTurnSpendCheckpointAndReasoningTokens drives POST /chat through the
// real engine: the checkpoint notice reaches the provider in exactly one call
// once spend crosses the operator's threshold and is never persisted, and the
// reasoning tokens the provider reported land on the turn's spend row, its
// turn_summary and its turn.completed frame.
func TestChatTurnSpendCheckpointAndReasoningTokens(t *testing.T) {
	t.Setenv("FLEET_CHAT_TURN_CHECKPOINT_USD", "0.03") // two completions
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("c1", "echo 1"), fakellm.BashStep("c2", "echo 2"),
		fakellm.BashStep("c3", "echo 3"), fakellm.TextStep("Findings. Continue?"),
	}})
	proxy := &reasoningProxy{next: fake.Handler()}
	agentcore.ConfigurePricing(agentcore.PricingConfig{Overrides: []agentcore.PricingOverride{
		{Model: spendTestModel, InputCostPerMillionTokens: 1000, OutputCostPerMillionTokens: 2000},
	}})
	t.Cleanup(func() { agentcore.ConfigurePricing(agentcore.PricingConfig{}) })
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	st := newFakeChatStore()
	srv := newDefaultChatServer(t, newResumeManager(t, proxy), st)

	body := postSpendTurn(t, srv, map[string]any{"message": "dig in", "model": spendTestModel})

	proxy.mu.Lock()
	var carrying []int
	turnCalls := 0
	for _, b := range proxy.bodies {
		if !strings.Contains(b, "dig in") || !strings.Contains(b, `"tools"`) {
			continue // auto-title and other auxiliary calls
		}
		turnCalls++
		if strings.Contains(b, "SPEND CHECKPOINT:") {
			carrying = append(carrying, turnCalls)
		}
	}
	proxy.mu.Unlock()
	if turnCalls != 4 || len(carrying) != 1 || carrying[0] != 3 {
		t.Errorf("notice in calls %v of %d, want only call 3 of 4", carrying, turnCalls)
	}
	if strings.Count(body, "event: fleet.spend_checkpoint") != 1 {
		t.Errorf("want one fleet.spend_checkpoint frame:\n%s", body)
	}
	if !strings.Contains(body, `"reasoning_tokens":12`) {
		t.Errorf("turn.completed lacks reasoning_tokens:\n%s", body)
	}
	rows := st.recordedTurnMetrics()
	if len(rows) != 1 || rows[0].ReasoningTokens != 12 || rows[0].CompletionTokens != 20 {
		t.Fatalf("turn_metrics = %+v, want 12 reasoning of 20 completion tokens", rows)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	hist := st.history[rows[0].ConversationID]
	summary := false
	for _, e := range hist {
		if strings.Contains(string(e.Content), "SPEND CHECKPOINT:") {
			t.Errorf("the notice was persisted: %s", e.Content)
		}
		summary = summary || e.Type == "turn_summary" && strings.Contains(string(e.Content), `"reasoning_tokens":12`)
	}
	if !summary {
		t.Error("turn_summary lacks reasoning_tokens")
	}
}
