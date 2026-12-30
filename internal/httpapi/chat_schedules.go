package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Chat schedules are fired by the scheduler's tick loop (ADR-0104): it claims
// a due schedule (a lease), asks this server to deliver the fire, and settles
// it. Server is that deliverer (scheduler.ChatScheduleDeliverer).

// DeliverChatScheduleFire enqueues a claimed fire's turn into its
// conversation. While the server is shutting down or an update drain is on,
// the fire is deferred: the scheduler releases its lease and retries later.
func (s *Server) DeliverChatScheduleFire(ctx context.Context, fire models.ChatScheduleFire) (models.ChatScheduleDelivery, error) {
	if s == nil || s.store == nil || s.shuttingDown.Load() || UpdateDrainActive() {
		return models.ChatScheduleDelivery{Outcome: models.ChatScheduleDeferred}, nil
	}
	// A person pressing Run now is told on the spot; a slot is not watched.
	check := s.checkBudgetUnattended
	if fire.Trigger == models.ChatScheduleTriggerManual {
		check = s.checkBudgetStart
	}
	exceeded, err := check(ctx, fire.UserEmail)
	if err != nil {
		// Unreadable: the fire stays in flight and is tried again shortly.
		return models.ChatScheduleDelivery{}, fmt.Errorf("check the budget: %w", err)
	}
	if exceeded != nil {
		fire.BudgetOpensAt = exceeded.WindowEnd.Unix()
	}
	return s.store.DeliverChatScheduleFire(ctx, fire, maxPendingInputs)
}

// ChatScheduleFireSettled publishes a settled fire: the queue and patrol
// updates for open clients, and the drain of a newly queued turn.
func (s *Server) ChatScheduleFireSettled(ctx context.Context, fire models.ChatScheduleFire, d models.ChatScheduleDelivery) {
	if s == nil || s.store == nil {
		return
	}
	if d.Outcome == models.ChatScheduleQueued {
		s.emitQueueUpdate(ctx, fire.UserEmail, fire.ConversationID)
		s.maybeDrainQueue(fire.ConversationID)
	}
	autoApprove := false
	approvalMode := store.ConversationApprovalManual
	if conv, cerr := s.store.Get(ctx, fire.UserEmail, fire.ConversationID); cerr == nil && conv != nil {
		autoApprove = conv.AutoApprove
		approvalMode = conv.EffectiveApprovalMode()
	}
	s.emitPatrolUpdate(ctx, fire.UserEmail, fire.ConversationID, nil, autoApprove, approvalMode)
}

// KickQueuedChatScheduleTurns starts the drain of every conversation holding
// a queued patrol turn — one RecoverInputQueue returned to 'queued' on
// restart, say — on each scheduler pass.
func (s *Server) KickQueuedChatScheduleTurns(ctx context.Context) {
	if s == nil || s.store == nil || s.shuttingDown.Load() || UpdateDrainActive() {
		return
	}
	// Admin requests `fleet chats` recorded on the host (ADR-0115) ride the
	// same pass: it is the running server's regular look at the database.
	s.ExecuteAdminRequests(ctx)
	s.releaseBudgetHolds(ctx)
	if ql, ok := s.store.(interface {
		ListQueuedPatrolConversations(context.Context) ([]string, error)
	}); ok {
		if convIDs, err := ql.ListQueuedPatrolConversations(ctx); err == nil {
			for _, convID := range convIDs {
				s.maybeDrainQueue(convID)
			}
		}
	}
}

// armShortScheduleTimer asks the scheduler for a firing pass at nextRunAt
// when a newly created, edited or resumed schedule falls due before the next
// tick, so a short one-shot timer fires right on time.
func (s *Server) armShortScheduleTimer(nextRunAt int64) {
	if s == nil || nextRunAt <= 0 || s.chatSchedules == nil {
		return
	}
	s.chatSchedules.WakeChatSchedulesAt(time.Unix(nextRunAt, 0))
}

