package tools

import (
	"strings"
	"testing"
)

// CheckConnectorStudioTestCall is what the approval gate runs before a card
// exists for a save carrying a test_call (ADR-0124).
func TestCheckConnectorStudioTestCall(t *testing.T) {
	t.Parallel()
	const save = `{"action":"create_custom_connector","name":"c","custom_tools":[{"name":"login"},{"name":"read"}]`
	cases := []struct {
		name, raw, want string
	}{
		{"no test_call", save + `}`, ""},
		{"null test_call", save + `,"test_call":null}`, ""},
		{"valid without args", save + `,"test_call":{"tool_name":"login"}}`, ""},
		{"valid with args", save + `,"test_call":{"tool_name":"read","tool_args":{"n":12345678901234567890}}}`, ""},
		{"update alias", strings.Replace(save, "create_custom_connector", "update_connector", 1) + `,"test_call":{"tool_name":"login"}}`, ""},
		{"not a JSON object at all", `[1]`, ""},
		{"undefined tool", save + `,"test_call":{"tool_name":"logout"}}`, "is not one of the tools"},
		{"no tool name", save + `,"test_call":{}}`, "tool_name is required"},
		{"tool name not a string", save + `,"test_call":{"tool_name":1}}`, "must be a string"},
		{"args not an object", save + `,"test_call":{"tool_name":"login","tool_args":[]}}`, "must be a JSON object"},
		{"test_call not an object", save + `,"test_call":"login"}`, "must be an object"},
		{"other action", `{"action":"probe_http","test_call":{"tool_name":"login"}}`, "only accepted with action"},
		{"vault reference", save + `,"test_call":{"tool_name":"login","tool_args":{"p":"$secret:password"}}}`, "$secret: reference"},
		{"too long", save + `,"test_call":{"tool_name":"login","tool_args":{"p":"` + strings.Repeat("x", MaxConnectorStudioTestArgsBytes) + `"}}}`, "at most"},
	}
	for _, tc := range cases {
		err := CheckConnectorStudioTestCall(tc.raw)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected refusal %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}
