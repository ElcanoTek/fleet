package store

import (
	"testing"
	"time"
)

// What a pause and a resume do to a schedule's next run, as the user guides
// state it (fleet-guide chat.md, "Pause and resume"; docs/CHAT-PATROLS.md,
// "When a run is due"): a pause leaves the next run alone; a resumed patrol
// runs at its next slot after the resume, so the slots it missed while paused
// are not made up; a resumed timer waits its whole delay again from the
// resume, not the time it had left. A change here changes what the guides
// promise, so update them with it.
func TestChatScheduleResumeRecomputesTheNextRun(t *testing.T) {
	t.Parallel()
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	show := func(unix int64) string { return time.Unix(unix, 0).UTC().Format(time.RFC3339) }
	paused, active := ChatScheduleStatusPaused, ChatScheduleStatusActive
	pausedAt, resumedAt := at(6, 8, 0), at(7, 10, 0)

	// A daily 09:00 patrol, next due at 09:00 on the 6th when it is paused.
	patrol := ChatSchedule{CronExpr: "0 9 * * *", Timezone: "UTC", Status: active, NextRunAt: at(6, 9, 0).Unix()}
	// A two-hour timer set at 07:30 on the 6th (due 09:30), paused with 90
	// minutes left.
	timer := ChatSchedule{DurationSeconds: 7200, MaxRuns: 1, Status: active, NextRunAt: at(6, 9, 30).Unix()}

	for name, sc := range map[string]*ChatSchedule{"patrol": &patrol, "timer": &timer} {
		due := sc.NextRunAt
		if err := applyChatSchedulePatch(sc, ChatSchedulePatch{Status: &paused}, pausedAt); err != nil {
			t.Fatalf("pause %s: %v", name, err)
		}
		if sc.Status != paused || sc.NextRunAt != due {
			t.Fatalf("paused %s: status %q, next run %s; want paused with its next run kept at %s",
				name, sc.Status, show(sc.NextRunAt), show(due))
		}
		if err := applyChatSchedulePatch(sc, ChatSchedulePatch{Status: &active}, resumedAt); err != nil {
			t.Fatalf("resume %s: %v", name, err)
		}
		if sc.Status != active {
			t.Fatalf("resumed %s: status %q", name, sc.Status)
		}
	}

	// It missed 09:00 on the 6th and on the 7th while paused.
	if want := at(8, 9, 0).Unix(); patrol.NextRunAt != want {
		t.Errorf("resumed patrol: next run %s; want %s, its next slot after the resume (missed slots are not made up)",
			show(patrol.NextRunAt), show(want))
	}
	if want := resumedAt.Add(2 * time.Hour).Unix(); timer.NextRunAt != want {
		t.Errorf("resumed timer: next run %s; want %s, its whole two hours again from the resume",
			show(timer.NextRunAt), show(want))
	}
}
