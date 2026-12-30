package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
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
