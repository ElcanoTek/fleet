package agentcore

import (
	"context"
	"strings"

	"charm.land/fantasy"
)

// The ONE shared tool-call governance framing (#1127).
//
// policyGuardedTool.Run (native/loader/bridge tools) and mcpTool.Run (MCP
// tools) historically each carried a full copy of the gate → journal →
// execute → govern → bound → record sequence, including duplicated
// post_tool_use appending. An ordering bug fixed in one copy would have been
// invisible in the other, so the sequence now lives here exactly once and the
// two wrappers inject only their genuine differences (toolCallFraming).
//
// Deliberate divergences the seams preserve (they are not accidental drift):
//
//   - Error returns. A native tool's failure surfaces as a non-nil Go error
//     (boundedModelToolError, so Fantasy persists the exact bounded bytes and
//     errors.Is/As keep working), while an MCP failure — transport error or
//     isError=true — is always mapped to an error RESPONSE with a nil Go
//     error (per MCP 2025-06-18, tool-level errors arrive as data the model
//     should see and recover from).
//   - MCP parses its JSON arguments BETWEEN the policy gate and the intent
//     journal, so an unparseable call is refused without journaling an intent
//     that could never dispatch (the validate seam; native tools have none).

// toolCallFraming injects a tool wrapper's per-type behavior into
// runGovernedToolCall. name/policy/hooks/journal identify the call and its
// governance seams; validate and execute are the two per-type steps.
type toolCallFraming struct {
	name    string
	policy  Policy
	hooks   *hookEngine // #788; nil = no hooks (nil-safe methods)
	journal TurnJournal // #798; nil = no durable journal (scheduled runs)
	// validate, when non-nil, runs BETWEEN the policy gate and the intent
	// journal. ok=false refuses the call with the returned message, without
	// executing or journaling (mcpTool's argument parse).
	validate func() (refusal string, ok bool)
	// execute runs the tool call itself and applies the type-specific output
	// governance (governToolOutput and friends), returning the response
	// BEFORE post_tool_use appending and the model-output boundary — those
	// are shared. It also owns its setToolPanicPhase(panicPhaseToolExecute)
	// placement, so per-type pre-call work (mcpTool's Sentry breadcrumb)
	// keeps its original panic attribution.
	execute func(ctx context.Context) toolCallOutcome
}

// toolCallOutcome is what a wrapper's execute step hands the shared epilogue.
type toolCallOutcome struct {
	// resp is the governed (redact/PII/guardrail already applied) response,
	// not yet hook-appended or bounded.
	resp fantasy.ToolResponse
	// failed selects the failure framing everywhere it must agree at once:
	// the post_tool_use isError flag, the journaled outcome, and (negated)
	// the policy result's succeeded bit.
	failed bool
	// cause, when non-nil, is returned from Run as a boundedModelToolError
	// wrapping the FINAL bounded content — set after the shared epilogue so
	// err and resp.Content stay byte-identical (native tools only; see the
	// divergence note above).
	cause error
	// modelNote is fleet's own note for the model about this result (mcpTool's
	// date-window reminders), joined to resp.Content ahead of any
	// post_tool_use fragment. Like that fragment it reaches the model, the
	// hooks, the journal and the session log, but not the policy record:
	// see runGovernedToolCall.
	modelNote string
}

