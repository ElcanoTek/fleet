import { formatDate, formatList, sentenceStart, t as tr } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
// Cron expression → human-readable description. Ported verbatim (logic-for-
// logic) from moc's assets/js/utils.js. Translates a 5-field cron expression
// into plain English so users can verify a schedule without leaving the form.
// Returns "" for inputs it cannot describe so callers can simply hide the line.

// Weekday and month names as the language writes them inside a sentence,
// which is where every description below puts them: after its time ("At
// 09:00, Monday through Friday"), never first. Intl knows how each language
// writes them there: "Monday" and "January" in English, "lunes" and "enero"
// in Spanish, "segunda-feira" and "janeiro" in Portuguese. The catalog's
// "Monday" is the name standing on its own, as a day button's label, so it
// starts with a capital in every language ("Lunes") and is not for use here.
// 1 January 2023 was a Sunday, so 1 + d January 2023 falls on weekday d.
const CRON_MONTHS = ["", ...Array.from({ length: 12 }, (_, m) => formatDate(Date.UTC(2023, m, 1), { month: "long", timeZone: "UTC" }))];
const CRON_DAYS = Array.from({ length: 7 }, (_, d) => formatDate(Date.UTC(2023, 0, 1 + d), { weekday: "long", timeZone: "UTC" }));
const CRON_MONTH_NAMES: Record<string, number> = {
  JAN: 1, FEB: 2, MAR: 3, APR: 4, MAY: 5, JUN: 6, JUL: 7, AUG: 8, SEP: 9, OCT: 10, NOV: 11, DEC: 12,
};
const CRON_DAY_NAMES: Record<string, number> = {
  SUN: 0, MON: 1, TUE: 2, WED: 3, THU: 4, FRI: 5, SAT: 6,
};

function pad(n: number): string {
  return String(n).padStart(2, "0");
}

function ordinal(n: number): string {
  if (getLanguage() !== "en") return String(n);
  if (n >= 11 && n <= 13) return `${n}th`;
  switch (n % 10) {
    case 1: return `${n}st`;
    case 2: return `${n}nd`;
    case 3: return `${n}rd`;
    default: return `${n}th`;
  }
}

function describeTime(minute: string, hour: string): string {
  const minIsNum = /^\d+$/.test(minute);
  const hourIsNum = /^\d+$/.test(hour);
  const minStep = minute.match(/^\*\/(\d+)$/);
  const hourStep = hour.match(/^\*\/(\d+)$/);
  const hourRange = hour.match(/^(\d+)-(\d+)$/);

  if (minIsNum && hourIsNum) {
    const m = parseInt(minute, 10);
    const h = parseInt(hour, 10);
    if (m < 0 || m > 59 || h < 0 || h > 23) throw new Error("time out of range");
    // One o'clock takes the singular article in Spanish and Portuguese
    // ("a la 01:30", "à 01:30"), so hour 1 has messages of its own.
    return tr(h === 1 ? "At 01:{1}" : "At {0}:{1}", [pad(h), pad(m)]);
  }
  if (minute === "*" && hour === "*") return tr("Every minute");
  // A step of 1 is every minute (hour, day): "every 1 minutes" is no sentence.
  const minEvery = minStep !== null && parseInt(minStep[1], 10) === 1;
  if (minStep && hour === "*") return parseInt(minStep[1], 10) === 1 ? tr("Every minute") : tr("Every {0} minutes", [minStep[1]]);
  if (minIsNum && hour === "*") return tr("At minute {0} of every hour", [parseInt(minute, 10)]);
  if ((minute === "*" || minEvery) && hourIsNum) {
    const h = parseInt(hour, 10);
    return h === 1 ? tr("Every minute between 01:00 and 01:59") : tr("Every minute between {0}:00 and {1}:59", [pad(h), pad(h)]);
  }
  if (minStep && hourIsNum) {
    const h = parseInt(hour, 10);
    // never-one: the step is 2 or more here; a step of 1 is every minute, above.
    if (h === 1) return tr("Every {0} minutes between 01:00 and 01:59", [minStep[1]]);
    // never-one: the step is 2 or more here, as above.
    return tr("Every {0} minutes between {1}:00 and {2}:59", [minStep[1], pad(h), pad(h)]);
  }
  if (minIsNum && hourStep) {
    if (parseInt(hourStep[1], 10) === 1) return tr("At minute {0} of every hour", [parseInt(minute, 10)]);
    return tr("At minute {0} past every {1} hour", [parseInt(minute, 10), ordinal(parseInt(hourStep[1], 10))]);
  }
  if (minIsNum && hourRange) {
    const h1 = parseInt(hourRange[1], 10);
    const h2 = parseInt(hourRange[2], 10);
    const values = [parseInt(minute, 10), pad(h1), pad(h2)];
    if (h1 === 1 && h2 === 1) return tr("At minute {0} past every hour from 01:00 through 01:59", values);
    if (h1 === 1) return tr("At minute {0} past every hour from 01:00 through {2}:59", values);
    if (h2 === 1) return tr("At minute {0} past every hour from {1}:00 through 01:59", values);
    return tr("At minute {0} past every hour from {1}:00 through {2}:59", values);
  }
  if (minIsNum && /^\d+(,\d+)+$/.test(hour)) {
    const m = parseInt(minute, 10);
    // Each time takes its own article in Spanish and Portuguese ("a la
    // 01:05 y a las 13:05", "à 01:05 e às 13:05"), so each is a phrase of
    // its own and the list starts the sentence.
    const stamps = hour.split(",").map((part) => {
      const h = parseInt(part, 10);
      return tr(h === 1 ? "at 01:{1}" : "at {0}:{1}", [pad(h), pad(m)]);
    });
    return sentenceStart(formatList(stamps));
  }
  if (/^\d+(,\d+)+$/.test(minute) && hour === "*") {
    const mins = minute.split(",").map((m) => parseInt(m, 10));
    // A list is plural: "At minutes 0 and 30", "En los minutos 0 y 30".
    return tr("At minutes {0} of every hour", [formatList(mins.map(String))]);
  }
  return tr("At minute {0} of hour {1}", [minute, hour]);
}

