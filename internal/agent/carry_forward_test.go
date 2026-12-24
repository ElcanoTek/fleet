package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func textStream(text string) fantasy.StreamResponse {
	return func(yield func(fantasy.StreamPart) bool) {
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t"}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: text}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t"}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop,
				Usage: fantasy.Usage{InputTokens: 100, OutputTokens: 10}})
	}
}

func toolCallStream(id, name, input string) fantasy.StreamResponse {
	return func(yield func(fantasy.StreamPart) bool) {
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "t"}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Let me check first."}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "t"}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: name, ToolCallInput: input}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls,
				Usage: fantasy.Usage{InputTokens: 100, OutputTokens: 10}})
	}
}

// streamScriptModel answers each streamed call from script and keeps the calls.
func streamScriptModel(calls *[]fantasy.Call, script ...func() (fantasy.StreamResponse, error)) *itMockModel {
	return &itMockModel{streamFunc: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
		n := len(*calls)
		*calls = append(*calls, call)
		if n >= len(script) {
			return nil, fmt.Errorf("unexpected call %d", n+1)
		}
		return script[n]()
	}}
}

func answers(s fantasy.StreamResponse) func() (fantasy.StreamResponse, error) {
	return func() (fantasy.StreamResponse, error) { return s, nil }
}

func summaryInput(t *testing.T, usage *int) agentcore.CompactionSummarizeInput {
	t.Helper()
	return agentcore.CompactionSummarizeInput{
		Prefix:              []fantasy.Message{fantasy.NewUserMessage("patrol deal 7"), {Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "At 91%."}}}},
		SystemPrompt:        "the run's own system prompt",
		Tools:               []fantasy.AgentTool{tools.NewChatPatrolTool()},
		MaxCompletionTokens: 32_000,
		Temperature:         0.3,
		RecordUsage:         func(fantasy.Usage, fantasy.ProviderMetadata) { *usage++ },
	}
}

// The summary call repeats the run's request and only appends to it.
func TestCachedSummaryReusesTheRunsPrefixAndRunsNoTool(t *testing.T) {
	var calls []fantasy.Call
	usage := 0
	in := summaryInput(t, &usage)
	model := streamScriptModel(&calls,
		// The tool has no handler in this context: were it run, it would say so.
		answers(toolCallStream("c1", tools.ChatPatrolToolName, `{"action":"cancel","schedule_id":"s1"}`)),
		answers(textStream("## Open issues\nnone")))
	got := summarizeBehindCachedPrompt(context.Background(), model, in, "write the notes")
	if got != "## Open issues\nnone" {
		t.Fatalf("summary = %q", got)
	}
	if len(calls) != 2 || usage != 2 {
		t.Fatalf("%d calls, %d metered; want both of 2", len(calls), usage)
	}
	first := calls[0]
	if len(first.Prompt) != 4 || first.Prompt[0].Role != fantasy.MessageRoleSystem || messageText(first.Prompt[0]) != in.SystemPrompt {
		t.Fatalf("prompt = %+v", first.Prompt)
	}
	for i, m := range in.Prefix {
		if messageText(first.Prompt[i+1]) != messageText(m) || first.Prompt[i+1].Role != m.Role {
			t.Errorf("history message %d changed", i)
		}
	}
	if messageText(first.Prompt[3]) != "write the notes" {
		t.Errorf("last message = %q, want the request", messageText(first.Prompt[3]))
	}
	if len(first.Tools) != 1 || first.Tools[0].GetName() != tools.ChatPatrolToolName {
		t.Errorf("tools = %+v, want the run's declarations", first.Tools)
	}
	if first.ToolChoice != nil && *first.ToolChoice != fantasy.ToolChoiceAuto {
		t.Errorf("tool_choice = %v; changing it drops Anthropic's cached messages", *first.ToolChoice)
	}
	refusal, isErr, ok := toolResultTextFor(t, calls[1].Prompt, "c1")
	if !ok || !isErr || !strings.Contains(refusal, "was not run") {
		t.Errorf("tool answer = %q (error %v, found %v), want the refusal", refusal, isErr, ok)
	}
}

