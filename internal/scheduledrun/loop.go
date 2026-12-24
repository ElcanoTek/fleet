package scheduledrun

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/scorers"
)

// Iterative verification loops (#179). A task with a LoopConfig runs its worker
// agent to completion, evaluates an exit condition, and — if it fails and
// budget remains — re-runs the worker with the prior output fed forward, up to
// MaxIterations. Each iteration is the SAME governed worker pass an ordinary
// scheduled task uses (runWorker → agentcore.Run); the loop only adds the
// verify/retry control around it, so "governance is one core" holds per cycle.

const (
	// shellExitTimeout bounds a shell: exit-condition command.
	shellExitTimeout = 2 * time.Minute
	// llmExitTimeout bounds an llm: verifier model call.
	llmExitTimeout = 2 * time.Minute
)

// workerFunc runs one worker pass with the prior iteration's output fed forward,
// returning the session, whether the exit condition passed, its result label,
// and any run error. runWithLoop binds it to r.runWorker; tests substitute a fake.
type workerFunc func(ctx context.Context, extraPrompt string) (*models.LogSession, bool, string, error)

// runWithLoop drives the worker+verify loop for a task whose LoopConfig is set,
// binding the live worker + telemetry sink to the testable runLoop core.
func (r *Runner) runWithLoop(ctx context.Context, task *models.Task, wt *runWorktree) (*models.LogSession, error) {
	worker := func(c context.Context, extra string) (*models.LogSession, bool, string, error) {
		return r.runWorker(c, task, extra, task.LoopConfig, wt)
	}
	return runLoop(ctx, task.LoopConfig, task.ID, time.Now, worker, func(it *models.TaskIteration) {
		r.recordIteration(ctx, withTaskAttribution(it, task))
	})
}

// withTaskAttribution stamps the runner's copy of the task's creator, key and
// model on an iteration and returns it. db.AddTaskIteration records them only
// when the task row is already gone at the first write (a task stopped and
// deleted while its last run finishes); otherwise the row's own values win.
func withTaskAttribution(it *models.TaskIteration, task *models.Task) *models.TaskIteration {
	it.CreatedBy, it.CreatedByKeyID, it.Model = task.CreatedBy, task.CreatedByKeyID, task.Model
	return it
}

