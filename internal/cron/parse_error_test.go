package cron

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

// A refused expression says what the parser found, so a caller can word it
// (internal/store's cronParseRefusal, which the browser translates). Its text
// stays upstream's, and the standard library's error stays reachable.
func TestParseErrorSaysWhatWasFound(t *testing.T) {
	cases := []struct {
		spec  string
		want  ParseError
		text  string
		inner any
	}{
		{"", ParseError{Problem: ProblemEmpty}, "empty spec string", nil},
		{"61 * * * *", ParseError{Problem: ProblemRange, Field: Minute, Value: 61, Min: 0, Max: 59}, "end of range (61) above maximum (59): 61", nil},
		{"0 24 * * *", ParseError{Problem: ProblemRange, Field: Hour, Value: 24, Min: 0, Max: 23}, "end of range (24) above maximum (23): 24", nil},
		{"0 9 0 * *", ParseError{Problem: ProblemRange, Field: Dom, Value: 0, Min: 1, Max: 31}, "beginning of range (0) below minimum (1): 0", nil},
		{"0 9 * 1-13 *", ParseError{Problem: ProblemRange, Field: Month, Value: 13, Min: 1, Max: 12}, "end of range (13) above maximum (12): 1-13", nil},
		{"0 9 * * 7", ParseError{Problem: ProblemRange, Field: Dow, Value: 7, Min: 0, Max: 6}, "end of range (7) above maximum (6): 7", nil},
		{"0 9 * * 1,FOO", ParseError{Problem: ProblemValue, Field: Dow, Text: "FOO"}, `failed to parse int from FOO: strconv.Atoi: parsing "FOO": invalid syntax`, new(*strconv.NumError)},
		{"2-x * * * *", ParseError{Problem: ProblemValue, Field: Minute, Text: "2-x"}, `failed to parse int from x: strconv.Atoi: parsing "x": invalid syntax`, new(*strconv.NumError)},
		{"5-1 * * * *", ParseError{Problem: ProblemValue, Field: Minute, Text: "5-1"}, "beginning of range (5) beyond end of range (1): 5-1", nil},
		{"0 */0 * * *", ParseError{Problem: ProblemValue, Field: Hour, Text: "*/0"}, "step of range should be a positive number: */0", nil},
		{"*/-5 * * * *", ParseError{Problem: ProblemValue, Field: Minute, Text: "*/-5"}, "negative number (-5) not allowed: -5", nil},
		{"1-2-3 * * * *", ParseError{Problem: ProblemValue, Field: Minute, Text: "1-2-3"}, "too many hyphens: 1-2-3", nil},
		{"0 9 */5/2 * *", ParseError{Problem: ProblemValue, Field: Dom, Text: "*/5/2"}, "too many slashes: */5/2", nil},
		{"0 9 * *", ParseError{Problem: ProblemFieldCount, Value: 4, Min: 5, Max: 5}, "expected exactly 5 fields, found 4: [0 9 * *]", nil},
		{"@reboot", ParseError{Problem: ProblemDescriptor, Text: "@reboot"}, "unrecognized descriptor: @reboot", nil},
		{"@every 5", ParseError{Problem: ProblemDescriptor, Text: "@every 5"}, `failed to parse duration @every 5: time: missing unit in duration "5"`, nil},
		{"TZ=Mars/Olympus 0 9 * * *", ParseError{Problem: ProblemLocation, Text: "Mars/Olympus"}, "provided bad location Mars/Olympus: unknown time zone Mars/Olympus", nil},
		{"CRON_TZ=UTC", ParseError{Problem: ProblemNoSchedule, Text: "CRON_TZ=UTC"}, "expected a schedule after the location: CRON_TZ=UTC", nil},
	}
	for _, c := range cases {
		_, err := ParseStandard(c.spec)
		var got *ParseError
		if !errors.As(err, &got) {
			t.Errorf("ParseStandard(%q) = %v, want a *ParseError", c.spec, err)
			continue
		}
		if got.Problem != c.want.Problem || got.Field != c.want.Field || got.Text != c.want.Text ||
			got.Value != c.want.Value || got.Min != c.want.Min || got.Max != c.want.Max {
			t.Errorf("ParseStandard(%q) found %+v, want %+v", c.spec, *got, c.want)
		}
		if err.Error() != c.text {
			t.Errorf("ParseStandard(%q) says %q, want upstream's %q", c.spec, err, c.text)
		}
		if c.inner != nil && !errors.As(err, c.inner) {
			t.Errorf("ParseStandard(%q) = %v, which no longer wraps %T", c.spec, err, c.inner)
		}
	}
}

// A seconds field says so too (a parser that has one).
func TestParseErrorNamesTheSecondsField(t *testing.T) {
	_, err := secondParser.Parse("60 0 9 * * *")
	var got *ParseError
	if !errors.As(err, &got) || got.Problem != ProblemRange || got.Field != Second || got.Value != 60 {
		t.Fatalf("Parse(60 0 9 * * *) = %#v, want the seconds field out of range", err)
	}
	// A schedule that parses is no error at all.
	if _, err := ParseStandard("CRON_TZ=UTC 0 9 * * 1-5"); err != nil {
		t.Fatal(err)
	}
	if s, err := ParseStandard("@every 90s"); err != nil || s.(ConstantDelaySchedule).Delay != 90*time.Second {
		t.Fatalf("@every 90s = %v, %v", s, err)
	}
}

// A ParseError built outside this package carries no upstream error: it still
// says something, and unwraps to nothing, instead of panicking.
func TestParseErrorWithoutUpstreamText(t *testing.T) {
	for _, err := range []*ParseError{{}, {Problem: ProblemRange, Field: Minute, Value: 61, Min: 0, Max: 59}, nil} {
		if got := err.Error(); got != "invalid cron expression" {
			t.Errorf("%#v.Error() = %q, want %q", err, got, "invalid cron expression")
		}
		if got := err.Unwrap(); got != nil {
			t.Errorf("%#v.Unwrap() = %v, want nil", err, got)
		}
	}
	var wrapped error = &ParseError{Problem: ProblemEmpty}
	if got := errors.Unwrap(wrapped); got != nil {
		t.Errorf("errors.Unwrap(zero ParseError) = %v, want nil", got)
	}
}
