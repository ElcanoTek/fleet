package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// These tests cover revokeChatWideDecisions, the one place an access change
// revokes approve/deny-for-this-chat decisions, through each way access
// changes that session_approval_revocation_test.go does not already drive.
// Each runs against a real Postgres.

// recordDecision records approver's approve-for-this-chat decision in convID
// and wants it recorded.
func recordDecision(t *testing.T, f *accountApprovalFixture, convID, approver string) {
	t.Helper()
	f.s.maybeRegisterSessionPolicy(context.Background(), convID, approver, revokedSessionTool,
		claimed(f.s, convID, approver, approvalRequest{Approved: true, Scope: "session"}))
	if !hasDecision(f, convID, approver) {
		t.Fatal("the decision was not recorded to begin with")
	}
}

func hasDecision(f *accountApprovalFixture, convID, approver string) bool {
	_, ok := f.s.sessionApprovals.MatchForUser(convID, approver, revokedSessionTool, revokedSessionArgs)
	return ok
}

// Sharing an unfiled Multiplayer chat with the owner's team keeps
// Multiplayer on: a participant on that team keeps access, so their
// decision and their pending card stay. (The chat is reconciled against its
// stored roster, not treated as unshared.)
func TestChatWideDecisionKeptWhenSharingWithTheTeamKeepsTheParticipant(t *testing.T) {
	f := newAccountApprovalFixture(t)
	f.s.cfg.SetTeamChatsSharedByDefault(true)
	ctx := context.Background()
	convID, approvalID := f.card(t, "owner@x.com", "u@x.com", revokedSessionTool)
	// A whole-fleet chat: Multiplayer on, nobody named.
	if _, err := f.st.SetConversationMultiplayer(ctx, "owner@x.com", convID, true, []string{}, nil); err != nil {
		t.Fatal(err)
	}
	setRole(t, f.s, "owner@x.com", "member", "team-a")
	setRole(t, f.s, "u@x.com", "member", "team-a")
	recordDecision(t, f, convID, "u@x.com")

	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/share-with-team", map[string]any{"visible": true}, "owner@x.com"); w.Code != http.StatusOK {
		t.Fatalf("share with team: status %d body %q", w.Code, w.Body.String())
	}
	if w := do(t, f.s.Routes(), http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, "u@x.com"); w.Code != http.StatusOK {
		t.Fatalf("after sharing, the teammate lost the chat: status %d", w.Code)
	}

	if !hasDecision(f, convID, "u@x.com") {
		t.Error("sharing with the team forgot the decision of a teammate who kept access")
	}
	if a, err := f.st.GetApproval(ctx, "u@x.com", approvalID); err != nil || a == nil || a.Status != "pending" {
		t.Errorf("sharing with the team settled the teammate's card: %+v, %v", a, err)
	}
}

// The owner stops sharing a chat with the team (which turns Multiplayer
// off) while a teammate's approved call runs, and shares it again and
// re-adds them before the call ends: the call must not record the decision.
func TestChatWideDecisionNotRecordedWhenTeamSharingIsTurnedOffAndOn(t *testing.T) {
	f := newAccountApprovalFixture(t)
	f.s.cfg.SetTeamChatsSharedByDefault(true)
	setRole(t, f.s, "owner@x.com", "member", "team-a")
	setRole(t, f.s, "u@x.com", "member", "team-a")
	convID, finish := startHeldSessionApproval(t, f, "u@x.com")
	share := func(visible bool) {
		t.Helper()
		if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/share-with-team", map[string]any{"visible": visible}, "owner@x.com"); w.Code != http.StatusOK {
			t.Fatalf("share with team (%v): status %d body %q", visible, w.Code, w.Body.String())
		}
	}

	share(true)
	share(false)
	if w := do(t, f.s.Routes(), http.MethodPost, "/conversations/"+convID+"/multiplayer", map[string]any{"multiplayer": true, "add": []string{"u@x.com"}}, "owner@x.com"); w.Code/100 != 2 {
		t.Fatalf("re-enable: status %d body %q", w.Code, w.Body.String())
	}
	if w := do(t, f.s.Routes(), http.MethodGet, "/conversations/"+convID+"/multiplayer", nil, "u@x.com"); w.Code != http.StatusOK {
		t.Fatalf("the teammate was not let back in: status %d", w.Code)
	}
	finish()
	waitForApprovalRuns(t, f.s)

	if hasDecision(f, convID, "u@x.com") {
		t.Error("the decision of a teammate who lost access when sharing stopped was recorded once they were let back in")
	}
}

// The owner moves their chat to the recycle bin (soft delete on) and an
// administrator restores it: the chat's decisions go with the delete.
func TestChatWideDecisionForgottenWhenTheOwnerBinsTheChat(t *testing.T) {
	f := newAccountApprovalFixture(t)
	f.st.SetSoftDelete(true)
	ctx := context.Background()
	conv, err := f.st.CreateConversation(ctx, "owner@x.com", "t", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	recordDecision(t, f, conv.ID, "owner@x.com")

	if w := do(t, f.s.Routes(), http.MethodDelete, "/conversations/"+conv.ID, nil, "owner@x.com"); w.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d body %q", w.Code, w.Body.String())
	}
	if err := f.st.AdminRestoreChat(ctx, conv.ID); err != nil {
		t.Fatalf("restore: %v", err)
	}

	if hasDecision(f, conv.ID, "owner@x.com") {
		t.Error("the owner's decision came back with the chat restored from the recycle bin")
	}
}

