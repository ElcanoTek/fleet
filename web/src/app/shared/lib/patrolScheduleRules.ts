import { t as tr } from "@/app/lib/i18n";
import { nextZonedMatch, type CronSchedule } from "./cronNext";
import { isValidTimeZone } from "./timezones";

// The rules the chat-schedule store applies before it arms a recurring patrol
// (internal/store/chat_schedules.go validateAndComputeNextCron), checked in
// the browser so a form can say what is wrong before anything is created.
// The Launchpad, Settings → Personas and the Patrols page all create the chat
// first and arm the patrol second, so a schedule the server refuses used to
// leave a chat behind and show the server's English.
//
// This is a port, step for step, not a look-alike: the same order of checks,
// internal/cron's grammar (ParseStandard: field ranges, month and weekday
// names, `?`, descriptors, @every with a Go duration, a CRON_TZ= prefix) and
// the same cadence test. The store does not measure the gap between runs in
// the abstract: from `now` it takes the next firing and the 48 after it, in
// the patrol's zone, and refuses the schedule if any two consecutive ones are
// closer than store.MinChatPatrolCronInterval. A daylight-saving change in
// that window counts (01:58 then 01:00 again is two minutes apart), and a
// short gap further out does not. So the verdict is computed the same way,
// from the browser's clock. testdata/contracts/patrol-schedule-rules.json
// holds the server's verdicts for a set of schedules (recorded by
// internal/store TestPatrolScheduleRulesContract); patrolScheduleRules
// .contract.test.ts requires this module to agree with every one.
//
// Honest scope: zones are judged with the browser's zone database (Intl and
// Temporal, from the browser's ICU), the server with the host's tzdata, and
// the two are often different releases. That cuts both ways:
// - The form can pass a schedule the server refuses: a zone the host lacks,
//   or a daylight-saving rule the host has and the browser does not that puts
//   two runs closer than the floor. The server's refusal then arrives after
//   the chat is made, as before, but translated (backend-messages.json).
// - The form can block a schedule the server would accept: a zone missing
//   from an older browser, or the other way round on a DST rule.
// For example, checked from 2027-03-08, `0,58 1,3 * * *` in Africa/Casablanca
// is refused by a host with tzdata 2026a and accepted by Node 26 (ICU with tz
// 2026c), which place Morocco's next clock change differently. Nothing here
// can tell; a server pre-flight (asking the server for its verdict) would,
// and is not built (docs/CHAT-PATROLS.md).
//
// The Operations Center's task form uses the same port for a background
// task's recurrence (checkTaskRecurrence, below): the task server reads the
// same grammar, with no floor between runs and the CRON_TZ= prefix left in.

/** store.MinChatPatrolCronInterval, in minutes. */
export const PATROL_MIN_INTERVAL_MINUTES = 5;
/** How many gaps after the next firing the store compares (chatPatrolCadenceWindow). */
export const PATROL_CADENCE_WINDOW = 48;
const MIN_INTERVAL_MS = PATROL_MIN_INTERVAL_MINUTES * 60_000;

export type PatrolCronField = "minute" | "hour" | "dom" | "month" | "dow";

export type PatrolScheduleProblem =
  | { kind: "timezone"; zone: string }
  | { kind: "tz-prefix" }
  | { kind: "empty" }
  | { kind: "fields"; count: number }
  | { kind: "range"; field: PatrolCronField; value: number; min: number; max: number }
  | { kind: "token"; field: PatrolCronField; token: string }
  | { kind: "descriptor"; descriptor: string }
  | { kind: "never" }
  | { kind: "cadence" }
  // A background task's recurrence only (checkTaskRecurrence): a zone a
  // CRON_TZ= prefix names that the server does not know, and a first run
  // further away than any task may be scheduled.
  | { kind: "prefix-zone"; zone: string }
  | { kind: "far" };

/** Which control a problem belongs to: the time zone or the schedule. */
export function patrolScheduleProblemTarget(p: PatrolScheduleProblem): "timezone" | "cron" {
  return p.kind === "timezone" ? "timezone" : "cron";
}

