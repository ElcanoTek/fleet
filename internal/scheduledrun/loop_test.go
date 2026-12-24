package scheduledrun

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/scorers"
)

// ── pure exit-condition helpers ──

func TestEvalRegexExit(t *testing.T) {
	if ok, res := evalRegexExit(t.Context(), "DONE", "all DONE here"); !ok || res != "regex:matched" {
		t.Errorf("match: ok=%v res=%q", ok, res)
	}
	if ok, res := evalRegexExit(t.Context(), "DONE", "still working"); ok || res != "regex:no_match" {
		t.Errorf("no-match: ok=%v res=%q", ok, res)
	}
	if ok, res := evalRegexExit(t.Context(), "(", "anything"); ok || res != "regex:invalid" {
		t.Errorf("invalid pattern should not match: ok=%v res=%q", ok, res)
	}
}

func TestFirstWordIsYes(t *testing.T) {
	for _, s := range []string{"YES", "yes", "  Yes, it does", "**YES**", "`yes`", "> YES\nbecause"} {
		if !scorers.FirstWordIsYes(s) {
			t.Errorf("firstWordIsYes(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"NO", "no", "", "maybe", "not yes"} {
		if scorers.FirstWordIsYes(s) {
			t.Errorf("firstWordIsYes(%q) = true, want false", s)
		}
	}
}

func TestLastAssistantMessage(t *testing.T) {
	if got := scorers.LastAssistantMessage(nil); got != "" {
		t.Errorf("nil session = %q, want empty", got)
	}
	s := &models.LogSession{Messages: []models.LogMessage{
		{Role: "user", Content: "do it"},
		{Role: "assistant", Content: "first"},
		{Role: "user", Content: "again"},
		{Role: "assistant", Content: "final answer"},
	}}
	if got := scorers.LastAssistantMessage(s); got != "final answer" {
		t.Errorf("last assistant = %q, want %q", got, "final answer")
	}
	noAsst := &models.LogSession{Messages: []models.LogMessage{{Role: "user", Content: "x"}}}
	if got := scorers.LastAssistantMessage(noAsst); got != "" {
		t.Errorf("no assistant = %q, want empty", got)
	}
}

// ── runLoop control ──

type workerOutcome struct {
	session *models.LogSession
	passed  bool
	result  string
	err     error
}

// fakeWorker scripts per-call outcomes (clamping to the last for a "never
// passes" run) and records the extraPrompt fed to each call. Its clock advances
// only when the test's worker closure advances it.
type fakeWorker struct {
	outcomes []workerOutcome
	calls    int
	gotExtra []string
	onCall   func() // optional side effect (e.g. advance a clock)
}

func (f *fakeWorker) run(_ context.Context, extra string) (*models.LogSession, bool, string, error) {
	f.gotExtra = append(f.gotExtra, extra)
	idx := f.calls
	if idx >= len(f.outcomes) {
		idx = len(f.outcomes) - 1
	}
	f.calls++
	if f.onCall != nil {
		f.onCall()
	}
	o := f.outcomes[idx]
	return o.session, o.passed, o.result, o.err
}

// capturing recorder copies each iteration (the loop mutates the pointer across
// running→final, so a snapshot per record() is required).
func capturingRecorder() (func(*models.TaskIteration), *[]models.TaskIteration) {
	var got []models.TaskIteration
	return func(it *models.TaskIteration) { got = append(got, *it) }, &got
}

func sessionWith(text string, cost float64) *models.LogSession {
	return &models.LogSession{
		Cost:     cost,
		Messages: []models.LogMessage{{Role: "assistant", Content: text}},
	}
}

func fixedClock() func() time.Time {
	t := time.Unix(1_700_000_000, 0).UTC()
	return func() time.Time { return t }
}

func countStatus(its []models.TaskIteration, status string) int {
	n := 0
	for _, it := range its {
		if it.Status == status {
			n++
		}
	}
	return n
}

func TestRunLoop_PassesOnSecondIteration(t *testing.T) {
	w := &fakeWorker{outcomes: []workerOutcome{
		{session: sessionWith("attempt one", 0.1), passed: false, result: "regex:no_match"},
		{session: sessionWith("attempt two", 0.1), passed: true, result: "regex:matched"},
	}}
	rec, got := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 5, ExitCondition: "regex:matched"}

	session, err := runLoop(context.Background(), lc, uuid.New(), fixedClock(), w.run, rec)
	if err != nil {
		t.Fatalf("expected pass, got err: %v", err)
	}
	if session == nil || scorers.LastAssistantMessage(session) != "attempt two" {
		t.Errorf("expected the passing session returned, got %v", session)
	}
	if w.calls != 2 {
		t.Fatalf("worker calls = %d, want 2", w.calls)
	}
	// The first iteration's last assistant message is fed forward to the second.
	if w.gotExtra[0] != "" {
		t.Errorf("first iteration extraPrompt = %q, want empty", w.gotExtra[0])
	}
	if w.gotExtra[1] != "attempt one" {
		t.Errorf("second iteration extraPrompt = %q, want %q (prior output fed forward)", w.gotExtra[1], "attempt one")
	}
	if countStatus(*got, models.IterationStatusPassed) != 1 {
		t.Errorf("want exactly one passed iteration, got records %+v", *got)
	}
}

func TestRunLoop_ExhaustsWithoutPassing(t *testing.T) {
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("nope", 0), passed: false, result: "regex:no_match"}}}
	rec, _ := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 3, ExitCondition: "regex:DONE"}

	_, err := runLoop(context.Background(), lc, uuid.New(), fixedClock(), w.run, rec)
	if err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("expected exhaustion error, got %v", err)
	}
	if w.calls != 3 {
		t.Errorf("worker calls = %d, want 3", w.calls)
	}
}

