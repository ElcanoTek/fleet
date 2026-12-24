package agentcore

import (
	"context"
	"sync/atomic"

	"charm.land/fantasy"
)

// "Finish with what you have" (docs/LIVE-TURN-BAR.md): the person watching a
// run asks it to stop gathering and answer from what it already holds. Unlike a
// Stop the run is not cancelled. From the request on:
//
//   - no further tool call is dispatched: runGovernedToolCall answers each with
//     FinishRefusal at the same gates that answer a call whose run has ended. A
//     call already executing finishes and keeps its result;
//   - every provider call carries a request-local notice telling the model to
//     write its best answer now and to say what is unfinished (finishStep);
//   - the run gets a small, fixed number of further steps for that answer
//     whatever the step cap says (maxFinishSteps), so a request that lands on
//     the cap's last step still ends in an answer.
//
// The cost and token ceilings stay absolute (budgetGuardedStep): a finish
// request reserves steps, never money.

// FinishSignal is one run's finish request: set at most once, never cleared.
// The driver keeps it and hands it to the run (Deps.Finish). Safe for
// concurrent use; every method is safe on a nil receiver.
type FinishSignal struct{ requested atomic.Bool }

// Request asks the run to finish and reports whether this call was the first
// to ask.
func (f *FinishSignal) Request() bool {
	return f != nil && f.requested.CompareAndSwap(false, true)
}

// Requested reports whether the run has been asked to finish.
func (f *FinishSignal) Requested() bool { return f != nil && f.requested.Load() }

// finishSignalKey carries the run's FinishSignal on its context, where the
// tool-call framing (built before the run's own seams exist) reads it.
type finishSignalKey struct{}

func withFinishSignal(ctx context.Context, f *FinishSignal) context.Context {
	if f == nil {
		return ctx
	}
	return context.WithValue(ctx, finishSignalKey{}, f)
}

func finishRequested(ctx context.Context) bool {
	f, _ := ctx.Value(finishSignalKey{}).(*FinishSignal)
	return f.Requested()
}

// FinishRefusal is the result of a tool call that was not run because the user
// asked the run to finish first. Like NotRunRefusal, whose rules for changing
// the text apply here too, it means the call did nothing and nothing failed.
const FinishRefusal = "Not run: the user asked to finish with what was already gathered, so this call did nothing."

// IsNotRunRefusal reports whether text is exactly one of the results fleet
// gives a call it did not run: the run had ended, or was asked to finish.
func IsNotRunRefusal(text string) bool {
	return text == NotRunRefusal || text == FinishRefusal
}

// notDispatched reports whether a call may no longer start, and the result it
// is answered with. The run's end is checked first: it is the stronger fact.
func notDispatched(ctx context.Context) (refusal string, stopped bool) {
	switch {
	case ctx.Err() != nil:
		return NotRunRefusal, true
	case finishRequested(ctx):
		return FinishRefusal, true
	}
	return "", false
}

// maxFinishSteps is how many provider steps a run gets once the model has been
// told to finish. One is the answer; the second is for a model that spends the
// first on a tool call (refused) or on several.
const maxFinishSteps = 2

// finishNoticePrefix is the exact leading substring of the finish notice
// (isBudgetNotice matches on it, to keep it out of the cache breakpoints).
const finishNoticePrefix = "FINISH NOW:"

const finishNotice = finishNoticePrefix + " the user has asked you to finish with what you have. Do not call any more tools; " +
	"any call you make will not run. Write your best answer to the user's request now, using only what is already in this conversation. " +
	"Say plainly what you did not finish or could not confirm, and do not present unfinished work as done."

func isFinishNotice(m fantasy.Message) bool { return userMessageHasPrefix(m, finishNoticePrefix) }

// endsWithFinishNotice reports whether the step being prepared already carries
// the finish notice. The spend notices yield to it: the wind-down says the same
// thing less firmly, and the checkpoint would have the model ask whether to go
// on, which the user has just answered.
func endsWithFinishNotice(msgs []fantasy.Message) bool {
	return len(msgs) > 0 && isFinishNotice(msgs[len(msgs)-1])
}

// finishStep appends the finish notice to every provider call made after the
// request. Request-local like the wind-down notice (budgetWindDownStep).
//
// The first such call leaves tool choice alone. Changing it makes Anthropic
// re-read the whole conversation uncached, and the usual reason to press the
// button is a long conversation that already costs too much; the framing
// refuses any call the model makes anyway. A model that did make one is then
// denied tools outright on the next call.
func (e *engine) finishStep(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	e.finishStepOpen = e.finish.Requested()
	if !e.finishStepOpen {
		return ctx, fantasy.PrepareStepResult{}, nil
	}
	res := fantasy.PrepareStepResult{
		Messages: append(append([]fantasy.Message(nil), opts.Messages...), fantasy.NewUserMessage(finishNotice)),
	}
	if e.finishSteps > 0 {
		none := fantasy.ToolChoiceNone
		res.ToolChoice = &none
	}
	return ctx, res, nil
}

// noteFinishStep counts a completed step that carried the finish notice. A step
// that failed before completing is not counted, so a provider error does not
// use up the answer's allowance.
func (e *engine) noteFinishStep() {
	if e.finishStepOpen {
		e.finishSteps++
		e.finishStepOpen = false
	}
}

// finishExhausted reports whether the run has had its finishing steps.
func (e *engine) finishExhausted() bool { return e.finishSteps >= maxFinishSteps }

// finishAwareStop is the round's step cap. Until the user asks the run to
// finish it is the configured cap; from then on the allowance is
// maxFinishSteps, whether the cap is far off, one step away or already reached.
// A run that cannot be asked keeps its cap as it is.
func (e *engine) finishAwareStop(stepCap []fantasy.StopCondition) []fantasy.StopCondition {
	if e.finish == nil {
		return stepCap
	}
	return []fantasy.StopCondition{func(steps []fantasy.StepResult) bool {
		if e.finish.Requested() {
			return e.finishExhausted()
		}
		for _, stop := range stepCap {
			if stop(steps) {
				return true
			}
		}
		return false
	}}
}

// steersUntilFinish is source until the run is asked to finish, after which it
// offers nothing: the run is answering from what it has, so a message sent then
// stays queued and runs as the next turn.
func steersUntilFinish(source SteerSource, finish *FinishSignal) SteerSource {
	if source == nil || finish == nil {
		return source
	}
	return finishAwareSteers{SteerSource: source, finish: finish}
}

type finishAwareSteers struct {
	SteerSource
	finish *FinishSignal
}

func (s finishAwareSteers) Poll() (SteerMessage, bool) {
	if s.finish.Requested() {
		return SteerMessage{}, false
	}
	return s.SteerSource.Poll()
}
