// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package agentcore

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

// recordingStager implements both ApprovalStager and ActionRecorder.
type recordingStager struct {
	stageID   string
	recorded  []string
	undoHints []string
	recordErr error
	stages    int
}

func (s *recordingStager) Stage(_, _, _ string) (string, error) {
	s.stages++
	return s.stageID, nil
}
func (s *recordingStager) StageSuggestion(string) (string, string, error) { return "", "", nil }
func (s *recordingStager) RecordAction(toolName, _, _, undoHint string) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	s.recorded = append(s.recorded, toolName)
	s.undoHints = append(s.undoHints, undoHint)
	return nil
}

// The operator's case: a long analysis ends in a reversible page publish, and
// the 300-second card is raised at an unpredictable moment they are no longer
// watching. Under notify the write happens and the record lands (#1153).
func TestNotifyModeRunsAndRecords(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes:  []string{"deploy_page"},
		CriticalToolModes:     map[string]string{"deploy_page": ApprovalModeNotify},
		CriticalToolUndoHints: map[string]string{"deploy_page": "Undo with rollback_page."},
	})
	sink := &recordingStager{stageID: "appr-1"}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)

	blocked, _ := o.checkCriticalToolApproval("mcp_pages_deploy_page", "call-1", `{"slug":"x"}`, nil)
	if blocked {
		t.Fatal("a notify-mode tool must run instead of blocking on a card")
	}
	if len(sink.recorded) != 1 || sink.recorded[0] != "mcp_pages_deploy_page" {
		t.Fatalf("recorded = %v, want exactly the one call", sink.recorded)
	}
	if sink.undoHints[0] != "Undo with rollback_page." {
		t.Errorf("undo hint = %q, want the bundle's line", sink.undoHints[0])
	}
}

// The whole justification for running without asking is that the user still
// finds out and can undo it. A transport that cannot say so must not skip the
// question — so recording is load-bearing, not best-effort.
func TestNotifyFallsBackToBlockingWhenItCannotRecord(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes: []string{"deploy_page"},
		CriticalToolModes:    map[string]string{"deploy_page": ApprovalModeNotify},
	})

	// A sink that records but fails.
	failing := &recordingStager{stageID: "appr-2", recordErr: errors.New("db down")}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(failing)
	blocked, msg := o.checkCriticalToolApproval("mcp_pages_deploy_page", "call-1", `{"slug":"x"}`, nil)
	if !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
		t.Fatalf("record failure: blocked=%v msg=%q, want the blocking card", blocked, msg)
	}

	// A sink that cannot record at all (no ActionRecorder).
	plain := sentinelStager{ret: "appr-3"}
	o2 := newOrchestrationState(NewLogSession())
	o2.setApprovalSink(plain)
	blocked, msg = o2.checkCriticalToolApproval("mcp_pages_deploy_page", "call-1", `{"slug":"x"}`, nil)
	if !blocked || !strings.Contains(msg, "approval_id=appr-3") {
		t.Fatalf("no recorder: blocked=%v msg=%q, want the blocking card", blocked, msg)
	}
}

// Modes are opt-in per suffix: everything a bundle does not name keeps blocking,
// so this cannot quietly widen an existing deployment.
func TestUndeclaredCriticalToolStillBlocks(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes: []string{"deploy_page", "create_deal"},
		CriticalToolModes:    map[string]string{"deploy_page": ApprovalModeNotify},
	})
	sink := &recordingStager{stageID: "appr-4"}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)
	blocked, msg := o.checkCriticalToolApproval("mcp_ssp_create_deal", "call-1", `{}`, nil)
	if !blocked || !strings.Contains(msg, "APPROVAL_REQUIRED") {
		t.Fatalf("undeclared critical tool: blocked=%v msg=%q, want a blocking card", blocked, msg)
	}
	if len(sink.recorded) != 0 {
		t.Errorf("recorded %v, want nothing — an audit-gated write is not a notification", sink.recorded)
	}
}

// resultRecordingStager is a recordingStager that also takes the result of a
// recorded call (ActionResultRecorder) and its refusal (ActionRefusalRecorder).
type resultRecordingStager struct {
	recordingStager
	results  []string // "<tool> <call id> <input> <outcome> <text>"
	refusals []string // "<tool> <call id> <input> <refusal> <run-ended|refused>"
}

