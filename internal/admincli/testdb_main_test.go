package admincli

import (
	"context"
	"os"
	"testing"

	"github.com/ElcanoTek/fleet/internal/testdb"
)

// TestMain runs the suite in testdb's background mode: per-test databases are
// cloned ahead of the tests that need them and dropped off their critical
// path, and none is left behind when the run ends (testdb.Run).
func TestMain(m *testing.M) {
	// The stub fleet of update_bundle_check_test.go runs the real `fleet release
	// bundle` through this binary.
	if os.Getenv("ADMINCLI_RELEASE_BUNDLE") == "1" {
		os.Exit(releaseBundle(context.Background(), os.Args[1:]))
	}
	os.Exit(testdb.Run(m))
}
