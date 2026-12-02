package mcp

import "testing"

// HTTPToolMethodCritical is what registration marks critical, and what
// connector_studio reads to refuse test_custom_tool before a card, so the two
// must keep agreeing: an empty method is GET, a blank one is not.
func TestHTTPToolMethodCritical(t *testing.T) {
	t.Parallel()

	for method, want := range map[string]bool{"": false, "GET": false, " get ": false, "POST": true, "delete": true, "  ": true, "HEAD": true} {
		if got := HTTPToolMethodCritical(method); got != want {
			t.Errorf("HTTPToolMethodCritical(%q) = %v, want %v", method, got, want)
		}
		c := NewClient()
		if err := c.AddHTTPToolsOnServer("s", []HTTPToolSpec{{Name: "t", Method: method, URL: "https://x.example"}}); err != nil {
			t.Fatal(err)
		}
		if got := c.GetAllTools()[0].Tool.Critical; got != want {
			t.Errorf("registered %q tool Critical = %v, want %v", method, got, want)
		}
	}
}
