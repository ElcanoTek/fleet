package clientconfig

import (
	"strings"
	"testing"
)

// TestMaxConcurrentCalls pins the manifest key: it reaches the server config,
// is 0 when omitted (which mcp.EffectiveMaxConcurrentCalls makes the default),
// and is refused out of range or on an HTTP server.
func TestMaxConcurrentCalls(t *testing.T) {
	load := func(extra string) (int, error) {
		b, err := Load(writeManifest(t, "\nmcp_servers:\n  - name: reports\n    always: true\n"+extra))
		if err != nil {
			return 0, err
		}
		return b.MCPServerConfigs()["reports"].MaxConcurrentCalls, nil
	}
	for extra, want := range map[string]int{
		"    command: reports\n":                               0,
		"    command: reports\n    max_concurrent_calls: 1\n":  1,
		"    command: reports\n    max_concurrent_calls: 4\n":  4,
		"    command: reports\n    max_concurrent_calls: 16\n": 16,
	} {
		if got, err := load(extra); err != nil || got != want {
			t.Errorf("%q: %d, %v; want %d", extra, got, err, want)
		}
	}
	for _, extra := range []string{
		"    command: reports\n    max_concurrent_calls: -1\n",
		"    command: reports\n    max_concurrent_calls: 17\n",
		"    type: http\n    url: https://mcp.example.com/mcp\n    max_concurrent_calls: 2\n",
	} {
		if _, err := load(extra); err == nil || !strings.Contains(err.Error(), "max_concurrent_calls") {
			t.Errorf("%q loaded (err=%v), want an error naming the key", extra, err)
		}
	}
}