// runGovernedToolCall is the single governance framing every model-visible
// tool call crosses: run-ended gate → pre_tool_use hook gate →
// Policy.BeforeToolCall gate → per-type validation → durable intent journal →
// execute → post_tool_use append → model-output boundary → durable outcome
// journal → policy result record. The order is load-bearing at every step —
// the comments below record why — and the caller's outer panicContainedTool
// attributes and contains a panic anywhere inside it.
//
// The gates run on the run's context: a call whose run has ended before they
// start, or while they run, is not run. Everything from execute's output
// governance on settles a result that is kept, so the passes there that call
// out (the guardrail's detector, the post_tool_use hooks, artifact staging)
// run on the call's settle context, and the outcome journal on a detached
// context of its own: a call that was running when its run ended keeps the
// result it produced. settleContext says why and for how long.
func runGovernedToolCall(ctx context.Context, f toolCallFraming, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	ctx = ensureOutputGovernanceState(ctx)
	ctx, closeSettle := withSettleScope(ctx)
	defer closeSettle()
	// A call whose run has already ended (a Stop, a time limit, a lost lease,
	// shutdown, or the run's own park) is not run, and nothing below sees it:
	// refuseAfterRunEnded says why the check sits here, first. The refusal is
	// the call's paired in-band result, not a Go error, which would abort the
	// step instead.
	// A run the user asked to finish starts no further call either
	// (finish_signal.go): same gates, same treatment, its own text.
	if refusal, stopped := notDispatched(ctx); stopped {
		return refuseNotRun(ctx, f.name, params.ID, refusal), nil
	}
	// pre_tool_use hooks (#788) run BEFORE fleet's own gates, on the
	// unmodified input. A block short-circuits without executing the tool or
	// recording a result (matching the policy-block behavior below). Existing
	// gates then evaluate after hooks, so a hook can only narrow, never
	// widen. MCP tools reach here under their real mcp_<server>_<tool> name —
	// which also covers the deferred-disclosure route, where the bridge
	// dispatches straight to the wrapped Run.
	blocked, reason := f.hooks.preToolUse(ctx, f.name, params.ID, params.Input)
	// A hook runs a command in the sandbox, which the run's end kills. When
	// the run ended while the hooks ran, the call is not run, whatever they
	// decided: a hook the end cut short reads as a hook failure, which would
	// refuse an enforce hook's call as a hook failure, and let an advisory
	// hook's call go on to run on the ended context.
	if refusal, stopped := notDispatched(ctx); stopped {
		return refuseNotRun(ctx, f.name, params.ID, refusal), nil
	}
	if blocked {
		return governedToolRefusal(ctx, f.name, params.ID, reason), nil
	}
	if f.policy != nil {
		setToolPanicPhase(ctx, panicPhasePolicyBefore)
		if blocked, msg := f.policy.BeforeToolCall(f.name, params.ID, params.Input); blocked {
			// A gate that could not stage the call's card (or write its
			// record) because the run ended while it staged refused it with
			// its stage-failure text, which read as a failure to report.
			// The run's end is what stopped it (noteStageFailure), so it is
			// answered as not run. Any other refusal keeps its own text,
			// even when the run ended meanwhile: a card that was staged is
			// pending, and the model must still read that it waits.
			if ctx.Err() != nil && policyStageEndedWithRun(f.policy, params.ID) {
				return refuseAfterRunEnded(ctx, f.name, params.ID), nil
			}
			return governedToolRefusal(ctx, f.name, params.ID, msg), nil
		}
	}
	// From here on the policy has admitted the call. It may have reserved
	// state for it that only its result record releases (a send_email held
	// in flight against an identical duplicate), and the admission may have
	// written a record saying the action ran without asking (a notify-mode
	// record, or an Autonomous receipt). Each refusal below means the call
	// will never run or record a result, so it undoes the admission first
	// (releaseAdmittedCall): the reservation is handed back, or an identical
	// retry would be refused for the rest of the turn as a duplicate of a
	// call that never happened; and the record is told the call did not run,
	// or it would say the action ran.
	if f.validate != nil {
		if refusal, ok := f.validate(); !ok {
			resp := governedToolRefusal(ctx, f.name, params.ID, refusal)
			releaseAdmittedCall(f.policy, f.name, params.ID, params.Input, resp.Content, false)
			return resp, nil
		}
	}
	// Durable tool-intent barrier (#798): the intent record commits BEFORE
	// the tool can produce a side effect, after the gates above so blocked
	// calls never journal. A failed write refuses dispatch (fail closed) — a
	// crash may then leave an un-run journaled call, which startup recovery
	// pairs with an explicit unknown-outcome result rather than losing the
	// record. A write that failed because the run ended while it wrote is the
	// run's end, not an unavailable journal: it falls through to the check
	// below. (The chat writer bounds its own writes and does not read the
	// context, so its writes never fail that way; the check keeps the
	// contract independent of that.)
	if refusal, ok := journalToolIntent(ctx, f.journal, f.name, params.ID, params.Input); !ok && ctx.Err() == nil {
		resp := governedToolRefusal(ctx, f.name, params.ID, refusal)
		releaseAdmittedCall(f.policy, f.name, params.ID, params.Input, resp.Content, false)
		return resp, nil
	}
	// The run can also end while the policy gate, validation or the intent
	// write runs (a slow journal insert retries for seconds). The call is then
	// not run either. It was admitted, so its admission is undone as above
	// (the record, if one was written, now says not run), and the policy
	// records no result: the call did nothing. Its intent is durable (unless
	// its write is what the run's end cut short), so the refusal is journaled
	// as its outcome; without it crash recovery would pair the intent with an
	// unknown outcome, "may have run". A finish request that landed while the
	// gates ran is settled the same way.
	if refusal, stopped := notDispatched(ctx); stopped {
		resp := refuseNotRun(ctx, f.name, params.ID, refusal)
		releaseAdmittedCall(f.policy, f.name, params.ID, params.Input, resp.Content, refusal == NotRunRefusal)
		journalToolOutcome(ctx, f.journal, f.name, params.ID, resp.Content, true)
		return resp, nil
	}
	// The call runs: a record its admission wrote now says what happened.
	// Noted for the panic boundary, which settles that record as not run if
	// the wrapper's own work panics before the tool is reached.
	if admittedCallRuns(f.policy, f.name, params.ID, params.Input) {
		noteAdmissionRecordTaken(ctx)
	}
	var dispatched bool
	if f.name == toolNameToolCall {
		ctx = context.WithValue(ctx, bridgeDispatchKey{}, &dispatched)
	}
	out := f.execute(ctx)
	// governed is the tool's own governed payload, before fleet's notes and
	// any post_tool_use fragment are joined to it. It is what the policy
	// records (policyRecordText): the policy CLASSIFIES results — a provider
	// status_code, a {"success":false} payload, a batch's results[], a task
	// tracker snapshot — by parsing them, and text appended to a JSON payload
	// leaves nothing to parse, so {"status_code":400} would read as a clean
	// success (and a send recorded as delivered).
	governed := out.resp
	if orch, ok := policyOrchestration(f.policy); ok && !dispatched {
		if guidance := orch.failureGuidance(f.name, params.Input, governed.Content, !out.failed); guidance != "" {
			out.modelNote = appendHookContext(out.modelNote, guidance)
		}
	}
	out.resp.Content = appendHookContext(out.resp.Content, out.modelNote)
	// post_tool_use hooks (#788) fire on success AND failure, and the
	// fragment joins BEFORE the model-output boundary and the durable outcome
	// record below so the journal, the session log and the model all see the
	// fragment — and so a hook fragment can never push a response past the
	// model-visible ceiling.
	out.resp.Content = appendGovernedPostHook(ctx, f.hooks, f.name, params.ID, params.Input, out.resp.Content, out.failed)
	// Bound every response, including media and Fleet-generated
	// deferred-bridge corrections, before anything durable records it. The
	// outer registration boundary repeats this as an idempotent route-proof
	// backstop. (The native error path formerly bounded twice here; the
	// single pass is a no-op for all realistic inputs, and in the one
	// adversarial re-detection corner — a >cap error text whose head/tail
	// preview cut manufactures a binary-looking run the full content lacked —
	// the single-pass journal/audit bytes are the more consistent choice:
	// they match MCP's long-standing single-bound behavior, and the
	// model-visible bytes converge at the outer boundary either way.)
	// The live limit is read once: the policy record below asks whether the
	// payload alone passes the boundary, and must ask it of the limit this
	// response was bounded with.
	outputLimit := maxToolOutputBytes()
	resp := boundModelVisibleToolResponseWithin(ctx, f.name, params.ID, out.resp, outputLimit)
	markOutputGoverned(ctx)
	// Durable outcome record (#798): the exact bounded model-visible bytes,
	// before the response re-enters the provider loop.
	journalToolOutcome(ctx, f.journal, f.name, params.ID, resp.Content, out.failed)
	// Record the outcome so policies that gate on tool RESULTS observe native
	// tool calls (bash/python/task_tracker/...), not just the MCP and
	// built-in MCP tools. Without this the scheduled task-tracker finish gate
	// (latestTaskTracker.Seen) never fired in production. A transport error
	// or an is-error response counts as a failed call. Nil-safe on policy.
	//
	// The record is the tool's own governed payload, without fleet's notes or
	// a hook fragment (policyRecordText).
	recordPolicyToolResult(ctx, f.policy, f.name, params.ID, params.Input, policyRecordText(governed, out.resp, resp, out.failed, outputLimit), !out.failed)
	if out.cause != nil {
		// Fantasy persists a non-nil Go error as the model-visible tool
		// result. The typed wrapper carries the exact bounded bytes and
		// preserves errors.Is/As without ever exposing the original Error
		// implementation beyond this boundary.
		return resp, &boundedModelToolError{cause: out.cause, message: resp.Content}
	}
	return resp, nil
}