// Go's unicode.IsSpace, which strings.TrimSpace and strings.Fields use. JS's
// \s differs (it has U+FEFF and lacks U+0085).
const GO_SPACE = "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const TRIM = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "g");
const FIELDS = new RegExp(`[${GO_SPACE}]+`);

function goTrim(s: string): string {
  return s.replace(TRIM, "");
}

type Bounds = { field: PatrolCronField; min: number; max: number; names?: Record<string, number> };

const MINUTES: Bounds = { field: "minute", min: 0, max: 59 };
const HOURS: Bounds = { field: "hour", min: 0, max: 23 };
const DOM: Bounds = { field: "dom", min: 1, max: 31 };
const MONTHS: Bounds = {
  field: "month",
  min: 1,
  max: 12,
  names: { jan: 1, feb: 2, mar: 3, apr: 4, may: 5, jun: 6, jul: 7, aug: 8, sep: 9, oct: 10, nov: 11, dec: 12 },
};
const DOW: Bounds = { field: "dow", min: 0, max: 6, names: { sun: 0, mon: 1, tue: 2, wed: 3, thu: 4, fri: 5, sat: 6 } };

type FieldBits = { values: Set<number>; star: boolean };

type Parsed =
  | { kind: "spec"; schedule: CronSchedule; zone?: string }
  | { kind: "every"; delayMs: number }
  | { kind: "error"; problem: PatrolScheduleProblem };

const INT64_MAX = 9223372036854775807n;

// strconv.Atoi: an optional sign, then ASCII digits, within int64.
function atoi(s: string): number | null {
  if (!/^[+-]?[0-9]+$/.test(s)) return null;
  const n = BigInt(s);
  if (n > INT64_MAX || n < -INT64_MAX - 1n) return null;
  return Number(n);
}

function mustParseInt(s: string): number | null {
  const n = atoi(s);
  return n === null || n < 0 ? null : n;
}

// Only the table's own keys are names: "constructor" or "__proto__" must read
// as the bad number it is, not as something inherited from Object.prototype.
function parseIntOrName(s: string, names?: Record<string, number>): number | null {
  const key = s.toLowerCase();
  return names && Object.hasOwn(names, key) ? names[key] : mustParseInt(s);
}

function bits(lo: number, hi: number, step: number): Set<number> {
  const out = new Set<number>();
  for (let v = lo; v <= hi; v += step) out.add(v);
  return out;
}

// internal/cron getRange: number | number "-" number [ "/" number ], with
// "*" or "?" for the whole range.
function getRange(expr: string, r: Bounds): FieldBits | PatrolScheduleProblem {
  const bad: PatrolScheduleProblem = { kind: "token", field: r.field, token: expr };
  const rangeAndStep = expr.split("/");
  const lowAndHigh = rangeAndStep[0].split("-");
  const single = lowAndHigh.length === 1;
  let start: number;
  let end: number;
  let star = false;
  if (lowAndHigh[0] === "*" || lowAndHigh[0] === "?") {
    start = r.min;
    end = r.max;
    star = true;
  } else {
    const lo = parseIntOrName(lowAndHigh[0], r.names);
    if (lo === null) return bad;
    start = lo;
    if (lowAndHigh.length === 1) {
      end = start;
    } else if (lowAndHigh.length === 2) {
      const hi = parseIntOrName(lowAndHigh[1], r.names);
      if (hi === null) return bad;
      end = hi;
    } else {
      return bad;
    }
  }
  let step = 1;
  if (rangeAndStep.length === 2) {
    const n = mustParseInt(rangeAndStep[1]);
    if (n === null) return bad;
    step = n;
    // "N/step" means "N-max/step".
    if (single) end = r.max;
    if (step > 1) star = false;
  } else if (rangeAndStep.length > 2) {
    return bad;
  }
  if (start < r.min) return { kind: "range", field: r.field, value: start, min: r.min, max: r.max };
  if (end > r.max) return { kind: "range", field: r.field, value: end, min: r.min, max: r.max };
  if (start > end || step === 0) return bad;
  return { values: bits(start, end, step), star };
}

