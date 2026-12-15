package scheduledrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The runner binds a run's email attachment step to that run's working
// directory and stages the copies under <EMAIL_ATTACHMENT_DIR>/outbound.
func TestScheduledEmailAttachmentSnapshotter(t *testing.T) {
	wsRoot := t.TempDir()
	job := filepath.Join(wsRoot, "tasks", "job-a")
	other := filepath.Join(wsRoot, "tasks", "job-b")
	for _, d := range []string{job, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(job, "r.csv"), []byte("r"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "x.csv"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	attachDir := t.TempDir()
	prepare := scheduledEmailAttachmentSnapshotter(wsRoot, job, attachDir)

	if _, err := prepare(map[string]any{"attachments": []any{map[string]any{"path": filepath.Join(other, "x.csv")}}}); err == nil {
		t.Fatal("another job's file was accepted")
	}
	args := map[string]any{"attachments": []any{map[string]any{"path": "r.csv"}}}
	cleanup, err := prepare(args)
	if err != nil {
		t.Fatal(err)
	}
	got := args["attachments"].([]any)[0].(map[string]any)["path"].(string)
	if !strings.HasPrefix(got, filepath.Join(attachDir, "outbound")+string(filepath.Separator)) {
		t.Fatalf("copy at %q", got)
	}
	cleanup()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatal("copy not removed")
	}

	// Scheduled runs also confine and inline content_file through the job's
	// working directory, and refuse non-canonical file keys.
	if err := os.WriteFile(filepath.Join(job, "body.html"), []byte("<p>ok</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(map[string]any{"content_file": filepath.Join(other, "x.csv")}); err == nil {
		t.Fatal("another job's content_file was accepted")
	}
	if _, err := prepare(map[string]any{"Content_File": filepath.Join(job, "body.html")}); err == nil {
		t.Fatal("non-canonical Content_File was accepted")
	}
	if _, err := prepare(map[string]any{"attachments": []any{map[string]any{"Path": filepath.Join(job, "r.csv")}}}); err == nil {
		t.Fatal("non-canonical nested Path was accepted")
	}
	inlineArgs := map[string]any{"content_file": "body.html"}
	inlineCleanup, err := prepare(inlineArgs)
	if err != nil {
		t.Fatalf("own content_file: %v", err)
	}
	defer inlineCleanup()
	if inlineArgs["content"] != "<p>ok</p>" {
		t.Fatalf("inlined content = %#v, want <p>ok</p>", inlineArgs["content"])
	}
	if _, exists := inlineArgs["content_file"]; exists {
		t.Fatal("content_file was not removed after inlining")
	}
	if _, err := prepare(map[string]any{"content": "<p>ok</p>", "content_file": "  "}); err == nil {
		t.Fatal("whitespace-only content_file was accepted")
	}

	// A content_file in the shared-file library (reached through the job
	// directory's shared symlink, matching attachments) is accepted and inlined.
	sharedDir := filepath.Join(wsRoot, "shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "weekly.html"), []byte("<p>shared</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sharedDir, filepath.Join(job, "shared")); err != nil {
		t.Fatal(err)
	}
	sharedArgs := map[string]any{"content_file": "shared/weekly.html"}
	sharedCleanup, err := prepare(sharedArgs)
	if err != nil {
		t.Fatalf("shared content_file: %v", err)
	}
	defer sharedCleanup()
	if sharedArgs["content"] != "<p>shared</p>" {
		t.Fatalf("shared inlined content = %#v, want <p>shared</p>", sharedArgs["content"])
	}
}
