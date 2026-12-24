package tools

import (
	"context"
	"fmt"

	"charm.land/fantasy"
)

// SuggestAdvancedModelToolName is the canonical tool name. Exported so
// orchestration and the approval handler can reference it without
// re-typing the string.
const SuggestAdvancedModelToolName = "suggest_advanced_model"

// SuggestAdvancedModelParams carries the agent-facing payload — a
// single one-line `reason` shown to the user on the inline approval
// card. The runtime intercepts every call, stages a suggestion record,
// and returns a SUGGESTION_DISPLAYED blocking response. The user picks
// Switch & retry / Just switch / Dismiss in the UI.
type SuggestAdvancedModelParams struct {
	Reason string `json:"reason" description:"One short sentence the user will see on the suggestion card, explaining why switching to the fallback frontier model would help here. Keep it concrete (e.g. 'I am not certain how this contract defines margin; the fallback frontier model would give a fresh cross-check.'). Required."`
}

const suggestAdvancedModelDescription = `Suggests that the user switch this conversation to the fallback frontier model. It shows a card (Switch & retry, Just switch, Dismiss); you do not switch anything yourself.

Call it when the answer matters and you are stuck: a domain formula or business rule you are unsure of, the user correcting you twice on the same point, several approaches to one step all failing, or work that strains your context. Do not call it for routine questions, after a first correction, or once the user has dismissed it. Fleet may show the same card on its own.

Then summarize briefly what you have done, stop, and wait for the user. If it answers SUGGESTION_SUPPRESSED, no card was shown: do not retry, just keep working.`

// NewSuggestAdvancedModelTool returns the suggest_advanced_model tool.
// Run errors loudly — orchestration must intercept before this fires.
// Mirrors the preview_email pattern: the tool's value is the staged
// approval card the runtime emits, not anything the tool itself does.
func NewSuggestAdvancedModelTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(SuggestAdvancedModelToolName, suggestAdvancedModelDescription,
		func(_ context.Context, _ SuggestAdvancedModelParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextErrorResponse(
				"suggest_advanced_model was executed directly — orchestration should have staged it for the UI. This is a bug.",
			), fmt.Errorf("suggest_advanced_model bypass")
		})
}
