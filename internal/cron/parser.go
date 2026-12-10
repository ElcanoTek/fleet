// Copied from github.com/robfig/cron/v3 v3.0.1, parser.go, and modified:
// trimmed to the parser (no job runner), CRON_TZ= without a following
// expression is an error instead of a slice-bounds panic, the predeclared
// min/max names are renamed, and a refused expression is a *ParseError that
// says what was found (its text is upstream's). Copyright (C) 2012 Rob
// Figueiredo; see LICENSE.
// SPDX-License-Identifier: MIT

package cron

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseOption configures a Parser. Most options specify which fields should
// be included, while others enable features. If a field is not included the
// parser will assume a default value. These options do not change the order
// fields are parsed in.
type ParseOption int

// The fields (and features) a Parser accepts.
const (
	Second         ParseOption = 1 << iota // Seconds field, default 0
	SecondOptional                         // Optional seconds field, default 0
	Minute                                 // Minutes field, default 0
	Hour                                   // Hours field, default 0
	Dom                                    // Day of month field, default *
	Month                                  // Month field, default *
	Dow                                    // Day of week field, default *
	DowOptional                            // Optional day of week field, default *
	Descriptor                             // Allow descriptors such as @monthly, @weekly, etc.
)

var places = []ParseOption{
	Second,
	Minute,
	Hour,
	Dom,
	Month,
	Dow,
}

var defaults = []string{
	"0",
	"0",
	"0",
	"*",
	"*",
	"*",
}

// Problem is what a ParseError found wrong with an expression.
type Problem int

// The problems a ParseError names.
const (
	// ProblemEmpty: the expression is empty.
	ProblemEmpty Problem = iota + 1
	// ProblemLocation: a CRON_TZ= or TZ= prefix names a zone that does not
	// load (Text).
	ProblemLocation
	// ProblemNoSchedule: a CRON_TZ= or TZ= prefix with nothing after it
	// (Text is the whole expression).
	ProblemNoSchedule
	// ProblemDescriptor: an @descriptor the parser does not know or accept,
	// or an @every whose duration does not parse (Text).
	ProblemDescriptor
	// ProblemFieldCount: the wrong number of fields. Value is how many
	// there are; Min and Max are the fewest and most the parser accepts.
	ProblemFieldCount
	// ProblemRange: a number outside its field's range. Value is the
	// number; Min and Max are the field's range.
	ProblemRange
	// ProblemValue: a comma-separated part of a field (Text) that cannot be
	// read: not a number or a name, a negative number, a range that runs
	// backwards, a step of zero, or too many hyphens or slashes.
	ProblemValue
)

// ParseError is an expression the parser refuses, with what it found, so a
// caller can say what is wrong in words of its own. Error is upstream's text,
// unchanged: English only, and it can carry the standard library's
// ("strconv.Atoi: …"), so fleet never shows it to a person. The chat-schedule
// store words each Problem as a sentence of its own instead
// (cronParseRefusal in internal/store), and that sentence is what the patrol
// forms translate.
type ParseError struct {
	Problem Problem
	// Field is the field ProblemRange and ProblemValue are in: Second,
	// Minute, Hour, Dom, Month or Dow.
	Field ParseOption
	// Text is the zone, the descriptor, or the part of the field at fault.
	Text string
	// Value, Min and Max: see each Problem.
	Value, Min, Max int

	err error
}

// Error is upstream's text. A ParseError this package did not build (the
// zero value, or a nil pointer) has none, and says only that the expression
// was refused rather than panicking.
func (e *ParseError) Error() string {
	if e == nil || e.err == nil {
		return "invalid cron expression"
	}
	return e.err.Error()
}

