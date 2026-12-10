package store

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var updateContract = flag.Bool("update", false, "rewrite testdata/contracts/patrol-schedule-rules.json from validateAndComputeNextCron")

// testdata/contracts/patrol-schedule-rules.json is the server's verdict on a
// set of recurring patrol schedules: what validateAndComputeNextCron (the
// check every create, edit and persona save runs) answers for each cron, zone
// and moment. The web forms run the same rules in the browser
// (web/src/app/shared/lib/patrolScheduleRules.ts) so they can refuse a
// schedule before a chat is created for it; its contract test requires the
// browser to accept exactly the schedules recorded as accepted here, and to
// refuse each other one for the recorded rule. An accepted one also records
// the cadence and zone it is stored as, which the browser's patrolAsStored
// must predict. A change to the rules changes this file, and the web test
// fails until the browser keeps up. Regenerate after changing the rules:
//
//	go test -tags fleet_host_executor ./internal/store -run TestPatrolScheduleRulesContract -update
//
// Only zones every host's zone database has are used, and no name that only
// a case-insensitive file system would find: the recording must not depend
// on the machine that makes it.
//
// Each refusal is recorded as a rule (patrolScheduleRule), which is what both
// sides compare. The server's message is recorded beside it, and checked
// here too: it is all fleet's own words (cronParseRefusal, never the parser's
// or Go's text), and scripts' TestScheduleRefusalsAreKnownMessages requires
// the browser's catalog to translate every one of them whole.
func TestPatrolScheduleRulesContract(t *testing.T) {
	t.Parallel()

	type entry struct {
		Name     string `json:"name"`
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
		Now      string `json:"now"`
		Accepted bool   `json:"accepted"`
		Rule     string `json:"rule,omitempty"`
		Error    string `json:"error,omitempty"`
		// What an accepted schedule is stored as: a patrol read back
		// carries these, not what was sent.
		StoredCron     string `json:"stored_cron,omitempty"`
		StoredTimezone string `json:"stored_timezone,omitempty"`
	}
	type contract struct {
		MinIntervalMinutes float64 `json:"min_interval_minutes"`
		CadenceWindow      int     `json:"cadence_window"`
		Cases              []entry `json:"cases"`
	}
	const (
		morning   = "2026-12-07T09:30:00Z"
		midnight  = "2026-12-07T00:00:00Z"
		evening   = "2026-12-07T20:00:00Z"
		beforeDST = "2026-10-20T12:00:00Z" // New York falls back on 2026-11-01
		lastSec   = "2026-12-31T23:59:59Z"
	)
	cases := []struct{ name, cron, tz, now string }{
		// Accepted.
		{"weekdays at nine", "0 9 * * 1-5", "UTC", morning},
		{"every five minutes, the floor", "*/5 * * * *", "UTC", morning},
		{"every two hours in New York", "0 */2 * * *", "America/New_York", morning},
		{"two runs an hour", "0,30 * * * *", "Europe/Madrid", morning},
		{"weekday names", "0 9 * * MON-FRI", "UTC", morning},
		{"lowercase names", "15 8 1 jan,jul sun", "UTC", morning},
		{"question mark", "0 9 ? * *", "UTC", morning},
		{"a step past the range", "*/90 * * * *", "UTC", morning},
		{"a plus sign and leading zeros", "+5 09 * * *", "UTC", morning},
		{"a star with a dangling range", "0 *-3 * * *", "UTC", morning},
		{"empty list items", "0,,30 * * * *", "UTC", morning},
		{"Feb 29, more than a year out", "0 0 29 2 *", "UTC", morning},
		{"both day fields: either matches", "0 9 31 * 1", "UTC", morning},
		{"tabs between fields", "0\t9 * *  *", "UTC", morning},
		{"@daily", "@daily", "UTC", morning},
		{"@midnight", "@midnight", "UTC", morning},
		{"@hourly", "@hourly", "Europe/Madrid", morning},
		{"@weekly", "@weekly", "UTC", morning},
		{"@monthly", "@monthly", "UTC", morning},
		{"@yearly", "@yearly", "UTC", morning},
		{"@annually", "@annually", "UTC", morning},
		{"@every five minutes", "@every 5m", "UTC", morning},
		{"@every with a fraction", "@every 1.5h", "UTC", morning},
		{"@every just over five minutes", "@every 5m0.5s", "UTC", morning},
		{"blank zone is UTC", "0 9 * * *", "", morning},
		{"zone with spaces around it", "0 9 * * *", "  Europe/Madrid  ", morning},
		{"the server's local zone", "0 9 * * *", "Local", morning},
		{"a CRON_TZ prefix and a zone: the zone wins", "CRON_TZ=Europe/Madrid 0 9 * * *", "UTC", morning},
		{"an unknown CRON_TZ prefix under a zone is ignored", "CRON_TZ=Mars/Olympus 0 9 * * *", "UTC", morning},
		{"a CRON_TZ prefix and no zone", "TZ=Europe/Madrid 0 9 * * *", "", morning},
		{"a CRON_TZ prefix with spaces around it", "  CRON_TZ=Europe/Madrid   0 9 * * *  ", "Europe/Madrid", morning},
		{"a second CRON_TZ prefix stays in the schedule", "TZ=UTC TZ=Europe/Madrid 0 9 * * *", "UTC", morning},
		{"a short gap the window never reaches (at midnight)", "0,10,20,30,40,50,56 0,2,4,6,8,10,12,14,16,18,20,22,23 * * *", "UTC", midnight},
		{"01:00 and 01:58, far from a clock change", "0,58 1 * * *", "America/New_York", morning},
		{"the last second of a year", "0 0 1 1 *", "UTC", lastSec},

		// Refused.
		{"minute 61", "61 * * * *", "UTC", morning},
		{"hour 24", "0 24 * * *", "UTC", morning},
		{"day 32", "0 9 32 * *", "UTC", morning},
		{"day 0", "0 9 0 * *", "UTC", morning},
		{"month 13", "0 9 * 13 *", "UTC", morning},
		{"weekday 7", "0 9 * * 7", "UTC", morning},
		{"four fields", "0 9 * *", "UTC", morning},
		{"six fields", "0 9 * * * *", "UTC", morning},
		{"an unknown name", "0 9 * * FOO", "UTC", morning},
		{"letters", "a b c d e", "UTC", morning},
		{"a backwards range", "5-1 * * * *", "UTC", morning},
		{"step zero", "*/0 * * * *", "UTC", morning},
		{"a negative step", "*/-5 * * * *", "UTC", morning},
		{"a leading minus", "-5 * * * *", "UTC", morning},
		{"two hyphens", "1-2-3 * * * *", "UTC", morning},
		{"two slashes", "*/5/2 * * * *", "UTC", morning},
		{"a huge number", "99999999999999999999 * * * *", "UTC", morning},
		{"every two minutes", "*/2 * * * *", "UTC", morning},
		{"every minute", "* * * * *", "UTC", morning},
		{"two minutes apart", "0,2 * * * *", "UTC", morning},
		{"two minutes across the hour", "0,58 * * * *", "UTC", morning},
		{"a short gap the window reaches (in the evening)", "0,10,20,30,40,50,56 0,2,4,6,8,10,12,14,16,18,20,22,23 * * *", "UTC", evening},
		{"01:58 then 01:00 again when New York falls back", "0,58 1 * * *", "America/New_York", beforeDST},
		{"February 30", "0 9 30 2 *", "UTC", morning},
		{"day 31 of a 30-day month", "0 9 31 4,6,9,11 *", "UTC", morning},
		{"a field that lists nothing", ", * * * *", "UTC", morning},
		{"@every four minutes", "@every 4m", "UTC", morning},
		{"@every with no unit", "@every 5", "UTC", morning},
		{"@every negative", "@every -10m", "UTC", morning},
		{"@every with a space in it", "@every 5 m", "UTC", morning},
		{"an unknown descriptor", "@reboot", "UTC", morning},
		{"descriptors are case-sensitive", "@DAILY", "UTC", morning},
		{"empty", "", "UTC", morning},
		{"only spaces", "   ", "UTC", morning},
		{"an unknown zone", "0 9 * * *", "Mars/Olympus", morning},
		{"an offset is not a zone", "0 9 * * *", "+05:00", morning},
		{"an unknown zone, checked before the cron", "", "Mars/Olympus", morning},
		{"a CRON_TZ prefix with no zone", "TZ= 0 9 * * *", "UTC", morning},
		{"a CRON_TZ prefix with no schedule", "CRON_TZ=Europe/Madrid", "UTC", morning},
		{"an unknown CRON_TZ prefix and no zone", "CRON_TZ=Mars/Olympus 0 9 * * *", "", morning},
		{"a second, unknown CRON_TZ prefix", "TZ=UTC TZ=Mars/Olympus 0 9 * * *", "UTC", morning},
		// Names are looked up in a table: what a JavaScript object inherits
		// is not one.
		{"constructor as a month", "0 9 * constructor *", "UTC", morning},
		{"__proto__ as a weekday", "0 9 * * __proto__", "UTC", morning},
		{"@every with constructor as its unit", "@every 5constructor", "UTC", morning},
		{"@constructor", "@constructor", "UTC", morning},
	}
	got := contract{
		MinIntervalMinutes: MinChatPatrolCronInterval.Minutes(),
		CadenceWindow:      chatPatrolCadenceWindow,
		Cases:              make([]entry, 0, len(cases)),
	}
	for _, c := range cases {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		e := entry{Name: c.name, Cron: c.cron, Timezone: c.tz, Now: c.now, Accepted: true}
		if spec, zone, _, err := validateAndComputeNextCron(c.cron, c.tz, now); err != nil {
			e.Accepted, e.Rule, e.Error = false, patrolScheduleRule(t, err), err.Error()
		} else {
			e.StoredCron, e.StoredTimezone = spec, zone
		}
		got.Cases = append(got.Cases, e)
	}
	encode := func(c contract) []byte {
		body, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return append(body, '\n')
	}
	path := filepath.Join("..", "..", "testdata", "contracts", "patrol-schedule-rules.json")
	if *updateContract {
		if err := os.WriteFile(path, encode(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (regenerate with -update)", err)
	}
	var want contract
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("%s: %v (regenerate with -update)", path, err)
	}
	if w, g := encode(want), encode(got); string(w) != string(g) {
		t.Errorf("%s is stale; regenerate with -update.\nwant:\n%s\ngot:\n%s", path, w, g)
	}
}

// patrolScheduleRule names the rule a refusal from validateAndComputeNextCron
// breaks, in the words patrolScheduleRules.ts uses for its problem kinds. It
// reads fleet's own wording (cronParseRefusal's, for a cron expression
// internal/cron did not parse), which the browser's catalog translates. A
// refusal it does not know fails the test: a new rule needs a name here and
// a matching kind in the web port.
func patrolScheduleRule(t *testing.T, err error) string {
	t.Helper()
	msg := strings.TrimPrefix(err.Error(), ErrInvalidChatSchedule.Error()+": ")
	parse := ""
	if rest, ok := strings.CutPrefix(msg, "invalid cron expression "); ok {
		// invalid cron expression "<spec>": <what cronParseRefusal says>
		if i := strings.Index(rest, "\": "); i >= 0 {
			parse = rest[i+len("\": "):]
		}
	}
	rules := []struct{ rule, prefix string }{
		{"timezone", "invalid timezone "},
		{"tz-prefix", "invalid CRON_TZ prefix "},
		{"empty", "cron expression cannot be empty"},
		{"never", "cron expression "}, // "cron expression %q never fires"
		{"cadence", "patrol cadence must be at least "},
	}
	if parse == "" {
		for _, r := range rules {
			if strings.HasPrefix(msg, r.prefix) && (r.rule != "never" || strings.HasSuffix(msg, " never fires")) {
				return r.rule
			}
		}
		t.Fatalf("patrolScheduleRule: no rule for %q", err)
	}
	parseRules := []struct{ rule, prefix, contains string }{
		{"fields", "a cron expression has 5 fields ", ""},
		{"range", "the ", " field allows "},
		{"token", "the ", " field has a value the scheduler can't read: "},
		{"descriptor", "it isn't a schedule the server knows; ", ""},
	}
	for _, r := range parseRules {
		if strings.HasPrefix(parse, r.prefix) && strings.Contains(parse, r.contains) {
			return r.rule
		}
	}
	t.Fatalf("patrolScheduleRule: no rule for %q", err)
	return ""
}
