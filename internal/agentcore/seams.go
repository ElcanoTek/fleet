package agentcore

import (
	"context"

	"charm.land/fantasy"
)

// The four seams the unified run loop is parameterized over. Each interface
// documents the intended interactive vs scheduled implementation; the DRIVERS
// (P3) supply the real impls and test doubles live in the _test files here.
//
// The genuine Mode divergence is small: who supplies the prompt (InputSource),
// where output goes (Observer), what gates tool calls + finishing (Policy), and
// how code runs (Executor). The loop body is shared.

// Mode selects the run shape. Interactive collapses the enforcement loop to one
// round (the Policy's CanFinish returns true at round 1); Scheduled runs the
// full confirm_audit-driven enforcement loop.
type Mode int

const (
	// ModeInteractive is a live, user-driven chat turn: one model pass with an
	// interactive Policy, leaked-tool-call / forced-summary finalize, SSE output.
	ModeInteractive Mode = iota
	// ModeScheduled is a one-shot run-to-completion task with audit enforcement,
	// captain's-log output, and a verifier pass.
	ModeScheduled
)

func (m Mode) String() string {
	switch m {
	case ModeInteractive:
		return "interactive"
	case ModeScheduled:
		return "scheduled"
	default:
		return statusUnknown
	}
}

// InputSource supplies the initial prompt + persona for a run.
//
//   - Interactive: a live user turn — the latest user message plus replayed
//     conversation history. The driver wraps a TurnInput (user message, history,
//     attachments, opt-in MCP selection).
//   - Scheduled: a one-shot task+persona run-to-completion — the task text and
//     persona resolved from the task row, with no live history.
type InputSource interface {
	// Prompt returns the system prompt, the seed messages for the first round
	// (history + the new user/task message), and the human-readable task label.
	Prompt(ctx context.Context) (systemPrompt string, messages []fantasy.Message, label string, err error)
}

// Observer receives run events for rendering / persistence.
//
//   - Interactive: an SSE EventSink — emits turn.started / text.delta /
//     tool.call / tool.result / turn.retry so the browser renders live.
//   - Scheduled: the captain's-log JSON writer — appends structured LogMessages
//     and writes the session log file at run end.
type Observer interface {
	// Observe records a single run event. eventType mirrors the SSE event names
	// (text.delta, tool.call, …); payload carries the event-specific fields.
	Observe(eventType string, payload map[string]any)
}

// streamObserverKey is the context key carrying an OPTIONAL secondary Observer
// that a caller wants the run's events tee'd to, in addition to the mode's own
// Observer. It is an additive seam: the scheduled worker pool (internal/runner)
// attaches a live SSE buffer here so GET /tasks/{id}/stream can tail an
// in-progress task's run log, reusing the SAME Observer event stream the
// captain's-log writer consumes — no second governance path, no change to the
// interactive chat SSE. nil/absent leaves behaviour byte-identical.
type streamObserverKey struct{}

// WithStreamObserver returns a child context carrying obs as the run's secondary
// (tee) Observer. The scheduled driver reads it via StreamObserverFromContext and
// fans run events to it alongside the captain's-log observer. A nil obs is a
// no-op (the context is returned unchanged), so callers needn't branch.
func WithStreamObserver(ctx context.Context, obs Observer) context.Context {
	if obs == nil {
		return ctx
	}
	return context.WithValue(ctx, streamObserverKey{}, obs)
}

// StreamObserverFromContext returns the secondary Observer attached by
// WithStreamObserver, or nil when none is present. Drivers compose it with their
// own Observer so the live stream sees exactly the events the persisted log does.
func StreamObserverFromContext(ctx context.Context) Observer {
	if obs, ok := ctx.Value(streamObserverKey{}).(Observer); ok {
		return obs
	}
	return nil
}

// Policy gates tool calls and finishing.
//
//   - Interactive: approvals/memory staging + cost-ceiling guard via the
//     orchestration hooks; CanFinish returns true on round 1 so the loop runs a
//     single pass (the chat 1-round collapse).
//   - Scheduled: confirm_audit-driven checkFinishEnforcement; CanFinish returns
//     false until the audit + critical-action commitments + task tracker clear.
type Policy interface {
	// BeforeToolCall runs before a tool executes. Returning blocked=true
	// short-circuits the call with msg as the tool result (no execution).
	BeforeToolCall(toolName, toolCallID, rawInput string) (blocked bool, msg string)
	// RecordToolResult is called after a tool completes so the policy can update
	// enforcement state (email accounting, critical-action discharge).
	RecordToolResult(toolName, rawInput, resultText string, succeeded bool)
	// CanFinish reports whether the run may stop at the end of the given round
	// (0-based). When false, enforcementMsgs are injected as the next round's
	// nudges. Interactive returns (true, nil) at round 0.
	CanFinish(round int) (ok bool, enforcementMsgs []string)
}

