package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestExpandContextHandles_File(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte("Q3 revenue up 12%"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, notices := expandContextHandles(context.Background(), `summarize @file:"report.txt" please`, dir)
	if len(notices) != 0 {
		t.Fatalf("unexpected notices: %v", notices)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0], "Q3 revenue up 12%") {
		t.Fatalf("expected file content block, got %v", blocks)
	}
	if !strings.Contains(blocks[0], `report.txt`) {
		t.Errorf("block should name the file: %q", blocks[0])
	}
}

func TestExpandContextHandles_FileTraversalBlocked(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// A path leaving the workspace must be rejected by WorkspaceDir.Resolve.
	blocks, notices := expandContextHandles(context.Background(), `@file:"../../etc/passwd"`, dir)
	if len(blocks) != 0 {
		t.Errorf("traversal must not produce a block: %v", blocks)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "not allowed") {
		t.Errorf("expected a path-not-allowed notice, got %v", notices)
	}
}

func TestExpandContextHandles_FileMissing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocks, notices := expandContextHandles(context.Background(), `@file:"nope.txt"`, dir)
	if len(blocks) != 0 || len(notices) != 1 || !strings.Contains(notices[0], "not found") {
		t.Errorf("expected not-found notice, got blocks=%v notices=%v", blocks, notices)
	}
}

func TestExpandContextHandles_FileNoWorkspace(t *testing.T) {
	t.Parallel()

	blocks, notices := expandContextHandles(context.Background(), `@file:"report.txt"`, "")
	if len(blocks) != 0 || len(notices) != 1 || !strings.Contains(notices[0], "unavailable") {
		t.Errorf("empty workspace should disable @file with a notice, got blocks=%v notices=%v", blocks, notices)
	}
}

func TestExpandContextHandles_FileTruncated(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	big := strings.Repeat("x", maxContextFileBytes+1000)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, _ := expandContextHandles(context.Background(), `@file:"big.txt"`, dir)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "_(truncated)_") {
		t.Fatalf("oversized file should be truncated with a marker")
	}
}

func TestExpandContextHandles_URLSSRFNotice(t *testing.T) {
	t.Parallel()

	// A loopback httptest URL is refused by the SSRF-guarded fetcher → notice.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "internal")
	}))
	defer srv.Close()

	blocks, notices := expandContextHandles(context.Background(), "check @url:"+srv.URL+" now", "")
	if len(blocks) != 0 {
		t.Errorf("SSRF-blocked URL must not produce a block: %v", blocks)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "could not fetch") {
		t.Errorf("expected a fetch-failed notice, got %v", notices)
	}
}

func TestExpandContextHandles_None(t *testing.T) {
	t.Parallel()

	blocks, notices := expandContextHandles(context.Background(), "just a normal message with an email a@b.com", "/tmp")
	if blocks != nil || notices != nil {
		t.Errorf("no handles should expand to nothing, got blocks=%v notices=%v", blocks, notices)
	}
}

func TestExpandContextHandles_Cap(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var msg strings.Builder
	for i := 0; i < maxContextHandles+3; i++ {
		fmt.Fprintf(&msg, ` @file:"f%d.txt"`, i)
	}
	_, notices := expandContextHandles(context.Background(), msg.String(), dir)
	found := false
	for _, n := range notices {
		if strings.Contains(n, "ignored (max") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected an over-cap notice, got %v", notices)
	}
	// One over the cap: the notice's words agree with 1.
	msg.Reset()
	for i := 0; i < maxContextHandles+1; i++ {
		fmt.Fprintf(&msg, ` @file:"f%d.txt"`, i)
	}
	_, notices = expandContextHandles(context.Background(), msg.String(), dir)
	if joined := strings.Join(notices, "\n"); !strings.Contains(joined, fmt.Sprintf("1 additional context handle ignored (max %d per message)", maxContextHandles)) {
		t.Errorf("expected a notice for one dropped handle, got %v", notices)
	}
}

// Handles expand in MESSAGE order across both kinds, and the cap keeps the
// first maxContextHandles the user wrote. Collecting per kind (all URLs, then
// all files) put every @file last and — with 8+ URLs — dropped every file.
func TestExpandContextHandles_MessageOrderAcrossKinds(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"first.txt", "last.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+" body"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// One file, then more URLs than the cap, then another file. The URLs use a
	// loopback address so the SSRF guard fails them fast, no network involved.
	var msg strings.Builder
	msg.WriteString(`@file:"first.txt"`)
	for i := 0; i < maxContextHandles; i++ {
		fmt.Fprintf(&msg, " @url:http://127.0.0.1/%d", i)
	}
	msg.WriteString(` @file:"last.txt"`)

	blocks, notices := expandContextHandles(context.Background(), msg.String(), dir)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "first.txt body") {
		t.Fatalf("the first-written @file must survive the cap, got blocks=%v notices=%v", blocks, notices)
	}
	for _, n := range notices {
		if strings.Contains(n, "last.txt") {
			t.Errorf("last.txt is past the cap and should be dropped silently, not attempted: %v", notices)
		}
	}
	// 1 file + maxContextHandles urls + 1 file = two over the cap: the last
	// url and last.txt are dropped, first.txt (written first) is kept.
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "2 additional context handles ignored") {
		t.Errorf("expected exactly two dropped handles, got %v", notices)
	}
	// The url notices keep message order: /0 before /1.
	if i0, i1 := strings.Index(joined, "127.0.0.1/0"), strings.Index(joined, "127.0.0.1/1"); i0 < 0 || i1 < 0 || i0 > i1 {
		t.Errorf("url handles out of message order: %v", notices)
	}
}

func TestAppendContextHandleBlocks(t *testing.T) {
	t.Parallel()

	// No-op when nothing to append.
	if got := appendContextHandleBlocks("hi", nil, nil); got != "hi" {
		t.Errorf("expected no-op, got %q", got)
	}
	got := appendContextHandleBlocks("base", []string{"BLOCK"}, []string{"a notice"})
	if !strings.Contains(got, "base") || !strings.Contains(got, "BLOCK") || !strings.Contains(got, "a notice") {
		t.Errorf("append dropped content: %q", got)
	}
}

// @file reads only regular files inside the workspace: a link leaving it and
// a FIFO are both refused, and neither holds the expansion.
func TestExpandContextHandles_FileLinkAndFIFORefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("OUTSIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	type result struct{ blocks, notices []string }
	done := make(chan result, 1)
	go func() {
		b, n := expandContextHandles(context.Background(), `@file:"link.txt" @file:"pipe"`, dir)
		done <- result{b, n}
	}()
	select {
	case r := <-done:
		if len(r.blocks) != 0 || len(r.notices) != 2 {
			t.Fatalf("blocks=%v notices=%v", r.blocks, r.notices)
		}
		for _, b := range r.blocks {
			if strings.Contains(b, "OUTSIDE") {
				t.Fatal("content from outside the workspace was expanded")
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("expansion did not complete")
	}
}