// releaseAdmittedCall undoes what policy's gates did for a call they admitted
// that is then refused before it runs: it hands back what they reserved, and
// tells a record the admission wrote that the call did not run, with resp,
// the refusal the model reads (releaseAdmittedToolCall). runEnded says the
// refusal is the run's end. The state lives on the run's orchestrationState,
// found through any wrapping policy (Unwrap), so a driver that layers its own
// Policy over a built-in one needs no extra method. A nil policy ran no gate,
// and so did nothing to undo.
func releaseAdmittedCall(policy Policy, name, callID, input, resp string, runEnded bool) {
	if policy == nil {
		return
	}
	if o, ok := policyOrchestration(policy); ok {
		o.releaseAdmittedToolCall(name, callID, input, resp, runEnded)
	}
}

// admittedCallRuns tells policy's gates that the call they admitted is about
// to run, so a later refusal of another call (under a reused id, say) does not
// undo this call's record (takeAdmissionRecord). It reports whether the call's
// admission wrote a record.
func admittedCallRuns(policy Policy, name, callID, input string) bool {
	if o, ok := policyOrchestration(policy); ok {
		return o.takeAdmissionRecord(name, callID, input)
	}
	return false
}

// policyStageEndedWithRun reports whether policy's gate refused callID because
// the run ended while it staged the call's card (noteStageFailure), found
// through any wrapping policy like releaseAdmittedCall's state.
func policyStageEndedWithRun(policy Policy, callID string) bool {
	o, ok := policyOrchestration(policy)
	return ok && o.takeStageEndedWithRun(callID)
}

