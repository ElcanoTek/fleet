package agentcore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/guardrail"
	"github.com/ElcanoTek/fleet/internal/metrics"
)

// A run's own end (a Stop, a time limit, a lost lease, a shutdown) cuts short
// whatever step it lands in. These tests pin that what it cut short is
// reported as the run's end, never as the step's own failure.

// stoppingDetector is a guardrail detector the run's end lands in: the Stop
// ends its request, as it ends the HTTP detector's.
type stoppingDetector struct {
	stop  context.CancelFunc
	calls atomic.Int32
}

func (d *stoppingDetector) Check(ctx context.Context, _, _, _ string) (guardrail.Verdict, error) {
	d.calls.Add(1)
	d.stop()
	<-ctx.Done()
	return guardrail.Verdict{}, fmt.Errorf("guardrail detector request: %w", ctx.Err())
}

// seedDetectorErrors is the count of the seed screen's (user_message)
// detector errors in mode so far. The metrics registry is process-global, so
// tests compare counts before and after a run.
func seedDetectorErrors(mode string) float64 {
	prefix := `fleet_guardrail_checks_total{source="user_message",mode="` + mode + `",outcome="detector_error"} `
	for _, l := range strings.Split(metrics.Render(), "\n") {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			n, _ := strconv.ParseFloat(v, 64)
			return n
		}
	}
	return 0
}

// TestAStopDuringTheSeedScreenEndsTheRunCancelled: the run is stopped while
// the ingress guardrail screens its messages (FU-71). It ends cancelled, as a
// Stop anywhere else ends it: no guardrail block, no error, no detector_error
// counted, and no model call. A detector that fails while the run is live
// still blocks in block mode.
func TestAStopDuringTheSeedScreenEndsTheRunCancelled(t *testing.T) {
	for _, c := range []struct {
		mode  string
		block bool
		run   Mode
	}{
		{mode: "block", block: true, run: ModeInteractive},
		{mode: "block", block: true, run: ModeScheduled},
		{mode: "observe", block: false, run: ModeInteractive},
	} {
		t.Run(c.mode+"/"+c.run.String(), func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			d := &stoppingDetector{stop: stop}
			SetGuardrail(true, c.block, c.mode, "prompt-injection", d)
			t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })
			before := seedDetectorErrors(c.mode)
			session := NewLogSession()
			model := &mockModel{}
			res, err := Run(ctx, c.run, RunConfig{}, Deps{
				Input:      historyInput{system: "s", msgs: []fantasy.Message{fantasy.NewUserMessage("check the deals")}, label: "seed-stop"},
				Policy:     newRoundsPolicy(session, 0),
				Model:      model,
				LogSession: session,
			})
			if err != nil || !res.Cancelled {
				t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run and no error", res.Cancelled, err)
			}
			if d.calls.Load() != 1 {
				t.Errorf("detector called %d times, want 1", d.calls.Load())
			}
			if n := model.callCount; n != 0 {
				t.Errorf("the model was called %d time(s) on a run stopped before its first call", n)
			}
			if got := seedDetectorErrors(c.mode); got != before {
				t.Errorf("detector_error count went from %v to %v: the run's end was counted as a detector failure", before, got)
			}
		})
	}

	// A detector that fails while the run is live is still a detector
	// failure: counted, and in block mode the run is refused.
	SetGuardrail(true, true, "block", "prompt-injection", &fakeGuardrailDetector{err: errors.New("detector down")})
	t.Cleanup(func() { SetGuardrail(false, false, "off", "", nil) })
	before := seedDetectorErrors("block")
	err := screenSeedMessages(context.Background(), []fantasy.Message{fantasy.NewUserMessage("text")})
	if !errors.Is(err, ErrGuardrailBlocked) {
		t.Fatalf("live detector failure: err=%v, want ErrGuardrailBlocked", err)
	}
	if got := seedDetectorErrors("block"); got != before+1 {
		t.Errorf("live detector failure counted %v times, want 1", got-before)
	}
}