func TestCachedSummaryGivesUpSoTheCallerFallsBack(t *testing.T) {
	call := answers(toolCallStream("c1", tools.ChatPatrolToolName, `{"action":"list"}`))
	for name, tc := range map[string]struct {
		script []func() (fantasy.StreamResponse, error)
		change func(*agentcore.CompactionSummarizeInput)
		calls  int
	}{
		"provider refuses":     {script: []func() (fantasy.StreamResponse, error){func() (fantasy.StreamResponse, error) { return nil, errors.New("400 bad request") }}, calls: 1},
		"only ever calls":      {script: []func() (fantasy.StreamResponse, error){call, call}, calls: 2},
		"nothing written":      {script: []func() (fantasy.StreamResponse, error){answers(textStream("  "))}, calls: 1},
		"prompt not known":     {change: func(in *agentcore.CompactionSummarizeInput) { in.Prefix = nil }},
		"over the run ceiling": {change: func(in *agentcore.CompactionSummarizeInput) { in.OverCeiling = func() bool { return true } }},
	} {
		t.Run(name, func(t *testing.T) {
			var calls []fantasy.Call
			usage := 0
			in := summaryInput(t, &usage)
			if tc.change != nil {
				tc.change(&in)
			}
			if got := summarizeBehindCachedPrompt(context.Background(), streamScriptModel(&calls, tc.script...), in, "write"); got != "" {
				t.Errorf("summary = %q, want none", got)
			}
			if len(calls) != tc.calls {
				t.Errorf("%d calls, want %d", len(calls), tc.calls)
			}
		})
	}
}

func TestSleepSummarizerWritesOnlyWhenItPays(t *testing.T) {
	ledger := PatrolLedger{Actions: []string{"act (call_id c9): succeeded"}, Decisions: []string{"plan (approval_id a1; approved, ran)"}, Pending: []string{"plan (approval_id a2; staged)"}}
	at := func(d time.Duration, ok bool, err error) func(context.Context) (time.Time, bool, error) {
		return func(context.Context) (time.Time, bool, error) { return time.Now().Add(d), ok, err }
	}
	reads := func(err error) func(context.Context, LedgerSpan, func(string) bool) (PatrolLedger, error) {
		return func(context.Context, LedgerSpan, func(string) bool) (PatrolLedger, error) { return ledger, err }
	}
	for _, tc := range []struct {
		name   string
		tokens int
		sleep  *PatrolSleep
		want   bool
	}{
		{"next run tomorrow", 30_000, &PatrolSleep{NextWake: at(24*time.Hour, true, nil), Ledger: reads(nil)}, true},
		{"next run in 15 minutes", 30_000, &PatrolSleep{NextWake: at(15*time.Minute, true, nil), Ledger: reads(nil)}, false},
		{"next run inside the cache lifetime", 30_000, &PatrolSleep{NextWake: at(time.Hour, true, nil), Ledger: reads(nil)}, false},
		{"already due", 30_000, &PatrolSleep{NextWake: at(-time.Minute, true, nil), Ledger: reads(nil)}, false},
		{"no next run", 30_000, &PatrolSleep{NextWake: at(24*time.Hour, false, nil), Ledger: reads(nil)}, false},
		{"schedule unreadable", 30_000, &PatrolSleep{NextWake: at(24*time.Hour, true, errors.New("db")), Ledger: reads(nil)}, false},
		{"small history", 19_000, &PatrolSleep{NextWake: at(24*time.Hour, true, nil), Ledger: reads(nil)}, false},
		{"action records unreadable", 30_000, &PatrolSleep{NextWake: at(24*time.Hour, true, nil), Ledger: reads(errors.New("db"))}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []fantasy.Call
			usage := 0
			model := streamScriptModel(&calls, answers(textStream("## Baseline values\n91%")))
			in := TurnInput{InputKind: InputKindChatPatrol, PatrolSleep: tc.sleep, History: []HistoryEntry{
				mustEntry("assistant", "turn_summary", TurnSummaryContent{CarryForward: &CarryForward{Text: "x", Actions: []string{"earlier act (call_id c1): succeeded"}}}),
			}}
			summarize, record := in.sleepSummarizer(model)
			notes := summarize(context.Background(), agentcore.SleepSummarizeInput{CompactionSummarizeInput: summaryInput(t, &usage), HistoryTokens: tc.tokens})
			if (notes != "") != tc.want || (record.Text != "") != tc.want || len(calls) != map[bool]int{true: 1}[tc.want] {
				t.Fatalf("notes %q, record %q, %d calls; want written = %v", notes, record.Text, len(calls), tc.want)
			}
			if !tc.want {
				return
			}
			for _, want := range append([]string{"## Baseline values\n91%", "earlier act (call_id c1)"}, append(append(ledger.Actions, ledger.Decisions...), ledger.Pending...)...) {
				if !strings.Contains(record.Text, want) {
					t.Errorf("record lacks %q:\n%s", want, record.Text)
				}
			}
			if !strings.HasPrefix(record.Text, compactionSummaryPrefix) || len(record.Actions) != 2 {
				t.Errorf("record opens %.40q with %d actions", record.Text, len(record.Actions))
			}
			if last := calls[0].Prompt[len(calls[0].Prompt)-1]; messageText(last) != carryForwardRequest {
				t.Errorf("request = %q", messageText(last))
			}
		})
	}
	if fn, _ := (TurnInput{PatrolSleep: &PatrolSleep{NextWake: at(24*time.Hour, true, nil), Ledger: reads(nil)}}).sleepSummarizer(&itMockModel{}); fn != nil {
		t.Error("a turn a person sent writes a record")
	}
}

