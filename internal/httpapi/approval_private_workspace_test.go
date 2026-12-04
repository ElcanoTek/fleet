// Regression tests: an approved email's attachments are copied from its
// Multiplayer conversation's workspace as the approver's turn saw it. A
// participant's turn sees their own attachments/ and user skills and none of
// the owner's; when it ends the owner's are put back. The approved send used
// to copy its attachments with the owner's files in place, whoever approved
// it: a participant's card naming a path under attachments/ sent the owner's
// private upload, and a card naming the participant's own upload failed with
// file not found. A card's email preview, built again on every reload,
// inlined the owner's private images into a participant's card the same way.

package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

// multiplayerCardStore keeps each person's pending approval cards, for a
// reload of the conversation.
type multiplayerCardStore struct {
	*skillsFakeStore
	pending []store.Approval
}

func (m *multiplayerCardStore) ListPendingApprovals(_ context.Context, user, convID string) ([]store.Approval, error) {
	var out []store.Approval
	for _, a := range m.pending {
		if a.UserEmail == user && a.ConversationID == convID {
			out = append(out, a)
		}
	}
	return out, nil
}

type multiplayerApprovalFixture struct {
	srv        *Server
	st         *multiplayerCardStore
	broker     *attachmentBytesBroker
	conv       *store.Conversation
	wsDir      string
	ownerFile  string
	ownerSkill string
	bobFile    string
	bobSkill   string
}

// newMultiplayerApprovalFixture: Alice owns a Multiplayer conversation with a
// private upload and a personal skill; Bob has a personal skill of his own,
// and his turn has uploaded a file and ended, so Bob's upload is in his
// stash, his skill is no longer in the workspace, and Alice's files are back.
func newMultiplayerApprovalFixture(t *testing.T) *multiplayerApprovalFixture {
	t.Helper()
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	st := &multiplayerCardStore{skillsFakeStore: &skillsFakeStore{fakeChatStore: newFakeChatStore()}}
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
		st:         st,
		conv:       conv,
		wsDir:      wsDir,
		ownerFile:  filepath.Join(wsDir, uploadsDir, "slug1", "alice-secret.csv"),
		ownerSkill: filepath.Join(wsDir, userSkillsRoot, "alice-playbook", "SKILL.md"),
		bobFile:    filepath.Join(wsDir, uploadsDir, "slug2", "bob-upload.csv"),
		bobSkill:   filepath.Join(wsDir, userSkillsRoot, "bob-playbook", "SKILL.md"),
	}
	write(f.ownerFile, "alice_private_attachment")
	for _, sk := range []struct{ user, name, body string }{
		{"alice@reklaim.com", "alice-playbook", "alice_private_skill_body"},
		{"bob@reklaim.com", "bob-playbook", "bob_private_skill_body"},
	} {
		if _, err := st.CreateUserSkill(ctx, sk.user, sk.name, "checklist", sk.body); err != nil {
			t.Fatalf("CreateUserSkill: %v", err)
		}
	}

	f.broker = &attachmentBytesBroker{}
	catalog := []mcp.ServerTool{{ServerName: "sendgrid", Tool: mcp.Tool{Name: "send_email"}}}
	f.srv = New(&config.Config{EmailAttachmentDir: t.TempDir()}, &approvalEngine{fakeEngine: &fakeEngine{}, broker: f.broker, catalog: catalog}, st)
	f.srv.isMember = allowAllMembers(st)

	// Alice's turn materialized her skill; Bob's turn materialized his and
	// staged an upload, then ended.
	f.srv.materializeUserSkills(ctx, "alice@reklaim.com", conv.ID)
	if err := f.srv.activateTurnPrivateWorkspace(conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	f.srv.materializeUserSkills(ctx, "bob@reklaim.com", conv.ID)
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
	if got, err := os.ReadFile(f.ownerSkill); err != nil || !strings.Contains(string(got), "alice_private_skill_body") {
		t.Fatalf("owner's skill = %q, %v; want it in the workspace", got, err)
	}
	if _, err := os.Stat(f.bobSkill); !os.IsNotExist(err) {
		t.Fatalf("participant's skill is in the workspace: stat err = %v", err)
	}
	if _, err := os.Stat(f.bobFile); !os.IsNotExist(err) {
		t.Fatalf("participant's upload is in the workspace: stat err = %v", err)
	}
}

