package httpapi

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpbroker"
	"github.com/ElcanoTek/fleet/internal/store"
)

// These tests cover deleting an account while an action it approved is still
// being executed: the deletion stops the action and waits for its outcome
// before anything is deleted, and no approved action starts for the account
// once the deletion has begun.

// heldCallServer is an MCP server that holds every call until fleet stops or
// cancels it.
type heldCallServer struct {
	mcpbroker.Backend
	once    sync.Once
	entered chan struct{}
	// finish, when set, holds every call until it is closed, whatever stops
	// or cancels it: a server still finishing its current step after a Stop.
	finish chan struct{}
}

func (c *heldCallServer) CallMCP(ctx context.Context, _, _ string, _ map[string]any) (string, bool, error) {
	c.once.Do(func() { close(c.entered) })
	if c.finish != nil {
		<-c.finish
		return `{"success":true}`, false, nil
	}
	select {
	case <-mcp.StopSignal(ctx):
		return `{"success":true,"stopped_reason":"stopped_by_user"}`, false, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

// accountApprovalFixture is an administrator (boss@x.com), an account
// (u@x.com) and another (owner@x.com), on a server whose MCP server holds
// every approved call until it is stopped or cancelled.
type accountApprovalFixture struct {
	s      *Server
	st     *store.Store
	server *heldCallServer
}

func newAccountApprovalFixture(t *testing.T) *accountApprovalFixture {
	t.Helper()
	stopPolicy(t)
	s := memberFixture(t, "boss@x.com", "u@x.com", "owner@x.com")
	setRole(t, s, "boss@x.com", "admin", "")
	s.sessionApprovals = NewSessionApprovalRegistry()
	server := &heldCallServer{entered: make(chan struct{})}
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = mcpbroker.NewServer(server).Serve(ctx, serverConn)
	}()
	client := mcpbroker.NewClient(clientConn)
	t.Cleanup(func() { _ = client.Close(); cancel(); <-served })
	s.agent = &approvalEngine{
		fakeEngine: &fakeEngine{},
		broker:     client,
		catalog:    []mcp.ServerTool{{ServerName: "ix", Tool: mcp.Tool{Name: "execute_plan"}}, {ServerName: "pages", Tool: mcp.Tool{Name: "deploy_page"}}},
	}
	return &accountApprovalFixture{s: s, st: s.concreteStore(t), server: server}
}

// card stages a pending approval of tool for approver in a chat owner owns
// (a multiplayer chat approver takes part in, when that is someone else).
func (f *accountApprovalFixture) card(t *testing.T, owner, approver, tool string) (convID, approvalID string) {
	t.Helper()
	ctx := context.Background()
	conv, err := f.st.CreateConversation(ctx, owner, "t", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if approver != owner {
		if _, err := f.st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{approver}, nil); err != nil {
			t.Fatal(err)
		}
	}
	a, err := f.st.CreateApproval(ctx, conv.ID, approver, tool, "call-1", `{"deal_ids":["a","b"]}`, 0, store.ApprovalSeat{})
	if err != nil {
		t.Fatal(err)
	}
	return conv.ID, a.ID
}

// approve posts approver's approval of the card.
func (f *accountApprovalFixture) approve(t *testing.T, approver, convID, approvalID, scope string) *httptest.ResponseRecorder {
	return do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/approvals/"+approvalID,
		map[string]any{"approved": true, "scope": scope}, approver)
}

// waitForCall waits until the approved call has reached the MCP server.
func (f *accountApprovalFixture) waitForCall(t *testing.T) {
	t.Helper()
	select {
	case <-f.server.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the approved call never reached its server")
	}
}

// recordOutcomeAtStop notes, when the deletion has stopped the account's
// work and before it deletes anything, whether the card's outcome was
// recorded by then.
func (f *accountApprovalFixture) recordOutcomeAtStop(approver, approvalID string) (recorded func() bool) {
	var mu sync.Mutex
	got := false
	f.s.afterAccountWorkStopped = func() {
		a, err := f.st.GetApproval(context.Background(), approver, approvalID)
		mu.Lock()
		defer mu.Unlock()
		got = err == nil && a != nil && a.Status == "approved" && a.ResultText != approvalExecutingSentinel
	}
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// An approved action whose request waits for its outcome (its server
// declared no budget) does not hold off the deletion of its account, or of
// the account whose chat it runs in, until it ends on its own: the deletion
// stops it, waits for its outcome to be recorded, and then deletes the
// account. It used to answer 503 every time until the action ended by itself.
func TestAdminDeleteStopsAnApprovedActionItsRequestWaitsFor(t *testing.T) {
	for _, tc := range []struct{ name, owner, deleted string }{
		{"the approver's", "u@x.com", "u@x.com"},
		{"a participant's, in the deleted account's chat", "owner@x.com", "owner@x.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			f.s.accountDrain = 3 * time.Second
			convID, approvalID := f.card(t, tc.owner, "u@x.com", "mcp_pages_deploy_page")
			recorded := f.recordOutcomeAtStop("u@x.com", approvalID)
			approved := make(chan *httptest.ResponseRecorder, 1)
			go func() { approved <- f.approve(t, "u@x.com", convID, approvalID, "once") }()
			f.waitForCall(t)

			if w := do(t, f.s.Routes(), http.MethodDelete, "/admin/users/"+tc.deleted, nil, "boss@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("delete: status %d body %q, want 204", w.Code, w.Body.String())
			}
			select {
			case <-approved:
			case <-time.After(5 * time.Second):
				t.Fatal("the approve request is still waiting for its stopped action")
			}
			if !recorded() {
				t.Error("the account's rows were deleted before the approved action's outcome was recorded")
			}
			if _, err := f.st.GetUser(context.Background(), tc.deleted); err == nil {
				t.Error("the account is still there")
			}
		})
	}
}