// TestAStopDuringUserPromptSubmitHooksEndsTheRunCancelled: the run is
// stopped while an enforce user_prompt_submit hook runs. The end kills the
// hook's command; the run ends cancelled rather than failing as a hook block,
// and the hook's audit names the run's end, not a timeout.
func TestAStopDuringUserPromptSubmitHooksEndsTheRunCancelled(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	exec := &stoppingHookExecutor{stop: stop}
	obs := &recordObserver{}
	engineWith(t, exec, obs, LifecycleHook{ID: "ingress", Event: HookUserPromptSubmit, Command: "c", Enforce: true})
	session := NewLogSession()
	model := &mockModel{}
	res, err := Run(ctx, ModeInteractive, RunConfig{}, Deps{
		Input:      historyInput{system: "s", msgs: []fantasy.Message{fantasy.NewUserMessage("do it")}, label: "hook-stop"},
		Policy:     newRoundsPolicy(session, 0),
		Executor:   exec,
		Observer:   obs,
		Model:      model,
		LogSession: session,
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run and no error", res.Cancelled, err)
	}
	if n := model.callCount; n != 0 {
		t.Errorf("the model was called %d time(s) on a run stopped before its first call", n)
	}
	evs := obs.decisions()
	if len(evs) != 1 || evs[0]["error_class"] != "run_ended" {
		t.Errorf("hook.decision events = %+v, want one with error_class run_ended", evs)
	}
}

// stoppingStager is an approval sink whose stage write the run's end lands
// in: the stager writes on the turn's context, so the write fails with it.
type stoppingStager struct {
	stubApprovalSink
	stop context.CancelFunc
}

func (s *stoppingStager) Stage(string, string, string) (string, error) {
	s.stop()
	return "", fmt.Errorf("create approval: %w", context.Canceled)
}

// TestACallWhoseStageTheRunsEndCutShortIsNotRun: the run is stopped while the
// policy gate stages a send's approval card, so the stage write fails on the
// ended context. The call is not run, and says so: its result is the not-run
// refusal, not "could not stage send for user approval (context canceled).
// Ask the user what to do.", which read as a failure for the next turn's
// model to report.
func TestACallWhoseStageTheRunsEndCutShortIsNotRun(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var sent atomic.Bool
	send := fantasy.NewAgentTool("send_email", "sends an email",
		func(context.Context, notRunTestInput, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			sent.Store(true)
			return fantasy.NewTextResponse(emailAccepted), nil
		})
	frames := &resultFrames{}
	res, err := Run(ctx, ModeInteractive, RunConfig{NativeTools: []fantasy.AgentTool{send}}, Deps{
		Input:    stubInput{system: "sys", user: "send the report", label: "stage-stop"},
		Policy:   NewInteractivePolicy(0, 0, &stoppingStager{stop: stop}, nil),
		Model:    oneStepModel(stepCall{name: "send_email", input: `{"to":["ops@example.com"],"subject":"s","body":"b"}`}),
		Observer: frames,
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
	}
	if sent.Load() {
		t.Error("the send ran on a run that had ended")
	}
	assertPairedResults(t, res, frames, nil, "call-1")
}

// recordingRefusalSink is an Autonomous-mode approval sink: Stage records a
// receipt and lets the call through (RecordedSentinel), and it keeps each
// refusal it is told of (ActionRefusalRecorder).
type recordingRefusalSink struct {
	stubApprovalSink
	mu      sync.Mutex
	refused []recordRefusal
}

type recordRefusal struct {
	tool, callID, input, refusal string
	runEnded                     bool
}

func (s *recordingRefusalSink) RecordActionRefused(toolName, toolCallID, rawInput, refusal string, runEnded bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = append(s.refused, recordRefusal{tool: toolName, callID: toolCallID, input: rawInput, refusal: refusal, runEnded: runEnded})
}

func (s *recordingRefusalSink) refusals() []recordRefusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordRefusal(nil), s.refused...)
}

// TestARecordedCallRefusedBeforeItRunsTellsItsRecord (FU-73): in Autonomous
// mode the send gate admits a send by recording a receipt that says it ran
// without asking. When the call is then refused before it runs, the record is
// told, with the refusal the model reads: not run when the run's end refused
// it, a failure when its own argument check or the journal did. Before, only
// the in-flight payload was handed back, and the receipt kept saying the send
// ran.
func TestARecordedCallRefusedBeforeItRunsTellsItsRecord(t *testing.T) {
	cases := []struct {
		name     string
		runEnded bool
		// framing builds the call's gates; stop ends the run.
		framing func(policy Policy, stop context.CancelFunc) toolCallFraming
	}{
		{name: "the run ended while the gates ran", runEnded: true, framing: func(policy Policy, stop context.CancelFunc) toolCallFraming {
			return toolCallFraming{policy: &stoppingPolicy{Policy: policy, stop: stop}, journal: &outcomeJournal{}}
		}},
		{name: "the argument check refused it", framing: func(policy Policy, _ context.CancelFunc) toolCallFraming {
			return toolCallFraming{policy: policy, journal: &outcomeJournal{},
				validate: func() (string, bool) { return "invalid arguments: unexpected end of JSON input", false }}
		}},
		{name: "the journal could not record its intent", framing: func(policy Policy, _ context.CancelFunc) toolCallFraming {
			return toolCallFraming{policy: policy, journal: &failingIntentJournal{fail: true}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			ctx = ensureOutputGovernanceState(ctx)
			ctx = withToolTiming(ctx, newStreamSink(nil))
			ctx = context.WithValue(ctx, toolPanicStateKey{}, &toolPanicState{phase: panicPhaseToolExecute})
			sink := &recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: RecordedSentinel}}
			policy := NewInteractivePolicy(0, 0, sink, nil)
			f := c.framing(policy, stop)
			f.name = inflightEmailTool
			var executed atomic.Bool
			f.execute = func(context.Context) toolCallOutcome {
				executed.Store(true)
				return toolCallOutcome{resp: fantasy.NewTextResponse(emailAccepted)}
			}
			resp, err := runGovernedToolCall(ctx, f, fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
			if err != nil {
				t.Fatalf("err = %v, want the refusal as a result", err)
			}
			if executed.Load() || !resp.IsError {
				t.Fatalf("executed=%v is_err=%v, want a refused call", executed.Load(), resp.IsError)
			}
			if len(sink.staged) != 1 {
				t.Fatalf("staged %v, want the send's receipt recorded once", sink.staged)
			}
			if c.runEnded && resp.Content != NotRunRefusal {
				t.Errorf("response = %q, want the not-run refusal", resp.Content)
			}
			want := recordRefusal{tool: inflightEmailTool, callID: "call-1", input: inflightEmailInput, refusal: resp.Content, runEnded: c.runEnded}
			if got := sink.refusals(); len(got) != 1 || got[0] != want {
				t.Errorf("record told %+v, want %+v", got, want)
			}
			// The admission was undone: an identical send is not refused as
			// one already running.
			mustAdmit(t, policy, "identical send after the refused one")
		})
	}
}

