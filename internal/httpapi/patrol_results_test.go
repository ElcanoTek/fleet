package httpapi

// How a patrol run's turn is read at its end, and what its person is told
// (docs/PATROL-ALERTS.md). The rules for streaks and the pause are the store's
// (internal/store/patrol_results_test.go).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/ratelimit"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// Rules 2 and 3: which end is a failure, with which cause, and which is not.
func TestPatrolTurnEnd(t *testing.T) {
	t.Parallel()
	const (
		ok      = models.PatrolSucceeded
		problem = models.PatrolProblem
		failed  = models.PatrolFailed
		stopped = models.PatrolStopped
		cutOff  = models.PatrolInterrupted
	)
	modelRequired := func(r agentcore.StreamErrorReason) map[string]any { return map[string]any{"reason": string(r)} }
	for _, c := range []struct {
		name     string
		frame    string
		payload  map[string]any
		err      error
		stored   bool
		timedOut bool
		draining bool
		signIn   []string

		want      models.PatrolResult
		cause     string
		temporary bool
		retry     bool
	}{
		{name: "finished", frame: "turn.completed", stored: true, want: ok},
		{name: "finished without a connector", frame: "turn.completed", stored: true, signIn: []string{"CRM"}, want: problem, cause: models.PatrolCauseConnectorSignIn},
		{name: "finished without an unnamed connector", frame: "turn.completed", stored: true, signIn: []string{""}, want: problem, cause: models.PatrolCauseConnectorSignIn},
		{name: "failed without a connector", frame: "turn.model_required", payload: modelRequired(agentcore.ReasonFatal), stored: true, signIn: []string{"CRM"}, want: failed, cause: models.PatrolCauseModelError},
		{name: "stopped by a person", frame: "turn.cancelled", stored: true, want: stopped},
		{name: "cost limit", frame: "turn.cancelled", payload: map[string]any{"budget_reached": true}, stored: true, want: failed, cause: models.PatrolCauseCostLimit},
		{name: "time limit", frame: "turn.cancelled", stored: true, timedOut: true, want: failed, cause: models.PatrolCauseTimeLimit},
		{name: "shutdown", frame: "turn.cancelled", stored: true, draining: true, want: cutOff},
		{name: "failed by a shutdown", frame: "turn.error", err: errors.New("x"), stored: true, draining: true, want: cutOff},
		{name: "finished during a shutdown", frame: "turn.completed", stored: true, draining: true, want: ok},
		{name: "provider down", frame: "turn.model_required", payload: modelRequired(agentcore.ReasonRetryExhausted), stored: true, want: failed, cause: models.PatrolCauseModelUnavailable, temporary: true},
		{name: "no credits", frame: "turn.model_required", payload: modelRequired(agentcore.ReasonCreditsExhausted), stored: true, want: failed, cause: models.PatrolCauseCredits},
		{name: "chat too long", frame: "turn.model_required", payload: modelRequired(agentcore.ReasonContextTooLarge), stored: true, want: failed, cause: models.PatrolCauseContextTooLarge},
		{name: "refused by the model", frame: "turn.model_required", payload: modelRequired(agentcore.ReasonFatal), stored: true, want: failed, cause: models.PatrolCauseModelError},
		{name: "model gone", frame: "turn.error", err: &agent.TurnRefusalError{}, want: failed, cause: models.PatrolCauseModelNotAvailable},
		{name: "safety check", frame: "turn.error", err: fmt.Errorf("x: %w", agentcore.ErrGuardrailBlocked), stored: true, want: failed, cause: models.PatrolCauseBlocked},
		{name: "at capacity", frame: "turn.error", err: fmt.Errorf("x: %w", agent.ErrAtCapacity), want: models.PatrolWaiting},
		{name: "no sandbox", frame: "turn.error", err: errors.New("x"), want: failed, cause: models.PatrolCauseCouldNotStart, temporary: true, retry: true},
		{name: "reply not saved", frame: "turn.error", err: agent.ErrHistoryCommitFailed, stored: true, want: failed, cause: models.PatrolCauseInternal, temporary: true},
		{name: "broke", frame: "turn.error", err: errors.New("x"), stored: true, want: failed, cause: models.PatrolCauseInternal},
		{name: "ended with nothing", stored: true, want: failed, cause: models.PatrolCauseInternal},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := &Server{}
			srv.shuttingDown.Store(c.draining)
			buf := newTurnBuffer("conv", "turn")
			p := &patrolTurn{s: srv, buf: buf}
			if c.stored {
				buf.promptRow.Store(1)
			}
			p.needsSignIn(c.signIn...)
			var ctxErr error
			if c.timedOut {
				ctxErr = context.DeadlineExceeded
			}
			p.engineReturned(ctxErr, c.err)
			if c.frame != "" {
				payload := c.payload
				if payload == nil {
					payload = map[string]any{}
				}
				buf.Emit(c.frame, payload)
			}
			got := p.end()
			if got.Result != c.want || got.Cause != c.cause || got.Temporary != c.temporary || got.RetryStart != c.retry {
				t.Fatalf("end = %+v", got)
			}
		})
	}
}

