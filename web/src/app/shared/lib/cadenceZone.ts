// A patrol's schedule is read in its own time zone: "0 10 * * *" in
// Europe/Prague fires at 10:00 there, which is 04:00 in New York. So a
// cadence that names a clock time ("Daily at 10:00") names the zone too,
// everywhere a patrol's schedule is shown: the Patrol bar, the Patrols &
// timers list, the Patrols page, the toast after one starts, Settings →
// Personas. A background task's repeat follows the same rule wherever it is
// shown: the Background tasks board (the Schedule column, the phone card and
// the task summary), its Upcoming tab, and the Analytics outlier table;
// cronInZone below finds the zone a task really fires in. The zone is named
// also when it is the viewer's own (the Patrols
// page always did, and a patrol is shared and outlives a trip): "only when it
// differs" would make the same patrol read differently to two people.
//
// An interval written the way the presets and the schedule builder write it,
// every N minutes ("*/15 * * * *") or every N hours ("0 */2 * * *"), reads
// the same in every zone and names none; so do the server's @hourly and
// @every descriptors. Any other cron names the zone, including an interval
// written another way ("0,30 * * * *", "0 0-23/2 * * *"): naming a zone that
// was not needed is the safe direction. An interval with a restricted field
// ("*/15 9-17 * * *", "0 */2 * * 1-5") is read in the patrol's zone and must
// name it.

/**
 * cadenceZone is the zone to name beside a schedule's cadence: `timezone`
 * unless the cron is one of the zone-free interval forms above, and "" when
 * there is no cron or no zone to name.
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

/**
 * cronInZone splits a schedule into the cron it repeats on and the zone the
 * scheduler really fires it in. That is `timezone`, the task's own zone:
 * the zone it was saved with (the server fills one in at create when the
 * request names none, so every task has one), unless the cron starts with an
 * inline "CRON_TZ=<zone> " or "TZ=<zone> ": internal/cron evaluates such a
 * cron in the prefix's zone whatever the task's own is. A patrol never keeps
 * the prefix (the chat schedule store moves it into the patrol's zone), but a
 * task created through the API or the CLI can. The parser reads a prefix
 * naming "Local" as no prefix, and an empty one as UTC.
 */
export function cronInZone(cron: string | undefined, timezone: string | undefined): { cron: string; timezone: string } {
  const spec = (cron ?? "").trim();
  const tz = (timezone ?? "").trim();
  const m = /^(?:CRON_)?TZ=([^ ]*) +(.+)$/.exec(spec);
  if (!m) return { cron: spec, timezone: tz };
  return { cron: m[2].trim(), timezone: m[1] === "Local" ? tz : m[1] || "UTC" };
}

/** withCadenceZone appends the zone a cadence must name: "Daily at 10:00 · Europe/Prague". */
export function withCadenceZone(cadence: string, cron: string | undefined, timezone: string | undefined): string {
  const zone = cadenceZone(cron, timezone);
  return zone && cadence ? `${cadence} · ${zone}` : cadence;
}