// Only an admission that wrote a record has one to correct. A call admitted
// without one (a session pre-approval) and then refused tells no record, and
// neither does a call under an id a provider reused, once the recorded call
// that first had the id has run.
func TestOnlyARecordedAdmissionTellsItsRecord(t *testing.T) {
	refuse := func(t *testing.T, policy Policy) {
		t.Helper()
		resp, err := runGovernedToolCall(governedCallTestContext(t), toolCallFraming{
			name: inflightEmailTool, policy: policy, journal: &outcomeJournal{},
			validate: func() (string, bool) { return "invalid arguments", false },
			execute:  func(context.Context) toolCallOutcome { t.Fatal("a refused call ran"); return toolCallOutcome{} },
		}, fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
		if err != nil || !resp.IsError {
			t.Fatalf("resp=%+v err=%v, want a refusal", resp, err)
		}
	}
	t.Run("pre-approved", func(t *testing.T) {
		sink := &recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: PreApprovedSentinel}}
		refuse(t, NewInteractivePolicy(0, 0, sink, nil))
		if got := sink.refusals(); len(got) != 0 {
			t.Errorf("record told %+v for a call admitted without one", got)
		}
	})
	t.Run("a reused call id", func(t *testing.T) {
		sink := &recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: RecordedSentinel}}
		policy := NewInteractivePolicy(0, 0, sink, nil)
		resp, err := runGovernedToolCall(governedCallTestContext(t), toolCallFraming{
			name: inflightEmailTool, policy: policy, journal: &outcomeJournal{},
			execute: func(context.Context) toolCallOutcome {
				return toolCallOutcome{resp: fantasy.NewTextResponse(`{"status_code":500}`), failed: true}
			},
		}, fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
		if err != nil || len(sink.staged) != 1 {
			t.Fatalf("the recorded send: resp=%+v err=%v staged=%v", resp, err, sink.staged)
		}
		// The same id again, admitted without a record, then refused.
		sink.returnID = PreApprovedSentinel
		refuse(t, policy)
		if got := sink.refusals(); len(got) != 0 {
			t.Errorf("record told %+v: a refusal under a reused id rewrote the record of a call that ran", got)
		}
	})
}

// governedCallTestContext is the context runGovernedToolCall expects from a
// live run.
func governedCallTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx := ensureOutputGovernanceState(context.Background())
	ctx = withToolTiming(ctx, newStreamSink(nil))
	return context.WithValue(ctx, toolPanicStateKey{}, &toolPanicState{phase: panicPhaseToolExecute})
}

// A call refused before admission wrote nothing, so no record is told:
// the gate's own refusal (here a duplicate already in flight) is the call's
// result and the recorder hears nothing of it.
func TestACallRefusedBeforeAdmissionTellsNoRecord(t *testing.T) {
	sink := &recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: RecordedSentinel}}
	policy := NewInteractivePolicy(0, 0, sink, nil)
	mustAdmit(t, policy, "first send")
	if blocked, _ := policy.BeforeToolCall(inflightEmailTool, "call-2", inflightEmailInput); !blocked {
		t.Fatal("an identical send while the first is in flight was admitted")
	}
	if got := sink.refusals(); len(got) != 0 {
		t.Errorf("record told %+v for a call no admission recorded", got)
	}
}

