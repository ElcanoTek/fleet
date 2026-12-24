package httpapi

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// These tests cover an approve-for-this-chat decision ("session" scope) on a
// call that is still running when the approver loses access to the chat. The
// decision is recorded once the call ends, and only if no revocation reached
// it since the click: a revocation that lands while the call runs clears the
// decisions of everyone it removes, and the ending call must not put one
// back, even when the access was given back before the call ended, or the
// person would auto-approve critical calls again.

const revokedSessionTool = "mcp_ix_execute_plan"

const revokedSessionArgs = `{"deal_ids":["a","b"]}`

// startSessionApproval stages a card for participant u@x.com in a
// multiplayer chat of owner@x.com, approves it for the rest of the chat and
// waits for the held call to reach its server. The approve POST answers
// "executing" at once: the call may be stopped, so its running card shows.
func startSessionApproval(t *testing.T, f *accountApprovalFixture) (convID string) {
	t.Helper()
	return startSessionApprovalBy(t, f, "u@x.com")
}

// startSessionApprovalBy is startSessionApproval for approver, the chat's
// owner or its participant.
func startSessionApprovalBy(t *testing.T, f *accountApprovalFixture, approver string) (convID string) {
	t.Helper()
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	convID, approvalID := f.card(t, "owner@x.com", approver, revokedSessionTool)
	if w := f.approve(t, approver, convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)
	return convID
}

// finishingFixture is newAccountApprovalFixture whose MCP server holds the
// approved call, Stop and cancellation included, until finish is called: a
// server finishing its current step after a revocation stopped the call.
func finishingFixture(t *testing.T) (f *accountApprovalFixture, finish func()) {
	t.Helper()
	f = newAccountApprovalFixture(t)
	ch := make(chan struct{})
	f.server.finish = ch
	var once sync.Once
	finish = func() { once.Do(func() { close(ch) }) }
	t.Cleanup(finish)
	return f, finish
}

// waitForApprovalRuns waits until no approved action is executing any more,
// that is, until everything the ended call records has been recorded.
func waitForApprovalRuns(t *testing.T, s *Server) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); s.approvalRuns.activeCount() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the approved action is still running after its approver lost access")
		}
	}
}

func TestSessionApprovalNotRecordedAfterTheApproverLosesAccess(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body map[string]any
		// restore lets the participant back in, so the test checks the
		// decision where it would act again.
		restorePath string
		restoreBody map[string]any
	}{
		{
			name:        "the owner removes the participant",
			path:        "/multiplayer",
			body:        map[string]any{"remove": []string{"u@x.com"}},
			restorePath: "/multiplayer",
			restoreBody: map[string]any{"add": []string{"u@x.com"}},
		},
		{
			name:        "the owner turns Multiplayer off",
			path:        "/multiplayer",
			body:        map[string]any{"multiplayer": false},
			restorePath: "/multiplayer",
			restoreBody: map[string]any{"multiplayer": true},
		},
		{
			name:        "the owner archives the chat",
			path:        "/archive",
			body:        map[string]any{"archived": true},
			restorePath: "/archive",
			restoreBody: map[string]any{"archived": false},
		},
	} {
		for _, restoreFirst := range []bool{false, true} {
			name := tc.name + ", access given back after the call ends"
			if restoreFirst {
				name = tc.name + ", access given back before the call ends"
			}
			t.Run(name, func(t *testing.T) {
				f, finish := finishingFixture(t)
				convID := startSessionApproval(t, f)
				restore := func() {
					t.Helper()
					if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.restorePath, tc.restoreBody, "owner@x.com"); w.Code/100 != 2 {
						t.Fatalf("restore: status %d body %q", w.Code, w.Body.String())
					}
				}

				if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.path, tc.body, "owner@x.com"); w.Code/100 != 2 {
					t.Fatalf("revoke: status %d body %q", w.Code, w.Body.String())
				}
				if restoreFirst {
					restore()
				}
				finish()
				waitForApprovalRuns(t, f.s)
				if !restoreFirst {
					restore()
				}

				if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
					t.Error("the approve-for-this-chat decision of a participant who lost access was recorded after the revocation")
				}
			})
		}
	}
}

