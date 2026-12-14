import { readFileSync } from "node:fs";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import { blockDeclarations, contrastRatio, fromOklch, over, resolveColor, themesFrom, toHex, type RGB, type Theme } from "../cssContrast";

// Spend & Budgets' bars split into a tasks part and a chat part (#2105 QA),
// two tones of the bar's hue. A part is a graphical object a reader must
// tell apart, so each tone keeps 3:1 against the panel the chart sits on
// and against the other tone, in both themes. The panel is a gradient
// (--gradient-surface-panel), so both of its ends are measured: in dark mode
// two translucent washes over the page (over both the darker and the lighter
// colour of the page's own gradient), in light mode two opaque colours.
//
// The bar's hue is the deployment's (a bundle's primary and accent), so the
// tones are a fixed OKLCH lightness with a chroma cap, in an @supports block
// for browsers with relative colours; the :root values are hex fallbacks.
// Both are measured here: the fallbacks on fleet's palette, the relative
// tones on every hue a bundle could choose. The panel is fleet's own surface
// in both (a bundle that also repaints the background is not re-measured).

const css = readFileSync(join(import.meta.dirname ?? __dirname, "..", "globals.css"), "utf8");
const themes = themesFrom(css);

const opaque = (value: string, theme: Theme, under: RGB = [0, 0, 0]): RGB => over(resolveColor(value, theme), under);

