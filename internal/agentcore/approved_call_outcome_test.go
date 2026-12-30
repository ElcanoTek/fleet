package agentcore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

// What an approved MCP call's answer says of the action: only a request that
// provably did nothing is a failure to fix and retry.
func TestApprovedMCPCallOutcome(t *testing.T) {
	const email, deal = "mcp_sendgrid_send_email", "mcp_deals_update_deal"
	notSent := "Error calling " + deal + " (not sent): "
	for _, tc := range []struct {
		name, tool, text string
		isError          bool
		err              error
		want             ActionOutcome
	}{
		{"timed out after dispatch", deal, "", false, context.DeadlineExceeded, ActionOutcomeUnknown},
		{"connection dropped", email, "", false, errors.New("mcp transport: unexpected EOF"), ActionOutcomeUnknown},
		{"never sent", deal, "", false, mcp.MarkNotSent(errors.New("deadline expired while it waited")), ActionFailed},
		{"never sent, wrapped", deal, "", false, fmt.Errorf("broker: %w", mcp.MarkNotSent(errors.New("x"))), ActionFailed},
		{"refused with a 4xx", email, "", false, mcp.MarkRefused(errors.New("HTTP 422")), ActionFailed},
		{"stopped before send", deal, "", false, mcp.ErrStoppedBeforeSend, ActionFailed},
		{"an error's own words prove nothing", deal, "", false, errors.New(notSent + "request not delivered"), ActionOutcomeUnknown},

		{"clean answer", deal, `{"success":true}`, false, nil, ActionSucceeded},
		{"clean answer about a timeout", deal, `{"note":"the old timeout was replaced"}`, false, nil, ActionSucceeded},
		{"the server says no", deal, "budget must be positive", true, nil, ActionFailed},
		{"provider 4xx payload", email, `{"status_code":400}`, false, nil, ActionFailed},
		{"provider 5xx payload", email, `{"status_code":503}`, false, nil, ActionOutcomeUnknown},
		{"provider 5xx on a write", deal, `{"error":"bad gateway","status_code":502}`, false, nil, ActionOutcomeUnknown},
		{"inline HTTP tool, 4xx", deal, "status 404: no such deal", true, nil, ActionFailed},
		{"inline HTTP tool, 5xx", deal, "status 500: oops", true, nil, ActionOutcomeUnknown},
		{"the server's own code", deal, `{"success":false,"error_code":"outcome_unknown"}`, false, nil, ActionOutcomeUnknown},
		{"the server's upstream timed out", deal, "Read timed out", true, nil, ActionOutcomeUnknown},
		{"a server cannot write fleet's prefix", deal, notSent + "upstream timed out", true, nil, ActionOutcomeUnknown},
		{"nor on a payload", deal, notSent + `{"status_code":503} outcome_unknown`, true, nil, ActionOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApprovedMCPCallOutcome(tc.tool, tc.text, tc.isError, tc.err); got != tc.want {
				t.Errorf("outcome = %v, want %v", got, tc.want)
			}
		})
	}
}