// Rule 7: every cause has its own sentence, and an unknown one a plain one.
func TestPatrolCauseSentences(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, cause := range models.PatrolCauses {
		text := patrolCauseText[cause]
		if text == "" || seen[text] != "" {
			t.Errorf("%s reads %q (also %s)", cause, text, seen[text])
		}
		seen[text] = cause
	}
	if len(patrolCauseText) != len(models.PatrolCauses) {
		t.Errorf("%d sentences for %d causes", len(patrolCauseText), len(models.PatrolCauses))
	}
	if patrolCauseSentence("something new") != patrolCauseText[models.PatrolCauseInternal] {
		t.Error("an unknown cause has no sentence")
	}
}

type sentMail struct{ to, subject, body string }

type fakeMailer struct {
	mu   sync.Mutex
	off  bool
	sent []sentMail
}

func (m *fakeMailer) ReplyEnabled() bool { return !m.off }

func (m *fakeMailer) SendToPerson(_ context.Context, to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, sentMail{to, subject, body})
	return nil
}

func (m *fakeMailer) all() []sentMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sentMail(nil), m.sent...)
}

// patrolAlertHarness runs a patrol for real: the scheduler's claim, the queue,
// the agent loop against the fake model, and the end of its turn.
type patrolAlertHarness struct {
	*resumeHarness
	db    fleetdb.DB
	sd    patrolSlotScheduler
	sched *store.ChatSchedule
	mail  *fakeMailer
	slots int
}

func newPatrolAlertHarness(t *testing.T, prompt string) *patrolAlertHarness {
	t.Helper()
	db := fleetdb.New(t)
	h := &patrolAlertHarness{db: db, resumeHarness: newResumeHarnessOn(t, db, resumePolicy(0), 30*time.Millisecond), mail: &fakeMailer{}}
	h.s.mailer = h.mail
	h.s.cfg.PublicBaseURL = "https://fleet.example.com"
	conv := h.conversation()
	sched, err := h.s.store.CreateChatSchedule(context.Background(), store.ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: resumeTestUser, Title: "Morning report", Prompt: prompt, CronExpr: "30 6 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.sched, h.sd = sched, db.SchedDB(t)
	return h
}

// emails waits for the n-th email and returns what was sent.
func (h *patrolAlertHarness) emails(n int) []sentMail {
	h.t.Helper()
	waitFor(h.t, "the email", func() bool { return len(h.mail.all()) >= n })
	return h.mail.all()
}

// allEmails returns what was sent once nothing more can be.
func (h *patrolAlertHarness) allEmails() []sentMail {
	h.s.StopBackground()
	return h.mail.all()
}

// exec changes the database behind the server's back.
func (h *patrolAlertHarness) exec(query string, args ...any) {
	h.t.Helper()
	conn, err := sql.Open("pgx", h.db.SchedDSN())
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), query, args...); err != nil {
		h.t.Fatal(err)
	}
}

