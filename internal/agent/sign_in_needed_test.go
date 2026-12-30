package agent

import (
	"context"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
)

// A turn's caller is told every connector the turn went without because its
// sign-in expired, whether that was known at the start or found out by a call,
// and nothing about connectors that are missing for another reason. The card
// for the person is still shown.
func TestReportSignInNeeded(t *testing.T) {
	t.Parallel()
	ov := &RemoteMCPOverlay{
		Broker:  authFailingBroker{mcp.CallAuthReauthRequired},
		Servers: map[string]bool{"s": true},
		Conns:   map[string]RemoteMCPConnRef{"s": {ID: "1", Name: "CRM"}},
		Skipped: []string{"ads_work", "down"},
		SkipReasons: map[string]string{
			"ads_work": SkipReasonNeedsReauth,
			"down":     SkipReasonUnreachable,
		},
		SkippedSeats: map[string]agentcore.MCPChoice{"ads_work": {Server: "Google Ads", Account: "work"}},
	}
	sink := &cardSink{}
	ov.announceReauth(sink, "u@x.com")
	var got []string
	ov.reportSignInNeeded(func(names ...string) { got = append(got, names...) })
	if !slices.Equal(got, []string{"Google Ads"}) {
		t.Fatalf("at the start = %v", got)
	}
	_, _, _ = ov.CallBroker().CallMCP(context.Background(), "s", "t", nil)
	if !slices.Equal(got, []string{"Google Ads", "CRM"}) {
		t.Fatalf("after a call was refused = %v", got)
	}
	if len(sink.events) != 1 {
		t.Fatalf("cards = %d, want the person's one", len(sink.events))
	}
	var none *RemoteMCPOverlay
	none.reportSignInNeeded(func(...string) { t.Error("a turn with no overlay reported") })
	ov.reportSignInNeeded(nil)
}