func toChatPatrolScheduleView(sc store.ChatSchedule) tools.ChatPatrolScheduleView {
	nextISO := ""
	if sc.NextRunAt > 0 {
		nextISO = time.Unix(sc.NextRunAt, 0).UTC().Format(time.RFC3339)
	}
	return tools.ChatPatrolScheduleView{
		ID:              sc.ID,
		ConversationID:  sc.ConversationID,
		Title:           sc.Title,
		Prompt:          sc.Prompt,
		Kind:            sc.Kind,
		Cron:            sc.CronExpr,
		Timezone:        sc.Timezone,
		DurationSeconds: sc.DurationSeconds,
		Status:          sc.Status,
		NextRunAt:       sc.NextRunAt,
		NextRunISO:      nextISO,
		LastRunAt:       sc.LastRunAt,
		RunCount:        sc.RunCount,
		MaxRuns:         sc.MaxRuns,
		FullHistory:     sc.FullHistory,
	}
}

// browserChatSchedule is a chat schedule as the browser receives it: the
// schedule, plus the sha256 of its whole name and instructions. A pending
// chat_patrol card shows a long name or long instructions cut
// (summarizeChatPatrolInput), so it tells whether a call changes them by these
// digests and the ones the card carries for the call's values, never by the
// card's cut copy, which never equals the whole text. Additive: every other
// field is the schedule's own.
type browserChatSchedule struct {
	store.ChatSchedule
	TitleSHA256  string `json:"title_sha256"`
	PromptSHA256 string `json:"prompt_sha256"`
}

// browserChatSchedules is list as the browser receives it. A nil list stays
// nil (null on the wire), as before: the page then keeps the schedules it has.
func browserChatSchedules(list []store.ChatSchedule) []browserChatSchedule {
	if list == nil {
		return nil
	}
	out := make([]browserChatSchedule, 0, len(list))
	for _, sc := range list {
		out = append(out, browserChatSchedule{
			ChatSchedule: sc,
			TitleSHA256:  wholeTextSHA256(sc.Title),
			PromptSHA256: wholeTextSHA256(sc.Prompt),
		})
	}
	return out
}

// wholeTextSHA256 is the hex sha256 of a whole value as the store saves it
// (for a patrol's instructions, the digest store.PromptSHA256 gives).
func wholeTextSHA256(s string) string {
	return store.PromptSHA256(s)
}

func toChatPatrolScheduleViews(list []store.ChatSchedule) []tools.ChatPatrolScheduleView {
	out := make([]tools.ChatPatrolScheduleView, 0, len(list))
	for _, item := range list {
		out = append(out, toChatPatrolScheduleView(item))
	}
	return out
}

func (s *Server) emitPatrolUpdate(ctx context.Context, user, convID string, buf *turnBuffer, autoApprove bool, approvalMode string) {
	s.notePublish("patrol.updated")
	if s.store == nil {
		return
	}
	list, err := s.store.ListChatSchedules(ctx, user, convID, false)
	if err != nil {
		return
	}
	mode, ok := store.ParseConversationApprovalMode(approvalMode)
	if !ok {
		if autoApprove {
			mode = store.ConversationApprovalAuto
		} else {
			mode = store.ConversationApprovalManual
		}
	}
	payload := map[string]any{
		"schedules":     browserChatSchedules(list),
		"auto_approve":  autoApprove,
		"approval_mode": mode,
	}
	if user != "" {
		payload["user_email"] = user
	}
	if buf != nil {
		buf.Emit("patrol.updated", payload)
		return
	}
	if entry, ok := s.getInflight(convID); ok && entry.buf != nil {
		entry.buf.Emit("patrol.updated", payload)
	}
}

