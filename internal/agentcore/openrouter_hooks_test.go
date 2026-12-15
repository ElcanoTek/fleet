package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	openaisdk "github.com/charmbracelet/openai-go"
)

type reasoningRecordingObserver struct {
	mu                   sync.Mutex
	emptyReasoningDeltas int
	reasoningDeltas      []string
	sawReasoningEnd      bool
}

func (o *reasoningRecordingObserver) Observe(eventType string, payload map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch eventType {
	case "reasoning.delta":
		txt, _ := payload["text"].(string)
		if txt == "" {
			o.emptyReasoningDeltas++
		}
		o.reasoningDeltas = append(o.reasoningDeltas, txt)
	case "reasoning.end":
		o.sawReasoningEnd = true
	}
}

func writeSSEChunks(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, c := range chunks {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// TestOpenRouterProvider_GrokMixedReasoningStreamDoesNotPanic reproduces
// production incident inc_53ee9b9bcee4bc4dd57f77c53ac97650 on x-ai/grok-4.7:
// an OpenRouter reasoning stream whose initial chunk does not carry an
// xai-responses/openai-responses format prefix (leaving ResponsesReasoningMetadata
// uninitialized), followed by xai-responses-v1 reasoning chunks (including
// reasoning.text, sparse/negative summary indices, and terminal
// reasoning.encrypted data) and a tool call, must stream cleanly without
// triggering a synchronous run-boundary panic and must round-trip
// xai-responses-v1 reasoning_details on Step 1 for x-ai/* slugs.
func TestOpenRouterProvider_GrokMixedReasoningStreamDoesNotPanic(t *testing.T) {
	var (
		mu       sync.Mutex
		requests [][]byte
		callNum  int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, body)
		callNum++
		n := callNum
		mu.Unlock()

		if n == 1 {
			writeSSEChunks(w,
				// Chunk 1: initial reasoning summary arrives before format has xai-responses prefix.
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"role":"assistant","reasoning_details":[{"type":"reasoning.summary","format":"x-ai-v1","summary":"Redoing the Venustas","index":0}]},"finish_reason":null}]}`,
				// Chunk 2: xai-responses-v1 reasoning.text delta (empty summary, non-empty text).
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","format":"xai-responses-v1","text":" spend check","index":0}]},"finish_reason":null}]}`,
				// Chunk 3: empty reasoning keepalive delta (neither summary nor text nor data).
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","format":"xai-responses-v1","text":"","index":0}]},"finish_reason":null}]}`,
				// Chunk 4: sparse summary index (> len) and negative summary index.
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.summary","format":"xai-responses-v1","summary":"second block","index":2},{"type":"reasoning.summary","format":"xai-responses-v1","summary":" clamped","index":-1}]},"finish_reason":null}]}`,
				// Chunk 5: terminal encrypted reasoning payload under xai-responses-v1 (panicked at currentState.metadata.EncryptedContent).
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","format":"xai-responses-v1","data":"enc_grok_payload_abc","id":"rs_grok_1","index":1}]},"finish_reason":null}]}`,
				// Chunk 6: tool call to echo_stub so Step 1 serializes Step 0's assistant ReasoningPart back to OpenRouter.
				`{"id":"gen-1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_grok_1","type":"function","function":{"name":"echo_stub","arguments":"{\"msg\":\"ventus\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":40,"total_tokens":140,"completion_tokens_details":{"reasoning_tokens":20},"prompt_tokens_details":{"cached_tokens":0}}}`,
			)
			return
		}

		writeSSEChunks(w,
			`{"id":"gen-2","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"role":"assistant","content":"Venustas total spend is $687.43."},"finish_reason":"stop"}],"usage":{"prompt_tokens":150,"completion_tokens":15,"total_tokens":165}}`,
		)
	}))
	defer srv.Close()

	t.Setenv(openRouterBaseURLOverrideEnv, srv.URL)

	provider, err := newOpenRouterProvider("test-openrouter-key")
	if err != nil {
		t.Fatalf("newOpenRouterProvider: %v", err)
	}
	model, err := provider.LanguageModel(context.Background(), "x-ai/grok-4.7")
	if err != nil {
		t.Fatalf("LanguageModel: %v", err)
	}

	type echoArgs struct {
		Msg string `json:"msg"`
	}
	echoTool := fantasy.NewAgentTool("echo_stub", "echoes input", func(_ context.Context, in echoArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("ok:" + in.Msg), nil
	})

	obs := &reasoningRecordingObserver{}
	res, err := Run(
		context.Background(),
		ModeInteractive,
		RunConfig{
			ConversationID: "conv-grok-panic-repro",
			NativeTools:    []fantasy.AgentTool{echoTool},
		},
		Deps{
			Model:    model,
			Input:    stubInput{system: "You are Victoria.", user: "Check Venustas SSP spend", label: "grok-repro"},
			Policy:   passPolicy{},
			Observer: obs,
		},
	)
	if err != nil {
		if errors.Is(err, ErrRunBoundaryPanic) {
			t.Fatalf("Run hit synchronous panic boundary (reproduced bug): %v", err)
		}
		t.Fatalf("Run failed: %v", err)
	}
	if !strings.Contains(res.FinalText, "$687.43") {
		t.Fatalf("FinalText = %q, want Venustas spend summary", res.FinalText)
	}

	obs.mu.Lock()
	sawEnd := obs.sawReasoningEnd
	emptyDeltas := obs.emptyReasoningDeltas
	deltas := append([]string(nil), obs.reasoningDeltas...)
	obs.mu.Unlock()

	if !sawEnd {
		t.Fatal("expected reasoning.end event to fire")
	}
	if emptyDeltas != 0 {
		t.Errorf("emitted %d empty reasoning.delta events, want 0 (deltas=%q)", emptyDeltas, deltas)
	}
	joinedReasoning := strings.Join(deltas, "")
	if !strings.Contains(joinedReasoning, "Redoing the Venustas") || !strings.Contains(joinedReasoning, "spend check") {
		t.Errorf("reasoning deltas = %q, want both summary and reasoning.text content", joinedReasoning)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("captured %d requests, want 2", len(requests))
	}
	step2Body := string(requests[1])
	if !strings.Contains(step2Body, `"xai-responses-v1"`) || !strings.Contains(step2Body, `"enc_grok_payload_abc"`) {
		t.Errorf("step 2 outbound body did not preserve xai-responses-v1 encrypted reasoning for x-ai/grok-4.7:\n%s", step2Body)
	}
	if !strings.Contains(step2Body, "Redoing the Venustas spend check") {
		t.Errorf("step 2 outbound body lost chunk 1 summary text before format transition:\n%s", step2Body)
	}
	if strings.Contains(step2Body, `"format":"unknown"`) {
		t.Errorf("step 2 outbound body fell back to format=unknown for x-ai/grok-4.7:\n%s", step2Body)
	}
}