// criticalRecordSink is recordingRefusalSink with notify mode's recorder too:
// a bundle critical tool configured notify is recorded (RecordAction), and
// one configured approve is staged, where Stage answers RecordedSentinel, as
// Autonomous mode's receipt does.
type criticalRecordSink struct {
	recordingRefusalSink
	recorded []string
}

func (s *criticalRecordSink) RecordAction(toolName, _, _, _ string) error {
	s.recorded = append(s.recorded, toolName)
	return nil
}

const criticalRecordTool = "mcp_deals_execute_plan"

// TestARecordedCriticalCallRefusedAfterAdmissionTellsItsRecord (FU-73): the
// bundle critical-tool gate admits a call by writing a record that says it
// ran without asking, as an Autonomous receipt or a notify-mode record. When
// the call is then refused before it runs, by the run's end or its own
// argument check, the record is told, with the refusal the model reads.
func TestARecordedCriticalCallRefusedAfterAdmissionTellsItsRecord(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	for _, mode := range []string{"autonomous receipt", "notify-mode record"} {
		for _, c := range []struct {
			name     string
			runEnded bool
			framing  func(policy Policy, stop context.CancelFunc) toolCallFraming
		}{
			{name: "the run ended while the gates ran", runEnded: true, framing: func(policy Policy, stop context.CancelFunc) toolCallFraming {
				return toolCallFraming{policy: &stoppingPolicy{Policy: policy, stop: stop}, journal: &outcomeJournal{}}
			}},
			{name: "the argument check refused it", framing: func(policy Policy, _ context.CancelFunc) toolCallFraming {
				return toolCallFraming{policy: policy, journal: &outcomeJournal{},
					validate: func() (string, bool) { return "invalid arguments: unexpected end of JSON input", false }}
			}},
		} {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				p := AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}}
				if mode == "notify-mode record" {
					p.CriticalToolModes = map[string]string{"execute_plan": ApprovalModeNotify}
				}
				ConfigureAgentPolicy(p)
				ctx, stop := context.WithCancel(governedCallTestContext(t))
				defer stop()
				sink := &criticalRecordSink{recordingRefusalSink: recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: RecordedSentinel}}}
				f := c.framing(NewInteractivePolicy(0, 0, sink, nil), stop)
				f.name = criticalRecordTool
				f.execute = func(context.Context) toolCallOutcome { t.Fatal("a refused call ran"); return toolCallOutcome{} }
				resp, err := runGovernedToolCall(ctx, f, fantasy.ToolCall{ID: "call-1", Name: criticalRecordTool, Input: `{"plan_id":"p1"}`})
				if err != nil || !resp.IsError {
					t.Fatalf("resp=%+v err=%v, want the refusal as a result", resp, err)
				}
				if writes := len(sink.staged) + len(sink.recorded); writes != 1 {
					t.Fatalf("staged %v, recorded %v: want the call's record written once", sink.staged, sink.recorded)
				}
				want := recordRefusal{tool: criticalRecordTool, callID: "call-1", input: `{"plan_id":"p1"}`, refusal: resp.Content, runEnded: c.runEnded}
				if got := sink.refusals(); len(got) != 1 || got[0] != want {
					t.Errorf("record told %+v, want %+v", got, want)
				}
			})
		}
	}
}

// stoppingIntentJournal is a turn journal whose intent write the run's end
// lands in: the write fails with the run's context.
type stoppingIntentJournal struct {
	outcomeJournal
	stop context.CancelFunc
}

func (j *stoppingIntentJournal) ToolIntent(ctx context.Context, _, _, _ string) error {
	j.stop()
	return fmt.Errorf("insert intent: %w", ctx.Err())
}