var outcomeNames = map[ActionOutcome]string{ActionSucceeded: "ok", ActionFailed: "failed", ActionOutcomeUnknown: "unknown"}

func (s *resultRecordingStager) RecordActionResult(toolName, toolCallID, rawInput, resultText string, outcome ActionOutcome) {
	s.results = append(s.results, strings.Join([]string{toolName, toolCallID, rawInput, outcomeNames[outcome], resultText}, " "))
}

func (s *resultRecordingStager) RecordActionRefused(toolName, toolCallID, rawInput, refusal string, runEnded bool) {
	s.refusals = append(s.refusals, strings.Join([]string{toolName, toolCallID, rawInput, refusal, map[bool]string{true: "run-ended", false: "refused"}[runEnded]}, " "))
}

// Once a recorded call returns, its record is handed the result once, by the
// call's id, tool and input: to settle a failure, and for a tool in
// critical_tool_result_cards to show the outcome card it carries. A result
// for another call, or a second result for the same call, is not handed over.
func TestNotifyRecordIsHandedItsCallsResult(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes:    []string{"next_campaign_id", "deploy_page"},
		CriticalToolModes:       map[string]string{"next_campaign_id": ApprovalModeNotify, "deploy_page": ApprovalModeNotify},
		CriticalToolResultCards: []string{"next_campaign_id"},
	})
	sink := &resultRecordingStager{}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)

	for _, call := range [][2]string{{"mcp_deal_sheet_next_campaign_id", "call-1"}, {"mcp_pages_deploy_page", "call-2"}} {
		if blocked, msg := o.checkCriticalToolApproval(call[0], call[1], `{"k":"v"}`, nil); blocked {
			t.Fatalf("%s blocked: %s", call[0], msg)
		}
	}
	o.handOverRecordResult("mcp_pages_deploy_page", "call-2", `{"k":"v"}`, `{"version":2}`, false)
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-1", `{"k":"other"}`, `{"campaign_id":"X"}`, true)
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-9", `{"k":"v"}`, `{"campaign_id":"X"}`, true)
	if len(sink.results) != 1 || sink.results[0] != `mcp_pages_deploy_page call-2 {"k":"v"} failed {"version":2}` {
		t.Fatalf("handed over %v, want the failed call's result and nothing for another call", sink.results)
	}
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-1", `{"k":"v"}`, `{"campaign_id":"ELC1"}`, true)
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-1", `{"k":"v"}`, `{"campaign_id":"ELC2"}`, true)
	if len(sink.results) != 2 || sink.results[1] != `mcp_deal_sheet_next_campaign_id call-1 {"k":"v"} ok {"campaign_id":"ELC1"}` {
		t.Fatalf("handed over %v, want each recorded call's result, once", sink.results)
	}
}

// Without critical_tool_result_cards a notify record is handed its call's
// result all the same: a failure settles it as failed (the stager stores no
// card for a tool that did not opt in to result cards).
func TestNotifyRecordWithoutResultCardsIsHandedItsResult(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes: []string{"next_campaign_id"},
		CriticalToolModes:    map[string]string{"next_campaign_id": ApprovalModeNotify},
	})
	sink := &resultRecordingStager{}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)
	if blocked, _ := o.checkCriticalToolApproval("mcp_deal_sheet_next_campaign_id", "call-1", `{}`, nil); blocked {
		t.Fatal("notify must not block")
	}
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-1", `{}`, `{"error":"quota"}`, false)
	if len(sink.results) != 1 || sink.results[0] != `mcp_deal_sheet_next_campaign_id call-1 {} failed {"error":"quota"}` || len(o.notifyRecordedCalls) != 0 {
		t.Fatalf("results = %v, pending = %v; want the failure handed over once", sink.results, o.notifyRecordedCalls)
	}
}

