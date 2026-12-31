// Command fake-llm runs the wire-compatible fake OpenRouter server used by the
// live E2E suite. Fleet is pointed at it with OPENROUTER_BASE_URL=<addr>.
//
// It pre-registers the scenarios the live Playwright specs drive via the
// "[[scenario:NAME]]" prompt marker (see web/e2e/live/). Run standalone:
//
//	fake-llm -addr 127.0.0.1:18090
//
// Then export OPENROUTER_BASE_URL=http://127.0.0.1:18090 before booting fleet.
// The boot script (scripts/e2e-boot-server.sh) does this for you.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/fakellm"
	"github.com/ElcanoTek/fleet/internal/logging"
)

func main() {
	addr := flag.String("addr", envOr("FAKE_LLM_ADDR", "127.0.0.1:18090"), "listen address host:port")
	flag.Parse()

	srv := fakellm.New()
	registerLiveScenarios(srv)

	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp", *addr)
	if err != nil {
		logging.Fatal("fake-llm: listen failed", "addr", *addr, "err", err)
	}
	slog.Info("fake-llm: listening (chat-completions + models)", "addr", ln.Addr())

	httpSrv := &http.Server{Handler: withProviderSwitch(srv), ReadHeaderTimeout: 30 * time.Second}
	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		logging.Fatal("fake-llm: serve failed", "err", err)
	}
}

// providerSwitch is a scenario whose provider refuses every request (like
// provider-error) until PUT /_fake/provider-switch?up=true, and again after
// up=false. A marker stays in a chat's history, so this is how a spec has the
// same chat fail first and then work.
const providerSwitch = "provider-switch"

func setProviderSwitch(s *fakellm.Server, up bool) {
	step := fakellm.TextStep("FAKELLM_PROVIDER_BACK: the check went well.")
	if !up {
		step = fakellm.Step{Kind: fakellm.StepStatus, Status: http.StatusBadRequest,
			StatusBody: `{"error":{"code":400,"message":"FAKELLM_PROVIDER_REJECTED: scripted bad request"}}`}
	}
	s.Scenario(providerSwitch, fakellm.Scenario{Steps: []fakellm.Step{step}})
}

