package httpapi

import (
	"context"
	"fmt"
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

// startHeldSessionApproval is startSessionApproval for approver in
// owner@x.com's chat, on a server that finishes the call only when the returned func is
// called, whatever fleet asks of it in between: an MCP server finishing the
// item it is on after a Stop or a cancel. So the access the test takes away
// and gives back changes while the call still runs, before it records
// anything.
func startHeldSessionApproval(t *testing.T, f *accountApprovalFixture, approver string) (convID string, finish func()) {
	t.Helper()
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	f.server.finish = make(chan struct{})
	var once sync.Once
	finish = func() { once.Do(func() { close(f.server.finish) }) }
	t.Cleanup(finish)
	convID, approvalID := f.card(t, "owner@x.com", approver, revokedSessionTool)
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
			convID, finish := startHeldSessionApproval(t, f, "u@x.com")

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
			convID, finish := startHeldSessionApproval(t, f, "owner@x.com")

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
	for _, tc := range []struct {
		name string
		lose map[string]any
	}{
		{"access revoked", accessEvent(2, "revoke", store.RoleMember)},
		{"made a viewer", accessEvent(2, "grant", store.RoleViewer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", accessEvent(1, "grant", store.RoleMember), "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("grant: status %d body %q", w.Code, w.Body.String())
			}
			convID, finish := startHeldSessionApproval(t, f, "owner@x.com")

			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", tc.lose, "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("lose access: status %d body %q", w.Code, w.Body.String())
			}
			finish()
			waitForApprovalRuns(t, f.s)
			if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", accessEvent(3, "grant", store.RoleMember), "owner@x.com"); w.Code != http.StatusNoContent {
				t.Fatalf("regrant: status %d body %q", w.Code, w.Body.String())
			}

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the owner's approve-for-this-chat decision was recorded after they lost their Fleet access")
			}
		})
	}
}

// accessEvent is a Central Auth access event for owner@x.com.
func accessEvent(version int, action, chatRole string) map[string]any {
	opsRole := "none"
	if chatRole == store.RoleViewer {
		opsRole = "readonly"
	}
	return map[string]any{
		"event_id": fmt.Sprintf("ev-%d", version), "issuer": "https://auth.example.com",
		"subject": "owner-account", "action": action, "version": version,
		"issued_at": int64(1_000 + version),
		"settings":  map[string]string{"chat_role": chatRole, "ops_role": opsRole},
	}
}

// sendAccessEvent delivers ev for owner@x.com and wants it applied or
// ignored as stale (204 either way).
func sendAccessEvent(t *testing.T, f *accountApprovalFixture, ev map[string]any) {
	t.Helper()
	if w := do(t, f.s.Routes(), http.MethodPost, "/auth/external-access", ev, "owner@x.com"); w.Code != http.StatusNoContent {
		t.Fatalf("access event %v: status %d body %q", ev["version"], w.Code, w.Body.String())
	}
}

// An administrator makes the owner a viewer while their approved call runs,
// and a member again afterwards: the demotion forgets their decisions, and
// the call must not record one.
func TestSessionApprovalNotRecordedAfterAnAdministratorMakesTheOwnerAViewer(t *testing.T) {
	f := newAccountApprovalFixture(t)
	convID, finish := startHeldSessionApproval(t, f, "owner@x.com")

	if w := do(t, f.s.Routes(), http.MethodPatch, "/admin/users/owner@x.com", map[string]any{"role": "viewer"}, "boss@x.com"); w.Code != http.StatusOK {
		t.Fatalf("demote: status %d body %q", w.Code, w.Body.String())
	}
	finish()
	waitForApprovalRuns(t, f.s)
	if w := do(t, f.s.Routes(), http.MethodPatch, "/admin/users/owner@x.com", map[string]any{"role": "member"}, "boss@x.com"); w.Code != http.StatusOK {
		t.Fatalf("promote: status %d body %q", w.Code, w.Body.String())
	}

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the owner's approve-for-this-chat decision was recorded after an administrator made them a viewer")
	}
}

// Central Auth revokes the owner just after their approve request passed
// the sign-in checks and before the decision is claimed (the request is
// decided directly here, as it would be past those checks): the claim must
// not outlive the revocation it never saw.
func TestSessionApprovalNotRecordedWhenFleetAccessIsRevokedBeforeTheClaim(t *testing.T) {
	f := newAccountApprovalFixture(t)
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	f.server.finish = make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(f.server.finish) }) }
	t.Cleanup(finish)
	sendAccessEvent(t, f, accessEvent(1, "grant", store.RoleMember))
	convID, approvalID := f.card(t, "owner@x.com", "owner@x.com", revokedSessionTool)

	sendAccessEvent(t, f, accessEvent(2, "revoke", store.RoleMember))
	f.s.decideApproval(context.Background(), nil, "owner@x.com", convID, approvalID, approvalRequest{Approved: true, Scope: "session"})
	finish()
	waitForApprovalRuns(t, f.s)
	sendAccessEvent(t, f, accessEvent(3, "grant", store.RoleMember))

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the owner's approve-for-this-chat decision was recorded though their Fleet access was revoked before it was claimed")
	}
}

