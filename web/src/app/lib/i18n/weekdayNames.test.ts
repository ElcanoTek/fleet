import { afterEach, describe, expect, it, vi } from "vitest";

// Weekday and month names in Spanish and Portuguese (QA #2102 follow-up):
// both languages write them in lower case inside a sentence ("A las 09:00,
// de lunes a viernes", "em janeiro"), and capitalise one only where it starts
// the text: a heading, a list item, a tooltip ("Lunes, 14 dic"). English
// reads as it did. Each case loads the modules in its language, as a page
// load with ?lang= does.

afterEach(() => {
  window.history.replaceState({}, "", "/");
  vi.useRealTimers();
  vi.resetModules();
});

type Lang = "en" | "es" | "pt";

async function load(lang: Lang) {
  window.history.replaceState({}, "", `/?lang=${lang}`);
  vi.resetModules();
  const [cron, launchpad, patrolSchedule, chartAxis, messageTime, upcoming, patrolsView, patrolsDialog] = await Promise.all([
    import("@/app/shared/lib/cron"),
    import("@/app/launchpad/launchpadModel"),
    import("@/app/shared/lib/patrolSchedule"),
    import("@/app/orchestrator/chartAxis"),
    import("@/app/chat/ui/MessageTime"),
    import("@/app/orchestrator/UpcomingPanel"),
    import("@/app/patrols/PatrolsView"),
    import("@/app/chat/ui/PatrolsDialog"),
  ]);
  return { ...cron, ...launchpad, ...patrolSchedule, ...chartAxis, ...messageTime, ...upcoming, ...patrolsView, ...patrolsDialog };
}

// Every name the language has for a weekday or a month, with a capital.
function capitalisedNames(lang: Lang): string[] {
  const names: string[] = [];
  for (let d = 0; d < 7; d++) {
    for (const weekday of ["long", "short"] as const) {
      names.push(new Intl.DateTimeFormat(lang, { weekday, timeZone: "UTC" }).format(Date.UTC(2023, 0, 1 + d)));
    }
  }
  for (let m = 0; m < 12; m++) {
    for (const month of ["long", "short"] as const) {
      names.push(new Intl.DateTimeFormat(lang, { month, timeZone: "UTC" }).format(Date.UTC(2023, m, 1)));
    }
  }
  return [...new Set(names.map((n) => n.replace(/\.$/, "")).map((n) => n.charAt(0).toLocaleUpperCase(lang) + n.slice(1)))];
}

// The schedule described in words, as every surface shows it: the patrol
// bar, the Patrols page, the Launchpad, the Operations Center's tasks and
// Upcoming chips, the schedule picker and the approval cards.
const DESCRIBED: Array<[string, Record<Lang, string>]> = [
  // A single day, by number and by name.
  ["0 9 * * 1", { en: "At 09:00, only on Monday", es: "A las 09:00, solo: lunes", pt: "Às 09:00, apenas: segunda-feira" }],
  ["0 9 * * SAT", { en: "At 09:00, only on Saturday", es: "A las 09:00, solo: sábado", pt: "Às 09:00, apenas: sábado" }],
  // A range, by number and by name.
  ["0 9 * * 1-5", { en: "At 09:00, Monday through Friday", es: "A las 09:00, de lunes a viernes", pt: "Às 09:00, de segunda-feira a sexta-feira" }],
  ["30 8 * * MON-FRI", { en: "At 08:30, Monday through Friday", es: "A las 08:30, de lunes a viernes", pt: "Às 08:30, de segunda-feira a sexta-feira" }],
  // A list.
  ["0 13 * * 1,4", { en: "At 13:00, only on Monday and Thursday", es: "A las 13:00, solo: lunes y jueves", pt: "Às 13:00, apenas: segunda-feira e quinta-feira" }],
  // Months: one, by number and by name, a range and a list.
  ["0 9 1 1 *", { en: "At 09:00, on the 1st of the month, in January", es: "A las 09:00, el 1 de cada mes, en enero", pt: "Às 09:00, no dia 1 de cada mês, em janeiro" }],
  ["0 9 * DEC *", { en: "At 09:00, in December", es: "A las 09:00, en diciembre", pt: "Às 09:00, em dezembro" }],
  ["0 9 1 6-8 *", { en: "At 09:00, on the 1st of the month, June through August", es: "A las 09:00, el 1 de cada mes, de junio a agosto", pt: "Às 09:00, no dia 1 de cada mês, de junho a agosto" }],
  ["0 9 * 3,9 *", { en: "At 09:00, in March and September", es: "A las 09:00, en marzo y septiembre", pt: "Às 09:00, em março e setembro" }],
  // A day of the month or a weekday, in one month.
  ["0 9 1 4 1", { en: "At 09:00, on the 1st of the month or only on Monday, in April", es: "A las 09:00, el 1 de cada mes o solo: lunes, en abril", pt: "Às 09:00, no dia 1 de cada mês ou apenas: segunda-feira, em abril" }],
];

// Every weekday and month shape the describer words, for the guard below.
const GRID = [
  ...[0, 1, 2, 3, 4, 5, 6].map((d) => `0 9 * * ${d}`),
  ...["SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"].map((d) => `0 9 * * ${d}`),
  "0 9 * * 1-5", "0 9 * * 0-6", "0 9 * * SUN-SAT", "0 9 * * 1,3,5", "0 9 * * 0,6", "0 9,13 * * 2,4",
  ...Array.from({ length: 12 }, (_, m) => `0 9 * ${m + 1} *`),
  ...["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"].map((m) => `0 9 1 ${m} *`),
  "0 9 * 1-3 *", "0 9 * 4,8,12 *", "0 9 1 1 1", "*/15 * * 2 1-5", "0 */2 * 11 6",
];

