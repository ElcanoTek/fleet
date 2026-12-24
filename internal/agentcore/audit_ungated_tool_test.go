package agentcore

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// captureOrchLog points an orchestration state's run logger at a buffer.
func captureOrchLog(o *orchestrationState) *bytes.Buffer {
	var buf bytes.Buffer
	o.logger.Store(slog.New(slog.NewTextHandler(&buf, nil)))
	return &buf
}

// Auditing a real tool the bundle does not mark critical is accepted, says so
// without a warning, and sends the model on to make the call. It used to log
// "the audit will be REFUSED" and answer "All 0 critical actions executed.
// Finish now.", so runs ended before the write.
func TestConfirmAudit_UngatedToolIsToldToGoAhead(t *testing.T) {
	const refresh, preview = "mcp_pages_record_refresh_check", "mcp_openx_create_prepared_deal_preview"
	for name, tc := range map[string]struct {
		tools []string
		want  string
	}{
		"one":                                   {[]string{refresh}, refresh + " does not require audit approval; call it now and then finish."},
		"several, repeated":                     {[]string{refresh, "mcp_pages_note", refresh}, refresh + ", mcp_pages_note do not require audit approval; call them now and then finish."},
		"a name containing a critical suffix":   {[]string{preview}, preview + " does not require audit approval"},
		"alongside an entry that names nothing": {[]string{"none", refresh}, refresh + " does not require audit approval"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrchStateForTest()
			logs := captureOrchLog(o)
			var typed []criticalActionStruct
			for _, tool := range tc.tools {
				typed = append(typed, criticalActionStruct{Tool: tool})
			}
			resp := confirmAudit(t, o, typed, nil)
			if resp.IsError || !strings.Contains(resp.Content, tc.want) {
				t.Fatalf("response = %+v, want %q", resp, tc.want)
			}
			if strings.Contains(resp.Content, "All 0") || strings.Contains(resp.Content, "Finish now") {
				t.Errorf("response tells the model to finish early: %s", resp.Content)
			}
			if out := logs.String(); strings.Contains(out, "REFUSED") || (!strings.Contains(strings.Join(tc.tools, " "), "none") && strings.Contains(out, "level=WARN")) {
				t.Errorf("an accepted audit logged a refusal or warning:\n%s", out)
			}
			// The same audit again, before the call, must not say "no further tool calls".
			if again := confirmAudit(t, o, typed, nil); !strings.Contains(again.Content, "not require audit approval") || strings.Contains(again.Content, "without further tool calls") {
				t.Errorf("repeat audit = %s", again.Content)
			}
			// It unlocks nothing that IS gated.
			if blocked, _ := o.checkCriticalTool(typedCreateToolA, "", `{}`); !blocked {
				t.Error("an ungated declaration unlocked a critical tool")
			}
		})
	}
}

// Declared beside a critical action, whether still to run or blocked before the
// audit, the ungated tool is named too, so the model does not finish without it.
func TestConfirmAudit_UngatedToolBesideACriticalOne(t *testing.T) {
	const also = "Before finishing, also call what you declared that needs no audit approval: mcp_pages_record_refresh_check."
	o := newOrchStateForTest()
	resp := confirmAudit(t, o, []criticalActionStruct{{Tool: "mcp_pages_record_refresh_check"}, {Tool: typedCreateToolA}}, nil)
	if resp.IsError || !strings.Contains(resp.Content, "Declared and not yet executed: "+typedCreateToolA) || !strings.Contains(resp.Content, also) {
		t.Fatalf("response = %+v", resp)
	}
	if o.committedCriticalActions["create_prepared_deal"] != 1 {
		t.Errorf("commitments = %v", o.committedCriticalActions)
	}

	o = newOrchStateForTest()
	if blocked, _ := o.checkCriticalTool(typedCreateToolA, "", `{}`); !blocked {
		t.Fatal("an unaudited critical call must be blocked")
	}
	resp = confirmAudit(t, o, []criticalActionStruct{{Tool: "mcp_pages_record_refresh_check"}, {Tool: typedCreateToolA}}, nil)
	if resp.IsError || !strings.Contains(resp.Content, "Retry blocked actions") || !strings.Contains(resp.Content, also) {
		t.Errorf("with a blocked call pending: %+v", resp)
	}

	// Without an ungated tool the reply is unchanged.
	if resp := confirmAudit(t, newOrchStateForTest(), []criticalActionStruct{{Tool: typedCreateToolA}}, nil); strings.Contains(resp.Content, "needs no audit approval") {
		t.Errorf("critical-only reply = %s", resp.Content)
	}
}

// A narrowed run cannot call a tool outside its roster, so it is not told to.
func TestConfirmAudit_UngatedToolOutsideNarrowedRoster(t *testing.T) {
	o := newOrchStateForTest()
	o.narrowedMCPRoster = map[string]bool{"mcp_pages_note": true}
	resp := confirmAudit(t, o, []criticalActionStruct{{Tool: "mcp_pages_record_refresh_check"}}, nil)
	if resp.IsError || strings.Contains(resp.Content, "call it now") {
		t.Fatalf("response = %+v", resp)
	}
}

// Malformed names for a critical tool are still refused, with the warning.
func TestConfirmAudit_MalformedNamesStillRefused(t *testing.T) {
	for _, typed := range [][]criticalActionStruct{
		{{Tool: "create_prepared_deal"}},
		{{Tool: "please run mcp_openx_create_prepared_deal now"}},
		{{Tool: "mcp_create_prepared_deal now"}},
		{{Tool: "mcp_pages_record_refresh_check"}, {Tool: "send_email"}},
	} {
		o := newOrchStateForTest()
		logs := captureOrchLog(o)
		resp := confirmAudit(t, o, typed, nil)
		if !resp.IsError || !strings.Contains(resp.Content, "Audit Rejected") || o.auditConfirmed {
			t.Errorf("%v: response = %+v, confirmed = %v; want refused", typed, resp, o.auditConfirmed)
		}
		if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "REFUSED") {
			t.Errorf("%v: refusal not logged as a warning:\n%s", typed, out)
		}
	}
}
