import { getLanguage } from "@/app/lib/i18n";

// Timezone helpers for the task form's Repeat schedule. A recurring task's cron
// expression fires at the wall-clock time in the task's own IANA zone
// (models.TaskCreate.Timezone); a create request that names none falls back to
// the server's FLEET_DEFAULT_TIMEZONE, then UTC. The form therefore always
// sends an explicit zone — the browser's by default — so "8:00 AM" means 8:00
// AM where the author is, and names that zone rather than saying "local time".

// browserTimeZone is the viewer's IANA zone (e.g. "America/New_York"), or
// "UTC" when the runtime cannot resolve one.
export function browserTimeZone(): string {
  try {
    // machine-format: reads the browser's zone only; nothing is formatted.
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (zone) return zone;
  } catch {
    // Fall through: an Intl without zone support behaves like UTC.
  }
  return "UTC";
}

type TemporalZones = { ZonedDateTime: new (epochNanoseconds: bigint, timeZone: string) => { timeZoneId: string } };

// isValidTimeZone reports whether `zone` is an IANA zone name the runtime
// knows, spelled exactly as the zone database spells it. The servers load
// zones with Go's time.LoadLocation, which reads a zone file by name: it
// refuses "america/new_york" and offsets such as "+05:00", both of which
// Intl accepts. Temporal keeps a name as written (case-normalized, aliases
// such as US/Eastern kept), so the exact spelling is checked there. Without
// Temporal, Intl names the zone's canonical form instead; a name that only
// differs from it in letter case is refused, and an alias is taken on trust.
export function isValidTimeZone(zone: string): boolean {
  if (!zone.trim()) return false;
  if (/^[+\-−]/.test(zone)) return false;
  const temporal = (globalThis as unknown as { Temporal?: TemporalZones }).Temporal;
  if (temporal?.ZonedDateTime) {
    try {
      return new temporal.ZonedDateTime(0n, zone).timeZoneId === zone;
    } catch {
      return false;
    }
  }
  try {
    // machine-format: reads the zone's name back; nothing is shown.
    const resolved = new Intl.DateTimeFormat("en-US", { timeZone: zone }).resolvedOptions().timeZone;
    return resolved === zone || resolved.toLowerCase() !== zone.toLowerCase();
  } catch {
    return false;
  }
}

// canonicalTimeZone resolves an alias to the runtime's canonical name
// ("US/Eastern" → "America/New_York"), or returns the input unchanged when the
// runtime doesn't know it.
// Cached: the picker compares every zone it lists, and each lookup would
// otherwise construct an Intl.DateTimeFormat.
const canonicalZones = new Map<string, string>();

export function canonicalTimeZone(zone: string): string {
  let canonical = canonicalZones.get(zone);
  if (canonical === undefined) {
    try {
      // machine-format: reads the zone's name back; nothing is shown.
      canonical = new Intl.DateTimeFormat("en-US", { timeZone: zone }).resolvedOptions().timeZone || zone;
    } catch {
      canonical = zone;
    }
    canonicalZones.set(zone, canonical);
  }
  return canonical;
}

// sameTimeZone reports whether two zone names are the same zone, aliases
// included — the backend preserves whatever IANA name a task was saved with.
export function sameTimeZone(a: string, b: string): boolean {
  return a === b || canonicalTimeZone(a) === canonicalTimeZone(b);
}

// timeZoneOptions lists the zones the picker offers: every zone the runtime
// knows, with UTC and any `include` entries (the browser's zone, an edited
// task's stored zone) guaranteed present even on a runtime that can't
// enumerate — so the current value is always selectable.
export function timeZoneOptions(...include: string[]): string[] {
  let zones: string[] = [];
  try {
    const supported = (Intl as { supportedValuesOf?: (key: string) => string[] }).supportedValuesOf;
    if (supported) zones = supported("timeZone");
  } catch {
    zones = [];
  }
  const all = new Set<string>(zones);
  for (const zone of ["UTC", ...include]) {
    if (zone && zone.trim()) all.add(zone);
  }
  return [...all].sort((a, b) => {
    // UTC first, then alphabetical: it is the one zone every operator reaches for.
    if (a === "UTC") return -1;
    if (b === "UTC") return 1;
    return a.localeCompare(b);
  });
}

// timeZoneAbbreviation is the short name the zone uses at `at`, as the
// interface language writes it (New York's "EDT" in English is "GMT-4" in
// Spanish and Portuguese, and São Paulo's "GMT-3" is "BRT" in Portuguese),
// or "" when the runtime can't format it.
export function timeZoneAbbreviation(zone: string, at: Date = new Date()): string {
  try {
    const part = new Intl.DateTimeFormat(getLanguage(), { timeZone: zone, timeZoneName: "short" })
      .formatToParts(at)
      .find((p) => p.type === "timeZoneName");
    return part?.value ?? "";
  } catch {
    return "";
  }
}

// formatTimeZoneLabel renders a zone for the schedule echo: the IANA name plus
// its current abbreviation when that adds information ("America/New_York (EDT)",
// but plain "UTC"). An offset's sign is a minus sign (U+2212), not a hyphen:
// a line may break after a hyphen, which left "(GMT-" and "5)" on two lines
// at 390 px.
export function formatTimeZoneLabel(zone: string, at: Date = new Date()): string {
  const abbr = timeZoneAbbreviation(zone, at);
  if (!abbr || abbr === zone) return zone;
  return `${zone} (${abbr.replaceAll("-", "\u2212")})`;
}