// Two recorded calls with the same tool and input are told apart by their
// call ids, so each record is handed its own call's result, in whichever
// order the calls return. Before, the result hook matched by tool and input
// alone, handed neither a result, and left both saying the action ran.
func TestRecordedCallsWithOneInputAreEachHandedTheirOwnResult(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes:    []string{"next_campaign_id"},
		CriticalToolModes:       map[string]string{"next_campaign_id": ApprovalModeNotify},
		CriticalToolResultCards: []string{"next_campaign_id"},
	})
	sink := &resultRecordingStager{}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)
	for _, id := range []string{"call-1", "call-2"} {
		if blocked, _ := o.checkCriticalToolApproval("mcp_deal_sheet_next_campaign_id", id, `{"k":"v"}`, nil); blocked {
			t.Fatal("notify must not block")
		}
	}
	// A call with the same tool and input that wrote no record (call-3) is
	// handed nothing and takes no one's record.
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-3", `{"k":"v"}`, `{"campaign_id":"ELC3"}`, true)
	if len(sink.results) != 0 || len(o.notifyRecordedCalls) != 2 {
		t.Fatalf("a call with no record: results = %q, pending = %v; want nothing handed over", sink.results, o.notifyRecordedCalls)
	}
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-2", `{"k":"v"}`, `{"error":"quota"}`, false)
	o.handOverRecordResult("mcp_deal_sheet_next_campaign_id", "call-1", `{"k":"v"}`, `{"campaign_id":"ELC1"}`, true)
	want := []string{
		`mcp_deal_sheet_next_campaign_id call-2 {"k":"v"} failed {"error":"quota"}`,
		`mcp_deal_sheet_next_campaign_id call-1 {"k":"v"} ok {"campaign_id":"ELC1"}`,
	}
	if !slices.Equal(sink.results, want) || len(o.notifyRecordedCalls) != 0 {
		t.Fatalf("results = %q, pending = %v; want each call's own result", sink.results, o.notifyRecordedCalls)
	}
}

// A record is told the policy's own reading of its call's result
// (classifyActionResult), not the transport's: a clean answer whose payload
// reports a failure failed, and an answer that leaves open whether the call
// took effect is an unknown outcome, never a failure that invites a retry.
func TestARecordIsToldThePolicysReadingOfItsResult(t *testing.T) {
	const tool = "mcp_sendgrid_send_email"
	panicked := containedToolPanicText("inc-1")
	for _, tc := range []struct {
		name, result string
		succeeded    bool
		want         ActionOutcome
	}{
		{"a clean success", `{"status_code":202}`, true, ActionSucceeded},
		{"a success:false payload (#716)", `{"success":false,"error":"HTTP 400"}`, true, ActionFailed},
		{"a provider's 4xx (#1714)", `{"status_code":400}`, true, ActionFailed},
		{"a provider's 5xx", `{"status_code":503}`, true, ActionOutcomeUnknown},
		{"a request never sent", "Error calling " + tool + " (not sent): dial tcp: refused", false, ActionFailed},
		{"a request the server refused", "Error calling " + tool + " (refused by the server): 400", false, ActionFailed},
		{"a request that may have been sent", "Error calling " + tool + ": connection reset by peer", false, ActionOutcomeUnknown},
		{"a contained panic", panicked, false, ActionOutcomeUnknown},
		{"a plain failure", "exit status 1", false, ActionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyActionResult(tool, tc.result, tc.succeeded); got != tc.want {
				t.Fatalf("classifyActionResult = %s, want %s", outcomeNames[got], outcomeNames[tc.want])
			}
			sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
			o := newOrchestrationState(NewLogSession())
			o.setApprovalSink(sink)
			o.mu.Lock()
			o.noteAdmissionRecord(nil, RecordedSentinel, tool, "call-1", `{"to":"me@example.com"}`)
			o.mu.Unlock()
			o.handOverRecordResult(tool, "call-1", `{"to":"me@example.com"}`, tc.result, tc.succeeded)
			if want := tool + ` call-1 {"to":"me@example.com"} ` + outcomeNames[tc.want] + " " + tc.result; len(sink.results) != 1 || sink.results[0] != want {
				t.Fatalf("handed over %q, want [%s]", sink.results, want)
			}
		})
	}
}