// Central Auth revokes the owner and grants them again while their call
// runs, and the grant arrives first: the revoke is stale and changes nothing
// stored, but the owner did lose access in between, so the call must not
// record the decision.
func TestSessionApprovalNotRecordedWhenAStaleRevokeArrivesAfterTheRegrant(t *testing.T) {
	f := newAccountApprovalFixture(t)
	sendAccessEvent(t, f, accessEvent(1, "grant", store.RoleMember))
	convID, finish := startHeldSessionApproval(t, f, "owner@x.com")

	sendAccessEvent(t, f, accessEvent(3, "grant", store.RoleMember))
	sendAccessEvent(t, f, accessEvent(2, "revoke", store.RoleMember))
	finish()
	waitForApprovalRuns(t, f.s)

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the owner's approve-for-this-chat decision was recorded though a revoke for them arrived while the call ran")
	}
}

// The owner deletes all their chats at once with soft delete on, and an
// administrator restores one from the recycle bin: the chat's decisions go
// with the delete, as a delete of that one chat drops them, so the restored
// chat brings none back.
func TestSessionApprovalForgottenWhenTheOwnerBulkDeletesTheChat(t *testing.T) {
	for _, body := range []map[string]any{
		{"all_matching": true, "confirm": true},
		nil, // the legacy bare DELETE: every unpinned chat
	} {
		t.Run(fmt.Sprintf("%v", body), func(t *testing.T) {
			f := newAccountApprovalFixture(t)
			f.st.SetSoftDelete(true)
			// A chat with no card left pending: a pending card would have the
			// delete's Multiplayer pass revisit it and forget its decisions
			// anyway.
			conv, err := f.st.CreateConversation(context.Background(), "owner@x.com", "t", "victoria", "", false)
			if err != nil {
				t.Fatal(err)
			}
			convID := conv.ID
			f.s.maybeRegisterSessionPolicy(context.Background(), convID, "owner@x.com", revokedSessionTool,
				claimed(f.s, convID, "owner@x.com", approvalRequest{Approved: true, Scope: "session"}))
			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); !ok {
				t.Fatal("the decision was not recorded to begin with")
			}

			if w := do(t, f.s.Routes(), http.MethodDelete, "/conversations", body, "owner@x.com"); w.Code != http.StatusOK {
				t.Fatalf("bulk delete: status %d body %q", w.Code, w.Body.String())
			}
			if err := f.st.AdminRestoreChat(context.Background(), convID); err != nil {
				t.Fatalf("restore: %v", err)
			}

			if _, ok := f.s.sessionApprovals.MatchForUser(convID, "owner@x.com", revokedSessionTool, revokedSessionArgs); ok {
				t.Error("the owner's approve-for-this-chat decision survived a bulk delete and came back with the restored chat")
			}
		})
	}
}

// Sharing an unfiled Multiplayer chat with the owner's team takes access
// away from a participant of another team. The call they approved for the
// chat must not record the decision once the owner re-adds them.
func TestSessionApprovalNotRecordedAfterSharingWithTheTeamRemovesTheApprover(t *testing.T) {
	f := newAccountApprovalFixture(t)
	f.s.cfg.SetTeamChatsSharedByDefault(true)
	prev := approvalProgressEarlyReplyAfter
	approvalProgressEarlyReplyAfter = 20 * time.Millisecond
	t.Cleanup(func() { approvalProgressEarlyReplyAfter = prev })
	f.server.finish = make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(f.server.finish) }) }
	t.Cleanup(finish)
	// Made before anyone has a team, so the chat is stamped to none.
	convID, approvalID := f.card(t, "owner@x.com", "u@x.com", revokedSessionTool)
	// A whole-fleet chat: Multiplayer on, nobody named, so u@x.com is in it
	// as anyone in the fleet is.
	if _, err := f.st.SetConversationMultiplayer(context.Background(), "owner@x.com", convID, true, []string{}, nil); err != nil {
		t.Fatal(err)
	}
	setRole(t, f.s, "owner@x.com", "member", "team-a")
	setRole(t, f.s, "u@x.com", "member", "team-b")
	if w := do(t, f.s.Routes(), http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, "u@x.com"); w.Code != http.StatusOK {
		t.Fatalf("before sharing, u@x.com cannot reach the whole-fleet chat: status %d", w.Code)
	}
	if w := f.approve(t, "u@x.com", convID, approvalID, "session"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"executing":true`) {
		t.Fatalf("approve: status %d body %s, want an early executing answer", w.Code, w.Body.String())
	}
	f.waitForCall(t)

	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/share-with-team", map[string]any{"visible": true}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("share with team: status %d body %q", w.Code, w.Body.String())
	}
	if w := do(t, f.s.Routes(), http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, "u@x.com"); w.Code != http.StatusNotFound {
		t.Fatalf("after sharing, u@x.com still reaches the chat: status %d", w.Code)
	}
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"add": []string{"u@x.com"}}, "owner@x.com"); w.Code/100 != 2 {
		t.Fatalf("re-add: status %d body %q", w.Code, w.Body.String())
	}
	finish()
	waitForApprovalRuns(t, f.s)

	if _, ok := f.s.sessionApprovals.MatchForUser(convID, "u@x.com", revokedSessionTool, revokedSessionArgs); ok {
		t.Error("the approve-for-this-chat decision of a participant sharing removed was recorded once they were re-added")
	}
}
