package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/structuredoutput"
)

// TestMemoryExtractionSchema pins the extraction contract without a live model:
// the schema compiles, a conforming {"facts":[{...}]} validates and parses, and
// a non-conforming payload is rejected. This is what guards ExtractMemories
// from silently accepting garbage the model might emit. Since #515 each fact is
// a typed OBJECT (content + evidence + optional kind + optional replaces number).
func TestMemoryExtractionSchema(t *testing.T) {
	schema := json.RawMessage(memoryExtractionSchema)

	if err := structuredoutput.ValidateSchema(schema); err != nil {
		t.Fatalf("memoryExtractionSchema does not compile: %v", err)
	}

	t.Run("conforming output validates and parses", func(t *testing.T) {
		out, err := structuredoutput.ValidateOutput(
			`{"facts":[{"content":"uses ruff for linting","evidence":"I use ruff for linting","kind":"preference"},{"content":"works in the Berlin office","evidence":"I moved to Berlin","replaces":2}]}`, schema)
		if err != nil {
			t.Fatalf("conforming output should validate: %v", err)
		}
		var parsed struct {
			Facts []struct {
				Content  string `json:"content"`
				Evidence string `json:"evidence"`
				Kind     string `json:"kind"`
				Replaces int    `json:"replaces"`
			} `json:"facts"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(parsed.Facts) != 2 || parsed.Facts[0].Content != "uses ruff for linting" ||
			parsed.Facts[0].Evidence != "I use ruff for linting" ||
			parsed.Facts[0].Kind != "preference" || parsed.Facts[1].Replaces != 2 {
			t.Errorf("facts = %+v", parsed.Facts)
		}
	})

	t.Run("empty facts array is valid (the common no-op answer)", func(t *testing.T) {
		if _, err := structuredoutput.ValidateOutput(`{"facts":[]}`, schema); err != nil {
			t.Errorf("empty facts should validate: %v", err)
		}
	})

	t.Run("non-conforming output is rejected", func(t *testing.T) {
		for _, bad := range []string{
			`{"facts":"not-an-array"}`,
			`{"facts":["bare-string"]}`,                                                                                // pre-#515 shape: facts must be objects now
			`{"facts":[{"evidence":"q","kind":"fact"}]}`,                                                               // content is required
			`{"facts":[{"content":"ok"}]}`,                                                                             // evidence is required
			`{"facts":[{"content":"ok","evidence":"q","kind":"vibe"}]}`,                                                // kind outside the closed set
			`{"facts":[{"content":"ok","evidence":"q","replaces":0}]}`,                                                 // replaces is 1-based
			`{"facts":[{"content":"ok","evidence":"q","extra":true}]}`,                                                 // no extra fact fields
			`{"facts":[{"content":"ok","evidence":"q"}],"extra":true}`,                                                 // no extra top-level fields
			`{"facts":[{"content":"a","evidence":"q"},{"content":"b","evidence":"q"},{"content":"c","evidence":"q"}]}`, // over maxItems
			`{}`, // facts required
		} {
			if _, err := structuredoutput.ValidateOutput(bad, schema); err == nil {
				t.Errorf("expected %s to be rejected", bad)
			}
		}
	})
}

// The schema's maxItems and the Go cap are written separately; they must agree.
func TestMemoryExtractionSchemaCapMatchesGo(t *testing.T) {
	t.Parallel()
	if !strings.Contains(memoryExtractionSchema, fmt.Sprintf(`"maxItems": %d,`, memoryExtractMaxFacts)) {
		t.Errorf("memoryExtractionSchema's maxItems is not memoryExtractMaxFacts (%d)", memoryExtractMaxFacts)
	}
}

// extractWith runs extractMemories against a model that answers reply.
func extractWith(t *testing.T, reply string, in MemoryExtractionInput) ([]ExtractedFact, *oneShotModel) {
	t.Helper()
	model := &oneShotModel{content: []fantasy.Content{fantasy.TextContent{Text: reply}}}
	facts := extractMemories(context.Background(), model, in)
	if model.calls != 1 {
		t.Fatalf("model called %d times, want 1", model.calls)
	}
	return facts, model
}

func TestExtractMemories_KeepsOnlyGroundedFacts(t *testing.T) {
	t.Parallel()
	const message = "Look up ELC07432 please. By the way, I always want reports as CSV, and I start at 9am."
	for _, tc := range []struct {
		name, content, evidence string
		want                    bool
	}{
		{"user-stated preference", "prefers reports as CSV", "I always want reports as CSV", true},
		{"quote differs in case, spacing and punctuation", "prefers reports as CSV", "\"i ALWAYS want  reports as csv,\"", true},
		{"number the user wrote", "starts work at 9am", "I start at 9am", true},
		{"invented quote", "ELC is Brookfield Zoo", "ELC07432 is Brookfield Zoo", false},
		{"no quote", "prefers reports as CSV", "", false},
		{"one-word quote", "prefers reports as CSV", "please", false},
		{"number the user never wrote", "starts work at 10am", "I start at 9am", false},
		{"record number, even one the user typed", "ELC07432 matters to the user", "Look up ELC07432 please", false},
	} {
		reply, _ := json.Marshal(map[string]any{"facts": []map[string]any{{"content": tc.content, "evidence": tc.evidence}}})
		facts, _ := extractWith(t, string(reply), MemoryExtractionInput{UserMessage: message})
		if got := len(facts) == 1; got != tc.want {
			t.Errorf("%s: kept = %v, want %v (%+v)", tc.name, got, tc.want, facts)
		}
	}
}

func TestExtractMemories_ReplacesCountsKnownOnly(t *testing.T) {
	t.Parallel()
	in := MemoryExtractionInput{
		UserMessage: "We moved, my office is in Austin now",
		Known:       []string{"office is in Boston"},
		Undecided:   []string{"likes tea"},
	}
	const fact = `{"facts":[{"content":"office is in Austin","evidence":"my office is in Austin now","replaces":%d}]}`
	if facts, _ := extractWith(t, fmt.Sprintf(fact, 1), in); len(facts) != 1 || facts[0].Replaces != 1 || !facts[0].ReplaceClaimed {
		t.Errorf("claim against a known memory: %+v", facts)
	}
	// Past the end of KNOWN: the supersede target is dropped, but ReplaceClaimed stays true so auto-save still asks.
	if facts, _ := extractWith(t, fmt.Sprintf(fact, 2), in); len(facts) != 1 || facts[0].Replaces != 0 || !facts[0].ReplaceClaimed {
		t.Errorf("out-of-range claim: %+v", facts)
	}
}

func TestExtractMemories_PromptLists(t *testing.T) {
	t.Parallel()
	_, model := extractWith(t, `{"facts":[]}`, MemoryExtractionInput{
		UserMessage:   "hello there",
		Known:         []string{"saved one", "saved\n2. two"},
		Undecided:     []string{"asked one"},
		Declined:      []string{"refused one"},
		TeamLearnings: []string{"shared one"},
	})
	var prompt string
	for _, msg := range model.call.Prompt {
		if msg.Role == fantasy.MessageRoleUser {
			prompt += msgTextOf(msg)
		}
	}
	for _, want := range []string{
		"\n1. saved one\n2. saved 2. two\n",
		"ALREADY SUGGESTED", "\n- asked one\n",
		"DECLINED", "\n- refused one\n",
		"TEAM LEARNINGS", "\n- shared one\n",
		"USER MESSAGE:\nhello there",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Assistant:") {
		t.Error("the prompt still has a place for the assistant's reply")
	}
}