// Between a refused call and the next completion the ceiling is read again.
func TestCachedSummaryStopsWhenTheFirstStepMeetsTheCeiling(t *testing.T) {
	call := answers(toolCallStream("c1", tools.ChatPatrolToolName, `{"action":"list"}`))
	var calls []fantasy.Call
	usage := 0
	in := summaryInput(t, &usage)
	in.OverCeiling = func() bool { return usage >= 1 }
	if got := summarizeBehindCachedPrompt(context.Background(), streamScriptModel(&calls, call, answers(textStream("notes"))), in, "write"); got != "" {
		t.Errorf("summary = %q, want none", got)
	}
	if len(calls) != 1 || usage != 1 {
		t.Errorf("%d calls, %d metered; want the first only", len(calls), usage)
	}

	// The compaction that asked for it buys no isolated summary either.
	calls, usage = nil, 0
	model := streamScriptModel(&calls, call, answers(textStream("notes")))
	in.Droppable, in.Model = in.Prefix[1:], model
	if got := messageText(buildInteractiveCompactionSummarizer(TurnConfig{Model: model, MaxTokens: 1024})(context.Background(), in)); !strings.HasPrefix(got, compactionSummaryPrefix) {
		t.Errorf("compaction summary = %q, want the placeholder", got)
	}
	if len(calls) != 1 {
		t.Errorf("the compaction made %d calls, want 1", len(calls))
	}
}

// The ledger is asked for everything the latest record does not cover, not
// only the run that is ending.
func TestLedgerSpanStartsAtTheLatestRecord(t *testing.T) {
	l := &chatLog{at: wakeStart}
	l.patrolStart(1)
	l.patrolEnd(1, nil)
	l.patrolStart(2)
	l.patrolEnd(2, nil)
	if carried, span := lastCarriedActions(l.entries); carried != nil || !span.Since.IsZero() || len(span.History) != len(l.entries) {
		t.Errorf("no record: %v, since %v, %d entries of %d", carried, span.Since, len(span.History), len(l.entries))
	}
	l.at = l.at.Add(time.Hour)
	l.patrolStart(3)
	l.patrolEnd(3, &CarryForward{Text: "x", Actions: []string{"act"}})
	recorded, at := len(l.entries), l.at
	l.at = l.at.Add(time.Hour)
	l.patrolStart(4)
	l.patrolEnd(4, nil)
	carried, span := lastCarriedActions(l.entries)
	if len(carried) != 1 || !span.Since.Equal(at) || len(span.History) != len(l.entries)-recorded {
		t.Errorf("after a record: %v, since %v, %d entries", carried, span.Since, len(span.History))
	}
}

func TestCarryForwardActionsAreBoundedNewestKept(t *testing.T) {
	earlier := make([]string, 0, maxCarriedActions+5)
	for i := range maxCarriedActions + 5 {
		earlier = append(earlier, fmt.Sprintf("act %02d", i))
	}
	got := newCarryForward("notes", PatrolLedger{Actions: []string{"newest", "act 44"}}, earlier, time.Now())
	if len(got.Actions) != maxCarriedActions || got.Actions[len(got.Actions)-1] != "newest" || strings.Contains(got.Text, "act 05") || !strings.Contains(got.Text, "older ones left out") {
		t.Errorf("%d actions, last %q", len(got.Actions), got.Actions[len(got.Actions)-1])
	}
}

// requestCapture keeps every completion request body.
type requestCapture struct {
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
	next   http.Handler
}

func (c *requestCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req map[string]json.RawMessage
	if json.Unmarshal(body, &req) == nil && req["messages"] != nil {
		c.mu.Lock()
		c.bodies = append(c.bodies, req)
		c.mu.Unlock()
	}
	c.next.ServeHTTP(w, r)
}

func (c *requestCapture) take() []map[string]json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.bodies
	c.bodies = nil
	return out
}

func dropCacheMarks(v any) {
	switch v := v.(type) {
	case map[string]any:
		delete(v, "cache_control")
		for _, child := range v {
			dropCacheMarks(child)
		}
	case []any:
		for _, child := range v {
			dropCacheMarks(child)
		}
	}
}

