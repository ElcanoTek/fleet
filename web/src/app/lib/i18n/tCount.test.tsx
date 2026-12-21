import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render } from "@testing-library/react";

// tCount and richCount are the one place a count chooses between a message's
// one-form and its other-form (FU-60): exactly 1 takes the one-form, every
// other count (0, 2, 1.5) the other-form, in each interface language, and
// the values fill whichever form is chosen.
afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

async function i18n(lang: string) {
  window.history.replaceState(null, "", `/?lang=${lang}`);
  vi.resetModules();
  return { ...(await import("./index")), ...(await import("./rich")) };
}

const cases: [string, Record<0 | 1 | 2, string>][] = [
  ["en", { 0: "0 results", 1: "1 result", 2: "2 results" }],
  ["es", { 0: "0 resultados", 1: "1 resultado", 2: "2 resultados" }],
  ["pt", { 0: "0 resultados", 1: "1 resultado", 2: "2 resultados" }],
];

describe("tCount", () => {
  it.each(cases)("takes the one-form only for exactly 1 (%s)", async (lang, want) => {
    const { tCount } = await i18n(lang);
    for (const n of [0, 1, 2] as const) expect(tCount(n, "1 result", "{0} results")).toBe(want[n]);
  });

  it.each([
    ["en", ["1 shared file will stop being shared too.", "2 shared files will stop being shared too."]],
    ["es", ["1 archivo compartido también dejará de compartirse.", "2 archivos compartidos también dejarán de compartirse."]],
    ["pt", ["1 arquivo compartilhado também deixará de ser compartilhado.", "2 arquivos compartilhados também deixarão de ser compartilhados."]],
  ])("chooses the whole sentence, verb included (%s)", async (lang, [one, two]) => {
    const { tCount } = await i18n(lang);
    const text = (n: number) => tCount(n, "1 shared file will stop being shared too.", "{0} shared files will stop being shared too.");
    expect(text(1)).toBe(one);
    expect(text(2)).toBe(two);
  });

  it("fills either form from the same values, and shows n when none are given", async () => {
    const { tCount } = await i18n("es");
    expect(tCount(1, "1 of {1} selected", "{0} of {1} selected", [1, 5])).toBe("1 de 5 seleccionado");
    expect(tCount(3, "1 of {1} selected", "{0} of {1} selected", [3, 5])).toBe("3 de 5 seleccionados");
    expect(tCount(2, "Every minute", "Every {0} minutes")).toBe("Cada 2 minutos");
    expect(tCount(1, "Every minute", "Every {0} minutes")).toBe("Cada minuto");
  });

  // The Portuguese catalog is Brazilian Portuguese (#2463), whose plural rules
  // put 0 and 1.5 in "one", but countForm keeps European Portuguese's rule,
  // exactly 1, as docs/LOCALIZATION.md says ("Portuguese: a Brazilian catalog
  // with three European rules"). This fails when countForm or the platform's
  // rules change, so that section changes with them.
  it("puts 0 and a fraction in the Portuguese other-form, by European Portuguese's rule rather than Intl's Brazilian one", async () => {
    const { countForm, tCount } = await i18n("pt");
    for (const n of [0, 0.5, 1, 1.5, 2]) {
      expect(countForm(n, "one", "other"), `${n}`).toBe(new Intl.PluralRules("pt-PT").select(n) === "one" ? "one" : "other");
    }
    for (const locale of ["pt", "pt-BR"]) {
      expect([0, 0.5, 1.5].map((n) => new Intl.PluralRules(locale).select(n)), locale).toEqual(["one", "one", "one"]);
    }
    expect(tCount(1.5, "1 result", "{0} results", ["1,5"])).toBe("1,5 resultados");
  });
});

