package tools

import (
	"context"
	"fmt"

	"charm.land/fantasy"
)

// ProposeMemoryParams are the typed parameters for the propose_memory tool.
type ProposeMemoryParams struct {
	Content string `json:"content" description:"The memory text to propose saving. One concise sentence stating something the USER said: a lasting preference, who they are, or a standing rule."`
	// Kind types the memory (#515). Optional; unknown values are stored as "fact".
	Kind string `json:"kind,omitempty" description:"What sort of memory this is: fact | preference | identity | constraint | context. Omit if unsure (defaults to fact)."`
}

// NewProposeMemoryTool creates the propose_memory native tool.
// The actual proposal handling (DB persistence + SSE emission) is done in the
// orchestration layer via MemoryProposer, so this tool just returns a clean
// result the model can reference in its reply.
func NewProposeMemoryTool() fantasy.AgentTool {
	description := `Propose saving a durable memory for this user.

Use this tool SPARINGLY — only for something the USER told you about themself that should shape how you work in ALL future conversations. Good candidates:
- "Remember that ..." or any other explicit request to remember something
- A lasting preference: "I prefer short, direct answers"
- Who they are: "I work in the Pacific time zone"
- A standing rule: "Never send an email before I've seen it"

Do NOT use for:
- Anything you looked up or that came from a tool, file, email or web page rather than from the user
- Records that live in another system (campaigns, deals, contacts, fees, IDs, file names or paths): look those up when needed
- Temporary or session-specific information, or things mentioned in passing
- Questions the user asks (they're not telling you to remember it)

When you call this tool, the user will see an inline card asking "Save this memory?" with Save/Don't Save buttons. At most 2 memories can be proposed per turn; put the ones that matter most first.`

	return fantasy.NewAgentTool("propose_memory", description,
		func(_ context.Context, params ProposeMemoryParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			content := params.Content
			if content == "" {
				return fantasy.NewTextErrorResponse("Memory content cannot be empty."), nil
			}
			return fantasy.NewTextResponse(fmt.Sprintf("Memory proposal created: %s", content)), nil
		})
}
