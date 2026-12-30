package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/config"
	scheddb "github.com/ElcanoTek/fleet/internal/sched/db"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// openSchedOn opens the scheduler's database on the chat test database dsn
// (its sched schema), as `fleet serve` does on one DATABASE_URL.
func openSchedOn(t *testing.T, dsn string) *scheddb.Database {
	t.Helper()
	d := scheddb.New()
	if err := d.Init(config.WithSchema(dsn, config.SchedSchema), scheddb.PoolConfig{MaxOpenConns: 2, MaxIdleConns: 1, ConnectTimeout: 10 * time.Second}); err != nil {
		t.Fatalf("open sched: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

type firedChatSchedule struct {
	fire     models.ChatScheduleFire
	delivery models.ChatScheduleDelivery
}

// fireDueChatSchedules runs one pass of the scheduler's chat schedule cycle at
// `at` — claim (lease) → s.DeliverChatScheduleFire → settle — the way
// internal/sched/scheduler does with the chat server as deliverer.
func fireDueChatSchedules(t *testing.T, s *Store, dsn string, at time.Time) []firedChatSchedule {
	t.Helper()
	ctx := context.Background()
	sd := openSchedOn(t, dsn)
	fires, err := sd.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
	if err != nil {
		t.Fatalf("ClaimDueChatSchedules: %v", err)
	}
	out := make([]firedChatSchedule, 0, len(fires))
	for _, f := range fires {
		d, err := s.DeliverChatScheduleFire(ctx, f, 20)
		if err != nil {
			t.Fatalf("DeliverChatScheduleFire(%s): %v", f.ScheduleID, err)
		}
		if ok, err := sd.SettleChatScheduleFire(ctx, f, d, at); err != nil || !ok {
			t.Fatalf("SettleChatScheduleFire(%s) = %v, %v", f.ScheduleID, ok, err)
		}
		out = append(out, firedChatSchedule{fire: f, delivery: d})
	}
	return out
}

// inputByID reads one input-queue row.
func inputByID(t *testing.T, s *Store, convID, id string) InputQueueRow {
	t.Helper()
	row, err := scanInputRow(s.db.QueryRowContext(context.Background(),
		inputQueueSelect+` WHERE conversation_id = $1 AND id = $2`, convID, id))
	if err != nil {
		t.Fatalf("input %s: %v", id, err)
	}
	return row
}

func TestChatSchedules_LifecycleAndClaim(t *testing.T) {
	t.Parallel()

	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "trader@elcanotek.com")
	ctx := context.Background()

	conv, err := s.CreateConversation(ctx, "trader@elcanotek.com", "Deal Pacing Chat", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// 1. Create a recurring cron patrol.
	sched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: conv.ID,
		UserEmail:      "trader@elcanotek.com",
		Title:          "2h Deal Pacing Patrol",
		Prompt:         "Check deal pacing across active campaigns and update the summary table.",
		CronExpr:       "0 */2 * * *",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	if sched.Kind != ChatScheduleKindPatrol || sched.Status != ChatScheduleStatusActive {
		t.Fatalf("unexpected schedule: %+v", sched)
	}

	// 2. Creating a second recurring patrol without AllowMultiple updates in place.
	sched2, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: conv.ID,
		UserEmail:      "trader@elcanotek.com",
		Title:          "4h Deal Pacing Patrol",
		Prompt:         "Check deal pacing and margin every 4 hours.",
		CronExpr:       "0 */4 * * *",
		Timezone:       "America/New_York",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (upsert): %v", err)
	}
	if sched2.ID != sched.ID {
		t.Errorf("expected in-place update of %s, got new ID %s", sched.ID, sched2.ID)
	}
	if sched2.Title != "4h Deal Pacing Patrol" || sched2.CronExpr != "0 */4 * * *" || sched2.Timezone != "America/New_York" {
		t.Errorf("unexpected updated schedule: %+v", sched2)
	}

	// 3. Pause the recurring patrol so it does not compete for the same
	// conversation's patrol slot when testing the one-shot timer claim below,
	// then create a one-shot timer alongside it.
	paused := ChatScheduleStatusPaused
	pSched, err := s.UpdateChatSchedule(ctx, "trader@elcanotek.com", conv.ID, sched.ID, ChatSchedulePatch{Status: &paused})
	if err != nil {
		t.Fatalf("UpdateChatSchedule (pause): %v", err)
	}
	if pSched.Status != ChatScheduleStatusPaused {
		t.Errorf("status = %q, want paused", pSched.Status)
	}

	timerSched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID:  conv.ID,
		UserEmail:       "trader@elcanotek.com",
		Title:           "30m Backfill Check",
		Prompt:          "Verify the backfill completed.",
		DurationSeconds: 1800,
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (timer): %v", err)
	}
	if timerSched.Kind != ChatScheduleKindTimer || timerSched.MaxRuns != 1 {
		t.Fatalf("unexpected timer schedule: %+v", timerSched)
	}

	// 4. The scheduler fires the timer when it is due.
	future := time.Unix(timerSched.NextRunAt+1, 0).UTC()
	fired := fireDueChatSchedules(t, s, dsn, future)
	if len(fired) == 0 {
		t.Fatalf("expected at least 1 fired schedule at %v", future)
	}
	var foundTimer bool
	for _, f := range fired {
		if f.fire.ScheduleID != timerSched.ID {
			continue
		}
		foundTimer = true
		if f.delivery.Outcome != models.ChatScheduleQueued {
			t.Fatalf("timer delivery = %+v, want queued", f.delivery)
		}
		row := inputByID(t, s, conv.ID, f.delivery.InputID)
		if !strings.HasPrefix(row.ClientInputID, ChatPatrolInputKeyPrefix) {
			t.Errorf("unexpected client_input_id: %q", row.ClientInputID)
		}
		if !strings.Contains(row.Message, "30m Backfill Check") {
			t.Errorf("unexpected patrol message: %q", row.Message)
		}
	}
	if !foundTimer {
		t.Errorf("timer schedule %s was not fired", timerSched.ID)
	}
	all, err := s.ListChatSchedules(ctx, "trader@elcanotek.com", conv.ID, true)
	if err != nil {
		t.Fatalf("ListChatSchedules: %v", err)
	}
	for _, sc := range all {
		if sc.ID == timerSched.ID && (sc.Status != ChatScheduleStatusCompleted || sc.RunCount != 1 || sc.LastRunAt == nil) {
			t.Errorf("expected one-shot timer to complete after 1 run, got %+v", sc)
		}
	}

	// 5. Cancel the recurring patrol.
	cSched, err := s.CancelChatSchedule(ctx, "trader@elcanotek.com", conv.ID, sched.ID)
	if err != nil {
		t.Fatalf("CancelChatSchedule: %v", err)
	}
	if cSched.Status != ChatScheduleStatusCancelled {
		t.Errorf("status = %q, want cancelled", cSched.Status)
	}

	activeList, err := s.ListChatSchedules(ctx, "trader@elcanotek.com", conv.ID, false)
	if err != nil {
		t.Fatalf("ListChatSchedules: %v", err)
	}
	if len(activeList) != 0 {
		t.Errorf("expected 0 active/paused schedules after completion+cancel, got %d", len(activeList))
	}
}

// TestListUserPatrols is the Patrols hub's index: the user's own live
// recurring patrols across chats, with each chat's title — not timers, not
// cancelled patrols, not another user's, and not patrols in deleted chats.
func TestListUserPatrols(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "me@elcanotek.com", "other@elcanotek.com")
	ctx := context.Background()
	const me, other = "me@elcanotek.com", "other@elcanotek.com"

	mk := func(user, convTitle, title, cron string) (*Conversation, *ChatSchedule) {
		t.Helper()
		conv, err := s.CreateConversation(ctx, user, convTitle, "victoria", "", false)
		if err != nil {
			t.Fatalf("CreateConversation: %v", err)
		}
		in := ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Title: title, Prompt: "check", CronExpr: cron, Timezone: "UTC"}
		if cron == "" {
			in.DurationSeconds = 600
		}
		sched, err := s.CreateChatSchedule(ctx, in)
		if err != nil {
			t.Fatalf("CreateChatSchedule: %v", err)
		}
		return conv, sched
	}

	_, active := mk(me, "Deals chat", "Deal sweep", "0 8 * * 1-5")
	pausedConv, paused := mk(me, "Inbox chat", "Inbox triage", "0 */2 * * *")
	st := ChatScheduleStatusPaused
	if _, err := s.UpdateChatSchedule(ctx, me, pausedConv.ID, paused.ID, ChatSchedulePatch{Status: &st}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	mk(me, "Timer chat", "One-shot", "")
	cancelConv, cancelled := mk(me, "Old chat", "Old patrol", "0 9 * * 1")
	if _, err := s.CancelChatSchedule(ctx, me, cancelConv.ID, cancelled.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	gone, _ := mk(me, "Deleted chat", "Gone patrol", "0 9 * * *")
	if err := s.Delete(ctx, me, gone.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	mk(other, "Their chat", "Their patrol", "0 9 * * *")
	// A patrol I made in a teammate's chat (multiplayer): listed, with the
	// owner kept for the HTTP layer's access re-check.
	theirConv, err := s.CreateConversation(ctx, other, "Team chat", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := s.SetConversationMultiplayer(ctx, other, theirConv.ID, true, []string{me}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	mine, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: theirConv.ID, UserEmail: me, Title: "Team sweep", Prompt: "check", CronExpr: "0 10 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule (teammate's chat): %v", err)
	}

	got, err := s.ListUserPatrols(ctx, me, 100, 0)
	if err != nil {
		t.Fatalf("ListUserPatrols: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d patrols, want 3 (two active + paused): %+v", len(got), got)
	}
	var team *UserPatrol
	for i := range got {
		if got[i].ID == mine.ID {
			team = &got[i]
		}
	}
	if team == nil || team.ConversationOwner != other || team.ConversationTitle != "Team chat" {
		t.Fatalf("the patrol in a teammate's chat should be listed with its owner, got %+v", team)
	}
	// Active first, so drop it to check the rest of the order.
	rest := make([]UserPatrol, 0, 2)
	for _, p := range got {
		if p.ID != mine.ID {
			rest = append(rest, p)
		}
	}
	got = rest
	if got[0].ID != active.ID || got[0].ConversationTitle != "Deals chat" || got[0].Status != ChatScheduleStatusActive || got[0].ConversationOwner != me {
		t.Errorf("first row should be the active patrol with its chat title, got %+v", got[0])
	}
	if got[1].ID != paused.ID || got[1].ConversationTitle != "Inbox chat" || got[1].Status != ChatScheduleStatusPaused {
		t.Errorf("second row should be the paused patrol, got %+v", got[1])
	}
}

// TestListUserPatrols_UsesItsIndex pins that the per-user patrols query can
// be served by idx_chat_schedules_user_patrols (migration 096): its WHERE
// clause must keep implying the partial index's predicate, or a later edit to
// either would silently fall back to filtering every user's schedules.
// Sequential scans are disabled for the check, since a tiny test table would
// otherwise be scanned regardless.
func TestListUserPatrols_UsesItsIndex(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx,
		`EXPLAIN SELECT cs.id FROM `+chatSchedulesTable+` cs
		   JOIN conversations c ON c.id = cs.conversation_id
		  WHERE cs.user_email = $1
		    AND c.deleted_at IS NULL
		    AND cs.cron_expr <> ''
		    AND cs.status IN ('active', 'paused')
		  ORDER BY (cs.status = 'active') DESC, cs.next_run_at ASC, cs.id ASC
		  LIMIT 100 OFFSET 0`, "someone@x.com")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if !strings.Contains(plan.String(), "idx_chat_schedules_user_patrols") {
		t.Errorf("the patrols query does not use its index:\n%s", plan.String())
	}
}

func TestClaimDueChatSchedules_IgnoresSuggestAdvancedModelApproval(t *testing.T) {
	t.Parallel()

	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "patroller@elcanotek.com")
	ctx := context.Background()
	const user = "patroller@elcanotek.com"

	conv, err := s.CreateConversation(ctx, user, "Command Center refresh", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := s.CreateApproval(ctx, conv.ID, user, "suggest_advanced_model", "", `{"reason":"compacted"}`, time.Now().Unix()+86400, ApprovalSeat{}); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	sched, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: conv.ID,
		UserEmail:      user,
		Title:          "Command Center refresh (2h)",
		Prompt:         "Refresh the dashboard.",
		CronExpr:       "0 */2 * * *",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}

	due := time.Unix(sched.NextRunAt+1, 0).UTC()
	var found bool
	for _, f := range fireDueChatSchedules(t, s, dsn, due) {
		if f.fire.ScheduleID == sched.ID && f.delivery.Outcome == models.ChatScheduleQueued {
			found = true
		}
	}
	if !found {
		t.Fatalf("pending suggest_advanced_model card must not block due chat schedule %s", sched.ID)
	}
	pending, err := s.ListPendingApprovals(ctx, user, conv.ID)
	if err != nil {
		t.Fatalf("ListPendingApprovals: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("expected pending suggest_advanced_model card to be superseded when patrol is claimed, got %+v", pending)
	}
}

// A pause or cancel that lands between a fire's delivery and its settle
// revokes the fire: the queued turn is cancelled, the settle finds no lease
// and records nothing, so the run is not counted and a paused one-shot timer
// stays paused (not completed).
func TestChatSchedulePauseBetweenDeliveryAndSettle(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "pauser@elcanotek.com")
	ctx := context.Background()
	const user = "pauser@elcanotek.com"
	sd := openSchedOn(t, dsn)

	for _, tc := range []struct {
		name   string
		in     ChatScheduleInput
		status string
	}{
		{"paused timer", ChatScheduleInput{Prompt: "Ping.", DurationSeconds: 600}, ChatScheduleStatusPaused},
		{"cancelled patrol", ChatScheduleInput{Prompt: "Check.", CronExpr: "*/10 * * * *"}, ChatScheduleStatusCancelled},
	} {
		conv, err := s.CreateConversation(ctx, user, tc.name, "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		tc.in.ConversationID, tc.in.UserEmail = conv.ID, user
		sc, err := s.CreateChatSchedule(ctx, tc.in)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Unix(sc.NextRunAt+1, 0)
		fires, err := sd.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
		if err != nil || len(fires) != 1 {
			t.Fatalf("%s: claim = %+v, %v", tc.name, fires, err)
		}
		d, err := s.DeliverChatScheduleFire(ctx, fires[0], 20)
		if err != nil || d.Outcome != models.ChatScheduleQueued {
			t.Fatalf("%s: deliver = %+v, %v", tc.name, d, err)
		}
		st := tc.status
		if _, err := s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{Status: &st}); err != nil {
			t.Fatalf("%s: %s: %v", tc.name, st, err)
		}
		if ok, err := sd.SettleChatScheduleFire(ctx, fires[0], d, at); err != nil || ok {
			t.Fatalf("%s: settle after %s = %v, %v; want the fire revoked", tc.name, st, ok, err)
		}
		if row := inputByID(t, s, conv.ID, d.InputID); row.State != InputStateCancelled {
			t.Errorf("%s: delivered turn state = %q, want cancelled", tc.name, row.State)
		}
		all, err := s.ListChatSchedules(ctx, user, conv.ID, true)
		if err != nil || len(all) != 1 || all[0].Status != st || all[0].RunCount != 0 {
			t.Fatalf("%s: schedule = %+v, %v; want %s with no run counted", tc.name, all, err, st)
		}
		if runs, _ := sd.ListChatScheduleRuns(ctx, sc.ID, 10); len(runs) != 0 {
			t.Errorf("%s: run history = %+v, want none", tc.name, runs)
		}
	}
}

