package httpapi

import "testing"

// Messages with a count say it in words that agree with it, at 1 and at 2:
// never a hedged "patrol(s)" or "connector(s)" (QA #2102).
func TestCountMessagesAgreeWithTheirCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ got, want string }{
		{adminTransferResult("a@x.com", "b@x.com", 1, 0), "transferred from a@x.com to b@x.com (1 patrol moved, 0 paused)"},
		{adminTransferResult("a@x.com", "b@x.com", 2, 1), "transferred from a@x.com to b@x.com (2 patrols moved, 1 paused)"},
		{adminBinResult(0), "moved to the recycle bin; deleted for good after 30 days unless restored"},
		{adminBinResult(1), "moved to the recycle bin (1 patrol paused); deleted for good after 30 days unless restored"},
		{adminBinResult(2), "moved to the recycle bin (2 patrols paused); deleted for good after 30 days unless restored"},
		{enabledConnectorsMessage([]string{"gmail"}), "Enabled the optional MCP connector gmail for this conversation. Its tools are now active and mounted in your roster — proceed with the user's request."},
		{enabledConnectorsMessage([]string{"gmail", "slack"}), "Enabled optional MCP connectors for this conversation: gmail, slack. Their tools are now active and mounted in your roster — proceed with the user's request."},
		{alreadyEnabledMessage([]string{"gmail"}), "Connector gmail is already enabled in this conversation — its tools are already active."},
		{alreadyEnabledMessage([]string{"gmail", "slack"}), "Connectors gmail, slack are already enabled in this conversation — their tools are already active."},
	} {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
}
