package httpapi

import (
	"context"
	"slices"
	"strings"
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
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_t", claimed(s, c1, "u@e.com", approvalRequest{Approved: true, Scope: "session"}))
	if p, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_t", `{}`); !ok || p.Mode != "approve" {
		t.Errorf("session approve should register an approve policy: ok=%v mode=%q", ok, p.Mode)
	}
	if _, ok := s.sessionApprovals.MatchForUser(c1, "other@e.com", "mcp_t", `{}`); ok {
		t.Error("session approve policy must not leak to another multiplayer participant")
	}

	// session deny → mode deny.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_d", claimed(s, c1, "u@e.com", approvalRequest{Approved: false, Scope: "session"}))
	if p, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_d", `{}`); !ok || p.Mode != "deny" {
		t.Errorf("session deny should register a deny policy: ok=%v mode=%q", ok, p.Mode)
	}
	if _, ok := s.sessionApprovals.MatchForUser(c1, "other@e.com", "mcp_d", `{}`); ok {
		t.Error("session deny policy must not leak to another multiplayer participant")
	}

	// "once" (and empty) → nothing registered.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_o", claimed(s, c1, "u@e.com", approvalRequest{Approved: true, Scope: "once"}))
	if _, ok := s.sessionApprovals.MatchForUser(c1, "u@e.com", "mcp_o", `{}`); ok {
		t.Error(`scope "once" must not register a session policy`)
	}

	// pattern scope carries the glob.
	s.maybeRegisterSessionPolicy(context.Background(), c1, "u@e.com", "mcp_p", claimed(s, c1, "u@e.com", approvalRequest{Approved: true, Scope: "pattern", Pattern: "to=*@ok.com"}))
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
	s.maybeRegisterSessionPolicy(context.Background(), c1, "stranger@e.com", "mcp_t", claimed(s, c1, "stranger@e.com", approvalRequest{Approved: true, Scope: "session"}))
	if _, ok := s.sessionApprovals.MatchForUser(c1, "stranger@e.com", "mcp_t", `{}`); ok {
		t.Error("a decision was recorded for someone with no access to the chat")
	}
	s.maybeRegisterSessionPolicy(context.Background(), "no-such-chat", "u@e.com", "mcp_t", claimed(s, "no-such-chat", "u@e.com", approvalRequest{Approved: true, Scope: "session"}))
	if _, ok := s.sessionApprovals.MatchForUser("no-such-chat", "u@e.com", "mcp_t", `{}`); ok {
		t.Error("a decision was recorded for a chat that does not exist")
	}
}

// claimed is req with the session claim the approval handler takes before
// the click's access check (decideAdmittedApproval).
func claimed(s *Server, convID, user string, req approvalRequest) approvalRequest {
	req.sessionClaim = s.sessionApprovals.Claim(convID, user)
	return req
}

// A decision with no claim is never recorded: only a click whose claim was
// taken before its access check may record one.
func TestMaybeRegisterSessionPolicy_RequiresAClaim(t *testing.T) {
	t.Parallel()

	s, c1 := sessionPolicyFixture(t, "owner@e.com")
	s.maybeRegisterSessionPolicy(context.Background(), c1, "owner@e.com", "mcp_t", approvalRequest{Approved: true, Scope: "session"})
	if _, ok := s.sessionApprovals.MatchForUser(c1, "owner@e.com", "mcp_t", `{}`); ok {
		t.Error("a decision with no claim was recorded")
	}
}