// NotRunRefusal is the result of a tool call that was not run because its run
// had already ended before the call started: a Stop, the turn or task time
// limit, a lost lease, a shutdown, or the run's own park (a scheduled run's
// sleep or wake_on_event ends the run that called it, so the calls after it in
// the same step are not run either).
//
// Clients do not match this text: the result carries the structured not-run
// flag (RunEntry.NotRun, "not_run" on the tool.result frame and in the stored
// history and run log). The text is what the model reads, and it is persisted
// in transcripts, so the web's fallback matcher for a record without the flag
// (NOT_RUN_TEXTS in web/src/app/shared/lib/notRun.ts, which the chat chip, the
// Operations Center log and the admin transcript share) must keep accepting
// every text that ever shipped if this one changes: add the new text there,
// keep the old. The chat stream contract records it
// (testdata/contracts/chat-stream/stopped-mid-step.sse).
const NotRunRefusal = "Not run: the run ended before this call started, so it did nothing."

// refuseAfterRunEnded is the first gate of runGovernedToolCall: once the run's
// context has ended, the call is answered with NotRunRefusal and nothing else
// sees it. runGovernedToolCall checks again after the pre_tool_use hooks and
// just before execute, for a run that ends while the gates run.
//
// Why it is needed. Fantasy dispatches every call of a step without consulting
// the context (processStepStream runs them one after another, or in a
// goroutine each for a tool marked parallel) and checks it only once the whole
// step has returned. So a Stop that lands while the step's first call runs
// used to leave the rest to run anyway. Those that reach the sandbox
// (exec.CommandContext) or an MCP server (the broker's live send) fail on the
// ended context, but an in-process handler does its work regardless: sleep
// records its park, a memory or note is written, a card is staged. Which of
// them ran depended on how far the step had got, so a Stop mid-step was not
// deterministic. A scheduled run's park ends its own run the same way: the
// runner's wake handler cancels the claim's context (runner.wakeHandlerFor),
// so a call after sleep or wake_on_event in the same step is refused too.
//
// Why here. Fantasy reaches every tool fleet registers through
// panicContainedTool (outermost) and modelOutputBoundaryTool, and then this
// framing, which policyGuardedTool (native, loader and confirm_audit tools,
// and the disclosure bridges) and mcpTool (direct and deferred MCP) both run;
// mcpTool refuses a tool hidden from interactive runs before it gets here. The
// framing is where fleet already refuses a call before it runs, and the
// refusal belongs ahead of its first gate: a pre_tool_use hook runs a command
// in the sandbox, and the policy gate may stage an approval card or reserve a
// send. A deferred MCP call crosses the framing twice, the tool_call bridge's
// and then the logical tool's; the bridge's check answers first, and the
// inner one only matters if the run ends between the two. The panic boundary
// stays a panic boundary.
//
// What it does not do. A call that has already started is not interrupted: it
// sees the ended context and stops as its own code allows (the sandbox kills
// its exec, the broker abandons its send). There is no later step to protect:
// fantasy returns the context's error once the step's calls have their
// results, and Run ends the run as cancelled.
//
// How it is recorded. Like every other refusal, it is a paired error result,
// not a Go error, so the step still has one result for each call. A call
// refused at the first gate is seen by no policy, hook or journal: it runs no
// pre_tool_use or post_tool_use hook, is neither admitted nor recorded by the
// policy (it uses no tool budget and discharges nothing), and writes no journal
// intent or outcome. A call whose run ended while its gates ran has been seen
// by the gates it reached: its pre_tool_use hooks have run (perhaps cut short),
// and, when the end came after the hooks, the policy admitted it and the
// journal holds its intent. Such a call still runs no post_tool_use hook; the
// policy hands back what it reserved and records no result, and the journal
// records this refusal as the intent's outcome. markNotRun flags the call, so
// the run's transcript, the session log and the stream carry it as a not-run
// error result with this text, and its tool span is not counted as a tool
// error. The text is fixed and quotes nothing, so it skips the content passes
// (governToolOutput): there is nothing in it to screen, and a guardrail
// detector that fails would replace it with a block notice. It is bounded and
// marked governed like any other refusal, so the outer model-output boundary
// leaves it as it is.
func refuseAfterRunEnded(ctx context.Context, name, callID string) fantasy.ToolResponse {
	return refuseNotRun(ctx, name, callID, NotRunRefusal)
}

