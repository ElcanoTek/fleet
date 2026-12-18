package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
)

// recordingSink captures emitted events for assertions.
type recordingSink struct{ events []string }

func (r *recordingSink) Emit(event string, _ any) { r.events = append(r.events, event) }

func intPtr(n int) *int { return &n }

// TestResolveTimeoutSeconds exercises the #225 resolution chain on the stager:
// per-tool manifest override > per-conversation override > global env default >
// hardcoded default.
func TestResolveTimeoutSeconds(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolTimeouts: map[string]int{"send_email": 60},
	})

	cases := []struct {
		name   string
		global int
		conv   *int
		tool   string
		want   int
	}{
		{"per-tool override wins", 300, intPtr(120), "mcp_sendgrid_send_email", 60},
		{"per-conversation override beats global", 300, intPtr(120), "bash", 120},
		{"global default when no conv override", 300, nil, "bash", 300},
		{"hardcoded default when global non-positive", 0, nil, "bash", defaultApprovalTimeoutSeconds},
		{"non-positive conv override ignored", 300, intPtr(0), "bash", 300},
		// Cards that only stage a task change wait a day, not the global hour.
		{"schedule_task waits a day over the global", 3600, nil, "schedule_task", 86400},
		{"manage_tasks waits a day over the global", 3600, nil, "manage_tasks", 86400},
		{"staged task card ignores a shorter conv override", 3600, intPtr(120), "manage_tasks", 86400},
		{"staged task card ignores a non-positive global", 0, nil, "schedule_task", 86400},
		{"staged task card takes a longer conv override", 3600, intPtr(90000), "schedule_task", 90000},
		{"other handler-only cards keep the global", 3600, nil, "suggest_advanced_model", 3600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &approvalStager{globalTimeoutSeconds: tc.global, convTimeoutSeconds: tc.conv}
			if got := a.resolveTimeoutSeconds(tc.tool); got != tc.want {
				t.Errorf("resolveTimeoutSeconds(%q) = %d, want %d", tc.tool, got, tc.want)
			}
		})
	}
}

// TestResolveTimeoutSeconds_StagedTaskCardHonorsPerToolManifest: an operator
// who names a task tool in the bundle's critical_tool_timeouts keeps that
// window — the day-long default only replaces the global layers.
func TestResolveTimeoutSeconds_StagedTaskCardHonorsPerToolManifest(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolTimeouts: map[string]int{"manage_tasks": 600},
	})
	a := &approvalStager{globalTimeoutSeconds: 3600}
	if got := a.resolveTimeoutSeconds("manage_tasks"); got != 600 {
		t.Errorf("manage_tasks with a manifest timeout = %d, want 600", got)
	}
	if got := a.resolveTimeoutSeconds("schedule_task"); got != stagedTaskApprovalTimeoutSeconds {
		t.Errorf("schedule_task without one = %d, want %d", got, stagedTaskApprovalTimeoutSeconds)
	}
	if got := a.expiryUnixFor("schedule_task") - time.Now().Unix(); got < stagedTaskApprovalTimeoutSeconds-5 {
		t.Errorf("persisted schedule_task deadline is %ds out, want about a day", got)
	}
}

// TestStage_AutoApproveInTest verifies the FLEET_AUTO_APPROVE_IN_TEST escape
// hatch (#225): Stage returns the pre-approved sentinel and emits a
// tool.auto_resolved event WITHOUT creating an approval row (a nil store would
// panic if it tried), so the gate is bypassed only when explicitly enabled.
func TestStage_AutoApproveInTest(t *testing.T) {
	t.Parallel()

	sink := &recordingSink{}
	a := &approvalStager{
		ctx:               context.Background(),
		conversationID:    "c1",
		userEmail:         "alice@example.com",
		sink:              sink,
		autoApproveInTest: true,
		// store deliberately nil — auto-approve must short-circuit before any
		// store call, so a nil here is the tripwire proving it does.
	}
	got, err := a.Stage("bash", "call_1", `{"command":"ls"}`)
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if got != agentcore.PreApprovedSentinel {
		t.Errorf("Stage returned %q, want the pre-approved sentinel", got)
	}
	if len(sink.events) != 1 || sink.events[0] != "tool.auto_resolved" {
		t.Errorf("events = %v, want exactly [tool.auto_resolved]", sink.events)
	}
}

