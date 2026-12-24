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
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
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
	// Every access lookup for Bob notes whether his view was already in the
	// workspace: it must never be, so the re-check runs before the swap.
	var swappedBeforeCheck atomic.Bool
	f.srv.store = &accessLookupWitness{multiplayerCardStore: f.st, onLookup: func(user string) {
		if user != "bob@reklaim.com" {
			return
		}
		f.srv.inflightMu.Lock()
		published := f.srv.activeParticipantWorkspaces[f.conv.ID] != ""
		f.srv.inflightMu.Unlock()
		if _, err := os.Stat(f.bobFile); err == nil || published {
			swappedBeforeCheck.Store(true)
		}
	}}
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
	if swappedBeforeCheck.Load() {
		t.Fatal("the removed participant's files were swapped in (or their view published) before their access was read again")
	}
}

// accessLookupWitness calls onLookup with the user of every Multiplayer
// access lookup before answering it.
type accessLookupWitness struct {
	*multiplayerCardStore
	onLookup func(user string)
}

func (w *accessLookupWitness) GetMultiplayerConversation(ctx context.Context, user, convID string) (*store.Conversation, error) {
	w.onLookup(user)
	return w.multiplayerCardStore.GetMultiplayerConversation(ctx, user, convID)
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
	// Another person's turn holds the workspace with their view, which the
	// approval cannot share (it would share one of the approver's own).
	if err := f.srv.activateTurnPrivateWorkspace(conv, "other@x.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { f.srv.restoreTurnPrivateWorkspace(conv, "other@x.com") }) }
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
		assertPlainlyStoppedBeforeSend(t, err)
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("the stopped approval kept waiting for the turn holding the workspace")
	}
	if f.broker.tool != "" {
		t.Fatalf("the stopped call was sent to %s", f.broker.tool)
	}
}

// An approved call whose arguments reference a workspace file, approved while
// a turn of its approver's own is running, reads the file through the view
// that turn holds (the one the approval would activate) and is sent at once,
// as an approved email's attachments are. It used to wait for that turn to
// end, inside the call's own budget (60 s by default), so a turn running
// longer failed the approved call with "not sent", and a turn ending just in
// time left the call only what remained of its budget.
func TestFileReferenceApprovalSharesItsApproversRunningTurn(t *testing.T) {
	f := newFileReferenceFixture(t)
	conv, err := f.srv.getOwnedOrMultiplayerConversation(context.Background(), "u@x.com", f.conv)
	if err != nil || conv == nil {
		t.Fatalf("conversation: %v, %v", conv, err)
	}
	// The approver's own turn holds the workspace for the whole test.
	if err := f.srv.activateTurnPrivateWorkspace(conv, "u@x.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { f.srv.restoreTurnPrivateWorkspace(conv, "u@x.com") }) }
	t.Cleanup(release)

	approval := f.approval(t, 7, 11)
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), approval)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runStagedTool: %v", err)
		}
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("the approved call waited for its approver's own running turn to end")
	}
	want := base64.StdEncoding.EncodeToString(f.data[7:18])
	if got := f.broker.args["content_base64"]; got != want {
		t.Fatalf("content_base64 = %#v, want base64 of the referenced window %q", got, want)
	}
	// The turn still holds the workspace with its own view, and its end
	// releases it for the next turn.
	if f.srv.isParticipantWorkspaceActive(f.conv, "u@x.com") {
		t.Fatal("the approval left a participant's view in the owner's running turn")
	}
	release()
	next := make(chan error, 1)
	go func() { next <- f.srv.activateTurnPrivateWorkspace(conv, "u@x.com") }()
	select {
	case err := <-next:
		if err != nil {
			t.Fatalf("next turn: %v", err)
		}
		f.srv.restoreTurnPrivateWorkspace(conv, "u@x.com")
	case <-time.After(5 * time.Second):
		t.Fatal("the next turn cannot take the workspace after the shared read")
	}
}