describe.each(["en", "es", "pt"] as const)("%s", (lang) => {
  it.each(DESCRIBED)("describes %s with its weekday and month names as the language writes them in a sentence", async (cron, want) => {
    const m = await load(lang);
    expect(m.describeCronExpression(cron)).toBe(want[lang]);
  });

  it("never capitalises a weekday or month name after the start of a description", async () => {
    const m = await load(lang);
    const names = capitalisedNames(lang).filter((n) => n !== n.toLocaleLowerCase(lang));
    for (const cron of GRID) {
      const out = m.describeCronExpression(cron);
      expect(out, cron).not.toBe("");
      // English names keep their capital everywhere; that is how English writes them.
      if (lang === "en") continue;
      for (const name of names) {
        expect(out.slice(1), `${cron} → ${out}`).not.toMatch(new RegExp(`(^|[^\\p{L}])${name}($|[^\\p{L}])`, "u"));
      }
    }
  });

  it("keeps the schedule in lower case inside a sentence and on a line of its own", async () => {
    const m = await load(lang);
    const want = {
      en: ["at 09:00, only on Tuesday (Europe/Madrid time)", "At 09:00, only on Tuesday · Europe/Madrid", "At 09:00, on the 1st of the month or only on Monday"],
      es: ["a las 09:00, solo: martes (hora de Europe/Madrid)", "A las 09:00, solo: martes · Europe/Madrid", "A las 09:00, el 1 de cada mes o solo: lunes"],
      pt: ["às 09:00, apenas: terça-feira (hora de Europe/Madrid)", "Às 09:00, apenas: terça-feira · Europe/Madrid", "Às 09:00, no dia 1 de cada mês ou apenas: segunda-feira"],
    }[lang];
    expect(m.cadenceInSentence("0 9 * * 2", "Europe/Madrid")).toBe(want[0]);
    expect(m.cadenceSummary("0 9 * * 2", "Europe/Madrid")).toBe(want[1]);
    expect(m.formatCompactCronCadence("0 9 1 * 1")).toBe(want[2]);
  });

  // A label that starts with a weekday capitalises it, and only there. The
  // dates come from Intl, so the expected text is Intl's own with a first
  // capital where that is the point: an ICU update to a name or a separator
  // is not this test's business. Our own wording is exact.
  type Labels = Awaited<ReturnType<typeof load>>;
  const cap = (s: string) => s.charAt(0).toLocaleUpperCase(lang) + s.slice(1);
  const monday = new Date(2026, 11, 14, 9, 5, 9);
  const LABELS: Array<[string, (m: Labels) => string, () => string]> = [
    // A day button's own name in the schedule picker, standing alone (the catalog's).
    ["a day button", (m) => m.PATROL_WEEKDAYS[0].long, () => ({ en: "Monday", es: "Lunes", pt: "Segunda-feira" })[lang]],
    // The Upcoming list's day heading (Operations Center).
    ["an Upcoming day heading", (m) => m.dayLabel(monday), () => cap(monday.toLocaleDateString(lang, { weekday: "long", month: "short", day: "numeric" }))],
    // A column of the Upcoming week board.
    ["an Upcoming week column", (m) => m.weekDayName(monday), () => cap(monday.toLocaleDateString(lang, { weekday: "short" }))],
    // A chart column's tooltip title (Analytics).
    [
      "a chart tooltip",
      (m) => m.formatSlotDate("2026-11-30", "day"),
      () => cap(new Intl.DateTimeFormat(lang, { weekday: "short", day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(Date.UTC(2026, 10, 30))),
    ],
    // A chat message's time, in full in its tooltip.
    [
      "a message time's tooltip",
      (m) => m.formatMessageTimeFull(monday.getTime()),
      () =>
        cap(
          monday.toLocaleString(lang, {
            weekday: "short",
            year: "numeric",
            month: "short",
            day: "numeric",
            hour: "numeric",
            minute: "2-digit",
            second: "2-digit",
            timeZoneName: "short",
          }),
        ),
    ],
    // A patrol's run earlier this week, on the Patrols page.
    [
      "a patrol run's line",
      (m) => m.runWhen(new Date(2026, 11, 7, 8, 0).getTime() / 1000, new Date()),
      () => {
        const run = new Date(2026, 11, 7, 8, 0);
        return `${cap(run.toLocaleDateString(lang, { weekday: "short" }))} ${run.toLocaleTimeString(lang, { hour: "2-digit", minute: "2-digit", hour12: false })}`;
      },
    ],
    // A one-off patrol on another day: the weekday continues the line, so it
    // keeps Intl's lower case.
    [
      "a one-off patrol's line",
      (m) => m.formatRunOnce(0, Math.floor(monday.getTime() / 1000)),
      () =>
        ({ en: "Runs once · ", es: "Se ejecuta una vez · ", pt: "Executa uma vez · " })[lang] +
        new Date(Math.floor(monday.getTime() / 1000) * 1000).toLocaleString(lang, { weekday: "short", hour: "numeric", minute: "2-digit" }),
    ],
  ];
  it.each(LABELS)("writes %s in the language, its weekday capitalised only where it starts the text", async (_, label, want) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(2026, 11, 10, 12, 0)); // a Thursday
    const m = await load(lang);
    expect(label(m)).toBe(want());
  });
});