// TestChatScheduleDeliveryTrustsOnlyPatrolMode: patrol provenance is the
// server-owned mode, not the caller's client_input_id. A user input that
// borrows a chat-patrol: key neither makes a due fire busy, nor is cancelled
// when the schedule is paused.
func TestChatScheduleDeliveryTrustsOnlyPatrolMode(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "trust@elcanotek.com")
	ctx := context.Background()
	const user = "trust@elcanotek.com"
	conv, err := s.CreateConversation(ctx, user, "c", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Prompt: "P", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	forged, _, err := s.EnqueueInput(ctx, InputQueueRow{
		ID: "forged", ConversationID: conv.ID, UserEmail: user,
		ClientInputID: ChatPatrolInputKeyPrefix + sc.ID + ":9:s-x", Message: "hi", Attachments: "[]", Mode: InputModeQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	if forged.Mode == InputModePatrol {
		t.Fatalf("EnqueueInput made a user input a patrol: %+v", forged)
	}
	fired := fireDueChatSchedules(t, s, dsn, time.Unix(sc.NextRunAt+1, 0))
	if len(fired) != 1 || fired[0].delivery.Outcome != models.ChatScheduleQueued {
		t.Fatalf("fire = %+v; a forged user input must not make the patrol busy", fired)
	}
	paused := ChatScheduleStatusPaused
	if _, err := s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{Status: &paused}); err != nil {
		t.Fatal(err)
	}
	if row := inputByID(t, s, conv.ID, "forged"); row.State != InputStateQueued {
		t.Fatalf("the user's own input was cancelled by pausing the schedule: %+v", row)
	}
}

// TestChatScheduleEditSupersedesAClaimedFire: a fire claimed before its
// schedule's definition was edited (a new prompt; a patrol turned into a
// timer) queues nothing with the old definition, writes no history, and the
// definition as edited fires at its slot. Pause and cancel keep revoking the
// fire, as before (TestChatSchedulePauseBetweenDeliveryAndSettle).
func TestChatScheduleEditSupersedesAClaimedFire(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "editor@elcanotek.com")
	ctx := context.Background()
	sd := openSchedOn(t, dsn)
	const user = "editor@elcanotek.com"
	patrolTurns := func(convID string) []InputQueueRow {
		t.Helper()
		rows, err := s.db.QueryContext(ctx, inputQueueSelect+` WHERE conversation_id = $1 AND mode = 'patrol' ORDER BY position`, convID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []InputQueueRow
		for rows.Next() {
			r, err := scanInputRow(rows)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		patch func() ChatSchedulePatch
		want  string // text the next fire must carry
	}{
		{"new prompt", func() ChatSchedulePatch { p := "Check the NEW thing."; return ChatSchedulePatch{Prompt: &p} }, "Check the NEW thing."},
		{"patrol to timer", func() ChatSchedulePatch { d := 600; return ChatSchedulePatch{DurationSeconds: &d} }, "Scheduled timer"},
	} {
		conv, err := s.CreateConversation(ctx, user, tc.name, "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Prompt: "Check the OLD thing.", CronExpr: "0 9 * * *"})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Unix(sc.NextRunAt+1, 0)
		fires, err := sd.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
		if err != nil || len(fires) != 1 {
			t.Fatalf("%s: claim = %+v, %v", tc.name, fires, err)
		}
		edited, err := s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, tc.patch())
		if err != nil {
			t.Fatalf("%s: edit: %v", tc.name, err)
		}
		d, err := s.DeliverChatScheduleFire(ctx, fires[0], 20)
		if err != nil || d.Outcome != models.ChatScheduleSuperseded {
			t.Fatalf("%s: delivery of the stale fire = %+v, %v; want superseded", tc.name, d, err)
		}
		if turns := patrolTurns(conv.ID); len(turns) != 0 {
			t.Fatalf("%s: the stale fire queued %+v", tc.name, turns)
		}
		if _, err := sd.SettleChatScheduleFire(ctx, fires[0], d, at); err != nil {
			t.Fatal(err)
		}
		if runs, _ := sd.ListChatScheduleRuns(ctx, sc.ID, 10); len(runs) != 0 {
			t.Fatalf("%s: run history = %+v, want none", tc.name, runs)
		}
		all, _ := s.ListChatSchedules(ctx, user, conv.ID, true)
		if len(all) != 1 || all[0].RunCount != 0 {
			t.Fatalf("%s: schedule = %+v; want nothing counted", tc.name, all)
		}

		// The definition as edited fires at its slot.
		fired := fireDueChatSchedules(t, s, dsn, time.Unix(edited.NextRunAt+1, 0))
		if len(fired) != 1 || fired[0].delivery.Outcome != models.ChatScheduleQueued {
			t.Fatalf("%s: next fire = %+v", tc.name, fired)
		}
		turns := patrolTurns(conv.ID)
		if len(turns) != 1 || !strings.Contains(turns[0].Message, tc.want) || strings.Contains(turns[0].Message, "OLD thing") && tc.name == "new prompt" {
			t.Fatalf("%s: queued %+v; want one turn carrying %q", tc.name, turns, tc.want)
		}
	}
}

// TestChatScheduleEditAfterDeliveryCountsTheRun: an edit that lands after a
// fire's turn was delivered but before it settled does not supersede it:
// exactly one turn runs for that slot (with the edited prompt, which the
// drain gives it when it launches it), it is counted and recorded, the slot
// advances by the edited cadence, and the next slot fires the edited
// definition.
func TestChatScheduleEditAfterDeliveryCountsTheRun(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "late-editor@elcanotek.com")
	ctx := context.Background()
	sd := openSchedOn(t, dsn)
	const user = "late-editor@elcanotek.com"
	conv, err := s.CreateConversation(ctx, user, "c", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Prompt: "Check the OLD thing.", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(sc.NextRunAt+1, 0)
	fires, err := sd.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
	if err != nil || len(fires) != 1 {
		t.Fatalf("claim = %+v, %v", fires, err)
	}
	d, err := s.DeliverChatScheduleFire(ctx, fires[0], 20)
	if err != nil || d.Outcome != models.ChatScheduleQueued {
		t.Fatalf("deliver = %+v, %v", d, err)
	}
	newPrompt, newCron := "Check the NEW thing.", "0 */3 * * *"
	if _, err := s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{Prompt: &newPrompt, CronExpr: &newCron}); err != nil {
		t.Fatal(err)
	}
	if ok, err := sd.SettleChatScheduleFire(ctx, fires[0], d, at); err != nil || !ok {
		t.Fatalf("settle = %v, %v", ok, err)
	}
	all, _ := s.ListChatSchedules(ctx, user, conv.ID, true)
	next, _ := models.NextChatScheduleRun(newCron, "UTC", at)
	if len(all) != 1 || all[0].RunCount != 1 || all[0].NextRunAt != next.Unix() {
		t.Fatalf("schedule = %+v; want the run counted and the slot at %d (edited cadence)", all, next.Unix())
	}
	if runs, _ := sd.ListChatScheduleRuns(ctx, sc.ID, 10); len(runs) != 1 || runs[0].InputID != d.InputID {
		t.Fatalf("history = %+v; want the run", runs)
	}
	// That slot is not fired again (by the edited definition or otherwise).
	if again := fireDueChatSchedules(t, s, dsn, at); len(again) != 0 {
		t.Fatalf("the slot fired again: %+v", again)
	}
	if row := claimPatrolRun(t, s, conv.ID, "claim-1"); row.ID != d.InputID || !strings.Contains(row.Message, "NEW thing") || strings.Contains(row.Message, "OLD thing") {
		t.Fatalf("the delivered turn launched = %+v; want the edited prompt", row)
	}
	// That turn finishes; the next slot fires the edited definition.
	if _, err := s.db.Exec(`UPDATE chat_input_queue SET state = 'completed' WHERE id = $1`, d.InputID); err != nil {
		t.Fatal(err)
	}
	fired := fireDueChatSchedules(t, s, dsn, time.Unix(all[0].NextRunAt+1, 0))
	if len(fired) != 1 || fired[0].delivery.Outcome != models.ChatScheduleQueued {
		t.Fatalf("next slot = %+v", fired)
	}
	if row := inputByID(t, s, conv.ID, fired[0].delivery.InputID); !strings.Contains(row.Message, "NEW thing") {
		t.Fatalf("the next slot's turn = %q; want the edited prompt", row.Message)
	}
}

// claimPatrolRun claims the head of convID's queue and refreshes it, as the
// chat server's drain does before it launches a patrol run.
func claimPatrolRun(t *testing.T, s *Store, convID, claimTurnID string) InputQueueRow {
	t.Helper()
	ctx := context.Background()
	row, err := s.ClaimNextQueuedInput(ctx, convID, claimTurnID)
	if err != nil || row == nil {
		t.Fatalf("claim = %v, %v", row, err)
	}
	if err := s.RefreshClaimedPatrolInput(ctx, row); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if stored := inputByID(t, s, convID, row.ID); stored.Message != row.Message {
		t.Fatalf("stored text %q, launched text %q", stored.Message, row.Message)
	}
	return *row
}

// TestChatSchedulePatrolRunStartsWithCurrentDefinition: a run already
// delivered into the chat's queue (waiting behind a running turn) carries the
// text it was claimed with, which the def_version bump cannot supersede. The
// drain gives it the schedule's definition as it is when it launches it, so
// an owner's edit made while it waited reaches it, as does one made after a
// claim that was put back; a run that had already started keeps its text.
// The edit itself leaves the queue row alone (it would otherwise hold the
// row's lock, and the drain's claim would pass over it).
func TestChatSchedulePatrolRunStartsWithCurrentDefinition(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	const user = "queue-editor@elcanotek.com"
	seedAccount(t, s, user)
	ctx := context.Background()
	patch := func(convID, schedID string) error {
		p, title := "Check the NEW thing.", "New sweep"
		_, err := s.UpdateChatSchedule(ctx, user, convID, schedID, ChatSchedulePatch{Prompt: &p, Title: &title})
		return err
	}
	for _, tc := range []struct {
		name string
		// before runs between the delivery and the edit: "" leaves the run
		// waiting, "claimed" has the drain claim and launch it, "put back"
		// has it claim the run and return it to the queue.
		before string
		edit   func(convID, schedID string) error
	}{
		{"patch", "", patch},
		{"re-create in place", "", func(convID, _ string) error {
			_, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: convID, UserEmail: user, Title: "New sweep", Prompt: "Check the NEW thing.", CronExpr: "0 10 * * *"})
			return err
		}},
		{"put back after a claim", "put back", patch},
		{"already started", "claimed", patch},
	} {
		func() {
			conv, err := s.CreateConversation(ctx, user, tc.name, "victoria", "", false)
			if err != nil {
				t.Fatal(err)
			}
			sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Title: "Old sweep", Prompt: "Check the OLD thing.", CronExpr: "0 9 * * *"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				paused := ChatScheduleStatusPaused
				if _, err := s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{Status: &paused}); err != nil {
					t.Errorf("%s: pause schedule cleanup: %v", tc.name, err)
				}
			}()
			fired := fireDueChatSchedules(t, s, dsn, time.Unix(sc.NextRunAt+1, 0))
			if len(fired) != 1 || fired[0].delivery.Outcome != models.ChatScheduleQueued {
				t.Fatalf("%s: fire = %+v", tc.name, fired)
			}
			inputID := fired[0].delivery.InputID
			switch tc.before {
			case "claimed":
				if got := claimPatrolRun(t, s, conv.ID, "claim-1"); !strings.Contains(got.Message, "OLD thing") {
					t.Fatalf("%s: launched text = %q", tc.name, got.Message)
				}
			case "put back":
				claimPatrolRun(t, s, conv.ID, "claim-1")
				if err := s.MarkClaimedInputTerminal(ctx, inputID, "claim-1", InputStateQueued); err != nil {
					t.Fatal(err)
				}
			}
			waiting := inputByID(t, s, conv.ID, inputID)
			if err := tc.edit(conv.ID, sc.ID); err != nil {
				t.Fatalf("%s: edit: %v", tc.name, err)
			}
			if row := inputByID(t, s, conv.ID, inputID); row.Message != waiting.Message || row.UpdatedAt != waiting.UpdatedAt {
				t.Fatalf("%s: the edit wrote the queue row: %+v", tc.name, row)
			}
			if tc.before == "claimed" {
				if row := inputByID(t, s, conv.ID, inputID); !strings.Contains(row.Message, "OLD thing") {
					t.Fatalf("%s: the started run = %q; want the text it started with", tc.name, row.Message)
				}
				return
			}
			got := claimPatrolRun(t, s, conv.ID, "claim-2")
			if got.ID != inputID {
				t.Fatalf("%s: claimed %s, want the patrol run %s", tc.name, got.ID, inputID)
			}
			if !strings.Contains(got.Message, "Check the NEW thing.") || strings.Contains(got.Message, "OLD") ||
				!strings.Contains(got.Message, "New sweep (run #1)") || !strings.Contains(got.Message, "id="+sc.ID) {
				t.Fatalf("%s: launched text = %q; want the new title and prompt, run #1", tc.name, got.Message)
			}
		}()
	}
}