// An approval that would share its approver's running turn waits for the
// conversation's swap lock while another approval reads through that same
// view (it holds the lock for its read). That wait ends with the approval's
// context: it used to block without looking at it, so a Stop, a revocation
// or an account deletion (which cancels the approval and waits for it, 15 s
// at most) all waited out the other read.
func TestApprovalWaitingToShareAHeldViewEndsWithItsContext(t *testing.T) {
	f := newFileReferenceFixture(t)
	conv, err := f.srv.getOwnedOrMultiplayerConversation(context.Background(), "u@x.com", f.conv)
	if err != nil || conv == nil {
		t.Fatalf("conversation: %v, %v", conv, err)
	}
	if err := f.srv.activateTurnPrivateWorkspace(conv, "u@x.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	t.Cleanup(func() { f.srv.restoreTurnPrivateWorkspace(conv, "u@x.com") })
	// Another approval is reading through the turn's view.
	var unlockOnce sync.Once
	reading := f.srv.workspaceSwapLocks.lock(f.conv)
	unlock := func() { unlockOnce.Do(reading) }
	t.Cleanup(unlock)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(ctx, f.approval(t, 0, len(f.data)))
		done <- err
	}()
	waitFor(t, "the approval to wait for the swap lock", func() bool {
		f.srv.workspaceSwapLocks.mu.Lock()
		defer f.srv.workspaceSwapLocks.mu.Unlock()
		l := f.srv.workspaceSwapLocks.m[f.conv]
		return l != nil && l.refs >= 2
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("approval err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		unlock()
		<-done
		t.Fatal("the cancelled approval kept waiting for another approval's read")
	}
	if f.broker.tool != "" {
		t.Fatalf("the cancelled call was sent to %s", f.broker.tool)
	}
	// The abandoned wait does not keep the lock once the read ends.
	unlock()
	if !f.srv.heldViewIs(conv, "u@x.com") {
		t.Fatal("the turn lost its view")
	}
	joined, ok, err := f.srv.joinHeldPrivateWorkspace(context.Background(), conv, "u@x.com")
	if err != nil || !ok {
		t.Fatalf("join after the read: ok = %v, err = %v", ok, err)
	}
	joined()
}

// An approval that shares its approver's own running turn reads access again
// once it holds the swap lock, as an approval that activates its view does:
// a participant removed from the chat while their turn runs is refused, even
// when the revocation's cancel never reached the approval, and nothing of
// theirs is sent.
func TestApprovalSharingAHeldViewRefusedWhenItsApproverLostAccess(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "bob@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	defer f.srv.restoreTurnPrivateWorkspace(f.conv, "bob@reklaim.com")
	// Another approval of Bob's is reading through his turn's view; his card
	// waits for it, and Bob is removed from the chat meanwhile.
	reading := f.srv.workspaceSwapLocks.lock(f.conv.ID)
	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), f.emailApproval(t, "bob@reklaim.com", f.bobFile))
		done <- err
	}()
	waitFor(t, "the approval to wait for the swap lock", func() bool {
		f.srv.workspaceSwapLocks.mu.Lock()
		defer f.srv.workspaceSwapLocks.mu.Unlock()
		l := f.srv.workspaceSwapLocks.m[f.conv.ID]
		return l != nil && l.refs >= 2
	})
	if _, err := f.st.SetConversationMultiplayer(context.Background(), "alice@reklaim.com", f.conv.ID, false, nil, nil); err != nil {
		reading()
		t.Fatal(err)
	}
	reading()
	select {
	case err := <-done:
		if !errors.Is(err, errApproverLostAccess) {
			t.Fatalf("approval err = %v, want errApproverLostAccess", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the approval is still waiting")
	}
	if f.broker.calls != 0 {
		t.Fatalf("connector called %d times, want none", f.broker.calls)
	}
}

// blockingScopeEngine holds every approval scope open until its context ends,
// as a seat server that is slow to spawn does, then fails with failure (or
// the context's error when failure is nil): a hosted connection's lookup, for
// one, turns the cancel into an unrelated error.
type blockingScopeEngine struct {
	*approvalEngine
	entered chan struct{}
	once    sync.Once
	failure error
}

func (e *blockingScopeEngine) OpenApprovalMCPScope(ctx context.Context, _ agentcore.MCPSelection, _ string, _ agentcore.MCPUserIdentity) (*agent.MCPScope, error) {
	e.once.Do(func() { close(e.entered) })
	<-ctx.Done()
	if e.failure != nil {
		return nil, e.failure
	}
	return nil, ctx.Err()
}

// A Stop pressed while a stoppable card's seat server is still being opened
// ends the open: nothing was sent, it does not wait out the open's own
// allowance (approvalScopeOpenTimeout, 30 s) first, and the outcome is plainly
// stopped before send, whatever error the interrupted open surfaced.
func TestStoppedApprovalStopsWaitingForItsScopeToOpen(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"the open returns the cancel", nil},
		{"the open turns the cancel into another error", errors.New(`unknown MCP server "lens"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFileReferenceFixture(t)
			t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
			agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
				CriticalToolSuffixes: []string{"create_job"},
				CriticalToolStop:     []string{"create_job"},
			})
			engine := &blockingScopeEngine{approvalEngine: f.srv.agent.(*sandboxApprovalEngine).approvalEngine, entered: make(chan struct{}), failure: tc.failure}
			f.srv.agent = engine
			approval := f.approval(t, 0, len(f.data))
			approval.ID = "appr-stop-open"
			approval.MCPServer = "lens"
			h := f.srv.armApprovalStop(approval.ID)
			defer f.srv.disarmApprovalStop(approval.ID)

			done := make(chan error, 1)
			go func() {
				_, err := f.srv.runStagedTool(context.Background(), approval)
				done <- err
			}()
			select {
			case <-engine.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the approval never began opening its scope")
			}
			h.stop()
			select {
			case err := <-done:
				assertPlainlyStoppedBeforeSend(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("the stopped approval kept waiting for its scope to open")
			}
			if f.broker.tool != "" {
				t.Fatalf("the stopped call was sent to %s", f.broker.tool)
			}
		})
	}
}

// A Stop that closed before the context was derived cancels it at once, not
// whenever the watcher goroutine first runs: a caller reading ctx.Err() right
// away must already see it.
func TestStopCancelsContextAlreadyStopped(t *testing.T) {
	stop := make(chan struct{})
	close(stop)
	for range 1000 {
		ctx, cancel := stopCancelsContext(context.Background(), stop)
		if ctx.Err() == nil {
			cancel()
			t.Fatal("a context derived after the Stop was not cancelled yet")
		}
		cancel()
	}
	open := make(chan struct{})
	ctx, cancel := stopCancelsContext(context.Background(), open)
	defer cancel()
	if ctx.Err() != nil {
		t.Fatal("a context with no Stop yet is cancelled")
	}
	close(open)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a later Stop did not cancel the context")
	}
}

// An approval whose context has ended (a Stop already accepted) does not join
// a turn that holds the workspace with the approver's own view: joining never
// waits, so it would otherwise never look at the context and go on to copy
// the files.
func TestCancelledApprovalDoesNotJoinAHeldView(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	defer f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	restore, err := f.srv.isolateApprovalWorkspace(ctx, f.emailApproval(t, "alice@reklaim.com", f.ownerFile))
	if err == nil {
		restore()
		t.Fatal("a cancelled approval joined the owner's running turn")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Only the approval's own end and a lost access are returned as they are; a
// filesystem failure (which names host paths) is redacted even when it is
// returned while the approval's context is being cancelled.
func TestPassApprovalWorkspaceError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		pass bool
	}{
		{context.Canceled, true},
		{context.DeadlineExceeded, true},
		{fmt.Errorf("wrapped: %w", context.Canceled), true},
		{errApproverLostAccess, true},
		{&os.PathError{Op: "rename", Path: "/var/lib/fleet/workspaces/c1/attachments", Err: os.ErrPermission}, false},
		{tools.ErrWorkspaceDirLink, false},
		{errors.New("invalid conversation id"), false},
	} {
		if got := passApprovalWorkspaceError(tc.err); got != tc.pass {
			t.Errorf("passApprovalWorkspaceError(%v) = %v, want %v", tc.err, got, tc.pass)
		}
	}
}

// assertPlainlyStoppedBeforeSend: the outcome of a call stopped before it was
// sent says so and nothing else; a preparation step the Stop itself ended is
// not reported as a setup failure ("preparing it had failed too").
func assertPlainlyStoppedBeforeSend(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errStoppedBeforeSend) || err.Error() != errStoppedBeforeSend.Error() {
		t.Fatalf("approval err = %v, want exactly %q", err, errStoppedBeforeSend)
	}
}

// A Stop pressed while a stoppable email card copies its attachments, waiting
// for another person's turn to free the workspace, ends the wait and is
// reported plainly as stopped before send.
func TestStoppedEmailApprovalStopsWaitingToCopyItsAttachments(t *testing.T) {
	f := newMultiplayerApprovalFixture(t)
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"send_email"},
		CriticalToolStop:     []string{"send_email"},
	})
	approval := f.emailApproval(t, "bob@reklaim.com", f.bobFile)
	approval.ID = "appr-stop-email"
	if !approvalStoppable(approval.ToolName) {
		t.Fatal("fixture: send_email is not stoppable")
	}
	h := f.srv.armApprovalStop(approval.ID)
	defer f.srv.disarmApprovalStop(approval.ID)
	if err := f.srv.activateTurnPrivateWorkspace(f.conv, "alice@reklaim.com"); err != nil {
		t.Fatalf("activateTurnPrivateWorkspace: %v", err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { f.srv.restoreTurnPrivateWorkspace(f.conv, "alice@reklaim.com") }) }
	t.Cleanup(release)

	done := make(chan error, 1)
	go func() {
		_, err := f.srv.runStagedTool(context.Background(), approval)
		done <- err
	}()
	waitForWorkspaceWaiter(t, f.srv, f.conv.ID)
	h.stop()
	select {
	case err := <-done:
		assertPlainlyStoppedBeforeSend(t, err)
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("the stopped email kept waiting for the turn holding the workspace")
	}
	if f.broker.calls != 0 {
		t.Fatalf("connector called %d times, want none", f.broker.calls)
	}
	f.assertOwnerView(t)
}