// Unwrap is upstream's error, and through it the standard library's
// (*strconv.NumError, time.ParseDuration's) where upstream wrapped one.
func (e *ParseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// Parser is a cron spec parser configured with ParseOptions.
type Parser struct {
	options ParseOption
}

// NewParser creates a Parser with custom options.
//
// It panics if more than one Optional is given, since it would be impossible to
// correctly infer which optional is provided or missing in general.
func NewParser(options ParseOption) Parser {
	optionals := 0
	if options&DowOptional > 0 {
		optionals++
	}
	if options&SecondOptional > 0 {
		optionals++
	}
	if optionals > 1 {
		panic("multiple optionals may not be configured")
	}
	return Parser{options}
}

// Parse returns a new crontab schedule representing the given spec.
// It returns a descriptive error if the spec is not valid.
// It accepts crontab specs and features configured by NewParser.
func (p Parser) Parse(spec string) (Schedule, error) {
	if len(spec) == 0 {
		return nil, &ParseError{Problem: ProblemEmpty, err: errors.New("empty spec string")}
	}

	// Extract timezone if present
	var loc = time.Local
	if strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=") {
		var err error
		i := strings.Index(spec, " ")
		eq := strings.Index(spec, "=")
		if i < 0 {
			// Upstream sliced spec[eq+1:-1] here and panicked.
			return nil, &ParseError{Problem: ProblemNoSchedule, Text: spec, err: fmt.Errorf("expected a schedule after the location: %s", spec)}
		}
		if loc, err = time.LoadLocation(spec[eq+1 : i]); err != nil {
			return nil, &ParseError{Problem: ProblemLocation, Text: spec[eq+1 : i], err: fmt.Errorf("provided bad location %s: %w", spec[eq+1:i], err)}
		}
		spec = strings.TrimSpace(spec[i:])
	}

	// Handle named schedules (descriptors), if configured
	if strings.HasPrefix(spec, "@") {
		if p.options&Descriptor == 0 {
			return nil, &ParseError{Problem: ProblemDescriptor, Text: spec, err: fmt.Errorf("parser does not accept descriptors: %v", spec)}
		}
		return parseDescriptor(spec, loc)
	}

	// Split on whitespace.
	fields := strings.Fields(spec)

	// Validate & fill in any omitted or optional fields
	var err error
	fields, err = normalizeFields(fields, p.options)
	if err != nil {
		return nil, err
	}

	// place indexes places and fields: a refusal says which field it is in.
	field := func(place int, r bounds) uint64 {
		if err != nil {
			return 0
		}
		var bits uint64
		bits, err = getField(fields[place], r)
		var refused *ParseError
		if errors.As(err, &refused) {
			refused.Field = places[place]
		}
		return bits
	}

	var (
		second     = field(0, seconds)
		minute     = field(1, minutes)
		hour       = field(2, hours)
		dayofmonth = field(3, dom)
		month      = field(4, months)
		dayofweek  = field(5, dow)
	)
	if err != nil {
		return nil, err
	}

	return &SpecSchedule{
		Second:   second,
		Minute:   minute,
		Hour:     hour,
		Dom:      dayofmonth,
		Month:    month,
		Dow:      dayofweek,
		Location: loc,
	}, nil
}

// normalizeFields takes a subset set of the time fields and returns the full set
// with defaults (zeroes) populated for unset fields.
//
// As part of performing this function, it also validates that the provided
// fields are compatible with the configured options.
func normalizeFields(fields []string, options ParseOption) ([]string, error) {
	// Validate optionals & add their field to options
	optionals := 0
	if options&SecondOptional > 0 {
		options |= Second
		optionals++
	}
	if options&DowOptional > 0 {
		options |= Dow
		optionals++
	}
	if optionals > 1 {
		return nil, errors.New("multiple optionals may not be configured")
	}

	// Figure out how many fields we need
	most := 0
	for _, place := range places {
		if options&place > 0 {
			most++
		}
	}
	least := most - optionals

	// Validate number of fields
	if count := len(fields); count < least || count > most {
		refused := &ParseError{Problem: ProblemFieldCount, Value: count, Min: least, Max: most}
		if least == most {
			refused.err = fmt.Errorf("expected exactly %d fields, found %d: %s", least, count, fields)
		} else {
			refused.err = fmt.Errorf("expected %d to %d fields, found %d: %s", least, most, count, fields)
		}
		return nil, refused
	}

	// Populate the optional field if not provided
	if least < most && len(fields) == least {
		switch {
		case options&DowOptional > 0:
			fields = append(fields, defaults[5])
		case options&SecondOptional > 0:
			fields = append([]string{defaults[0]}, fields...)
		default:
			return nil, errors.New("unknown optional field")
		}
	}

	// Populate all fields not part of options with their defaults
	n := 0
	expandedFields := make([]string, len(places))
	copy(expandedFields, defaults)
	for i, place := range places {
		if options&place > 0 {
			expandedFields[i] = fields[n]
			n++
		}
	}
	return expandedFields, nil
}