// newChatPatrolHandler constructs the per-turn callback injected into turnCtx
// for the interactive chat_patrol tool.
func (s *Server) newChatPatrolHandler(conv *store.Conversation, user string, buf *turnBuffer) tools.ChatPatrolHandler {
	return func(ctx context.Context, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
		if s.store == nil || conv == nil {
			return nil, errors.New("chat schedule store is not configured")
		}
		// Refresh conv.AutoApprove from the store so the returned view reflects
		// any user toggle without allowing the model-callable tool to elevate
		// AutoApprove on its own.
		if fresh, err := s.getOwnedOrMultiplayerConversation(ctx, user, conv.ID); err == nil && fresh != nil {
			conv.AutoApprove = fresh.AutoApprove
			conv.ApprovalMode = fresh.ApprovalMode
		}

		switch params.Action {
		case tools.ChatPatrolActionList:
			return s.chatPatrolList(ctx, conv, user, params)
		case tools.ChatPatrolActionCreate:
			return s.chatPatrolCreate(ctx, conv, user, buf, params)
		case tools.ChatPatrolActionUpdate:
			return s.chatPatrolUpdate(ctx, conv, user, buf, params)
		case tools.ChatPatrolActionPause, tools.ChatPatrolActionResume:
			return s.chatPatrolTogglePause(ctx, conv, user, buf, params)
		case tools.ChatPatrolActionCancel:
			return s.chatPatrolCancel(ctx, conv, user, buf, params)
		default:
			return nil, fmt.Errorf("unsupported action %q", params.Action)
		}
	}
}

func (s *Server) resolveChatScheduleTargetID(ctx context.Context, user, convID, explicit string) (string, error) {
	id := strings.TrimSpace(explicit)
	if id != "" {
		return id, nil
	}
	active, err := s.store.ListChatSchedules(ctx, user, convID, false)
	if err != nil {
		return "", err
	}
	if len(active) == 0 {
		return "", errors.New("this conversation has no active or paused patrol/timer schedules")
	}
	if len(active) == 1 {
		return active[0].ID, nil
	}
	return "", fmt.Errorf("conversation has %d schedules; specify schedule_id", len(active))
}

func (s *Server) chatPatrolList(ctx context.Context, conv *store.Conversation, user string, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
	list, err := s.store.ListChatSchedules(ctx, user, conv.ID, false)
	if err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("%s in this conversation.", plural.Count(len(list), "active/paused schedule", "active/paused schedules"))
	if len(list) == 0 {
		msg = "No active or paused schedules in this conversation."
	}
	return &tools.ChatPatrolResult{
		Status:       "ok",
		Action:       params.Action,
		Message:      msg,
		AutoApprove:  conv.AutoApprove,
		ApprovalMode: conv.EffectiveApprovalMode(),
		Schedules:    toChatPatrolScheduleViews(list),
	}, nil
}

func (s *Server) chatPatrolCreate(ctx context.Context, conv *store.Conversation, user string, buf *turnBuffer, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
	maxRuns := 0
	if params.MaxRuns != nil && *params.MaxRuns > 0 {
		maxRuns = *params.MaxRuns
	}
	sched, err := s.store.CreateChatSchedule(ctx, store.ChatScheduleInput{
		ConversationID:  conv.ID,
		UserEmail:       user,
		Title:           params.Title,
		Prompt:          params.Prompt,
		CronExpr:        params.Cron,
		Timezone:        params.Timezone,
		DurationSeconds: params.DurationSeconds,
		MaxRuns:         maxRuns,
		AllowMultiple:   params.AllowMultiple,
		FullHistory:     params.FullHistory,
	})
	if err != nil {
		return nil, err
	}
	s.armShortScheduleTimer(sched.NextRunAt)
	s.emitPatrolUpdate(ctx, user, conv.ID, buf, conv.AutoApprove, conv.EffectiveApprovalMode())
	list, _ := s.store.ListChatSchedules(ctx, user, conv.ID, false)
	view := toChatPatrolScheduleView(*sched)
	msg := fmt.Sprintf("Scheduled %s %q (id=%s, next run at %s).", view.Kind, view.Title, view.ID, view.NextRunISO)
	switch conv.EffectiveApprovalMode() {
	case store.ConversationApprovalManual:
		msg += " Tip: ask the user to enable Auto-approve (for routine workspace tools) or Autonomous (to also execute checked deal plans unattended) in the Patrol bar or composer."
	case store.ConversationApprovalAuto:
		if len(agentcore.AutonomousToolSuffixes()) > 0 {
			msg += " Note: this chat is in Auto-approve mode (routine workspace tools run unattended; checked deal plans still wait on approval cards unless the owner selects Autonomous in the Patrol bar or composer)."
		}
	}
	return &tools.ChatPatrolResult{
		Status:       "ok",
		Action:       params.Action,
		Message:      msg,
		AutoApprove:  conv.AutoApprove,
		ApprovalMode: conv.EffectiveApprovalMode(),
		Schedule:     &view,
		Schedules:    toChatPatrolScheduleViews(list),
	}, nil
}

