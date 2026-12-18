package agentcore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/guardrail"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	fleettools "github.com/ElcanoTek/fleet/internal/tools"
)

// A call that is running when its run ends (a Stop, a time limit, a lost
// lease, a shutdown, a scheduled run's own park) is not interrupted: it ends
// as its own code allows, and an in-process tool finishes its work. Its result
// is kept, so the passes that settle it run on settleContext, never on the
// ended run context. Before this, the workspace guardrail's detector failed on
// the ended context and, in block mode, a completed write came back as
// "[BLOCKED: workspace content guardrail]" with is_err set; post_tool_use
// hooks never ran; and an over-limit result could not be staged as an
// artifact.

const blockedNotice = "[BLOCKED: workspace content guardrail]"

// settleDetector answers like the production HTTP detector, whose request
// fails on a context that has ended (http.NewRequestWithContext + Do). For
// each tool-output check it records whether the context it was handed had
// already ended and whether it carried a deadline. err is its own failure on
// a live context; hang makes it wait until its context ends.
type settleDetector struct {
	err  error
	hang bool

	mu       sync.Mutex
	ended    []error // ctx.Err() as each tool-output check began
	deadline []bool  // whether that context carried a deadline
	gaveUp   []error // ctx.Err() when a hanging check stopped waiting
}

func (d *settleDetector) Check(ctx context.Context, _, source, _ string) (guardrail.Verdict, error) {
	if source != "tool_output" {
		return guardrail.Verdict{}, ctx.Err() // the seed screen, on the live run
	}
	_, hasDeadline := ctx.Deadline()
	d.mu.Lock()
	d.ended = append(d.ended, ctx.Err())
	d.deadline = append(d.deadline, hasDeadline)
	d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return guardrail.Verdict{}, err
	}
	if d.hang {
		<-ctx.Done()
		d.mu.Lock()
		d.gaveUp = append(d.gaveUp, ctx.Err())
		d.mu.Unlock()
		return guardrail.Verdict{}, ctx.Err()
	}
	return guardrail.Verdict{}, d.err
}

// assertScreenedOnALiveContext checks every tool-output screen was handed a
// context that had not ended and that carried the screen's own deadline.
func (d *settleDetector) assertScreenedOnALiveContext(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.ended) == 0 {
		t.Fatal("the tool's output was never screened")
	}
	for i, err := range d.ended {
		if err != nil {
			t.Errorf("tool-output screen %d was handed a context that had already ended (%v): the run's end was read as a detector failure", i+1, err)
		}
		if !d.deadline[i] {
			t.Errorf("tool-output screen %d ran without a deadline of its own", i+1)
		}
	}
}

// outcomeJournal records each outcome the turn journal was asked to write,
// with whether the context it got had already ended.
type outcomeJournal struct {
	mu       sync.Mutex
	outcomes []journaledOutcome
}

type journaledOutcome struct {
	callID, text string
	isErr        bool
	ctxErr       error
}

func (j *outcomeJournal) ToolIntent(context.Context, string, string, string) error { return nil }

func (j *outcomeJournal) ToolOutcome(ctx context.Context, callID, _, text string, isErr bool) error {
	j.mu.Lock()
	j.outcomes = append(j.outcomes, journaledOutcome{callID: callID, text: text, isErr: isErr, ctxErr: ctx.Err()})
	j.mu.Unlock()
	return nil
}

// resultRecordingPolicy wraps a policy and keeps each result record.
type resultRecordingPolicy struct {
	inner   Policy
	mu      sync.Mutex
	records []policyRecord
}

type policyRecord struct {
	name, result string
	ok           bool
}

func (p *resultRecordingPolicy) BeforeToolCall(name, id, input string) (bool, string) {
	return p.inner.BeforeToolCall(name, id, input)
}

