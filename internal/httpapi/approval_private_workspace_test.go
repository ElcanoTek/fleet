//go:build fleet_host_executor

// Regression tests: an approved action in a Multiplayer conversation runs
// under the private workspace of the person who approved it, as their turn
// did. A participant's turn sees their own attachments/ and none of the
// owner's; when it ends the owner's are put back. The approved email send
// used to copy its attachments, and hand the workspace to the connector,
// with the owner's files in place: a participant's card naming a path under
// attachments/ sent the owner's private upload, and a card naming the
// participant's own upload failed with file not found.

package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// workspaceViewBroker records, at the moment of the call, the bytes of each
// attachment copy it was handed (the copies are removed once the call is
// over) and whether the owner's private upload was in the workspace.
type workspaceViewBroker struct {
	ownerFile string

	calls          int
	sent           []string
	ownerFileSeen  bool
	attachmentArgs any
}

func (b *workspaceViewBroker) CallMCP(_ context.Context, _, _ string, args map[string]any) (string, bool, error) {
	b.calls++
	b.sent = nil
	b.attachmentArgs = args["attachments"]
	atts, _ := args["attachments"].([]any)
	for _, a := range atts {
		path, _ := a.(map[string]any)["path"].(string)
		data, err := os.ReadFile(path)
		if err != nil {
			return "", false, err
		}
		b.sent = append(b.sent, string(data))
	}
	_, err := os.Stat(b.ownerFile)
	b.ownerFileSeen = err == nil
	return `{"ok":true}`, false, nil
}

type multiplayerApprovalFixture struct {
	srv       *Server
	broker    *workspaceViewBroker
	conv      *store.Conversation
	wsDir     string
	ownerFile string
	bobFile   string
}

// newMultiplayerApprovalFixture: Alice owns a Multiplayer conversation with a
// private upload; Bob's turn has uploaded one of his own, and has ended, so
// Bob's upload is in his stash and Alice's is back in the workspace.
func newMultiplayerApprovalFixture(t *testing.T, pool *sandbox.Pool) *multiplayerApprovalFixture {
	t.Helper()
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	st := newFakeChatStore()
	st.users["alice@reklaim.com"] = &store.User{Email: "alice@reklaim.com", Role: "member", TeamID: "reklaim"}
	st.users["bob@reklaim.com"] = &store.User{Email: "bob@reklaim.com", Role: "member", TeamID: "reklaim"}
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, "alice@reklaim.com", "Shared Deal Thread", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, "alice@reklaim.com", conv.ID, true, nil, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	conv, _ = st.Get(ctx, "alice@reklaim.com", conv.ID)
	wsDir, err := tools.EnsureWorkspaceDir(conv.ID)
	if err != nil {
		t.Fatalf("EnsureWorkspaceDir: %v", err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := &multiplayerApprovalFixture{
		conv:      conv,
		wsDir:     wsDir,
		ownerFile: filepath.Join(wsDir, uploadsDir, "slug1", "alice-secret.csv"),
		bobFile:   filepath.Join(wsDir, uploadsDir, "slug2", "bob-upload.csv"),
	}
	write(f.ownerFile, "alice_private_attachment")

	f.broker = &workspaceViewBroker{ownerFile: f.ownerFile}
	catalog := []mcp.ServerTool{{ServerName: "sendgrid", Tool: mcp.Tool{Name: "send_email"}}}
	var engine turnEngine = &approvalEngine{fakeEngine: &fakeEngine{}, broker: f.broker, catalog: catalog}
	if pool != nil {
		engine = &sandboxApprovalEngine{approvalEngine: engine.(*approvalEngine), pool: pool}
	}
	f.srv = New(&config.Config{EmailAttachmentDir: t.TempDir()}, engine, st)

	if err := f.srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	write(f.bobFile, "bob_private_attachment")
	f.srv.restoreTurnPrivateWorkspace(conv, "bob@reklaim.com")
	return f
}

// emailApproval is a send_email card staged by user's turn, attaching path
// (staging writes attachment paths absolute: MaterializeAttachmentPaths).
func (f *multiplayerApprovalFixture) emailApproval(t *testing.T, user, path string) *store.Approval {
	t.Helper()
	args, err := json.Marshal(map[string]any{
		"to_email": user, "subject": "s", "content": "c",
		"attachments": []any{map[string]any{"path": path}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &store.Approval{UserEmail: user, ConversationID: f.conv.ID, ToolName: "mcp_sendgrid_send_email", ArgsJSON: string(args)}
}

// The owner's private files are back in the workspace, and the participant's
// are in their stash, once the approval is over.
func (f *multiplayerApprovalFixture) assertOwnerViewRestored(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(f.ownerFile); err != nil || string(got) != "alice_private_attachment" {
		t.Fatalf("owner's upload after the approval = %q, %v; want it back in the workspace", got, err)
	}
	if _, err := os.Stat(f.bobFile); !os.IsNotExist(err) {
		t.Fatalf("participant's upload is still in the workspace after the approval: stat err = %v", err)
	}
}

func TestParticipantEmailApprovalCannotAttachOwnersPrivateUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t, nil)

	_, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.ownerFile))
	if err == nil || f.broker.calls != 0 {
		t.Fatalf("participant's card naming the owner's upload: err = %v, connector called %d times with %#v; want a refusal before the send", err, f.broker.calls, f.broker.attachmentArgs)
	}
	f.assertOwnerViewRestored(t)
}

func TestParticipantEmailApprovalSendsTheirOwnUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t, nil)

	if _, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.bobFile)); err != nil {
		t.Fatalf("participant's card naming their own upload: %v", err)
	}
	if len(f.broker.sent) != 1 || f.broker.sent[0] != "bob_private_attachment" {
		t.Fatalf("attachment bytes sent = %q, want the participant's upload", f.broker.sent)
	}
	if f.broker.ownerFileSeen {
		t.Fatal("the owner's upload was in the workspace while the participant's approved call ran")
	}
	f.assertOwnerViewRestored(t)

	// The workspace lock was let go: the participant's next approval runs.
	if _, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.bobFile)); err != nil {
		t.Fatalf("second approval: %v", err)
	}
}

