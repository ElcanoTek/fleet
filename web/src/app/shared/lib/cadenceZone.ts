import { formatCompactCronCadence } from "./patrolSchedule";

// A patrol's schedule is read in its own time zone: "0 10 * * *" in
// Europe/Prague fires at 10:00 there, which is 04:00 in New York. So a
// cadence that names a clock time ("Daily at 10:00") names the zone too,
// everywhere a patrol's schedule is shown: the Patrol bar, the Patrols &
// timers list, the Patrols page, the toast after one starts, Settings →
// Personas. The zone is named also when it is the viewer's own (the Patrols
// page always did, and a patrol is shared and outlives a trip): "only when it
// differs" would make the same patrol read differently to two people.
//
// An interval ("Every 2h", "Every 15m") reads the same in every zone, so it
// names none, but only when nothing else in it is tied to the clock:
// "*/15 9-17 * * *" and "0 */2 * * 1-5" are read in the patrol's zone and
// name it.

/**
 * cadenceZone is the zone to name beside a schedule's cadence: `timezone`
 * when the cron fires at a clock time, "" for an interval that reads the same
 * everywhere, and "" when there is no cron or no zone to name.
 */
export function cadenceZone(cron: string | undefined, timezone: string | undefined): string {
  const tz = (timezone ?? "").trim();
  const c = (cron ?? "").trim();
  if (!tz || !c) return "";
  // The server's descriptors (internal/cron): @hourly and @every <duration>
  // are intervals; @daily, @midnight, @weekly, @monthly and @yearly fire at
  // midnight in the schedule's zone.
  if (c.startsWith("@")) return /^@(hourly|every\s)/i.test(c) ? "" : tz;
  const f = c.split(/\s+/);
  const allWild = (xs: string[]) => xs.every((x) => x === "*");
  const interval =
    f.length === 5 &&
    ((/^(\*|\*\/\d+)$/.test(f[0]) && allWild(f.slice(1))) ||
      (/^(\*|0)$/.test(f[0]) && /^(\*|\*\/\d+)$/.test(f[1]) && allWild(f.slice(2))));
  return interval ? "" : tz;
}

/** withCadenceZone appends the zone a cadence must name: "Daily at 10:00 · Europe/Prague". */
export function withCadenceZone(cadence: string, cron: string | undefined, timezone: string | undefined): string {
  const zone = cadenceZone(cron, timezone);
  return zone && cadence ? `${cadence} · ${zone}` : cadence;
}

/**
 * cadenceWithZone names a patrol's rhythm in the compact form the Patrols
 * page uses, with its zone when it fires at a clock time
 * ("Weekdays 08:00 · America/New_York", but "Every 2h").
 */
export function cadenceWithZone(cron: string, timezone: string): string {
  return withCadenceZone(formatCompactCronCadence(cron), cron, timezone);
}
