package agentcore

import "testing"

// TestConnectorBuilderPageReadsNeedNoCard pins the gate behaviour the
// connector-builder skill (internal/clientconfig/builtin_skills/
// connector-builder/SKILL.md) and connector_studio's tool text rely on when
// they send the model to a read-only playwright_browser run or snapshot, or
// to web_fetch, to learn a page before saving a connector: those calls pass
// the interactive gate chain without staging a card, while connector_studio's
// probe_browser and any browser call with a step that changes the page stage
// one. If a gate starts staging the read-only calls, the guidance would steer
// the model into extra cards, so change it with the gate.
func TestConnectorBuilderPageReadsNeedNoCard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tool, input string
		wantCard          bool
	}{
		{"read-only browser run", "playwright_browser", `{"action":"run","url":"https://portal.example.com/login","inspect_dom":true,"capture_network":true}`, false},
		{"read-only browser steps", "playwright_browser", `{"url":"https://portal.example.com/login","steps":[{"action":"goto","value":"https://portal.example.com/login"},{"action":"wait_for","selector":"form"},{"action":"extract","selector":"form","mode":"html"},{"action":"sleep","timeout_ms":100}]}`, false},
		{"Co-Pilot session snapshot", "playwright_browser", `{"action":"snapshot","session_id":"s-1","inspect_dom":true}`, false},
		{"web_fetch", "web_fetch", `{"url":"https://docs.example.com/api"}`, false},
		{"search_catalog", "connector_studio", `{"action":"search_catalog","query":"example"}`, false},
		{"browser fill step", "playwright_browser", `{"action":"run","url":"https://portal.example.com/login","steps":[{"action":"fill","selector":"#username","value":"{{USERNAME}}"}]}`, true},
		{"connector_studio probe_browser", "connector_studio", `{"action":"probe_browser","url":"https://portal.example.com/login","inspect_dom":true,"capture_network":true}`, true},
	} {
		sink := &stubApprovalSink{returnID: "ap-1"}
		p := NewInteractivePolicy(0, 0, sink, nil)
		blocked, msg := p.BeforeToolCall(tc.tool, "call-1", tc.input)
		if gotCard := len(sink.staged) > 0; gotCard != tc.wantCard || blocked != tc.wantCard {
			t.Errorf("%s: staged=%v blocked=%v (%q), want card=%v", tc.name, sink.staged, blocked, msg, tc.wantCard)
		}
	}
}