// wireMessages is a request's messages without the cache marks, which move
// from call to call and are not part of the cached text.
func wireMessages(t *testing.T, req map[string]json.RawMessage) []string {
	t.Helper()
	var messages []map[string]any
	if err := json.Unmarshal(req["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(messages))
	for i, m := range messages {
		dropCacheMarks(m)
		if parts, ok := m["content"].([]any); ok && len(parts) == 1 {
			if part, ok := parts[0].(map[string]any); ok && part["type"] == "text" {
				m["content"] = part["text"]
			}
		}
		b, _ := json.Marshal(m)
		out[i] = string(b)
	}
	return out
}

func requireWirePrefix(t *testing.T, name string, prefix, of []string) {
	t.Helper()
	if len(of) < len(prefix) {
		t.Fatalf("%s: %d messages, fewer than %d", name, len(of), len(prefix))
	}
	for i := range prefix {
		if prefix[i] != of[i] {
			t.Fatalf("%s: message %d differs\nbefore: %.300s\nafter:  %.300s", name, i, prefix[i], of[i])
		}
	}
}

// Two patrol runs a day apart through the real Manager: the first leaves a
// record, asked for behind its own prompt and tools on its own model; the
// second is sent the record, and all its steps share one prefix.
func TestPatrolRunsCompactOnSleepEndToEnd(t *testing.T) {
	fake := fakellm.New()
	// The fake picks its step by the assistant messages it is sent: three
	// before the first run, one (the last report) before the second.
	answer := fakellm.TextStep("Deal 7 is at 91%.")
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{answer, answer, answer, fakellm.BashStep("call_1", "echo pacing"), answer}})
	capture := &requestCapture{next: fake.Handler()}
	mgr := newFakeLLMManagerWithHandler(t, capture, nil)

	l := &chatLog{at: time.Now().Add(-48 * time.Hour)}
	for range 3 {
		l.human("Context: "+strings.Repeat("deal seven pacing detail. ", 1500), "Noted.")
	}
	run := func(n int, model string, next time.Duration) (*TurnResult, []map[string]json.RawMessage) {
		t.Helper()
		capture.take()
		sink := &recordingSink{}
		res, err := mgr.RunTurn(context.Background(), TurnInput{
			UserMessage: patrolText(n), InputKind: InputKindChatPatrol, Model: model, History: l.entries, ConversationID: "sleep",
			PatrolSleep: &PatrolSleep{
				NextWake: func(context.Context) (time.Time, bool, error) { return time.Now().Add(next), true, nil },
				Ledger: func(context.Context, LedgerSpan, func(string) bool) (PatrolLedger, error) {
					return PatrolLedger{Actions: []string{"ledger line"}}, nil
				},
			},
		}, sink)
		if err != nil {
			t.Fatalf("run %d: %v", n, err)
		}
		for _, e := range res.NewHistory {
			e.CreatedAt = time.Now().Add(-24 * time.Hour).Unix()
			l.entries = append(l.entries, e)
		}
		return res, capture.take()
	}
	carried := func(res *TurnResult) *CarryForward {
		var c TurnSummaryContent
		if err := json.Unmarshal(res.NewHistory[len(res.NewHistory)-1].Content, &c); err != nil {
			t.Fatal(err)
		}
		if c.TokenRate < 1 {
			t.Errorf("token_rate = %v, want a stored rate", c.TokenRate)
		}
		return c.CarryForward
	}

	res, reqs := run(1, wakeModel, 24*time.Hour)
	record := carried(res)
	if record == nil || !strings.Contains(record.Text, "ledger line") {
		t.Fatalf("record = %+v, want one with fleet's ledger", record)
	}
	if res.FinalText != "Deal 7 is at 91%." {
		t.Errorf("FinalText = %q: the notes leaked into the answer", res.FinalText)
	}
	last, notes := reqs[len(reqs)-2], reqs[len(reqs)-1]
	if string(last["model"]) != string(notes["model"]) {
		t.Errorf("notes asked of %s, the run is on %s", notes["model"], last["model"])
	}
	if !bytes.Equal(last["tools"], notes["tools"]) || !bytes.Equal(last["tool_choice"], notes["tool_choice"]) || !bytes.Equal(last["reasoning"], notes["reasoning"]) {
		t.Error("the notes call changed the tools, tool_choice or reasoning the run's prompt is cached with")
	}
	requireWirePrefix(t, "notes call", wireMessages(t, last), wireMessages(t, notes))

	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{answer, fakellm.BashStep("call_2", "echo pacing"), answer}})
	_, reqs = run(2, wakeModel, 10*time.Minute)
	if len(reqs) != 2 {
		t.Fatalf("run 2 made %d calls, want 2 and no notes: the next run is 10 minutes away", len(reqs))
	}
	first, second := wireMessages(t, reqs[0]), wireMessages(t, reqs[1])
	if !strings.Contains(strings.Join(first, "\n"), "ledger line") || len(reqs[0]["messages"]) >= len(last["messages"])*3/4 {
		t.Errorf("run 2 was sent %d bytes after %d; want it started from the record", len(reqs[0]["messages"]), len(last["messages"]))
	}
	requireWirePrefix(t, "run 2's second step", first, second)

	// The turn after it replays the wake as it was sent.
	capture.take()
	if _, err := mgr.RunTurn(context.Background(), TurnInput{UserMessage: "thanks", Model: wakeModel, History: l.entries, ConversationID: "sleep"}, &recordingSink{}); err != nil {
		t.Fatal(err)
	}
	requireWirePrefix(t, "the next turn", second, wireMessages(t, capture.take()[0]))
}