// TestOpenRouterProvider_GrokUnknownFormatPreservesAllChunks verifies that an
// x-ai/* stream whose reasoning chunks never transition to xai-responses-v1
// (staying on an unrecognized format across 3+ chunks) keeps ProviderMetadata
// unset so Step 2 replays the complete reasoning text via the <thoughts>
// fallback rather than truncating to only the second chunk.
func TestOpenRouterProvider_GrokUnknownFormatPreservesAllChunks(t *testing.T) {
	var (
		mu       sync.Mutex
		requests [][]byte
		callNum  int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, body)
		callNum++
		n := callNum
		mu.Unlock()

		if n == 1 {
			writeSSEChunks(w,
				`{"id":"gen-u1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"role":"assistant","reasoning_details":[{"type":"reasoning.text","format":"unknown","text":"first chunk ","index":0}]},"finish_reason":null}]}`,
				`{"id":"gen-u1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","format":"unknown","text":"second chunk ","index":0}]},"finish_reason":null}]}`,
				`{"id":"gen-u1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","format":"unknown","text":"third chunk","index":0}]},"finish_reason":null}]}`,
				`{"id":"gen-u1","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_u1","type":"function","function":{"name":"echo_stub","arguments":"{\"msg\":\"check\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":15,"total_tokens":35}}`,
			)
			return
		}
		writeSSEChunks(w,
			`{"id":"gen-u2","object":"chat.completion.chunk","model":"x-ai/grok-4.7","choices":[{"index":0,"delta":{"role":"assistant","content":"Done."},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":5,"total_tokens":35}}`,
		)
	}))
	defer srv.Close()

	t.Setenv(openRouterBaseURLOverrideEnv, srv.URL)

	provider, err := newOpenRouterProvider("test-openrouter-key")
	if err != nil {
		t.Fatalf("newOpenRouterProvider: %v", err)
	}
	model, err := provider.LanguageModel(context.Background(), "x-ai/grok-4.7")
	if err != nil {
		t.Fatalf("LanguageModel: %v", err)
	}

	type echoArgs struct {
		Msg string `json:"msg"`
	}
	echoTool := fantasy.NewAgentTool("echo_stub", "echoes input", func(_ context.Context, in echoArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("ok:" + in.Msg), nil
	})

	_, err = Run(
		context.Background(),
		ModeInteractive,
		RunConfig{
			ConversationID: "conv-grok-unknown-format",
			NativeTools:    []fantasy.AgentTool{echoTool},
		},
		Deps{
			Model:  model,
			Input:  stubInput{system: "sys", user: "run check", label: "unknown-format"},
			Policy: passPolicy{},
		},
	)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("captured %d requests, want 2", len(requests))
	}
	step2Body := string(requests[1])
	if !strings.Contains(step2Body, "<thoughts>first chunk second chunk third chunk</thoughts>") {
		t.Errorf("step 2 outbound body did not preserve all 3 unknown-format reasoning chunks:\n%s", step2Body)
	}
}

