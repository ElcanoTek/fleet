package agentcore

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
)

type changingFailureBroker struct{ calls int }

func (b *changingFailureBroker) CallMCP(_ context.Context, _, _ string, _ map[string]any) (string, bool, error) {
	b.calls++
	return fmt.Sprintf("bad file %d %q %08x-1111-2222-3333-444444444444 at 2026-01-02T03:04:%02dZ", b.calls, strings.Repeat("a", b.calls), b.calls, b.calls), true, nil
}

func TestBridgeFailureStreak(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "10")
	p := NewInteractivePolicy(0, 0, nil, nil)
	broker := &changingFailureBroker{}
	catalog := discMCPTools(20)
	catalog[0].Tool.Name = "download"
	registered, _, err := buildFantasyTools(t.Context(), discNative(1), catalog, broker, nil, p, nil, nil, toolBuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 8; i++ {
		if i == 8 {
			runRegisteredTool(t, registered, "native_0", `{"x":"ok"}`)
		}
		resp := runRegisteredTool(t, registered, "tool_call", fmt.Sprintf(`{"name":"mcp_srv_download","arguments":{"id":%d}}`, i))
		if !resp.IsError || strings.Contains(resp.Content, "change strategy") != (i == 3) || strings.Contains(resp.Content, "LOOP_GUARD") != (i == 6 || i == 7) {
			t.Fatalf("call %d: %+v", i, resp)
		}
	}
	if broker.calls != 7 {
		t.Fatalf("broker ran %d times", broker.calls)
	}
}

func TestFailureExemptionsAndSignature(t *testing.T) {
	o := newOrchStateForTest()
	for _, text := range []string{"PREVIEW_DISPLAYED: staged", "APPROVAL_REQUIRED: staged", "HTTP 429", "Retry-After: 2"} {
		for range 8 {
			if msg := o.failureGuidance("send", "{}", text, false); msg != "" {
				t.Fatal(msg)
			}
		}
	}
	for i := range 8 {
		o.failureGuidance("poll", "{}", `{"status":"working"}`, true)
		o.failureGuidance("tool_call", `{"name":"read"}`, []string{"bad path", "permission denied"}[i%2], false)
	}
	if len(o.failures) != 1 || o.failures["read"].count != 1 {
		t.Fatal(o.failures)
	}
}

func TestAlternatingCallsWindow(t *testing.T) {
	for _, tool := range []string{"read", "tool_call"} {
		o := newOrchStateForTest()
		for i := range 7 {
			if blocked, _ := o.checkRepeatedCall(tool, fmt.Sprintf(`{"name":"read","arguments":{"id":%d}}`, i%2)); blocked != (i == 6) {
				t.Fatalf("%s call %d blocked=%v", tool, i, blocked)
			}
		}
		for i := range 12 {
			o.checkRepeatedCall(tool, fmt.Sprint(i))
		}
		if blocked, _ := o.checkRepeatedCall(tool, `{"name":"read","arguments":{"id":0}}`); blocked {
			t.Fatal("window did not expire")
		}
	}
}

func TestParallelFailureGuard(t *testing.T) {
	o := newOrchStateForTest()
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			o.checkRepeatedCall("read", fmt.Sprint(i))
			o.failureGuidance("read", "{}", "bad input", false)
		})
	}
	wg.Wait()
	if blocked, _ := o.checkRepeatedCall("read", "new"); !blocked {
		t.Fatal("missing block")
	}
}

func TestBridgeNativeAndSuffix(t *testing.T) {
	t.Setenv("FLEET_TOOL_DISCLOSURE_THRESHOLD", "10")
	catalog := discMCPTools(20)
	for i, n := range []string{"find", "upload_file", "other_file", "erase"} {
		catalog[i].Tool.Name = n
	}
	catalog[3].Tool.Critical = true
	broker := &fakeBroker{}
	j := newRecordingJournal()
	registered, roster, err := buildFantasyTools(t.Context(), discNative(2), catalog, broker, nil, NewInteractivePolicy(0, 0, nil, nil), nil, nil, toolBuildConfig{journal: j, personaPolicy: &PersonaToolPermissions{Deny: []string{"native_1"}}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name, args string) fantasy.ToolResponse {
		return runRegisteredTool(t, registered, "tool_call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, args))
	}
	if r := call("native_0", `{"x":"test"}`); r.Content != "ok" || j.intents["call-tool_call"] != `{"x":"test"}` || j.outcomes["call-tool_call"] != "ok" {
		t.Fatal(r, j)
	}
	for _, name := range []string{"native_1", "tool_call", "file", "erase"} {
		if r := call(name, "{}"); !r.IsError || broker.lastTool != "" || name == "erase" && !strings.Contains(r.Content, "mcp_srv_erase") {
			t.Fatal(name, r)
		}
	}
	if r := call("tool_search", `{"query":"find"}`); r.IsError {
		t.Fatal(r)
	}
	if r := call("tool_describe", `{"name":"mcp_srv_find"}`); r.IsError {
		t.Fatal(r)
	}
	if r := call("find", "{}"); r.IsError || broker.lastTool != "find" || hasTool(registered, "mcp_srv_find") {
		t.Fatal(r)
	}
	o := &outOfRoster{roster: roster}
	got := o.classify(fantasy.ToolCallContent{ToolName: "upload_file", Input: "{}"}, registered, nil)
	if got.repaired == nil || !strings.Contains(got.repaired.Input, "mcp_srv_upload_file") {
		t.Fatal(got)
	}
}
