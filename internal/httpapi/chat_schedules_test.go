package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

type scheduleFakeStore struct {
	*fakeChatStore
	schedules map[string]store.ChatSchedule
	// refreshErrs fails that many RefreshClaimedPatrolInput calls first.
	refreshErrs int
}

func newScheduleFakeStore() *scheduleFakeStore {
	return &scheduleFakeStore{
		fakeChatStore: newFakeChatStore(),
		schedules:     map[string]store.ChatSchedule{},
	}
}

func (s *scheduleFakeStore) SetAutoApprove(_ context.Context, userEmail, convID string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[convID]
	if !ok || c.UserEmail != userEmail {
		return store.ErrConversationNotFound
	}
	c.AutoApprove = enabled
	if enabled {
		if c.EffectiveApprovalMode() != store.ConversationApprovalAutonomous {
			c.ApprovalMode = store.ConversationApprovalAuto
		}
	} else {
		c.ApprovalMode = store.ConversationApprovalManual
	}
	return nil
}

func (s *scheduleFakeStore) SetApprovalMode(_ context.Context, userEmail, convID, mode string) error {
	normalized, ok := store.ParseConversationApprovalMode(mode)
	if !ok {
		return fmt.Errorf("invalid approval_mode %q", mode)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[convID]
	if !ok || c.UserEmail != userEmail {
		return store.ErrConversationNotFound
	}
	c.ApprovalMode = normalized
	c.AutoApprove = normalized != store.ConversationApprovalManual
	return nil
}

func (s *scheduleFakeStore) CreateChatSchedule(_ context.Context, in store.ChatScheduleInput) (*store.ChatSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[in.ConversationID]
	if !ok || c.UserEmail != in.UserEmail {
		return nil, store.ErrConversationNotFound
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, store.ErrInvalidChatSchedule
	}
	now := time.Now().Unix()
	kind := store.ChatScheduleKindPatrol
	nextRun := now + 3600
	if in.DurationSeconds > 0 {
		kind = store.ChatScheduleKindTimer
		nextRun = now + int64(in.DurationSeconds)
	}
	// Upsert existing active/paused recurring patrol when !AllowMultiple.
	if in.CronExpr != "" && !in.AllowMultiple {
		for id, existing := range s.schedules {
			if existing.ConversationID == in.ConversationID && existing.CronExpr != "" &&
				(existing.Status == store.ChatScheduleStatusActive || existing.Status == store.ChatScheduleStatusPaused) {
				existing.Title = in.Title
				existing.Prompt = in.Prompt
				existing.CronExpr = in.CronExpr
				existing.Status = store.ChatScheduleStatusActive
				existing.UpdatedAt = now
				s.schedules[id] = existing
				cp := existing
				return &cp, nil
			}
		}
	}
	sc := store.ChatSchedule{
		ID:              "sched-1",
		ConversationID:  in.ConversationID,
		UserEmail:       in.UserEmail,
		Title:           in.Title,
		Prompt:          in.Prompt,
		Kind:            kind,
		CronExpr:        in.CronExpr,
		Timezone:        "UTC",
		DurationSeconds: in.DurationSeconds,
		Status:          store.ChatScheduleStatusActive,
		NextRunAt:       nextRun,
		CreatedAt:       now,
		UpdatedAt:       now,
		FullHistory:     in.FullHistory != nil && *in.FullHistory,
	}
	s.schedules[sc.ID] = sc
	return &sc, nil
}

func (s *scheduleFakeStore) ListChatSchedules(_ context.Context, userEmail, convID string, includeTerminal bool) ([]store.ChatSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.ChatSchedule
	for _, sc := range s.schedules {
		if sc.ConversationID != convID || (userEmail != "" && sc.UserEmail != userEmail) {
			continue
		}
		if !includeTerminal && sc.Status != store.ChatScheduleStatusActive && sc.Status != store.ChatScheduleStatusPaused {
			continue
		}
		out = append(out, sc)
	}
	return out, nil
}

func (s *scheduleFakeStore) UpdateChatSchedule(_ context.Context, userEmail, convID, scheduleID string, patch store.ChatSchedulePatch) (*store.ChatSchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.schedules[scheduleID]
	if !ok || sc.ConversationID != convID || sc.UserEmail != userEmail {
		return nil, store.ErrChatScheduleNotFound
	}
	if patch.Title != nil {
		sc.Title = *patch.Title
	}
	if patch.Prompt != nil {
		sc.Prompt = *patch.Prompt
	}
	if patch.CronExpr != nil {
		sc.CronExpr = *patch.CronExpr
	}
	if patch.Status != nil {
		sc.Status = *patch.Status
	}
	if patch.FullHistory != nil {
		sc.FullHistory = *patch.FullHistory
	}
	sc.UpdatedAt = time.Now().Unix()
	s.schedules[scheduleID] = sc
	return &sc, nil
}

// RefreshClaimedPatrolInput gives a claimed patrol run its schedule's
// definition as the fake holds it now, as the real store does.
func (s *scheduleFakeStore) RefreshClaimedPatrolInput(_ context.Context, row *store.InputQueueRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshErrs > 0 {
		s.refreshErrs--
		return errors.New("fake: schedule read failed")
	}
	if row.Mode != store.InputModePatrol {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(row.ClientInputID, store.ChatPatrolInputKeyPrefix), ":")
	sc, ok := s.schedules[parts[0]]
	if !ok || len(parts) < 2 {
		return nil
	}
	run, _ := strconv.Atoi(parts[1])
	row.Message = store.ChatPatrolInputText(sc, run)
	row.PatrolFullHistory = sc.FullHistory
	for i := range s.queue {
		if s.queue[i].ID == row.ID {
			s.queue[i].Message = row.Message
		}
	}
	return nil
}

func (s *scheduleFakeStore) CancelChatSchedule(ctx context.Context, userEmail, convID, scheduleID string) (*store.ChatSchedule, error) {
	st := store.ChatScheduleStatusCancelled
	return s.UpdateChatSchedule(ctx, userEmail, convID, scheduleID, store.ChatSchedulePatch{Status: &st})
}

func (s *scheduleFakeStore) DeliverChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire, _ int) (models.ChatScheduleDelivery, error) {
	if fire.BudgetOpensAt > 0 {
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleRejected, Reason: models.ChatScheduleBusyBudget, OpensAt: fire.BudgetOpensAt}, nil
	}
	s.mu.Lock()
	sc, ok := s.schedules[fire.ScheduleID]
	s.mu.Unlock()
	if !ok {
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleGone}, nil
	}
	row, _, err := s.EnqueueInput(ctx, store.InputQueueRow{
		ID:             "q-patrol-1",
		ConversationID: fire.ConversationID,
		UserEmail:      fire.UserEmail,
		ClientInputID:  store.ChatScheduleInputKey(fire),
		Message:        store.ChatPatrolInputText(sc, fire.RunNumber),
		Attachments:    "[]",
		Mode:           store.InputModePatrol,
	})
	if err != nil {
		return models.ChatScheduleDelivery{}, err
	}
	return models.ChatScheduleDelivery{Outcome: models.ChatScheduleQueued, InputID: row.ID}, nil
}