// internal/cron getField: a comma-separated list of ranges. Empty items are
// skipped, so "," matches nothing (and the schedule then never fires).
function getField(field: string, r: Bounds): FieldBits | PatrolScheduleProblem {
  const out: FieldBits = { values: new Set(), star: false };
  for (const expr of field.split(",").filter((x) => x !== "")) {
    const got = getRange(expr, r);
    if ("kind" in got) return got;
    for (const v of got.values) out.values.add(v);
    out.star = out.star || got.star;
  }
  return out;
}

const ALL = (r: Bounds): FieldBits => ({ values: bits(r.min, r.max, 1), star: true });
const ONE = (v: number): FieldBits => ({ values: new Set([v]), star: false });

function schedule(minute: FieldBits, hour: FieldBits, dom: FieldBits, month: FieldBits, dow: FieldBits): CronSchedule {
  return {
    minutes: minute.values,
    hours: hour.values,
    dom: dom.values,
    months: month.values,
    dow: dow.values,
    // internal/cron dayMatches: when either day field is a star both must
    // match, otherwise either may.
    domRestricted: !dom.star,
    dowRestricted: !dow.star,
  };
}

const DESCRIPTORS: Record<string, () => CronSchedule> = {
  "@yearly": () => schedule(ONE(0), ONE(0), ONE(1), ONE(1), ALL(DOW)),
  "@annually": () => schedule(ONE(0), ONE(0), ONE(1), ONE(1), ALL(DOW)),
  "@monthly": () => schedule(ONE(0), ONE(0), ONE(1), ALL(MONTHS), ALL(DOW)),
  "@weekly": () => schedule(ONE(0), ONE(0), ALL(DOM), ALL(MONTHS), ONE(0)),
  "@daily": () => schedule(ONE(0), ONE(0), ALL(DOM), ALL(MONTHS), ALL(DOW)),
  "@midnight": () => schedule(ONE(0), ONE(0), ALL(DOM), ALL(MONTHS), ALL(DOW)),
  "@hourly": () => schedule(ONE(0), ALL(HOURS), ALL(DOM), ALL(MONTHS), ALL(DOW)),
};

const DURATION_UNITS: Record<string, number> = {
  ns: 1,
  us: 1e3,
  "µs": 1e3,
  "μs": 1e3,
  ms: 1e6,
  s: 1e9,
  m: 60e9,
  h: 3600e9,
};

// time.ParseDuration, in nanoseconds: [-+]? then one or more
// <decimal><unit>, or a bare "0".
function parseGoDuration(input: string): number | null {
  let s = input;
  let sign = 1;
  if (s.startsWith("-") || s.startsWith("+")) {
    if (s[0] === "-") sign = -1;
    s = s.slice(1);
  }
  if (s === "0") return 0;
  if (s === "") return null;
  let total = 0;
  while (s !== "") {
    const num = /^([0-9]*)(\.([0-9]*))?/.exec(s);
    const whole = num?.[1] ?? "";
    const frac = num?.[3] ?? "";
    if (!whole && !frac) return null;
    s = s.slice((num?.[0] ?? "").length);
    const unitMatch = /^[^.0-9]*/.exec(s);
    const unit = unitMatch ? unitMatch[0] : "";
    if (!Object.hasOwn(DURATION_UNITS, unit)) return null;
    const scale = DURATION_UNITS[unit];
    s = s.slice(unit.length);
    total += Number(`${whole || "0"}.${frac || "0"}`) * scale;
    if (total > Number(INT64_MAX)) return null;
  }
  return sign * total;
}