// slot runs the patrol's next slot to its end and reads the schedule back.
func (h *patrolAlertHarness) slot() store.ChatSchedule {
	h.t.Helper()
	ctx := context.Background()
	h.slots++
	firePatrolSlot(h.t, h.s, h.sd, h.sched)
	waitFor(h.t, "the run's result", func() bool {
		runs, err := h.s.store.ListPatrolRuns(ctx, h.sched.ID, 50)
		return err == nil && len(runs) == h.slots && runs[0].Result != "" && runs[0].Result != "running"
	})
	// The turn's tail sends the alert off, so none is still to come.
	h.s.DrainTurns(ctx)
	list, err := h.s.store.ListChatSchedules(ctx, resumeTestUser, h.sched.ConversationID, true)
	if err != nil || len(list) != 1 {
		h.t.Fatalf("schedules = %+v, %v", list, err)
	}
	h.sched = &list[0]
	return list[0]
}

// Rules 1 to 6 on the real loop: a model that refuses the request fails the
// run, its person gets one email in fleet's own words, and the third failure
// pauses the patrol with a second one. The provider's text is in neither.
func TestPatrolFailure_AlertsOnceThenPauses(t *testing.T) {
	h := newPatrolAlertHarness(t, "[[scenario:broken]] Report pacing.")

	sc := h.slot()
	if sc.LastResult != "failed" || sc.LastCause != models.PatrolCauseModelError || sc.FailedRuns != 1 || !sc.AlertUnseen {
		t.Fatalf("after one failure = %+v", sc)
	}
	mails := h.emails(1)
	if len(mails) != 1 {
		t.Fatalf("emails after one failure = %d, want 1", len(mails))
	}
	m := mails[0]
	if m.to != resumeTestUser || !strings.Contains(m.subject, "Patrol failed: Morning report") {
		t.Fatalf("email = %+v", m)
	}
	for _, want := range []string{"The AI model refused the request.", "https://fleet.example.com/chat?c=" + sc.ConversationID, "Patrol alerts"} {
		if !strings.Contains(m.body, want) {
			t.Errorf("email lacks %q:\n%s", want, m.body)
		}
	}
	if strings.Contains(m.body, "Report pacing") || strings.Contains(m.body, "400") {
		t.Errorf("email carries the prompt or the provider's answer:\n%s", m.body)
	}

	if sc = h.slot(); sc.Status != "active" || len(h.mail.all()) != 1 {
		t.Fatalf("after two failures = %+v with %d emails", sc, len(h.mail.all()))
	}
	sc = h.slot()
	mails = h.allEmails()
	if sc.Status != "paused" || sc.PauseReason != models.PatrolPauseFailures || len(mails) != 2 {
		t.Fatalf("after three failures = %+v with %d emails", sc, len(mails))
	}
	if !strings.Contains(mails[1].subject, "Patrol paused after repeated failures: Morning report") || !strings.Contains(mails[1].body, "Resume") {
		t.Fatalf("the pause's email = %+v", mails[1])
	}
}

