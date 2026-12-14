import { readFileSync } from "node:fs";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import { contrastRatio, paint, resolveColor, themesFrom, toHex, type RGB, type Theme } from "./cssContrast";

/**
 * The categorical chart palette (--chart-series-1..8), the "Other" neutral
 * and the no-price-data hatch, as globals.css declares them, against the
 * panel a chart sits on (.section: --gradient-surface-panel), in both
 * themes. A mark that identifies a series is a graphic, so 3:1 (WCAG
 * 1.4.11). The hue separation (CVD and normal-vision delta E between
 * neighbouring slots, slot 8 back to slot 1 included) was measured with the
 * dataviz skill's validate_palette.js; the values are in the globals.css
 * comment. This test keeps a retuned token or surface from dropping a slot
 * under 3:1 unnoticed.
 *
 * The backdrops: in the dark theme the panel's two stops are translucent
 * over the page, which never leaves --color-bg .. --color-surface-2, so a
 * mark is checked over bg, surface-1 and surface-2. In the light theme the
 * panel runs from surface-1 to surface-2 mixed half with white, both opaque.
 */

const css = readFileSync(join(import.meta.dirname ?? __dirname, "globals.css"), "utf8");
const themes = themesFrom(css);
const GRAPHIC = 3;

const backdrops: Record<"dark" | "light", string[]> = {
  dark: ["var(--color-bg)", "var(--color-surface-1)", "var(--color-surface-2)"],
  light: ["var(--color-surface-1)", "color-mix(in srgb, var(--color-surface-2) 50%, #fff)"],
};

const marks = [
  ...Array.from({ length: 8 }, (_, i) => `--chart-series-${i + 1}`),
  "--chart-other",
  "--chart-hatch-line",
];

function solid(value: string, theme: Theme): RGB {
  return paint([0, 0, 0], resolveColor(value, theme));
}

describe("the chart palette", () => {
  for (const mode of ["dark", "light"] as const) {
    const theme = themes[mode];
    it(`${mode}: every series, Other and the hatch keep 3:1 on the panel`, () => {
      const failures: string[] = [];
      for (const mark of marks) {
        for (const backdrop of backdrops[mode]) {
          const under = solid(backdrop, theme);
          const fg = paint(under, resolveColor(`var(${mark})`, theme));
          const ratio = contrastRatio(fg, under);
          if (ratio < GRAPHIC) failures.push(`${mark} ${toHex(fg)} on ${backdrop} ${toHex(under)}: ${ratio.toFixed(2)}:1`);
        }
      }
      expect(failures).toEqual([]);
    });

    it(`${mode}: the eight series are eight colours, and none is the Other grey`, () => {
      const hexes = marks.slice(0, 9).map((m) => resolveColor(`var(${m})`, theme).slice(0, 3).join(","));
      expect(new Set(hexes).size).toBe(9);
    });
  }

  it("the series hues are declared for each theme, not inherited", () => {
    for (let i = 1; i <= 8; i++) {
      expect(themes.dark[`--chart-series-${i}`]).toMatch(/^#[0-9a-f]{6}$/);
      expect(themes.light[`--chart-series-${i}`]).toMatch(/^#[0-9a-f]{6}$/);
      expect(themes.light[`--chart-series-${i}`]).not.toBe(themes.dark[`--chart-series-${i}`]);
    }
  });
});
