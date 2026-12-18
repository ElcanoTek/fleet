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
    ["pt", ["1 ficheiro partilhado também deixará de ser partilhado.", "2 ficheiros partilhados também deixarão de ser partilhados."]],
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

  it("puts a fraction in the other-form, as English, Spanish and European Portuguese do", async () => {
    const { countForm, tCount } = await i18n("pt");
    expect(countForm(1.5, "one", "other")).toBe("other");
    expect(tCount(1.5, "1 result", "{0} results", ["1,5"])).toBe("1,5 resultados");
  });
});

describe("richCount", () => {
  it.each([
    ["en", "1 of these is shared with Elcano", "2 of these are shared with Elcano"],
    ["es", "1 de estas está compartida con Elcano", "2 de estas están compartidas con Elcano"],
    ["pt", "1 destas está partilhada com Elcano", "2 destas estão partilhadas com Elcano"],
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