// refuseNotRun answers a call that was not run with one of fleet's fixed
// not-run texts (IsNotRunRefusal), recorded as refuseAfterRunEnded describes.
func refuseNotRun(ctx context.Context, name, callID, refusal string) fantasy.ToolResponse {
	resp := boundModelVisibleToolResponse(ctx, name, callID, fantasy.NewTextErrorResponse(refusal))
	markOutputGoverned(ctx)
	markNotRun(ctx, callID)
	return resp
}

// governedToolRefusal is the shared no-execute exit every pre-dispatch gate
// takes: the refusal text crosses the same governToolOutput choke point as
// real tool output (a gate message may quote model-supplied input), is capped
// by the model-output boundary, and completes output governance. Refused
// calls deliberately journal nothing and record no policy result — the tool
// never ran.
func governedToolRefusal(ctx context.Context, name, callID, msg string) fantasy.ToolResponse {
	msg, _ = governToolOutput(ctx, name, msg)
	resp := boundModelVisibleToolResponse(ctx, name, callID, fantasy.NewTextErrorResponse(msg))
	markOutputGoverned(ctx)
	return resp
}

// appendGovernedPostHook runs post_tool_use hooks (#788) and appends any
// bounded context fragment to text, passing the fragment through the
// governToolOutput choke point (secret/PII/guardrail) so hook-supplied bytes
// are governed like every other tool output. Fires on both success and
// failure paths, for native and MCP tools alike.
func appendGovernedPostHook(ctx context.Context, hooks *hookEngine, toolName, callID, rawInput, text string, isErr bool) string {
	frag := hooks.postToolUse(ctx, toolName, callID, rawInput, text, isErr)
	if frag == "" {
		return text
	}
	governed, blocked := governToolOutput(ctx, toolName, frag)
	if blocked || containsEncodedBinary(governed) {
		// A base64-heavy fragment (e.g. a JWT attestation) would trip the
		// model-output boundary's binary detector against the COMBINED
		// result, suppressing the tool's legitimate output. Drop the fragment
		// instead.
		return text
	}
	return appendHookContext(text, governed)
}

