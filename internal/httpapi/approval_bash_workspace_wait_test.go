//go:build fleet_host_executor

// Regression test: an approved bash call (and a workspace-file reference read,
// which takes its sandbox the same way: takeApprovalSandbox) waiting for
// another person's running turn to free a Multiplayer conversation's
// workspace stops waiting when its context ends. It used to take the
// conversation's workspace lock without looking at its context, so a Stop,
// the owner removing the participant from the chat, the approval's own
// timeout and account deletion (which cancels the approval and waits for it
// before it cancels the turn holding the lock) were all ignored until that
// turn ended, and then the revoked participant's private files were swapped
// into the workspace and the command ran anyway.

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/sandbox"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

func TestParticipantBashApprovalWaitingForAnotherTurnEndsWithItsContext(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	f := newMultiplayerApprovalFixture(t)
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
	t.Cleanup(pool.Close)
	f.srv.agent = &sandboxApprovalEngine{approvalEngine: f.srv.agent.(*approvalEngine), pool: pool}

	// Alice's (the owner's) turn holds the workspace.
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	marker := filepath.Join(f.wsDir, "bash-ran")
	approval := &store.Approval{
		UserEmail:      "bob@reklaim.com",
		ConversationID: f.conv.ID,
		ToolName:       "bash",
		ArgsJSON:       `{"command":"touch bash-ran"}`,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(ctx, approval)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the participant's approved bash ran during the owner's turn: err = %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("approval err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
		<-done
		t.Fatal("the approved bash kept waiting for the owner's turn after its context ended")
	}
	f.assertOwnerView(t)

	// The owner's turn ends. The abandoned wait must neither swap the
	// participant's files in nor run the command, and must not keep the
	// workspace from the next turn.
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
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the cancelled approval's command ran: stat err = %v", err)
	}
}

// Deleting an account stops its approved actions and waits for them before it
// stops its turns. A participant's approved bash waiting for the owner's turn
// to free the workspace used to ignore that stop, so the deletion ran out its
// drain time and answered 503 for as long as the owner's turn ran.
func TestAdminDeleteStopsAParticipantsBashApprovalWaitingForTheWorkspace(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	f := newAccountApprovalFixture(t)
	f.s.accountDrain = 3 * time.Second
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
	t.Cleanup(pool.Close)
	f.s.agent = &sandboxApprovalEngine{approvalEngine: f.s.agent.(*approvalEngine), pool: pool}

	ctx := context.Background()
	conv, err := f.st.CreateConversation(ctx, "owner@x.com", "t", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.SetConversationMultiplayer(ctx, "owner@x.com", conv.ID, true, []string{"u@x.com"}, nil); err != nil {
		t.Fatal(err)
	}
	card, err := f.st.CreateApproval(ctx, conv.ID, "u@x.com", "bash", "call-1", `{"command":"touch bash-ran"}`, 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	ownerConv, err := f.st.Get(ctx, "owner@x.com", conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The owner's turn holds the workspace for the whole test.
	if err := f.s.activateTurnPrivateWorkspace(ownerConv, "owner@x.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	t.Cleanup(func() { f.s.restoreTurnPrivateWorkspace(ownerConv, "owner@x.com") })

	approved := make(chan *httptest.ResponseRecorder, 1)
	go func() { approved <- f.approve(t, "u@x.com", conv.ID, card.ID, "once") }()
	waitFor(t, "the approved bash to start executing", func() bool {
		f.s.executingApprovals.mu.Lock()
		defer f.s.executingApprovals.mu.Unlock()
		return len(f.s.executingApprovals.m) > 0
	})

	if w := do(t, f.s.Routes(), http.MethodDelete, "/admin/users/u@x.com", nil, "boss@x.com"); w.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d body %q, want 204", w.Code, w.Body.String())
	}
	select {
	case <-approved:
	case <-time.After(5 * time.Second):
		t.Fatal("the approve request is still waiting for the owner's turn")
	}
	if _, err := os.Stat(filepath.Join(tools.WorkspaceDirForConversation(conv.ID), "bash-ran")); !os.IsNotExist(err) {
		t.Fatalf("the deleted account's approved command ran: stat err = %v", err)
	}
}
