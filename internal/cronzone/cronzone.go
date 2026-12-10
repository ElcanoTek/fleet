// Package cronzone says which time zone a stored cron schedule fires in, and
// whether that zone has to be named beside it when the schedule is told to a
// person or a model.
//
// A task's or a patrol's cron is read in its own zone ("0 9 * * *" saved in
// America/Sao_Paulo fires at 09:00 there), unless it starts with an inline
// "CRON_TZ=<zone> " or "TZ=<zone> " prefix, which internal/cron evaluates
// instead. Several places name that zone (the chat schedule_task card's
// confirmation, the model's staging note, the manage_tasks report, the
// terminal client, `fleet sched task list`, the Discuss-this-run digest); they
// read the prefix here, with internal/cron's own semantics, rather than each
// with a prefix check of its own. The browser's twin is cronInZone and
// cadenceZone in web/src/app/shared/lib/cadenceZone.ts; the two answer the
// same cases (cronzone_test.go mirrors cadenceZone.test.ts).
package cronzone

import (
	"regexp"
	"strings"
)

// FiresIn splits spec into the zone it fires in and the schedule after any
// inline prefix, given zone, the zone the schedule is read in (its task's or
// patrol's own). fromPrefix reports whether a prefix decided the zone.
//
// It reads the prefix as internal/cron.Parse does: a prefix naming "Local"
// names no zone (Parse's time.Local means "the zone Next is called in", so
// the schedule fires in zone), and an empty one is UTC. A prefix with no
// schedule after it is no prefix (Parse refuses such a spec; it is returned
// as written). Whether the named zone loads is not checked: the create and
// edit paths refuse one that does not.
func FiresIn(spec, zone string) (fires, schedule string, fromPrefix bool) {
	spec = strings.TrimSpace(spec)
	if !strings.HasPrefix(spec, "CRON_TZ=") && !strings.HasPrefix(spec, "TZ=") {
		return zone, spec, false
	}
	space := strings.Index(spec, " ")
	if space < 0 {
		return zone, spec, false
	}
	named := spec[strings.Index(spec, "=")+1 : space]
	schedule = strings.TrimSpace(spec[space:])
	switch named {
	case "Local":
		return zone, schedule, false
	case "":
		return "UTC", schedule, true
	}
	return named, schedule, true
}

// zoneFreeDescriptor matches the descriptors that are intervals: @hourly and
// @every <duration> (internal/cron). Every other descriptor fires at
// midnight in the schedule's zone.
var zoneFreeDescriptor = regexp.MustCompile(`(?i)^@(hourly|every\s)`)

var (
	everyN = regexp.MustCompile(`^(\*|\*/\d+)$`)
	zeroOr = regexp.MustCompile(`^(\*|0)$`)
)

// NeedsZone reports whether schedule (no inline prefix) names a clock time,
// so a zone has to be named beside it for it to mean anything. An interval
// written the way the presets and the schedule builder write it, every N
// minutes ("*/15 * * * *") or every N hours ("0 */2 * * *"), reads the same
// in every zone and needs none; so do @hourly and @every. Any other schedule
// needs one, including an interval written another way ("0,30 * * * *") or
// one with a restricted field ("*/15 9-17 * * *"): naming a zone that was not
// needed is the safe direction.
func NeedsZone(schedule string) bool {
	c := strings.TrimSpace(schedule)
	if c == "" {
		return false
	}
	if strings.HasPrefix(c, "@") {
		return !zoneFreeDescriptor.MatchString(c)
	}
	f := strings.Fields(c)
	if len(f) != 5 {
		return true
	}
	allWild := func(xs []string) bool {
		for _, x := range xs {
			if x != "*" {
				return false
			}
		}
		return true
	}
	interval := (everyN.MatchString(f[0]) && allWild(f[1:])) ||
		(zeroOr.MatchString(f[0]) && everyN.MatchString(f[1]) && allWild(f[2:]))
	return !interval
}

// Named is the zone to name beside spec when a sentence tells when it runs:
// zone (the schedule's own), or "" when there is none to name — an interval
// (NeedsZone), or a spec whose inline prefix names its own zone, which is
// shown as written.
func Named(spec, zone string) string {
	_, schedule, fromPrefix := FiresIn(spec, zone)
	if fromPrefix || !NeedsZone(schedule) {
		return ""
	}
	return strings.TrimSpace(zone)
}