// For a tool that is not an email tool, the unknown-outcome codes a bundle
// server spells (`<prefix>_outcome_unknown`, `<prefix>_ambiguous_transport`)
// are read anywhere in the result, whichever field carries them, and so is
// what a create's result says when the record may exist. The timeout and
// dropped-connection words are read as words that end there: a code ending
// with one (upstream_timeout) or a message saying one is unknown, while a
// field name that starts with one (timeout_seconds in an argument error) is a
// plain failure. Reading an open outcome as "failed" would invite a re-run
// that creates a duplicate. An email tool keeps the send guard's reading,
// anywhere in the result, so its accounting (may have been sent) is
// unchanged.
func TestARecordOfAnotherToolReadsUnknownOutcomeMarkers(t *testing.T) {
	const tool = "mcp_ttd_create_deal"
	for _, tc := range []struct {
		name, tool, result string
		succeeded          bool
		want               ActionOutcome
	}{
		{"an argument error naming a timeout field", tool, `{"success":false,"error":"timeout_seconds must be positive"}`, true, ActionFailed},
		{"a plain-text argument error naming a timeout field", tool, "invalid timeout_seconds: -1", false, ActionFailed},
		{"a plain rejection", tool, `{"success":false,"error":"deal name already taken"}`, true, ActionFailed},
		{"an error field that timed out", tool, `{"success":false,"error":"upstream request timed out"}`, true, ActionOutcomeUnknown},
		{"a namespaced outcome_unknown code in error", tool, `{"success":false,"error":"ttd_outcome_unknown"}`, true, ActionOutcomeUnknown},
		{"a namespaced ambiguous_transport code in error", tool, `{"success":false,"error":"dv360_ambiguous_transport: socket died after send"}`, true, ActionOutcomeUnknown},
		{"an ambiguous_transport code in error_code", tool, `{"success":false,"error_code":"xandr_create_ambiguous_transport"}`, true, ActionOutcomeUnknown},
		{"an outcome_unknown code in blockers", tool, `{"success":false,"blockers":["pm_create_outcome_unknown"]}`, true, ActionOutcomeUnknown},
		{"an error object with a code ending in timeout", tool, `{"success":false,"error":{"code":"upstream_timeout"}}`, true, ActionOutcomeUnknown},
		{"an outcome_unknown code in an error object", tool, `{"error":{"code":"outcome_unknown","message":"retry later"}}`, true, ActionOutcomeUnknown},
		{"a timeout in message, with no error field", tool, `{"success":false,"message":"upstream request timed out after 30s"}`, true, ActionOutcomeUnknown},
		{"error true and a Gateway Timeout message", tool, `{"error":true,"message":"Gateway Timeout"}`, true, ActionOutcomeUnknown},
		{"a plain-text outcome_unknown code", tool, "ttd_outcome_unknown: transport died after send", false, ActionOutcomeUnknown},
		{"a plain-text error that timed out", tool, "request timed out after 30s", false, ActionOutcomeUnknown},
		{"a create whose record may exist", tool, `{"success":false,"error":"ttd_create_call_failed","write_state":"unknown"}`, true, ActionOutcomeUnknown},
		{"a failure with a 5xx", tool, `{"success":false,"status_code":503}`, true, ActionOutcomeUnknown},
		{"an email's argument error, as the send guard reads it", "mcp_sendgrid_send_email", `{"success":false,"error":"timeout_seconds must be positive"}`, true, ActionOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyActionResult(tc.tool, tc.result, tc.succeeded); got != tc.want {
				t.Fatalf("classifyActionResult(%s, %s) = %s, want %s", tc.tool, tc.result, outcomeNames[got], outcomeNames[tc.want])
			}
		})
	}
}

// A notify-mode call whose arguments the recorder refused (an `action` the MCP
// tool's schema does not list) is not recorded, does not run, and does not
// fall back to a card for a call that cannot succeed: the model is told what
// is wrong.
func TestNotifyModeReportsARefusedCallInsteadOfRunningOrStagingIt(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes: []string{"deploy_page"},
		CriticalToolModes:    map[string]string{"deploy_page": ApprovalModeNotify},
	})
	sink := &recordingStager{stageID: "appr-1", recordErr: &StageRefusedError{Reason: `"nope" is not a valid action. Nothing was staged for approval and nothing ran`}}
	o := newOrchestrationState(NewLogSession())
	o.setApprovalSink(sink)

	blocked, msg := o.checkCriticalToolApproval("mcp_pages_deploy_page", "call-1", `{"action":"nope"}`, nil)
	if !blocked || !strings.HasPrefix(msg, "ARGUMENTS_REFUSED: ") {
		t.Fatalf("blocked=%v msg=%q, want an ARGUMENTS_REFUSED refusal", blocked, msg)
	}
	if strings.Contains(msg, "APPROVAL_REQUIRED") || len(sink.recorded) != 0 {
		t.Fatalf("a refused notify-mode call was staged or recorded: msg=%q recorded=%v", msg, sink.recorded)
	}
}

