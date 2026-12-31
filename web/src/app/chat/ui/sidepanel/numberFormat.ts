// Shows a workbook's number the way its cell's format code says (ECMA-376
// 18.8.30), for the codes people use: decimals, thousands, percent, money,
// accounting, dates and times. A code it does not know shows the plain number,
// never a wrong one. Separators and the names of months are the reader's
// language's, as they are in Excel.

import { getLanguage } from "@/app/lib/i18n";

/** Excel's own short date, and date with time: in the reader's order of day and month. */
const LOCAL_DATE = "\0date";
const LOCAL_DATE_TIME = "\0datetime";

/** The codes a workbook refers to by number and does not spell out. */
export const BUILTIN_FORMATS: Record<number, string> = {
  1: "0",
  2: "0.00",
  3: "#,##0",
  4: "#,##0.00",
  5: '"$"#,##0;\\-"$"#,##0',
  6: '"$"#,##0;\\-"$"#,##0',
  7: '"$"#,##0.00;\\-"$"#,##0.00',
  8: '"$"#,##0.00;\\-"$"#,##0.00',
  9: "0%",
  10: "0.00%",
  11: "0.00E+00",
  14: LOCAL_DATE,
  15: "d-mmm-yy",
  16: "d-mmm",
  17: "mmm-yy",
  18: "h:mm AM/PM",
  19: "h:mm:ss AM/PM",
  20: "h:mm",
  21: "h:mm:ss",
  22: LOCAL_DATE_TIME,
  37: "#,##0_);(#,##0)",
  38: "#,##0_);(#,##0)",
  39: "#,##0.00_);(#,##0.00)",
  40: "#,##0.00_);(#,##0.00)",
  41: '_(* #,##0_);_(* (#,##0);_(* "-"_);_(@_)',
  42: '_("$"* #,##0_);_("$"* (#,##0);_("$"* "-"_);_(@_)',
  43: '_(* #,##0.00_);_(* (#,##0.00);_(* "-"??_);_(@_)',
  44: '_("$"* #,##0.00_);_("$"* (#,##0.00);_("$"* "-"??_);_(@_)',
  45: "mm:ss",
  46: "[h]:mm:ss",
  47: "mm:ss.0",
};

/** The last day Excel has: 9999-12-31. */
const MAX_SERIAL = 2_958_465;

// Making a formatter is slow, and a sheet has tens of thousands of cells in a few formats.
const formatters = new Map<string, Intl.NumberFormat>();
function numberFormatter(options: Intl.NumberFormatOptions): Intl.NumberFormat {
  const key = JSON.stringify(options);
  let made = formatters.get(key);
  if (!made) {
    made = new Intl.NumberFormat(getLanguage(), options);
    formatters.set(key, made);
  }
  return made;
}

const dateFormatters = new Map<string, Intl.DateTimeFormat>();
function dateFormatter(options: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const key = JSON.stringify(options);
  let made = dateFormatters.get(key);
  if (!made) {
    made = new Intl.DateTimeFormat(getLanguage(), { timeZone: "UTC", ...options });
    dateFormatters.set(key, made);
  }
  return made;
}

/** The number itself, without the noise of binary fractions (0.1 + 0.2). */
function plain(value: number): string {
  return String(Number(value.toPrecision(15)));
}

// A quoted text, an escaped character, a space as wide as a character, a
// filler, a bracket, or any one character.
const TOKENS = /"([^"]*)"|\\(.)|_(.)|\*(.)|\[([^\]]*)\]|([^])/g;

/** The code's parts for positive, negative, zero and text, split at bare semicolons. */
function sections(code: string): string[] {
  const parts = [""];
  for (const m of code.matchAll(TOKENS)) {
    if (m[0] === ";") parts.push("");
    else parts[parts.length - 1] += m[0];
  }
  return parts;
}

