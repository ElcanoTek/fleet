package handlers

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

var updateTaskRecurrenceContract = flag.Bool("update", false, "rewrite testdata/contracts/task-recurrence-rules.json from the task create path")

// testdata/contracts/task-recurrence-rules.json is the server's verdict on a
// set of background-task recurrences: what a task create or edit answers
// (validateTaskCreate: the task's zone, then storage.NextRun, worded by
// storage.RecurrenceError) for each cron, zone and moment. The Operations Center's
// task form runs the same rules in the browser (checkTaskRecurrence in
// web/src/app/shared/lib/patrolScheduleRules.ts, through
// validateCronExpression); taskRecurrenceRules.contract.test.ts requires it to
// accept exactly the recurrences recorded as accepted here and to refuse each
// other one for the recorded rule. Before this, the form took a sixth
// (seconds) field, minute 61 and February 30, which the server refuses, and
// refused MON-FRI, @daily, @every 30m and a CRON_TZ= prefix, which the server
// takes (QA #2102). Regenerate after changing the rules:
//
//	go test -tags fleet_host_executor ./internal/sched/handlers -run TestTaskRecurrenceRulesContract -update
//
// The rules are a patrol's grammar (testdata/contracts/patrol-schedule-rules.json)
// with differences that are the task server's, not the form's: no floor
// between runs, a CRON_TZ= prefix stays in the recurrence, where its zone
// wins over the task's own, and the first run may be at most
// taskScheduleMaxYears away, as any scheduled time may. Only zones every host's zone database has are
// used, and no verdict depends on the moment it is checked, so each case is
// also run through validateTaskCreate itself, at the real now.
func TestTaskRecurrenceRulesContract(t *testing.T) {
	t.Parallel()

	type entry struct {
		Name       string `json:"name"`
		Recurrence string `json:"recurrence"`
		Timezone   string `json:"timezone"`
		Now        string `json:"now"`
		Accepted   bool   `json:"accepted"`
		Rule       string `json:"rule,omitempty"`
		Error      string `json:"error,omitempty"`
	}
	type contract struct {
		Cases []entry `json:"cases"`
	}
	const morning = "2026-12-07T09:30:00Z"
	cases := []struct{ name, recurrence, tz string }{
		// Accepted.
		{"weekdays at nine", "0 9 * * 1-5", "UTC"},
		{"weekday names", "0 9 * * MON-FRI", "UTC"},
		{"lowercase names", "15 8 1 jan,jul sun", "Europe/Madrid"},
		{"question mark", "0 9 ? * *", "UTC"},
		{"every minute: a task has no floor", "* * * * *", "UTC"},
		{"every two minutes", "*/2 * * * *", "America/New_York"},
		{"a step past the range", "*/90 * * * *", "UTC"},
		{"a plus sign and leading zeros", "+5 09 * * *", "UTC"},
		{"a star with a dangling range", "0 *-3 * * *", "UTC"},
		{"empty list items", "0,,30 * * * *", "UTC"},
		{"Feb 29, more than a year out", "0 0 29 2 *", "UTC"},
		{"both day fields: either matches", "0 9 31 * 1", "UTC"},
		{"tabs between fields", "0\t9 * *  *", "UTC"},
		{"spaces around it", "  0 9 * * *  ", "UTC"},
		{"blank zone is the server's default", "0 9 * * *", ""},
		{"@daily", "@daily", "UTC"},
		{"@midnight", "@midnight", "UTC"},
		{"@hourly", "@hourly", "Europe/Madrid"},
		{"@weekly", "@weekly", "UTC"},
		{"@monthly", "@monthly", "UTC"},
		{"@yearly", "@yearly", "UTC"},
		{"@annually", "@annually", "UTC"},
		{"@every thirty minutes", "@every 30m", "UTC"},
		{"@every one minute: no floor", "@every 1m", "UTC"},
		{"@every with a fraction", "@every 1.5h", "UTC"},
		{"a CRON_TZ prefix: kept, and its zone wins", "CRON_TZ=Europe/Madrid 0 9 * * *", "UTC"},
		{"a TZ prefix over another zone", "TZ=America/New_York 0 9 * * 1-5", "Europe/Madrid"},
		{"an empty TZ prefix is UTC", "TZ= 0 9 * * *", "Europe/Madrid"},
		{"a CRON_TZ prefix and a descriptor", "CRON_TZ=Europe/Madrid @daily", "UTC"},
		{"@every under five years", "@every 40000h", "UTC"},

		// Refused.
		{"six fields: there is no seconds field", "0 0 9 * * *", "UTC"},
		{"six fields on weekdays", "0 0 9 * * 1-5", "UTC"},
		{"four fields", "0 9 * *", "UTC"},
		{"seven fields", "0 9 * * 1-5 0 0", "UTC"},
		{"minute 61", "61 * * * *", "UTC"},
		{"hour 24", "0 24 * * *", "UTC"},
		{"day 32", "0 9 32 * *", "UTC"},
		{"day 0", "0 9 0 * *", "UTC"},
		{"month 13", "0 9 * 13 *", "UTC"},
		{"weekday 7", "0 9 * * 7", "UTC"},
		{"an unknown name", "0 9 * * FOO", "UTC"},
		{"letters", "a b c d e", "UTC"},
		{"a backwards range", "5-1 * * * *", "UTC"},
		{"step zero", "*/0 * * * *", "UTC"},
		{"a negative step", "*/-5 * * * *", "UTC"},
		{"a leading minus", "-5 * * * *", "UTC"},
		{"two hyphens", "1-2-3 * * * *", "UTC"},
		{"two slashes", "*/5/2 * * * *", "UTC"},
		{"a huge number", "99999999999999999999 * * * *", "UTC"},
		{"February 30", "0 9 30 2 *", "UTC"},
		{"day 31 of a 30-day month", "0 9 31 4,6,9,11 *", "UTC"},
		{"a field that lists nothing", ", * * * *", "UTC"},
		{"@every with no unit", "@every 5", "UTC"},
		{"@every with a space in it", "@every 5 m", "UTC"},
		{"an unknown descriptor", "@reboot", "UTC"},
		{"descriptors are case-sensitive", "@DAILY", "UTC"},
		{"an unknown CRON_TZ zone", "CRON_TZ=Mars/Olympus 0 9 * * *", "UTC"},
		{"a CRON_TZ prefix with no schedule", "CRON_TZ=Europe/Madrid", "UTC"},
		{"a second CRON_TZ prefix is a sixth field", "TZ=UTC TZ=Europe/Madrid 0 9 * * *", "UTC"},
		{"an unknown zone", "0 9 * * *", "Mars/Olympus"},
		{"an offset is not a zone", "0 9 * * *", "+05:00"},
		// Names are looked up in a table: what a JavaScript object inherits
		// is not one.
		{"constructor as a month", "0 9 * constructor *", "UTC"},
		{"__proto__ as a weekday", "0 9 * * __proto__", "UTC"},
		{"@every with constructor as its unit", "@every 5constructor", "UTC"},
		{"@constructor", "@constructor", "UTC"},
		// The first run more than five years away: refused as any scheduled
		// time that far out is.
		{"@every over five years", "@every 50000h", "UTC"},
		{"@every over five years, in a prefix's zone", "CRON_TZ=Europe/Madrid @every 50000h", "UTC"},
	}
	now, err := time.Parse(time.RFC3339, morning)
	if err != nil {
		t.Fatal(err)
	}
	h := newValidateTestHandlers()
	got := contract{Cases: make([]entry, 0, len(cases))}
	for _, c := range cases {
		e := entry{Name: c.name, Recurrence: c.recurrence, Timezone: c.tz, Now: morning, Accepted: true}
		// validateTaskCreate's steps, at the recorded moment.
		rule, refusal := func() (string, error) {
			tc := models.TaskCreate{Timezone: c.tz}
			loc, err := h.resolveTaskTimezone(&tc)
			if err != nil {
				return "timezone", err
			}
			recurrence := strings.TrimSpace(c.recurrence)
			next, err := storage.NextRun(recurrence, loc, now)
			if err != nil {
				err = storage.RecurrenceError(recurrence, err)
				return taskRecurrenceRule(t, err), err
			}
			// The first run is then held to the limit every scheduled
			// time has: an @every longer than that is refused.
			if next.After(now.AddDate(taskScheduleMaxYears, 0, 0)) {
				return "far", errors.New("scheduled time is too far in the future")
			}
			return "", nil
		}()
		if refusal != nil {
			e.Accepted, e.Rule, e.Error = false, rule, refusal.Error()
		}
		// The create path itself answers the same.
		live := h.validateTaskCreate(&models.TaskCreate{Prompt: "Summarize the open tickets", Recurrence: c.recurrence, Timezone: c.tz})
		if (live == nil) != (refusal == nil) || (live != nil && live.Error() != refusal.Error()) {
			t.Errorf("%s: validateTaskCreate answers %v, the recording %v", c.name, live, refusal)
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
	path := filepath.Join("..", "..", "..", "testdata", "contracts", "task-recurrence-rules.json")
	if *updateTaskRecurrenceContract {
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

// taskRecurrenceRule names the rule a task's refused recurrence breaks, in
// the words patrolScheduleRules.ts uses for its problem kinds, read from the
// server's own wording (storage.RecurrenceError's). A refusal it does not
// know fails the test: a new rule needs a name here and a matching kind in
// the web port.
func taskRecurrenceRule(t *testing.T, err error) string {
	t.Helper()
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "unknown timezone "):
		// Worded like the task's own zone, but this one is the zone the
		// recurrence's CRON_TZ= prefix names: the form says so, rather than
		// point at its zone picker.
		return "prefix-zone"
	case strings.HasPrefix(msg, "recurrence ") && strings.HasSuffix(msg, " never fires"):
		return "never"
	}
	parse := ""
	if rest, ok := strings.CutPrefix(msg, "invalid recurrence "); ok {
		// invalid recurrence "<recurrence>": <what RecurrenceError says>
		if i := strings.Index(rest, "\": "); i >= 0 {
			parse = rest[i+len("\": "):]
		}
	}
	rules := []struct{ rule, prefix, contains string }{
		{"tz-prefix", "a CRON_TZ= prefix needs ", ""},
		{"fields", "a cron expression has 5 fields ", ""},
		{"range", "the ", " field allows "},
		{"token", "the ", " field has a value the scheduler can't read: "},
		{"descriptor", "it isn't a schedule the server knows; ", ""},
	}
	for _, r := range rules {
		if parse != "" && strings.HasPrefix(parse, r.prefix) && strings.Contains(parse, r.contains) {
			return r.rule
		}
	}
	t.Fatalf("taskRecurrenceRule: no rule for %q", err)
	return ""
}