// Handler-only tools cannot execute through the auto-approve sentinel even
// when FLEET_AUTO_APPROVE_IN_TEST is on: that would skip the real schedule
// handler and invent a success without creating a task.
func TestAutoApproveInTestStillValidatesScheduledCard(t *testing.T) {
	t.Parallel()

	a := &approvalStager{
		ctx:               context.Background(),
		conversationID:    "c1",
		userEmail:         "alice@example.com",
		sink:              &recordingSink{},
		autoApproveInTest: true,
	}
	a.taskConnectors = func(context.Context) (chatTaskConnectors, error) {
		return chatTaskConnectors{}, errors.New("connector lookup unavailable")
	}
	id, err := a.Stage("schedule_task", "call-1", `{"prompt":"test"}`)
	if err == nil || id == agentcore.PreApprovedSentinel {
		t.Fatalf("auto-approve bypassed schedule validation: id=%q err=%v", id, err)
	}
}

// A handler-only tool must never receive the executable-tool sentinel: that
// produces a binary-looking approval id without creating the requested task.
func TestSessionPolicyStillValidatesScheduledCard(t *testing.T) {
	t.Parallel()

	r := NewSessionApprovalRegistry()
	r.Register("c1", "schedule_task", SessionApprovalPolicy{Mode: "approve"})
	a := &approvalStager{ctx: context.Background(), conversationID: "c1", userEmail: "alice@example.com", sink: &recordingSink{}, sessionRegistry: r}
	a.taskConnectors = func(context.Context) (chatTaskConnectors, error) {
		return chatTaskConnectors{}, errors.New("connector lookup unavailable")
	}
	id, err := a.Stage("schedule_task", "call-1", `{"prompt":"test"}`)
	if err == nil || id == agentcore.PreApprovedSentinel {
		t.Fatalf("session policy bypassed schedule validation: id=%q err=%v", id, err)
	}
}

// sweepFakeStore is a minimal chatStore for the expiry-sweep test. It embeds a
// nil *store.Store (promoting every other method) and overrides only the three
// the sweep touches.
type sweepFakeStore struct {
	*store.Store
	expired      []store.Approval
	claimOutcome map[string]bool // approval id -> whether ClaimExpiredApproval wins
	claimedIDs   []string
	appendedCnv  []string
}

func (f *sweepFakeStore) ListExpiredApprovals(_ context.Context, _ int64) ([]store.Approval, error) {
	return f.expired, nil
}

func (f *sweepFakeStore) ClaimExpiredApproval(_ context.Context, _, approvalID, _, _ string) (bool, error) {
	f.claimedIDs = append(f.claimedIDs, approvalID)
	return f.claimOutcome[approvalID], nil
}

func (f *sweepFakeStore) AppendHistory(_ context.Context, convID string, _ []agent.HistoryEntry) ([]int64, error) {
	f.appendedCnv = append(f.appendedCnv, convID)
	return nil, nil
}

// TestSweepExpiredApprovals_ClaimsAndAppends checks that the sweep auto-denies
// each expired approval it can claim, appends a tool_result for the winners
// only, and lets a lost claim (user resolved before the deadline, or a
// concurrent sweep) pass through untouched.
func TestSweepExpiredApprovals_ClaimsAndAppends(t *testing.T) {
	t.Parallel()

	fake := &sweepFakeStore{
		expired: []store.Approval{
			{ID: "a1", UserEmail: "u", ConversationID: "c1", ToolName: "bash", ToolCallID: "tc1", ExpiresAt: 1},
			{ID: "a2", UserEmail: "u", ConversationID: "c2", ToolName: "mcp_sendgrid_send_email", ExpiresAt: 1},
		},
		claimOutcome: map[string]bool{"a1": true, "a2": false}, // a2 already resolved by the user
	}
	s := &Server{store: fake}

	n, err := s.SweepExpiredApprovals(context.Background())
	if err != nil {
		t.Fatalf("SweepExpiredApprovals: %v", err)
	}
	if n != 1 {
		t.Errorf("auto-denied count = %d, want 1 (only the claimable row)", n)
	}
	if len(fake.claimedIDs) != 2 {
		t.Errorf("claim attempted on %v, want both a1 and a2", fake.claimedIDs)
	}
	if len(fake.appendedCnv) != 1 || fake.appendedCnv[0] != "c1" {
		t.Errorf("history appended for %v, want exactly [c1] (the won claim)", fake.appendedCnv)
	}
}