// runLoop is the loop control, decoupled from model/sandbox setup so it is
// unit-testable with a fake worker + clock. It returns the last session and nil
// on a passing exit, or the last session and an error when the loop is
// exhausted, cancelled, or hits the time / cost ceiling. Telemetry is recorded
// best-effort via `record` (never fails the run).
func runLoop(
	ctx context.Context,
	lc *models.LoopConfig,
	taskID uuid.UUID,
	now func() time.Time,
	worker workerFunc,
	record func(*models.TaskIteration),
) (*models.LogSession, error) {
	maxIter := lc.MaxIterations
	if maxIter <= 0 {
		maxIter = models.DefaultLoopMaxIterations
	}
	var deadline time.Time
	if lc.TimeBudgetSeconds > 0 {
		deadline = now().Add(time.Duration(lc.TimeBudgetSeconds) * time.Second)
	}

	stopped := func(n int, reason string) {
		t := now().UTC()
		record(&models.TaskIteration{
			TaskID: taskID, IterationNumber: n, StartedAt: t, CompletedAt: &t,
			Status: models.IterationStatusStopped, ExitConditionResult: reason,
		})
	}

	var (
		lastSession *models.LogSession
		priorOutput string
		accumCost   float64
	)
	for i := 1; i <= maxIter; i++ {
		// Cancellation (Stop / shutdown / deadline) aborts the loop; the partial
		// transcript so far is returned with the cancellation error.
		if ctx.Err() != nil {
			return lastSession, ctx.Err()
		}
		// Time budget + cost ceiling are checked BEFORE starting an iteration, so
		// already-accrued cost from a crashed/partial iteration still counts
		// (mirrors the per-run ceiling, applied across runs).
		if !deadline.IsZero() && now().After(deadline) {
			stopped(i, "time_budget_exceeded")
			return lastSession, fmt.Errorf("loop time budget (%ds) exceeded after %s", lc.TimeBudgetSeconds, plural.Count(i-1, "iteration", "iterations"))
		}
		if lc.MaxCostUSD > 0 && accumCost >= lc.MaxCostUSD {
			stopped(i, "cost_ceiling_exceeded")
			return lastSession, fmt.Errorf("loop cost ceiling (%.4f credits) reached after %s (%.4f credits accrued)", lc.MaxCostUSD, plural.Count(i-1, "iteration", "iterations"), accumCost)
		}

		it := &models.TaskIteration{
			TaskID:          taskID,
			IterationNumber: i,
			StartedAt:       now().UTC(),
			Status:          models.IterationStatusRunning,
		}
		record(it)

		session, passed, result, err := worker(ctx, priorOutput)
		lastSession = session
		t := now().UTC()
		it.CompletedAt = &t
		it.ExitConditionResult = result
		if session != nil {
			it.WorkerSessionID = session.Title
			it.CostUSD = session.Cost
			it.PromptTokens = int64(session.PromptTokens)
			it.CompletionTokens = int64(session.CompletionTokens)
			it.ReasoningTokens = int64(session.ReasoningTokens)
			it.FallbackModel = session.FallbackModel
			accumCost += session.Cost
		}

		if err != nil {
			it.Status = models.IterationStatusFailed
			if it.ExitConditionResult == "" {
				it.ExitConditionResult = "worker_error"
			}
			record(it)
			return session, err
		}
		if passed {
			it.Status = models.IterationStatusPassed
			record(it)
			logging.From(ctx).Info("scheduled loop task: passed on iteration", "task_id", taskID, "iteration", i, "max_iter", maxIter, "result", result)
			return session, nil
		}
		it.Status = models.IterationStatusFailed
		record(it)
		priorOutput = scorers.LastAssistantMessage(session)
		logging.From(ctx).Warn("scheduled loop task: iteration did not pass; retrying", "task_id", taskID, "iteration", i, "max_iter", maxIter, "result", result)
	}
	return lastSession, fmt.Errorf("loop exhausted %s without passing exit condition %q", plural.Count(maxIter, "iteration", "iterations"), lc.ExitCondition)
}

// recordIteration upserts a telemetry row best-effort. It uses a cancel-detached
// context so the row still persists when the loop is being torn down by a
// cancellation. nil iterationStore = telemetry disabled.
func (r *Runner) recordIteration(ctx context.Context, it *models.TaskIteration) {
	if r.iterationStore == nil {
		return
	}
	if err := r.iterationStore.AddTaskIteration(context.WithoutCancel(ctx), it); err != nil {
		logging.From(ctx).Error("scheduled loop: failed to record iteration", "iteration", it.IterationNumber, "task_id", it.TaskID, "err", err)
	}
}

// evaluateExitCondition decides whether an iteration passed. The shell: form
// runs in the live worker sandbox; regex: matches the worker's last assistant
// message; llm asks the verifier model a YES/NO. The returned label is recorded
// as the iteration's exit_condition_result.
func (r *Runner) evaluateExitCondition(ctx context.Context, lc *models.LoopConfig, sb *sandbox.Sandbox, session *models.LogSession, fallback fantasy.LanguageModel) (bool, string) {
	cond := strings.TrimSpace(lc.ExitCondition)
	switch {
	case strings.HasPrefix(cond, "shell:"):
		return r.evalShellExit(ctx, sb, strings.TrimSpace(strings.TrimPrefix(cond, "shell:")))
	case strings.HasPrefix(cond, "regex:"):
		return evalRegexExit(ctx, strings.TrimPrefix(cond, "regex:"), scorers.LastAssistantMessage(session))
	case cond == "llm":
		return r.evalLLMExit(ctx, lc, session, fallback)
	default:
		logging.From(ctx).Warn("scheduled loop: unknown exit_condition; treating as not-passed", "condition", cond)
		return false, "unknown_exit_condition"
	}
}

