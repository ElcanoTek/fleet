package httpapi

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/truncate"
)

// An approved call that did not report success either did nothing, and fixing
// and retrying it is right, or it may have taken effect (a timeout after the
// request went out), and running it again could do it twice. Only the place
// that ran the call can tell the two apart, so it says so in the error it
// returns, and everything after reads that and never the error's words, which
// can quote a server.

// outcomeUnknownError is the failure of an approved call that may have taken
// effect. Its text is what the call said.
type outcomeUnknownError struct{ err error }

func (e *outcomeUnknownError) Error() string { return e.err.Error() }
func (e *outcomeUnknownError) Unwrap() error { return e.err }

// mayHaveTakenEffect reports whether err, or an error it wraps, is one.
func mayHaveTakenEffect(err error) bool {
	var u *outcomeUnknownError
	return errors.As(err, &u)
}

// shortUnknownText is an unknown outcome's governed text with what the call
// said cut to its two ends, so that it is stored whole beside trailer under the
// output limit live now.
func shortUnknownText(governed, trailer string) string {
	const cut = "\n…\n"
	said := strings.TrimSpace(strings.TrimPrefix(governed, store.ApprovalOutcomeUnknownPrefix))
	room := agentcore.ApprovalTrailerSpare(0, len(trailer)) - len(store.ApprovalOutcomeUnknownText(cut))
	if end := min(max(room/2, 0), 1<<10); len(said) > 2*end {
		said = truncate.Clamp(said, end, "") + cut + truncate.Tail(said, end)
	}
	return store.ApprovalOutcomeUnknownText(said)
}

// approvedMCPResult reads what an approved MCP call returned, by the rule the
// agent loop reads its own calls by (agentcore.ApprovedMCPCallOutcome).
func approvedMCPResult(toolName, text string, isError bool, callErr error) (string, error) {
	text = strings.TrimSpace(text)
	outcome := agentcore.ApprovedMCPCallOutcome(toolName, text, isError, callErr)
	if callErr == nil && agentcore.IsOutboundEmailTool(toolName) {
		// An email's answer has one reading (approval_email_outcome.go), which
		// is the loop's and takes two more shapes as open. A refusal that is
		// not open is returned as it is: executeClaimedApproval reads it.
		switch {
		case emailRefusalOpen(toolName, text):
			outcome = agentcore.ActionOutcomeUnknown
		case !isError:
			return text, nil
		}
	}
	switch {
	case callErr != nil:
		if outcome == agentcore.ActionOutcomeUnknown {
			return "", &outcomeUnknownError{callErr}
		}
		return "", callErr
	case isError:
		err := errors.New("MCP tool reported an error: " + text)
		if outcome == agentcore.ActionOutcomeUnknown {
			return "", &outcomeUnknownError{err}
		}
		return "", err
	case outcome == agentcore.ActionOutcomeUnknown && !carriesResultCard(toolName, text):
		// A clean answer that reports an open outcome in its payload (a
		// provider's 503). A result with an outcome card keeps it: the card
		// says item by item what was applied and what needs a check.
		return "", &outcomeUnknownError{errors.New(text)}
	}
	return text, nil
}

func carriesResultCard(toolName, text string) bool {
	if !agentcore.ApprovalResultCard(toolName) {
		return false
	}
	_, ok, _ := extractResultCard(text)
	return ok
}

// localActionError marks the failure of one of fleet's own actions (a
// scheduled task, a patrol, a connector) that may have been saved all the
// same: its database write lost its answer, or its browser was cut off.
func localActionError(err error) error {
	if err == nil || mayHaveTakenEffect(err) {
		return err
	}
	if DatabaseOutcomeUnknown(err) || errors.Is(err, playwrightrunner.ErrCutOff) {
		return &outcomeUnknownError{err}
	}
	return err
}

// DatabaseOutcomeUnknown reports whether a failed write may have been
// committed: its deadline or connection ended before the database answered.
// An error the database itself reported, and one from before the query was
// sent, are answers: nothing was written.
func DatabaseOutcomeUnknown(err error) bool {
	var pgErr *pgconn.PgError
	var connectErr *pgconn.ConnectError
	if err == nil || errors.As(err, &pgErr) || errors.As(err, &connectErr) || pgconn.SafeToRetry(err) {
		return false
	}
	for _, open := range []error{
		context.DeadlineExceeded, context.Canceled, sql.ErrTxDone, driver.ErrBadConn,
		io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE,
	} {
		if errors.Is(err, open) {
			return true
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// runApprovedAction is runClaimedApprovalAction with a panic contained: the
// call may have been made before it, so it may have taken effect.
func (s *Server) runApprovedAction(ctx context.Context, user, convID string, approval *store.Approval, req approvalRequest) (text string, err error) {
	defer safe.RecoverContext(ctx, "httpapi.approval_action", func(any) {
		text, err = "", &outcomeUnknownError{errors.New("fleet hit an internal error while the action ran")}
	})
	return s.runClaimedApprovalAction(ctx, user, convID, approval, req)
}