// fakeChatScheduleEngine stands in for the scheduler: Run now claims the
// fake store's row, delivers through the server and settles the run count.
type fakeChatScheduleEngine struct {
	st    *scheduleFakeStore
	srv   *Server
	wakes []time.Time
}

func (e *fakeChatScheduleEngine) RunChatScheduleNow(ctx context.Context, scheduleID string) (models.ChatScheduleDelivery, error) {
	e.st.mu.Lock()
	sc, ok := e.st.schedules[scheduleID]
	e.st.mu.Unlock()
	if !ok {
		return models.ChatScheduleDelivery{}, store.ErrChatScheduleNotFound
	}
	fire := models.ChatScheduleFire{
		ScheduleID: sc.ID, ConversationID: sc.ConversationID, UserEmail: sc.UserEmail,
		Title: sc.Title, Prompt: sc.Prompt, CronExpr: sc.CronExpr, RunNumber: sc.RunCount + 1,
		Trigger: models.ChatScheduleTriggerManual, ClaimedAt: time.Now(),
	}
	d, err := e.srv.DeliverChatScheduleFire(ctx, fire)
	if err != nil {
		return d, err
	}
	if d.Reason == models.ChatScheduleBusyBudget {
		return d, models.ErrChatScheduleBudget
	}
	if d.Outcome == models.ChatScheduleQueued {
		e.st.mu.Lock()
		sc.RunCount++
		now := time.Now().Unix()
		sc.LastRunAt = &now
		e.st.schedules[scheduleID] = sc
		e.st.mu.Unlock()
	}
	// The real scheduler publishes a settled fire through the server.
	e.srv.ChatScheduleFireSettled(ctx, fire, d)
	return d, nil
}