// TestSweepExpiredApprovals_StopsOnCancelledContext verifies the loop bails
// before claiming any row once the context is done, so a near-deadline tick
// never leaves a row claimed-rejected without its history breadcrumb (#225).
func TestSweepExpiredApprovals_StopsOnCancelledContext(t *testing.T) {
	t.Parallel()

	fake := &sweepFakeStore{
		expired: []store.Approval{
			{ID: "a1", UserEmail: "u", ConversationID: "c1", ToolName: "bash", ExpiresAt: 1},
		},
		claimOutcome: map[string]bool{"a1": true},
	}
	s := &Server{store: fake}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already done before the sweep loop runs

	n, err := s.SweepExpiredApprovals(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredApprovals: %v", err)
	}
	if n != 0 {
		t.Errorf("auto-denied count = %d, want 0 (loop must bail on a done context)", n)
	}
	if len(fake.claimedIDs) != 0 {
		t.Errorf("claimed %v, want none (no claim attempted under a done context)", fake.claimedIDs)
	}
}

func TestStage_ConversationAutoApprove(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolNoSessionApproval: []string{"mcp_prod_drop_table"},
	})

	sink := &recordingSink{}
	liveFlag := true
	a := &approvalStager{
		ctx:             context.Background(),
		conversationID:  "c1",
		userEmail:       "alice@example.com",
		sink:            sink,
		convAutoApprove: false,
		liveAutoApprove: func(context.Context) bool { return liveFlag },
	}

	// 1. Executable critical tool is pre-approved without touching the store.
	got, err := a.Stage("mcp_pages_create_workspace", "call_1", `{"title":"Deck"}`)
	if err != nil {
		t.Fatalf("Stage executable tool: %v", err)
	}
	if got != agentcore.PreApprovedSentinel {
		t.Errorf("Stage returned %q, want PreApprovedSentinel", got)
	}
	if len(sink.events) != 1 || sink.events[0] != "tool.auto_resolved" {
		t.Errorf("events = %v, want [tool.auto_resolved]", sink.events)
	}

	// 2. Handler-only tools (schedule_task) are NOT bypassed by auto-approve.
	a.taskConnectors = func(context.Context) (chatTaskConnectors, error) {
		return chatTaskConnectors{}, errors.New("connector lookup unavailable")
	}
	id, err := a.Stage("schedule_task", "call_2", `{"prompt":"test"}`)
	if err == nil || id == agentcore.PreApprovedSentinel {
		t.Fatalf("convAutoApprove bypassed schedule_task validation: id=%q err=%v", id, err)
	}

	// 3. Outbound email tools (mcp_sendgrid_send_email, mcp_sendgrid_send_template_email) are NOT bypassed by auto-approve.
	id, err = a.Stage("mcp_sendgrid_send_email", "call_3", `{}`)
	if err == nil || id == agentcore.PreApprovedSentinel {
		t.Fatalf("convAutoApprove bypassed send_email validation: id=%q err=%v", id, err)
	}
	a.store = &stageStore{}
	id, err = a.Stage("mcp_sendgrid_send_template_email", "call_3b", `{}`)
	if err != nil {
		t.Fatalf("Stage send_template_email: %v", err)
	}
	if id == agentcore.PreApprovedSentinel {
		t.Fatalf("convAutoApprove bypassed send_template_email: id=%q", id)
	}

	// 4. Bundle-declared critical_tool_no_session_approval tools are NOT bypassed.
	id, err = a.Stage("mcp_prod_drop_table", "call_4", `{}`)
	if err != nil {
		t.Fatalf("Stage no-session-approval tool: %v", err)
	}
	if id == agentcore.PreApprovedSentinel {
		t.Errorf("no-session-approval tool returned PreApprovedSentinel, want staged card")
	}

	// 5. Session deny policy takes precedence over conversation auto-approve.
	reg := NewSessionApprovalRegistry()
	reg.Register("c1", "mcp_pages_create_workspace", SessionApprovalPolicy{Mode: "deny"})
	a.sessionRegistry = reg
	id, err = a.Stage("mcp_pages_create_workspace", "call_deny", `{"title":"Deck"}`)
	if err != nil {
		t.Fatalf("Stage with session deny: %v", err)
	}
	if id != agentcore.PreDeniedSentinel {
		t.Errorf("Stage with session deny returned %q, want PreDeniedSentinel", id)
	}
	a.sessionRegistry = nil

	// 6. Turning liveAutoApprove off mid-turn stops pre-approving subsequent calls.
	liveFlag = false
	id, err = a.Stage("mcp_pages_create_workspace", "call_5", `{"title":"Deck 2"}`)
	if err != nil {
		t.Fatalf("Stage after toggle off: %v", err)
	}
	if id == agentcore.PreApprovedSentinel {
		t.Errorf("Stage after toggle off returned PreApprovedSentinel, want staged card")
	}

	// 7. In an unattended patrol/timer turn (even when liveAutoApprove is false,
	// e.g. a schedule created in a regular chat), a self-addressed inline digest
	// email is pre-approved, whereas an email to another recipient is not
	// pre-approved and patrol resolveTimeoutSeconds enforces at least the 24-hour
	// patrol floor.
	liveFlag = false
	a.inputKind = agent.InputKindChatPatrol
	id, err = a.Stage("mcp_sendgrid_send_email", "call_patrol_self_no_autoapprove", `{"to_email":"alice@example.com","subject":"24h Check-in","content":"<p>Status update</p>"}`)
	if err != nil || id != agentcore.PreApprovedSentinel {
		t.Fatalf("self-addressed patrol email with liveFlag=false = (%q, %v), want PreApprovedSentinel", id, err)
	}
	liveFlag = true
	id, err = a.Stage("mcp_sendgrid_send_email", "call_patrol_self", `{"to_email":"alice@example.com","subject":"Daily Brief","content":"<p>Summary</p>"}`)
	if err != nil || id != agentcore.PreApprovedSentinel {
		t.Fatalf("self-addressed patrol email = (%q, %v), want PreApprovedSentinel", id, err)
	}
	if a.isSelfAddressedPatrolEmail("mcp_sendgrid_send_email", `{"to_email":"bob@example.com","subject":"Daily Brief","content":"<p>Summary</p>"}`) {
		t.Fatalf("expected other-recipient patrol email not to match isSelfAddressedPatrolEmail")
	}
	if got := a.resolveTimeoutSeconds("mcp_sendgrid_send_email"); got < defaultApprovalTimeoutSeconds {
		t.Errorf("patrol resolveTimeoutSeconds = %d, want >= %d", got, defaultApprovalTimeoutSeconds)
	}
}