// An intent write the run's end cut short is the run's end, not an
// unavailable journal: the call is answered as not run, and its record is
// told it was not run, rather than "tool not executed: the durable turn
// journal is unavailable".
func TestAnIntentWriteTheRunsEndCutShortIsNotRun(t *testing.T) {
	ctx, stop := context.WithCancel(governedCallTestContext(t))
	defer stop()
	sink := &recordingRefusalSink{stubApprovalSink: stubApprovalSink{returnID: RecordedSentinel}}
	resp, err := runGovernedToolCall(ctx, toolCallFraming{
		name: inflightEmailTool, policy: NewInteractivePolicy(0, 0, sink, nil), journal: &stoppingIntentJournal{stop: stop},
		execute: func(context.Context) toolCallOutcome { t.Fatal("a refused call ran"); return toolCallOutcome{} },
	}, fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
	if err != nil || resp.Content != NotRunRefusal {
		t.Fatalf("resp=%q err=%v, want the not-run refusal", resp.Content, err)
	}
	want := recordRefusal{tool: inflightEmailTool, callID: "call-1", input: inflightEmailInput, refusal: NotRunRefusal, runEnded: true}
	if got := sink.refusals(); len(got) != 1 || got[0] != want {
		t.Errorf("record told %+v, want %+v", got, want)
	}
}

// stoppingProposer is a memory proposer whose stage write the run's end
// lands in.
type stoppingProposer struct{ stop context.CancelFunc }

func (p *stoppingProposer) Propose(string, string) (string, error) {
	p.stop()
	return "", fmt.Errorf("insert proposal: %w", context.Canceled)
}

// A proposal whose stage the run's end cut short is not run, as a card's is:
// its result is the not-run refusal, not "MEMORY_PROPOSAL_FAILED: could not
// stage proposal (…)", which read as a failure to report.
func TestAProposalWhoseStageTheRunsEndCutShortIsNotRun(t *testing.T) {
	ctx, stop := context.WithCancel(governedCallTestContext(t))
	defer stop()
	policy := NewInteractivePolicy(0, 0, nil, &stoppingProposer{stop: stop})
	policy.orch.setRunContext(ctx)
	resp, err := runGovernedToolCall(ctx, toolCallFraming{
		name: "propose_memory", policy: policy, journal: &outcomeJournal{},
		execute: func(context.Context) toolCallOutcome {
			t.Fatal("a proposal ran its tool body")
			return toolCallOutcome{}
		},
	}, fantasy.ToolCall{ID: "call-1", Name: "propose_memory", Input: `{"content":"prefers CSV","kind":"preference"}`})
	if err != nil || resp.Content != NotRunRefusal {
		t.Fatalf("resp=%q err=%v, want the not-run refusal", resp.Content, err)
	}
}

// TestALaterGateRefusingARecordedAdmissionTellsTheRecord: the gate chain
// undoes the admission of any gate that wrote a record for the call, not only
// the send gate's, when a later gate refuses it. The record is told with the
// refusal, as not run when the run's end caused it, and once. A call no gate
// recorded tells nothing, even when a parallel call under the same id, tool
// and input wrote a record while this one was in the gates: each gate
// reports what it wrote for its own call, so the chain does not read
// another call's record as its own.
func TestALaterGateRefusingARecordedAdmissionTellsTheRecord(t *testing.T) {
	const input = `{"command":"ls"}`
	other := notifyRecordedCall{tool: "bash", rawInput: input, toolCallID: "call-1"}
	for _, c := range []struct {
		name               string
		record, runEnded   bool
		parallel           bool
		wantTold, wantText string
	}{
		{name: "a gate recorded the call", record: true, wantTold: "refused by a later gate", wantText: "refused by a later gate"},
		{name: "the run's end refused it", record: true, runEnded: true, wantTold: "could not stage", wantText: "could not stage"},
		{name: "no gate recorded it"},
		{name: "a parallel call under the same id recorded meanwhile", parallel: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sink := &resultRecordingStager{}
			o := newOrchestrationState(NewLogSession())
			o.setApprovalSink(sink)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			o.setRunContext(ctx)
			gates := []toolGate{
				{name: "recording", record: func(toolName, toolCallID, rawInput string, recorded *bool) (bool, string) {
					o.mu.Lock()
					defer o.mu.Unlock()
					if c.record {
						o.noteAdmissionRecord(recorded, RecordedSentinel, toolName, toolCallID, rawInput)
					}
					if c.parallel {
						// Another call's gate, in its own chain.
						o.noteAdmissionRecord(nil, RecordedSentinel, toolName, toolCallID, rawInput)
					}
					return false, ""
				}},
				{name: "refusing", check: func(toolName, toolCallID, _ string) (bool, string) {
					if c.runEnded {
						stop()
						o.mu.Lock()
						o.stageEndedWithRun("approval stage failed", toolName, toolCallID, context.Canceled)
						o.mu.Unlock()
						return true, "could not stage"
					}
					return true, "refused by a later gate"
				}},
			}
			if blocked, _ := runGateChain(o, gates, "bash", "call-1", input); !blocked {
				t.Fatal("the refusal was lost")
			}
			got := sink.refusals
			if c.wantTold == "" {
				if len(got) != 0 {
					t.Fatalf("record told %+v for a call no gate recorded", got)
				}
				if c.parallel && (o.admissionRecords[other] != 1 || len(o.notifyRecordedCalls) != 1) {
					t.Fatalf("the parallel call's record was undone: count %d, waiting %v", o.admissionRecords[other], o.notifyRecordedCalls)
				}
				return
			}
			want := "bash call-1 " + input + " " + c.wantText + " " + map[bool]string{true: "run-ended", false: "refused"}[c.runEnded]
			if len(got) != 1 || got[0] != want {
				t.Fatalf("record told %q, want [%s]", got, want)
			}
			if len(o.notifyRecordedCalls) != 0 || len(o.admissionRecords) != 0 {
				t.Fatalf("the undone admission is still pending: waiting %v, counts %v", o.notifyRecordedCalls, o.admissionRecords)
			}
			// The framing still takes the run's-end note for its answer.
			if c.runEnded && !o.takeStageEndedWithRun("call-1") {
				t.Error("the gate chain took the run's-end note the framing answers with")
			}
		})
	}
}

