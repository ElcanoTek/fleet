package agentcore

import (
	"context"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/guardrail"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// afterRunSettleBudget is how long a tool call's settle passes may run, all of
// them together, once its run has ended. It is counted from the later of the
// run's end and the call's first settle pass, so a call that returns long
// after a Stop still gets all of it. It is twice the detector's time limit
// (guardrail.CheckTimeout): the result's own screen can take its full limit,
// and the post_tool_use hooks, the fragment's screen and the artifact staging
// still get as long again. It bounds the settling a run that ends adds for
// each call in flight (calls of one step settle in parallel), a task
// force-cancelled at shutdown included, which leaves room inside the 30 s past
// the drain grace that fleet asks systemd for (stopNotifyPayload). A var so
// tests can shorten it.
var afterRunSettleBudget = 2 * guardrail.CheckTimeout

// settleContext returns the context a pass that settles a tool call's result
// runs on, and a release the pass defers. It keeps ctx's values (the logger,
// the dispatch's span, panic phase and output-governance state, the artifact
// stager, the round's sink) but not its cancellation or deadline. Once the
// call's run has ended, it ends afterRunSettleBudget later; inside the call's
// settle scope (withSettleScope, which every registered tool call opens) that
// budget is one for all of the call's passes. It also records the run with the
// sandbox (sandbox.WithRunContext). Outside a scope (a result governed outside
// the loop, an ingress hook's fragment) ctx stands for the run, and the budget
// is the pass's own.
//
// Why. A call that has started when its run ends (a Stop, a time limit, a lost
// lease, a shutdown, a scheduled run's own park) is not interrupted:
// refuseAfterRunEnded refuses only the calls that have not started. It ends as
// its own code allows, and an in-process tool finishes its work. Its result is
// then kept like any other, in the turn's history, the session log, the stream
// and the turn journal, and in chat the next turn's model reads it. The passes
// that settle that result used to run on the run's context, and those that
// call out failed on it once the run had ended:
//
//   - The workspace guardrail's detector (screenToolOutput) failed, so in
//     block mode the result became the block notice with is_err set. A write
//     that had completed then read as failed everywhere at once: the policy
//     recorded a failure (a critical write stayed undischarged, a send_email
//     that went out was not recorded as sent), the journal stored the notice,
//     and the next turn's model could retry a call that had already acted. A
//     failed call lost its own error the same way, including the "(not sent)"
//     an MCP error carries for the model and the send_email accounting.
//   - post_tool_use hooks (hookEngine.postToolUse) did not run, because the
//     sandbox exec failed at once, so a hook that audits every call missed
//     one that ran, and its hook.decision event read as a timeout.
//   - The model-output boundary could not stage an over-limit result as a
//     workspace artifact (stageModelOutputArtifact), so the envelope told the
//     model to re-run the tool, repeating whatever it did, instead of naming
//     the file that holds its full output.
//
// The other steps after a call do not depend on the context's lifetime:
// secret and PII redaction run in-process, the policy record and the span's
// end take no context, and the tool.result frame and the chat's tool_call_log
// carry whatever result they are given. The turn journal's outcome write is
// detached too, but on a bound of its own, not this one (journalToolOutcome).
//
// Always, not only once the run has ended: the run can end while a pass runs
// (a Stop during the detector's check), and the result must not depend on
// when it lands.
//
// How long. On a live run each pass keeps the bound it has always had: the
// detector's guardrailCheckTimeout, each post_tool_use hook's timeout plus
// hookTimeoutGrace (the hooks run one after another), and, for artifact
// staging, the run's own lifetime (each sandbox file op has its own limit).
// Once the run has ended, whatever of a call's settling is left shares
// afterRunSettleBudget, so a run that ends, at shutdown too, waits at most
// that long for each call in flight on top of the call itself. The run
// already waits for the call: fantasy returns only once every call of the
// step has its result.
//
// Nothing new for a run that is over. A Stop that kills any command running
// in the run's sandbox (the call's own bash, run_python or file op, or another
// call's or hook's) poisons the sandbox (#796) for every call still settling.
// On the run's context a poisoned sandbox starts no replacement container,
// and a detached context alone would let it start one. sandbox.WithRunContext
// tells it the run has ended, so a post_tool_use hook or a staging then fails
// at once (ErrPoisoned): the hook reads as an exec error, and the envelope
// has no artifact.
//
// What it does not change. Every result is still screened, and a detector that
// fails on its own (an error, or its time limit) still blocks the text in block
// mode and lets it through in observe mode: only the run's end is no longer
// read as a detector failure. The gates before a call (pre_tool_use, the
// policy, the journal intent) still run on the run's context, and a call whose
// run ends before or while they run is not run (runGovernedToolCall).
func settleContext(ctx context.Context) (context.Context, func()) {
	if s, ok := ctx.Value(settleScopeKey{}).(*settleScope); ok && s != nil {
		if done := s.started(); done != nil {
			return newSettleContext(ctx, s.run, done)
		}
	}
	done, stop := newSettleDeadline(ctx)
	sctx, release := newSettleContext(ctx, ctx, done)
	return sctx, func() {
		release()
		stop()
	}
}

// settleScope is one tool call's settle scope (withSettleScope). run is the
// call's context as the framing got it: the run's, or one that ends with it.
// done ends afterRunSettleBudget after run ends, counted from the call's first
// settle pass, and every pass's context ends with it (settleContext).
type settleScope struct {
	run context.Context

	mu     sync.Mutex
	done   context.Context
	stop   func()
	closed bool
}

type settleScopeKey struct{}

// withSettleScope opens a tool call's settle scope, or keeps the one ctx
// already carries: the outer model-output boundary opens it, and the framing
// inside it, a deferred MCP call's inner framing included, finds it. The
// returned close ends the scope when the call returns; it does nothing for a
// scope that was already open.
func withSettleScope(ctx context.Context) (context.Context, func()) {
	if s, ok := ctx.Value(settleScopeKey{}).(*settleScope); ok && s != nil {
		return ctx, func() {}
	}
	s := &settleScope{run: ctx}
	return context.WithValue(ctx, settleScopeKey{}, s), s.close
}

// started returns the scope's done context, starting it on the first settle
// pass: a call settles once it has returned, so the budget never starts
// before that. Nil once the scope is closed.
func (s *settleScope) started() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if s.done == nil {
		s.done, s.stop = newSettleDeadline(s.run)
	}
	return s.done
}

