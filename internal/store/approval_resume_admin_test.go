package store

import (
	"context"
	"testing"
)

// A card staged while a turn carried out an administrator's message
// (CreateApprovalForAdmin, ADR-0115) names that administrator on the resume
// row its settlement enqueues, however the card came to be armed, so the
// resume turn runs in Manual approvals like the message's own turn.

const resumeAdmin = "robbie@ops"

func stageAdminResume(t *testing.T, s *Store, convID, tool string, arm bool) *Approval {
	t.Helper()
	ctx := context.Background()
	a, err := s.CreateApprovalForAdmin(ctx, convID, resumeUser, resumeAdmin, tool, "call_"+tool, `{}`, 0, ApprovalSeat{})
	if err != nil {
		t.Fatalf("CreateApprovalForAdmin: %v", err)
	}
	if a.AdminEmail != resumeAdmin {
		t.Fatalf("staged card names administrator %q, want %q", a.AdminEmail, resumeAdmin)
	}
	if arm {
		ok, err := s.ArmApprovalResume(ctx, resumeUser, a.ID, false, false)
		if err != nil || !ok {
			t.Fatalf("ArmApprovalResume = %t, %v", ok, err)
		}
	}
	return a
}

func decline(t *testing.T, s *Store, id string) {
	t.Helper()
	if ok, err := s.ClaimApproval(context.Background(), resumeUser, id, "rejected", "User declined this action."); err != nil || !ok {
		t.Fatalf("decline: %t, %v", ok, err)
	}
}

func TestClaimApprovalResume_CarriesTheAdministratorOn(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		settle     func(t *testing.T, s *Store, convID string)
		wantSender string
	}{
		"the owner's own card": {
			settle: func(t *testing.T, s *Store, convID string) {
				decline(t, s, stageResume(t, s, convID, "mcp_deals_update_deal", true).ID)
			},
		},
		"a card the administrator's message staged, declined": {
			settle: func(t *testing.T, s *Store, convID string) {
				decline(t, s, stageAdminResume(t, s, convID, "mcp_deals_update_deal", true).ID)
			},
			wantSender: resumeAdmin,
		},
		// A tool that did not opt in is armed only once its approved call
		// fails; the card must still say who it was staged for.
		"an approved call that failed, armed afterwards": {
			settle: func(t *testing.T, s *Store, convID string) {
				a := stageAdminResume(t, s, convID, "mcp_sendgrid_send_email", false)
				approveWithResult(t, s, a.ID, true)
				if ok, err := s.ArmFailedApprovalResume(context.Background(), resumeUser, a.ID); err != nil || !ok {
					t.Fatalf("ArmFailedApprovalResume = %t, %v", ok, err)
				}
			},
			wantSender: resumeAdmin,
		},
		// One turn carries both on, so it is clamped as a whole.
		"the owner's card and the administrator's, together": {
			settle: func(t *testing.T, s *Store, convID string) {
				own := stageResume(t, s, convID, "mcp_deals_update_deal", true)
				adm := stageAdminResume(t, s, convID, "mcp_deals_update_deal_b", true)
				approveWithResult(t, s, own.ID, false)
				decline(t, s, adm.ID)
			},
			wantSender: resumeAdmin,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			conv := resumeConv(t, s)
			tc.settle(t, s, conv.ID)
			res := claimResume(t, s, conv.ID)
			if res.Input == nil {
				t.Fatalf("result = %+v, want a resume input", res)
			}
			if res.Input.SenderEmail != tc.wantSender {
				t.Fatalf("resume row sender = %q, want %q", res.Input.SenderEmail, tc.wantSender)
			}
			rows := resumeRows(t, s, conv.ID)
			if len(rows) != 1 || rows[0].SenderEmail != tc.wantSender {
				t.Fatalf("stored resume rows = %+v, want one naming %q", rows, tc.wantSender)
			}
		})
	}
}

// The owner's own turn auto-approving connectors in an Autonomous chat claims
// the settled cards still waiting to resume; when one was staged for an
// administrator's message, the resume it enqueues names them too.
func TestAutoApproveEnableMCPConnectors_CarriesTheAdministratorOn(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	conv := resumeConv(t, s)
	adm := stageAdminResume(t, s, conv.ID, "mcp_deals_update_deal", true)
	decline(t, s, adm.ID)

	res, err := s.AutoApproveEnableMCPConnectors(context.Background(), AutoApproveConnectorsRequest{
		UserEmail: resumeUser, ConversationID: conv.ID, ToolName: "enable_mcp_connectors",
		ToolCallID: "call_connectors", ArgsJSON: `{}`, ResultText: "enabled",
		MergedServers: []string{"deals"}, AllowResume: true, MaxPerHour: 10, MaxPending: 20,
	})
	if err != nil {
		t.Fatalf("AutoApproveEnableMCPConnectors: %v", err)
	}
	if res.ResumeInput == nil || len(res.ResumeClaimed) != 2 {
		t.Fatalf("result = %+v, want one resume for the declined card and the connectors", res)
	}
	if res.ResumeInput.SenderEmail != resumeAdmin {
		t.Fatalf("resume row sender = %q, want %q", res.ResumeInput.SenderEmail, resumeAdmin)
	}
}

// A card for an administrator's message must name them: without the name, a
// resume of it would run in the owner's mode.
func TestCreateApprovalForAdmin_RequiresTheAdministrator(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	conv := resumeConv(t, s)
	if a, err := s.CreateApprovalForAdmin(context.Background(), conv.ID, resumeUser, " ", "mcp_deals_update_deal", "call_1", `{}`, 0, ApprovalSeat{}); err == nil {
		t.Fatalf("CreateApprovalForAdmin with no administrator = %+v, want an error", a)
	}
	pending, err := s.ListPendingApprovals(context.Background(), resumeUser, conv.ID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending cards = %+v, %v; want none", pending, err)
	}
}