// internal/cron ParseStandard, as the store calls it on a spec it has
// already trimmed and taken any leading CRON_TZ= off.
function parseStandard(spec: string): Parsed {
  let zone: string | undefined;
  if (spec.startsWith("TZ=") || spec.startsWith("CRON_TZ=")) {
    const i = spec.indexOf(" ");
    const eq = spec.indexOf("=");
    if (i < 0) return { kind: "error", problem: { kind: "tz-prefix" } };
    const name = spec.slice(eq + 1, i);
    // time.LoadLocation("") is UTC.
    if (name !== "" && !serverKnowsZone(name)) return { kind: "error", problem: { kind: "timezone", zone: name } };
    zone = name === "" ? "UTC" : name;
    spec = goTrim(spec.slice(i));
  }
  if (spec.startsWith("@")) {
    const descriptor = Object.hasOwn(DESCRIPTORS, spec) ? DESCRIPTORS[spec] : undefined;
    if (descriptor) return { kind: "spec", schedule: descriptor(), zone };
    if (spec.startsWith("@every ")) {
      const ns = parseGoDuration(spec.slice("@every ".length));
      if (ns === null) return { kind: "error", problem: { kind: "descriptor", descriptor: spec } };
      // cron.Every: under a second counts as a second; the rest is cut to
      // whole seconds.
      const secs = ns < 1e9 ? 1 : Math.floor(ns / 1e9);
      return { kind: "every", delayMs: secs * 1000 };
    }
    return { kind: "error", problem: { kind: "descriptor", descriptor: spec } };
  }
  const fields = spec.split(FIELDS).filter((x) => x !== "");
  if (fields.length !== 5) return { kind: "error", problem: { kind: "fields", count: fields.length } };
  const parsed: FieldBits[] = [];
  for (const [i, r] of [MINUTES, HOURS, DOM, MONTHS, DOW].entries()) {
    const got = getField(fields[i], r);
    if ("kind" in got) return { kind: "error", problem: got };
    parsed.push(got);
  }
  return { kind: "spec", schedule: schedule(parsed[0], parsed[1], parsed[2], parsed[3], parsed[4]), zone };
}

// time.LoadLocation: "UTC" and "Local" are built in; anything else must be a
// zone file, named with its exact case.
function serverKnowsZone(name: string): boolean {
  return name === "UTC" || name === "Local" || isValidTimeZone(name);
}

// The zone a schedule is walked in. The server's own local zone ("Local") is
// not known here; the walk then uses UTC, which only matters for a schedule
// whose cadence a daylight-saving change would shorten.
function walkZone(name: string): string {
  return name === "Local" ? "UTC" : name;
}

// The wall-clock year internal/cron's Next counts its five-year horizon from:
// `from` rounded up to the next whole second, in the zone.
const yearFormatters = new Map<string, Intl.DateTimeFormat>();

function horizonYear(from: Date, zone: string): number {
  let fmt = yearFormatters.get(zone);
  if (!fmt) {
    // machine-format: read back as a number, never shown; plain digits.
    fmt = new Intl.DateTimeFormat("en-US", { timeZone: zone, year: "numeric" });
    yearFormatters.set(zone, fmt);
  }
  const at = new Date(Math.floor(from.getTime() / 1000) * 1000 + 1000);
  return Number(fmt.format(at)) + 5;
}

// splitCronTZ: the spec, trimmed, without a leading CRON_TZ=/TZ= prefix, and
// the zone the prefix named ("" without one); null for a malformed prefix.
function splitCronTZ(cron: string): { bare: string; zone: string } | null {
  const spec = goTrim(cron);
  if (!spec.startsWith("TZ=") && !spec.startsWith("CRON_TZ=")) return { bare: spec, zone: "" };
  const i = spec.indexOf(" ");
  const eq = spec.indexOf("=");
  if (i < 0 || eq < 0 || eq + 1 >= i) return null;
  return { bare: goTrim(spec.slice(i + 1)), zone: spec.slice(eq + 1, i) };
}

// cleanCronExpr, then normalizeTimezone: a leading CRON_TZ= names the zone
// only when the request names none, and no zone at all is UTC.
function cleanCronExpr(cron: string, timezone: string): { spec: string; tz: string } | null {
  const split = splitCronTZ(cron);
  if (!split) return null;
  return { spec: split.bare, tz: goTrim(goTrim(timezone) === "" ? split.zone : timezone) || "UTC" };
}