func withProviderSwitch(s *fakellm.Server) http.Handler {
	setProviderSwitch(s, false)
	mux := http.NewServeMux()
	mux.Handle("/", s.Handler())
	mux.HandleFunc("PUT /_fake/"+providerSwitch, func(w http.ResponseWriter, r *http.Request) {
		setProviderSwitch(s, r.URL.Query().Get("up") == "true")
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// workbookCommand saves deals.xlsx in the chat's workspace.
const workbookCommand = `python3 - <<'PY'
import datetime, openpyxl
book = openpyxl.Workbook()
deals = book.active
deals.title = "Deals"
deals.append(["Deal", "Start", "Spend"])
deals.append(["Display", datetime.date(2026, 12, 31), 1234.5])
deals.append(["Total", None, "=SUM(C2:C2)"])
deals["B2"].number_format = "MMM dd, yyyy"
deals["C2"].number_format = "$#,##0.00"
book.create_sheet("By day").append(["Monday", 7])
book.create_sheet("Notes").sheet_state = "hidden"
book.save("deals.xlsx")
PY`

// registerLiveScenarios wires the scenarios the live specs select by marker.
func registerLiveScenarios(s *fakellm.Server) {
	// tool-loop: a real multi-step tool loop exercised against the Podman
	// sandbox. turn 0 → bash, turn 1 → run_python, turn 2 → final text that
	// echoes the marker the python step printed so the UI assertion is exact.
	// approval-card: a risky bash call (a git push, which chat always stages
	// for approval) so the live specs and `make verify-live` can answer a real
	// approval card. turn 0 → the staged bash call, turn 1 → final text while
	// the card waits. The push has no remote to go to (a fresh repo in a
	// new workspace directory), so approving it runs bash in the sandbox and reaches
	// nothing; the trailing echo is the marker the approved result shows.
	s.Scenario("approval-card", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("call_approval_bash", approvalCardCommand),
		fakellm.TextStep("FAKELLM_APPROVAL_STAGED: the push is waiting for your approval."),
	}})

	// edit-email: an email with an attachment, staged on its card
	// (edit-email.spec.ts edits it there). turn 0 → write the file, turn 1 →
	// send_email on the run's mail connector (cmd/fake-mail), turn 2 → text.
	s.Scenario("edit-email", emailScenario(`"content":"Hi Alice,\n\nThe report is atached.\n\nSam","content_type":"text/plain"`))
	// edit-email-html: the same with a designed HTML body, whose text the card
	// does not offer to edit.
	s.Scenario("edit-email-html", emailScenario(`"content":"<table style=\"width:100%\"><tr><td style=\"color:#223\">The report is attached.</td></tr></table>","content_type":"text/html"`))
	// email-card: an email staged on the suite's recording connector
	// (web/e2e/live/support/outside.mjs), so a spec can approve it, here or in
	// a stand-in chat app, and count what was sent. The subject and body carry
	// characters Slack and Teams read as markup.
	s.Scenario("email-card", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_email", Name: "mcp_outbox_send_email", Arguments: emailCardArgs}),
		fakellm.TextStep("FAKELLM_EMAIL_STAGED: the email is waiting for your approval."),
	}})

	// email-no-answer and email-refused: the same connector takes the email and
	// never answers, or refuses it (approved-action-unknown.spec.ts). The last
	// step answers only a turn after the card, if one starts.
	for name, subject := range map[string]string{"email-no-answer": "Q4 numbers NO ANSWER", "email-refused": "Q4 numbers REFUSED"} {
		s.Scenario(name, fakellm.Scenario{Steps: []fakellm.Step{
			fakellm.ToolStep(fakellm.ToolCall{ID: "call_email", Name: "mcp_outbox_send_email",
				Arguments: `{"to_email":"alice@client.example","subject":"` + subject + `","content":"The numbers are in."}`}),
			fakellm.TextStep("FAKELLM_EMAIL_STAGED: the email is waiting for your approval."),
			fakellm.TextStep("FAKELLM_CONTINUED"),
		}})
	}

	s.Scenario("tool-loop", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("call_bash_1", "echo FAKELLM_BASH_OK"),
		fakellm.PythonStep("call_py_1", "print('FAKELLM_PY_RESULT', 6 * 7)"),
		fakellm.TextStep("Sandbox run complete: bash said FAKELLM_BASH_OK and python computed FAKELLM_PY_RESULT 42."),
	}})

	// file-tools: the sandboxed file tools and bash share ONE workspace, both
	// ways (#784 — write_file/view_file run through the sandbox FileOp seam,
	// not on the host). turn 0 → write_file a relative path, turn 1 → bash
	// reads that file back and writes a second one, turn 2 → view_file reads
	// the file bash wrote, turn 3 → final text. A host-side file tool, or a
	// FileOp workspace that is not bash's cwd, breaks one of the two reads.
	s.Scenario("file-tools", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_ft_write", Name: "write_file",
			Arguments: `{"path":"e2e-files/from-write-file.txt","content":"FAKELLM_WRITE_FILE_OK"}`}),
		fakellm.BashStep("call_ft_bash",
			"cat e2e-files/from-write-file.txt && printf 'FAKELLM_BASH_WROTE_' > e2e-files/from-bash.txt && expr 6 '*' 7 >> e2e-files/from-bash.txt"),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_ft_view", Name: "view_file",
			Arguments: `{"path":"e2e-files/from-bash.txt"}`}),
		fakellm.TextStep("File tools round trip complete."),
	}})

	// stop-turn: the model accepts the request and then says nothing for
	// minutes, so the turn is still running when the user presses Stop. The
	// delay is cut short by the request context (sleepCtx), so a stop that
	// really cancels the provider call frees the fake at once; a stop that only
	// hid the spinner would leave the turn holding the conversation.
	// hostile-page: the assistant saves an HTML file that tries everything a
	// previewed file must not manage (docs/adr/0139), and a PDF beside it.
	s.Scenario("hostile-page", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_page", Name: "write_file", Arguments: jsonArgs(map[string]any{
			"path": "report.html", "content": hostilePage})}),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_pdf", Name: "write_file", Arguments: jsonArgs(map[string]any{
			"path": "report.pdf", "content": onePagePDF})}),
		fakellm.TextStep("The report: [report.html](report.html), and to print: [report.pdf](report.pdf)."),
	}})
	// workbook: the sandbox's own Python saves an Excel file, as the assistant
	// does, with a date, money, a formula nobody has worked out and a hidden sheet.
	s.Scenario("workbook", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.BashStep("call_workbook", workbookCommand),
		fakellm.TextStep("The workbook: [deals.xlsx](deals.xlsx)."),
	}})
	s.Scenario("stop-turn", fakellm.Scenario{Steps: []fakellm.Step{
		{Kind: fakellm.StepText, Text: "FAKELLM_STOP_TURN_SHOULD_NEVER_RENDER", Delay: 10 * time.Minute},
	}})

	// slow-reply: a turn that takes long enough for a spec to do something
	// while it runs (queue a message, change a budget) and then ends by itself.
	s.Scenario("slow-reply", fakellm.Scenario{Steps: []fakellm.Step{
		{Kind: fakellm.StepText, Text: "FAKELLM_SLOW_REPLY_DONE", Delay: 10 * time.Second},
	}})

	// provider-error: the provider rejects every request with a non-retryable
	// 400, so the turn must fail fast and say so instead of retrying or hanging.
	s.Scenario("provider-error", fakellm.Scenario{Steps: []fakellm.Step{
		{Kind: fakellm.StepStatus, Status: 400,
			StatusBody: `{"error":{"code":400,"message":"FAKELLM_PROVIDER_REJECTED: scripted bad request"}}`},
	}})

	// sched-task: drives a scheduled task through the worker pool + sandbox to
	// SUCCESS. The worker path runs the same provider + sandbox as chat, but
	// scheduled mode adds a ScheduledPolicy that refuses to finish until the
	// self-audit gate clears — so the script must call confirm_audit(success=
	// true, …) with the structured evidence validateConfirmAuditArgs() demands.
	//   turn 0 → run_python (real sandbox compute),
	//   turn 1 → confirm_audit (clears the enforcement gate),
	//   turn 2 → final report text.
	// The independent completion verifier uses Generate (non-streaming), so
	// script its JSON verdict separately. Invalid verdicts now fail closed;
	// replaying the worker script previously hid this gap in the live fixture.
	completionVerdict := fakellm.TextStep(`{"missing_actions":[],"reasoning":"Scripted completion verdict for the live fixture."}`)
	confirmAuditArgs := `{` +
		`"success":true,` +
		`"reasoning":"Computed and verified the scheduled result in the sandbox.",` +
		`"artifacts_checked":["sandbox stdout: SCHED_TASK_OK 45"],` +
		`"workflow_sections_checked":["compute","verify"],` +
		`"critical_actions":[],` +
		`"critical_actions_being_unblocked":["none: read-only compute task"],` +
		`"send_contract_checked":true,` +
		`"attachments_checked":[],` +
		`"remaining_risks":[]` +
		`}`
	s.Scenario("sched-task", fakellm.Scenario{NonStreaming: &completionVerdict, Steps: []fakellm.Step{
		fakellm.PythonStep("call_sched_py_1", "print('SCHED_TASK_OK', sum(range(10)))"),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_sched_audit_1", Name: "confirm_audit", Arguments: confirmAuditArgs}),
		fakellm.TextStep("Scheduled task done: SCHED_TASK_OK 45."),
	}})

	// tck-complete / tck-ask: the two SUT scenarios the official A2A TCK
	// drives (#1279). The TCK carries the scenario in the request's messageId
	// (tck-complete-task-* / tck-input-required-*), which fleet's A2A adapter
	// rightly never puts into a prompt — so the conformance harness's shim
	// (scripts/a2a-tck-shim) appends the matching [[scenario:…]] marker to the
	// message TEXT, and these scripts do the rest. A resumed run's answer text
	// lands in the system prompt, which selectScenario reads FIRST — so a
	// follow-up's marker naturally overrides the original task prompt's, which
	// is exactly the multi-turn semantics the TCK expects (ask → answer with a
	// complete marker → the resumed run completes; answer with another ask
	// marker → it asks again).
	tckAuditArgs := `{` +
		`"success":true,` +
		`"reasoning":"TCK conformance scenario: the delegated request is acknowledged and complete.",` +
		`"artifacts_checked":["assistant reply text"],` +
		`"workflow_sections_checked":["acknowledge","reply"],` +
		`"critical_actions":[],` +
		`"critical_actions_being_unblocked":["none: reply-only conformance task"],` +
		`"send_contract_checked":true,` +
		`"attachments_checked":[],` +
		`"remaining_risks":[]` +
		`}`
	s.Scenario("tck-complete", fakellm.Scenario{NonStreaming: &completionVerdict, Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_tck_audit", Name: "confirm_audit", Arguments: tckAuditArgs}),
		fakellm.TextStep("TCK task complete."),
	}})

	// a2a-delegate: the outbound-delegation loopback rig (#1368). A fleet
	// whose bundle declares itself as the a2a peer "self" runs this scenario:
	// turn 1 delegates through mcp__a2a_self_send with a prompt that carries
	// THIS marker again, so the remote task (depth 1) tries to re-delegate —
	// with FLEET_A2A_MAX_DELEGATION_DEPTH=1 that second hop is refused
	// locally (A2A_DELEGATION_DEPTH_EXCEEDED) and the chain stops at one
	// remote task. Turn 2 polls a task id that cannot exist to exercise the
	// remote-error rendering; then the run audits and finishes. Steps are
	// static (fakellm has no templating), which is why the real remote task
	// id from turn 1 is not polled here — the wait/status happy paths are
	// covered by internal/mcp's tests against a fake peer.
	s.Scenario("a2a-delegate", fakellm.Scenario{NonStreaming: &completionVerdict, Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_a2a_send", Name: "mcp__a2a_self_send",
			Arguments: `{"message":"Loopback delegation probe. [[scenario:a2a-delegate]]"}`}),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_a2a_status", Name: "mcp__a2a_self_status",
			Arguments: `{"task_id":"00000000-0000-0000-0000-000000000000"}`}),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_a2a_audit", Name: "confirm_audit", Arguments: tckAuditArgs}),
		fakellm.TextStep("A2A delegation scenario complete."),
	}})
	s.Scenario("tck-ask", fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_tck_ask", Name: "ask",
			Arguments: `{"question":"TCK scenario: reply to continue this task."}`}),
	}})
	// tck-artifact-text / tck-artifact-file: the TCK's data-model artifact
	// scenarios. The text variant's EXACT final text becomes the task Result
	// and therefore the "result" text artifact the test inspects; the file
	// variants really produce output.txt in the sandbox and publish it — the
	// empty final text keeps the file as artifacts[0], which is the slot the
	// test asserts on.
	s.Scenario("tck-artifact-text", fakellm.Scenario{NonStreaming: &completionVerdict, Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_tck_at_audit", Name: "confirm_audit", Arguments: tckAuditArgs}),
		fakellm.TextStep("Generated text content"),
	}})
	s.Scenario("tck-artifact-file", fakellm.Scenario{NonStreaming: &completionVerdict, Steps: []fakellm.Step{
		// One turn for create+publish (tools run in order within a turn):
		// the TCK inspects the BLOCKING send's response, so the run must
		// finish inside the unary wait — every saved round trip counts.
		fakellm.ToolStep(
			fakellm.ToolCall{ID: "call_tck_af_bash", Name: "bash",
				Arguments: `{"command":"printf 'Generated file content' > output.txt"}`},
			fakellm.ToolCall{ID: "call_tck_af_pub", Name: "publish_artifact",
				Arguments: `{"path":"output.txt","description":"TCK artifact scenario file"}`},
			fakellm.ToolCall{ID: "call_tck_af_audit", Name: "confirm_audit", Arguments: tckAuditArgs},
		),
		fakellm.TextStep(""),
	}})

	// Default for any prompt without a marker: a deterministic echo-ish reply.
	s.SetDefault(fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.TextStep("fake-llm reply (no scenario marker matched)."),
	}})
}

