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
// decision is recorded once the call ends, and only if the approver may
// still decide in the chat then: a revocation that lands while the call runs
// clears the decisions of everyone it removes, and the ending call must not
// put one back, or the person would auto-approve critical calls again as
// soon as they were let back in.

const revokedSessionTool = "mcp_ix_execute_plan"

const revokedSessionArgs = `{"deal_ids":["a","b"]}`

// startSessionApproval stages a card for participant u@x.com in a
// multiplayer chat of owner@x.com, approves it for the rest of the chat and
// waits for the held call to reach its server. The approve POST answers
// "executing" at once: the call may be stopped, so its running card shows.
func startSessionApproval(t *testing.T, f *accountApprovalFixture) (convID string) {
	t.Helper()
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	convID, approvalID := f.card(t, "owner@x.com", "u@x.com", revokedSessionTool)
	if w := f.approve(t, "u@x.com", convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)
	return convID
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
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			convID := startSessionApproval(t, f)

			if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.path, tc.body, "owner@x.com"); w.Code/100 != 2 {
				t.Fatalf("revoke: status %d body %q", w.Code, w.Body.String())
			}
			waitForApprovalRuns(t, f.s)
			if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.restorePath, tc.restoreBody, "owner@x.com"); w.Code/100 != 2 {
				t.Fatalf("restore: status %d body %q", w.Code, w.Body.String())
			}

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the approve-for-this-chat decision of a participant who lost access was recorded after the revocation")
			}
		})
	}
}

// The same decision by someone who keeps access is still recorded when the
// call ends: the check refuses only a decision its approver may no longer
// make.
func TestSessionApprovalRecordedWhenTheApproverKeepsAccess(t *testing.T) {
	f := newAccountApprovalFixture(t)
	convID := startSessionApproval(t, f)

	// Another participant's removal leaves u@x.com in the chat.
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"add": []string{"boss@x.com"}}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("add: status %d body %q", w.Code, w.Body.String())
	}
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"remove": []string{"boss@x.com"}}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("remove: status %d body %q", w.Code, w.Body.String())
	}
	// The call ends on its own (Stop, here), not by a revocation.
	stopAllApprovals(f.s)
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
	f := newAccountApprovalFixture(t)
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	convID, approvalID := f.card(t, "owner@x.com", "owner@x.com", revokedSessionTool)
	if w := f.approve(t, "owner@x.com", convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)

	if _, err := f.s.adminMoveToBin(context.Background(), f.st, store.AdminRequest{ConversationID: convID}); err != nil {
		t.Fatalf("move to bin: %v", err)
	}
	stopAllApprovals(f.s)
	waitForApprovalRuns(t, f.s)
	if err := f.st.AdminRestoreChat(context.Background(), convID); err != nil {
		t.Fatalf("restore: %v", err)
	}

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the owner's approve-for-this-chat decision was recorded after an administrator binned the chat")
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

	f.s.maybeRegisterSessionPolicy(context.Background(), convID, "u@x.com", revokedSessionTool, claimed(f.s, convID, "u@x.com", approvalRequest{Approved: true, Scope: "session"}))

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("a decision whose access check raced a revocation was recorded after the revocation forgot it")
	}
}

// stopAllApprovals presses Stop on every running call that may be stopped.
func stopAllApprovals(s *Server) {
	s.approvalStops.mu.Lock()
	defer s.approvalStops.mu.Unlock()
	for _, h := range s.approvalStops.m {
		h.stop()
	}
}

// startHeldSessionApproval is startSessionApproval for approver in owner's
// chat, on a server that finishes the call only when the returned func is
// called, whatever fleet asks of it in between: an MCP server finishing the
// item it is on after a Stop or a cancel. So the access the test takes away
// and gives back changes while the call still runs, before it records
// anything.
func startHeldSessionApproval(t *testing.T, f *accountApprovalFixture, owner, approver string) (convID string, finish func()) {
	t.Helper()
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	f.server.finish = make(chan struct{})
	var once sync.Once
	finish = func() { once.Do(func() { close(f.server.finish) }) }
	t.Cleanup(finish)
	convID, approvalID := f.card(t, owner, approver, revokedSessionTool)
	if w := f.approve(t, approver, convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)
	return convID, finish
}

