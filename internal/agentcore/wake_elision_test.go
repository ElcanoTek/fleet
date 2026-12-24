package agentcore

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"
)

func resultText(t *testing.T, messages []fantasy.Message, id string) string {
	t.Helper()
	for _, m := range messages {
		for _, part := range m.Content {
			if p, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok && p.ToolCallID == id {
				text, _ := toolResultOutputText(p.Output)
				return text
			}
		}
	}
	t.Fatalf("no result for %s", id)
	return ""
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestElideBeforeAnchor(t *testing.T) {
	table := denseTable(300)
	const previous = "[Scheduled patrol: Pacing (run #2)]\nCheck pacing."
	var history []fantasy.Message
	add := func(m ...fantasy.Message) { history = append(history, m...) }
	add(fantasy.NewUserMessage("Check pacing on deal 7."))
	add(toolRound("old", "mcp_dsp_report", `{"deal_id": "D7",  "days": 7}`, table)...)
	add(toolRound("bridge", toolNameToolCall, `{"name":"mcp_dsp_lines","arguments":{}}`, table)...)
	add(toolRound("small", "bash", `{"command":"date"}`, "Thu")...)
	add(toolRound("plan", "task_tracker", `{}`, table)...)
	add(toolRound("skill", "view_file", `{"path":"skills/pacing/SKILL.md"}`, table)...)
	add(toolRound("card", "mcp_dsp_update", `{}`, approvalOutcomePrefix+" approved]\n"+table)...)
	add(assistantText("Deal 7 is at 82%."))
	add(fantasy.NewUserMessage(previous + "\n\n<context>\nadded for one reader\n</context>"))
	add(toolRound("last", "mcp_dsp_report", `{"deal_id":"D7"}`, table)...)
	add(assistantText("Deal 7 is at 91%."))
	before := mustJSON(t, history)

	got := ElideBeforeAnchor(history, NewHistoryAnchor(previous+"\n"))
	if mustJSON(t, history) != before {
		t.Fatal("the input history was written to")
	}
	if len(got.Messages) != len(history) || got.SavedTokens <= 0 {
		t.Fatalf("messages %d stubs %d saved %d, want %d, 2 and some", len(got.Messages), got.Stubs, got.SavedTokens, len(history))
	}
	stub := resultText(t, got.Messages, "old")
	for _, want := range []string{wakeStubPrefix, "tool: mcp_dsp_report", `arguments: {"deal_id": "D7", "days": 7}`, "original_bytes: ", "do not repeat a call that changed something"} {
		if !strings.Contains(stub, want) {
			t.Errorf("stub lacks %q:\n%s", want, stub)
		}
	}
	if stub := resultText(t, got.Messages, "bridge"); !strings.Contains(stub, "tool: mcp_dsp_lines") {
		t.Errorf("stub of a bridged call does not name the tool it ran:\n%s", stub)
	}
	for _, kept := range []string{"small", "plan", "skill", "card", "last"} {
		if resultText(t, got.Messages, kept) != resultText(t, history, kept) {
			t.Errorf("result %q was shortened", kept)
		}
	}
	for i, m := range history {
		if m.Role != fantasy.MessageRoleTool && !reflect.DeepEqual(m, got.Messages[i]) {
			t.Errorf("message %d (%s) changed", i, m.Role)
		}
	}

	// Pure and stable: the same bytes every time, and nothing left to shorten.
	if again := ElideBeforeAnchor(history, NewHistoryAnchor(previous)); mustJSON(t, again.Messages) != mustJSON(t, got.Messages) {
		t.Error("a second replay produced other bytes")
	}
	if twice := ElideBeforeAnchor(got.Messages, NewHistoryAnchor(previous)); twice.Stubs != 0 {
		t.Errorf("an elided history was shortened again: %d stubs", twice.Stubs)
	}
	// An anchor that is gone, or empty, changes nothing.
	for _, anchor := range []HistoryAnchor{NewHistoryAnchor("not here"), {}} {
		if none := ElideBeforeAnchor(history, anchor); none.Stubs != 0 || mustJSON(t, none.Messages) != before {
			t.Errorf("anchor %+v changed the history", anchor)
		}
	}
}

// A stub names the saved artifact of a result that was itself an envelope.
func TestWakeStubNamesTheSavedArtifact(t *testing.T) {
	path := testArtifactPath(3)
	envelope := "[tool output truncated]\ntruncated: true\noriginal_bytes: 90000\nformat: text\n" +
		"artifact_path: " + path + "\nrecovery_action: Use view_file.\npreview:\n" + strings.Repeat("x", 8_000)
	stub, ok := wakeStub(fantasy.ToolCallPart{ToolName: "report", Input: "{}"}, fantasy.ToolResultOutputContentText{Text: envelope})
	if !ok || !strings.Contains(stub, "artifact_path: "+path) || !strings.Contains(stub, "original_bytes: 90000") {
		t.Fatalf("stub = %v\n%s", ok, stub)
	}
}

type countingTool struct{ runs *atomic.Int32 }

func (countingTool) Info() fantasy.ToolInfo {
	return fantasy.ToolInfo{Name: "act", Description: "acts", Parameters: map[string]any{"id": map[string]any{"type": "string"}}, Required: []string{"id"}}
}
func (c countingTool) Run(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	c.runs.Add(1)
	return fantasy.NewTextResponse("done"), nil
}
func (countingTool) ProviderOptions() fantasy.ProviderOptions   { return nil }
func (countingTool) SetProviderOptions(fantasy.ProviderOptions) {}

func TestDeclareOnlyToolsRefuseEveryCall(t *testing.T) {
	var runs atomic.Int32
	acting := countingTool{runs: &runs}
	declared := DeclareOnlyTools([]fantasy.AgentTool{acting})
	if len(declared) != 1 || !reflect.DeepEqual(declared[0].Info(), acting.Info()) {
		t.Fatalf("declaration changed: %+v", declared)
	}
	resp, err := declared[0].Run(context.Background(), fantasy.ToolCall{ID: "1", Name: "act", Input: `{"id":"1"}`})
	if err != nil || !resp.IsError || runs.Load() != 0 {
		t.Fatalf("resp %+v err %v runs %d, want a refusal and nothing run", resp, err, runs.Load())
	}
}

// Run asks for the sleep notes once, after the answer, with the prompt it was
// sending; a panic in the summarizer costs the notes and not the run.
func TestRunAsksForSleepNotesBehindItsOwnPrompt(t *testing.T) {
	for _, panics := range []bool{false, true} {
		var sent fantasy.Prompt
		model := &mockModel{streamFunc: func(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
			sent = call.Prompt
			return (&mockModel{}).Stream(context.Background(), call)
		}}
		var got []SleepSummarizeInput
		res, err := Run(context.Background(), ModeInteractive, RunConfig{
			MaxIterations: 2, TokenCalibration: &TokenCalibration{},
		}, Deps{
			Input: stubInput{system: "sys", user: "patrol", label: "sleep"}, Observer: &captureObserver{},
			Policy: NewInteractivePolicy(0, 0, nil, nil), Executor: &stubExecutor{}, Model: model,
			SleepSummarizer: func(_ context.Context, in SleepSummarizeInput) string {
				got = append(got, in)
				if panics {
					panic("boom")
				}
				return " notes \n"
			}})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if want := map[bool]string{false: "notes", true: ""}[panics]; res.SleepNotes != want {
			t.Errorf("panics=%v: SleepNotes = %q, want %q", panics, res.SleepNotes, want)
		}
		if len(got) != 1 {
			t.Fatalf("summarizer called %d times, want once", len(got))
		}
		in := got[0]
		if in.SystemPrompt != messageText(sent[0]) || len(in.Prefix) != len(sent) || in.HistoryTokens <= 0 {
			t.Errorf("system prompt %q, %d prefix messages, %d tokens; the run sent %d messages", in.SystemPrompt, len(in.Prefix), in.HistoryTokens, len(sent))
		}
		if last := in.Prefix[len(in.Prefix)-1]; last.Role != fantasy.MessageRoleAssistant || messageText(last) != "done" {
			t.Errorf("last prefix message = %+v, want the run's answer", last)
		}
	}
}