// TestEachRecordIsSettledByItsOwnCall (review of #2458): records are settled
// by the call that wrote them, named by its id, tool and input, through the
// framing. In one step two recorded calls with one tool and input run side
// by side (call-0 fails, call-1 succeeds); in the next, the provider reuses
// call-0 for another input, and the run ends while its gates run. Each of the
// first two records is told its own result, and the refusal reaches only the
// third. Before, the result hook could not tell the first two apart and told
// neither, and the stager, pairing by call id alone, rewrote the record of
// the call-0 that ran as not run.
func TestEachRecordIsSettledByItsOwnCall(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})
	const in1, in2 = `{"plan_id":"p1"}`, `{"plan_id":"p2"}`
	sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
	policy := NewInteractivePolicy(0, 0, sink, nil)
	call := func(ctx context.Context, p Policy, id, input string, execute func(context.Context) toolCallOutcome) fantasy.ToolResponse {
		t.Helper()
		resp, err := runGovernedToolCall(ctx, toolCallFraming{name: criticalRecordTool, policy: p, journal: &outcomeJournal{}, execute: execute},
			fantasy.ToolCall{ID: id, Name: criticalRecordTool, Input: input})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return resp
	}
	ctx := governedCallTestContext(t)
	// call-1 runs while call-0 runs, and returns first.
	call(ctx, policy, "call-0", in1, func(context.Context) toolCallOutcome {
		call(ctx, policy, "call-1", in1, func(context.Context) toolCallOutcome {
			return toolCallOutcome{resp: fantasy.NewTextResponse(`{"success":true}`)}
		})
		return toolCallOutcome{resp: fantasy.NewTextResponse(`{"success":false,"error":"HTTP 409"}`)}
	})
	stopCtx, stop := context.WithCancel(ctx)
	defer stop()
	resp := call(stopCtx, &stoppingPolicy{Policy: policy, stop: stop}, "call-0", in2, func(context.Context) toolCallOutcome {
		t.Fatal("a refused call ran")
		return toolCallOutcome{}
	})
	if resp.Content != NotRunRefusal || sink.stages != 3 {
		t.Fatalf("third call: %q, records %d; want it recorded, then not run", resp.Content, sink.stages)
	}
	wantResults := []string{
		criticalRecordTool + ` call-1 ` + in1 + ` ok {"success":true}`,
		criticalRecordTool + ` call-0 ` + in1 + ` failed {"success":false,"error":"HTTP 409"}`,
	}
	wantRefusals := []string{criticalRecordTool + " call-0 " + in2 + " " + NotRunRefusal + " run-ended"}
	if !slices.Equal(sink.results, wantResults) || !slices.Equal(sink.refusals, wantRefusals) {
		t.Fatalf("results %q, refusals %q; want %q and %q", sink.results, sink.refusals, wantResults, wantRefusals)
	}
}

// lastRoundStoppingPolicy refuses every finish; on the last enforcement round
// the run's end lands in its finish gate (as in a verifier stopped while it
// judged), which then refuses the finish.
type lastRoundStoppingPolicy struct {
	*roundsPolicy
	stop context.CancelFunc
}

func (p *lastRoundStoppingPolicy) CanFinish(round int) (bool, []string) {
	if round == maxEnforcementRounds-1 {
		p.stop()
	}
	return false, []string{"keep going"}
}

