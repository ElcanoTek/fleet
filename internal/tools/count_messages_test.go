package tools

import (
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// Tool results that carry a count say it in words that agree with it, at 1
// and at 2: never "1 seconds" or a hedged "occurrence(s)" (QA #2102).
func TestToolCountMessagesAgreeWithTheirCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ got, want string }{
		{bashCancellationMessage(sandbox.BashResult{TimedOut: true}, 1), "command timed out after 1 second"},
		{bashCancellationMessage(sandbox.BashResult{TimedOut: true}, 2), "command timed out after 2 seconds"},
		{(&TavilySearchTool{}).formatResults(&TavilySearchResponse{Results: []TavilySearchResult{{}}}), "Found 1 search result:\n\n"},
		{(&TavilySearchTool{}).formatResults(&TavilySearchResponse{Results: []TavilySearchResult{{}, {}}}), "Found 2 search results:\n\n"},
	} {
		if !strings.HasPrefix(c.got, c.want) {
			t.Errorf("got  %q\nwant it to start %q", c.got, c.want)
		}
	}
}