// TestRefreshClaimedPatrolInputWaitsForAnEdit: an edit still committing
// neither holds the patrol run back from the drain's claim (FIFO: the patrol
// at the head of the queue is claimed, not a later input) nor lets it start
// with the old text: the refresh waits for the edit's commit and reads it.
func TestRefreshClaimedPatrolInputWaitsForAnEdit(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	const user = "racing-editor@elcanotek.com"
	seedAccount(t, s, user)
	ctx := context.Background()
	conv, err := s.CreateConversation(ctx, user, "race", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Prompt: "Check the OLD thing.", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	fired := fireDueChatSchedules(t, s, dsn, time.Unix(sc.NextRunAt+1, 0))
	if len(fired) != 1 || fired[0].delivery.Outcome != models.ChatScheduleQueued {
		t.Fatalf("fire = %+v", fired)
	}
	if _, _, err := s.EnqueueInput(ctx, InputQueueRow{ID: "later-input", ConversationID: conv.ID, UserEmail: user, ClientInputID: "later", Message: "a later message", Attachments: "[]", Mode: InputModeQueued}); err != nil {
		t.Fatal(err)
	}

	// An edit in progress: the schedule row is locked and changed, not yet
	// committed.
	edit, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edit.Rollback() }()
	if _, err := edit.ExecContext(ctx,
		`UPDATE `+chatSchedulesTable+` SET prompt = 'Check the NEW thing.', def_version = def_version + 1 WHERE id = $1`, sc.ID); err != nil {
		t.Fatal(err)
	}

	row, err := s.ClaimNextQueuedInput(ctx, conv.ID, "claim-1")
	if err != nil || row == nil || row.ID != fired[0].delivery.InputID {
		t.Fatalf("claim = %+v, %v; want the patrol run at the head of the queue", row, err)
	}
	done := make(chan error, 1)
	go func() { done <- s.RefreshClaimedPatrolInput(ctx, row) }()
	select {
	case err := <-done:
		t.Fatalf("the refresh returned (%v) before the edit committed: %q", err, row.Message)
	case <-time.After(300 * time.Millisecond):
	}
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(row.Message, "Check the NEW thing.") || strings.Contains(row.Message, "OLD") {
		t.Fatalf("launched text = %q; want the edit's", row.Message)
	}
}

