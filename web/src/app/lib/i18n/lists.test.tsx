import { afterEach, expect, it, vi } from "vitest";
import { render } from "@testing-library/react";
import { useBrowserLocale } from "@/test/browserLocale";

// A list is written the interface language's way, whatever the browser's
// language: English's comma before "and", none before Spanish "y" or
// Portuguese "e", and Spanish's "e" before an "i" sound (QA #2102).
afterEach(() => {
  window.history.replaceState({}, "", "/");
  vi.resetModules();
});

it.each([
  ["en", "Gmail", "Gmail and Drive", "Gmail, Drive, and Slack", "Madrid and Ibiza", "Gmail, Drive, or Slack"],
  ["es", "Gmail", "Gmail y Drive", "Gmail, Drive y Slack", "Madrid e Ibiza", "Gmail, Drive o Slack"],
  ["pt", "Gmail", "Gmail e Drive", "Gmail, Drive e Slack", "Madrid e Ibiza", "Gmail, Drive ou Slack"],
])("writes a list in %s, in a German browser", async (language, one, two, three, ibiza, either) => {
  useBrowserLocale("de-DE");
  window.history.replaceState({}, "", `/?lang=${language}`);
  vi.resetModules();
  const { formatList } = await import("./index");
  const { richList } = await import("./rich");
  expect(formatList([])).toBe("");
  expect(formatList(["Gmail"])).toBe(one);
  expect(formatList(["Gmail", "Drive"])).toBe(two);
  expect(formatList(["Gmail", "Drive", "Slack"])).toBe(three);
  expect(formatList(["Madrid", "Ibiza"])).toBe(ibiza);
  expect(formatList(["Gmail", "Drive", "Slack"], "disjunction")).toBe(either);
  // The same list with React nodes for items, each kept as it was given.
  const { container } = render(<p>{richList([<b key="g">Gmail</b>, "Drive", <i key="s">Slack</i>])}</p>);
  expect(container.textContent).toBe(three);
  expect(container.querySelector("b")?.textContent).toBe("Gmail");
  expect(container.querySelector("i")?.textContent).toBe("Slack");
});

// richList does not know its nodes' words, so Spanish's joiner stays the
// plain "o": an index laid out as the item ("7 u 8") must not pick "u".
it("keeps a Spanish list of nodes on the plain joiner, however long", async () => {
  window.history.replaceState({}, "", "/?lang=es");
  vi.resetModules();
  const { richList } = await import("./rich");
  const items = ["a", "b", "c", "d", "e", "f", "g", "h", "i"].map((letter) => <b key={letter}>{letter}</b>);
  const { container } = render(<p>{richList(items, "disjunction")}</p>);
  expect(container.textContent).toBe("a, b, c, d, e, f, g, h o i");
});
