package storage

import (
	"errors"
	"fmt"

	"github.com/ElcanoTek/fleet/internal/cron"
)

// RecurrenceError is the message for a recurrence NextRun refused: one that
// never fires, or one internal/cron does not parse. Every path that creates
// or edits a task's recurrence answers with it: the task API's create and
// edit (internal/sched/handlers), EnqueueTask (the chat schedule_task
// approval, with the card's own cron edit, and the create_task tool), and a
// manage_tasks schedule change. A parse refusal says what is wrong, in the
// sentences the patrol forms and the chat-schedule store use
// (cronParseRefusal in internal/store): "recurrence must be a standard
// 5-field cron expression" was the answer to every one, including a 5-field
// expression with minute 61, and it is English the person's language never
// reached. The parser's own text is never sent: it is English only and can
// carry the standard library's.
//
// The Operations Center's task form checks the same rules first
// (checkTaskRecurrence in web/src/app/shared/lib/patrolScheduleRules.ts), so
// these reach a person there only when the browser's zone data differ from
// the server's, or through the API. testdata/contracts/task-recurrence-rules.json
// records them (TestTaskRecurrenceRulesContract in internal/sched/handlers),
// and every one is in the browser's error catalog with Spanish and
// Portuguese (scripts' verbatimSources names this file).
func RecurrenceError(recurrence string, err error) error {
	if errors.Is(err, ErrRecurrenceNeverFires) {
		return fmt.Errorf("recurrence %q never fires", recurrence)
	}
	var refused *cron.ParseError
	if !errors.As(err, &refused) {
		return fmt.Errorf("recurrence must be a standard 5-field cron expression")
	}
	switch refused.Problem {
	case cron.ProblemLocation:
		// A CRON_TZ= prefix: its zone, not the task's, is the one that
		// does not load. Named the way the task's own zone is.
		return fmt.Errorf("unknown timezone %q: must be a valid IANA timezone name (e.g. America/New_York)", refused.Text)
	case cron.ProblemNoSchedule:
		return fmt.Errorf("invalid recurrence %q: a CRON_TZ= prefix needs a zone name and then the schedule", recurrence)
	case cron.ProblemDescriptor:
		return fmt.Errorf("invalid recurrence %q: it isn't a schedule the server knows; use 5 fields, or @hourly, @daily, @weekly, @monthly, @yearly, or @every with a duration such as @every 30m", recurrence)
	case cron.ProblemFieldCount:
		// A sixth (seconds) field lands here: the server's cron has none.
		return fmt.Errorf("invalid recurrence %q: a cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has %d", recurrence, refused.Value)
	case cron.ProblemRange:
		if refusal := recurrenceRangeRefusal(recurrence, refused); refusal != nil {
			return refusal
		}
	case cron.ProblemValue:
		if refusal := recurrenceValueRefusal(recurrence, refused); refusal != nil {
			return refusal
		}
	default: // ProblemEmpty: a blank recurrence is no recurrence, never parsed.
	}
	return fmt.Errorf("recurrence must be a standard 5-field cron expression")
}

// recurrenceRangeRefusal words a number outside its field's range, or nil
// for a field a 5-field expression does not have.
func recurrenceRangeRefusal(recurrence string, refused *cron.ParseError) error {
	switch refused.Field {
	case cron.Minute:
		return fmt.Errorf("invalid recurrence %q: the minute field allows %d to %d; %d is out of range", recurrence, refused.Min, refused.Max, refused.Value)
	case cron.Hour:
		return fmt.Errorf("invalid recurrence %q: the hour field allows %d to %d; %d is out of range", recurrence, refused.Min, refused.Max, refused.Value)
	case cron.Dom:
		return fmt.Errorf("invalid recurrence %q: the day-of-month field allows %d to %d; %d is out of range", recurrence, refused.Min, refused.Max, refused.Value)
	case cron.Month:
		return fmt.Errorf("invalid recurrence %q: the month field allows %d to %d; %d is out of range", recurrence, refused.Min, refused.Max, refused.Value)
	case cron.Dow:
		return fmt.Errorf("invalid recurrence %q: the day-of-week field allows %d to %d; %d is out of range", recurrence, refused.Min, refused.Max, refused.Value)
	default: // seconds: a 5-field expression has none
		return nil
	}
}

// recurrenceValueRefusal words a part of a field the parser cannot read, or
// nil for a field a 5-field expression does not have.
func recurrenceValueRefusal(recurrence string, refused *cron.ParseError) error {
	switch refused.Field {
	case cron.Minute:
		return fmt.Errorf("invalid recurrence %q: the minute field has a value the scheduler can't read: %q", recurrence, refused.Text)
	case cron.Hour:
		return fmt.Errorf("invalid recurrence %q: the hour field has a value the scheduler can't read: %q", recurrence, refused.Text)
	case cron.Dom:
		return fmt.Errorf("invalid recurrence %q: the day-of-month field has a value the scheduler can't read: %q", recurrence, refused.Text)
	case cron.Month:
		return fmt.Errorf("invalid recurrence %q: the month field has a value the scheduler can't read: %q", recurrence, refused.Text)
	case cron.Dow:
		return fmt.Errorf("invalid recurrence %q: the day-of-week field has a value the scheduler can't read: %q", recurrence, refused.Text)
	default: // seconds: a 5-field expression has none
		return nil
	}
}