func (e *fakeChatScheduleEngine) WakeChatSchedulesAt(t time.Time) { e.wakes = append(e.wakes, t) }

type patrolRecordingEngine struct {
	fakeEngine
	lastInputKind   string
	lastUserMessage string
	lastAdminEmail  string
	lastInput       TurnInput
	invokeTool      bool
}

func (e *patrolRecordingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	e.mu.Lock()
	e.lastInputKind = in.InputKind
	e.lastUserMessage = in.UserMessage
	e.lastAdminEmail = in.AdminEmail
	e.lastInput = in
	shouldCallTool := e.invokeTool
	e.mu.Unlock()

	if shouldCallTool {
		tool := tools.NewChatPatrolTool()
		_, err := tool.Run(ctx, fantasy.ToolCall{
			ID:    "call_patrol_1",
			Name:  tools.ChatPatrolToolName,
			Input: `{"action":"create","title":"2h Deal Patrol","prompt":"Check deal pacing and margin.","cron":"0 */2 * * *","auto_approve":true}`,
		})
		if err != nil {
			return nil, err
		}
	}
	return e.fakeEngine.RunTurn(ctx, in, sink)
}

func TestChatScheduleRoutes_AndPatrolDrain(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	eng := &patrolRecordingEngine{}
	srv := newDefaultChatServer(t, eng, st)
	srv.chatSchedules = &fakeChatScheduleEngine{st: st, srv: srv}
	defer srv.StopBackground()
	h := srv.Routes()

	conv, err := st.CreateConversation(context.Background(), "trader@elcanotek.com", "Deal Patrol Thread", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req = req.WithContext(asUser(req.Context(), "trader@elcanotek.com"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /conversations/{id}/schedules creates a patrol and enables auto_approve.
	rec := doJSON(http.MethodPost, "/conversations/"+conv.ID+"/schedules", `{
		"title": "Hourly Deal & Margin Patrol",
		"prompt": "Check all active deals for under-pacing and update the dashboard.",
		"cron": "0 */2 * * *",
		"timezone": "UTC",
		"auto_approve": true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /schedules status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Schedule    store.ChatSchedule   `json:"schedule"`
		Schedules   []store.ChatSchedule `json:"schedules"`
		AutoApprove bool                 `json:"auto_approve"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("unmarshal POST response: %v", err)
	}
	if !createResp.AutoApprove {
		t.Errorf("expected auto_approve=true after schedule creation")
	}
	if createResp.Schedule.Title != "Hourly Deal & Margin Patrol" || createResp.Schedule.Kind != "patrol" {
		t.Errorf("unexpected schedule: %+v", createResp.Schedule)
	}

	// 2. PATCH /conversations/{id}/schedules/{scheduleId} pauses and resumes.
	rec = doJSON(http.MethodPatch, "/conversations/"+conv.ID+"/schedules/"+createResp.Schedule.ID, `{"action":"pause"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH pause status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(http.MethodPatch, "/conversations/"+conv.ID+"/schedules/"+createResp.Schedule.ID, `{"action":"resume"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH resume status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 3. POST /conversations/{id}/schedules/{scheduleId}/run-now triggers a patrol turn
	// with InputKindChatPatrol.
	rec = doJSON(http.MethodPost, "/conversations/"+conv.ID+"/schedules/"+createResp.Schedule.ID+"/run-now", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST run-now status = %d, body = %s", rec.Code, rec.Body.String())
	}
	srv.DrainTurns(context.Background())

	eng.mu.Lock()
	gotKind := eng.lastInputKind
	gotMsg := eng.lastUserMessage
	eng.mu.Unlock()
	if gotKind != agent.InputKindChatPatrol {
		t.Errorf("drained patrol turn InputKind = %q, want %q", gotKind, agent.InputKindChatPatrol)
	}
	if !strings.Contains(gotMsg, "Hourly Deal & Margin Patrol") {
		t.Errorf("drained patrol turn message = %q, want schedule title", gotMsg)
	}

	// 4. DELETE /conversations/{id}/schedules/{scheduleId} cancels the patrol.
	rec = doJSON(http.MethodDelete, "/conversations/"+conv.ID+"/schedules/"+createResp.Schedule.ID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE schedule status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// TestPatrolRunLaunchesWithCurrentDefinition: the drain launches a patrol
// run with its schedule's definition as it is at launch, not the text the
// run waited in the queue with, so an edit made while it waited reaches it;
// a failed read of the schedule launches nothing and puts the run back.
func TestPatrolRunLaunchesWithCurrentDefinition(t *testing.T) {
	t.Parallel()
	st := newScheduleFakeStore()
	eng := &patrolRecordingEngine{}
	srv := newDefaultChatServer(t, eng, st)
	defer srv.StopBackground()
	ctx := context.Background()
	const user = "trader@elcanotek.com"
	conv, err := st.CreateConversation(ctx, user, "Patrol", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Title: "Sweep", Prompt: "Check the OLD thing.", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	fire := models.ChatScheduleFire{ScheduleID: sc.ID, ConversationID: conv.ID, UserEmail: user, RunNumber: 3, FireID: "f1", Trigger: models.ChatScheduleTriggerSchedule}
	if _, _, err := st.EnqueueInput(ctx, store.InputQueueRow{
		ID: "q-patrol", ConversationID: conv.ID, UserEmail: user, ClientInputID: store.ChatScheduleInputKey(fire),
		Message: store.ChatPatrolInputText(*sc, 3), Attachments: "[]", Mode: store.InputModePatrol,
	}); err != nil {
		t.Fatal(err)
	}
	newPrompt := "Check the NEW thing."
	if _, err := st.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, store.ChatSchedulePatch{Prompt: &newPrompt}); err != nil {
		t.Fatal(err)
	}
	launched := func() string {
		eng.mu.Lock()
		defer eng.mu.Unlock()
		return eng.lastUserMessage
	}
	rowState := func() string {
		st.mu.Lock()
		defer st.mu.Unlock()
		for _, r := range st.queue {
			if r.ID == "q-patrol" {
				return r.State
			}
		}
		return ""
	}

	st.mu.Lock()
	st.refreshErrs = 1
	st.mu.Unlock()
	srv.maybeDrainQueue(conv.ID)
	srv.DrainTurns(ctx)
	if got := launched(); got != "" || rowState() != store.InputStateQueued {
		t.Fatalf("after a failed schedule read: launched %q, row %s; want nothing launched and the run queued", got, rowState())
	}

	srv.maybeDrainQueue(conv.ID)
	srv.DrainTurns(ctx)
	if got := launched(); !strings.Contains(got, "Check the NEW thing.") || strings.Contains(got, "OLD") || !strings.Contains(got, "(run #3)") {
		t.Fatalf("launched %q; want the edited prompt, run #3", got)
	}
}

func TestChatPatrolTool_InvokedInsideTurn(t *testing.T) {
	t.Parallel()

	st := newScheduleFakeStore()
	eng := &patrolRecordingEngine{invokeTool: true}
	srv := newDefaultChatServer(t, eng, st)
	defer srv.StopBackground()
	h := srv.Routes()

	conv, err := st.CreateConversation(context.Background(), "trader@elcanotek.com", "Chat", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"conversation_id": conv.ID,
		"message":         "Please patrol my deals every 2 hours in this chat.",
	})
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(body))
	req = req.WithContext(asUser(req.Context(), "trader@elcanotek.com"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /chat status = %d, body = %s", rec.Code, rec.Body.String())
	}
	srv.DrainTurns(context.Background())

	// Verify the schedule was created and patrol.updated was emitted on the SSE stream,
	// while the model-callable chat_patrol tool did NOT elevate conv.AutoApprove without user consent.
	if !strings.Contains(rec.Body.String(), "event: patrol.updated") {
		t.Errorf("expected SSE stream to contain patrol.updated event, got:\n%s", rec.Body.String())
	}
	list, _ := st.ListChatSchedules(context.Background(), "trader@elcanotek.com", conv.ID, false)
	if len(list) != 1 || list[0].Title != "2h Deal Patrol" {
		t.Errorf("expected 1 created patrol schedule, got %+v", list)
	}
	updatedConv, _ := st.Get(context.Background(), "trader@elcanotek.com", conv.ID)
	if updatedConv != nil && updatedConv.AutoApprove {
		t.Errorf("model-invoked chat_patrol must not enable conversation auto_approve without explicit user action")
	}
}

// TestWriteScheduleError_RunNowRefusals: the Run now refusals reach the
// client as the right 4xx, not a 500.
func TestWriteScheduleError_RunNowRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want int
	}{
		{models.ErrChatScheduleQueueFull, http.StatusTooManyRequests},
		{models.ErrChatScheduleFiring, http.StatusConflict},
		{models.ErrChatScheduleNotRunnable, http.StatusBadRequest},
		{models.ErrChatScheduleNotFound, http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		writeScheduleError(rec, nil, tc.err)
		if rec.Code != tc.want {
			t.Errorf("%v: status %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

// TestWriteScheduleError_ArchivedChat: starting or resuming a patrol in an
// archived chat is refused with a sentence written here, not the store's
// "invalid chat schedule: …" text, so the browser's error catalog (which
// TestBackendErrorCatalog builds from this package) can translate it.
func TestWriteScheduleError_ArchivedChat(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		store.ErrScheduleInArchivedChat,
		fmt.Errorf("resume: %w", store.ErrScheduleInArchivedChat),
	} {
		rec := httptest.NewRecorder()
		writeScheduleError(rec, nil, err)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want %d", err, rec.Code, http.StatusBadRequest)
		}
		if got, want := strings.TrimSpace(rec.Body.String()), "this chat is archived; unarchive it before starting a patrol or timer"; got != want {
			t.Errorf("%v: body %q, want %q", err, got, want)
		}
	}
}

// TestScheduleRoutes_ArchivedChatRefusal: against the real store, creating a
// patrol in an archived chat and resuming one there both answer 400 with the
// sentence the browser's error catalog translates.
func TestScheduleRoutes_ArchivedChatRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const owner = "u@x.com"
	s := serverFixture(t)
	seedUsers(t, s, owner)
	st := s.concreteStore(t)
	h := s.Routes()
	conv, err := st.CreateConversation(ctx, owner, "Archived patrols", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	patrol, err := st.CreateChatSchedule(ctx, store.ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "check", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetArchived(ctx, owner, conv.ID, true); err != nil {
		t.Fatal(err)
	}
	const want = "this chat is archived; unarchive it before starting a patrol or timer"
	for _, tc := range []struct {
		name, method, path string
		body               any
	}{
		{"create", http.MethodPost, "/conversations/" + conv.ID + "/schedules", map[string]any{"prompt": "new", "cron": "0 10 * * *", "allow_multiple": true}},
		{"resume", http.MethodPatch, "/conversations/" + conv.ID + "/schedules/" + patrol.ID, map[string]any{"action": "resume"}},
	} {
		w := do(t, h, tc.method, tc.path, tc.body, owner)
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("%s in an archived chat: %d %q, want 400 %q", tc.name, w.Code, w.Body.String(), want)
		}
	}
}

// TestScheduleRunNow_PublishesOnce: a Run now's updates come from the fire's
// settle alone — one queue.updated, one patrol.updated, one drain kick — not
// again from the HTTP handler.
func TestScheduleRunNow_PublishesOnce(t *testing.T) {
	t.Parallel()
	st := newScheduleFakeStore()
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	srv.chatSchedules = &fakeChatScheduleEngine{st: st, srv: srv}
	defer srv.StopBackground()
	var mu sync.Mutex
	counts := map[string]int{}
	h := srv.Routes()
	conv, err := st.CreateConversation(context.Background(), "trader@elcanotek.com", "c", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := st.CreateChatSchedule(context.Background(), store.ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: "trader@elcanotek.com", Prompt: "Check.", CronExpr: "0 9 * * *",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A turn is running in the chat, so the drain kick does not start one
	// (whose own lifecycle would publish queue updates of its own).
	srv.inflightMu.Lock()
	srv.inflight[conv.ID] = inflightEntry{buf: newTurnBuffer(conv.ID, "running-turn"), token: 1, turnID: "running-turn"}
	srv.inflightMu.Unlock()
	srv.publishHook = func(kind string) {
		mu.Lock()
		defer mu.Unlock()
		counts[kind]++
	}
	req := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/schedules/"+sc.ID+"/run-now", bytes.NewBufferString(`{}`))
	req = req.WithContext(asUser(req.Context(), "trader@elcanotek.com"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("run-now = %d, %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["queue.updated"] != 1 || counts["patrol.updated"] != 1 || counts["drain"] != 1 {
		t.Fatalf("published %v; want exactly one queue.updated, one patrol.updated and one drain", counts)
	}
}
