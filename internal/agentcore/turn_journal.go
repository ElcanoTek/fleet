package agentcore

import (
	"context"
	"time"
)

// TurnJournal is the OPTIONAL durable side-effect journal seam (#798). The
// interactive driver supplies an implementation that persists to the chat
// store; the scheduled driver leaves it nil (its session log is the durable
// record). Like Finalize this is driver-supplied DATA, not
// a Mode branch — the trunk calls it nil-safely on every route.
//
// ToolIntent MUST return before the tool dispatches; a non-nil error blocks
// dispatch (fail closed: no side effect without a durable intent record).
// ToolOutcome persists the exact governed, bounded model-visible result —
// byte-identical to what the model, policy audit, and stream sink receive —
// before the response returns to the provider loop. An outcome-write failure
// cannot un-run the tool, so the trunk ignores its error; the driver's
// implementation degrades itself (blocking further intents and terminal
// success) instead. ToolOutcome's context is not cancelled when the run ends
// (journalToolOutcome): the record is owed for a call that ran even if its run
// ended while it ran, so an implementation bounds its own write.
type TurnJournal interface {
	ToolIntent(ctx context.Context, callID, toolName, inputJSON string) error
	ToolOutcome(ctx context.Context, callID, toolName, governedText string, isErr bool) error
}

// journalToolIntent is the shared pre-dispatch barrier. It returns the
// governed, bounded refusal response when the journal write fails; ok=true
// means dispatch may proceed (including when no journal is configured).
func journalToolIntent(ctx context.Context, journal TurnJournal, toolName, callID, input string) (refusal string, ok bool) {
	if journal == nil {
		return "", true
	}
	if err := journal.ToolIntent(ctx, callID, toolName, input); err != nil {
		return "tool not executed: the durable turn journal is unavailable, so a side effect could not be recorded first: " + err.Error(), false
	}
	return "", true
}

// journalOutcomeTimeout bounds the outcome write's detached context, in
// defence against an implementation that waits on it. It is longer than any
// one write should need: the chat writer bounds its own writes (three tries
// of 5 s at most) and does not wait on the context, so this never cuts it
// short.
const journalOutcomeTimeout = 20 * time.Second

// journalToolOutcome persists the final model-visible bytes. Failures are
// deliberately not surfaced to the model: the side effect already happened
// and the result must not be rewritten; the driver's journal implementation
// records the degradation and fails the turn's terminal success instead.
//
// The write runs on ctx's values without its cancellation: the record is owed
// even when the run ended while the call ran, or while its gates ran (the
// not-run refusal is then the outcome). It does not share the call's
// afterRunSettleBudget (settleContext): a durable record is not something to
// drop when hooks or staging have used that time up, since a lost write fails
// the turn's terminal commit.
func journalToolOutcome(ctx context.Context, journal TurnJournal, toolName, callID, governedText string, isErr bool) {
	if journal == nil {
		return
	}
	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), journalOutcomeTimeout)
	defer cancel()
	_ = journal.ToolOutcome(jctx, callID, toolName, governedText, isErr)
}