function panelEnds(mode: "dark" | "light", theme: Theme): RGB[] {
  const panel = theme["--gradient-surface-panel"];
  expect(panel, "--gradient-surface-panel is declared").toMatch(/^linear-gradient\(/);
  // linear-gradient(165deg, <from>, <to>): the two colour stops.
  const stops = topLevelArgs(panel.slice("linear-gradient(".length, -1)).slice(1);
  expect(stops).toHaveLength(2);
  if (mode === "light") return stops.map((stop) => opaque(stop, theme));
  return ["var(--color-bg)", "var(--color-surface-1)"].flatMap((page) =>
    stops.map((stop) => opaque(stop, theme, opaque(page, theme))),
  );
}

// topLevelArgs splits a CSS function's arguments on the commas outside
// parentheses.
function topLevelArgs(args: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let cur = "";
  for (const ch of args) {
    if (ch === "(") depth++;
    if (ch === ")") depth--;
    if (ch === "," && depth === 0) {
      out.push(cur.trim());
      cur = "";
    } else cur += ch;
  }
  out.push(cur.trim());
  return out;
}

// The @supports block that holds the relative tones: its condition and its
// two theme blocks' declarations.
const SUPPORTS = "@supports (color: oklch(from";
function relativeTones(): { condition: string; dark: Theme; light: Theme } {
  const start = css.indexOf(`\n${SUPPORTS}`);
  expect(start, "the relative tones' @supports block").toBeGreaterThan(0);
  const open = css.indexOf("{", start);
  let depth = 0;
  let end = open;
  for (; end < css.length; end++) {
    if (css[end] === "{") depth++;
    if (css[end] === "}" && --depth === 0) break;
  }
  // Its body, one level out, reads like the top-level theme blocks.
  const body = `\n${css.slice(open + 1, end).replace(/\n {2}/g, "\n")}`;
  return {
    condition: css.slice(start + 1, open).trim(),
    dark: blockDeclarations(body, ":root"),
    light: blockDeclarations(body, ':root[data-theme="light"]'),
  };
}

const GRAPHIC = 3;
const MODES = ["dark", "light"] as const;

function expectTones(mode: "dark" | "light", theme: Theme, what: string) {
  // Opaque, so what is measured is what is painted, over either panel end.
  for (const token of ["--usage-split-task", "--usage-split-chat"]) {
    expect(resolveColor(`var(${token})`, theme)[3], `${what}: ${mode} ${token} is opaque`).toBe(1);
  }
  const task = opaque("var(--usage-split-task)", theme);
  const chat = opaque("var(--usage-split-chat)", theme);
  for (const [i, end] of panelEnds(mode, theme).entries()) {
    expect(contrastRatio(task, end), `${what}: ${mode} tasks ${toHex(task)} on panel end ${i} ${toHex(end)}`).toBeGreaterThanOrEqual(GRAPHIC);
    expect(contrastRatio(chat, end), `${what}: ${mode} chat ${toHex(chat)} on panel end ${i} ${toHex(end)}`).toBeGreaterThanOrEqual(GRAPHIC);
  }
  expect(contrastRatio(task, chat), `${what}: ${mode} tasks ${toHex(task)} against chat ${toHex(chat)}`).toBeGreaterThanOrEqual(GRAPHIC);
}

// Brands a bundle might ship: the ones a mix toward white or black failed
// (yellow, teal, orange, green, navy), then every hue at several chromas
// and lightnesses (each in sRGB), with an accent of the same colour.
const NAMED: Record<string, [string, string]> = {
  yellow: ["#f5c518", "#ffd84d"],
  teal: ["#14b8a6", "#5eead4"],
  navy: ["#1e3a8a", "#2563eb"],
  orange: ["#f97316", "#fb923c"],
  green: ["#16a34a", "#22c55e"],
  grey: ["#808080", "#808080"],
  // A bundle colour may be translucent; the tones stay opaque.
  "translucent yellow": ["#f5c51880", "#ffd84d80"],
  black: ["#000000", "#000000"],
  white: ["#ffffff", "#ffffff"],
};
const SWEPT: [string, string][] = [];
for (let h = 0; h < 360; h += 3) {
  for (const l of [0.3, 0.6, 0.85]) {
    for (const c of [0.03, 0.06, 0.1, 0.15]) {
      const rgb = fromOklch(l, c, h);
      if (rgb.every((ch) => ch >= 0 && ch <= 1)) SWEPT.push([toHex(rgb), toHex(rgb)]);
    }
  }
}

describe("the tasks and chat parts of a usage bar", () => {
  it.each(MODES)("keep 3:1 against the panel and each other with the fallback tones, %s", (mode) => {
    expectTones(mode, themes[mode], "fallback");
  });

  it.each(MODES)("keep 3:1 against the panel and each other on every brand hue, %s", (mode) => {
    const tones = relativeTones()[mode];
    expect(tones["--usage-split-task"], "a relative tasks tone").toMatch(/^oklch\( ?from /);
    expect(tones["--usage-split-chat"], "a relative chat tone").toMatch(/^oklch\( ?from /);
    // Every hue the sweep reaches, not only a few brands.
    expect(SWEPT.length).toBeGreaterThan(300);
    for (const [name, [primary, accent]] of [...Object.entries(NAMED), ...SWEPT.map((p) => [p[0], p] as const)]) {
      // resolveColor throws on a tone outside sRGB, where browsers differ.
      expectTones(mode, { ...themes[mode], ...tones, "--color-primary": primary, "--color-accent": accent }, name);
    }
  });

  it.each(MODES)("show fleet's own palette the same with relative colours or without, %s", (mode) => {
    const relative = { ...themes[mode], ...relativeTones()[mode] };
    for (const token of ["--usage-split-task", "--usage-split-chat"]) {
      expect(toHex(opaque(`var(${token})`, relative)), token).toBe(toHex(opaque(`var(${token})`, themes[mode])));
    }
  });

  it("are relative only where the browser computes the exact form", () => {
    // The @supports condition names oklch(from …) with the min(c, …) cap,
    // so a browser that parses neither keeps the fallbacks instead of
    // dropping the bars' colour.
    const { condition, dark, light } = relativeTones();
    // The origin is a color-mix(), as the tones' origin is once var() is
    // substituted, and the alpha is forced opaque, as theirs is.
    expect(condition).toMatch(/^@supports \(color: oklch\(from color-mix\(in srgb, [^)]+\) [\d.]+ min\(c, [\d.]+\) h \/ 1\)\)$/);
    for (const value of [...Object.values(dark), ...Object.values(light)]) {
      expect(value).toMatch(/^oklch\( ?from .+ [\d.]+ min\(c, [\d.]+\) h \/ 1 ?\)$/);
    }
  });

  it("are declared for both themes, not inherited from the dark one", () => {
    const light = blockDeclarations(css, ':root[data-theme="light"]');
    expect(light["--usage-split-task"]).toMatch(/^#/);
    expect(light["--usage-split-chat"]).toMatch(/^#/);
    expect(Object.keys(relativeTones().light).sort()).toEqual(["--usage-split-chat", "--usage-split-task"]);
  });

  it("keep that contrast on the bar whose details are showing, and its ring keeps 3:1", () => {
    // The active row is marked with a ring, not a tint under the parts (a
    // 16% tint took the chat tone below 3:1 and the muted share below 4.5:1).
    const rules = [...css.matchAll(/\.usage-bar-row\[data-active\]\s*\{([^}]*)\}/g)].map((m) => m[1]);
    expect(rules.length).toBeGreaterThan(0);
    for (const rule of rules) expect(rule).not.toMatch(/background/);
    const ring = /outline:\s*1px solid (var\(--[a-z-]+\))/.exec(rules.join(""))?.[1];
    expect(ring, "the active row's ring colour").toBeDefined();
    for (const mode of MODES) {
      for (const [i, end] of panelEnds(mode, themes[mode]).entries()) {
        const colour = opaque(ring!, themes[mode], end);
        expect(contrastRatio(colour, end), `${mode} ring ${toHex(colour)} on panel end ${i}`).toBeGreaterThanOrEqual(GRAPHIC);
      }
    }
  });
});
