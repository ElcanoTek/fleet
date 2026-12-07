import { t as tr } from "@/app/lib/i18n";

// How long until a moment, in the units a person reads at a glance: the one
// place that decides them, so every countdown in the chat reads the same way
// (QA #2102). The approval cards counted in minutes past the hour ("1439:28"
// for a card that waits a day), and the Patrols page said "in 8h" where the
// chat's Patrol bar said "in 7h 53m" for the same patrol.
//
// It floors, so it never says more time is left than there is: 7h 53m 40s is
// "7h 53m", never "8h". Two units at most, the larger first; a second unit
// of zero is left out ("7h", not "7h 0m").

type Span = { unit: "s" | "m" | "h" | "d"; big: number; small: number };

function span(totalSeconds: number): Span {
  const s = Math.max(0, Math.floor(totalSeconds));
  if (s < 60) return { unit: "s", big: s, small: 0 };
  const mins = Math.floor(s / 60);
  if (mins < 60) return { unit: "m", big: mins, small: 0 };
  const hours = Math.floor(mins / 60);
  if (hours < 24) return { unit: "h", big: hours, small: mins % 60 };
  return { unit: "d", big: Math.floor(hours / 24), small: hours % 24 };
}

/** "45s", "12m", "7h 53m", "7h", "2d 3h", "2d": a span of seconds. */
export function formatTimeLeft(totalSeconds: number): string {
  const { unit, big, small } = span(totalSeconds);
  switch (unit) {
    case "s":
      return tr("{0}s", [big]);
    case "m":
      return tr("{0}m", [big]);
    case "h":
      return small > 0 ? tr("{0}h {1}m", [big, small]) : tr("{0}h", [big]);
    default:
      return small > 0 ? tr("{0}d {1}h", [big, small]) : tr("{0}d", [big]);
  }
}

/**
 * "in 45s", "in 7h 53m", "in 2d 3h": the same span as a countdown. Each form
 * is a whole phrase, so a language can put its words where it needs them
 * (Portuguese reads "daqui a 7 h 53 min").
 */
export function formatTimeLeftIn(totalSeconds: number): string {
  const { unit, big, small } = span(totalSeconds);
  switch (unit) {
    case "s":
      return tr("in {0}s", [big]);
    case "m":
      return tr("in {0}m", [big]);
    case "h":
      return small > 0 ? tr("in {0}h {1}m", [big, small]) : tr("in {0}h", [big]);
    default:
      return small > 0 ? tr("in {0}d {1}h", [big, small]) : tr("in {0}d", [big]);
  }
}

/**
 * A schedule's countdown to its next run (unix seconds): "in 7h 53m", "due
 * now" once the time has come, "" when there is no next run. The chat's
 * Patrol bar, its clock and the Patrols page all show this one.
 */
export function formatCountdown(nextRunAt: number, nowSec: number): string {
  if (!nextRunAt || nextRunAt <= 0) return "";
  const diff = nextRunAt - nowSec;
  if (diff <= 0) return tr("due now");
  return formatTimeLeftIn(diff);
}