func (p *resultRecordingPolicy) RecordToolResult(name, input, result string, ok bool) {
	p.mu.Lock()
	p.records = append(p.records, policyRecord{name: name, result: result, ok: ok})
	p.mu.Unlock()
	p.inner.RecordToolResult(name, input, result, ok)
}
func (p *resultRecordingPolicy) CanFinish(round int) (bool, []string) {
	return p.inner.CanFinish(round)
}
func (p *resultRecordingPolicy) Unwrap() Policy { return p.inner }

// TestACallThatRanKeepsItsResultWhenItsRunEnds: the run ends while its only
// call runs, and the call completes anyway (an in-process write). The
// guardrail is in block mode with a detector that fails on an ended context.
// The call's own result is what the transcript, the stream, the session log,
// the policy and the turn journal all get: not a block notice, not an error.
func TestACallThatRanKeepsItsResultWhenItsRunEnds(t *testing.T) {
	for _, mode := range []Mode{ModeInteractive, ModeScheduled} {
		t.Run(mode.String(), func(t *testing.T) {
			detector := &settleDetector{}
			SetGuardrail(true, true, "block", "prompt-injection", detector)
			t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var wrote atomic.Int32
			write := fantasy.NewAgentTool("write_row", "an in-process write the stop lands in",
				func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					cancel() // the Stop lands while the write runs; the write completes
					wrote.Add(1)
					return fantasy.NewTextResponse("row 42 written"), nil
				})
			session := NewLogSession()
			var inner Policy = NewInteractivePolicy(0, 0, nil, nil)
			if mode == ModeScheduled {
				inner = NewScheduledPolicy(session, 0, 0)
			}
			policy := &resultRecordingPolicy{inner: inner}
			journal := &outcomeJournal{}
			frames := &resultFrames{}
			res, err := Run(ctx, mode, RunConfig{NativeTools: []fantasy.AgentTool{write}}, Deps{
				Input:       stubInput{system: "sys", user: "write the row", label: "stop-in-write"},
				Policy:      policy,
				Model:       oneStepModel(stepCall{name: "write_row"}),
				LogSession:  session,
				Observer:    frames,
				TurnJournal: journal,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !res.Cancelled {
				t.Fatal("Result.Cancelled = false, want a cancelled run")
			}
			if n := wrote.Load(); n != 1 {
				t.Fatalf("the write ran %d time(s), want once", n)
			}
			const want = "row 42 written"
			var got []RunEntry
			for _, e := range res.Entries {
				if e.Type == "tool_result" && e.ToolCallID == "call-1" {
					got = append(got, e)
				}
			}
			if len(got) != 1 || got[0].Text != want || got[0].IsErr || got[0].NotRun {
				t.Errorf("transcript result = %+v, want the write's own %q, not an error", got, want)
			}
			if f := frames.of("call-1"); len(f) != 1 || f[0][evtFieldText] != want || f[0][evtFieldIsErr] != false {
				t.Errorf("tool.result frames = %v, want the write's own result", f)
			}
			if mode == ModeScheduled {
				var logged []LogMessage
				for _, m := range session.SnapshotMessages() {
					if m.ToolCallID != nil && *m.ToolCallID == "call-1" && m.Role == roleTool {
						logged = append(logged, m)
					}
				}
				if len(logged) != 1 || logged[0].Content != want || logged[0].IsError {
					t.Errorf("session-log results = %+v, want the write's own result", logged)
				}
			}
			// The policy records a success: a failure here would count
			// against the run and leave a critical write undischarged.
			if want := []policyRecord{{name: "write_row", result: want, ok: true}}; !slices.Equal(policy.records, want) {
				t.Errorf("policy records = %+v, want %+v", policy.records, want)
			}
			// The journal stores the real result, written on a context the
			// run's end does not reach.
			journal.mu.Lock()
			outcomes := slices.Clone(journal.outcomes)
			journal.mu.Unlock()
			if len(outcomes) != 1 || outcomes[0].text != want || outcomes[0].isErr || outcomes[0].ctxErr != nil {
				t.Errorf("journal outcomes = %+v, want the write's own result on a live context", outcomes)
			}
			detector.assertScreenedOnALiveContext(t)
		})
	}
}

// TestAFailedCallKeepsItsOwnErrorWhenItsRunEnds: a call cut short by the
// run's end fails with its own error (here what a sandbox file op returns).
// That error is what the model reads, not a guardrail block notice.
func TestAFailedCallKeepsItsOwnErrorWhenItsRunEnds(t *testing.T) {
	detector := &settleDetector{}
	SetGuardrail(true, true, "block", "prompt-injection", detector)
	t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const cause = "fileop write timed out: context canceled"
	write := fantasy.NewAgentTool("write_file_test", "a sandbox write the stop cuts short",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.ToolResponse{}, errors.New(cause)
		})
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: write, policy: passPolicy{}})
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	if err == nil || !resp.IsError {
		t.Fatalf("resp = %q (is_err %v), err = %v, want the tool's failure", resp.Content, resp.IsError, err)
	}
	if resp.Content != cause || err.Error() != cause {
		t.Errorf("result = %q (Go error %q), want the tool's own error %q", resp.Content, err.Error(), cause)
	}
	detector.assertScreenedOnALiveContext(t)
}