/**
 * patrolAsStored is a recurring patrol as CreateChatSchedule stores it, so as
 * the server lists it from then on, for a request it accepts: the name and
 * instructions trimmed (a blank name is "Chat Patrol"), the cadence without a
 * leading CRON_TZ=/TZ= prefix, and the zone the request named, or the
 * prefix's when it named none, or UTC. Compare a listed patrol with this, not
 * with the request.
 */
export function patrolAsStored(p: { title: string; prompt: string; cron: string; timezone: string }): {
  title: string;
  prompt: string;
  cron: string;
  timezone: string;
} {
  const clean = cleanCronExpr(p.cron, p.timezone);
  return {
    title: goTrim(p.title) || "Chat Patrol",
    prompt: goTrim(p.prompt),
    // A malformed prefix is refused, so nothing is stored for it.
    cron: clean?.spec ?? goTrim(p.cron),
    timezone: clean?.tz ?? (goTrim(p.timezone) || "UTC"),
  };
}

/**
 * checkPatrolSchedule returns the first rule a recurring patrol's schedule
 * breaks, in the order the server checks them, or null when the server would
 * arm it. `timezone` is the zone the request sends (blank means UTC).
 */
export function checkPatrolSchedule(cron: string, timezone: string, now: Date = new Date()): PatrolScheduleProblem | null {
  const clean = cleanCronExpr(cron, timezone);
  if (!clean) return { kind: "tz-prefix" };
  const { spec, tz } = clean;
  if (!serverKnowsZone(tz)) return { kind: "timezone", zone: tz };
  if (spec === "") return { kind: "empty" };

  const parsed = parseStandard(spec);
  if (parsed.kind === "error") return parsed.problem;
  if (parsed.kind === "every") {
    // A constant delay: every gap is the delay itself.
    return parsed.delayMs < MIN_INTERVAL_MS ? { kind: "cadence" } : null;
  }
  // A zone named inside the spec (a second CRON_TZ=) wins over the request's,
  // except "Local", as in internal/cron's Next.
  const zone = walkZone(parsed.zone && parsed.zone !== "Local" ? parsed.zone : tz);
  const next = (from: Date) => nextZonedMatch(parsed.schedule, from, zone, horizonYear(from, zone));
  const first = next(now);
  if (!first) return { kind: "never" };
  let cur = first;
  for (let i = 0; i < PATROL_CADENCE_WINDOW; i++) {
    const nxt = next(cur);
    if (!nxt) break;
    if (nxt.getTime() - cur.getTime() < MIN_INTERVAL_MS) return { kind: "cadence" };
    cur = nxt;
  }
  return null;
}

/**
 * checkTaskRecurrence returns the rule a background task's cron recurrence
 * breaks, or null when the server would accept it: the Operations Center
 * task form's check. The task server (internal/sched/handlers, through
 * storage.NextRun) reads the same grammar as a patrol's, internal/cron's
 * ParseStandard, but on the recurrence exactly as sent: a leading
 * CRON_TZ=/TZ= prefix stays in it, and the schedule then fires in the
 * prefix's zone rather than in `timezone` (the task's own). It sets no floor
 * between runs, but holds the first run to five years away, as it does any
 * scheduled time. So the problems are a patrol's without "cadence" (and
 * without "empty": a blank recurrence is a task that does not repeat), with
 * "prefix-zone" for an unknown zone in the prefix and "far".
 * `timezone` is the zone the form sends; a blank one stands for the server's
 * default, walked here as UTC. testdata/contracts/task-recurrence-rules.json,
 * recorded from the server, keeps this honest
 * (taskRecurrenceRules.contract.test.ts).
 */
