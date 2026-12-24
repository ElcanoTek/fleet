package httpapi

import (
	"context"
	"testing"
)

func TestSessionApprovalRegistry_Match(t *testing.T) {
	t.Parallel()

	r := NewSessionApprovalRegistry()

	// approve-all for one tool in one conversation.
	r.Register("c1", "mcp_sendgrid_send_email", SessionApprovalPolicy{Mode: "approve"})
	if p, ok := r.Match("c1", "mcp_sendgrid_send_email", `{"to":"a@b.com"}`); !ok || p.Mode != "approve" {
		t.Fatalf("approve-all should match: ok=%v mode=%q", ok, p.Mode)
	}
	// Scoped to the conversation: another conv does not match.
	if _, ok := r.Match("c2", "mcp_sendgrid_send_email", `{}`); ok {
		t.Error("policy must not leak to another conversation")
	}
	// Scoped to the tool: another tool does not match.
	if _, ok := r.Match("c1", "mcp_other", `{}`); ok {
		t.Error("policy must not leak to another tool")
	}

	// Pattern-scoped: glob on a named argument.
	r.Register("c1", "mcp_x", SessionApprovalPolicy{Mode: "approve", Pattern: "to=*.company.com"})
	if _, ok := r.Match("c1", "mcp_x", `{"to":"a@evil.com"}`); ok {
		t.Error("pattern must not match a non-conforming arg")
	}
	if _, ok := r.Match("c1", "mcp_x", `{"to":"a@x.company.com"}`); !ok {
		t.Error("pattern must match a conforming arg")
	}

	// Deny wins over a co-registered approve.
	r.Register("c1", "mcp_y", SessionApprovalPolicy{Mode: "approve"})
	r.Register("c1", "mcp_y", SessionApprovalPolicy{Mode: "deny"})
	if p, ok := r.Match("c1", "mcp_y", `{}`); !ok || p.Mode != "deny" {
		t.Fatalf("deny must win: ok=%v mode=%q", ok, p.Mode)
	}
}

func TestMaybeRegisterSessionPolicy(t *testing.T) {
	t.Parallel()

	s, c1 := sessionPolicyFixture(t, "u@e.com")

	// session approve → policy present, mode approve.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_t", approvalRequest{Approved: true, Scope: "session"})
	if p, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_t", `{}`); !ok || p.Mode != "approve" {
		t.Errorf("session approve should register an approve policy: ok=%v mode=%q", ok, p.Mode)
	}
	if _, ok := s.sessionApprovals.MatchForUser(c1, "other@e.com", "mcp_t", `{}`); ok {
		t.Error("session approve policy must not leak to another multiplayer participant")
	}

	// session deny → mode deny.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_d", approvalRequest{Approved: false, Scope: "session"})
	if p, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_d", `{}`); !ok || p.Mode != "deny" {
		t.Errorf("session deny should register a deny policy: ok=%v mode=%q", ok, p.Mode)
	}
	if _, ok := s.sessionApprovals.MatchForUser(c1, "other@e.com", "mcp_d", `{}`); ok {
		t.Error("session deny policy must not leak to another multiplayer participant")
	}

	// "once" (and empty) → nothing registered.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_o", approvalRequest{Approved: true, Scope: "once"})
	if _, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_o", `{}`); ok {
		t.Error(`scope "once" must not register a session policy`)
	}

	// pattern scope carries the glob.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_p", approvalRequest{Approved: true, Scope: "pattern", Pattern: "to=*@ok.com"})
	if _, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_p", `{"to":"x@ok.com"}`); !ok {
		t.Error("pattern policy should match a conforming call")
	}
	if _, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_p", `{"to":"x@no.com"}`); ok {
		t.Error("pattern policy should not match a non-conforming call")
	}
}

// TestSessionApprovalRegistry_Forget: deleting a conversation drops its
// pre-decisions (and only its own), so the process-lifetime registry stops
// growing with every "approve all" click on chats that no longer exist.
func TestSessionApprovalRegistry_Forget(t *testing.T) {
	t.Parallel()

	r := NewSessionApprovalRegistry()
	r.Register("conv-a", "send_email", SessionApprovalPolicy{Mode: "approve"})
	r.Register("conv-a", "run_python", SessionApprovalPolicy{Mode: "deny"})
	r.Register("conv-b", "send_email", SessionApprovalPolicy{Mode: "approve"})

	r.Forget("conv-a")
	if _, ok := r.Match("conv-a", "send_email", "{}"); ok {
		t.Fatal("conv-a's send_email policy survived Forget")
	}
	if _, ok := r.Match("conv-a", "run_python", "{}"); ok {
		t.Fatal("conv-a's run_python policy survived Forget")
	}
	if _, ok := r.Match("conv-b", "send_email", "{}"); !ok {
		t.Fatal("Forget(conv-a) removed conv-b's policy")
	}
	var nilReg *SessionApprovalRegistry
	nilReg.Forget("conv-a") // nil-safe like the other methods
}

// sessionPolicyFixture is a server with a real store and a chat owned by
// owner, whose id it returns: a session decision is recorded only for
// someone who may decide in the chat (registerSessionPolicyChecked).
func sessionPolicyFixture(t *testing.T, owner string) (*Server, string) {
	t.Helper()
	s := memberFixture(t, owner)
	s.sessionApprovals = NewSessionApprovalRegistry()
	conv, err := s.concreteStore(t).CreateConversation(context.Background(), owner, "t", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	return s, conv.ID
}

// A decision is recorded only for someone who may decide in the chat: not
// for a chat that does not exist, nor for someone who is not its owner or
// one of its participants.
func TestMaybeRegisterSessionPolicy_RequiresAccess(t *testing.T) {
	t.Parallel()

	s, c1 := sessionPolicyFixture(t, "u@e.com")
	s.maybeRegisterSessionPolicy(context.Background(), c1, "stranger@e.com", "mcp_t", approvalRequest{Approved: true, Scope: "session"})
	if _, ok := s.sessionApprovals.MatchForUser(c1, "stranger@e.com", "mcp_t", `{}`); ok {
		t.Error("a decision was recorded for someone with no access to the chat")
	}
	s.maybeRegisterSessionPolicy(context.Background(), "no-such-chat", "u@e.com", "mcp_t", approvalRequest{Approved: true, Scope: "session"})
	if _, ok := s.sessionApprovals.MatchForUser("no-such-chat", "u@e.com", "mcp_t", `{}`); ok {
		t.Error("a decision was recorded for a chat that does not exist")
	}
}