func buildChatPatrolUpdatePatch(params tools.ChatPatrolParams) store.ChatSchedulePatch {
	var patch store.ChatSchedulePatch
	if t := strings.TrimSpace(params.Title); t != "" {
		patch.Title = &t
	}
	if p := strings.TrimSpace(params.Prompt); p != "" {
		patch.Prompt = &p
	}
	if c := strings.TrimSpace(params.Cron); c != "" {
		patch.CronExpr = &c
	}
	if tz := strings.TrimSpace(params.Timezone); tz != "" {
		patch.Timezone = &tz
	}
	if params.DurationSeconds > 0 {
		d := params.DurationSeconds
		patch.DurationSeconds = &d
	}
	if params.MaxRuns != nil && *params.MaxRuns >= 0 {
		m := *params.MaxRuns
		patch.MaxRuns = &m
	}
	patch.FullHistory = params.FullHistory
	return patch
}

func (s *Server) chatPatrolUpdate(ctx context.Context, conv *store.Conversation, user string, buf *turnBuffer, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
	targetID, err := s.resolveChatScheduleTargetID(ctx, user, conv.ID, params.ScheduleID)
	if err != nil {
		return nil, err
	}
	patch := buildChatPatrolUpdatePatch(params)
	sched, err := s.store.UpdateChatSchedule(ctx, user, conv.ID, targetID, patch)
	if err != nil {
		return nil, err
	}
	s.armShortScheduleTimer(sched.NextRunAt)
	s.emitPatrolUpdate(ctx, user, conv.ID, buf, conv.AutoApprove, conv.EffectiveApprovalMode())
	list, _ := s.store.ListChatSchedules(ctx, user, conv.ID, false)
	view := toChatPatrolScheduleView(*sched)
	return &tools.ChatPatrolResult{
		Status:       "ok",
		Action:       params.Action,
		Message:      fmt.Sprintf("Updated %s %q (id=%s, next run at %s).", view.Kind, view.Title, view.ID, view.NextRunISO),
		AutoApprove:  conv.AutoApprove,
		ApprovalMode: conv.EffectiveApprovalMode(),
		Schedule:     &view,
		Schedules:    toChatPatrolScheduleViews(list),
	}, nil
}

func (s *Server) chatPatrolTogglePause(ctx context.Context, conv *store.Conversation, user string, buf *turnBuffer, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
	targetID, err := s.resolveChatScheduleTargetID(ctx, user, conv.ID, params.ScheduleID)
	if err != nil {
		return nil, err
	}
	status := store.ChatScheduleStatusPaused
	if params.Action == tools.ChatPatrolActionResume {
		status = store.ChatScheduleStatusActive
	}
	sched, err := s.store.UpdateChatSchedule(ctx, user, conv.ID, targetID, store.ChatSchedulePatch{Status: &status})
	if err != nil {
		return nil, err
	}
	if status == store.ChatScheduleStatusActive {
		s.armShortScheduleTimer(sched.NextRunAt)
	}
	s.emitPatrolUpdate(ctx, user, conv.ID, buf, conv.AutoApprove, conv.EffectiveApprovalMode())
	list, _ := s.store.ListChatSchedules(ctx, user, conv.ID, false)
	view := toChatPatrolScheduleView(*sched)
	return &tools.ChatPatrolResult{
		Status:       "ok",
		Action:       params.Action,
		Message:      fmt.Sprintf("Schedule %q (id=%s) is now %s.", view.Title, view.ID, view.Status),
		AutoApprove:  conv.AutoApprove,
		ApprovalMode: conv.EffectiveApprovalMode(),
		Schedule:     &view,
		Schedules:    toChatPatrolScheduleViews(list),
	}, nil
}

