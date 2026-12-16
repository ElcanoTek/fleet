//go:build linux || darwin

// Package playwrighttest holds test doubles for code that runs
// playwrightrunner.Run: a stand-in for the Playwright worker that opens a
// chosen URL through the run's real guard proxy, and a recorder for the
// addresses the proxy goes on to dial. Together they show, without a browser
// or a network, whether a caller handed Run its network posture
// (playwrightrunner.HostPolicy, ADR-0126 and ADR-0127).
package playwrighttest

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
)

// StubRunWorker puts a python3 on PATH that stands in for Run's one-shot
// Playwright worker. Whatever page the run starts on, it asks the run's guard
// proxy for fetchURL (curl, CONNECT through proxy_server), as a page's
// subresource or redirect would, then reports Chromium's error for a refused
// tunnel at fetchURL. So the proxy, and whatever HostPolicy the caller gave
// Run, decide that connection, and Run's error names their reason.
//
// It sets PATH: callers must not be parallel.
func StubRunWorker(t testing.TB, fetchURL string) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	if strings.ContainsAny(fetchURL, `'"\`) {
		t.Fatalf("StubRunWorker: fetchURL %q must not contain quotes or backslashes", fetchURL)
	}
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "-c" ] && [ "$2" = "import playwright" ]; then exit 0; fi
if [ "$1" = "-u" ]; then exit 1; fi
payload=$(cat)
proxy=$(printf '%s' "$payload" | sed -n 's/.*"proxy_server":"\([^"]*\)".*/\1/p')
curl -q -s -o /dev/null --max-time 5 -x "$proxy" '` + fetchURL + `'
printf '{"ok":false,"error":"Page.goto: net::ERR_TUNNEL_CONNECTION_FAILED at %s\\nCall log:\\n  - navigating"}\n' '` + fetchURL + `'
`
	if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(script), 0o755); err != nil { //nolint:gosec // an executable stub in the test's own temp dir
		t.Fatalf("write stub worker: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+envreg.Get("PATH"))
}

// errRecordedDial is what the recording dialer answers every dial with.
var errRecordedDial = errors.New("playwrighttest: dial recorded and refused")

// RecordDials replaces playwrightrunner.DialContext, the guard proxy's
// upstream dialer, with one that records each address it is asked for and
// refuses it, so nothing leaves the machine. It returns the addresses dialed
// so far. A connection the run's HostPolicy refuses never reaches it.
//
// It swaps a package variable: callers must not be parallel.
func RecordDials(t testing.TB) func() []string {
	t.Helper()
	var mu sync.Mutex
	var dialed []string
	orig := playwrightrunner.DialContext
	playwrightrunner.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		return nil, errRecordedDial
	}
	t.Cleanup(func() { playwrightrunner.DialContext = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), dialed...)
	}
}