var standardParser = NewParser(
	Minute | Hour | Dom | Month | Dow | Descriptor,
)

// ParseStandard returns a new crontab schedule representing the given
// standardSpec (https://en.wikipedia.org/wiki/Cron). It requires 5 entries
// representing: minute, hour, day of month, month and day of week, in that
// order. It returns a descriptive error if the spec is not valid.
//
// It accepts
//   - Standard crontab specs, e.g. "* * * * ?"
//   - Descriptors, e.g. "@midnight", "@every 1h30m"
//   - A leading "CRON_TZ=<zone> " (or "TZ=<zone> ") naming the schedule's zone
//
// The web patrol forms and the Operations Center's task form port this
// grammar to judge a schedule before it is sent
// (web/src/app/shared/lib/patrolScheduleRules.ts). Syntax added or changed
// here needs a case in internal/store TestPatrolScheduleRulesContract and
// internal/sched/handlers TestTaskRecurrenceRulesContract, and the port
// updated. A new refusal is a *ParseError with a Problem: a new Problem needs
// a rule there too, and words of its own in internal/store's
// cronParseRefusal and internal/sched/storage's RecurrenceError, which the
// browser translates.
func ParseStandard(standardSpec string) (Schedule, error) {
	return standardParser.Parse(standardSpec)
}

// getField returns an Int with the bits set representing all of the times that
// the field represents or error parsing field value.  A "field" is a comma-separated
// list of "ranges".
func getField(field string, r bounds) (uint64, error) {
	var bits uint64
	ranges := strings.FieldsFunc(field, func(r rune) bool { return r == ',' })
	for _, expr := range ranges {
		bit, err := getRange(expr, r)
		if err != nil {
			return bits, err
		}
		bits |= bit
	}
	return bits, nil
}

// getRange returns the bits indicated by the given expression:
//
//	number | number "-" number [ "/" number ]
//
// or error parsing range.
func getRange(expr string, r bounds) (uint64, error) {
	var (
		start, end, step uint
		rangeAndStep     = strings.Split(expr, "/")
		lowAndHigh       = strings.Split(rangeAndStep[0], "-")
		singleDigit      = len(lowAndHigh) == 1
		err              error
	)

	var extra uint64
	if lowAndHigh[0] == "*" || lowAndHigh[0] == "?" {
		start = r.min
		end = r.max
		extra = starBit
	} else {
		start, err = parseIntOrName(lowAndHigh[0], r.names)
		if err != nil {
			return 0, unreadable(expr, err)
		}
		switch len(lowAndHigh) {
		case 1:
			end = start
		case 2:
			end, err = parseIntOrName(lowAndHigh[1], r.names)
			if err != nil {
				return 0, unreadable(expr, err)
			}
		default:
			return 0, unreadable(expr, fmt.Errorf("too many hyphens: %s", expr))
		}
	}

	switch len(rangeAndStep) {
	case 1:
		step = 1
	case 2:
		step, err = mustParseInt(rangeAndStep[1])
		if err != nil {
			return 0, unreadable(expr, err)
		}

		// Special handling: "N/step" means "N-max/step".
		if singleDigit {
			end = r.max
		}
		if step > 1 {
			extra = 0
		}
	default:
		return 0, unreadable(expr, fmt.Errorf("too many slashes: %s", expr))
	}

	if start < r.min {
		return 0, outOfRange(start, r, fmt.Errorf("beginning of range (%d) below minimum (%d): %s", start, r.min, expr))
	}
	if end > r.max {
		return 0, outOfRange(end, r, fmt.Errorf("end of range (%d) above maximum (%d): %s", end, r.max, expr))
	}
	if start > end {
		return 0, unreadable(expr, fmt.Errorf("beginning of range (%d) beyond end of range (%d): %s", start, end, expr))
	}
	if step == 0 {
		return 0, unreadable(expr, fmt.Errorf("step of range should be a positive number: %s", expr))
	}

	return getBits(start, end, step) | extra, nil
}

