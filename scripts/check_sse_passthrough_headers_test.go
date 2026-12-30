package scripts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Both SSE stream routes of the browser tier (internal/webui/streams.go)
// REBUILD the response header set instead of passing chat-server's through, so
// a header the Go side adds reaches the browser only if ssePassthroughHeaders
// lists it. Nothing about that
// arrangement fails loudly when the list falls behind: the header is simply
// absent, and the client takes its "absent" branch.
//
// That is not hypothetical. X-Fleet-Heartbeat-Interval-Ms was advertised by
// internal/httpapi/capabilities.go and read by useTurnStream to size the
// stream-liveness watchdog, but neither proxy forwarded it. The client read
// absent as 0 — "keepalives are off, silence proves nothing" — which pins
// streamDeadSilenceMs at +Infinity and disables the missed-keepalive branch of
// checkStreamLiveness. Every deployment behind the (then Next.js) proxy ran the
// watchdog in its weakest mode, and it looked healthy the whole time.
//
// So this test pins the producer's header names against the gateway's list. It
// reads them from the source: a table kept by hand here missed X-Fleet-Turn-Id
// for as long as nothing in the browser asked for it.

// headersNotForBrowser are the X-Fleet-* names internal/httpapi uses that a
// chat stream does not have to bring to the browser, and why.
var headersNotForBrowser = map[string]string{
	"X-Fleet-Capabilities":           "a request header",
	"X-Fleet-Client":                 "a request header",
	"X-Fleet-Supported-Capabilities": "for terminal and ACP clients; the web client ships with its server",
	"X-Fleet-Active-Turns":           "on the health answer, not on a stream",
	"X-Fleet-Active-Approvals":       "on the health answer, not on a stream",
}

func TestSSEPassthroughHeadersCoverEveryGoSideHeader(t *testing.T) {
	root := repoRoot(t)

	streams := filepath.Join("internal", "webui", "streams.go")
	raw, err := os.ReadFile(filepath.Join(root, streams))
	if err != nil {
		t.Fatalf("read %s: %v", streams, err)
	}
	// Match the list, not the file. The file also explains the bug in prose and
	// names the header there, so a substring search over the whole source passes
	// even with the entry deleted — measured, by deleting it. The list is the
	// contract; the comment is not.
	listed := passthroughHeaderList(t, string(raw))

	files, err := filepath.Glob(filepath.Join(root, "internal", "httpapi", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`"(X-Fleet-[A-Za-z-]+)"`)
	declared := map[string]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			declared[m[1]] = filepath.Base(file)
		}
	}
	for header, file := range declared {
		if !listed[header] && headersNotForBrowser[header] == "" {
			t.Errorf("%s does not forward %q, which internal/httpapi/%s names.\n"+
				"The stream routes rebuild their header set, so the browser will never see it. "+
				"List it there, or say in headersNotForBrowser why it is not needed.",
				streams, header, file)
		}
	}
	// A name nobody uses any more would make this test vouch for nothing.
	for header := range listed {
		if declared[header] == "" {
			t.Errorf("%s forwards %q, which internal/httpapi no longer names", streams, header)
		}
	}
	for header := range headersNotForBrowser {
		if declared[header] == "" {
			t.Errorf("headersNotForBrowser names %q, which internal/httpapi no longer does", header)
		}
	}
}

// The list is only load-bearing if both proxy routes actually use it. A route
// that goes back to an inline header literal silently opts out of everything
// above, so pin the call instead of trusting the comment.
func TestBothSSEStreamRoutesUseTheSharedHeaderBuilder(t *testing.T) {
	root := repoRoot(t)
	rel := filepath.Join("internal", "webui", "streams.go")
	raw, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	src := string(raw)
	// Both chat stream routes (POST /api/chat and the reattach GET) re-emit
	// through sseOut, the one builder; neither spells the headers inline.
	for _, route := range []string{`"POST /api/chat"`, `"GET /api/conversations/{id}/stream"`} {
		i := strings.Index(src, route)
		if i < 0 {
			t.Fatalf("%s no longer registers %s", rel, route)
		}
		body := src[i:]
		if next := strings.Index(body[len(route):], "mux.HandleFunc("); next >= 0 {
			body = body[:len(route)+next]
		}
		if !strings.Contains(body, ", sseOut)") {
			t.Errorf("%s: %s does not re-emit through sseOut", rel, route)
		}
		if strings.Contains(body, `"text/event-stream`) {
			t.Errorf("%s: %s spells the SSE headers inline; that is the drift sseOut exists to stop", rel, route)
		}
	}
}

// passthroughHeaderList extracts the string entries of the ssePassthroughHeaders
// slice literal. Deliberately narrow: it reads the declaration, not the file,
// so prose that merely mentions a header name cannot satisfy the check.
func passthroughHeaderList(t *testing.T, src string) map[string]bool {
	t.Helper()

	const decl = "var ssePassthroughHeaders = []string{"
	start := strings.Index(src, decl)
	if start < 0 {
		t.Fatalf("streams.go no longer declares %q — this guard cannot read the list", decl)
	}
	rest := src[start+len(decl):]
	end := strings.Index(rest, "}")
	if end < 0 {
		t.Fatal("streams.go: ssePassthroughHeaders is not closed")
	}

	entries := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(rest[:end], -1)
	if len(entries) == 0 {
		t.Fatal("streams.go: ssePassthroughHeaders is empty")
	}
	out := make(map[string]bool, len(entries))
	for _, m := range entries {
		out[m[1]] = true
	}
	return out
}
