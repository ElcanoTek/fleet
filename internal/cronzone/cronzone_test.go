package cronzone

import (
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/cron"
)

// The cases of web/src/app/shared/lib/cadenceZone.test.ts (cronInZone), so
// the server and the browser name the same zone for the same schedule.
func TestFiresIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec, zone, fires, schedule string
		fromPrefix                  bool
	}{
		{"0 10 * * *", "Europe/Prague", "Europe/Prague", "0 10 * * *", false},
		{"CRON_TZ=Asia/Tokyo 0 9 * * 1-5", "UTC", "Asia/Tokyo", "0 9 * * 1-5", true},
		{"TZ=America/Argentina/Buenos_Aires  @daily", "UTC", "America/Argentina/Buenos_Aires", "@daily", true},
		{" CRON_TZ=Asia/Tokyo 0 9 * * * ", "", "Asia/Tokyo", "0 9 * * *", true},
		// internal/cron reads "Local" as no prefix (the zone Next is called
		// in, the schedule's own), and an empty zone as UTC.
		{"CRON_TZ=Local 0 9 * * *", "Europe/Prague", "Europe/Prague", "0 9 * * *", false},
		{"CRON_TZ= 0 9 * * *", "Europe/Prague", "UTC", "0 9 * * *", true},
		// No schedule after the prefix: refused by the parser; as written.
		{"CRON_TZ=Asia/Tokyo", "UTC", "UTC", "CRON_TZ=Asia/Tokyo", false},
		{"", "", "", "", false},
	} {
		fires, schedule, fromPrefix := FiresIn(tc.spec, tc.zone)
		if fires != tc.fires || schedule != tc.schedule || fromPrefix != tc.fromPrefix {
			t.Errorf("FiresIn(%q, %q) = (%q, %q, %v), want (%q, %q, %v)", tc.spec, tc.zone, fires, schedule, fromPrefix, tc.fires, tc.schedule, tc.fromPrefix)
		}
	}
}

// FiresIn agrees with the scheduler: the zone it names is the one
// internal/cron really fires the schedule in, Local and empty prefixes too.
func TestFiresInMatchesTheScheduler(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	for _, spec := range []string{
		"0 9 * * *",
		"CRON_TZ=Asia/Tokyo 0 9 * * *",
		"TZ=America/New_York 0 9 * * *",
		"CRON_TZ=Local 0 9 * * *",
		"CRON_TZ= 0 9 * * *",
	} {
		own, err := time.LoadLocation("America/Sao_Paulo")
		if err != nil {
			t.Fatal(err)
		}
		sched, err := cron.ParseStandard(spec)
		if err != nil {
			t.Fatalf("%q: %v", spec, err)
		}
		fires, _, _ := FiresIn(spec, own.String())
		loc, err := time.LoadLocation(fires)
		if err != nil {
			t.Fatalf("%q: zone %q does not load: %v", spec, fires, err)
		}
		next := sched.Next(now.In(own))
		if h := next.In(loc).Hour(); h != 9 {
			t.Errorf("%q fires at %s; at hour %d in %s, the zone FiresIn names, want 9", spec, next.UTC(), h, fires)
		}
	}
}

// The cases of cadenceZone.test.ts: a clock time needs its zone named, an
// interval written the way the presets write it does not.
func TestNeedsZone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schedule string
		want     bool
	}{
		{"0 10 * * *", true},
		{"0 9 * * 1-5", true},
		{"30 7 * * 1,3,5", true},
		{"0 9,13,17 * * 1-5", true},
		{"0 8 1 * *", true},
		{"*/15 9-17 * * *", true},
		{"0 */2 * * 1-5", true},
		{"15 * * * *", true},
		{"0,30 * * * *", true},
		{"0 0-23/2 * * *", true},
		{"*/15 * * * *", false},
		{"0 */2 * * *", false},
		{"0 * * * *", false},
		{"* * * * *", false},
		{"@hourly", false},
		{"@every 2h", false},
		{"@EVERY 30m", false},
		{"@daily", true},
		{"@weekly", true},
		{"", false},
	} {
		if got := NeedsZone(tc.schedule); got != tc.want {
			t.Errorf("NeedsZone(%q) = %v, want %v", tc.schedule, got, tc.want)
		}
	}
}

func TestNamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ spec, zone, want string }{
		{"0 9 * * 1-5", "America/Sao_Paulo", "America/Sao_Paulo"},
		{"*/30 * * * *", "America/Sao_Paulo", ""},
		{"@every 1h", "America/Sao_Paulo", ""},
		{"CRON_TZ=Asia/Tokyo 0 9 * * *", "America/Sao_Paulo", ""},
		{"CRON_TZ=Local 0 9 * * *", "America/Sao_Paulo", "America/Sao_Paulo"},
		{"CRON_TZ=Local */30 * * * *", "America/Sao_Paulo", ""},
		{"0 9 * * *", "", ""},
	} {
		if got := Named(tc.spec, tc.zone); got != tc.want {
			t.Errorf("Named(%q, %q) = %q, want %q", tc.spec, tc.zone, got, tc.want)
		}
	}
}
