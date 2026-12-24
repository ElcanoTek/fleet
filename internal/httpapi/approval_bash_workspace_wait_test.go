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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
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

// waitForWorkspaceWaiter waits until someone is blocked on convID's
// workspace lock while its holder keeps it: the lock's holder and at least one
// waiter both hold a reference on it.
func waitForWorkspaceWaiter(t *testing.T, s *Server, convID string) {
	t.Helper()
	waitFor(t, "an approval to wait for the conversation's workspace", func() bool {
		s.workspaceLocks.mu.Lock()
		defer s.workspaceLocks.mu.Unlock()
		l := s.workspaceLocks.m[convID]
		return l != nil && l.refs >= 2
	})
}

// Deleting an account stops its approved actions and waits for them before it
// stops its turns. An approved bash waiting for a turn to free the workspace
// used to ignore that stop, so the deletion ran out its drain time and
// answered 503: for as long as another person's turn ran (a participant's
// approval in the owner's chat), and every time when the turn was the
// account's own, which the deletion only stops after the approval has ended.
func TestAdminDeleteStopsABashApprovalWaitingForTheWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner string
	}{
		{"a participant's, waiting for the owner's turn", "owner@x.com"},
		{"the account's own, waiting for its own running turn", "u@x.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
			t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
			f := newAccountApprovalFixture(t)
			f.s.accountDrain = 3 * time.Second
			pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
			t.Cleanup(pool.Close)
			f.s.agent = &sandboxApprovalEngine{approvalEngine: f.s.agent.(*approvalEngine), pool: pool}

			ctx := context.Background()
			conv, err := f.st.CreateConversation(ctx, tc.owner, "t", "victoria", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.owner != "u@x.com" {
				if _, err := f.st.SetConversationMultiplayer(ctx, tc.owner, conv.ID, true, []string{"u@x.com"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			card, err := f.st.CreateApproval(ctx, conv.ID, "u@x.com", "bash", "call-1", `{"command":"touch bash-ran"}`, 0, store.ApprovalSeat{})
			if err != nil {
				t.Fatal(err)
			}
			ownerConv, err := f.st.Get(ctx, tc.owner, conv.ID)
			if err != nil {
				t.Fatal(err)
			}
			// The owner's turn holds the workspace. When the owner is the
			// account being deleted, it is a registered running turn, which
			// the deletion stops: stopping it frees the workspace and ends it.
			if err := f.s.activateTurnPrivateWorkspace(ownerConv, tc.owner); err != nil {
				t.Fatalf("activateTurnPrivateWorkspace: %v", err)
			}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { f.s.restoreTurnPrivateWorkspace(ownerConv, tc.owner) }) }
			t.Cleanup(release)
			if tc.owner == "u@x.com" {
				var token atomic.Uint64
				_, _, tok, ok := f.s.registerTurn(conv.ID, func() {
					go func() {
						release()
						f.s.finishTurn(conv.ID, token.Load())
					}()
				})
				if !ok {
					t.Fatal("registerTurn refused")
				}
				token.Store(tok)
			}

			approved := make(chan *httptest.ResponseRecorder, 1)
			go func() { approved <- f.approve(t, "u@x.com", conv.ID, card.ID, "once") }()
			waitForWorkspaceWaiter(t, f.s, conv.ID)

			if w := do(t, f.s.Routes(), http.MethodDelete, "/admin/users/u@x.com", nil, "boss@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("delete: status %d body %q, want 204", w.Code, w.Body.String())
			}
			select {
			case w := <-approved:
				if w.Code == http.StatusOK && strings.Contains(w.Body.String(), `"is_err":false`) {
					t.Fatalf("the approve request reports the stopped command as a success: %s", w.Body.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the approve request is still waiting for the workspace")
			}
			if _, err := os.Stat(filepath.Join(tools.WorkspaceDirForConversation(conv.ID), "bash-ran")); !os.IsNotExist(err) {
				t.Fatalf("the deleted account's approved command ran: stat err = %v", err)
			}
		})
	}
}

// A participant removed from a Multiplayer chat while their approved bash
// waits for the owner's turn is refused once the turn ends, even when the
// removal's cancellation of the approval never reached it (it can be skipped:
// a failed lookup leaves a chat as it is). Their files are put back and the
// command does not run.
func TestBashApprovalRefusedWhenItsApproverLostAccessDuringTheWait(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	f := newMultiplayerApprovalFixture(t)
	pool := sandbox.NewPool(sandbox.PoolConfig{Mode: sandbox.ModeHost, EgressProxy: sandbox.NewEgressProxy()})
	t.Cleanup(pool.Close)
	f.srv.agent = &sandboxApprovalEngine{approvalEngine: f.srv.agent.(*approvalEngine), pool: pool}
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	for _, tc := range []struct {
		name     string
		approval *store.Approval
	}{
		{"bash", &store.Approval{UserEmail: "bob@reklaim.com", ConversationID: f.conv.ID, ToolName: "bash", ArgsJSON: `{"command":"touch bash-ran"}`}},
		{"email attachment copy", f.emailApproval(t, "bob@reklaim.com", f.bobFile)},
	} {
		done := make(chan error, 1)
		go func() {
			_, err := f.srv.runStagedTool(context.Background(), tc.approval)
			done <- err
		}()
		waitForWorkspaceWaiter(t, f.srv, f.conv.ID)
		if _, err := f.st.SetConversationMultiplayer(context.Background(), "alice@reklaim.com", f.conv.ID, false, nil, nil); err != nil {
			t.Fatal(err)
		}
		f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
		select {
		case err := <-done:
			if !errors.Is(err, errApproverLostAccess) {
				t.Fatalf("%s: approval err = %v, want errApproverLostAccess", tc.name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the approval is still waiting", tc.name)
		}
		f.assertOwnerView(t)
		if _, err := f.st.SetConversationMultiplayer(context.Background(), "alice@reklaim.com", f.conv.ID, true, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
			t.Fatalf("activateTurnPrivateWorkspace: %v", err)
		}
	}
	f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
	if _, err := os.Stat(filepath.Join(f.wsDir, "bash-ran")); !os.IsNotExist(err) {
		t.Fatalf("the removed participant's command ran: stat err = %v", err)
	}
	if f.broker.calls != 0 {
		t.Fatalf("connector called %d times, want none", f.broker.calls)
	}
}

// A Stop pressed on a stoppable card (critical_tool_stop) whose call reads a
// workspace-file reference ends its wait for a turn holding the workspace:
// nothing is read or sent, and the outcome is "stopped before send". The Stop
// used to be noticed only after the turn ended and the file had been read.
func TestStoppedFileReferenceApprovalStopsWaitingForTheWorkspace(t *testing.T) {
	f := newFileReferenceFixture(t)
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"create_job"},
		CriticalToolStop:     []string{"create_job"},
	})
	approval := f.approval(t, 0, len(f.data))
	approval.ID = "appr-stop-wait"
	if !approvalStoppable(approval.ToolName) {
		t.Fatal("fixture: create_job is not stoppable")
	}
	h := f.srv.armApprovalStop(approval.ID)
	defer f.srv.disarmApprovalStop(approval.ID)

	conv, err := f.srv.getOwnedOrMultiplayerConversation(context.Background(), "u@x.com", f.conv)
	if err != nil || conv == nil {
		t.Fatalf("conversation: %v, %v", conv, err)
	}
	if err := f.srv.activateTurnPrivateWorkspace(conv, "u@x.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { f.srv.restoreTurnPrivateWorkspace(conv, "u@x.com") }) }
	t.Cleanup(release)

	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), approval)
		done <- err
	}()
	waitForWorkspaceWaiter(t, f.srv, f.conv)
	h.stop()
	select {
	case err := <-done:
		if !errors.Is(err, errStoppedBeforeSend) {
			t.Fatalf("approval err = %v, want errStoppedBeforeSend", err)
		}
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("the stopped approval kept waiting for the turn holding the workspace")
	}
	if f.broker.tool != "" {
		t.Fatalf("the stopped call was sent to %s", f.broker.tool)
	}
}