// Rule 6: a run that goes well tells nobody; a muted person and one whose
// account is disabled are not told either, and the app still shows it.
func TestPatrolAlert_WhoIsTold(t *testing.T) {
	t.Run("a good run", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "Report pacing.")
		if sc := h.slot(); sc.LastResult != "succeeded" || sc.AlertUnseen || len(h.allEmails()) != 0 {
			t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
		}
	})
	t.Run("muted", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "[[scenario:broken]] Report pacing.")
		w := do(t, h.s.Routes(), http.MethodPut, "/patrol-alert-prefs", map[string]any{"muted": true}, resumeTestUser)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"muted":true`) || !strings.Contains(w.Body.String(), `"email":true`) {
			t.Fatalf("mute = %d %s", w.Code, w.Body.String())
		}
		if sc := h.slot(); !sc.AlertUnseen || len(h.allEmails()) != 0 {
			t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
		}
	})
	t.Run("no mail server", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "[[scenario:broken]] Report pacing.")
		h.mail.off = true
		if sc := h.slot(); !sc.AlertUnseen || len(h.allEmails()) != 0 {
			t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
		}
	})
	t.Run("account disabled", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "Report pacing.")
		h.exec(`UPDATE core.users SET enabled = FALSE WHERE email = $1`, resumeTestUser)
		h.s.dispatchPatrolAlert(store.PatrolAlert{Kind: models.PatrolAlertFailure, UserEmail: resumeTestUser, ConversationID: h.sched.ConversationID, Title: "Morning report"})
		if n := len(h.allEmails()); n != 0 {
			t.Fatalf("%d emails to a disabled account", n)
		}
	})
}

// Rule 6: looking at the patrol takes the mark off, for its person only.
func TestPatrolsSeenRoute(t *testing.T) {
	h := newPatrolAlertHarness(t, "[[scenario:broken]] Report pacing.")
	h.slot()
	seedUsers(t, h.s, "bob@x.com")
	seen := func(user string, body map[string]any) (int, string) {
		w := do(t, h.s.Routes(), http.MethodPost, "/patrols/seen", body, user)
		return w.Code, w.Body.String()
	}
	ids := map[string]any{"ids": []string{h.sched.ID}}
	if code, body := seen("bob@x.com", ids); code != http.StatusOK || !strings.Contains(body, `"seen":0`) {
		t.Fatalf("someone else = %d %s", code, body)
	}
	if code, body := seen(resumeTestUser, ids); code != http.StatusOK || !strings.Contains(body, `"seen":1`) {
		t.Fatalf("its person = %d %s", code, body)
	}
	w := do(t, h.s.Routes(), http.MethodGet, "/patrols/"+h.sched.ID, nil, resumeTestUser)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "alert_unseen") || !strings.Contains(w.Body.String(), `"last_result":"failed"`) {
		t.Fatalf("the patrol afterwards = %d %s", w.Code, w.Body.String())
	}
	if code, _ := seen(resumeTestUser, map[string]any{"ids": make([]string, maxPatrolsSeen+1)}); code != http.StatusBadRequest {
		t.Fatalf("too many ids = %d", code)
	}
}

// The names of the connectors a run went without are its person's: someone the
// chat is shared with sees how the run ended, not those.
func TestPatrolRuns_DetailIsItsPersons(t *testing.T) {
	const mate = "bob@x.com"
	h := newPatrolAlertHarness(t, "Report pacing.")
	h.slot()
	h.exec(`UPDATE sched.chat_schedule_run_results SET result = 'problem', cause = 'connector_sign_in', detail = 'Google Ads'`)
	h.exec(`UPDATE sched.chat_schedules SET last_result = 'problem', last_cause = 'connector_sign_in', last_detail = 'Google Ads'`)
	seedUsers(t, h.s, mate)
	if _, err := h.s.store.SetConversationMultiplayer(context.Background(), resumeTestUser, h.sched.ConversationID, true, []string{mate}, nil); err != nil {
		t.Fatal(err)
	}
	for user, sees := range map[string]int{resumeTestUser: 2, mate: 0} {
		w := do(t, h.s.Routes(), http.MethodGet, "/patrols/"+h.sched.ID, nil, user)
		if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, `"result":"problem"`) || strings.Count(body, "Google Ads") != sees {
			t.Errorf("%s reads %d %s", user, w.Code, body)
		}
	}
}

// Rule 2: a turn that does not even launch is tried again, and counted as
// failed once that has gone on for the whole window.
func TestPatrolLaunchFailed(t *testing.T) {
	h := newPatrolAlertHarness(t, "Report pacing.")
	ctx := context.Background()
	st := h.s.concreteStore(t)
	fires, err := h.sd.ClaimDueChatSchedules(ctx, time.Unix(h.sched.NextRunAt+1, 0), time.Minute, 5, nil)
	if err != nil || len(fires) != 1 {
		t.Fatalf("fires = %+v, %v", fires, err)
	}
	d, err := h.s.DeliverChatScheduleFire(ctx, fires[0])
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.ClaimNextQueuedInput(ctx, h.sched.ConversationID, store.ClaimTurnPrefix+"x")
	if err != nil || row == nil || row.ID != d.InputID {
		t.Fatalf("claimed = %+v, %v", row, err)
	}
	q := &queuedLaunch{rowID: row.ID, claimTurnID: row.TurnID, inputKey: row.ClientInputID}
	state := func() string {
		in, err := st.LookupInput(ctx, h.sched.ConversationID, row.ClientInputID)
		if err != nil {
			t.Fatal(err)
		}
		return in.State
	}

	h.s.shuttingDown.Store(true)
	h.s.patrolLaunchFailed(ctx, q, resumeTestUser, agent.InputKindChatPatrol)
	h.s.shuttingDown.Store(false)
	h.s.patrolLaunchFailed(ctx, q, resumeTestUser, "")
	h.s.patrolLaunchFailed(ctx, q, resumeTestUser, agent.InputKindChatPatrol)
	if state() != store.InputStateRunning || len(h.mail.all()) != 0 {
		t.Fatalf("after the first try: input %s, %d emails", state(), len(h.mail.all()))
	}
	h.exec(`UPDATE sched.chat_schedule_run_results SET start_failed_seconds = $1 WHERE input_id = $2`,
		int64(store.PatrolStartRetryWindow/time.Second), row.ID)
	h.s.patrolLaunchFailed(ctx, q, resumeTestUser, agent.InputKindChatPatrol)
	if mails := h.emails(1); state() != store.InputStateCancelled || len(mails) != 1 || !strings.Contains(mails[0].body, "The run could not start.") {
		t.Fatalf("after the window: input %s, emails %+v", state(), mails)
	}
}

// A mail server's refusal often repeats the address it refused; the log keeps
// only the code.
func TestPatrolAlertMailErrorKeepsTheRecipientOut(t *testing.T) {
	refused := fmt.Errorf("notify: %w", &textproto.Error{Code: 550, Msg: "5.1.1 <alice@x.com>: no such user"})
	if got := mailErrorForLog(refused); got != "the mail server answered 550" {
		t.Errorf("refusal logged as %q", got)
	}
	if got := mailErrorForLog(errors.New("dial tcp: connection\nrefused")); got != "dial tcp: connectionrefused" {
		t.Errorf("dial error logged as %q", got)
	}
}

// fullBox is an engine with no free agent slot for the first turns.
type fullBox struct {
	turnEngine
	left atomic.Int32
}

func (e *fullBox) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if e.left.Add(-1) >= 0 {
		return nil, agent.ErrAtCapacity
	}
	return e.turnEngine.RunTurn(ctx, in, sink)
}

// Rule 2: a run that waits for a free slot, the box's or its person's own,
// stays in the queue and then runs. Nobody is told anything.
func TestPatrolRun_WaitsForASlot(t *testing.T) {
	t.Run("the box is full", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "Report pacing.")
		box := &fullBox{turnEngine: h.s.agent}
		box.left.Store(1)
		h.s.agent = box
		if sc := h.slot(); sc.LastResult != "succeeded" || sc.AlertUnseen || box.left.Load() >= 0 || len(h.allEmails()) != 0 {
			t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
		}
	})
	t.Run("its person has too many turns going", func(t *testing.T) {
		h := newPatrolAlertHarness(t, "Report pacing.")
		h.s.concurrent = ratelimit.NewConcurrencyLimiter(1)
		if !h.s.concurrent.Acquire(resumeTestUser) {
			t.Fatal("no slot to take")
		}
		time.AfterFunc(time.Second, func() { h.s.concurrent.Release(resumeTestUser) })
		if sc := h.slot(); sc.LastResult != "succeeded" || sc.AlertUnseen || len(h.allEmails()) != 0 {
			t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
		}
	})
}

// lateFinishStore cannot write a run's end the first times.
type lateFinishStore struct {
	chatStore
	left atomic.Int32
}

func (s *lateFinishStore) FinishPatrolTurn(ctx context.Context, ref store.PatrolRunRef, turnID string, status store.TurnStatus, finishedAt int64, lossy bool, end store.PatrolTurnEnd) (*store.PatrolAlert, error) {
	if s.left.Add(-1) >= 0 {
		return nil, errors.New("the database is not there")
	}
	return s.chatStore.FinishPatrolTurn(ctx, ref, turnID, status, finishedAt, lossy, end)
}

// Rule 1: an end that cannot be written is tried again in the background, so
// the result, the streak and the alert still come.
func TestPatrolResult_WrittenLater(t *testing.T) {
	prev := patrolFinishBackoff
	patrolFinishBackoff = 20 * time.Millisecond
	t.Cleanup(func() { patrolFinishBackoff = prev })
	h := newPatrolAlertHarness(t, "[[scenario:broken]] Report pacing.")
	st := &lateFinishStore{chatStore: h.s.store}
	st.left.Store(patrolFinishTries + 2)
	h.s.store = st
	if sc := h.slot(); sc.LastResult != "failed" || sc.FailedRuns != 1 || !sc.AlertUnseen || len(h.emails(1)) != 1 {
		t.Fatalf("schedule = %+v, emails = %d", sc, len(h.mail.all()))
	}
}

// What an email says about the patrol's next run is so.
func TestPatrolAlertEmail_SaysWhatComesNext(t *testing.T) {
	t.Parallel()
	const (
		goesOn = "The patrol goes on with its schedule."
		paused = "The patrol is paused, so it does not run on its schedule."
		last   = "This was the patrol's last run."
		again  = "You will not be told again"
	)
	for _, c := range []struct {
		name  string
		alert store.PatrolAlert
		want  []string
	}{
		{"goes on", store.PatrolAlert{}, []string{goesOn, again}},
		{"paused by its person", store.PatrolAlert{Paused: true}, []string{paused}},
		{"last run", store.PatrolAlert{Ended: true}, []string{last}},
		{"paused by fleet", store.PatrolAlert{Kind: models.PatrolAlertPaused}, []string{"choose Resume"}},
		{"timer", store.PatrolAlert{Timer: true, Ended: true}, nil},
	} {
		for _, kind := range []models.PatrolAlertKind{models.PatrolAlertFailure, models.PatrolAlertProblem} {
			a, want := c.alert, c.want
			if a.Kind == "" {
				a.Kind = kind
			}
			if a.Kind == models.PatrolAlertProblem && len(want) == 2 {
				want = want[:1]
			}
			_, body := (&Server{}).patrolAlertEmail(a, "Reason.")
			for _, text := range []string{goesOn, paused, last, again, "choose Resume"} {
				if strings.Contains(body, text) != slices.Contains(want, text) {
					t.Errorf("%s, %s: %q is wrong in\n%s", c.name, a.Kind, text, body)
				}
			}
		}
	}
}

// Rule 6: a Viewer is sent the alerts of the patrols they set up before, so
// they can turn them off.
func TestPatrolAlertPrefs_Viewer(t *testing.T) {
	t.Parallel()
	const viewer = "viewer@x.com"
	s := memberFixture(t, viewer)
	setRole(t, s, viewer, "viewer", "")
	h := s.Routes()
	if w := do(t, h, http.MethodPost, "/conversations", map[string]any{"title": "x"}, viewer); w.Code != http.StatusForbidden {
		t.Fatalf("not a Viewer: creating a chat = %d", w.Code)
	}
	w := do(t, h, http.MethodPut, "/patrol-alert-prefs", map[string]any{"muted": true}, viewer)
	if muted, err := s.store.PatrolAlertsMuted(context.Background(), viewer); w.Code != http.StatusOK || err != nil || !muted {
		t.Fatalf("mute = %d %s (muted %v, %v)", w.Code, w.Body.String(), muted, err)
	}
	// Taking the mark off is theirs to do as well.
	if w := do(t, h, http.MethodPost, "/patrols/seen", map[string]any{"ids": []string{}}, viewer); w.Code != http.StatusOK {
		t.Fatalf("seen = %d %s", w.Code, w.Body.String())
	}
}