func TestOwnerEmailApprovalSendsOwnersUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t, nil)

	if _, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "alice@reklaim.com", f.ownerFile)); err != nil {
		t.Fatalf("owner's card naming their own upload: %v", err)
	}
	if len(f.broker.sent) != 1 || f.broker.sent[0] != "alice_private_attachment" {
		t.Fatalf("attachment bytes sent = %q, want the owner's upload", f.broker.sent)
	}
	f.assertOwnerViewRestored(t)
}

// The owner's approval while a participant's turn is running waits for that
// turn to put the owner's files back, then sends the owner's upload: run
// mid-turn, it read the participant's view of the workspace.
func TestOwnerEmailApprovalWaitsForAParticipantsRunningTurn(t *testing.T) {
	f := newMultiplayerApprovalFixture(t, nil)
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	approval := f.emailApproval(t, "alice@reklaim.com", f.ownerFile)
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), approval)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the owner's approval ran during the participant's turn: err = %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	f.srv.restoreTurnPrivateWorkspace(f.conv, "bob@reklaim.com")
	if err := <-done; err != nil {
		t.Fatalf("owner's approval after the participant's turn: %v", err)
	}
	if len(f.broker.sent) != 1 || f.broker.sent[0] != "alice_private_attachment" {
		t.Fatalf("attachment bytes sent = %q, want the owner's upload", f.broker.sent)
	}
	f.assertOwnerViewRestored(t)
}

// An approved bash command keeps the participant's view too (the isolation
// moved out of the sandbox take, so this pins that it still covers bash).
func TestParticipantBashApprovalSeesOnlyTheirOwnUploads(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
	t.Cleanup(pool.Close)
	f := newMultiplayerApprovalFixture(t, pool)

	args, err := json.Marshal(tools.BashParams{Command: "cat " + f.bobFile + " && if [ -e " + f.ownerFile + " ]; then echo owner-visible; fi"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.srv.runStagedTool(context.Background(), &store.Approval{
		UserEmail: "bob@reklaim.com", ConversationID: f.conv.ID, ToolName: "bash", ArgsJSON: string(args),
	})
	if err != nil {
		t.Fatalf("participant's bash approval: %v", err)
	}
	var res struct {
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("bash result %q: %v", out, err)
	}
	if res.Stdout != "bob_private_attachment" {
		t.Fatalf("bash stdout = %q, want the participant's upload and not the owner's", res.Stdout)
	}
	f.assertOwnerViewRestored(t)
}