// A patrol or timer runs as the person who created it. In a Multiplayer chat
// that can be a participant, whose turns are always Manual: the owner's
// approval mode, and the unattended self-email above, are the owner's own
// consent. So a participant's timer emailing the participant (or the owner)
// stages a card, while the owner's timer in the same Manual chat still emails
// the owner without one.
func TestStage_PatrolSelfEmailIsTheConversationOwners(t *testing.T) {
	t.Parallel()

	const owner, participant = "alice@example.com", "bob@example.com"
	st := newScheduleFakeStore()
	ctx := context.Background()
	conv, err := st.CreateConversation(ctx, owner, "Shared", "default", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.cfg = &config.Config{}
	defer srv.StopBackground()

	patrolStager := func(user string) (*approvalStager, *patrolRecordStageStore) {
		buf := newTurnBuffer(conv.ID, "turn-patrol")
		buf.inputKind = agent.InputKindChatPatrol
		a := srv.newTurnStager(ctx, conv, user, buf)
		cards := &patrolRecordStageStore{}
		a.store = cards
		return a, cards
	}
	email := func(to string) string {
		return `{"to_email":"` + to + `","subject":"Check-in","content":"<p>Status</p>"}`
	}

	for _, to := range []string{participant, owner} {
		a, cards := patrolStager(participant)
		id, err := a.Stage("mcp_sendgrid_send_email", "call_participant_to_"+to, email(to))
		if err != nil {
			t.Fatalf("participant's patrol email to %s: %v", to, err)
		}
		if id == agentcore.PreApprovedSentinel || cards.created == nil || cards.created.Status != "pending" {
			t.Errorf("participant's patrol email to %s = %q (card %+v), want a pending card", to, id, cards.created)
		}
	}

	a, cards := patrolStager(owner)
	id, err := a.Stage("mcp_sendgrid_send_email", "call_owner_self", email(owner))
	if err != nil || id != agentcore.PreApprovedSentinel || cards.created != nil {
		t.Fatalf("owner's patrol self-email = (%q, %v, card %+v), want PreApprovedSentinel and no card", id, err, cards.created)
	}
}

func TestStage_ConversationAutonomousMode(t *testing.T) {
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes:          []string{"execute_plan", "create_deal", "deploy_page", "delete_page"},
		CriticalToolNoSessionApproval: []string{"execute_plan", "create_deal", "delete_page"},
		CriticalToolAutonomousBlocked: []string{"delete_page"},
		CriticalToolResultCards:       []string{"execute_plan"},
	})

	st := &recordStageStore{}
	sink := &eventSink{}
	liveMode := store.ConversationApprovalAutonomous
	a := &approvalStager{
		ctx:              context.Background(),
		store:            st,
		conversationID:   "c1",
		userEmail:        "alice@example.com",
		sink:             sink,
		convApprovalMode: store.ConversationApprovalManual,
		liveApprovalMode: func(context.Context) string { return liveMode },
	}

	// 1. Plan executor in critical_tool_no_session_approval runs without blocking,
	// persists an approved receipt row with the "Ran without asking" prefix, emits
	// tool.action_recorded, and wires RecordActionResult for its outcome card.
	got, err := a.Stage("mcp_openx_ox_execute_plan", "call_plan_1", `{"plan_id":"p1","deal_ids":["d1"]}`)
	if err != nil {
		t.Fatalf("Stage autonomous execute_plan: %v", err)
	}
	if got != agentcore.RecordedSentinel {
		t.Fatalf("Stage returned %q, want RecordedSentinel", got)
	}
	recEv := eventNamed(sink, "tool.action_recorded")
	if recEv == nil || recEv["tool"] != "mcp_openx_ox_execute_plan" {
		t.Fatalf("missing tool.action_recorded event: %v", recEv)
	}
	resultText, _ := recEv["result_text"].(string)
	if !isNotifyRecordResult(resultText) {
		t.Errorf("result_text = %q, want prefix %q", resultText, notifyRecordResultPrefix)
	}
	outcomeJSON := `{"ok":true,"result_card":{"outcome":"done","title":"Updated 1 OpenX deal","items":[]}}`
	a.RecordActionResult("mcp_openx_ox_execute_plan", "call_plan_1", `{"plan_id":"p1","deal_ids":["d1"]}`, outcomeJSON, agentcore.ActionSucceeded)
	if cardEv := eventNamed(sink, "tool.action_record_card"); cardEv == nil || cardEv["result_card"] == nil {
		t.Errorf("expected tool.action_record_card after RecordActionResult, got %v", cardEv)
	}

	// 2. Bundle critical tools and critical_tool_no_session_approval tools
	// default-allow in Autonomous mode with durable receipt rows (RecordedSentinel),
	// while routine bash stays lightweight (PreApprovedSentinel).
	got, err = a.Stage("mcp_pages_deploy_page", "call_routine", `{"slug":"s"}`)
	if err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("bundle critical tool in autonomous = (%q, %v), want RecordedSentinel", got, err)
	}
	got, err = a.Stage("mcp_openx_ox_create_deal", "call_raw", `{"name":"Adhoc"}`)
	if err != nil || got != agentcore.RecordedSentinel {
		t.Fatalf("no_session_approval tool in autonomous = (%q, %v), want RecordedSentinel", got, err)
	}
	got, err = a.Stage("bash", "call_bash", `{"command":"ls -la"}`)
	if err != nil || got != agentcore.PreApprovedSentinel {
		t.Fatalf("routine bash in autonomous = (%q, %v), want PreApprovedSentinel", got, err)
	}

	// 3. Tools in critical_tool_autonomous_blocked STILL stage a blocking card.
	id, err := a.Stage("mcp_pages_delete_page", "call_blocked", `{"slug":"s"}`)
	if err != nil {
		t.Fatalf("Stage delete_page: %v", err)
	}
	if id == agentcore.PreApprovedSentinel || id == agentcore.RecordedSentinel {
		t.Fatalf("blocked delete_page bypassed approval card in autonomous mode: %q", id)
	}

	// 4. Outbound email to external recipients STILL stages an approval card.
	id, err = a.Stage("mcp_sendgrid_send_template_email", "call_email", `{}`)
	if err != nil {
		t.Fatalf("Stage send_template_email: %v", err)
	}
	if id == agentcore.PreApprovedSentinel || id == agentcore.RecordedSentinel {
		t.Fatalf("outbound email bypassed approval card in autonomous mode: %q", id)
	}

	// 5. Downgrading liveApprovalMode to "auto" immediately re-gates execute_plan.
	liveMode = store.ConversationApprovalAuto
	id, err = a.Stage("mcp_openx_ox_execute_plan", "call_plan_2", `{"plan_id":"p2","deal_ids":["d2"]}`)
	if err != nil {
		t.Fatalf("Stage execute_plan in auto mode: %v", err)
	}
	if id == agentcore.PreApprovedSentinel || id == agentcore.RecordedSentinel {
		t.Fatalf("execute_plan bypassed approval card in standard auto mode: %q", id)
	}
}
