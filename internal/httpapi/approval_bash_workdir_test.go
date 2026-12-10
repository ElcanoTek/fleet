//go:build fleet_host_executor

// Regression test: an approved bash call staged with no working_dir runs in
// its conversation's workspace, the directory the staging turn would have
// used. runStagedBash used to run it without the conversation in its context,
// so the bash tool fell back to the fleet server process's own working
// directory: a relative command missed the conversation's files, and inside
// a container sandbox that host path need not exist at all.

package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/store"
)

func TestRunStagedBashDefaultsToConversationWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	st := newFakeChatStore()
	conv, err := st.CreateConversation(context.Background(), "u@x.com", "t", "p", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	wsDir := filepath.Join(root, conv.ID)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "report.csv"), []byte("conversation file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
	t.Cleanup(pool.Close)
	srv := New(&config.Config{}, &sandboxApprovalEngine{
		approvalEngine: &approvalEngine{fakeEngine: &fakeEngine{}},
		pool:           pool,
	}, st)

	// No working_dir: the agent relied on the documented per-conversation
	// default, as a turn's own bash call may.
	approval := &store.Approval{UserEmail: "u@x.com", ConversationID: conv.ID, ToolName: "bash", ArgsJSON: `{"command":"pwd && cat report.csv"}`}
	text, err := srv.runStagedTool(context.Background(), approval)
	if err != nil {
		t.Fatalf("runStagedTool: %v", err)
	}
	var res struct {
		ExitCode   int    `json:"exit_code"`
		Stdout     string `json:"stdout"`
		WorkingDir string `json:"working_directory"`
	}
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("decode bash result %q: %v", text, err)
	}
	want, err := filepath.Abs(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if res.WorkingDir != want {
		t.Fatalf("approved bash ran in %q, want the conversation workspace %q", res.WorkingDir, want)
	}
	if res.ExitCode != 0 || res.Stdout != want+"\nconversation file\n" {
		t.Fatalf("approved bash did not run in the conversation workspace: exit %d, stdout %q", res.ExitCode, res.Stdout)
	}
}