// TestListSharedPatrols is the other half of the Patrols page: the patrols
// teammates run in chats the caller can open. A teammate on the same team
// sees a patrol in a chat shared with the team; someone on another team, or
// on none, does not; and nobody's own patrols are in their shared half.
func TestListSharedPatrols(t *testing.T) {
	t.Parallel()

	f := newTeamFixture(t)
	patrol := func(owner, convID, title string) *ChatSchedule {
		t.Helper()
		sc, err := f.s.CreateChatSchedule(f.ctx, ChatScheduleInput{
			ConversationID: convID, UserEmail: owner, Title: title, Prompt: "the private instructions", CronExpr: "0 8 * * 1-5", Timezone: "UTC",
		})
		if err != nil {
			t.Fatalf("CreateChatSchedule: %v", err)
		}
		return sc
	}
	shared := f.sharedChat(t, "alice@x.com", f.project.ID, "Deal desk")
	watch := patrol("alice@x.com", shared.ID, "Deal watch")
	// Alice's patrol in a chat she shares with nobody.
	private, err := f.s.CreateConversation(f.ctx, "alice@x.com", "Private notes", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	patrol("alice@x.com", private.ID, "Private watch")
	// A one-shot timer in the shared chat is not a patrol.
	if _, err := f.s.CreateChatSchedule(f.ctx, ChatScheduleInput{
		ConversationID: shared.ID, UserEmail: "alice@x.com", Title: "Reminder", Prompt: "ping", DurationSeconds: 600,
	}); err != nil {
		t.Fatalf("CreateChatSchedule (timer): %v", err)
	}

	got, err := f.s.ListSharedPatrols(f.ctx, "bob@x.com", 100)
	if err != nil {
		t.Fatalf("ListSharedPatrols(bob): %v", err)
	}
	if len(got) != 1 || got[0].ID != watch.ID {
		t.Fatalf("bob's shared patrols = %+v, want only %q", got, watch.Title)
	}
	p := got[0]
	if p.Mine || p.OwnerEmail != "alice@x.com" || p.ConversationTitle != "Deal desk" || p.ConversationID != shared.ID {
		t.Errorf("shared row = %+v, want alice's, in Deal desk, not mine", p)
	}
	if p.Prompt != "" {
		t.Errorf("a listing must not carry the prompt, got %q", p.Prompt)
	}
	if p.ApprovalMode != ConversationApprovalManual {
		t.Errorf("approval mode = %q, want manual for a chat that never changed it", p.ApprovalMode)
	}

	for _, outsider := range []string{"dana@x.com", "carol@x.com"} {
		got, err := f.s.ListSharedPatrols(f.ctx, outsider, 100)
		if err != nil {
			t.Fatalf("ListSharedPatrols(%s): %v", outsider, err)
		}
		if len(got) != 0 {
			t.Errorf("%s is not on the chat's team and must see none of its patrols, got %+v", outsider, got)
		}
	}
	// Her own patrols are in her own listing, never her shared one.
	if got, err := f.s.ListSharedPatrols(f.ctx, "alice@x.com", 100); err != nil || len(got) != 0 {
		t.Errorf("alice's shared patrols = %+v, %v; want none", got, err)
	}

	// The chat stops being shared: the patrol leaves bob's listing.
	if _, err := f.s.SetConversationTeamVisible(f.ctx, "alice@x.com", shared.ID, false); err != nil {
		t.Fatalf("SetConversationTeamVisible off: %v", err)
	}
	if got, err := f.s.ListSharedPatrols(f.ctx, "bob@x.com", 100); err != nil || len(got) != 0 {
		t.Errorf("after unsharing, bob's shared patrols = %+v, %v; want none", got, err)
	}
}

// A patrol a participant set up in the caller's own Multiplayer chat runs in
// the caller's chat, so it is in the caller's shared half.
func TestListSharedPatrols_InOwnChatByAParticipant(t *testing.T) {
	t.Parallel()

	f := newTeamFixture(t)
	conv, err := f.s.CreateConversation(f.ctx, "alice@x.com", "War room", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := f.s.SetConversationMultiplayer(f.ctx, "alice@x.com", conv.ID, true, []string{"bob@x.com"}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	theirs, err := f.s.CreateChatSchedule(f.ctx, ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: "bob@x.com", Title: "Bob's sweep", Prompt: "check", CronExpr: "0 9 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}
	got, err := f.s.ListSharedPatrols(f.ctx, "alice@x.com", 100)
	if err != nil {
		t.Fatalf("ListSharedPatrols: %v", err)
	}
	if len(got) != 1 || got[0].ID != theirs.ID || got[0].OwnerEmail != "bob@x.com" || got[0].Mine {
		t.Fatalf("alice's shared patrols = %+v, want bob's sweep in her chat", got)
	}
}

// GetUserPatrol carries the prompt for the patrol's creator alone, and a
// patrol's run history comes back newest first.
func TestGetUserPatrolAndRuns(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "me@elcanotek.com")
	ctx := context.Background()
	const me, other = "me@elcanotek.com", "other@elcanotek.com"
	conv, err := s.CreateConversation(ctx, me, "Deals chat", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := s.SetApprovalMode(ctx, me, conv.ID, ConversationApprovalAuto); err != nil {
		t.Fatalf("SetApprovalMode: %v", err)
	}
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{
		ConversationID: conv.ID, UserEmail: me, Title: "Deal sweep", Prompt: "check the deals", CronExpr: "0 */2 * * *", Timezone: "UTC",
	})
	if err != nil {
		t.Fatalf("CreateChatSchedule: %v", err)
	}

	mine, err := s.GetUserPatrol(ctx, me, sc.ID)
	if err != nil || mine == nil {
		t.Fatalf("GetUserPatrol(me) = %+v, %v", mine, err)
	}
	if !mine.Mine || !mine.OwnsChat || mine.Prompt != "check the deals" || mine.OwnerEmail != "" || mine.ApprovalMode != ConversationApprovalAuto {
		t.Errorf("my patrol = %+v, want mine, in my own chat, with its prompt, in an auto-approve chat", mine)
	}
	theirs, err := s.GetUserPatrol(ctx, other, sc.ID)
	if err != nil || theirs == nil {
		t.Fatalf("GetUserPatrol(other) = %+v, %v", theirs, err)
	}
	if theirs.Mine || theirs.OwnsChat || theirs.Prompt != "" || theirs.OwnerEmail != me {
		t.Errorf("someone else's read = %+v, want not mine, not their chat, no prompt, the creator named", theirs)
	}
	if none, err := s.GetUserPatrol(ctx, me, "no-such-patrol"); err != nil || none != nil {
		t.Errorf("an unknown ID = %+v, %v; want nil, nil", none, err)
	}

	// Two history rows: a run that was queued, then a slot skipped behind an
	// approval card. No delivery records that reason any more (ADR-0120), but
	// rows recorded before it still read as they were written.
	for _, row := range []struct {
		outcome, reason string
		run             any
	}{{"queued", "", 1}, {"busy", "approval_pending", nil}} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO `+chatScheduleRunsTable+` (schedule_id, run_number, trigger_kind, outcome, reason, input_id, due_at)
			 VALUES ($1, $2, 'schedule', $3, $4, '', $5)`,
			sc.ID, row.run, row.outcome, row.reason, time.Now().Unix()); err != nil {
			t.Fatalf("insert run: %v", err)
		}
	}
	runs, err := s.ListPatrolRuns(ctx, sc.ID, 10)
	if err != nil {
		t.Fatalf("ListPatrolRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].Outcome != "busy" || runs[0].Reason != "approval_pending" ||
		runs[1].Outcome != "queued" || runs[1].RunNumber != 1 || runs[0].At == 0 {
		t.Fatalf("runs = %+v, want the skipped slot first, then run #1", runs)
	}
}

// Archiving a chat pauses its patrols and timers (nobody reads an archived
// chat, so they would only spend), cancels their queued runs, and says so in
// the chat; they stay paused on unarchive and cannot be started while archived.
func TestArchivePausesChatSchedules(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "archiver@elcanotek.com")
	ctx := context.Background()
	const owner = "archiver@elcanotek.com"
	conv, err := s.CreateConversation(ctx, owner, "Old patrol", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	patrol, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "check", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "yearly", CronExpr: "0 9 29 2 *", AllowMultiple: true}); err != nil {
		t.Fatal(err)
	}
	// One run already waiting in the queue.
	if fired := fireDueChatSchedules(t, s, dsn, time.Unix(patrol.NextRunAt+1, 0)); len(fired) != 1 {
		t.Fatalf("fired = %+v", fired)
	}
	if _, err := s.SetArchived(ctx, owner, conv.ID, true); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListChatSchedules(ctx, owner, conv.ID, false)
	if err != nil || len(list) != 2 {
		t.Fatalf("schedules = %+v, %v", list, err)
	}
	for _, sc := range list {
		if sc.Status != ChatScheduleStatusPaused {
			t.Fatalf("schedule %s is %s after archive, want paused", sc.ID, sc.Status)
		}
	}
	if queued, _ := s.ListQueuedInputs(ctx, "", conv.ID); len(queued) != 0 {
		t.Fatalf("queued patrol runs survived the archive: %+v", queued)
	}
	if due := fireDueChatSchedules(t, s, dsn, time.Unix(patrol.NextRunAt+86400*2, 0)); len(due) != 0 {
		t.Fatalf("an archived chat's patrol fired: %+v", due)
	}
	if notices := chatNoticesOf(t, s, conv.ID); len(notices) != 1 || !strings.Contains(notices[0], "paused its 2 patrols and timers") {
		t.Fatalf("notices = %v", notices)
	}
	active := ChatScheduleStatusActive
	if _, err := s.UpdateChatSchedule(ctx, owner, conv.ID, patrol.ID, ChatSchedulePatch{Status: &active}); !errors.Is(err, ErrScheduleInArchivedChat) {
		t.Fatalf("resume in an archived chat err = %v", err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "new", CronExpr: "0 10 * * *", AllowMultiple: true}); !errors.Is(err, ErrScheduleInArchivedChat) {
		t.Fatalf("create in an archived chat err = %v", err)
	}
	// Unarchive: still paused, and now resumable.
	if _, err := s.SetArchived(ctx, owner, conv.ID, false); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListChatSchedules(ctx, owner, conv.ID, false); list[0].Status != ChatScheduleStatusPaused || list[1].Status != ChatScheduleStatusPaused {
		t.Fatalf("unarchive resumed schedules: %+v", list)
	}
	if got, err := s.UpdateChatSchedule(ctx, owner, conv.ID, patrol.ID, ChatSchedulePatch{Status: &active}); err != nil || got.Status != ChatScheduleStatusActive {
		t.Fatalf("resume after unarchive = %+v, %v", got, err)
	}
	// Archiving a chat with nothing active writes no notice.
	plain, _ := s.CreateConversation(ctx, owner, "Plain", "victoria", "", false)
	if _, err := s.SetArchived(ctx, owner, plain.ID, true); err != nil {
		t.Fatal(err)
	}
	if notices := chatNoticesOf(t, s, plain.ID); len(notices) != 0 {
		t.Fatalf("a chat without schedules got a notice: %v", notices)
	}
	if got := archivePausedNotice(1); !strings.Contains(got, "patrol or timer") {
		t.Fatalf("single-schedule notice = %q", got)
	}
}

// A Run now on a paused patrol claims a fire on a row the archive does not
// pause, so archiving must still stop it: a fire claimed before the archive
// is revoked (it stays dead after unarchive), and one claimed after it, by a
// Run now whose archived check read the chat a moment too early, is refused
// at delivery. Either way no turn is queued in the archived chat.
func TestArchiveStopsRunNowOnPausedSchedule(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	seedAccount(t, s, "runnow@elcanotek.com")
	ctx := context.Background()
	const owner = "runnow@elcanotek.com"
	sd := openSchedOn(t, dsn)
	paused := ChatScheduleStatusPaused

	setup := func(name string) (*Conversation, *ChatSchedule) {
		t.Helper()
		conv, err := s.CreateConversation(ctx, owner, name, "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "check", CronExpr: "0 9 * * *"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateChatSchedule(ctx, owner, conv.ID, sc.ID, ChatSchedulePatch{Status: &paused}); err != nil {
			t.Fatal(err)
		}
		return conv, sc
	}
	runNow := func(sc *ChatSchedule) models.ChatScheduleFire {
		t.Helper()
		f, err := sd.ClaimChatScheduleNow(ctx, sc.ID, time.Now(), time.Minute)
		if err != nil {
			t.Fatalf("Run now claim: %v", err)
		}
		return f
	}
	wantNoTurn := func(name, convID string, f models.ChatScheduleFire) {
		t.Helper()
		d, err := s.DeliverChatScheduleFire(ctx, f, 20)
		if err != nil || d.Outcome != models.ChatScheduleStale {
			t.Fatalf("%s: deliver = %+v, %v; want stale", name, d, err)
		}
		if queued, _ := s.ListQueuedInputs(ctx, "", convID); len(queued) != 0 {
			t.Fatalf("%s: a Run now queued a turn: %+v", name, queued)
		}
	}

	conv, sc := setup("Claimed before archive")
	early := runNow(sc)
	if _, err := s.SetArchived(ctx, owner, conv.ID, true); err != nil {
		t.Fatal(err)
	}
	wantNoTurn("claimed before archive", conv.ID, early)
	if _, err := s.SetArchived(ctx, owner, conv.ID, false); err != nil {
		t.Fatal(err)
	}
	wantNoTurn("claimed before archive, after unarchive", conv.ID, early)

	conv, sc = setup("Claimed after archive")
	if _, err := s.SetArchived(ctx, owner, conv.ID, true); err != nil {
		t.Fatal(err)
	}
	wantNoTurn("claimed after archive", conv.ID, runNow(sc))
}

// Moving a chat to the recycle bin revokes a Run now on a paused patrol or
// timer, as archiving does. The fire holds a lease on a row the move does not
// pause; left in place, its settle would count a turn the move cancelled (run
// count, a "queued" history row, a timer completed that never ran), or, with
// the chat gone at delivery, cancel the schedule. A restore must give the
// schedule back paused, as it was.
func TestRecycleBinStopsRunNowOnPausedSchedule(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	const owner = "binrunnow@elcanotek.com"
	seedAccount(t, s, owner)
	ctx := context.Background()
	sd := openSchedOn(t, dsn)
	paused := ChatScheduleStatusPaused

	cases := []struct {
		name string
		in   ChatScheduleInput
		// deliverFirst queues the Run now's turn before the move, so the
		// move cancels it; otherwise the delivery comes after the move.
		deliverFirst bool
	}{
		{"timer delivered before the move", ChatScheduleInput{Prompt: "ping", DurationSeconds: 600}, true},
		{"patrol delivered before the move", ChatScheduleInput{Prompt: "check", CronExpr: "0 9 * * *"}, true},
		{"timer delivered after the move", ChatScheduleInput{Prompt: "ping", DurationSeconds: 600}, false},
		{"patrol delivered after the move", ChatScheduleInput{Prompt: "check", CronExpr: "0 9 * * *"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conv, err := s.CreateConversation(ctx, owner, tc.name, "victoria", "", false)
			if err != nil {
				t.Fatal(err)
			}
			tc.in.ConversationID, tc.in.UserEmail = conv.ID, owner
			sc, err := s.CreateChatSchedule(ctx, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateChatSchedule(ctx, owner, conv.ID, sc.ID, ChatSchedulePatch{Status: &paused}); err != nil {
				t.Fatal(err)
			}
			fire, err := sd.ClaimChatScheduleNow(ctx, sc.ID, time.Now(), time.Minute)
			if err != nil {
				t.Fatalf("Run now claim: %v", err)
			}
			var d models.ChatScheduleDelivery
			if tc.deliverFirst {
				if d, err = s.DeliverChatScheduleFire(ctx, fire, 20); err != nil || d.Outcome != models.ChatScheduleQueued {
					t.Fatalf("deliver = %+v, %v; want queued", d, err)
				}
			}
			if _, err := s.AdminMoveChatToBin(ctx, conv.ID, ""); err != nil {
				t.Fatal(err)
			}
			if tc.deliverFirst {
				if got := inputByID(t, s, conv.ID, d.InputID); got.State != InputStateCancelled {
					t.Fatalf("Run now turn after the move is %q, want cancelled", got.State)
				}
			} else if d, err = s.DeliverChatScheduleFire(ctx, fire, 20); err != nil {
				t.Fatalf("deliver after the move: %v", err)
			}
			if settled, err := sd.SettleChatScheduleFire(ctx, fire, d, time.Now()); err != nil || settled {
				t.Fatalf("settle of %s = %v, %v; want the fire revoked by the move", d.Outcome, settled, err)
			}
			if err := s.AdminRestoreChat(ctx, conv.ID); err != nil {
				t.Fatal(err)
			}
			got, err := s.ListChatSchedules(ctx, owner, conv.ID, true)
			if err != nil || len(got) != 1 {
				t.Fatalf("schedules after restore = %+v, %v", got, err)
			}
			if got[0].Status != ChatScheduleStatusPaused || got[0].RunCount != 0 {
				t.Fatalf("after restore the schedule is %q with %d runs; want paused with none", got[0].Status, got[0].RunCount)
			}
			if runs, err := sd.ListChatScheduleRuns(ctx, sc.ID, 10); err != nil || len(runs) != 0 {
				t.Fatalf("run history = %+v, %v; want nothing recorded", runs, err)
			}
		})
	}
}

// A run a drain has claimed but not launched yet is cancelled by an archive or
// a pause, as a waiting one is. The claim moves the row off 'queued' without
// taking the chat's or the schedule's lock, so a run claimed a moment before,
// or while the archive or pause was writing, would otherwise start after it
// had succeeded: the drain's bind (BindInputTurn) must find the row no longer
// running, which is what refuses the launch. A run already bound to its turn
// has started and is left to it.
func TestArchiveAndPauseCancelClaimedPatrolRun(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	const owner = "claimed@elcanotek.com"
	seedAccount(t, s, owner)
	ctx := context.Background()

	// deliveredRun creates a chat with a patrol and delivers one run into
	// its queue.
	deliveredRun := func(t *testing.T, title string) (Conversation, ChatSchedule, string) {
		t.Helper()
		conv, err := s.CreateConversation(ctx, owner, title, "victoria", "", false)
		if err != nil {
			t.Fatal(err)
		}
		patrol, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: conv.ID, UserEmail: owner, Prompt: "check", CronExpr: "0 9 * * *"})
		if err != nil {
			t.Fatal(err)
		}
		fired := fireDueChatSchedules(t, s, dsn, time.Unix(patrol.NextRunAt+1, 0))
		if len(fired) != 1 || fired[0].delivery.InputID == "" {
			t.Fatalf("fired = %+v", fired)
		}
		return *conv, *patrol, fired[0].delivery.InputID
	}
	// claimedRun delivers a run and claims it the way the drain does (a
	// ClaimTurnPrefix placeholder until the turn is bound).
	claimedRun := func(t *testing.T, title string) (Conversation, ChatSchedule, string) {
		t.Helper()
		conv, patrol, id := deliveredRun(t, title)
		claimed, err := s.ClaimNextQueuedInput(ctx, conv.ID, ClaimTurnPrefix+uuid.NewString())
		if err != nil || claimed == nil || claimed.ID != id {
			t.Fatalf("ClaimNextQueuedInput = %+v, %v; want the patrol run %s", claimed, err, id)
		}
		return conv, patrol, id
	}
	refused := func(t *testing.T, stop string, conv Conversation, id string) {
		t.Helper()
		if bound, err := s.BindInputTurn(ctx, id, "turn-"+uuid.NewString()); err != nil || bound {
			t.Fatalf("BindInputTurn after %s = %v, %v; want the launch refused", stop, bound, err)
		}
		if got := inputByID(t, s, conv.ID, id); got.State != InputStateCancelled {
			t.Fatalf("claimed run after %s is %q, want cancelled", stop, got.State)
		}
	}
	paused := ChatScheduleStatusPaused
	stops := []struct {
		name string
		stop func(conv Conversation, patrol ChatSchedule) error
	}{
		{"archive", func(conv Conversation, _ ChatSchedule) error {
			_, err := s.SetArchived(ctx, owner, conv.ID, true)
			return err
		}},
		{"pause", func(conv Conversation, patrol ChatSchedule) error {
			_, err := s.UpdateChatSchedule(ctx, owner, conv.ID, patrol.ID, ChatSchedulePatch{Status: &paused})
			return err
		}},
		{"recycle bin", func(conv Conversation, _ ChatSchedule) error {
			_, err := s.AdminMoveChatToBin(ctx, conv.ID, "")
			return err
		}},
	}
	for _, stop := range stops {
		t.Run(stop.name+"/claimed run is cancelled", func(t *testing.T) {
			conv, patrol, id := claimedRun(t, "Claimed "+stop.name)
			if err := stop.stop(conv, patrol); err != nil {
				t.Fatal(err)
			}
			refused(t, stop.name, conv, id)
		})
		t.Run(stop.name+"/claim committing meanwhile is cancelled", func(t *testing.T) {
			conv, patrol, id := deliveredRun(t, "Claiming "+stop.name)
			// The drain's claim, written and not yet committed: the stop
			// meets the row locked, waits, and re-checks it as claimed.
			claim, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = claim.Rollback() }()
			if _, err := claim.ExecContext(ctx,
				`UPDATE chat_input_queue SET state = 'running', turn_id = $2, updated_at = $3
				  WHERE id = $1 AND state = 'queued'`,
				id, ClaimTurnPrefix+uuid.NewString(), time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- stop.stop(conv, patrol) }()
			deadline := time.Now().Add(10 * time.Second)
			for {
				select {
				case err := <-done:
					t.Fatalf("the %s finished (err %v) while the claim was still in flight, instead of waiting for it", stop.name, err)
				default:
				}
				var waiting int
				if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the %s never waited on the claimed row", stop.name)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := claim.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			refused(t, stop.name, conv, id)
		})
		t.Run(stop.name+"/started run is left to its turn", func(t *testing.T) {
			conv, patrol, id := claimedRun(t, "Started "+stop.name)
			turnID := "turn-" + uuid.NewString()
			if bound, err := s.BindInputTurn(ctx, id, turnID); err != nil || !bound {
				t.Fatalf("BindInputTurn = %v, %v", bound, err)
			}
			if err := stop.stop(conv, patrol); err != nil {
				t.Fatal(err)
			}
			if got := inputByID(t, s, conv.ID, id); got.State != InputStateRunning || got.TurnID != turnID {
				t.Fatalf("started run after %s = %q on %q, want running on its turn", stop.name, got.State, got.TurnID)
			}
		})
	}
}

func chatNoticesOf(t *testing.T, s *Store, convID string) []string {
	t.Helper()
	hist, err := s.LoadHistory(context.Background(), convID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range hist {
		if e.Type != agent.EntryTypeNotice {
			continue
		}
		var n agent.NoticeContent
		if err := json.Unmarshal(e.Content, &n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n.Text)
	}
	return out
}

// TestChatScheduleFullHistory: off for a new patrol, set and cleared by an
// edit, kept by an edit that does not name it and by an in-place re-create,
// and read by the launch of a run that was already waiting.
func TestChatScheduleFullHistory(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	const user = "full-history@elcanotek.com"
	seedAccount(t, s, user)
	ctx := context.Background()
	conv, err := s.CreateConversation(ctx, user, "Pacing", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	in := ChatScheduleInput{ConversationID: conv.ID, UserEmail: user, Title: "Pacing", Prompt: "Check pacing.", CronExpr: "0 9 * * *"}
	sc, err := s.CreateChatSchedule(ctx, in)
	if err != nil || sc.FullHistory {
		t.Fatalf("new patrol = %+v, %v; want full_history off", sc, err)
	}
	fired := fireDueChatSchedules(t, s, dsn, time.Unix(sc.NextRunAt+1, 0))
	if len(fired) != 1 {
		t.Fatalf("fire = %+v", fired)
	}
	on, off := true, false
	if sc, err = s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{FullHistory: &on}); err != nil || !sc.FullHistory {
		t.Fatalf("turned on = %+v, %v", sc, err)
	}
	if row := claimPatrolRun(t, s, conv.ID, "claim-1"); !row.PatrolFullHistory || !strings.Contains(row.Message, "full access to prior messages") {
		t.Fatalf("launched run = %+v; want the setting as it is at launch", row)
	}
	title := "Pacing check"
	if sc, err = s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{Title: &title}); err != nil || !sc.FullHistory {
		t.Fatalf("after another edit = %+v, %v", sc, err)
	}
	if sc, err = s.CreateChatSchedule(ctx, in); err != nil || !sc.FullHistory {
		t.Fatalf("re-created in place = %+v, %v; want the person's choice kept", sc, err)
	}
	if sc, err = s.UpdateChatSchedule(ctx, user, conv.ID, sc.ID, ChatSchedulePatch{FullHistory: &off}); err != nil || sc.FullHistory {
		t.Fatalf("turned off = %+v, %v", sc, err)
	}
	in.AllowMultiple, in.FullHistory = true, &on
	if sc, err = s.CreateChatSchedule(ctx, in); err != nil || !sc.FullHistory {
		t.Fatalf("created with it = %+v, %v", sc, err)
	}
	if list, err := s.ListChatSchedules(ctx, user, conv.ID, false); err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

// A slot whose person's budget is at its limit is skipped with that reason,
// even while another of their patrol turns waits; Run now is refused. Neither
// queues anything (docs/BUDGETS.md).
func TestDeliverChatScheduleFire_Budget(t *testing.T) {
	t.Parallel()
	s, dsn := newTestStoreDSN(t)
	ctx := context.Background()
	convID := seedConvAndTurn(t, s, "t1")
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: convID, UserEmail: "u@example.com", Title: "P", Prompt: "Check.", CronExpr: "0 9 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	sd := openSchedOn(t, dsn)
	at := time.Unix(sc.NextRunAt+1, 0).UTC()
	fires, err := sd.ClaimDueChatSchedules(ctx, at, time.Minute, 25, nil)
	if err != nil || len(fires) != 1 {
		t.Fatalf("claim = %+v, %v", fires, err)
	}
	f := fires[0]
	f.BudgetOpensAt = at.Add(time.Hour).Unix()
	f.Trigger = models.ChatScheduleTriggerManual
	d, err := s.DeliverChatScheduleFire(ctx, f, 20)
	if err != nil || d.Outcome != models.ChatScheduleRejected || d.Reason != models.ChatScheduleBusyBudget || d.OpensAt != f.BudgetOpensAt {
		t.Errorf("Run now = %+v, %v; want rejected for the budget", d, err)
	}
	f.Trigger = models.ChatScheduleTriggerSchedule
	enqueue(t, s, convID, "waiting", "an earlier run", InputModePatrol)
	d, err = s.DeliverChatScheduleFire(ctx, f, 20)
	if err != nil || d.Outcome != models.ChatScheduleBusy || d.Reason != models.ChatScheduleBusyBudget || d.OpensAt != f.BudgetOpensAt {
		t.Errorf("slot = %+v, %v; want busy for the budget", d, err)
	}
	if rows, err := s.ListQueuedInputs(ctx, "u@example.com", convID); err != nil || len(rows) != 1 {
		t.Errorf("%d rows queued (%v), want only the one that was", len(rows), err)
	}
}
