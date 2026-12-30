package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/store"
)

// fleet's own approved actions: a write whose answer was lost, or a browser
// cut off, may have taken effect; what the database or fleet itself refused
// did nothing.
func TestLocalActionError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		unknown bool
	}{
		{"nothing wrong", nil, false},
		{"a refusal of fleet's own", errors.New("name is required"), false},
		{"its deadline passed", fmt.Errorf("add task: %w", context.DeadlineExceeded), true},
		{"it was cut off", context.Canceled, true},
		{"the connection dropped", fmt.Errorf("commit: %w", io.ErrUnexpectedEOF), true},
		{"the connection was reset", &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, true},
		{"the database said no", &pgconn.PgError{Code: "23505"}, false},
		{"a statement timeout the database reported", fmt.Errorf("add task: %w", &pgconn.PgError{Code: "57014"}), false},
		{"a browser cut off", fmt.Errorf("probe: %w", playwrightrunner.ErrCutOff), true},
		{"a step the page refused", errors.New("step 2 (click): no such element"), false},
		{"already said", fmt.Errorf("saved, but: %w", &outcomeUnknownError{errors.New("x")}), true},
	} {
		got := localActionError(tc.err)
		if mayHaveTakenEffect(got) != tc.unknown {
			t.Errorf("%s: may have taken effect = %v, want %v", tc.name, !tc.unknown, tc.unknown)
		}
		if tc.err != nil && (got.Error() != tc.err.Error() || !errors.Is(got, tc.err)) {
			t.Errorf("%s: the error changed to %v", tc.name, got)
		}
	}
}

// A long answer is cut, never the request to check first, whatever the output
// limit and however long fleet's own lines under it are.
func TestShortUnknownText_FitsBesideTheTrailer(t *testing.T) {
	long := store.ApprovalOutcomeUnknownText("begins " + strings.Repeat("é queue ", 9000) + "timed out")
	for _, limit := range []int{agentcore.MinMaxToolOutputBytes, 4096, 32 << 10} {
		agentcore.SetMaxToolOutputBytes(limit)
		t.Cleanup(func() { agentcore.SetMaxToolOutputBytes(-1) })
		for _, trailer := range []string{"", strings.Repeat("x", agentcore.ApprovalTrailerRoom())} {
			got, isErr, _ := governApprovalResultWithTrailer(t.Context(), unknownOutcomeApproval, shortUnknownText(long, trailer), true, trailer)
			if !isErr || !strings.HasPrefix(got, store.ApprovalOutcomeUnknownPrefix) || !strings.HasSuffix(got, trailer) || len(got) > limit {
				t.Errorf("limit %d, trailer %d: %d bytes, %q", limit, len(trailer), len(got), got[:min(len(got), 260)])
			}
			if trailer == "" && (!strings.Contains(got, "begins") || !strings.HasSuffix(got, "timed out")) {
				t.Errorf("limit %d: neither end of the answer is there: %q", limit, got)
			}
		}
	}
	notice := "[output withheld]"
	if got := shortUnknownText(notice, ""); got != store.ApprovalOutcomeUnknownText(notice) {
		t.Errorf("a withheld answer reads %q", got)
	}
}

var unknownOutcomeApproval = &store.Approval{ID: "ap-1", ToolName: "mcp_dsp_update_deal"}