// Every Forget* revokes the pending claims it covers, as it drops the
// decisions it covers, and leaves the others to record.
func TestSessionApprovalRegistry_ForgetRevokesPendingClaims(t *testing.T) {
	t.Parallel()

	p := SessionApprovalPolicy{Mode: "approve"}
	for _, tc := range []struct {
		name    string
		forget  func(r *SessionApprovalRegistry)
		revoked []string // "conv/user" claims the forget covers
	}{
		{"Forget", func(r *SessionApprovalRegistry) { r.Forget("conv-a") }, []string{"conv-a/owner@e.com", "conv-a/p@e.com"}},
		{"ForgetUser", func(r *SessionApprovalRegistry) { r.ForgetUser("P@e.com") }, []string{"conv-a/p@e.com", "conv-b/p@e.com"}},
		{"ForgetUserIn", func(r *SessionApprovalRegistry) { r.ForgetUserIn("conv-a", "P@e.com") }, []string{"conv-a/p@e.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewSessionApprovalRegistry()
			claims := map[string]*SessionDecisionClaim{}
			for _, k := range []string{"conv-a/owner@e.com", "conv-a/p@e.com", "conv-b/p@e.com"} {
				conv, user, _ := strings.Cut(k, "/")
				claims[k] = r.Claim(conv, user)
			}
			tc.forget(r)
			for k, c := range claims {
				want := !slices.Contains(tc.revoked, k)
				if got := r.RegisterClaimed(c, "mcp_t", p); got != want {
					t.Errorf("claim %s recorded = %v, want %v", k, got, want)
				}
			}
		})
	}
}

// Holders and ConvIDs list who holds a decision where, recorded or in
// flight; a revoked claim holds nothing.
func TestSessionApprovalRegistry_ListsHolders(t *testing.T) {
	t.Parallel()

	r := NewSessionApprovalRegistry()
	r.RegisterForUser("conv-a", "Owner@e.com", "mcp_t", SessionApprovalPolicy{Mode: "approve"})
	_ = r.Claim("conv-a", "p@e.com")
	_ = r.Claim("conv-b", "p@e.com")
	_ = r.Claim("conv-c", "q@e.com")
	r.ForgetUserIn("conv-c", "q@e.com")
	if got, want := r.Holders("conv-a"), []string{"owner@e.com", "p@e.com"}; !slices.Equal(got, want) {
		t.Errorf("Holders(conv-a) = %v, want %v", got, want)
	}
	if got := r.Holders("conv-c"); len(got) != 0 {
		t.Errorf("Holders(conv-c) = %v, want none: its only claim was revoked", got)
	}
	if got, want := r.ConvIDs(), []string{"conv-a", "conv-b"}; !slices.Equal(got, want) {
		t.Errorf("ConvIDs() = %v, want %v", got, want)
	}
	if got, want := r.ConvIDs("P@e.com"), []string{"conv-a", "conv-b"}; !slices.Equal(got, want) {
		t.Errorf("ConvIDs(p) = %v, want %v", got, want)
	}
	if got := r.ConvIDs("nobody@e.com"); len(got) != 0 {
		t.Errorf("ConvIDs(nobody) = %v, want none", got)
	}
}

// A claim is spent once: recorded, or released, it records nothing again,
// and a revocation after it was spent leaves nothing pending.
func TestSessionApprovalRegistry_ClaimIsSpentOnce(t *testing.T) {
	t.Parallel()

	r := NewSessionApprovalRegistry()
	p := SessionApprovalPolicy{Mode: "approve"}
	c := r.Claim("conv-a", "u@e.com")
	if !r.RegisterClaimed(c, "mcp_t", p) {
		t.Fatal("a fresh claim did not record")
	}
	if r.RegisterClaimed(c, "mcp_u", p) {
		t.Error("a spent claim recorded a second decision")
	}
	released := r.Claim("conv-a", "u@e.com")
	r.Release(released)
	if r.RegisterClaimed(released, "mcp_v", p) {
		t.Error("a released claim recorded")
	}
	if len(r.pending) != 0 {
		t.Errorf("%d claims still pending after every one was spent", len(r.pending))
	}
	var nilReg *SessionApprovalRegistry
	if nilReg.Claim("conv-a", "u@e.com") != nil || nilReg.RegisterClaimed(c, "mcp_t", p) {
		t.Error("a nil registry claimed or recorded")
	}
	nilReg.Release(c)
}
