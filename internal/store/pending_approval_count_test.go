package store

import (
	"context"
	"testing"
	"time"
)

func TestListFiltered_PopulatesPendingApprovalCount(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()
	const user = "alice@example.com"
	seedAccount(t, s, user)

	cPending, err := s.CreateConversation(ctx, user, "Needs approval", "default", "m1", false)
	if err != nil {
		t.Fatalf("CreateConversation pending: %v", err)
	}
	cClean, err := s.CreateConversation(ctx, user, "Clean chat", "default", "m1", false)
	if err != nil {
		t.Fatalf("CreateConversation clean: %v", err)
	}

	// Two active pending approvals (one with no expiry, one with future expiry),
	// one expired pending approval, and one already-approved row.
	if _, err := s.CreateApproval(ctx, cPending.ID, user, "send_email", "call-1", `{}`, 0, ApprovalSeat{}); err != nil {
		t.Fatalf("CreateApproval 1: %v", err)
	}
	if _, err := s.CreateApproval(ctx, cPending.ID, user, "schedule_task", "call-2", `{}`, time.Now().Unix()+3600, ApprovalSeat{}); err != nil {
		t.Fatalf("CreateApproval 2: %v", err)
	}
	if _, err := s.CreateApproval(ctx, cPending.ID, user, "bash", "call-expired", `{}`, time.Now().Unix()-60, ApprovalSeat{}); err != nil {
		t.Fatalf("CreateApproval expired: %v", err)
	}
	// A display-only preview asks for nothing: it is never counted, alone in a
	// chat or beside cards that do wait.
	for _, id := range []string{cPending.ID, cClean.ID} {
		if _, err := s.CreateApproval(ctx, id, user, "preview_email", "call-preview", `{}`, 0, ApprovalSeat{}); err != nil {
			t.Fatalf("CreateApproval preview: %v", err)
		}
	}
	resolved, err := s.CreateApproval(ctx, cClean.ID, user, "send_email", "call-done", `{}`, 0, ApprovalSeat{})
	if err != nil {
		t.Fatalf("CreateApproval resolved: %v", err)
	}
	if err := s.ResolveApproval(ctx, user, resolved.ID, "approved", "sent"); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}

	list, err := s.ListFiltered(ctx, user, ListFilter{})
	if err != nil {
		t.Fatalf("ListFiltered: %v", err)
	}
	counts := map[string]int{}
	for _, c := range list {
		counts[c.ID] = c.PendingApprovalCount
	}
	if got := counts[cPending.ID]; got != 2 {
		t.Errorf("cPending.PendingApprovalCount = %d, want 2 (excludes expired and previews)", got)
	}
	if got := counts[cClean.ID]; got != 0 {
		t.Errorf("cClean.PendingApprovalCount = %d, want 0 (excludes resolved and previews)", got)
	}
	// The row itself stays: the card still re-hydrates, and the audit trail.
	if pending, err := s.ListPendingApprovals(ctx, user, cClean.ID); err != nil || len(pending) != 1 || pending[0].ToolName != "preview_email" {
		t.Errorf("ListPendingApprovals = %+v, %v, want the preview row", pending, err)
	}
}