// TestOpenRouterProvider_GoogleFormatTransitionDoesNotPanic ensures that a
// stream starting reasoning before googleMetadata is allocated and ending on a
// google-gemini reasoning.encrypted signature chunk does not dereference nil.
func TestOpenRouterProvider_GoogleFormatTransitionDoesNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		writeSSEChunks(w,
			`{"id":"gen-g1","object":"chat.completion.chunk","model":"google/gemini-4-neon","choices":[{"index":0,"delta":{"role":"assistant","reasoning_details":[{"type":"reasoning.text","format":"unknown","text":"checking deals","index":0}]},"finish_reason":null}]}`,
			`{"id":"gen-g1","object":"chat.completion.chunk","model":"google/gemini-4-neon","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","format":"google-gemini-v1","data":"sig_xyz","id":"tool_1","index":0}]},"finish_reason":null}]}`,
			`{"id":"gen-g1","object":"chat.completion.chunk","model":"google/gemini-4-neon","choices":[{"index":0,"delta":{"content":"All set."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}}`,
		)
	}))
	defer srv.Close()

	t.Setenv(openRouterBaseURLOverrideEnv, srv.URL)

	provider, err := newOpenRouterProvider("test-openrouter-key")
	if err != nil {
		t.Fatalf("newOpenRouterProvider: %v", err)
	}
	model, err := provider.LanguageModel(context.Background(), "google/gemini-4-neon")
	if err != nil {
		t.Fatalf("LanguageModel: %v", err)
	}

	res, err := Run(
		context.Background(),
		ModeInteractive,
		RunConfig{ConversationID: "conv-google-transition"},
		Deps{
			Model:  model,
			Input:  stubInput{system: "sys", user: "hi", label: "google-transition"},
			Policy: passPolicy{},
		},
	)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.FinalText != "All set." {
		t.Fatalf("FinalText = %q, want %q", res.FinalText, "All set.")
	}
}