func TestRunLoop_DefaultMaxIterations(t *testing.T) {
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("x", 0), passed: false, result: "no"}}}
	rec, _ := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 0, ExitCondition: "regex:DONE"} // 0 → default

	_, _ = runLoop(context.Background(), lc, uuid.New(), fixedClock(), w.run, rec)
	if w.calls != models.DefaultLoopMaxIterations {
		t.Errorf("worker calls = %d, want default %d", w.calls, models.DefaultLoopMaxIterations)
	}
}

func TestRunLoop_CostCeiling(t *testing.T) {
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("x", 0.6), passed: false, result: "no"}}}
	rec, got := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 10, ExitCondition: "regex:DONE", MaxCostUSD: 1.0}

	_, err := runLoop(context.Background(), lc, uuid.New(), fixedClock(), w.run, rec)
	if err == nil || !strings.Contains(err.Error(), "cost ceiling") {
		t.Fatalf("expected cost-ceiling error, got %v", err)
	}
	// iter1 (accum 0 → 0.6), iter2 (0.6 → 1.2), then iter3 aborts (1.2 ≥ 1.0).
	if w.calls != 2 {
		t.Errorf("worker calls = %d, want 2 before the ceiling aborts", w.calls)
	}
	if countStatus(*got, models.IterationStatusStopped) != 1 {
		t.Errorf("want one stopped record, got %+v", *got)
	}
}

func TestRunLoop_TimeBudget(t *testing.T) {
	clk := time.Unix(1_700_000_000, 0).UTC()
	now := func() time.Time { return clk }
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("x", 0), passed: false, result: "no"}}}
	// Each worker call burns 6s; with a 10s budget the loop runs twice, then the
	// pre-iteration deadline check aborts the third.
	w.onCall = func() { clk = clk.Add(6 * time.Second) }
	rec, got := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 10, ExitCondition: "regex:DONE", TimeBudgetSeconds: 10}

	_, err := runLoop(context.Background(), lc, uuid.New(), now, w.run, rec)
	if err == nil || !strings.Contains(err.Error(), "time budget") {
		t.Fatalf("expected time-budget error, got %v", err)
	}
	if w.calls != 2 {
		t.Errorf("worker calls = %d, want 2 before the deadline aborts", w.calls)
	}
	if countStatus(*got, models.IterationStatusStopped) != 1 {
		t.Errorf("want one stopped record, got %+v", *got)
	}
}

func TestRunLoop_WorkerErrorPropagates(t *testing.T) {
	boom := errors.New("model exploded")
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("partial", 0), err: boom}}}
	rec, got := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 5, ExitCondition: "regex:DONE"}

	_, err := runLoop(context.Background(), lc, uuid.New(), fixedClock(), w.run, rec)
	if !errors.Is(err, boom) {
		t.Fatalf("worker error should propagate, got %v", err)
	}
	if w.calls != 1 {
		t.Errorf("worker calls = %d, want 1 (error stops the loop)", w.calls)
	}
	if countStatus(*got, models.IterationStatusFailed) < 1 {
		t.Errorf("the errored iteration should be recorded failed, got %+v", *got)
	}
}

func TestRunLoop_CancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &fakeWorker{outcomes: []workerOutcome{{session: sessionWith("x", 0), passed: true, result: "ok"}}}
	rec, _ := capturingRecorder()
	lc := &models.LoopConfig{MaxIterations: 5, ExitCondition: "regex:DONE"}

	_, err := runLoop(ctx, lc, uuid.New(), fixedClock(), w.run, rec)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if w.calls != 0 {
		t.Errorf("worker should not run on a cancelled context, got %d calls", w.calls)
	}
}

