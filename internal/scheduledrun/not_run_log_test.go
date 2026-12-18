package scheduledrun

import (
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// TestConvertLogSession_KeepsNotRun: the persisted run log keeps the flag of a
// call the run ended before starting (agentcore.NotRunRefusal), so the
// Operations Center log draws that call as not run rather than failed.
func TestConvertLogSession_KeepsNotRun(t *testing.T) {
	ls := agent.NewLogSession()
	ls.AddToolCall("call-1", "bash", "{}")
	ls.AddToolResult("call-1", "bash", "exit 1", true, false)
	ls.AddToolCall("call-2", "write_file", "{}")
	ls.AddToolResult("call-2", "write_file", agentcore.NotRunRefusal, true, true)

	out := convertLogSession(ls)
	got := map[string]bool{}
	for _, m := range out.Messages {
		if m.ToolCallID != nil {
			got[*m.ToolCallID] = m.NotRun
		}
	}
	if got["call-1"] || !got["call-2"] {
		t.Errorf("persisted not_run by call = %v, want only call-2", got)
	}
}
