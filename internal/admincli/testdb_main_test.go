package admincli

import (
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
		os.Exit(cmdRelease(append([]string{"bundle"}, os.Args[1:]...)))
	}
	if os.Getenv("ADMINCLI_LOAD_BUNDLE") == "1" { // and the server's loader
		os.Exit(loadBundleStub(os.Args[1:]))
	}
	if os.Getenv("ADMINCLI_RELEASE") == "1" { // TestReleaseRollbackOutlivesTheTerminal
		os.Exit(cmdRelease(os.Args[1:]))
	}
	if os.Getenv("ADMINCLI_UPDATE") == "1" { // TestStoppedUpdateMayFinishItsCleanup
		os.Exit(cmdUpdate(nil))
	}
	os.Exit(testdb.Run(m))
}