// evalShellExit / evalRegexExit delegate to the shared internal/scorers
// implementations (#502 extracted them for the eval harness ADR-0111 later
// removed). The nil-sandbox guard stays HERE: a typed
// nil *sandbox.Sandbox inside the scorers.BashRunner interface would defeat a
// nil check on the other side.
func (r *Runner) evalShellExit(ctx context.Context, sb *sandbox.Sandbox, cmd string) (bool, string) {
	if sb == nil {
		return false, "shell:no_sandbox"
	}
	return scorers.Shell(ctx, sb, cmd, shellExitTimeout)
}

func evalRegexExit(ctx context.Context, pattern, text string) (bool, string) {
	return scorers.Regex(ctx, pattern, text)
}

func (r *Runner) evalLLMExit(ctx context.Context, lc *models.LoopConfig, session *models.LogSession, fallback fantasy.LanguageModel) (bool, string) {
	verifier := fallback
	if slug := strings.TrimSpace(lc.VerifierModel); slug != "" {
		if m, err := r.mgr.Resolve(ctx, slug); err == nil {
			verifier = m
		} else {
			logging.From(ctx).Warn("scheduled loop: verifier model unresolved; using fallback", "slug", slug, "err", err)
		}
	}
	if verifier == nil {
		return false, "llm:no_model"
	}
	prompt := strings.TrimSpace(lc.VerifierPrompt)
	if prompt == "" {
		prompt = "Did the worker complete the task successfully?"
	}
	user := fmt.Sprintf("%s\n\n---\nWorker's final output:\n%s", prompt, scorers.LastAssistantMessage(session))

	// The verifier is a single bounded YES/NO call per iteration. Its spend is NOT
	// metered into the iteration cost / the across-iteration MaxCostUSD ceiling —
	// matching #179's accounting model, which is the (dominant) worker
	// session.Cost; the full worker pass (the cost that matters) is always
	// counted. It is however no longer invisible (#1118): the call is recorded
	// in the worker session's labeled aux-usage ledger below, so the spend
	// persists with the transcript without changing the ceiling semantics.
	vctx, cancel := context.WithTimeout(ctx, llmExitTimeout)
	defer cancel()
	verifyAgent := fantasy.NewAgent(
		verifier,
		fantasy.WithSystemPrompt(
			"You are a strict verifier judging whether a worker agent satisfied a requirement. "+
				"Reply with a single word: YES if it is satisfied, otherwise NO."),
		fantasy.WithPrepareStep(agentcore.PromptCachingStep(verifier.Model(), agentcore.WithStablePrefixOnly())),
	)
	out, err := verifyAgent.Generate(vctx, fantasy.AgentCall{
		Messages:        []fantasy.Message{fantasy.NewUserMessage(user)},
		ProviderOptions: agentcore.RoutingProviderOptions(verifier.Model()),
	})
	if err != nil {
		logging.From(ctx).Error("scheduled loop: llm verifier call failed", "err", err)
		return false, "llm:error"
	}
	recordLoopVerifierUsage(ctx, session, verifier.Model(), out)
	if scorers.FirstWordIsYes(out.Response.Content.Text()) {
		return true, "llm:YES"
	}
	return false, "llm:NO"
}

// recordLoopVerifierUsage records the llm exit-condition verifier's spend into
// the worker session's labeled aux-usage ledger (#1118). The session is the
// run's persisted record (the runner submits it after the loop), so the record
// travels with the transcript; a nil session (defensive) still leaves the log
// line. Pricing rides agentcore's shared policy so a per-model override (#297)
// applies here too.
func recordLoopVerifierUsage(ctx context.Context, session *models.LogSession, modelSlug string, out *fantasy.AgentResult) {
	rec := agentcore.NewAuxUsageRecord(agentcore.AuxUsageLoopExitVerifier, modelSlug, out)
	logging.From(ctx).Info("aux model call", "label", rec.Label, "model", rec.Model, "prompt_tokens", rec.PromptTokens, "completion_tokens", rec.CompletionTokens, "cost_usd", fmt.Sprintf("%.4f", rec.CostUSD))
	if session == nil {
		return
	}
	session.AuxUsage = append(session.AuxUsage, models.AuxUsageRecord{
		Label:            rec.Label,
		Model:            rec.Model,
		PromptTokens:     rec.PromptTokens,
		CompletionTokens: rec.CompletionTokens,
		CostUSD:          rec.CostUSD,
	})
}
