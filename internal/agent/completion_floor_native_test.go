package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// geminiAPIFake answers the Gemini API's generateContent and
// streamGenerateContent like Gemini 4 at medium reasoning effort: a request
// whose generationConfig.maxOutputTokens is below 32,768 is spent on thinking
// and comes back with no text (finishReason MAX_TOKENS). It records each
// request's path and cap.
type geminiAPIFake struct {
	mu    sync.Mutex
	paths []string
	caps  []int64
}

func (f *geminiAPIFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		GenerationConfig struct {
			MaxOutputTokens *int64 `json:"maxOutputTokens"`
		} `json:"generationConfig"`
	}
	_ = json.Unmarshal(body, &req)
	capTokens := int64(-1)
	if req.GenerationConfig.MaxOutputTokens != nil {
		capTokens = *req.GenerationConfig.MaxOutputTokens
	}
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.caps = append(f.caps, capTokens)
	f.mu.Unlock()

	candidate := map[string]any{"index": 0, "finishReason": "MAX_TOKENS", "content": map[string]any{"role": "model", "parts": []map[string]any{}}}
	if capTokens >= gemini4Floor {
		candidate["finishReason"] = "STOP"
		candidate["content"] = map[string]any{"role": "model", "parts": []map[string]any{{"text": "step 1 tiered 4,112 domains"}}}
	}
	resp, _ := json.Marshal(map[string]any{
		"candidates":    []map[string]any{candidate},
		"modelVersion":  "gemini-4-hydrogen",
		"usageMetadata": map[string]any{"promptTokenCount": 100, "candidatesTokenCount": 20, "thoughtsTokenCount": 400, "totalTokenCount": 520},
	})
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+string(resp)+"\r\n\r\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(resp)
}

// The default model reached through a native google provider entry (the
// Gemini API, not OpenRouter) is still Gemini 4, but the resolver strips the
// entry's "google/" routing prefix, so the model reports the bare id
// gemini-4-hydrogen. The output floor must recognise that id too: the
// compaction summary and the forced final summary below go through the real
// google provider to a Gemini API fake that, like Gemini 4, answers only when
// the cap reaches 32,768.
func TestNativeGoogleGemini4_SummariesUseTheOutputFloor(t *testing.T) {
	fake := &geminiAPIFake{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	resolver, err := agentcore.NewModelResolverWithProviders([]agentcore.ProviderConfig{{
		Name: "google", Type: agentcore.ProviderTypeGoogle, APIKey: "test-gemini-key",
		BaseURL: srv.URL, ContextWindowTokens: 1_048_576,
	}})
	if err != nil {
		t.Fatalf("NewModelResolverWithProviders: %v", err)
	}
	model, err := resolver.Resolve(context.Background(), agentcore.DefaultCoreModel)
	if err != nil {
		t.Fatalf("Resolve(%s): %v", agentcore.DefaultCoreModel, err)
	}
	if model.Model() != "gemini-4-hydrogen" {
		t.Fatalf("native google model id = %q, want the bare Gemini API id gemini-4-hydrogen", model.Model())
	}

	msg := buildScheduledCompactionSummarizer(model)(context.Background(), agentcore.CompactionSummarizeInput{
		Droppable: []fantasy.Message{fantasy.NewUserMessage("step 1: tiered 4,112 domains")},
	})
	if text := messageText(msg); strings.Contains(text, "messages compacted") || !strings.Contains(text, "tiered 4,112 domains") {
		t.Errorf("compaction summary = %q, want the model's summary, not the placeholder", text)
	}

	final, err := buildInteractiveFinalize(TurnConfig{Model: model, MaxTokens: agentcore.DefaultMaxCompletionTokens})(context.Background(), agentcore.FinalizeInput{
		RoundToolEvents: 2,
		Messages:        []fantasy.Message{fantasy.NewUserMessage("summarize the tool results")},
		SystemPrompt:    "sys",
	})
	if err != nil {
		t.Fatalf("forced final summary: %v", err)
	}
	if !strings.Contains(final, "tiered 4,112 domains") {
		t.Errorf("forced final summary = %q, want the model's answer", final)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	wantPaths := []string{"/v1beta/models/gemini-4-hydrogen:generateContent", "/v1beta/models/gemini-4-hydrogen:streamGenerateContent"}
	if strings.Join(fake.paths, " ") != strings.Join(wantPaths, " ") {
		t.Fatalf("Gemini API paths = %v, want %v", fake.paths, wantPaths)
	}
	for i, got := range fake.caps {
		if got != gemini4Floor {
			t.Errorf("%s sent maxOutputTokens = %d, want %d", fake.paths[i], got, gemini4Floor)
		}
	}
}