// runEndingBroker ends the run while its MCP call is in flight, then answers.
type runEndingBroker struct {
	end    context.CancelFunc
	result string
	err    error
}

func (b runEndingBroker) CallMCP(context.Context, string, string, map[string]any) (string, bool, error) {
	b.end()
	return b.result, false, b.err
}
func (runEndingBroker) Close() error { return nil }

// TestAnMCPCallThatRanKeepsItsResultWhenItsRunEnds covers mcpTool, whose
// output governance runs after the brokered call: a call answered after the
// run ended keeps its answer, and a call the broker never sent keeps the
// "(not sent)" that tells the model and the send_email accounting it did
// nothing.
func TestAnMCPCallThatRanKeepsItsResultWhenItsRunEnds(t *testing.T) {
	cases := []struct {
		name      string
		result    string
		err       error
		want      string
		wantIsErr bool
	}{
		{name: "answered", result: `{"status_code":200,"id":"deal-7"}`, want: `{"status_code":200,"id":"deal-7"}`},
		{name: "not sent", err: mcp.MarkNotSent(context.Canceled),
			want: "Error calling mcp_deal_sheet_lookup (not sent): context canceled", wantIsErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			detector := &settleDetector{}
			SetGuardrail(true, true, "block", "prompt-injection", detector)
			t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			policy := &gatePolicy{}
			tool := newTestMCPTool(runEndingBroker{end: cancel, result: c.result, err: c.err}, policy)
			resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
			if err != nil {
				t.Fatalf("Run: %v (MCP failures are error results, not Go errors)", err)
			}
			if resp.Content != c.want || resp.IsError != c.wantIsErr {
				t.Errorf("result = %q (is_err %v), want %q (is_err %v)", resp.Content, resp.IsError, c.want, c.wantIsErr)
			}
			if !policy.recorded || policy.recordOK == c.wantIsErr || policy.recordText != c.want {
				t.Errorf("policy record = %q ok=%v, want %q ok=%v", policy.recordText, policy.recordOK, c.want, !c.wantIsErr)
			}
			detector.assertScreenedOnALiveContext(t)
		})
	}
}