// Access taken away and given back while the call runs: the decision was
// forgotten by the revocation, and the call that ends after the restore must
// not record it, though the approver may decide in the chat again by then.
func TestSessionApprovalNotRecordedWhenAccessIsRestoredBeforeTheCallEnds(t *testing.T) {
	for _, tc := range []struct {
		name              string
		path, restorePath string
		body, restoreBody map[string]any
	}{
		{"the owner removes and re-adds the participant", "/multiplayer", "/multiplayer",
			map[string]any{"remove": []string{"u@x.com"}}, map[string]any{"add": []string{"u@x.com"}}},
		{"the owner turns Multiplayer off and on", "/multiplayer", "/multiplayer",
			map[string]any{"multiplayer": false}, map[string]any{"multiplayer": true}},
		{"the owner archives and unarchives the chat", "/archive", "/archive",
			map[string]any{"archived": true}, map[string]any{"archived": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			convID, finish := startHeldSessionApproval(t, f, "owner@x.com", "u@x.com")

			if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.path, tc.body, "owner@x.com"); w.Code/100 != 2 {
				t.Fatalf("revoke: status %d body %q", w.Code, w.Body.String())
			}
			if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+tc.restorePath, tc.restoreBody, "owner@x.com"); w.Code/100 != 2 {
				t.Fatalf("restore: status %d body %q", w.Code, w.Body.String())
			}
			finish()
			waitForApprovalRuns(t, f.s)

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the approve-for-this-chat decision of a participant who lost access was recorded once access was given back")
			}
		})
	}
}

// An administrator bins the chat while the owner's approved call runs, and
// restores it before the call ends. The move to the bin forgot the chat's
// decisions; the call must not record one in the restored chat. (An owner's
// own delete is permanent and stops the chat's calls first.)
func TestSessionApprovalNotRecordedWhenTheChatIsRestoredBeforeTheCallEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(t *testing.T, f *accountApprovalFixture, convID string)
	}{
		{"an administrator bins it", func(t *testing.T, f *accountApprovalFixture, convID string) {
			if _, err := f.s.adminMoveToBin(context.Background(), f.st, store.AdminRequest{ConversationID: convID}); err != nil {
				t.Fatalf("move to bin: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			convID, finish := startHeldSessionApproval(t, f, "owner@x.com", "owner@x.com")

			tc.remove(t, f, convID)
			if err := f.st.AdminRestoreChat(context.Background(), convID); err != nil {
				t.Fatalf("restore: %v", err)
			}
			finish()
			waitForApprovalRuns(t, f.s)

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the owner's approve-for-this-chat decision was recorded in a chat deleted and restored while its call ran")
			}
		})
	}
}

// Central Auth takes the owner's Fleet access away, or makes them a viewer,
// while their approved call runs. Either forgets their decisions; the call
// that ends afterwards must not record one, which would act again as soon as
// their access came back.
func TestSessionApprovalNotRecordedAfterTheOwnerLosesFleetAccess(t *testing.T) {
	event := func(version int, action, chatRole string) map[string]any {
		opsRole := "none"
		if chatRole == store.RoleViewer {
			opsRole = "readonly"
		}
		return map[string]any{
			"event_id": "ev-" + action, "issuer": "https://auth.example.com",
			"subject": "owner-account", "action": action, "version": version,
			"issued_at": int64(1_000 + version),
			"settings":  map[string]string{"chat_role": chatRole, "ops_role": opsRole},
		}
	}
	for _, tc := range []struct {
		name string
		lose map[string]any
	}{
		{"access revoked", event(2, "revoke", store.RoleMember)},
		{"made a viewer", event(2, "grant", store.RoleViewer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", event(1, "grant", store.RoleMember), "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("grant: status %d body %q", w.Code, w.Body.String())
			}
			convID, finish := startHeldSessionApproval(t, f, "owner@x.com", "owner@x.com")

			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", tc.lose, "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("lose access: status %d body %q", w.Code, w.Body.String())
			}
			finish()
			waitForApprovalRuns(t, f.s)
			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", event(3, "grant", store.RoleMember), "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("regrant: status %d body %q", w.Code, w.Body.String())
			}

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the owner's approve-for-this-chat decision was recorded after they lost their Fleet access")
			}
		})
	}
}