// A compaction in a live turn asks behind the turn's own prompt first and
// falls back to the isolated summary when that is refused.
func TestInteractiveCompactionTriesTheCachedPromptFirst(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		var calls []fantasy.Call
		usage := 0
		model := streamScriptModel(&calls, func() (fantasy.StreamResponse, error) {
			if refuse {
				return nil, errors.New("400 context length")
			}
			return textStream("behind the cache"), nil
		})
		in := summaryInput(t, &usage)
		in.Droppable, in.Model = in.Prefix[1:], model
		got := messageText(buildInteractiveCompactionSummarizer(TurnConfig{Model: model, MaxTokens: 1024})(context.Background(), in))
		if strings.Contains(got, "behind the cache") == refuse || !strings.HasPrefix(got, compactionSummaryPrefix) {
			t.Errorf("refuse=%v: summary = %q", refuse, got)
		}
		if last := calls[0].Prompt[len(calls[0].Prompt)-1]; messageText(last) != cachedCompactionRequest {
			t.Errorf("refuse=%v: first request = %q", refuse, messageText(last))
		}
	}
}

// Between the steps of a run fantasy sends the model's reasoning back, so it is
// part of the cached prompt: the notes call has to repeat it.
func TestSleepNotesKeepTheReasoningOfTheRunsSteps(t *testing.T) {
	fake := fakellm.New()
	fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("Deal 7 is at 91%.")}})
	next, calls := fake.Handler(), 0
	reasoned := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			calls++
		}
		if calls != 1 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []string{
			`{"index":0,"delta":{"role":"assistant","reasoning":"pacing first","reasoning_details":[{"type":"reasoning.text","text":"pacing first","format":"anthropic-claude-v1","index":0}]}}`,
			`{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","signature":"sig-1","format":"anthropic-claude-v1","index":0}]}}`,
			`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo pacing\"}"}}]}}`,
			`{"index":0,"delta":{},"finish_reason":"tool_calls"}`,
		} {
			fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[%s]}\n\n", wakeModel, choice)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	capture := &requestCapture{next: reasoned}
	mgr := newFakeLLMManagerWithHandler(t, capture, nil)
	l := &chatLog{at: time.Now().Add(-48 * time.Hour)}
	for range 3 {
		l.human("Context: "+strings.Repeat("deal seven pacing detail. ", 1500), "Noted.")
	}
	if _, err := mgr.RunTurn(context.Background(), TurnInput{
		UserMessage: patrolText(1), InputKind: InputKindChatPatrol, Model: wakeModel, History: l.entries, ConversationID: "reasoned",
		PatrolSleep: &PatrolSleep{
			NextWake: func(context.Context) (time.Time, bool, error) { return time.Now().Add(24 * time.Hour), true, nil },
			Ledger:   func(context.Context, LedgerSpan, func(string) bool) (PatrolLedger, error) { return PatrolLedger{}, nil },
		},
	}, &recordingSink{}); err != nil {
		t.Fatal(err)
	}
	reqs := capture.take()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want two steps and the notes", len(reqs))
	}
	last, notes := wireMessages(t, reqs[1]), wireMessages(t, reqs[2])
	if sent := strings.Join(last, "\n"); !strings.Contains(sent, "pacing first") || !strings.Contains(sent, "sig-1") {
		t.Fatalf("the run's second step was not sent the reasoning: %s", last[len(last)-2])
	}
	requireWirePrefix(t, "notes call", last, notes)
}