func TestParticipantEmailApprovalCannotAttachOwnersPrivateUpload(t *testing.T) {
	for _, owners := range []string{"upload", "skill"} {
		t.Run(owners, func(t *testing.T) {
			f := newMultiplayerApprovalFixture(t)
			path := f.ownerFile
			if owners == "skill" {
				path = f.ownerSkill
			}
			_, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", path))
			if err == nil || f.broker.calls != 0 {
				t.Fatalf("participant's card naming the owner's %s: err = %v, connector called %d times with %#v; want a refusal before the send", owners, err, f.broker.calls, f.broker.attachmentArgs)
			}
			f.assertOwnerView(t)
		})
	}
}

// A participant's personal skills are removed from the workspace when their
// turn ends; their approval puts them back, as their turn had them.
func TestParticipantEmailApprovalSendsTheirOwnSkill(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)

	if _, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.bobSkill)); err != nil {
		t.Fatalf("participant's card naming their own skill: %v", err)
	}
	if len(f.broker.sent) != 1 || !strings.Contains(f.broker.sent[0], "bob_private_skill_body") {
		t.Fatalf("attachment bytes sent = %q, want the participant's skill", f.broker.sent)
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

// A participant's approval waiting for the owner's running turn gives up when
// its context ends (a Stop, or the owner removing them from the chat), and
// swaps nothing: the owner's files stay in place, and the workspace is free
// for the next turn once the owner's ends.
func TestParticipantApprovalWaitingForAnotherTurnEndsWithItsContext(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	approval := f.emailApproval(t, "bob@reklaim.com", f.bobFile)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(ctx, approval)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the participant's approval ran during the owner's turn: err = %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("approval err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the approval kept waiting after its context ended")
	}
	if f.broker.calls != 0 {
		t.Fatalf("connector called %d times, want none", f.broker.calls)
	}
	f.assertOwnerView(t)

	f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
	next := make(chan error, 1)
	go func() { next <- f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com") }()
	select {
	case err := <-next:
		if err != nil {
			t.Fatalf("next turn: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the next turn cannot take the workspace: the abandoned wait kept it")
	}
	f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
	f.assertOwnerView(t)
}

// A card's email preview is built again on every reload, after the turn that
// staged it has put the owner's files back. It inlines an image from
// attachments/ only for the person whose files are there: a participant's
// card naming a path there gets no image (it used to get the owner's private
// file), while an image the agent wrote elsewhere in the workspace is inlined
// as before, and the owner's own card still inlines the owner's upload.
func TestCardPreviewInlinesPrivateImagesOnlyForTheirOwner(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
	chart := filepath.Join(f.wsDir, "chart.png")
	if err := os.WriteFile(chart, []byte("shared_chart_bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	card := func(user, id string) store.Approval {
		args, err := json.Marshal(map[string]any{
			"to_email": user, "subject": "s",
			"content": `<img src="cid:private"><img src="cid:chart">`,
			"inline_attachments": []any{
				map[string]any{"cid": "private", "path": f.ownerFile},
				map[string]any{"cid": "chart", "path": chart},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return store.Approval{ID: id, UserEmail: user, ConversationID: f.conv.ID, ToolName: "mcp_sendgrid_send_email", ArgsJSON: string(args), Status: "pending"}
	}
	f.st.pending = []store.Approval{card("bob@reklaim.com", "ap-bob"), card("alice@reklaim.com", "ap-alice")}
	preview := func(user string) string {
		t.Helper()
		w := doAuthedJSONRequest(t, f.srv, http.MethodGet, "/conversations/"+f.conv.ID, user, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET as %s = %d %s", user, w.Code, w.Body.String())
		}
		var body struct {
			Pending []struct {
				Summary struct {
					Content string `json:"content"`
				} `json:"summary"`
			} `json:"pending_approvals"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Pending) != 1 {
			t.Fatalf("GET as %s: %d cards, %v", user, len(body.Pending), err)
		}
		return body.Pending[0].Summary.Content
	}
	owners := base64.StdEncoding.EncodeToString([]byte("alice_private_attachment"))
	shared := base64.StdEncoding.EncodeToString([]byte("shared_chart_bytes"))

	if got := preview("bob@reklaim.com"); strings.Contains(got, owners) || !strings.Contains(got, shared) || !strings.Contains(got, "cid:private") {
		t.Fatalf("participant's preview = %q; want the shared chart inlined and the owner's upload left out", got)
	}
	if got := preview("alice@reklaim.com"); !strings.Contains(got, owners) || !strings.Contains(got, shared) {
		t.Fatalf("owner's preview = %q; want the owner's upload and the shared chart inlined", got)
	}
}