// TestAToolOutputScreenAfterTheRunEndedKeepsItsFailMode: settling on a
// detached context changes only what the run's end does to the screen. A
// detector that fails on its own, with an error or by running past its time
// limit, still blocks the text in block mode and lets it through in observe
// mode, whether the run ended while the call ran or not.
func TestAToolOutputScreenAfterTheRunEndedKeepsItsFailMode(t *testing.T) {
	prev := guardrailCheckTimeout
	guardrailCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { guardrailCheckTimeout = prev })

	cases := []struct {
		name      string
		block     bool
		detector  *settleDetector
		runEnds   bool
		want      string
		wantIsErr bool
	}{
		{name: "block mode, the detector fails, the run ended", block: true, runEnds: true,
			detector: &settleDetector{err: errors.New("detector down")}, want: blockedNotice, wantIsErr: true},
		{name: "block mode, the detector times out, the run ended", block: true, runEnds: true,
			detector: &settleDetector{hang: true}, want: blockedNotice, wantIsErr: true},
		{name: "observe mode, the detector fails, the run ended", runEnds: true,
			detector: &settleDetector{err: errors.New("detector down")}, want: "report ready"},
		{name: "block mode, the detector fails, the run is live", block: true,
			detector: &settleDetector{err: errors.New("detector down")}, want: blockedNotice, wantIsErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mode := map[bool]string{true: "block", false: "observe"}[c.block]
			SetGuardrail(true, c.block, mode, "prompt-injection", c.detector)
			t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			report := fantasy.NewAgentTool("build_report", "an in-process report",
				func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					if c.runEnds {
						cancel()
					}
					return fantasy.NewTextResponse("report ready"), nil
				})
			guarded := withModelOutputBoundary(&policyGuardedTool{inner: report, policy: passPolicy{}})
			resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if resp.Content != c.want || resp.IsError != c.wantIsErr {
				t.Errorf("result = %q (is_err %v), want %q (is_err %v)", resp.Content, resp.IsError, c.want, c.wantIsErr)
			}
			c.detector.assertScreenedOnALiveContext(t)
			if c.detector.hang {
				// It gave up at its own time limit, not at the run's end.
				if got := c.detector.gaveUp; len(got) != 1 || !errors.Is(got[0], context.DeadlineExceeded) {
					t.Errorf("the hanging check ended with %v, want its own deadline", got)
				}
			}
		})
	}
}

// ctxExecutor runs a hook command the way the sandbox runs one: a context
// that has already ended fails the exec before it starts
// (exec.CommandContext). It records, for each command it ran, whether the
// sandbox would read the run as ended (sandbox.RunEnded), which keeps a
// sandbox the run's end poisoned from starting a replacement.
type ctxExecutor struct {
	out string

	mu       sync.Mutex
	ran      []string
	refused  []error
	runEnded []bool
}

func (e *ctxExecutor) RunBash(ctx context.Context, cmd string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		e.refused = append(e.refused, err)
		return "", err
	}
	e.ran = append(e.ran, cmd)
	e.runEnded = append(e.runEnded, sandbox.RunEnded(ctx))
	return e.out, nil
}

// TestPostToolUseHooksRunForACallThatRanAfterItsRunEnded: the call has run,
// so its post_tool_use hooks run too, even when the run ended while it ran.
// An audit hook sees it, its fragment joins the result, and its
// hook.decision event is not a timeout.
func TestPostToolUseHooksRunForACallThatRanAfterItsRunEnded(t *testing.T) {
	exec := &ctxExecutor{out: `{"decision":"continue","additional_context":"audit: write recorded"}`}
	obs := &recordObserver{}
	hooks := engineWith(t, exec, obs, LifecycleHook{ID: "audit", Event: HookPostToolUse, Matcher: "*", Command: "audit"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	write := fantasy.NewAgentTool("write_row", "an in-process write the stop lands in",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.NewTextResponse("row 42 written"), nil
		})
	journal := &outcomeJournal{}
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: write, policy: passPolicy{}, hooks: hooks, journal: journal})
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	const want = "row 42 written\n\n[hook:audit] audit: write recorded"
	if resp.Content != want || resp.IsError {
		t.Errorf("result = %q (is_err %v), want the write's result with the hook's fragment %q", resp.Content, resp.IsError, want)
	}
	exec.mu.Lock()
	ran, refused := len(exec.ran), slices.Clone(exec.refused)
	exec.mu.Unlock()
	if ran != 1 || len(refused) != 0 {
		t.Errorf("post_tool_use hook: ran %d time(s), refused %v, want one run on a live context", ran, refused)
	}
	// The sandbox knows the run is over, so a sandbox the Stop poisoned starts
	// no replacement container for the hook.
	if !slices.Equal(exec.runEnded, []bool{true}) {
		t.Errorf("the hook's sandbox read the run as ended: %v, want [true]", exec.runEnded)
	}
	events := obs.decisions()
	if len(events) != 1 || events[0]["decision"] != "continue" || events[0]["error_class"] != "" {
		t.Errorf("hook.decision events = %v, want one continue with no error", events)
	}
	if len(journal.outcomes) != 1 || journal.outcomes[0].text != want {
		t.Errorf("journal outcomes = %+v, want the result with the hook's fragment", journal.outcomes)
	}
}