// emailScenario stages one email with a file attached; body is its content and
// content_type arguments.
func emailScenario(body string) fakellm.Scenario {
	return fakellm.Scenario{Steps: []fakellm.Step{
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_mail_file", Name: "write_file",
			Arguments: `{"path":"report.csv","content":"region,total\nnorth,42\n"}`}),
		fakellm.ToolStep(fakellm.ToolCall{ID: "call_mail_send", Name: "mcp_fakemail_send_email",
			Arguments: `{"to_email":"alcie@client.example","cc_emails":["sam@client.example"],"subject":"Wekly report",` + body + `,"attachments":["report.csv"]}`}),
		fakellm.TextStep("FAKELLM_EMAIL_STAGED: the email is waiting for your approval."),
	}}
}

// approvalCardCommand is the approval-card scenario's bash command.
// No command substitution: the bash tool refuses `$(` and backticks.
const approvalCardCommand = `mkdir -p e2e-push && cd e2e-push && git init -q . && git push 2>&1; echo FAKELLM_APPROVED_RAN`

// emailCardArgs is the email-card scenario's email.
const emailCardArgs = `{"to_email":"alice@client.example","cc_emails":["bob@client.example"],"subject":"Q4 numbers <!channel>",` +
	`"content":"Hello Alice,\n\nthe *final* numbers are at <https://client.example/q4|this page>.\n\nRegards & thanks","content_type":"text/plain"}`

func envOr(k, def string) string {
	if v := envreg.Get(k); v != "" {
		return v
	}
	return def
}
