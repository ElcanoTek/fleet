import { describe, expect, it, vi } from "vitest";
import {
  CADENCE_PRESETS,
  cadenceInSentence,
  cadencePhrase,
  cadenceSummary,
  draftPrompt,
  draftTitle,
  initialSelection,
  matchingConnectors,
  optionalSelection,
  PATROL_GOALS,
  type LaunchpadConnector,
} from "./launchpadModel";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { parsePatrolCron } from "@/app/shared/lib/patrolSchedule";

// The Patrol Launchpad's pure half (docs/PATROL-LAUNCHPAD.md): goal↔connector
// matching, the connector set a patrol chat persists, and the template draft
// the wizard launches when the assistant is not asked to write one.

const gmail: LaunchpadConnector = { name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true };
const deals: LaunchpadConnector = { name: "dealdesk", display_name: "Deal Desk", description: "PMP deal management", category: "deal-management" };
const setup: LaunchpadConnector = { name: "trade", display_name: "Trade Desk", description: "DSP campaigns", status: "needs_setup" };
const always: LaunchpadConnector = { name: "files", display_name: "Files", always_on: true, enabled: true };

const goal = (id: string) => PATROL_GOALS.find((g) => g.id === id)!;

describe("launchpadModel", () => {
  it("matches a goal to the connectors that can serve it, never to one that needs setup", () => {
    expect(matchingConnectors(goal("inbox"), [gmail, deals, setup]).map((c) => c.name)).toEqual(["gmail"]);
    expect(matchingConnectors(goal("deals"), [gmail, deals, setup]).map((c) => c.name)).toEqual(["dealdesk"]);
    expect(matchingConnectors(goal("anomalies"), [gmail])).toEqual([]);
  });

  it("pre-ticks what a new chat would have on, and persists only optional, usable picks", () => {
    expect(initialSelection([gmail, deals, setup, always])).toEqual(["gmail", "files"]);
    expect(optionalSelection([gmail, deals, setup, always], ["gmail", "dealdesk", "trade", "files"])).toEqual([
      "gmail",
      "dealdesk",
    ]);
  });

  it("names the patrol from its goals", () => {
    expect(draftTitle([])).toBe("My patrol");
    expect(draftTitle(["inbox"])).toBe("Inbox patrol");
    expect(draftTitle(["spend", "deals"])).toBe("Deals & spend patrol");
    expect(draftTitle(["deals", "spend", "inbox"])).toBe("Deals, spend & more patrol");
  });

  it("writes a template draft that names the tools per check and says what is missing", () => {
    const text = draftPrompt({
      goals: ["deals", "inbox", "anomalies"],
      notes: "Watch the Acme deals closely.",
      connectors: [gmail, deals, setup],
      selected: ["gmail", "dealdesk", "trade"],
      mode: "suggest",
      cadenceLabel: "Weekday mornings, UTC",
    });
    expect(text).toContain("**Mission**");
    expect(text).toMatch(/1\. Check every active deal.*how to fix it\. Use Deal Desk\./);
    expect(text).toMatch(/2\. Scan new email.*next step\. Use Gmail\./);
    expect(text).toMatch(/3\. .*broken feed\. If no connector can do this, tell me once that it needs a database/);
    // No clause starts in lower case after a full stop (QA #2102 A10).
    expect(text).not.toMatch(/\. [a-z(]/);
    expect(text).toContain("4. Watch the Acme deals closely.");
    expect(text).toContain("stage each one for my approval");
    expect(text).toContain("Tools switched on for this patrol: Gmail and Deal Desk.");
    expect(text).not.toContain("Trade Desk");
    expect(text).toContain("Schedule: Weekday mornings, UTC.");
  });

  it("states each autonomy mode's boundary", () => {
    const base = { goals: ["inbox"], notes: "", connectors: [gmail], selected: ["gmail"], cadenceLabel: "" };
    expect(draftPrompt({ ...base, mode: "report" })).toContain("Never change anything");
    expect(draftPrompt({ ...base, mode: "act" })).toContain("list every action you took");
    expect(draftPrompt({ ...base, mode: "autonomous" })).toContain("Autonomous mode is on");
  });

  it("offers only cadences that read in words and sit well above the server's five-minute floor", () => {
    for (const p of CADENCE_PRESETS) {
      expect(describeCronExpression(p.cron), p.cron).not.toBe("");
      expect(parsePatrolCron(p.cron).frequency, p.cron).not.toBe("minutes");
    }
  });

  // QA #2102 A10: the template speaks as the person throughout, as their
  // own notes and its other lines do.
  it("speaks as the person in every line", () => {
    const text = draftPrompt({
      goals: PATROL_GOALS.map((g) => g.id),
      notes: "",
      connectors: [gmail],
      selected: ["gmail"],
      mode: "report",
      cadenceLabel: "",
    });
    expect(text).not.toMatch(/the person|they should know|they start/);
    expect(text).toContain("a starting threshold I can change");
    expect(text).toContain("data files I depend on");
    expect(text).toContain("Brief me on the day ahead");
    expect(text).toContain("the key metrics I track");
  });

  // QA #2102 A12: the schedule as words, for a line of its own and for the
  // middle of a sentence; the zone only where a time of day needs it.
  it("words a schedule for a line of its own and for a sentence", () => {
    expect(cadenceSummary("0 8 * * 1-5", "Europe/Kiev")).toBe("At 8:00, Monday to Friday · Europe/Kiev");
    expect(cadenceInSentence("0 8 * * 1-5", "Europe/Kiev")).toBe("at 8:00, Monday to Friday (Europe/Kiev time)");
    expect(cadenceSummary("0 */2 * * *", "Europe/Kiev")).toBe("Every 2 hours, around the clock");
    expect(cadenceInSentence("0 * * * *", "Europe/Kiev")).toBe("every hour, around the clock");
    // A custom schedule, in words.
    expect(cadenceSummary("30 7 * * *", "UTC")).toBe("At 07:30 · UTC");
    expect(cadenceInSentence("30 7 * * *", "UTC")).toBe("at 07:30 (UTC time)");
    expect(cadenceInSentence("*/15 * * * *", "Europe/Kiev")).toBe("every 15 minutes");
    // No words for it: the expression itself.
    expect(cadenceSummary("@daily", "Europe/Kiev")).toBe("@daily · Europe/Kiev");
    expect(cadenceInSentence("@daily", "Europe/Kiev")).toBe("on the schedule @daily (Europe/Kiev time)");
    for (const p of CADENCE_PRESETS) {
      expect(cadencePhrase(p.cron), p.id).toMatch(/^[a-z]/);
    }
  });

  // QA #2102 A9/A10: es and pt get the whole template in their language, and
  // a patrol name with its capital only at the start.
  for (const [lang, headings, title, sentence] of [
    ["es", ["**Misión**", "**En cada ejecución**", "**Informe**", "**Límites**"], "Patrulla de acuerdos y gasto", "a las 8:00, de lunes a viernes (hora de Europe/Madrid)"],
    ["pt", ["**Missão**", "**Em cada execução**", "**Relatório**", "**Limites**"], "Patrulha de negócios e gastos", "às 8:00, de segunda a sexta-feira (hora de Europe/Lisbon)"],
  ] as const) {
    it(`${lang}: translates the template's headings, the name and the schedule`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const model = await import("./launchpadModel");
        const text = model.draftPrompt({ goals: ["deals"], notes: "", connectors: [deals], selected: ["dealdesk"], mode: "suggest", cadenceLabel: "" });
        for (const h of headings) expect(text).toContain(h);
        expect(text).not.toMatch(/\*\*(Mission|Report|Boundaries)\*\*/);
        expect(model.draftTitle(["deals", "spend"])).toBe(title);
        expect(model.cadenceInSentence("0 8 * * 1-5", lang === "es" ? "Europe/Madrid" : "Europe/Lisbon")).toBe(sentence);
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }

  // QA #2102 follow-up: three tools were listed as "Gmail, Deal Desk and
  // Files" in every language, glued with commas and a translated "and";
  // each language writes its own list now.
  for (const [lang, line] of [
    ["en", "Tools switched on for this patrol: Gmail, Deal Desk, and Files."],
    ["es", "Herramientas activadas para esta patrulla: Gmail, Deal Desk y Files."],
    ["pt", "Ferramentas ativadas para esta patrulha: Gmail, Deal Desk e Files."],
  ] as const) {
    it(`${lang}: lists three switched-on tools as the language writes a list`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const model = await import("./launchpadModel");
        const text = model.draftPrompt({ goals: ["inbox"], notes: "", connectors: [gmail, deals, always], selected: ["gmail", "dealdesk", "files"], mode: "suggest", cadenceLabel: "" });
        expect(text).toContain(line);
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});