function describeDom(dom: string): string {
  if (dom === "*") return "";
  if (/^\d+$/.test(dom)) return tr("on the {0} of the month", [ordinal(parseInt(dom, 10))]);
  const range = dom.match(/^(\d+)-(\d+)$/);
  if (range) return tr("on day {0} through {1} of the month", [range[1], range[2]]);
  if (/^\d+(,\d+)+$/.test(dom)) {
    // A list is plural in Spanish and Portuguese ("los días 1 y 15", "nos
    // dias 1 e 15"), so it has a message of its own: "of each month" tells
    // it apart from the one day's "of the month" in the catalog, which keys
    // messages by their English.
    const days = dom.split(",").map((d) => ordinal(parseInt(d, 10)));
    return tr("on the {0} of each month", [formatList(days)]);
  }
  const step = dom.match(/^\*\/(\d+)$/);
  if (step) return parseInt(step[1], 10) === 1 ? tr("every day") : tr("every {0} days", [step[1]]);
  return tr("on day-of-month {0}", [dom]);
}

function describeDow(dow: string): string {
  if (dow === "*") return "";
  if (/^\d+$/.test(dow)) return tr("only on {0}", [CRON_DAYS[parseInt(dow, 10) % 7]]);
  const range = dow.match(/^(\d+)-(\d+)$/);
  if (range) {
    return tr("{0} through {1}", [CRON_DAYS[parseInt(range[1], 10) % 7], CRON_DAYS[parseInt(range[2], 10) % 7]]);
  }
  if (/^\d+(,\d+)+$/.test(dow)) {
    const days = dow.split(",").map((d) => CRON_DAYS[parseInt(d, 10) % 7]);
    return tr("only on {0}", [formatList(days)]);
  }
  const step = dow.match(/^\*\/(\d+)$/);
  if (step) return parseInt(step[1], 10) === 1 ? tr("every day of the week") : tr("every {0} days of the week", [step[1]]);
  const upper = dow.toUpperCase();
  if (CRON_DAY_NAMES[upper] !== undefined) return tr("only on {0}", [CRON_DAYS[CRON_DAY_NAMES[upper]]]);
  if (/^[A-Za-z]+-[A-Za-z]+$/.test(dow)) {
    const [a, b] = dow.split("-").map((s) => s.toUpperCase());
    if (CRON_DAY_NAMES[a] !== undefined && CRON_DAY_NAMES[b] !== undefined) {
      return tr("{0} through {1}", [CRON_DAYS[CRON_DAY_NAMES[a]], CRON_DAYS[CRON_DAY_NAMES[b]]]);
    }
  }
  return tr("on day-of-week {0}", [dow]);
}

function describeMonth(month: string): string {
  if (month === "*") return "";
  if (/^\d+$/.test(month)) {
    const m = parseInt(month, 10);
    if (m >= 1 && m <= 12) return tr("in {0}", [CRON_MONTHS[m]]);
  }
  const range = month.match(/^(\d+)-(\d+)$/);
  if (range) {
    const a = parseInt(range[1], 10);
    const b = parseInt(range[2], 10);
    if (a >= 1 && a <= 12 && b >= 1 && b <= 12) {
      return tr("{0} through {1}", [CRON_MONTHS[a], CRON_MONTHS[b]]);
    }
  }
  if (/^\d+(,\d+)+$/.test(month)) {
    const months = month.split(",").map((m) => CRON_MONTHS[parseInt(m, 10)]);
    return tr("in {0}", [formatList(months)]);
  }
  const upper = month.toUpperCase();
  if (CRON_MONTH_NAMES[upper] !== undefined) return tr("in {0}", [CRON_MONTHS[CRON_MONTH_NAMES[upper]]]);
  return tr("in month {0}", [month]);
}

