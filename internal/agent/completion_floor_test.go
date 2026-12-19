package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/fakellm"
)

// gemini4Floor is Gemini 4's completion-token floor (agentcore
// CompletionTokensForModel): Google's migration guide says to raise any
// max_output_tokens under 32K to at least 32,768.
const gemini4Floor = 32_768

// thinkingModel behaves like Gemini 4 at medium reasoning effort when its slug
// is a Gemini 4 one (isGemini4ID): thinking is charged against max_output_tokens, so a call
// whose cap is below the floor is spent entirely on thinking and comes back
// with no text (finish=length). Any other slug answers under any cap. It
// records every call's MaxOutputTokens.
type thinkingModel struct {
	slug string
	text string

	mu   sync.Mutex
	caps []int64 // MaxOutputTokens per call; -1 when the call sent none
}

func (m *thinkingModel) record(call fantasy.Call) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	capTokens := int64(-1)
	if call.MaxOutputTokens != nil {
		capTokens = *call.MaxOutputTokens
	}
	m.caps = append(m.caps, capTokens)
	return !isGemini4ID(m.slug) || capTokens >= gemini4Floor
}

// isGemini4ID reports whether id names a Gemini Helium or Gemini 4 model on
// any route: the OpenRouter slug (google/gemini-helium, google/gemini-4-hydrogen)
// or a native Gemini API id (gemini-helium, models/gemini-helium,
// gemini-4-hydrogen, models/gemini-4-hydrogen).
func isGemini4ID(id string) bool {
	id = strings.ToLower(id)
	name := id[strings.LastIndex(id, "/")+1:]
	return strings.HasPrefix(name, "gemini-helium") || strings.HasPrefix(name, "gemini-4")
}

func (m *thinkingModel) onlyCap(t *testing.T) int64 {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.caps) != 1 {
		t.Fatalf("%s received %d model calls, want 1", m.slug, len(m.caps))
	}
	return m.caps[0]
}

func (m *thinkingModel) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	usage := fantasy.Usage{InputTokens: 100, OutputTokens: 20, ReasoningTokens: 400}
	if !m.record(call) {
		return &fantasy.Response{FinishReason: fantasy.FinishReasonLength, Usage: usage}, nil
	}
	return &fantasy.Response{
		Content:      fantasy.ResponseContent{fantasy.TextContent{Text: m.text}},
		FinishReason: fantasy.FinishReasonStop,
		Usage:        usage,
	}, nil
}

func (m *thinkingModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	answered := m.record(call)
	return func(yield func(fantasy.StreamPart) bool) {
		finish := fantasy.FinishReasonLength
		if answered {
			finish = fantasy.FinishReasonStop
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, Delta: m.text}) {
				return
			}
		}
		yield(fantasy.StreamPart{
			Type:         fantasy.StreamPartTypeFinish,
			FinishReason: finish,
			Usage:        fantasy.Usage{InputTokens: 100, OutputTokens: 20, ReasoningTokens: 400},
		})
	}, nil
}

func (m *thinkingModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("not supported")
}

func (m *thinkingModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("not supported")
}

func (m *thinkingModel) Provider() string { return "fake" }
func (m *thinkingModel) Model() string    { return m.slug }

// A compaction summary on a Gemini 4 run must be bought with the model's
// output floor, not the summarizer's 4,096 cap: below the floor Gemini 4
// spends the whole cap thinking, the summary comes back empty, and the run's
// dropped history is replaced by the one-line placeholder after the call was
// already billed. Other families keep the 4,096 cap.
func TestCompactionSummarizers_UseTheModelsOutputFloor(t *testing.T) {
	builders := map[string]func(fantasy.LanguageModel) func(context.Context, agentcore.CompactionSummarizeInput) fantasy.Message{
		"interactive": func(m fantasy.LanguageModel) func(context.Context, agentcore.CompactionSummarizeInput) fantasy.Message {
			return buildInteractiveCompactionSummarizer(TurnConfig{Model: m})
		},
		"scheduled": buildScheduledCompactionSummarizer,
	}
	for name, build := range builders {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				slug    string
				wantCap int64
			}{
				{agentcore.DefaultCoreModel, gemini4Floor},
				{agentcore.DefaultFallbackModel, gemini4Floor},
				{"gemini-helium", gemini4Floor},        // native google provider entry
				{"gemini-4-hydrogen", gemini4Floor},    // native google provider entry
				{"models/gemini-4-neon", gemini4Floor}, // the Gemini API's models/ form
				{"anthropic/claude-opus-5.5", 4096},
			} {
				model := &thinkingModel{slug: tc.slug, text: "step 1 tiered 4,112 domains"}
				in := agentcore.CompactionSummarizeInput{
					Droppable: []fantasy.Message{fantasy.NewUserMessage("step 1: tiered 4,112 domains")},
				}
				msg := build(model)(context.Background(), in)

				if got := model.onlyCap(t); got != tc.wantCap {
					t.Errorf("%s summarizer MaxOutputTokens = %d, want %d", tc.slug, got, tc.wantCap)
				}
				text := messageText(msg)
				if strings.Contains(text, "messages compacted") || !strings.Contains(text, "tiered 4,112 domains") {
					t.Errorf("%s compaction summary = %q, want the model's summary, not the placeholder", tc.slug, text)
				}
			}
		})
	}
}