func (s *settleScope) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.stop != nil {
		s.stop()
	}
}

// newSettleDeadline returns a context that ends afterRunSettleBudget after
// run ends, or at once if stop is called first. It keeps run's values, so
// logging and trace correlation carry over. The budget is read here, once, so
// a test that shortens it cannot race the goroutine that waits it out.
func newSettleDeadline(run context.Context) (context.Context, func()) {
	budget := afterRunSettleBudget
	done, cancel := context.WithCancel(context.WithoutCancel(run))
	stopAfter := context.AfterFunc(run, func() {
		t := time.NewTimer(budget)
		defer t.Stop()
		select {
		case <-t.C:
			cancel()
		case <-done.Done():
		}
	})
	return done, func() {
		stopAfter()
		cancel()
	}
}

// newSettleContext is one settle pass's context: ctx's values without its
// cancellation, run recorded for the sandbox (sandbox.WithRunContext), ending
// when done does.
func newSettleContext(ctx, run, done context.Context) (context.Context, func()) {
	sctx, cancel := context.WithCancel(sandbox.WithRunContext(context.WithoutCancel(ctx), run))
	if done.Err() != nil {
		cancel()
		return sctx, cancel
	}
	stop := context.AfterFunc(done, cancel)
	return sctx, func() {
		stop()
		cancel()
	}
}