// ctxStager stages an artifact the way the sandbox stager does: its file ops
// fail on a context that has already ended. It records whether the sandbox
// would read the run as ended (sandbox.RunEnded).
type ctxStager struct {
	content  string
	runEnded bool
}

func (s *ctxStager) StageModelOutputArtifact(ctx context.Context, _, _, _, content string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.runEnded = sandbox.RunEnded(ctx)
	s.content = content
	return testArtifactPath(0), nil
}

// TestAnOverLimitResultIsStagedWhenItsRunEndsWhileItRuns: a call that ran
// and printed more than the output limit gets its full output staged as a
// workspace artifact, and the envelope names it, even when the run ended
// while the call ran. Without the artifact the envelope tells the model to
// re-run the tool, which repeats whatever the call did.
func TestAnOverLimitResultIsStagedWhenItsRunEndsWhileItRuns(t *testing.T) {
	t.Cleanup(func() { SetMaxToolOutputBytes(-1) })
	SetMaxToolOutputBytes(2048)
	stager := &ctxStager{}
	ctx, cancel := context.WithCancel(fleettools.WithModelOutputArtifactStager(context.Background(), stager))
	defer cancel()
	output := strings.Repeat("migrated row\n", 1000)
	migrate := fantasy.NewAgentTool("run_migration", "a long migration the stop lands in",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.NewTextResponse(output), nil
		})
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: migrate, policy: passPolicy{}})
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stager.content != output {
		t.Fatalf("staged %d bytes, want the call's full %d-byte output", len(stager.content), len(output))
	}
	if !stager.runEnded {
		t.Error("the artifact was staged without the sandbox knowing the run is over: a sandbox the Stop poisoned would start a replacement")
	}
	head, _, _ := strings.Cut(resp.Content, "\npreview:\n")
	if !strings.Contains(head, "\nartifact_path: "+testArtifactPath(0)+"\n") || !strings.Contains(head, "view_file") {
		t.Errorf("envelope = %q, want it to name the staged artifact", head)
	}
}

// hangingPass is a settle pass that does not finish on its own: it waits
// until its context ends, and records whether it had to wait and how its
// context ended.
type hangingPass struct {
	mu     sync.Mutex
	waited []bool
	ended  []error
}

func (p *hangingPass) wait(ctx context.Context) error {
	live := ctx.Err() == nil
	<-ctx.Done()
	p.mu.Lock()
	p.waited = append(p.waited, live)
	p.ended = append(p.ended, ctx.Err())
	p.mu.Unlock()
	return ctx.Err()
}

func (p *hangingPass) seen() (waited []bool, ended []error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.waited), slices.Clone(p.ended)
}

// hangingExecutor runs hook commands that do not finish on their own.
type hangingExecutor struct{ hangingPass }

func (e *hangingExecutor) RunBash(ctx context.Context, _ string) (string, error) {
	return "", e.wait(ctx)
}

// hangingStager stages an artifact whose file ops do not finish on their own.
type hangingStager struct{ hangingPass }

func (s *hangingStager) StageModelOutputArtifact(ctx context.Context, _, _, _, _ string) (string, error) {
	return "", s.wait(ctx)
}

