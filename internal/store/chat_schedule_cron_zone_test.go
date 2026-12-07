package store

import (
	"testing"
	"time"
)

// CronSpecWithoutZone is what an edit of a schedule stores for its cadence:
// the approval card reads an update's cron through it, so it must agree with
// applyChatSchedulePatch, which keeps the schedule's own zone and only drops
// an inline CRON_TZ=/TZ= prefix (QA #2102 review: the card showed the prefix
// as if it set the zone).
func TestCronSpecWithoutZoneMatchesAnEdit(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, spec := range []string{
		"0 9 * * *",
		" 0 9 * * 1-5 ",
		"CRON_TZ=America/New_York 0 9 * * *",
		"TZ=Asia/Tokyo */30 * * * *",
	} {
		cur := ChatSchedule{CronExpr: "0 8 * * *", Timezone: "Europe/Prague", Status: ChatScheduleStatusActive}
		s := spec
		if err := applyChatSchedulePatch(&cur, ChatSchedulePatch{CronExpr: &s}, now); err != nil {
			t.Fatalf("%q: %v", spec, err)
		}
		if got := CronSpecWithoutZone(spec); got != cur.CronExpr {
			t.Fatalf("%q: CronSpecWithoutZone = %q, the edit stored %q", spec, got, cur.CronExpr)
		}
		if cur.Timezone != "Europe/Prague" {
			t.Fatalf("%q: the edit moved the zone to %q", spec, cur.Timezone)
		}
	}
	// A malformed prefix is left as written: the edit refuses it.
	if got := CronSpecWithoutZone("CRON_TZ= 0 9 * * *"); got != "CRON_TZ= 0 9 * * *" {
		t.Fatalf("malformed prefix: %q", got)
	}
}