// The same decision by someone who keeps access is still recorded when the
// call ends: the check refuses only a decision its approver may no longer
// make.
func TestSessionApprovalRecordedWhenTheApproverKeepsAccess(t *testing.T) {
	f, finish := finishingFixture(t)
	convID := startSessionApproval(t, f)

	// Another participant's removal leaves u@x.com in the chat.
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"add": []string{"boss@x.com"}}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("add: status %d body %q", w.Code, w.Body.String())
	}
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"remove": []string{"boss@x.com"}}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("remove: status %d body %q", w.Code, w.Body.String())
	}
	// The call ends on its own, not by a revocation.
	finish()
	waitForApprovalRuns(t, f.s)

	if p, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); !ok || p.Mode != "approve" {
		t.Errorf("the approve-for-this-chat decision of a participant who kept access was not recorded: ok=%v mode=%q", ok, p.Mode)
	}
}

// An administrator moves the chat to the recycle bin while its owner's
// approved call runs. The move does not stop the call; it forgets the chat's
// decisions, and the call that ends afterwards must not record one, or
// restoring the chat would bring it back.
func TestSessionApprovalNotRecordedAfterTheChatIsBinned(t *testing.T) {
	for _, restoreFirst := range []bool{false, true} {
		name := "restored after the call ends"
		if restoreFirst {
			name = "restored before the call ends"
		}
		t.Run(name, func(t *testing.T) {
			f, finish := finishingFixture(t)
			convID := startSessionApprovalBy(t, f, "owner@x.com")
			restore := func() {
				t.Helper()
				if err := f.st.AdminRestoreChat(context.Background(), convID); err != nil {
					t.Fatalf("restore: %v", err)
				}
			}

			if _, err := f.s.adminMoveToBin(context.Background(), f.st, store.AdminRequest{ConversationID: convID}); err != nil {
				t.Fatalf("move to bin: %v", err)
			}
			if restoreFirst {
				restore()
			}
			finish()
			waitForApprovalRuns(t, f.s)
			if !restoreFirst {
				restore()
			}

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the owner's approve-for-this-chat decision was recorded after an administrator binned the chat")
			}
		})
	}
}

// The owner's access to fleet is revoked while their approved call runs
// (Central Auth's revoke, which forgets the account's decisions), and given
// back before the call ends: the decision the click asked for is not
// recorded, as the revocation forgot it.
func TestSessionApprovalNotRecordedAfterTheAccountsAccessIsRevoked(t *testing.T) {
	f, finish := finishingFixture(t)
	convID := startSessionApprovalBy(t, f, "owner@x.com")

	// What handleExternalAccess does once the revoke is applied; the row is
	// enabled again by the time the call ends.
	f.s.sessionApprovals.ForgetUser("owner@x.com")
	finish()
	waitForApprovalRuns(t, f.s)

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the owner's approve-for-this-chat decision was recorded after their access was revoked")
	}
}

// An approver made read-only (a viewer) by the time the call ends records
// nothing, though the chat itself is still theirs: a viewer decides nothing.
func TestSessionApprovalNotRecordedForAReadOnlyAccount(t *testing.T) {
	f, finish := finishingFixture(t)
	convID := startSessionApprovalBy(t, f, "owner@x.com")

	viewer := "viewer"
	if _, err := f.st.SetUserRoleTeam(context.Background(), "owner@x.com", &viewer, nil); err != nil {
		t.Fatal(err)
	}
	finish()
	waitForApprovalRuns(t, f.s)

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("a read-only account's approve-for-this-chat decision was recorded")
	}
}

// A revocation that commits after the ending call has re-read the chat, and
// before it records the decision, still wins: the decision is either
// recorded before the revocation forgets it or refused.
func TestSessionApprovalRefusedWhenARevocationLandsDuringItsCheck(t *testing.T) {
	f := newAccountApprovalFixture(t)
	convID, _ := f.card(t, "owner@x.com", "u@x.com", revokedSessionTool)
	f.s.beforeSessionPolicyRegister = func() {
		f.s.beforeSessionPolicyRegister = nil
		if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"remove": []string{"u@x.com"}}, "owner@x.com"); w.Code != http.StatusOK {
			t.Errorf("remove: status %d body %q", w.Code, w.Body.String())
		}
	}

	registerClicked(f.s, convID, "u@x.com", revokedSessionTool, approvalRequest{Approved: true, Scope: "session"})

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("a decision whose access check raced a revocation was recorded after the revocation forgot it")
	}
}