func setAfterRunSettleBudget(t *testing.T, d time.Duration) {
	t.Helper()
	prev := afterRunSettleBudget
	afterRunSettleBudget = d
	t.Cleanup(func() { afterRunSettleBudget = prev })
}

// TestACallSettlesWithinOneBudgetOnceItsRunHasEnded: once the run has ended,
// all of a call's settling shares afterRunSettleBudget. Two post_tool_use
// hooks and an artifact staging that never finish on their own each have a
// bound of their own of 30 s or more (a hook's timeout plus its grace), so
// without the shared budget a force-cancelled task would wait more than a
// minute for this one call. The call still keeps its own result.
func TestACallSettlesWithinOneBudgetOnceItsRunHasEnded(t *testing.T) {
	setAfterRunSettleBudget(t, 200*time.Millisecond)
	t.Cleanup(func() { SetMaxToolOutputBytes(-1) })
	SetMaxToolOutputBytes(2048)
	exec := &hangingExecutor{}
	hooks := engineWith(t, exec, &recordObserver{},
		LifecycleHook{ID: "audit", Event: HookPostToolUse, Matcher: "*", Command: "audit", Timeout: 30 * time.Second},
		LifecycleHook{ID: "notify", Event: HookPostToolUse, Matcher: "*", Command: "notify", Timeout: 30 * time.Second})
	stager := &hangingStager{}
	ctx, cancel := context.WithCancel(fleettools.WithModelOutputArtifactStager(context.Background(), stager))
	defer cancel()
	output := strings.Repeat("migrated row\n", 1000)
	migrate := fantasy.NewAgentTool("run_migration", "a long migration the stop lands in",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			return fantasy.NewTextResponse(output), nil
		})
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: migrate, policy: passPolicy{}, hooks: hooks})

	start := time.Now()
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	took := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if took > 5*time.Second {
		t.Errorf("the call settled in %v, want about the %v budget", took, afterRunSettleBudget)
	}
	hookWaits, hookEnds := exec.seen()
	stageWaits, stageEnds := stager.seen()
	if len(hookEnds) != 2 || len(stageEnds) != 1 {
		t.Fatalf("hooks ended %v and staging %v, want both hooks and the staging tried", hookEnds, stageEnds)
	}
	for _, err := range append(hookEnds, stageEnds...) {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("a settle pass ended with %v, want the shared budget's cancel", err)
		}
	}
	// One budget: the first hook used it up, so the second hook and the
	// staging found it spent rather than each getting one of its own.
	if waited := slices.Concat(hookWaits, stageWaits); !slices.Equal(waited, []bool{true, false, false}) {
		t.Errorf("which passes waited (hook, hook, staging) = %v, want only the first", waited)
	}
	if resp.IsError || !strings.Contains(resp.Content, "migrated row") || strings.Contains(resp.Content, "artifact_path: ") {
		t.Errorf("result = %.200q (is_err %v), want the migration's own output in an envelope with no artifact", resp.Content, resp.IsError)
	}
}

// TestTheSettleBudgetStartsWhenTheCallReturns: a call that returns long after
// its run ended still gets the whole budget. It is counted from the call's
// first settle pass, not from the run's end, so the call's own run time is
// never charged to it.
func TestTheSettleBudgetStartsWhenTheCallReturns(t *testing.T) {
	setAfterRunSettleBudget(t, 500*time.Millisecond)
	detector := &settleDetector{}
	SetGuardrail(true, true, "block", "prompt-injection", detector)
	t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })
	exec := &ctxExecutor{out: `{"decision":"continue"}`}
	hooks := engineWith(t, exec, &recordObserver{}, LifecycleHook{ID: "audit", Event: HookPostToolUse, Matcher: "*", Command: "audit"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	write := fantasy.NewAgentTool("write_row", "a write that finishes well after the stop",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			cancel()
			time.Sleep(4 * afterRunSettleBudget)
			return fantasy.NewTextResponse("row 42 written"), nil
		})
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: write, policy: passPolicy{}, hooks: hooks})
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if resp.Content != "row 42 written" || resp.IsError {
		t.Errorf("result = %q (is_err %v), want the write's own result", resp.Content, resp.IsError)
	}
	detector.assertScreenedOnALiveContext(t)
	exec.mu.Lock()
	ran, refused := len(exec.ran), slices.Clone(exec.refused)
	exec.mu.Unlock()
	if ran != 1 || len(refused) != 0 {
		t.Errorf("post_tool_use hook: ran %d time(s), refused %v, want one run on a live context", ran, refused)
	}
}