// TestOpenRouterProvider_ExtraContentSparseAndNegativeReasoningIndex verifies
// non-streaming Generate does not panic with slice bounds out of range when
// OpenRouter returns non-zero-based, sparse, or negative reasoning_details indices.
func TestOpenRouterProvider_ExtraContentSparseAndNegativeReasoningIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"id":      "chatcmpl-sparse",
			"object":  "chat.completion",
			"created": 1797354751,
			"model":   "x-ai/grok-4.7",
			"choices": []map[string]any{
				{
					"index":         0,
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "Non-streaming answer.",
						"reasoning_details": []map[string]any{
							{
								"type":    "reasoning.summary",
								"format":  "xai-responses-v1",
								"summary": "sparse index two",
								"index":   2,
							},
							{
								"type":   "reasoning.encrypted",
								"format": "xai-responses-v1",
								"data":   "enc_sparse",
								"id":     "rs_sparse",
								"index":  -1,
							},
							{
								"type":   "reasoning.text",
								"format": "google-gemini-v1",
								"text":   "google sparse three",
								"index":  3,
							},
						},
					},
				},
			},
			"usage": map[string]any{
				"prompt_tokens":     10,
				"completion_tokens": 5,
				"total_tokens":      15,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	t.Setenv(openRouterBaseURLOverrideEnv, srv.URL)

	provider, err := newOpenRouterProvider("test-openrouter-key")
	if err != nil {
		t.Fatalf("newOpenRouterProvider: %v", err)
	}
	model, err := provider.LanguageModel(context.Background(), "x-ai/grok-4.7")
	if err != nil {
		t.Fatalf("LanguageModel: %v", err)
	}

	resp, err := model.Generate(context.Background(), fantasy.Call{
		Prompt: fantasy.Prompt{
			fantasy.NewUserMessage("hello"),
		},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(resp.Content) < 2 {
		t.Fatalf("resp.Content = %+v, want text + reasoning parts", resp.Content)
	}
}

func mustOpenRouterChunk(t *testing.T, raw string) openaisdk.ChatCompletionChunk {
	t.Helper()
	var chunk openaisdk.ChatCompletionChunk
	if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
		t.Fatalf("unmarshal chunk: %v", err)
	}
	return chunk
}

func openReasoningTestCtx(format string) map[string]any {
	state := &openRouterReasoningState{format: format}
	if isResponsesReasoningFormat(format) {
		state.metadata = &openai.ResponsesReasoningMetadata{}
	}
	if strings.HasPrefix(format, "google-gemini") {
		state.googleMetadata = &google.ReasoningMetadata{}
	}
	return map[string]any{openRouterReasoningStartedKey: state}
}

// TestOpenRouterStreamExtra_ClosesReasoningOnFinish verifies that finish-chunk
// boundaries, content/tool boundaries, and multi-entry reasoning_details chunks
// close open reasoning blocks cleanly in strict Start/Delta -> End order.
func TestOpenRouterStreamExtra_ClosesReasoningOnFinish(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		format    string
		chunk     string
		wantEnd   bool
		wantDelta bool
	}{
		{
			name:    "finish chunk with empty delta closes an openai-responses block",
			format:  "openai-responses",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`,
			wantEnd: true,
		},
		{
			name:    "finish chunk with empty delta closes an xai-responses block",
			format:  "xai-responses-v1",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			wantEnd: true,
		},
		{
			name:    "finish chunk with empty delta closes an anthropic block missing its signature",
			format:  "anthropic-claude",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			wantEnd: true,
		},
		{
			name:    "finish chunk with empty delta closes a google block",
			format:  "google-gemini",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			wantEnd: true,
		},
		{
			name:    "finish chunk with empty delta closes any other format block",
			format:  "deepseek-chat",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`,
			wantEnd: true,
		},
		{
			name:   "empty non-finish chunk keeps an openai-responses block open",
			format: "openai-responses",
			chunk:  `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":null}]}`,
		},
		{
			name:   "empty non-finish chunk keeps an anthropic block open for its late signature",
			format: "anthropic-claude",
			chunk:  `{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":null}]}`,
		},
		{
			name:    "content boundary still closes the block",
			format:  "openai-responses",
			chunk:   `{"id":"x","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`,
			wantEnd: true,
		},
		{
			name:      "reasoning delta batched with finish reason closes after delta",
			format:    "deepseek-chat",
			chunk:     `{"id":"x","choices":[{"index":0,"delta":{"reasoning_details":[{"format":"deepseek-chat","text":"tail"}]},"finish_reason":"length"}]}`,
			wantEnd:   true,
			wantDelta: true,
		},
		{
			name:      "anthropic reasoning delta batched with finish reason closes after delta",
			format:    "anthropic-claude",
			chunk:     `{"id":"x","choices":[{"index":0,"delta":{"reasoning_details":[{"format":"anthropic-claude","text":"more"}]},"finish_reason":"stop"}]}`,
			wantEnd:   true,
			wantDelta: true,
		},
		{
			name:      "google reasoning delta batched with finish reason closes after delta",
			format:    "google-gemini",
			chunk:     `{"id":"x","choices":[{"index":0,"delta":{"reasoning_details":[{"format":"google-gemini","type":"reasoning.text","text":"tail"}]},"finish_reason":"stop"}]}`,
			wantEnd:   true,
			wantDelta: true,
		},
		{
			name:      "xai-responses summary + encrypted batched in one chunk emits delta then end",
			format:    "xai-responses-v1",
			chunk:     `{"id":"x","choices":[{"index":0,"delta":{"reasoning_details":[{"format":"xai-responses-v1","type":"reasoning.summary","summary":"tail","index":0},{"format":"xai-responses-v1","type":"reasoning.encrypted","data":"enc1","id":"rs_1","index":0}]},"finish_reason":null}]}`,
			wantEnd:   true,
			wantDelta: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := openReasoningTestCtx(tt.format)
			var parts []fantasy.StreamPart
			yield := func(part fantasy.StreamPart) bool {
				parts = append(parts, part)
				return true
			}

			updated, shouldContinue := openRouterStreamExtra(mustOpenRouterChunk(t, tt.chunk), yield, ctx)
			if !shouldContinue {
				t.Fatal("openRouterStreamExtra returned shouldContinue=false")
			}

			var ends, deltas int
			for _, part := range parts {
				switch part.Type {
				case fantasy.StreamPartTypeReasoningEnd:
					ends++
				case fantasy.StreamPartTypeReasoningDelta:
					deltas++
				default:
				}
			}

			if tt.wantEnd {
				if ends != 1 {
					t.Fatalf("ReasoningEnd count = %d, want 1 (parts=%+v)", ends, parts)
				}
				if extractOpenRouterReasoningState(updated) != nil {
					t.Fatal("reasoning state remained open after ReasoningEnd")
				}
			} else {
				if ends != 0 {
					t.Fatalf("ReasoningEnd count = %d, want 0 (parts=%+v)", ends, parts)
				}
				if extractOpenRouterReasoningState(updated) == nil {
					t.Fatal("reasoning state closed unexpectedly")
				}
			}
			if tt.wantDelta {
				if deltas != 1 {
					t.Fatalf("ReasoningDelta count = %d, want 1 (parts=%+v)", deltas, parts)
				}
				if parts[0].Type != fantasy.StreamPartTypeReasoningDelta || parts[1].Type != fantasy.StreamPartTypeReasoningEnd {
					t.Fatalf("part order = %+v, want ReasoningDelta before ReasoningEnd", parts)
				}
			}
		})
	}
}