// The forced final summary (a turn that ran tools but wrote no answer) must
// ask Gemini 4 for at least its floor: the turn's configured cap (16,384 by
// default) is below it, so the recovery call that exists to coax out an
// answer would come back empty too.
func TestForcedFinalSummary_UsesTheModelsOutputFloor(t *testing.T) {
	for _, tc := range []struct {
		slug    string
		wantCap int64
	}{
		{agentcore.DefaultCoreModel, gemini4Floor},
		{agentcore.DefaultFallbackModel, gemini4Floor},
		{"gemini-helium", gemini4Floor},
		{"gemini-4-hydrogen", gemini4Floor},
		{"anthropic/claude-opus-5.5", agentcore.DefaultMaxCompletionTokens},
	} {
		model := &thinkingModel{slug: tc.slug, text: "Here is what the tools found."}
		hook := buildInteractiveFinalize(TurnConfig{Model: model, MaxTokens: agentcore.DefaultMaxCompletionTokens})
		got, err := hook(context.Background(), agentcore.FinalizeInput{
			RoundToolEvents: 2,
			Messages:        []fantasy.Message{fantasy.NewUserMessage("summarize the tool results")},
			SystemPrompt:    "sys",
		})
		if err != nil {
			t.Fatalf("%s forced summary: %v", tc.slug, err)
		}
		if gotCap := model.onlyCap(t); gotCap != tc.wantCap {
			t.Errorf("%s forced summary MaxOutputTokens = %d, want %d", tc.slug, gotCap, tc.wantCap)
		}
		if got != "Here is what the tools found." {
			t.Errorf("%s forced summary text = %q, want the model's answer", tc.slug, got)
		}
	}
}

// maxTokensRecorder records the output cap of every chat-completions request
// before handing it to the fake LLM.
type maxTokensRecorder struct {
	next http.Handler
	mu   sync.Mutex
	caps []int64
}

func (c *maxTokensRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req struct {
		MaxTokens           *int64 `json:"max_tokens"`
		MaxCompletionTokens *int64 `json:"max_completion_tokens"`
	}
	if json.Unmarshal(body, &req) == nil {
		capTokens := int64(-1)
		switch {
		case req.MaxCompletionTokens != nil:
			capTokens = *req.MaxCompletionTokens
		case req.MaxTokens != nil:
			capTokens = *req.MaxTokens
		}
		c.mu.Lock()
		c.caps = append(c.caps, capTokens)
		c.mu.Unlock()
	}
	c.next.ServeHTTP(w, r)
}

// A manual "Summarize and continue" on a Gemini 4 conversation must reach the
// provider with the model's output floor; the summarize call's own 4,096 cap
// is below it and returns an empty summary, which fails the summarize.
func TestSummarize_UsesTheModelsOutputFloor(t *testing.T) {
	for _, tc := range []struct {
		slug    string
		wantCap int64
	}{
		{agentcore.DefaultCoreModel, gemini4Floor},
		{agentcore.DefaultFallbackModel, gemini4Floor},
		{"anthropic/claude-opus-5.5", 4096},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			fake := fakellm.New()
			fake.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{fakellm.TextStep("the brief")}})
			rec := &maxTokensRecorder{next: fake.Handler()}
			mgr := newFakeLLMManagerWithHandler(t, rec, nil)

			history := []HistoryEntry{
				mustEntry("user", "text", TextContent{Text: "tier these domains"}),
				mustEntry("assistant", "text", TextContent{Text: "done: 412 premium"}),
			}
			if _, err := mgr.Summarize(context.Background(), SummarizeInput{History: history, Model: tc.slug}); err != nil {
				t.Fatalf("Summarize: %v", err)
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if len(rec.caps) != 1 {
				t.Fatalf("recorded %d model requests, want 1", len(rec.caps))
			}
			if rec.caps[0] != tc.wantCap {
				t.Errorf("summarize request output cap = %d, want %d", rec.caps[0], tc.wantCap)
			}
		})
	}
}