func (s *Server) chatPatrolCancel(ctx context.Context, conv *store.Conversation, user string, buf *turnBuffer, params tools.ChatPatrolParams) (*tools.ChatPatrolResult, error) {
	if strings.EqualFold(strings.TrimSpace(params.ScheduleID), "all") {
		active, err := s.store.ListChatSchedules(ctx, user, conv.ID, false)
		if err != nil {
			return nil, err
		}
		for _, item := range active {
			if _, cerr := s.store.CancelChatSchedule(ctx, user, conv.ID, item.ID); cerr != nil && !errors.Is(cerr, store.ErrChatScheduleNotFound) {
				return nil, cerr
			}
		}
		s.emitPatrolUpdate(ctx, user, conv.ID, buf, conv.AutoApprove, conv.EffectiveApprovalMode())
		return &tools.ChatPatrolResult{
			Status:       "ok",
			Action:       params.Action,
			Message:      fmt.Sprintf("Cancelled %s in this conversation.", plural.Count(len(active), "schedule", "schedules")),
			AutoApprove:  conv.AutoApprove,
			ApprovalMode: conv.EffectiveApprovalMode(),
			Schedules:    []tools.ChatPatrolScheduleView{},
		}, nil
	}
	targetID, err := s.resolveChatScheduleTargetID(ctx, user, conv.ID, params.ScheduleID)
	if err != nil {
		return nil, err
	}
	sched, err := s.store.CancelChatSchedule(ctx, user, conv.ID, targetID)
	if err != nil {
		return nil, err
	}
	s.emitPatrolUpdate(ctx, user, conv.ID, buf, conv.AutoApprove, conv.EffectiveApprovalMode())
	list, _ := s.store.ListChatSchedules(ctx, user, conv.ID, false)
	view := toChatPatrolScheduleView(*sched)
	return &tools.ChatPatrolResult{
		Status:       "ok",
		Action:       params.Action,
		Message:      fmt.Sprintf("Cancelled schedule %q (id=%s).", view.Title, view.ID),
		AutoApprove:  conv.AutoApprove,
		ApprovalMode: conv.EffectiveApprovalMode(),
		Schedule:     &view,
		Schedules:    toChatPatrolScheduleViews(list),
	}, nil
}

func (s *Server) handleSubresourceWithArg(w http.ResponseWriter, r *http.Request, user, convID, sub, subArg string) bool {
	switch sub {
	case "outputs":
		s.handleConversationOutputs(w, r, user, convID, subArg)
		return true
	case "team-files":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.handleTeamFile(w, r, user, convID, subArg)
			return true
		}
		return false
	case "audit":
		if r.Method == http.MethodGet {
			s.handleConversationAudit(w, r, convID)
			return true
		}
		return false
	case "queue":
		s.handleQueueRoutes(w, r, user, convID, subArg)
		return true
	case "schedules":
		s.handleScheduleRoutes(w, r, user, convID, subArg)
		return true
	default:
		return false
	}
}

func writeScheduleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrChatScheduleNotFound), errors.Is(err, store.ErrConversationNotFound),
		errors.Is(err, models.ErrChatScheduleNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, store.ErrScheduleInArchivedChat):
		// Written here, not passed through from the store, so the browser's
		// error catalog (built from this package) knows it and translates it.
		http.Error(w, "this chat is archived; unarchive it before starting a patrol or timer", http.StatusBadRequest)
	case errors.Is(err, store.ErrInvalidChatSchedule), errors.Is(err, models.ErrChatScheduleNotRunnable):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, models.ErrChatScheduleFiring):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, models.ErrChatScheduleQueueFull):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	default:
		writeInternalErrorFromHelper(w, r, err)
	}
}