// TestAStopInTheLastRoundsFinishGateEndsTheRunCancelled: a Stop that lands
// in the last enforcement round's finish gate ends the run cancelled, as it
// does in any earlier round, not as a round-cap failure ("max enforcement
// rounds exceeded") the run did not reach.
func TestAStopInTheLastRoundsFinishGateEndsTheRunCancelled(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	res, err := Run(ctx, ModeScheduled, RunConfig{}, Deps{
		Input:  stubInput{system: "sys", user: "do the task", label: "last-round-stop"},
		Policy: &lastRoundStoppingPolicy{roundsPolicy: newRoundsPolicy(nil, maxEnforcementRounds+1), stop: stop},
		Model:  &mockModel{},
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("Run: cancelled=%v err=%v, want a cancelled run", res.Cancelled, err)
	}
}

// panicAfterPolicy panics in its own record (after the policy recorded the
// result), or in its gate chain after the policy's gates admitted the call.
type panicAfterPolicy struct {
	Policy
	inRecord, inGates bool
}

func (p *panicAfterPolicy) BeforeToolCall(name, id, input string) (bool, string) {
	blocked, msg := p.Policy.BeforeToolCall(name, id, input)
	if p.inGates {
		panic("a later gate panicked")
	}
	return blocked, msg
}

func (p *panicAfterPolicy) RecordToolResult(name, input, result string, ok bool) {
	p.Policy.RecordToolResult(name, input, result, ok)
	if p.inRecord {
		panic("the policy's record panicked")
	}
}

func (p *panicAfterPolicy) Unwrap() Policy { return p.Policy }

// A recorded call is settled once whatever panics around it. A panic in the
// policy's own record still hands the call's result to its record (left
// waiting, the record would say the action ran, and a later call under the
// same id, tool and input would take it). A panic in the gates after an
// earlier gate recorded the call came before the call ran: its record is told
// it was not run (NotRunCheckFailedRefusal), not handed the panic's "may have
// committed" text as an unknown outcome.
func TestARecordedCallIsSettledOnceWhateverPanicsAroundIt(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})
	const input = `{"plan_id":"p1"}`
	for _, tc := range []struct {
		name                   string
		inRecord, inGates      bool
		wantRan                bool
		wantResults, wantRefus []string
	}{
		{
			name: "in the policy's record", inRecord: true, wantRan: true,
			wantResults: []string{criticalRecordTool + " call-1 " + input + ` ok {"success":true}`},
		},
		{
			name: "in a gate after the record was written", inGates: true,
			wantRefus: []string{criticalRecordTool + " call-1 " + input + " " + NotRunCheckFailedRefusal + " refused"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
			inner := NewInteractivePolicy(0, 0, sink, nil)
			policy := &panicAfterPolicy{Policy: inner, inRecord: tc.inRecord, inGates: tc.inGates}
			ran := false
			tool := containTool(&policyGuardedTool{inner: echoTool{name: criticalRecordTool, ran: &ran, out: `{"success":true}`}, policy: policy},
				panicAttribution{runMode: "interactive"}, policy)
			resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "call-1", Name: criticalRecordTool, Input: input})
			if err != nil || !resp.IsError || !isContainedToolPanicText(resp.Content) {
				t.Fatalf("Run = (%+v, %v), want the contained panic", resp, err)
			}
			o, _ := policyOrchestration(policy)
			if ran != tc.wantRan || sink.stages != 1 || !slices.Equal(sink.results, tc.wantResults) || !slices.Equal(sink.refusals, tc.wantRefus) || len(o.notifyRecordedCalls) != 0 {
				t.Fatalf("ran=%v records=%d results=%q refusals=%q waiting=%v; want ran=%v, one record, %q, %q, none waiting",
					ran, sink.stages, sink.results, sink.refusals, o.notifyRecordedCalls, tc.wantRan, tc.wantResults, tc.wantRefus)
			}
		})
	}
}

// framedPanicTool runs the shared framing with an execute step that panics
// before it reaches the tool (as a wrapper's own pre-dispatch work would),
// after admittedCallRuns took the admission's record.
type framedPanicTool struct {
	name   string
	policy Policy
}

func (f framedPanicTool) Info() fantasy.ToolInfo {
	return fantasy.ToolInfo{Name: f.name, Parameters: map[string]any{"type": "object"}}
}
func (f framedPanicTool) ProviderOptions() fantasy.ProviderOptions     { return nil }
func (f framedPanicTool) SetProviderOptions(_ fantasy.ProviderOptions) {}
func (f framedPanicTool) Run(ctx context.Context, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return runGovernedToolCall(ctx, toolCallFraming{
		name:   f.name,
		policy: f.policy,
		execute: func(context.Context) toolCallOutcome {
			panic("pre-dispatch work panicked")
		},
	}, params)
}

// A wrapper's own work that panics after the call started (admittedCallRuns
// took the admission's record) and before it reached the tool: the call did
// nothing, so its record is told it was not run, and nothing is left waiting
// for a result.
func TestAPanicBeforeTheToolAfterTheCallStartedTellsItsRecordNotRun(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})
	const input = `{"plan_id":"p1"}`
	sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
	policy := NewInteractivePolicy(0, 0, sink, nil)
	tool := containTool(framedPanicTool{name: criticalRecordTool, policy: policy}, panicAttribution{runMode: "interactive"}, policy)
	resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "call-1", Name: criticalRecordTool, Input: input})
	if err != nil || !isContainedToolPanicText(resp.Content) {
		t.Fatalf("Run = (%+v, %v), want the contained panic", resp, err)
	}
	o, _ := policyOrchestration(policy)
	want := []string{criticalRecordTool + " call-1 " + input + " " + NotRunCheckFailedRefusal + " refused"}
	if !slices.Equal(sink.refusals, want) || len(sink.results) != 0 || len(o.notifyRecordedCalls) != 0 {
		t.Fatalf("refusals=%q results=%q waiting=%v; want %q, no result, none waiting", sink.refusals, sink.results, o.notifyRecordedCalls, want)
	}
}