func TestOpenRouterToPrompt_MultiBlockReasoningPreservesAllBlocks(t *testing.T) {
	t.Parallel()

	msg := fantasy.Message{
		Role: fantasy.MessageRoleAssistant,
		Content: []fantasy.MessagePart{
			fantasy.ReasoningPart{
				Text: "first thought",
				ProviderOptions: fantasy.ProviderOptions{
					anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: "sig_block_1"},
				},
			},
			fantasy.ReasoningPart{
				Text: "second thought",
				ProviderOptions: fantasy.ProviderOptions{
					anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: "sig_block_2"},
				},
			},
			fantasy.ToolCallPart{
				ToolCallID: "call_1",
				ToolName:   "lookup",
				Input:      `{"q":"test"}`,
			},
		},
	}

	params, warnings := openRouterToPrompt(fantasy.Prompt{msg}, "openrouter", "anthropic/claude-fable-5.2")
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}
	if len(params) != 1 {
		t.Fatalf("params len = %d, want 1", len(params))
	}
	raw, err := json.Marshal(params[0])
	if err != nil {
		t.Fatalf("marshal param: %v", err)
	}
	var decoded struct {
		Reasoning        string `json:"reasoning"`
		ReasoningDetails []struct {
			Text      string `json:"text"`
			Signature string `json:"signature"`
		} `json:"reasoning_details"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal param: %v", err)
	}
	if len(decoded.ReasoningDetails) != 2 {
		t.Fatalf("reasoning_details len = %d, want 2 (raw=%s)", len(decoded.ReasoningDetails), string(raw))
	}
	if decoded.ReasoningDetails[0].Signature != "sig_block_1" || decoded.ReasoningDetails[1].Signature != "sig_block_2" {
		t.Errorf("signatures = %+v, want sig_block_1 then sig_block_2", decoded.ReasoningDetails)
	}
	if decoded.Reasoning != "first thought\nsecond thought" {
		t.Errorf("reasoning = %q, want %q", decoded.Reasoning, "first thought\nsecond thought")
	}
}

func TestOpenRouterStreamExtra_ContinuationOmittingFormatInheritsStateFormat(t *testing.T) {
	t.Parallel()

	ctx := map[string]any{}
	var parts []fantasy.StreamPart
	yield := func(part fantasy.StreamPart) bool {
		parts = append(parts, part)
		return true
	}

	chunk1 := mustOpenRouterChunk(t, `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","reasoning_details":[{"type":"reasoning.text","format":"anthropic-claude-v1","text":"thinking","index":0}]},"finish_reason":null}]}`)
	var ok bool
	ctx, ok = openRouterStreamExtra(chunk1, yield, ctx)
	if !ok {
		t.Fatal("chunk1 returned false")
	}

	// Continuation chunk omits "format" while delivering the closing signature.
	chunk2 := mustOpenRouterChunk(t, `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","signature":"sig_inherited","index":0}]},"finish_reason":null}]}`)
	ctx, ok = openRouterStreamExtra(chunk2, yield, ctx)
	if !ok {
		t.Fatal("chunk2 returned false")
	}
	if extractOpenRouterReasoningState(ctx) != nil {
		t.Fatal("expected reasoning state to close on signature chunk omitting format")
	}
	last := parts[len(parts)-1]
	if last.Type != fantasy.StreamPartTypeReasoningEnd {
		t.Fatalf("last part = %+v, want ReasoningEnd", last)
	}
	meta := anthropic.GetReasoningMetadata(fantasy.ProviderOptions(last.ProviderMetadata))
	if meta == nil || meta.Signature != "sig_inherited" {
		t.Fatalf("signature metadata = %+v, want sig_inherited", meta)
	}
}
