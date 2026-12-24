package agentcore

import (
	"context"
	"slices"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/safe"
)

// SleepSummarizeInput is what Deps.SleepSummarizer works from: a compaction's
// input over the whole conversation, and its calibrated size.
type SleepSummarizeInput struct {
	CompactionSummarizeInput
	// HistoryTokens estimates what the next run would pay to be sent the
	// history whole, without the system prompt and tools it pays for anyway.
	HistoryTokens int
	// IsCritical is the run's own classification of a critical tool: the
	// bundle's list plus the critical tools of the connections this run opened,
	// which the package-wide IsCriticalTool does not know.
	IsCritical func(toolName string) bool
}

// sleepNotes asks the driver for the notes the next run starts from, behind the
// history the run's last call was sent, which is still in the provider's prompt
// cache. It runs after
// the last tool call and never fails the run: a panic or a cancel is no notes.
func (e *engine) sleepNotes(ctx context.Context, summarize func(context.Context, SleepSummarizeInput) string, messages []fantasy.Message, final *fantasy.AgentResult, finalText string) (notes string) {
	if summarize == nil || ctx.Err() != nil {
		return ""
	}
	defer safe.RecoverContext(ctx, "agentcore.sleepNotes", func(any) { notes = "" })
	history := e.liveHistory(messages, final)
	if text := strings.TrimSpace(finalText); text != "" && !endsWithAssistantText(history) {
		// The finalize hook wrote the answer; the round itself had none.
		history = append(history, fantasy.Message{
			Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}},
		})
	}
	// What a later turn is sent of it: no reasoning.
	replay := messagesForReplay(history)
	slug := slugOf(e.currentModel())
	return strings.TrimSpace(summarize(ctx, SleepSummarizeInput{
		CompactionSummarizeInput: e.compactionSummarizeInput(history, replay),
		IsCritical:               e.runOrch.isRunCriticalTool,
		HistoryTokens:            int(e.calibratedRate(slug) * float64(EstimateHistoryTokens(replay, slug))),
	}))
}

// liveHistory is the history of the round's last request as it was sent, then
// that request's answer. roundCarry is not that history: it drops the reasoning
// blocks fantasy sends back between the steps of a round, so a prompt built
// from it leaves the cached one at the round's first tool call. The answer was
// never part of a prompt and goes without its reasoning.
func (e *engine) liveHistory(messages []fantasy.Message, final *fantasy.AgentResult) []fantasy.Message {
	if len(e.stepMessages) == 0 || final == nil || len(final.Steps) == 0 {
		return append(slices.Clone(messages), e.roundCarry(final)...)
	}
	answer := messagesForReplay(final.Steps[len(final.Steps)-1].Messages)
	return append(slices.Clone(e.stepMessages), e.outOfRoster.explain(answer)...)
}

func endsWithAssistantText(messages []fantasy.Message) bool {
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	return last.Role == fantasy.MessageRoleAssistant && strings.TrimSpace(messageText(last)) != ""
}

// declareOnlyToolRefusal answers a call made while a summary is written.
const declareOnlyToolRefusal = "Tools are switched off for this reply and the call was not run. Write the requested summary as plain text now, from what is already in the conversation."

// DeclareOnlyTools returns tools that are declared exactly as given and refuse
// every call. The declarations are part of a request's cached prefix, so a
// call that must not use tools still has to send them unchanged: leaving them
// out, or changing tool_choice, would start a new prefix at the full input
// price. Nothing behind them can run: the wrapper never reaches the tool.
func DeclareOnlyTools(tools []fantasy.AgentTool) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, len(tools))
	for i, t := range tools {
		out[i] = declareOnlyTool{info: t.Info(), options: t.ProviderOptions()}
	}
	return out
}

type declareOnlyTool struct {
	info    fantasy.ToolInfo
	options fantasy.ProviderOptions
}

func (t declareOnlyTool) Info() fantasy.ToolInfo                       { return t.info }
func (t declareOnlyTool) ProviderOptions() fantasy.ProviderOptions     { return t.options }
func (t declareOnlyTool) SetProviderOptions(_ fantasy.ProviderOptions) {}
func (t declareOnlyTool) Run(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.NewTextErrorResponse(declareOnlyToolRefusal), nil
}

// GeminiSignatureStep is the loop's thought-signature step for an auxiliary
// call that repeats the loop's prompt.
func GeminiSignatureStep() fantasy.PrepareStepFunction { return geminiSignatureStep }

// EstimateToolTokens sizes tool definitions as the loop does for
// WithStablePrefixTokens.
func EstimateToolTokens(tools []fantasy.AgentTool) int { return estimateToolSchemaTokens(tools) }
