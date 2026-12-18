import { afterEach, expect, it, vi } from "vitest";
import es from "./es.json";
import pt from "./pt.json";

afterEach(() => {
  window.history.replaceState({}, "", "/");
  vi.resetModules();
});

for (const language of ["es", "pt"] as const) {
  it(`${language}: translates only owned enum labels and retains unknown values`, async () => {
    window.history.replaceState({}, "", `/?lang=${language}`);
    vi.resetModules();
    const { memoryKindLabel, budgetScopeLabel, budgetWindowLabel, warningSeverityLabel, messageRoleLabel, usageSourceLabel } = await import("./ownedLabels");
    const { runStateLabel } = await import("@/app/shared/ui/StatusChip");
    const taskStateLabel = (value: string) => runStateLabel(value, "task");
    expect(memoryKindLabel("preference")).toBe(language === "es" ? "preferencia" : "preferência");
    expect(memoryKindLabel("fact")).toBe(language === "es" ? "hecho" : "facto");
    expect(budgetScopeLabel("user")).toBe(language === "es" ? "usuario" : "utilizador");
    expect(budgetWindowLabel("month")).toBe(language === "es" ? "mes" : "mês");
    expect(warningSeverityLabel("warning")).toBe(language === "es" ? "advertencia" : "aviso");
    expect(messageRoleLabel("assistant")).toBe(language === "es" ? "asistente" : "assistente");
    expect(usageSourceLabel("tasks")).toBe(language === "es" ? "tareas" : "tarefas");
    expect(taskStateLabel("running")).not.toBe("running");
    for (const label of [memoryKindLabel, budgetScopeLabel, budgetWindowLabel, warningSeverityLabel, messageRoleLabel, usageSourceLabel, taskStateLabel]) {
      expect(label("Customer custom value {0}")).toBe("Customer custom value {0}");
      expect(label("constructor")).toBe("constructor");
    }
    // A valid word in another enum must not be translated outside its field.
    expect(budgetWindowLabel("preference")).toBe("preference");
  });
}

// Every value of each enum the analytics panels show has a label, and in
// es/pt that label is the catalog's translation, never the English value
// (#2105 QA: Team Adoption showed "power", "regular" and "light"). The typed
// maps make a missing value a typecheck error; this pins the translations.
const BUDGET_SCOPES = ["user", "key", "project"] as const;
const BUDGET_WINDOWS = ["day", "week", "month"] as const;
const USAGE_SOURCES = ["tasks", "chat", "accounts"] as const;

for (const language of ["es", "pt"] as const) {
  it(`${language}: every engagement tier, budget scope, window and status and report source has a translated label`, async () => {
    window.history.replaceState({}, "", `/?lang=${language}`);
    vi.resetModules();
    const labels = await import("./ownedLabels");
    const { translate } = await import(".");
    const catalog: Record<string, string> = language === "es" ? es : pt;
    // A word the catalogs translate per noun ("ok\u0004budget", FU-39) is
    // looked up with the noun the vocabulary names.
    const vocabularies: [string, readonly string[], (value: never) => string, string?][] = [
      ["engagement tier", labels.ENGAGEMENT_TIERS, labels.engagementTierLabel, "user"],
      ["budget status", labels.BUDGET_STATES, labels.budgetStateLabel, "budget"],
      ["budget scope", BUDGET_SCOPES, labels.budgetScopeLabel],
      ["budget window", BUDGET_WINDOWS, labels.budgetWindowLabel],
      ["report source", USAGE_SOURCES, labels.usageSourceLabel],
    ];
    for (const [name, values, label, noun] of vocabularies) {
      for (const value of values) {
        const shown = label(value as never);
        const source = noun && Object.hasOwn(catalog, `${value}\u0004${noun}`) ? `${value}\u0004${noun}` : value;
        expect(Object.hasOwn(catalog, source), `${name} ${value} has a ${language} catalog entry`).toBe(true);
        expect(shown, `${name} ${value}`).toBe(translate(language, source));
        // "chat" is the same word in Spanish and Portuguese.
        if (value !== "chat") expect(shown, `${name} ${value} is not left in English`).not.toBe(value);
      }
    }
    // The tier words match the engagement note under the leaderboard.
    const note = translate(language, "Engagement buckets by share of days active: power ≥ 50%, regular ≥ 20%, light below. Tokens count prompt + completion across chat and scheduled tasks.");
    for (const tier of labels.ENGAGEMENT_TIERS) expect(note).toContain(labels.engagementTierLabel(tier));
  });
}
