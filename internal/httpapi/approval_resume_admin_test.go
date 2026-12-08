package httpapi

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// An administrator's message runs in Manual approvals whatever the chat's
// mode (ADR-0115). The turn fleet starts once a card that message staged is
// settled (docs/RESUME-AFTER-APPROVAL.md) carries on the administrator's
// work, not the owner's, so it keeps the same clamp.

const resumeTestAdmin = "robbie@ops"

// autonomousNote opens the note an owner's own turn in an Autonomous chat
// reads (appendTurnApprovalModeContext).
const autonomousNote = "[Conversation approval mode: autonomous"

// modeRecordingEngine records the approval mode each turn's stager governs it
// with, then runs the turn on the real Manager.
type modeRecordingEngine struct {
	*resumeEngine
	mu    sync.Mutex
	modes []string
}

func (e *modeRecordingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if a, ok := in.ApprovalStager.(*approvalStager); ok {
		e.mu.Lock()
		e.modes = append(e.modes, a.effectiveApprovalMode())
		e.mu.Unlock()
	}
	return e.resumeEngine.RunTurn(ctx, in, sink)
}

func (e *modeRecordingEngine) takeModes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.modes
	e.modes = nil
	return out
}

// newAutonomousResumeHarness is a resume harness whose owner accepted the
// Autonomous policy, with the turn engine recording each turn's mode.
func newAutonomousResumeHarness(t *testing.T) (*resumeHarness, *modeRecordingEngine) {
	t.Helper()
	h := newResumeHarness(t, resumePolicy(0), 30*time.Millisecond)
	eng := &modeRecordingEngine{resumeEngine: h.s.agent.(*resumeEngine)}
	h.s.agent = eng
	if err := h.s.concreteStore(t).AcceptAutonomousPolicy(context.Background(), resumeTestUser, store.CurrentAutonomousPolicyVersion); err != nil {
		t.Fatal(err)
	}
	return h, eng
}

func (h *resumeHarness) autonomousConversation() *store.Conversation {
	h.t.Helper()
	conv := h.conversation()
	if err := h.s.store.SetApprovalMode(context.Background(), resumeTestUser, conv.ID, store.ConversationApprovalAutonomous); err != nil {
		h.t.Fatal(err)
	}
	return conv
}

// declineAndResume declines the card and waits for the resume turn it starts
// to finish, returning the queue row that carried it.
func (h *resumeHarness) declineAndResume(convID, approvalID string) *store.InputQueueRow {
	h.t.Helper()
	if out := h.resolve(convID, approvalID, false); out["status"] != "rejected" || out["resume"] != true {
		h.t.Fatalf("decline answer = %v", out)
	}
	res := h.decision()
	if res.Input == nil {
		h.t.Fatalf("decision = %+v, want a resume input", res)
	}
	h.idle(convID)
	return res.Input
}

// The owner declines (or lets time out) a card an administrator's message
// staged in an Autonomous chat. The turn that carries on runs in Manual like
// the message's own turn did: its stager stages every critical action for
// the owner, and the model is not told the chat runs autonomously. The
// owner's own card in the same kind of chat still resumes in Autonomous, so
// the clamp follows the administrator's work, not the chat.
func TestApprovalResume_AdminMessageCardResumesInManual(t *testing.T) {
	h, eng := newAutonomousResumeHarness(t)

	own := h.autonomousConversation()
	a := h.stage(own.ID, resumeToolA, "call_own")
	if row := h.declineAndResume(own.ID, a.ID); row.SenderEmail != "" {
		t.Fatalf("the owner's own resume row names sender %q", row.SenderEmail)
	}
	if modes := eng.takeModes(); len(modes) != 1 || modes[0] != store.ConversationApprovalAutonomous {
		t.Fatalf("the owner's own resume turn ran in %v, want [autonomous] (fixture)", modes)
	}
	if reqs := h.resumeRequests(); len(reqs) != 1 || !strings.Contains(reqs[0].body, autonomousNote) {
		t.Fatalf("the owner's own resume turn lacks the Autonomous note (fixture): %d requests", len(reqs))
	}

	admin := h.autonomousConversation()
	ctx := withAdminSender(context.Background(), resumeTestAdmin)
	b := h.stageIn(ctx, agent.InputKindAdminMessage, agent.TextContent{
		Text: "[Message from an administrator: " + resumeTestAdmin + "]\nUpdate the deal floor to 2.50.",
		Kind: agent.InputKindAdminMessage, AdminEmail: resumeTestAdmin,
	}, admin.ID, resumeToolA, "call_admin")
	row := h.declineAndResume(admin.ID, b.ID)
	if modes := eng.takeModes(); len(modes) != 1 || modes[0] != store.ConversationApprovalManual {
		t.Fatalf("the resume of an administrator's message ran in %v, want [manual]", modes)
	}
	reqs := h.resumeRequests()
	if len(reqs) != 2 {
		t.Fatalf("%d resume requests, want 2", len(reqs))
	}
	if strings.Contains(reqs[1].body, autonomousNote) {
		t.Fatal("the resume of an administrator's message told the model the chat runs autonomously")
	}
	if row.SenderEmail != resumeTestAdmin {
		t.Fatalf("the resume row's sender = %q, want the administrator %q", row.SenderEmail, resumeTestAdmin)
	}
	// The resume input stays fleet's notice: it names no administrator as
	// its writer.
	inputs := h.resumeInputs(admin.ID)
	if len(inputs) != 1 || inputs[0].AdminEmail != "" {
		t.Fatalf("persisted resume inputs = %+v, want one with no admin_email", inputs)
	}
}

// A card a resume turn of an administrator's message stages records the
// administrator too, so the turn its settlement starts is clamped as well:
// the clamp holds along the whole chain until the owner writes again.
func TestApprovalResume_AdminChainStaysManual(t *testing.T) {
	h, eng := newAutonomousResumeHarness(t)
	conv := h.autonomousConversation()
	ctx := withAdminSender(context.Background(), resumeTestAdmin)
	a := h.stageIn(ctx, agent.InputKindApprovalResume, agent.TextContent{
		Text: "[Approval resolved] " + resumeToolA + " outcome=approved. (Written by fleet, not the user.)",
		Kind: agent.InputKindApprovalResume,
	}, conv.ID, resumeToolA, "call_chain")
	row := h.declineAndResume(conv.ID, a.ID)
	if modes := eng.takeModes(); len(modes) != 1 || modes[0] != store.ConversationApprovalManual {
		t.Fatalf("the next resume ran in %v, want [manual]", modes)
	}
	if row.SenderEmail != resumeTestAdmin {
		t.Fatalf("the next resume row's sender = %q, want the administrator %q", row.SenderEmail, resumeTestAdmin)
	}
}