// The values each field may name, as internal/cron (the scheduler behind
// both patrols and tasks) bounds them: minute, hour, day of month, month,
// day of week (0–6, Sunday first; it refuses 7).
const FIELD_BOUNDS: ReadonlyArray<readonly [number, number, Record<string, number> | null]> = [
  [0, 59, null],
  [0, 23, null],
  [1, 31, null],
  [1, 12, CRON_MONTH_NAMES],
  [0, 6, CRON_DAY_NAMES],
];

// fieldInRange reports whether every value a field names lies within its
// bounds and every step is positive, so a schedule the scheduler refuses
// ("61 * * * *") is never described as if it ran ("At minute 61 of every
// hour"). It reads only the shapes the describer understands.
function fieldInRange(field: string, [min, max, names]: readonly [number, number, Record<string, number> | null]): boolean {
  for (const part of field.split(",")) {
    const [range, step, ...extra] = part.split("/");
    if (!range || extra.length > 0) return false;
    if (step !== undefined && !(/^\d+$/.test(step) && Number(step) > 0)) return false;
    if (range === "*" || range === "?") continue;
    const ends = range.split("-");
    if (ends.length > 2) return false;
    const values = ends.map((e) => (/^\d+$/.test(e) ? Number(e) : names?.[e.toUpperCase()]));
    if (values.some((v) => v === undefined || v < min || v > max)) return false;
    if (values.length === 2 && (values[0] as number) > (values[1] as number)) return false;
  }
  return true;
}

export function describeCronExpression(expr: unknown): string {
  if (!expr || typeof expr !== "string") return "";
  const trimmed = expr.trim();
  if (!trimmed) return "";
  const parts = trimmed.split(/\s+/);
  if (parts.length < 5 || parts.length > 6) return "";
  if (!FIELD_BOUNDS.every((bounds, i) => fieldInRange(parts[i], bounds))) return "";

  const [minute, hour, dom, month, dow] = parts;
  try {
    const timeStr = describeTime(minute, hour);
    const domStr = describeDom(dom);
    const dowStr = describeDow(dow);
    const monthStr = describeMonth(month);

    let result = timeStr;
    const domAll = dom === "*";
    const dowAll = dow === "*";
    if (!domAll && !dowAll) {
      result = tr("{0}, {1} or {2}", [timeStr, domStr, dowStr]);
    } else if (!domAll) {
      result += `, ${domStr}`;
    } else if (!dowAll) {
      result += `, ${dowStr}`;
    }
    if (monthStr) result += `, ${monthStr}`;
    return result;
  } catch {
    return "";
  }
}

// Compact schedule label for dense surfaces (the Recent Tasks Schedule
// column / cards), time first with a middle-dot separator:
// "9:00 AM · Sat, Sun" / "8:30 AM · Mon–Fri" / "9:00 AM · Daily".
// Handles fixed-time + day-of-week shapes and
// returns "" for anything else so callers can fall back to the verbose
// describeCronExpression (which in turn falls back to the raw string).
const CRON_DAYS_SHORT = [tr("Sun"), tr("Mon"), tr("Tue"), tr("Wed"), tr("Thu"), tr("Fri"), tr("Sat")];

function dowIndex(token: string): number | null {
  if (/^\d+$/.test(token)) return parseInt(token, 10) % 7;
  const named = CRON_DAY_NAMES[token.toUpperCase()];
  return named === undefined ? null : named;
}

export function describeCronExpressionShort(expr: unknown): string {
  if (!expr || typeof expr !== "string") return "";
  const parts = expr.trim().split(/\s+/);
  if (parts.length !== 5) return "";
  const [minute, hour, dom, month, dow] = parts;
  // Compact form only covers fixed times on day-of-week patterns; months and
  // day-of-month schedules keep the verbose description.
  if (dom !== "*" || month !== "*") return "";
  if (!/^\d+$/.test(minute) || !/^\d+$/.test(hour)) return "";
  if (!fieldInRange(dow, FIELD_BOUNDS[4])) return "";
  const h = parseInt(hour, 10);
  const m = parseInt(minute, 10);
  if (h > 23 || m > 59) return "";
  const time = new Date(2000, 0, 1, h, m).toLocaleTimeString(getLanguage(), {
    hour: "numeric",
    minute: "2-digit",
  });

  let days = "";
  if (dow === "*") {
    days = tr("Daily");
  } else {
    const single = dowIndex(dow);
    const range = dow.match(/^([^-]+)-([^-]+)$/);
    if (single !== null) {
      days = CRON_DAYS_SHORT[single];
    } else if (range) {
      const a = dowIndex(range[1]);
      const b = dowIndex(range[2]);
      if (a === null || b === null) return "";
      days = `${CRON_DAYS_SHORT[a]}–${CRON_DAYS_SHORT[b]}`;
    } else if (dow.includes(",")) {
      const idxs = dow.split(",").map(dowIndex);
      if (idxs.some((i) => i === null)) return "";
      days = idxs.map((i) => CRON_DAYS_SHORT[i as number]).join(", ");
    } else {
      return "";
    }
  }
  return `${time} · ${days}`;
}