// Six one-forms numbered their placeholders apart from their other-forms
// ("1 result for “{0}”" beside "{0} results for “{1}”"), so their sites
// chose by hand. Renumbered to the other-form's placeholders, they go
// through tCount with the same values, and read exactly as before.
describe("tCount with a one-form renumbered to its other-form", () => {
  const pairs: [string, string, string, Record<"en" | "es" | "pt", [string, string]>][] = [
    ["1 result for “{1}”", "{0} results for “{1}”", "pacing", {
      en: ["1 result for “pacing”", "2 results for “pacing”"],
      es: ["1 resultado para «pacing»", "2 resultados para «pacing»"],
      pt: ["1 resultado para «pacing»", "2 resultados para «pacing»"],
    }],
    ["a one-shot timer in 1 second (title \"{1}\")", "a one-shot timer in {0} seconds (title \"{1}\")", "Check", {
      en: ["a one-shot timer in 1 second (title \"Check\")", "a one-shot timer in 2 seconds (title \"Check\")"],
      es: ["un temporizador de una sola ejecución en 1 segundo (título «Check»)", "un temporizador de una sola ejecución en 2 segundos (título «Check»)"],
      pt: ["um temporizador de execução única daqui a 1 segundo (título «Check»)", "um temporizador de execução única daqui a 2 segundos (título «Check»)"],
    }],
    ["1 seat · {1}% adoption", "{0} seats · {1}% adoption", "50", {
      en: ["1 seat · 50% adoption", "2 seats · 50% adoption"],
      es: ["1 plaza · 50 % de adopción", "2 plazas · 50 % de adopción"],
      pt: ["1 lugar · 50% de adoção", "2 lugares · 50% de adoção"],
    }],
    ["1 card waiting {1}", "{0} cards waiting {1}", "2h", {
      en: ["1 card waiting 2h", "2 cards waiting 2h"],
      es: ["1 tarjeta en espera 2h", "2 tarjetas en espera 2h"],
      pt: ["1 cartão aguardando 2h", "2 cartões aguardando 2h"],
    }],
    ["1 chat · active {1}", "{0} chats · active {1}", "5m ago", {
      en: ["1 chat · active 5m ago", "2 chats · active 5m ago"],
      es: ["1 chat · activo 5m ago", "2 chats · activo 5m ago"],
      pt: ["1 chat · ativo 5m ago", "2 chats · ativo 5m ago"],
    }],
    ["1 connector matches in {1}", "{0} connectors match in {1}", "SSPs", {
      en: ["1 connector matches in SSPs", "2 connectors match in SSPs"],
      es: ["1 conector coincide en SSPs", "2 conectores coinciden en SSPs"],
      pt: ["1 conector corresponde em SSPs", "2 conectores correspondem em SSPs"],
    }],
  ];

  it.each(["en", "es", "pt"] as const)("reads as the hand-chosen pair did, at 1 and 2 (%s)", async (lang) => {
    const { tCount } = await i18n(lang);
    for (const [one, other, value, want] of pairs) {
      expect([1, 2].map((n) => tCount(n, one, other, [n, value]))).toEqual(want[lang]);
    }
  });
});

describe("richCount", () => {
  it.each([
    ["en", "1 of these is shared with Elcano", "2 of these are shared with Elcano"],
    ["es", "1 de estas está compartida con Elcano", "2 de estas están compartidas con Elcano"],
    ["pt", "1 destas está compartilhada com Elcano", "2 destas estão compartilhadas com Elcano"],
  ])("chooses the form by count and fills it with elements (%s)", async (lang, one, two) => {
    const { richCount } = await i18n(lang);
    const node = (n: number) => richCount(n, "{0} of these is shared with {1}", "{0} of these are shared with {1}", n, <strong>Elcano</strong>);
    expect(render(<p>{node(1)}</p>).container.textContent).toBe(one);
    cleanup();
    const { container } = render(<p>{node(2)}</p>);
    expect(container.textContent).toBe(two);
    expect(container.querySelector("strong")?.textContent).toBe("Elcano");
  });

  it("shows n when no values are given", async () => {
    const { richCount } = await i18n("en");
    expect(render(<p>{richCount(0, "1 result", "{0} results")}</p>).container.textContent).toBe("0 results");
  });
});