export function checkTaskRecurrence(
  recurrence: string,
  timezone: string,
  now: Date = new Date(),
): PatrolScheduleProblem | null {
  // resolveTaskTimezone runs first: a zone the server cannot load is refused
  // before the recurrence is read.
  const tz = goTrim(timezone) || "UTC";
  if (!serverKnowsZone(tz)) return { kind: "timezone", zone: tz };
  const spec = goTrim(recurrence);
  if (spec === "") return null;
  const parsed = parseStandard(spec);
  if (parsed.kind === "error") {
    // The server words a prefix's unknown zone as it does the task's own;
    // the form names the prefix, since the zone picker is not at fault.
    return parsed.problem.kind === "timezone" ? { kind: "prefix-zone", zone: parsed.problem.zone } : parsed.problem;
  }
  let next: Date | null;
  if (parsed.kind === "every") {
    // cron.Every's Next: the moment cut to whole seconds, plus the delay.
    next = new Date(Math.floor(now.getTime() / 1000) * 1000 + parsed.delayMs);
  } else {
    const zone = walkZone(parsed.zone && parsed.zone !== "Local" ? parsed.zone : tz);
    next = nextZonedMatch(parsed.schedule, now, zone, horizonYear(now, zone));
    if (!next) return { kind: "never" };
  }
  // validateTaskCreate then holds the first run to the limit any scheduled
  // time has (taskScheduleMaxYears): a long @every is refused there.
  const latest = new Date(now.getTime());
  latest.setUTCFullYear(latest.getUTCFullYear() + TASK_SCHEDULE_MAX_YEARS);
  return next.getTime() > latest.getTime() ? { kind: "far" } : null;
}

// internal/sched/handlers' taskScheduleMaxYears.
const TASK_SCHEDULE_MAX_YEARS = 5;

function fieldLabel(field: PatrolCronField): string {
  switch (field) {
    case "minute":
      return tr("The minute field");
    case "hour":
      return tr("The hour field");
    case "dom":
      return tr("The day-of-month field");
    case "month":
      return tr("The month field");
    case "dow":
      return tr("The day-of-week field");
  }
}

/** The sentence a form shows for a problem, in the viewer's language. */
export function describePatrolScheduleProblem(p: PatrolScheduleProblem): string {
  switch (p.kind) {
    case "timezone":
      return tr("“{0}” isn't a time zone name the server recognizes. Use an IANA name such as America/New_York, or pick one from the list.", [p.zone]);
    case "tz-prefix":
      return tr("A CRON_TZ= prefix needs a zone name and then the schedule, for example CRON_TZ=Europe/Madrid 0 9 * * *.");
    case "empty":
      return tr("Enter a cron expression.");
    case "fields":
      return tr("A cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has {0}.", [p.count]);
    case "range":
      return tr("{0} allows {1}–{2}; {3} is out of range.", [fieldLabel(p.field), p.min, p.max, p.value]);
    case "token":
      return tr("{0} has a value the scheduler can't read: “{1}”.", [fieldLabel(p.field), p.token]);
    case "descriptor":
      return tr("“{0}” isn't a schedule the server knows. Use 5 fields, or @hourly, @daily, @weekly, @monthly, @yearly, or @every with a duration such as @every 30m.", [p.descriptor]);
    case "never":
      return tr("This schedule never runs: no date matches it (for example, February 30).");
    case "cadence":
      // never-one: PATROL_MIN_INTERVAL_MINUTES is 5.
      return tr("A patrol can run at most once every {0} minutes, and this schedule runs more often.", [PATROL_MIN_INTERVAL_MINUTES]);
    case "prefix-zone":
      return tr("“{0}”, the time zone the CRON_TZ= prefix names, isn't one the server recognizes. Use an IANA name such as America/New_York.", [p.zone]);
    case "far":
      return tr("Scheduled time is too far in the future");
  }
}

/** checkPatrolSchedule's problem as a sentence, or "" when there is none. */
export function patrolScheduleError(cron: string, timezone: string, now?: Date): string {
  const p = checkPatrolSchedule(cron, timezone, now);
  return p ? describePatrolScheduleProblem(p) : "";
}
