package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/fantasy"
)

// removedToolNames are the native tools ADR-0111 removed: the human-in-the-loop
// `ask` / `notify` pair, the Captain's Log `remember` / `recall` task memory,
// and the admin-notes `read_notes` / `propose_note_update` (offered in the
// prompt as `propose_note`). The code is gone; the names stay listed so the
// checks over text the model reads (tool descriptions, prompts, built-in
// skills, the default bundle) can refuse a sentence that still offers one.
var removedToolNames = []string{"ask", "notify", "remember", "recall", "read_notes", "propose_note_update", "propose_note"}

// RemovedToolNames returns a copy of the native tool names ADR-0111 removed.
// No tool may be registered under one, and no text the model reads may tell it
// to call one.
func RemovedToolNames() []string {
	return append([]string(nil), removedToolNames...)
}

// RemovedToolMentions reports each tool in roster that is registered under a
// removed name, or whose description or parameter schema names a removed tool
// in backticks. Tests call it over every roster they can build.
func RemovedToolMentions(roster []fantasy.AgentTool) []string {
	var problems []string
	for _, tool := range roster {
		info := tool.Info()
		text, err := json.Marshal(info)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: marshal info: %v", info.Name, err))
			continue
		}
		for _, name := range removedToolNames {
			if info.Name == name {
				problems = append(problems, fmt.Sprintf("a tool is registered as %q, a name ADR-0111 removed", name))
			}
			if strings.Contains(string(text), "`"+name+"`") {
				problems = append(problems, fmt.Sprintf("%s's description or parameters name `%s`, a tool ADR-0111 removed", info.Name, name))
			}
		}
	}
	return problems
}
