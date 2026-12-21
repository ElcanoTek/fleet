package store

import (
	"context"
	"slices"
	"testing"
)

// Cards the caller names in keepIDs stay pending; every other pending card for
// the tool is superseded (a batch one turn staged is not a retry).
func TestSupersedePendingApprovals_KeepsNamedCards(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	conv := resumeConv(t, s)
	const tool = "mcp_mg_update_rtb_rule"
	mk := func(call string) *Approval {
		a, err := s.CreateApproval(ctx, conv.ID, resumeUser, tool, call, `{}`, 0, ApprovalSeat{})
		if err != nil {
			t.Fatalf("CreateApproval: %v", err)
		}
		return a
	}
	older, kept1, kept2 := mk("call-0"), mk("call-1"), mk("call-2")

	ids, err := s.SupersedePendingApprovals(ctx, resumeUser, conv.ID, tool, kept1.ID, kept2.ID)
	if err != nil || !slices.Equal(ids, []string{older.ID}) {
		t.Fatalf("SupersedePendingApprovals = %v, %v; want exactly the unnamed card %s", ids, err, older.ID)
	}
	for _, c := range []struct {
		id, want string
	}{{older.ID, "rejected"}, {kept1.ID, "pending"}, {kept2.ID, "pending"}} {
		got, err := s.GetApproval(ctx, resumeUser, c.id)
		if err != nil || got == nil || got.Status != c.want {
			t.Fatalf("approval %s status = %+v, %v; want %s", c.id, got, err, c.want)
		}
	}

	// No keep list: every pending card for the tool goes (the old behavior).
	ids, err = s.SupersedePendingApprovals(ctx, resumeUser, conv.ID, tool)
	slices.Sort(ids)
	want := []string{kept1.ID, kept2.ID}
	slices.Sort(want)
	if err != nil || !slices.Equal(ids, want) {
		t.Fatalf("SupersedePendingApprovals without keep = %v, %v; want %v", ids, err, want)
	}
}

// The connector paths name the cards they superseded too, so the event a
// client reads marks exactly those (tool.approval_superseded's approval_ids).
func TestConnectorStagingNamesTheCardsItSuperseded(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	conv := resumeConv(t, s)
	const tool = "enable_mcp_connectors"
	first, none, err := s.StageEnableMCPConnectorsApproval(ctx, resumeUser, conv.ID, tool, "call_1", `{}`, 0, false, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("first StageEnableMCPConnectorsApproval superseded %v, %v; want none", none, err)
	}
	second, ids, err := s.StageEnableMCPConnectorsApproval(ctx, resumeUser, conv.ID, tool, "call_2", `{}`, 0, false, nil)
	if err != nil || !slices.Equal(ids, []string{first.ID}) {
		t.Fatalf("second StageEnableMCPConnectorsApproval superseded %v, %v; want [%s]", ids, err, first.ID)
	}
	res, err := s.AutoApproveEnableMCPConnectors(ctx, AutoApproveConnectorsRequest{
		UserEmail: resumeUser, ConversationID: conv.ID, ToolName: tool,
		ToolCallID: "call_3", ArgsJSON: `{}`, ResultText: "enabled",
		MergedServers: []string{"deals"}, MaxPerHour: 10, MaxPending: 20,
	})
	if err != nil || res.Superseded != 1 || !slices.Equal(res.SupersededIDs, []string{second.ID}) {
		t.Fatalf("AutoApproveEnableMCPConnectors superseded %d %v, %v; want [%s]", res.Superseded, res.SupersededIDs, err, second.ID)
	}
}