// TerminalPolicy optionally reports a host-decided terminal failure after
// CanFinish. It cannot grant completion or authorize a tool. Run preserves the
// partial transcript and side-effect ledger and stops without another model
// turn, rather than asking a model to terminate an already exhausted check.
type TerminalPolicy interface {
	TerminalError() error
}

// RoundFinalTextReceiver is an optional Policy capability for policies that
// gate on the run's answer. Before CanFinish is consulted at the end of each
// round, Run hands the policy the closing assistant text of THE ROUND THAT
// JUST ENDED — computed exactly as the result's FinalText (per-round stream
// accumulation, the completed response preferred), so the value is provably
// tied to the round boundary. The transcript does not carry the round's text
// yet (drivers persist the completed response only after Run returns), and a
// textless round MUST yield "" — the core never falls back to earlier rounds'
// text, which could combine a rejected draft with the current round's
// evidence. A policy that judges an answer spanning rounds composes it itself
// and hands the same composition back through RunAnswerProvider, so the text
// its gates read and the text the run persists cannot diverge.
//
// Scope note: for tasks with an output schema this is the round's free-form
// closing text. The terminal structured-output phase (completeRun) runs AFTER
// the finish gates and replaces the persisted FinalText with the schema-valid
// JSON — the gates never see that JSON, and the JSON itself is validated
// against the schema, not re-judged by the gates.
type RoundFinalTextReceiver interface {
	SetRoundFinalText(text string)
}

// RunAnswerProvider is an optional Policy capability, paired with
// RoundFinalTextReceiver, for a policy whose finish gates judge an answer that
// can span rounds. When such a gate sends an ANSWERED round back for repair
// (the scheduled end-of-run verifier's missing actions), the repair round
// typically adds only what was missing;
// judging that supplement alone re-demanded the whole report on every check,
// and the run dead-lettered while the text it left behind contained every
// requested item. Once CanFinish grants completion, Run asks the provider for
// the run's answer given the final round's closing text and uses it as
// Result.FinalText, so the answer the gates approved is the answer the driver
// persists — never a different one.
//
// The composition is the policy's to own, and it must include an earlier
// round's text only when the policy's own gates judged that round, or when the
// nudge that sent the round back told the model that text stays part of the
// answer. The scheduled policy does the latter for the rounds the audit/finish
// enforcement sent back for want of a passed self-audit
// (FinishRefusedForAudit), whose text is the answer given before the audit
// (#1826). Any other round the enforcement refused is superseded by the next
// round's text. Called inside the same contained policy boundary as CanFinish.
// Structured-output tasks still replace the persisted FinalText with the
// schema-valid JSON afterwards (completeRun).
type RunAnswerProvider interface {
	RunAnswer(roundText string) string
}

// Note is the minimal injection shape for the admin-curated knowledge base. It
// carries only what the prompt assembly needs. The notes store it came from
// (internal/sched) was removed by ADR-0111, so nothing produces one now.
type Note struct {
	Slug  string
	Title string
	Body  string
}

// NotesProvider supplies the admin-curated knowledge base injected into the
// system prompt for BOTH modes. A nil provider means no notes section
// (back-compat). It is a READ seam used at prompt-assembly time.
//
// The notes seam (NotesProvider, NoteProposer and the fields that carry them)
// is inert since ADR-0111: nothing wires it and no propose_note tool is
// registered (follow-up FU-42 of #2102).
type NotesProvider interface {
	// PublishedNotes returns the curated notes to inject, ordered for display.
	PublishedNotes(ctx context.Context) ([]Note, error)
}

// NoteProposer stages an agent-proposed note edit for admin curation (mirrors
// MemoryProposer). Unlike MemoryProposer it is accepted in BOTH modes, and it
// is staged through orchestrationState (set by the drivers), not a Deps field.
// Inert, like NotesProvider (see there).
type NoteProposer interface {
	Propose(slug, title, body, reason string) (proposalID string, err error)
}

// SkillProposer stages an agent-drafted personal Agent Skill for its OWNER's
// review (docs/SKILLS.md phase 3 — "save from run"). Wired in BOTH modes like
// NoteProposer; the staged skill is inert until the user approves it in the
// Skills builder.
type SkillProposer interface {
	Propose(name, description, body, reason string) (proposalID string, err error)
}

// Executor runs sandboxed commands. The production implementation
// (internal/agent's sandboxExecutor) runs them in the run's per-turn
// *sandbox.Sandbox; a test double lives in the _test files. Both modes use the
// SAME Executor behind this seam. The loop's only consumer is the lifecycle
// hook engine (hooks.go), which runs each hook command through RunBash.
type Executor interface {
	// RunBash executes a bash command in the run's workspace and returns stdout
	// (combined output) or an error.
	RunBash(ctx context.Context, command string) (output string, err error)
}