// TestSinglePassIteration pins the telemetry row a NON-looped run records
// (Runner.Run, the common task shape): iteration 1, passed/failed by the
// worker's error, the session's spend carried, and a nil session (a sandbox
// that never started) still counted at zero spend. task_iterations is the only
// task-side ledger the usage read model and budget enforcer aggregate, so a
// plain task that wrote no row accrued $0 against every budget.
func TestSinglePassIteration(t *testing.T) {
	taskID, owner := uuid.New(), uuid.New()
	key, model := "key-1", "model-a"
	task := &models.Task{ID: taskID, CreatedBy: &owner, CreatedByKeyID: &key, Model: &model}
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Second)
	sess := &models.LogSession{ID: "s-1", Cost: 0.42, PromptTokens: 1200, CompletionTokens: 300, ReasoningTokens: 250}

	ok := singlePassIteration(task, start, end, sess, nil)
	if ok.TaskID != taskID || ok.IterationNumber != 1 || ok.Status != models.IterationStatusPassed {
		t.Fatalf("passed row = %+v", ok)
	}
	// The runner's copy of the attribution travels with the row, for a task
	// row that is gone by the time it is written.
	if ok.CreatedBy != &owner || ok.CreatedByKeyID != &key || ok.Model != &model {
		t.Fatalf("attribution not carried: %v %v %v", ok.CreatedBy, ok.CreatedByKeyID, ok.Model)
	}
	if ok.WorkerSessionID != "s-1" || ok.CostUSD != 0.42 || ok.PromptTokens != 1200 || ok.CompletionTokens != 300 || ok.ReasoningTokens != 250 {
		t.Fatalf("spend not carried: %+v", ok)
	}
	if !ok.StartedAt.Equal(start) || ok.CompletedAt == nil || !ok.CompletedAt.Equal(end) {
		t.Fatalf("timestamps: started=%v completed=%v", ok.StartedAt, ok.CompletedAt)
	}

	failed := singlePassIteration(task, start, end, sess, errors.New("boom"))
	if failed.Status != models.IterationStatusFailed || failed.CostUSD != 0.42 {
		t.Fatalf("failed row = %+v (spend must still count — it was spent)", failed)
	}

	none := singlePassIteration(task, start, end, nil, errors.New("sandbox never started"))
	if none.Status != models.IterationStatusFailed || none.CostUSD != 0 || none.WorkerSessionID != "" {
		t.Fatalf("nil-session row = %+v", none)
	}
	if none.CreatedBy != &owner {
		t.Fatalf("nil-session row lost the attribution: %+v", none)
	}
}

// TestWithTaskAttribution: the looped run's record closure stamps every
// iteration it records with the runner's copy of the task's attribution.
func TestWithTaskAttribution(t *testing.T) {
	owner := uuid.New()
	key, model := "key-2", "model-b"
	task := &models.Task{ID: uuid.New(), CreatedBy: &owner, CreatedByKeyID: &key, Model: &model}
	it := withTaskAttribution(&models.TaskIteration{TaskID: task.ID, IterationNumber: 3}, task)
	if it.CreatedBy != &owner || it.CreatedByKeyID != &key || it.Model != &model || it.IterationNumber != 3 {
		t.Fatalf("withTaskAttribution = %+v", it)
	}
	keyless := withTaskAttribution(&models.TaskIteration{}, &models.Task{ID: uuid.New()})
	if keyless.CreatedBy != nil || keyless.CreatedByKeyID != nil || keyless.Model != nil {
		t.Fatalf("a task without attribution must stamp none: %+v", keyless)
	}
}

// TestIterationsCarryTheModelARunFellBackTo (F-209): the model a worker pass
// fell back to (session.FallbackModel) reaches the iteration row the run
// records, single-pass and looped alike, so its spend is filed under the
// model that billed it rather than the task's own. A pass that did not fall
// back names none, and its row keeps the task's model.
func TestIterationsCarryTheModelARunFellBackTo(t *testing.T) {
	const paidFallback = "anthropic/claude-opus-4.8"
	free := "meta-llama/llama-4-maverick:free"
	task := &models.Task{ID: uuid.New(), Model: &free}
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

	fell := &models.LogSession{ID: "s-1", Cost: 1.5, FallbackModel: paidFallback}
	if it := singlePassIteration(task, start, start, fell, nil); it.FallbackModel != paidFallback || it.Model != &free {
		t.Fatalf("single-pass row fallback = %q, model = %v; want %q and the task's model", it.FallbackModel, it.Model, paidFallback)
	}
	if it := singlePassIteration(task, start, start, sessionWith("x", 1), nil); it.FallbackModel != "" {
		t.Fatalf("a run on its own model recorded fallback %q", it.FallbackModel)
	}

	fellLoop := sessionWith("not yet", 1.5)
	fellLoop.FallbackModel = paidFallback
	w := &fakeWorker{outcomes: []workerOutcome{
		{session: fellLoop, passed: false, result: "regex:no_match"},
		{session: sessionWith("DONE", 0), passed: true, result: "regex:matched"},
	}}
	rec, got := capturingRecorder()
	if _, err := runLoop(t.Context(), &models.LoopConfig{MaxIterations: 3, ExitCondition: "regex:DONE"}, task.ID, fixedClock(), w.run, rec); err != nil {
		t.Fatalf("runLoop: %v", err)
	}
	final := map[int]models.TaskIteration{}
	for _, it := range *got {
		final[it.IterationNumber] = it
	}
	if final[1].FallbackModel != paidFallback || final[1].CostUSD != 1.5 {
		t.Errorf("iteration 1 final row = %+v, want the fallback %q with its spend", final[1], paidFallback)
	}
	if final[2].FallbackModel != "" {
		t.Errorf("iteration 2 ran on the task's model but recorded fallback %q", final[2].FallbackModel)
	}
}