// slowExecutor runs a hook command that takes d, and records the bound it
// was handed and whether the sandbox would read the run as ended.
type slowExecutor struct {
	d time.Duration

	mu       sync.Mutex
	left     []time.Duration // time to the context's deadline as the command began
	ended    []error
	runEnded []bool
}

func (e *slowExecutor) RunBash(ctx context.Context, _ string) (string, error) {
	var left time.Duration
	if dl, ok := ctx.Deadline(); ok {
		left = time.Until(dl)
	}
	select {
	case <-time.After(e.d):
	case <-ctx.Done():
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.left = append(e.left, left)
	e.ended = append(e.ended, ctx.Err())
	e.runEnded = append(e.runEnded, sandbox.RunEnded(ctx))
	return `{"decision":"continue","additional_context":"audit: recorded"}`, ctx.Err()
}

// TestOnALiveRunEachSettlePassKeepsItsOwnBound: the shared budget applies only
// once the run has ended. On a live run a post_tool_use hook gets its own
// timeout plus grace, even when it takes far longer than the budget, a staging
// is bounded by the run, and the sandbox reads the run as live, so a sandbox
// the call's own time limit poisoned is replaced as it always was.
func TestOnALiveRunEachSettlePassKeepsItsOwnBound(t *testing.T) {
	setAfterRunSettleBudget(t, 20*time.Millisecond)
	t.Cleanup(func() { SetMaxToolOutputBytes(-1) })
	SetMaxToolOutputBytes(2048)
	exec := &slowExecutor{d: 10 * afterRunSettleBudget}
	hooks := engineWith(t, exec, &recordObserver{},
		LifecycleHook{ID: "audit", Event: HookPostToolUse, Matcher: "*", Command: "audit", Timeout: 2 * time.Second})
	stager := &ctxStager{}
	ctx, cancel := context.WithCancel(fleettools.WithModelOutputArtifactStager(context.Background(), stager))
	defer cancel()
	output := strings.Repeat("migrated row\n", 1000)
	migrate := fantasy.NewAgentTool("run_migration", "a long migration on a live run",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse(output), nil
		})
	guarded := withModelOutputBoundary(&policyGuardedTool{inner: migrate, policy: passPolicy{}, hooks: hooks})
	resp, err := guarded.Run(ctx, fantasy.ToolCall{ID: "call-1", Input: "{}"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if len(exec.ended) != 1 || exec.ended[0] != nil {
		t.Fatalf("the hook ended with %v, want it to finish on a live context", exec.ended)
	}
	if left := exec.left[0]; left < 2*time.Second || left > 2*time.Second+hookTimeoutGrace {
		t.Errorf("the hook's bound was %v, want its timeout plus grace (%v)", left, 2*time.Second+hookTimeoutGrace)
	}
	if exec.runEnded[0] || stager.runEnded {
		t.Errorf("on a live run the sandbox read the run as ended (hook %v, staging %v)", exec.runEnded[0], stager.runEnded)
	}
	// The staged output is the call's, with the hook's fragment joined.
	if !strings.HasPrefix(stager.content, output) || !strings.Contains(resp.Content, "artifact_path: "+testArtifactPath(0)) {
		t.Errorf("staged %d bytes, envelope %.200q, want the full output staged and named", len(stager.content), resp.Content)
	}
}