// firstGatePanics panics before any of the policy's gates runs.
type firstGatePanics struct{ Policy }

func (p firstGatePanics) BeforeToolCall(string, string, string) (bool, string) {
	panic("the first gate panicked")
}
func (p firstGatePanics) Unwrap() Policy { return p.Policy }

// Two calls under one id, tool and input (a provider that reuses ids, a tool
// in parallel_safe_tools): A was recorded and is running; B panics in its
// first gate, before anything recorded it. B has no record to settle, so A's
// record is left waiting and is settled by A's own result, not told "not
// run" while A's action took effect.
func TestAPanicBeforeAnyRecordLeavesAnotherCallsRecordUnderTheSameKey(t *testing.T) {
	t.Cleanup(func() { ConfigureAgentPolicy(testFixturePolicy()) })
	ConfigureAgentPolicy(AgentPolicy{CriticalToolSuffixes: []string{"execute_plan"}})
	const input = `{"plan_id":"p1"}`
	sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
	inner := NewInteractivePolicy(0, 0, sink, nil)
	if blocked, msg := inner.BeforeToolCall(criticalRecordTool, "call-1", input); blocked {
		t.Fatalf("A refused: %s", msg)
	}
	if !admittedCallRuns(inner, criticalRecordTool, "call-1", input) {
		t.Fatal("A's admission wrote no record")
	}
	b := firstGatePanics{Policy: inner}
	ran := false
	tool := containTool(&policyGuardedTool{inner: echoTool{name: criticalRecordTool, ran: &ran, out: `{"success":true}`}, policy: b},
		panicAttribution{runMode: "interactive"}, b)
	if resp, _ := tool.Run(context.Background(), fantasy.ToolCall{ID: "call-1", Name: criticalRecordTool, Input: input}); ran || !isContainedToolPanicText(resp.Content) {
		t.Fatalf("B: ran=%v resp=%q, want the contained panic", ran, resp.Content)
	}
	recordPolicyToolResult(context.Background(), inner, criticalRecordTool, "call-1", input, `{"success":true}`, true)
	want := []string{criticalRecordTool + " call-1 " + input + ` ok {"success":true}`}
	if len(sink.refusals) != 0 || !slices.Equal(sink.results, want) {
		t.Fatalf("refusals=%q results=%q; want A's record settled by A's own result %q", sink.refusals, sink.results, want)
	}
}

// A recorded send whose later gate panics did nothing, and fleet knows it:
// its record says not run (the card reads "Not sent"), and the send guard
// agrees. The send held in flight is handed back, and the send is not kept as
// "may have been sent", so an identical retry goes through the gates afresh
// rather than being refused as one that may have gone out.
func TestARecordedSendWhoseGatePanickedIsNotHeldAsMaybeSent(t *testing.T) {
	sink := &resultRecordingStager{recordingStager: recordingStager{stageID: RecordedSentinel}}
	inner := NewInteractivePolicy(0, 0, sink, nil)
	policy := &panicAfterPolicy{Policy: inner, inGates: true}
	ran := false
	tool := containTool(&policyGuardedTool{inner: echoTool{name: inflightEmailTool, ran: &ran, out: emailAccepted}, policy: policy},
		panicAttribution{runMode: "interactive"}, policy)
	resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "call-1", Name: inflightEmailTool, Input: inflightEmailInput})
	if err != nil || ran || !isContainedToolPanicText(resp.Content) {
		t.Fatalf("Run = (%q, %v), ran=%v; want the contained panic, nothing sent", resp.Content, err, ran)
	}
	want := []string{inflightEmailTool + " call-1 " + inflightEmailInput + " " + NotRunCheckFailedRefusal + " refused"}
	if !slices.Equal(sink.refusals, want) || len(sink.results) != 0 {
		t.Fatalf("refusals=%q results=%q; want %q", sink.refusals, sink.results, want)
	}
	o, _ := policyOrchestration(policy)
	o.mu.Lock()
	inFlight, maybeSent, summaryMaybeSent := len(o.inFlightEmailFingerprints), len(o.maybeSentEmailFingerprints), o.summaryEmailMaybeSent
	o.mu.Unlock()
	if inFlight != 0 || maybeSent != 0 || summaryMaybeSent {
		t.Fatalf("in flight %d, may have been sent %d, summary may have been sent %v; want none", inFlight, maybeSent, summaryMaybeSent)
	}
	if blocked, msg := inner.BeforeToolCall(inflightEmailTool, "call-2", inflightEmailInput); blocked {
		t.Fatalf("an identical retry was refused: %s", msg)
	}
}