// An approved action whose approve POST already answered "executing" (a call
// that may be stopped shows its running card at once) is still the account's
// work: the deletion stops it and waits for it before deleting anything. So
// the approve-for-this-chat decision the approval asked for is recorded
// before the deletion forgets the account's decisions, never after, where a
// later account under the address would inherit it.
func TestAdminDeleteWaitsForAnApprovedActionThatAnsweredEarly(t *testing.T) {
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	f := newAccountApprovalFixture(t)
	convID, approvalID := f.card(t, "u@x.com", "u@x.com", "mcp_ix_execute_plan")
	recorded := f.recordOutcomeAtStop("u@x.com", approvalID)
	if w := f.approve(t, "u@x.com", convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)

	if w := do(t, f.s.Routes(), http.MethodDelete, "/admin/users/u@x.com", nil, "boss@x.com"); w.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d body %q, want 204", w.Code, w.Body.String())
	}
	for deadline := time.Now().Add(5 * time.Second); f.s.approvalRuns.activeCount() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the approved action is still running after its account was deleted")
		}
	}
	if !recorded() {
		t.Error("the account's rows were deleted before its approved action's outcome was recorded")
	}
	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", "mcp_ix_execute_plan", `{"deal_ids":["a","b"]}`); ok {
		t.Error("the deleted account's approve-for-this-chat decision outlived its deletion")
	}
}

// An approval decided by a request admitted just before a deletion began
// claims nothing and runs nothing while the approver's account, or the
// account of the chat's owner, is being deleted: the card stays pending.
func TestApprovalRefusedWhileItsAccountIsBeingDeleted(t *testing.T) {
	for _, tc := range []struct{ name, owner, closed string }{
		{"the approver's account", "u@x.com", "u@x.com"},
		{"the chat owner's account", "owner@x.com", "owner@x.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			convID, approvalID := f.card(t, tc.owner, "u@x.com", "mcp_pages_deploy_page")
			reopen := f.s.accounts.close(tc.closed)
			defer reopen()

			decided := make(chan approvalDecision, 1)
			go func() {
				decided <- f.s.decideApproval(context.Background(), nil, "u@x.com", convID, approvalID, approvalRequest{Approved: true, Scope: "once"})
			}()
			select {
			case <-f.server.entered:
				t.Fatal("the approved action ran while its account was being deleted")
			case d := <-decided:
				if d.status != http.StatusForbidden || d.errText != errApprovalAccountBeingDeleted {
					t.Fatalf("decision = %d %q %v, want 403 %q", d.status, d.errText, d.body, errApprovalAccountBeingDeleted)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the decision never returned")
			}
			a, err := f.st.GetApproval(context.Background(), "u@x.com", approvalID)
			if err != nil || a == nil || a.Status != "pending" {
				t.Fatalf("card = %+v (err %v), want it still pending", a, err)
			}
		})
	}
}

// A request that loses the claim of a card another request is executing ends
// only its own registration: the winner's call keeps running under its
// context, and the execution stays registered (so a deletion or a transfer
// still sees it) until the winner's registration ends too.
func TestExecutingApprovalRegistry_ALoserLeavesTheWinnerRunning(t *testing.T) {
	t.Parallel()
	var r executingApprovalRegistry
	winner := r.register(context.Background(), "c1", "u@x.com", "ap1")
	r.register(context.Background(), "c1", "u@x.com", "ap1") // a concurrent approve of the same card
	r.unregister("ap1")                                      // it loses the claim
	if winner.Err() != nil {
		t.Fatal("a request losing the claim cancelled the winner's call")
	}
	if len(r.convIDs()) != 1 {
		t.Fatal("the winner's execution is no longer registered")
	}
	r.unregister("ap1")
	if winner.Err() == nil || len(r.convIDs()) != 0 {
		t.Fatal("the execution is still registered after its last registration ended")
	}
}