// ageChat makes convID older than the retention window, so the next sweep
// takes it, and turns the sweep's soft delete on.
func ageChat(t *testing.T, f *accountApprovalFixture, convID string) {
	t.Helper()
	f.st.SetSoftDelete(true)
	f.s.cfg.ConversationTTL = 1
	old := time.Now().Add(-48 * time.Hour).Unix()
	if _, err := f.st.Identity().DB().ExecContext(context.Background(),
		`UPDATE chat.conversations SET updated_at = $1 WHERE id = $2`, old, convID); err != nil {
		t.Fatal(err)
	}
}

// The retention sweep moves an inactive temporary chat to the recycle bin,
// and an administrator restores it: the decisions recorded in it, and one
// its last approved call would still record, go with the sweep.
func TestChatWideDecisionForgottenWhenRetentionSweepsTheChat(t *testing.T) {
	t.Run("a recorded decision", func(t *testing.T) {
		f := newAccountApprovalFixture(t)
		ctx := context.Background()
		conv, err := f.st.CreateConversation(ctx, "owner@x.com", "t", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		recordDecision(t, f, conv.ID, "owner@x.com")
		ageChat(t, f, conv.ID)

		f.s.sweepRetention(ctx)
		if c, _ := f.st.Get(ctx, "owner@x.com", conv.ID); c != nil {
			t.Fatal("the sweep did not take the expired chat")
		}
		if err := f.st.AdminRestoreChat(ctx, conv.ID); err != nil {
			t.Fatalf("restore: %v", err)
		}

		if hasDecision(f, conv.ID, "owner@x.com") {
			t.Error("the owner's decision came back with a chat the retention sweep binned")
		}
	})
	t.Run("a call still running", func(t *testing.T) {
		f := newAccountApprovalFixture(t)
		ctx := context.Background()
		convID, finish := startHeldSessionApproval(t, f, "owner@x.com")
		ageChat(t, f, convID)

		f.s.sweepRetention(ctx)
		if c, _ := f.st.Get(ctx, "owner@x.com", convID); c != nil {
			t.Fatal("the sweep did not take the expired chat")
		}
		if err := f.st.AdminRestoreChat(ctx, convID); err != nil {
			t.Fatalf("restore: %v", err)
		}
		finish()
		waitForApprovalRuns(t, f.s)

		if hasDecision(f, convID, "owner@x.com") {
			t.Error("the call recorded the owner's decision in a chat the retention sweep binned and an administrator restored")
		}
	})
}

// `fleet chat user role --role viewer` demotes the owner from another
// process, which never tells this one. Their decision must not approve a
// call while they are a viewer (it is checked when used, and forgotten),
// and the maintenance pass forgets it too; either way it does not come back
// when they are made a member again.
func TestChatWideDecisionOfAnOwnerTheCLIMakesAViewer(t *testing.T) {
	// setRole writes the role as the CLI does (store.SetUserRoleTeam).
	t.Run("the decision is used", func(t *testing.T) {
		f := newAccountApprovalFixture(t)
		ctx := context.Background()
		conv, err := f.st.CreateConversation(ctx, "owner@x.com", "t", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		recordDecision(t, f, conv.ID, "owner@x.com")
		stager := func() *approvalStager {
			c, err := f.st.Get(ctx, "owner@x.com", conv.ID)
			if err != nil || c == nil {
				t.Fatalf("get chat: %v", err)
			}
			return f.s.newTurnStager(ctx, c, "owner@x.com", newTurnBuffer(conv.ID, "t"))
		}
		if got, ok := stager().tryPreResolveSession(revokedSessionTool, revokedSessionArgs); !ok || got != agentcore.PreApprovedSentinel {
			t.Fatalf("before the demotion the decision does not approve: %q %v", got, ok)
		}

		setRole(t, f.s, "owner@x.com", "viewer", "")
		if got, ok := stager().tryPreResolveSession(revokedSessionTool, revokedSessionArgs); ok {
			t.Errorf("a viewer's decision approved a call: %q", got)
		}
		setRole(t, f.s, "owner@x.com", "member", "")

		if hasDecision(f, conv.ID, "owner@x.com") {
			t.Error("the decision of an owner made a viewer came back when they were made a member again")
		}
	})
	t.Run("the maintenance pass runs", func(t *testing.T) {
		f := newAccountApprovalFixture(t)
		ctx := context.Background()
		conv, err := f.st.CreateConversation(ctx, "owner@x.com", "t", "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		recordDecision(t, f, conv.ID, "owner@x.com")

		setRole(t, f.s, "owner@x.com", "viewer", "")
		f.s.sweepRetention(ctx)
		setRole(t, f.s, "owner@x.com", "member", "")

		if hasDecision(f, conv.ID, "owner@x.com") {
			t.Error("the maintenance pass kept the decision of an owner the CLI made a viewer")
		}
	})
}