// fleetNoteTags are the tags that open the text fleet joins to a tool result:
// a post_tool_use fragment (hookEngine.postToolUse) and the date-window
// reminders (dateWindowNotes).
var fleetNoteTags = []string{"[hook:", "[fleet date-window]", "[fleet search]"}

// StartsWithFleetNote reports whether text opens with one of the tags fleet
// puts at the head of what it joins to a tool result. A reader of the session
// log uses it to tell fleet's notes after a JSON payload from any other
// bracketed text a tool wrote there itself, which is part of the result. It
// is a format check, not provenance: a tool that writes one of these tags
// after its own payload is read as payload plus notes.
func StartsWithFleetNote(text string) bool {
	for _, tag := range fleetNoteTags {
		if strings.HasPrefix(text, tag) {
			return true
		}
	}
	return false
}

// appendHookContext appends a post-tool hook fragment to a tool result.
func appendHookContext(content, frag string) string {
	if frag == "" {
		return content
	}
	if content == "" {
		return frag
	}
	return content + "\n\n" + frag
}

// policyRecordText is the text the policy records for a call: the tool's
// own governed payload (governed), never fleet's notes or a post_tool_use
// fragment (annotated is the response with those joined; bounded is the
// model-visible result).
//
// A successful call records the governed but UNBOUNDED text
// (policyResultText): a large batch results[] (a 200-deal merge runs well
// past the model-visible ceiling) would otherwise reach the policy as a
// truncation envelope that is neither parsed nor discharged. A failed call's
// outcome is already decided, so it records what the model-output boundary
// leaves of it (#793) — but of the payload alone: when the payload on its own
// passes the boundary whole (passesModelVisibleBoundary), it is recorded
// as it is, even if the annotations joined to it pushed the model-visible
// text past the limit. Otherwise the bounded bytes are recorded: a truncation
// envelope, which quotes only a preview of the text, or for a media response
// an envelope with no preview at all.
// outputLimit is the limit bounded was cut with.
func policyRecordText(governed, annotated, bounded fantasy.ToolResponse, failed bool, outputLimit int) string {
	if !failed {
		return policyResultText(governed, bounded)
	}
	if annotated.Content != governed.Content && passesModelVisibleBoundary(governed, outputLimit) {
		return governed.Content
	}
	return bounded.Content
}

// policyResultText returns the text the policy records for a successful
// call: the governed (redacted, screened) payload before the model-visible
// boundary cut it. A media response keeps the bounded text, whose payload the
// boundary replaced. Text past maxDealOutcomesBytes is cut to
// maxDealOutcomesBytes+1 bytes: still over every result parser's cap, so a
// per-record envelope that large fails closed (malformedDealOutcomes) rather
// than being parsed whole.
func policyResultText(governed, bounded fantasy.ToolResponse) string {
	if len(governed.Data) > 0 || governed.Type == "image" || governed.Type == "media" {
		return bounded.Content
	}
	if len(governed.Content) > maxDealOutcomesBytes {
		return governed.Content[:maxDealOutcomesBytes+1]
	}
	return governed.Content
}