function isDateCode(section: string): boolean {
  if (/\[(h+|m+|s+)\]/i.test(section)) return true;
  return /[ymdhs]/i.test(section.replace(/"[^"]*"|\\.|_.|\*.|\[[^\]]*\]/g, "").replace(/general/gi, ""));
}

function numberText(value: number, section: string, minus: string): string | null {
  let before = "";
  let after = "";
  let digits = "";
  let percent = 1;
  const text = (s: string) => {
    if (digits) after += s;
    else before += s;
  };
  for (const m of section.matchAll(TOKENS)) {
    const [, quoted, escaped, space, filler, bracket, ch] = m;
    if (quoted !== undefined) text(quoted);
    else if (escaped !== undefined) text(escaped);
    else if (space !== undefined) text(" ");
    else if (filler !== undefined) text(" ");
    else if (bracket !== undefined) {
      // [$€-407] is a currency sign; [Red] and [$-409] draw nothing.
      if (bracket.startsWith("$")) text(bracket.slice(1).split("-")[0]);
    } else if ("0#?.,".includes(ch)) {
      // Digits split by a text are a pattern of their own: a phone number, a fraction.
      if (after && /[0#?]/.test(digits)) return null;
      digits += ch;
    } else if (ch === "%") {
      percent *= 100;
      text("%");
    } else if (/[A-Za-z@]/.test(ch)) return null;
    else text(ch);
  }
  if (!/[0#?]/.test(digits)) return digits ? null : before.trim();
  const [whole, fraction = "", extra] = digits.split(".");
  if (extra !== undefined) return null;
  // A comma after the last digit divides by a thousand: 0.0,, is in millions.
  const thousands = (/,+$/.exec(whole)?.[0].length ?? 0) + (/,+$/.exec(fraction)?.[0].length ?? 0);
  const amount = Number(((value * percent) / 1000 ** thousands).toPrecision(15));
  const count = (s: string, set: RegExp) => (s.match(set) ?? []).length;
  const decimals = Math.min(20, count(fraction, /[0#?]/g));
  const zero = Number(amount.toFixed(decimals)) === 0;
  const shown = numberFormatter({
    useGrouping: /[0#?],+[0#?]/.test(whole),
    minimumIntegerDigits: Math.min(21, Math.max(1, count(whole, /0/g))),
    minimumFractionDigits: Math.min(20, count(fraction, /0/g)),
    maximumFractionDigits: decimals,
  }).format(amount);
  // Only a 0 in the code draws a zero.
  const digitsShown = zero && !digits.includes("0") ? "" : shown;
  return (zero ? "" : minus) + (before + digitsShown + after).trim();
}

const DATE_TOKENS = /"([^"]*)"|\\(.)|_(.)|\*.|\[(h+|m+|s+)\]|\[[^\]]*\]|(am\/pm|a\/p)|(y+|m+|d+|h+|s+(?:\.0+)?)|([^])/gi;

function dateText(value: number, section: string, date1904: boolean): string | null {
  const serial = value + (date1904 ? 1462 : 0);
  if (serial < 0 || serial >= MAX_SERIAL + 1) return null;
  const parts = [...section.matchAll(DATE_TOKENS)];
  // Rounded as finely as the code shows it, so 1:01.6 is 01:02 in mm:ss. A code
  // without seconds only loses the noise of binary fractions: a time just
  // before midnight stays on its day.
  const seconds = parts.map((m) => m[6]).filter((unit) => /^s/i.test(unit ?? ""));
  const places = seconds.length > 0 ? Math.min(3, Math.max(...seconds.map((unit) => unit.split(".")[1]?.length ?? 0))) : 3;
  const step = 10 ** (3 - places);
  const ms = (days: number) => Math.round(Math.round(days * 86_400_000) / step) * step;
  // Excel counts a 29 February 1900 that never was: days before it are one off.
  const at = new Date(Date.UTC(1899, 11, 30) + ms(serial + (serial < 60 ? 1 : 0)));
  if (section === LOCAL_DATE) return dateFormatter({}).format(at);
  if (section === LOCAL_DATE_TIME) return dateFormatter({ year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "2-digit" }).format(at);
  const twelve = parts.some((m) => m[5]);
  const units = parts.map((m) => (m[4] ?? m[6] ?? "").toLowerCase());
  const pad = (n: number, width: number) => String(n).padStart(width, "0");
  const named = (o: Intl.DateTimeFormatOptions) => dateFormatter(o).format(at);
  // The nearest unit on that side, past the separators.
  const beside = (i: number, step: number) => {
    let j = i + step;
    while (j >= 0 && j < units.length && !units[j]) j += step;
    return units[j]?.[0];
  };
  return parts
    .map((m, i) => {
      const [, quoted, escaped, space, elapsed, half, unit, ch] = m;
      if (quoted !== undefined) return quoted;
      if (escaped !== undefined) return escaped;
      if (space !== undefined) return " ";
      if (elapsed) {
        const per = { h: 24, m: 1440, s: 86_400 }[elapsed[0].toLowerCase() as "h" | "m" | "s"];
        return pad(Math.floor(ms(value) / (86_400_000 / per)), elapsed.length);
      }
      if (half) return at.getUTCHours() < 12 ? half.split("/")[0] : half.split("/")[1];
      if (!unit) return ch ?? "";
      const n = Math.min(unit.length, 2);
      switch (unit[0].toLowerCase()) {
        case "y":
          return unit.length > 2 ? String(at.getUTCFullYear()) : pad(at.getUTCFullYear() % 100, 2);
        case "d":
          return unit.length > 3 ? named({ weekday: "long" }) : unit.length === 3 ? named({ weekday: "short" }) : pad(at.getUTCDate(), n);
        case "h":
          return pad(twelve ? at.getUTCHours() % 12 || 12 : at.getUTCHours(), n);
        case "s":
          return (
            pad(at.getUTCSeconds(), /^ss/i.test(unit) ? 2 : 1) +
            (unit.includes(".") ? `.${pad(at.getUTCMilliseconds(), 3).slice(0, unit.split(".")[1].length)}` : "")
          );
        default:
          // m is minutes beside hours or seconds, else a month.
          if (unit.length < 3 && (beside(i, -1) === "h" || beside(i, 1) === "s")) return pad(at.getUTCMinutes(), n);
          if (unit.length === 5) return named({ month: "narrow" });
          return unit.length > 3 ? named({ month: "long" }) : unit.length === 3 ? named({ month: "short" }) : pad(at.getUTCMonth() + 1, n);
      }
    })
    .join("")
    .trim();
}

/** `value` as a cell with this format code shows it. */
export function formatNumber(value: number, code: string | undefined, date1904 = false): string {
  if (!code || /^general$/i.test(code)) return plain(value);
  if (code === LOCAL_DATE || code === LOCAL_DATE_TIME) return dateText(value, code, date1904) ?? plain(value);
  const parts = sections(code);
  // [>1000] picks a part by a rule of its own.
  if (/\[[<>=]/.test(code)) return plain(value);
  const at = value < 0 && parts.length > 1 ? 1 : value === 0 && parts.length > 2 ? 2 : 0;
  const section = parts[at];
  if (isDateCode(section)) return dateText(value, section, date1904) ?? plain(value);
  const power = /^0(?:\.(0+))?E\+0+$/i.exec(section);
  if (power) return value.toExponential(power[1]?.length ?? 0).replace(/e([+-])(\d)$/, "E$10$2").replace("e", "E");
  // A part for negative numbers brings its own sign or brackets.
  return numberText(Math.abs(value), section, value < 0 && at === 0 ? "-" : "") ?? plain(value);
}