// handleScheduleRoutes serves the per-conversation patrol/timer API under
// /conversations/{id}/schedules:
//   - GET /conversations/{id}/schedules
//   - POST /conversations/{id}/schedules
//   - PATCH /conversations/{id}/schedules/{scheduleID}
//   - DELETE /conversations/{id}/schedules/{scheduleID}
//   - POST /conversations/{id}/schedules/{scheduleID}/run-now
func (s *Server) handleScheduleRoutes(w http.ResponseWriter, r *http.Request, user, convID, subArg string) {
	conv, ok := s.conversationOr404(w, r, user, convID, true, "conversation not found")
	if !ok {
		return
	}

	switch {
	case subArg == "" && r.Method == http.MethodGet:
		s.handleScheduleList(w, r, user, conv)
	case subArg == "" && r.Method == http.MethodPost:
		s.handleScheduleCreate(w, r, user, conv)
	case subArg != "" && !strings.Contains(subArg, "/") && r.Method == http.MethodPatch:
		s.handleSchedulePatch(w, r, user, conv, subArg)
	case subArg != "" && !strings.Contains(subArg, "/") && r.Method == http.MethodDelete:
		s.handleScheduleDelete(w, r, user, conv, subArg)
	case strings.HasSuffix(subArg, "/run-now") && r.Method == http.MethodPost:
		s.handleScheduleRunNow(w, r, user, conv, subArg)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleScheduleList(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation) {
	includeTerminal := r.URL.Query().Get("all") == "1"
	items, err := s.store.ListChatSchedules(r.Context(), user, conv.ID, includeTerminal)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	effectiveMode := s.effectiveOwnerApprovalMode(r.Context(), convOwnerEmail(conv, user), conv)
	writeJSON(w, r, map[string]any{
		"schedules":     browserChatSchedules(items),
		"auto_approve":  effectiveMode != store.ConversationApprovalManual,
		"approval_mode": effectiveMode,
	})
}

func (s *Server) applyScheduleApprovalMutation(
	ctx context.Context,
	user string,
	conv *store.Conversation,
	approvalMode *string,
	parsedMode string,
	autoApprove *bool,
	defaultAutoWhenUnset bool,
) error {
	if conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user) {
		return nil
	}
	switch {
	case approvalMode != nil:
		if err := s.store.SetApprovalMode(ctx, user, conv.ID, parsedMode); err != nil {
			return err
		}
		conv.ApprovalMode = parsedMode
		conv.AutoApprove = parsedMode != store.ConversationApprovalManual
		if parsedMode != store.ConversationApprovalAutonomous {
			s.cancelConversationAutoSubmits(ctx, conv.ID)
		}
	case autoApprove != nil:
		if err := s.store.SetAutoApprove(ctx, user, conv.ID, *autoApprove); err != nil {
			return err
		}
		conv.AutoApprove = *autoApprove
		if *autoApprove {
			if conv.EffectiveApprovalMode() != store.ConversationApprovalAutonomous {
				conv.ApprovalMode = store.ConversationApprovalAuto
			}
		} else {
			conv.ApprovalMode = store.ConversationApprovalManual
			s.cancelConversationAutoSubmits(ctx, conv.ID)
		}
	case defaultAutoWhenUnset && !conv.AutoApprove:
		if err := s.store.SetAutoApprove(ctx, user, conv.ID, true); err == nil {
			conv.AutoApprove = true
			conv.ApprovalMode = store.ConversationApprovalAuto
		}
	}
	return nil
}

func (s *Server) handleScheduleCreate(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation) {
	var req struct {
		Title           string  `json:"title"`
		Prompt          string  `json:"prompt"`
		Cron            string  `json:"cron"`
		Timezone        string  `json:"timezone"`
		DurationSeconds int     `json:"duration_seconds"`
		MaxRuns         int     `json:"max_runs"`
		AutoApprove     *bool   `json:"auto_approve"`
		ApprovalMode    *string `json:"approval_mode"`
		AllowMultiple   bool    `json:"allow_multiple"`
		FullHistory     *bool   `json:"full_history"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	var parsedMode string
	if req.ApprovalMode != nil {
		var ok bool
		parsedMode, ok = store.ParseConversationApprovalMode(*req.ApprovalMode)
		if !ok {
			http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
			return
		}
		if parsedMode == store.ConversationApprovalAutonomous && !s.requireAutonomousAcceptance(w, r, user) {
			return
		}
	}
	sched, err := s.store.CreateChatSchedule(r.Context(), store.ChatScheduleInput{
		ConversationID:  conv.ID,
		UserEmail:       user,
		Title:           req.Title,
		Prompt:          req.Prompt,
		CronExpr:        req.Cron,
		Timezone:        req.Timezone,
		DurationSeconds: req.DurationSeconds,
		MaxRuns:         req.MaxRuns,
		AllowMultiple:   req.AllowMultiple,
		FullHistory:     req.FullHistory,
	})
	if err != nil {
		writeScheduleError(w, r, err)
		return
	}
	if err := s.applyScheduleApprovalMutation(r.Context(), user, conv, req.ApprovalMode, parsedMode, req.AutoApprove, true); err != nil {
		writeScheduleError(w, r, err)
		return
	}
	s.armShortScheduleTimer(sched.NextRunAt)
	s.emitPatrolUpdate(r.Context(), user, conv.ID, nil, conv.AutoApprove, conv.EffectiveApprovalMode())
	items, _ := s.store.ListChatSchedules(r.Context(), user, conv.ID, false)
	writeJSON(w, r, map[string]any{
		"schedule":      sched,
		"schedules":     browserChatSchedules(items),
		"auto_approve":  conv.AutoApprove,
		"approval_mode": conv.EffectiveApprovalMode(),
	})
}

func (s *Server) handleSchedulePatch(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, scheduleID string) {
	var req struct {
		Action          string  `json:"action"`
		Title           *string `json:"title"`
		Prompt          *string `json:"prompt"`
		Cron            *string `json:"cron"`
		Timezone        *string `json:"timezone"`
		DurationSeconds *int    `json:"duration_seconds"`
		MaxRuns         *int    `json:"max_runs"`
		Status          *string `json:"status"`
		FullHistory     *bool   `json:"full_history"`
		AutoApprove     *bool   `json:"auto_approve"`
		ApprovalMode    *string `json:"approval_mode"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	var parsedMode string
	if req.ApprovalMode != nil {
		var ok bool
		parsedMode, ok = store.ParseConversationApprovalMode(*req.ApprovalMode)
		if !ok {
			http.Error(w, "invalid approval_mode: must be manual, auto, or autonomous", http.StatusBadRequest)
			return
		}
		if parsedMode == store.ConversationApprovalAutonomous && !s.requireAutonomousAcceptance(w, r, user) {
			return
		}
	}
	patch := store.ChatSchedulePatch{
		Title:           req.Title,
		Prompt:          req.Prompt,
		CronExpr:        req.Cron,
		Timezone:        req.Timezone,
		DurationSeconds: req.DurationSeconds,
		MaxRuns:         req.MaxRuns,
		Status:          req.Status,
		FullHistory:     req.FullHistory,
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "pause":
		st := store.ChatScheduleStatusPaused
		patch.Status = &st
	case "resume":
		st := store.ChatScheduleStatusActive
		patch.Status = &st
	case "cancel", "stop":
		st := store.ChatScheduleStatusCancelled
		patch.Status = &st
	}
	sched, err := s.store.UpdateChatSchedule(r.Context(), user, conv.ID, scheduleID, patch)
	if err != nil {
		writeScheduleError(w, r, err)
		return
	}
	if err := s.applyScheduleApprovalMutation(r.Context(), user, conv, req.ApprovalMode, parsedMode, req.AutoApprove, false); err != nil {
		writeScheduleError(w, r, err)
		return
	}
	if sched.Status == store.ChatScheduleStatusActive {
		s.armShortScheduleTimer(sched.NextRunAt)
	}
	s.emitPatrolUpdate(r.Context(), user, conv.ID, nil, conv.AutoApprove, conv.EffectiveApprovalMode())
	items, _ := s.store.ListChatSchedules(r.Context(), user, conv.ID, false)
	writeJSON(w, r, map[string]any{
		"schedule":      sched,
		"schedules":     browserChatSchedules(items),
		"auto_approve":  conv.AutoApprove,
		"approval_mode": conv.EffectiveApprovalMode(),
	})
}

func (s *Server) handleScheduleDelete(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, scheduleID string) {
	sched, err := s.store.CancelChatSchedule(r.Context(), user, conv.ID, scheduleID)
	if err != nil {
		writeScheduleError(w, r, err)
		return
	}
	s.emitPatrolUpdate(r.Context(), user, conv.ID, nil, conv.AutoApprove, conv.EffectiveApprovalMode())
	items, _ := s.store.ListChatSchedules(r.Context(), user, conv.ID, false)
	writeJSON(w, r, map[string]any{
		"schedule":      sched,
		"schedules":     browserChatSchedules(items),
		"auto_approve":  conv.AutoApprove,
		"approval_mode": conv.EffectiveApprovalMode(),
	})
}

func (s *Server) handleScheduleRunNow(w http.ResponseWriter, r *http.Request, user string, conv *store.Conversation, subArg string) {
	scheduleID := strings.TrimSuffix(subArg, "/run-now")
	if scheduleID == "" || strings.Contains(scheduleID, "/") {
		http.Error(w, "invalid schedule id", http.StatusBadRequest)
		return
	}
	if s.chatSchedules == nil {
		http.Error(w, "the scheduler is not running", http.StatusServiceUnavailable)
		return
	}
	// An archived chat's schedules are off (store.SetArchived): no manual
	// run either, until it is unarchived.
	if conv.ArchivedAt != nil {
		http.Error(w, "this chat is archived; unarchive it before running a patrol or timer", http.StatusBadRequest)
		return
	}
	// The schedule must be the caller's, in this conversation, and live.
	current, err := s.store.ListChatSchedules(r.Context(), user, conv.ID, true)
	if err != nil {
		writeScheduleError(w, r, err)
		return
	}
	var target *store.ChatSchedule
	for i := range current {
		if current[i].ID == scheduleID {
			target = &current[i]
		}
	}
	if target == nil {
		writeScheduleError(w, r, store.ErrChatScheduleNotFound)
		return
	}
	if target.Status != store.ChatScheduleStatusActive && target.Status != store.ChatScheduleStatusPaused {
		writeScheduleError(w, r, fmt.Errorf("%w: cannot trigger a %s schedule", store.ErrInvalidChatSchedule, target.Status))
		return
	}
	delivery, err := s.chatSchedules.RunChatScheduleNow(r.Context(), scheduleID)
	if errors.Is(err, models.ErrChatScheduleBudget) {
		writeBudgetReached(w, r, user, "", time.Unix(delivery.OpensAt, 0), budgetRefusedRunNow)
		return
	}
	if err != nil {
		writeScheduleError(w, r, err)
		return
	}
	switch delivery.Outcome {
	case models.ChatScheduleGone:
		writeScheduleError(w, r, store.ErrConversationNotFound)
		return
	case models.ChatScheduleStale, models.ChatScheduleSuperseded:
		http.Error(w, "the schedule changed while it was being run; try again", http.StatusConflict)
		return
	case models.ChatScheduleDeferred:
		http.Error(w, "the server is not taking new turns right now; the run starts when it does", http.StatusServiceUnavailable)
		return
	case models.ChatScheduleQueued, models.ChatScheduleCoalesced, models.ChatScheduleBusy, models.ChatScheduleRejected:
	}
	// No publishing here: the fire's settle already did it, once
	// (ChatScheduleFireSettled — the queue and patrol updates and the drain).
	items, _ := s.store.ListChatSchedules(r.Context(), user, conv.ID, false)
	if all, err := s.store.ListChatSchedules(r.Context(), user, conv.ID, true); err == nil {
		for i := range all {
			if all[i].ID == scheduleID {
				target = &all[i]
			}
		}
	}
	effectiveMode := s.effectiveOwnerApprovalMode(r.Context(), convOwnerEmail(conv, user), conv)
	writeJSON(w, r, map[string]any{
		"schedule":      *target,
		"input_id":      delivery.InputID,
		"schedules":     browserChatSchedules(items),
		"auto_approve":  effectiveMode != store.ConversationApprovalManual,
		"approval_mode": effectiveMode,
	})
}
