// Regression tests: an approved email's attachments are copied from its
// Multiplayer conversation's workspace as the approver's turn saw it. A
// participant's turn sees their own attachments/ and none of the owner's;
// when it ends the owner's are put back. The approved send used to copy its
// attachments with the owner's files in place, whoever approved it: a
// participant's card naming a path under attachments/ sent the owner's
// private upload, and a card naming the participant's own upload failed with
// file not found.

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
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// attachmentBytesBroker records the bytes of each attachment copy it was
// handed, read at the moment of the call (the copies are removed once the
// call is over).
type attachmentBytesBroker struct {
	calls          int
	sent           []string
	attachmentArgs any
}

func (b *attachmentBytesBroker) CallMCP(_ context.Context, _, _ string, args map[string]any) (string, bool, error) {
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
	return `{"ok":true}`, false, nil
}

type multiplayerApprovalFixture struct {
	srv       *Server
	broker    *attachmentBytesBroker
	conv      *store.Conversation
	ownerFile string
	bobFile   string
}

// newMultiplayerApprovalFixture: Alice owns a Multiplayer conversation with a
// private upload; Bob's turn has uploaded one of his own, and has ended, so
// Bob's upload is in his stash and Alice's is back in the workspace.
func newMultiplayerApprovalFixture(t *testing.T) *multiplayerApprovalFixture {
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
		ownerFile: filepath.Join(wsDir, uploadsDir, "slug1", "alice-secret.csv"),
		bobFile:   filepath.Join(wsDir, uploadsDir, "slug2", "bob-upload.csv"),
	}
	write(f.ownerFile, "alice_private_attachment")

	f.broker = &attachmentBytesBroker{}
	catalog := []mcp.ServerTool{{ServerName: "sendgrid", Tool: mcp.Tool{Name: "send_email"}}}
	f.srv = New(&config.Config{EmailAttachmentDir: t.TempDir()}, &approvalEngine{fakeEngine: &fakeEngine{}, broker: f.broker, catalog: catalog}, st)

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

// sendsOnly runs approval and checks the connector was handed exactly want.
// An approval left waiting for the workspace fails rather than hangs.
func (f *multiplayerApprovalFixture) sendsOnly(t *testing.T, approval *store.Approval, want string) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), approval)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("approval: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the approval is still waiting for the conversation's workspace")
	}
	if len(f.broker.sent) != 1 || f.broker.sent[0] != want {
		t.Fatalf("attachment bytes sent = %q, want %q", f.broker.sent, want)
	}
}

// assertOwnerView: the owner's private files are in the workspace, and the
// participant's are in their stash.
func (f *multiplayerApprovalFixture) assertOwnerView(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(f.ownerFile); err != nil || string(got) != "alice_private_attachment" {
		t.Fatalf("owner's upload = %q, %v; want it in the workspace", got, err)
	}
	if _, err := os.Stat(f.bobFile); !os.IsNotExist(err) {
		t.Fatalf("participant's upload is in the workspace: stat err = %v", err)
	}
}

func TestParticipantEmailApprovalCannotAttachOwnersPrivateUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)

	_, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.ownerFile))
	if err == nil || f.broker.calls != 0 {
		t.Fatalf("participant's card naming the owner's upload: err = %v, connector called %d times with %#v; want a refusal before the send", err, f.broker.calls, f.broker.attachmentArgs)
	}
	f.assertOwnerView(t)
}

func TestParticipantEmailApprovalSendsTheirOwnUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)

	f.sendsOnly(t, f.emailApproval(t, "bob@reklaim.com", f.bobFile), "bob_private_attachment")
	f.assertOwnerView(t)

	// The workspace was let go: the participant's next approval runs.
	f.sendsOnly(t, f.emailApproval(t, "bob@reklaim.com", f.bobFile), "bob_private_attachment")
}

func TestOwnerEmailApprovalSendsOwnersUpload(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)

	f.sendsOnly(t, f.emailApproval(t, "alice@reklaim.com", f.ownerFile), "alice_private_attachment")
	f.assertOwnerView(t)
}

// An approval decided while the approver's own turn runs executes then, in
// that turn's view, rather than waiting for the turn to end
// (TestApprovalResume_RunningTurnQueuesTheResume pins the same for any card).
func TestEmailApprovalSharesTheApproversOwnRunningTurn(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		f := newMultiplayerApprovalFixture(t)
		if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
			t.Fatalf("activateTurnPrivateWorkspace: %v", err)
		}
		f.sendsOnly(t, f.emailApproval(t, "alice@reklaim.com", f.ownerFile), "alice_private_attachment")
		f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
		f.assertOwnerView(t)
	})
	t.Run("participant", func(t *testing.T) {
		f := newMultiplayerApprovalFixture(t)
		if err := f.srv.activateTurnPrivateWorkspace(f.conv, "bob@reklaim.com"); err != nil {
			t.Fatalf("activateTurnPrivateWorkspace: %v", err)
		}
		f.sendsOnly(t, f.emailApproval(t, "bob@reklaim.com", f.bobFile), "bob_private_attachment")
		// Still the participant's turn: the owner's upload stays out.
		if _, err := os.Stat(f.ownerFile); !os.IsNotExist(err) {
			t.Fatalf("the owner's upload came back during the participant's turn: stat err = %v", err)
		}
		f.srv.restoreTurnPrivateWorkspace(f.conv, "bob@reklaim.com")
		f.assertOwnerView(t)
	})
}

// The owner's approval while a participant's turn is running waits for that
// turn to put the owner's files back, then sends the owner's upload: run
// mid-turn, it read the participant's view of the workspace.
func TestOwnerEmailApprovalWaitsForAParticipantsRunningTurn(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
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
	f.assertOwnerView(t)
}