// A notify-mode call the recorder declines (ErrRecordDeclined: an
// administrator's message, a user-connected server, a session deny) does not
// run: it is staged like any other critical call, and whatever staging decides
// is what the model is told. A decline is a decision, not a record failure, so
// it is not logged as one.
func TestNotifyModeDeclinedRecordIsStaged(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{
		CriticalToolSuffixes: []string{"deploy_page"},
		CriticalToolModes:    map[string]string{"deploy_page": ApprovalModeNotify},
	})
	declined := fmt.Errorf("%w: an administrator's message", ErrRecordDeclined)
	for _, tc := range []struct {
		name, stageID, want string
	}{
		{"staged as a card", "appr-1", "APPROVAL_REQUIRED: mcp_pages_deploy_page is a critical action and has been staged for explicit user approval (approval_id=appr-1)"},
		{"pre-denied by the session", PreDeniedSentinel, "APPROVAL_DENIED: the user pre-denied mcp_pages_deploy_page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			sink := &recordingStager{stageID: tc.stageID, recordErr: declined}
			o := newOrchestrationState(NewLogSession())
			o.logger.Store(slog.New(slog.NewTextHandler(&logs, nil)))
			o.setApprovalSink(sink)

			blocked, msg := o.checkCriticalToolApproval("mcp_pages_deploy_page", "call-1", `{"slug":"home"}`, nil)
			if !blocked || !strings.HasPrefix(msg, tc.want) {
				t.Fatalf("blocked=%v msg=%q, want it blocked with %q", blocked, msg, tc.want)
			}
			if len(sink.recorded) != 0 {
				t.Fatalf("recorded %v, want nothing for a declined call", sink.recorded)
			}
			if strings.Contains(logs.String(), "record failed") {
				t.Fatalf("a decline was logged as a record failure:\n%s", logs.String())
			}
		})
	}
}

// Every gate that admits a call by writing an Autonomous receipt hands the
// receipt its call's result, so a call that ran and failed says so: the
// bash, browser, connector_studio and chat_patrol gates as much as the
// critical-tool and send gates.
func TestEveryAutonomousReceiptIsHandedItsCallsResult(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		gate        func(o *orchestrationState) func(string, string, string, *bool) (bool, string)
	}{
		{"bash", `{"command":"apt-get install -y jq"}`, func(o *orchestrationState) func(string, string, string, *bool) (bool, string) {
			return o.checkBashSafety
		}},
		{"playwright_browser", `{"action":"steps","steps":[{"action":"click","selector":"#submit"}]}`, func(o *orchestrationState) func(string, string, string, *bool) (bool, string) {
			return o.checkBrowserSafety
		}},
		{"connector_studio", `{"action":"connect_mcp","url":"https://mcp.example.com"}`, func(o *orchestrationState) func(string, string, string, *bool) (bool, string) {
			return o.checkConnectorStudioSafety
		}},
		{"chat_patrol", `{"action":"create","prompt":"check","cron":"0 * * * *"}`, func(o *orchestrationState) func(string, string, string, *bool) (bool, string) {
			return o.checkChatPatrolSafety
		}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
			o := newOrchestrationState(NewLogSession())
			o.setApprovalSink(sink)
			if blocked, msg := tc.gate(o)(tc.tool, "call-1", tc.input, nil); blocked {
				t.Fatalf("a receipt blocked the call: %s", msg)
			}
			o.handOverRecordResult(tc.tool, "call-1", tc.input, "exit status 1", false)
			if want := tc.tool + " call-1 " + tc.input + " failed exit status 1"; len(sink.results) != 1 || sink.results[0] != want {
				t.Fatalf("handed over %v, want [%s]", sink.results, want)
			}
		})
	}
}