// unreadable is a part of a field the parser cannot read (getRange's expr).
// Parse sets the field.
func unreadable(expr string, err error) *ParseError {
	return &ParseError{Problem: ProblemValue, Text: expr, err: err}
}

// outOfRange is a number outside its field's range. Parse sets the field.
func outOfRange(value uint, r bounds, err error) *ParseError {
	return &ParseError{Problem: ProblemRange, Value: int(value), Min: int(r.min), Max: int(r.max), err: err}
}

// parseIntOrName returns the (possibly-named) integer contained in expr.
func parseIntOrName(expr string, names map[string]uint) (uint, error) {
	if names != nil {
		if namedInt, ok := names[strings.ToLower(expr)]; ok {
			return namedInt, nil
		}
	}
	return mustParseInt(expr)
}

// mustParseInt parses the given expression as an int or returns an error.
func mustParseInt(expr string) (uint, error) {
	num, err := strconv.Atoi(expr)
	if err != nil {
		return 0, fmt.Errorf("failed to parse int from %s: %w", expr, err)
	}
	if num < 0 {
		return 0, fmt.Errorf("negative number (%d) not allowed: %s", num, expr)
	}

	return uint(num), nil
}

// getBits sets all bits in the range [lo, hi], modulo the given step size.
func getBits(lo, hi, step uint) uint64 {
	var bits uint64

	// If step is 1, use shifts.
	if step == 1 {
		return ^(math.MaxUint64 << (hi + 1)) & (math.MaxUint64 << lo)
	}

	// Else, use a simple loop.
	for i := lo; i <= hi; i += step {
		bits |= 1 << i
	}
	return bits
}

// all returns all bits within the given bounds.  (plus the star bit)
func all(r bounds) uint64 {
	return getBits(r.min, r.max, 1) | starBit
}

// parseDescriptor returns a predefined schedule for the expression, or error if none matches.
func parseDescriptor(descriptor string, loc *time.Location) (Schedule, error) {
	switch descriptor {
	case "@yearly", "@annually":
		return &SpecSchedule{
			Second:   1 << seconds.min,
			Minute:   1 << minutes.min,
			Hour:     1 << hours.min,
			Dom:      1 << dom.min,
			Month:    1 << months.min,
			Dow:      all(dow),
			Location: loc,
		}, nil

	case "@monthly":
		return &SpecSchedule{
			Second:   1 << seconds.min,
			Minute:   1 << minutes.min,
			Hour:     1 << hours.min,
			Dom:      1 << dom.min,
			Month:    all(months),
			Dow:      all(dow),
			Location: loc,
		}, nil

	case "@weekly":
		return &SpecSchedule{
			Second:   1 << seconds.min,
			Minute:   1 << minutes.min,
			Hour:     1 << hours.min,
			Dom:      all(dom),
			Month:    all(months),
			Dow:      1 << dow.min,
			Location: loc,
		}, nil

	case "@daily", "@midnight":
		return &SpecSchedule{
			Second:   1 << seconds.min,
			Minute:   1 << minutes.min,
			Hour:     1 << hours.min,
			Dom:      all(dom),
			Month:    all(months),
			Dow:      all(dow),
			Location: loc,
		}, nil

	case "@hourly":
		return &SpecSchedule{
			Second:   1 << seconds.min,
			Minute:   1 << minutes.min,
			Hour:     all(hours),
			Dom:      all(dom),
			Month:    all(months),
			Dow:      all(dow),
			Location: loc,
		}, nil
	}

	const every = "@every "
	if strings.HasPrefix(descriptor, every) {
		duration, err := time.ParseDuration(descriptor[len(every):])
		if err != nil {
			return nil, &ParseError{Problem: ProblemDescriptor, Text: descriptor, err: fmt.Errorf("failed to parse duration %s: %w", descriptor, err)}
		}
		return Every(duration), nil
	}

	return nil, &ParseError{Problem: ProblemDescriptor, Text: descriptor, err: fmt.Errorf("unrecognized descriptor: %s", descriptor)}
}
