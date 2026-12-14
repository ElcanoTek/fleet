import { describe, expect, it } from "vitest";

import { contrastRatio, fromOklch, resolveColor, toOklch } from "./cssContrast";

// The evaluator must fail loudly on anything the browser would reject, or a
// typo'd token passes the contrast suites while the page falls back to some
// other color.
describe("resolveColor", () => {
  it.each(["#abc", "#abcd", "#aabbcc", "#aabbccdd"])("reads the legal hex length %s", (hex) => {
    expect(() => resolveColor(hex, {})).not.toThrow();
  });

  it.each(["#ab", "#abcde", "#aabbccd", "#aabbccddee"])("rejects the illegal hex length %s", (hex) => {
    expect(() => resolveColor(hex, {})).toThrow(/unsupported color value/);
  });

  it.each([
    ["rgb(255, 0, 0)", [1, 0, 0, 1]],
    ["rgba(0, 0, 61, 0.05)", [0, 0, 61 / 255, 0.05]],
    ["rgb(100% 0% 0%)", [1, 0, 0, 1]],
    ["rgb(0 0 0 / 50%)", [0, 0, 0, 0.5]],
    ["rgb(.5e2% 0 0)", [0.5, 0, 0, 1]],
    // Modern syntax may mix units; legacy alpha may be a percentage.
    ["rgb(100% 0 0)", [1, 0, 0, 1]],
    ["rgba(100%, 0%, 0%, 50%)", [1, 0, 0, 0.5]],
  ] as const)("reads %s", (value, want) => {
    const got = resolveColor(value, {});
    want.forEach((w, i) => expect(got[i]).toBeCloseTo(w));
  });

  it.each([
    "rgb(255, 0)",
    "rgb(1, 2, 3, 4, 5)",
    "rgb(red, 0, 0)",
    "rgb(1e, 0, 0)",
    "rgba(0, 0, 0, NaN)",
    // Mixed or missing separators, which the browser rejects.
    "rgb(0, 0, 0 / 50%)",
    "rgb(0 0, 0)",
    "rgb(0 0 0 0)",
    "rgb(0 0 0 / 50% / 1)",
    "rgb(0 0 0 /)",
    "rgb(0, 0 0)",
    // Legacy commas with mixed channel units.
    "rgb(100%, 0, 0)",
    "rgba(255, 0%, 0, 0.5)",
    // Not CSS numbers.
    "rgb(255., 0, 0)",
    "rgb(0 0 0 / 1.)",
    "rgb(0x10, 0, 0)",
  ])(
    "rejects the malformed %s",
    (value) => {
      expect(() => resolveColor(value, {})).toThrow(/unsupported color value/);
    },
  );

  it.each([
    "color-mix(in srgb, #fff 120%, #000)",
    "color-mix(in srgb, #fff 0%, #000 0%)",
    "color-mix(in srgb, #fff)",
    "color-mix(in srgb, #fff, #000, #888)",
    "color-mix(in oklch, #fff, #000)",
  ])("rejects the color-mix the browser would reject or this evaluator cannot read: %s", (value) => {
    expect(() => resolveColor(value, {})).toThrow();
  });

  it("mixes in srgb with CSS Color 5's alpha rule", () => {
    expect(resolveColor("color-mix(in srgb, #ffffff 50%, #000000)", {}).slice(0, 3)).toEqual([0.5, 0.5, 0.5]);
    // Percentages summing under 100% scale the result's alpha.
    expect(resolveColor("color-mix(in srgb, #000 20%, transparent 30%)", {})[3]).toBeCloseTo(0.2);
  });

  it("refuses to measure a non-finite color", () => {
    expect(() => contrastRatio([Number.NaN, 0, 0], [1, 1, 1])).toThrow(/non-finite/);
  });

  it("reads #rgba with its alpha", () => {
    expect(resolveColor("#0008", {})[3]).toBeCloseTo(0x88 / 255);
  });

  it("reads a relative oklch() as CSS Color 5 computes it", () => {
    // OKLCH of pure red is about L 0.628, C 0.258, H 29.2 (CSS Color 4's
    // sample); its own channels give red back.
    const [l, c, h] = toOklch([1, 0, 0]);
    expect([l, c, h].map((x) => Number(x.toFixed(3)))).toEqual([0.628, 0.258, 29.234]);
    const red = resolveColor("oklch(from #ff0000 l c h)", {});
    expect(red.map((x) => Number(x.toFixed(4)))).toEqual([1, 0, 0, 1]);
    // A fixed lightness and a chroma cap keep the hue: a grey of the same L
    // when the cap is 0, and the origin's alpha.
    const grey = resolveColor("oklch(from #ff000080 0.5 min(c, 0) h)", {});
    expect(grey[0]).toBeCloseTo(grey[1], 6);
    expect(grey[3]).toBeCloseTo(0x80 / 255);
    expect(toOklch([grey[0], grey[1], grey[2]])[0]).toBeCloseTo(0.5, 6);
    const capped = resolveColor("oklch(from var(--x) 0.6 min(c, 0.05) h)", { "--x": "#ff0000" });
    const [, cc, hh] = toOklch([capped[0], capped[1], capped[2]]);
    expect(cc).toBeCloseTo(0.05, 4);
    expect(hh).toBeCloseTo(29.234, 1);
    expect(toOklch(fromOklch(0.7, 0.1, 200))[2]).toBeCloseTo(200, 3);
    // An alpha after the slash replaces the origin's.
    expect(resolveColor("oklch(from #ff000080 0.5 min(c, 0) h / 1)", {})[3]).toBe(1);
    expect(resolveColor("oklch(from #ff0000 l c h / 50%)", {})[3]).toBeCloseTo(0.5);
  });

  it.each([
    // Out of sRGB: browsers map it into gamut differently.
    "oklch(from #ff0000 0.95 c h)",
    "oklch(from #ff0000 l c)",
    "oklch(from #ff0000 l max(c, 0.1) h)",
    "oklch(from #ff0000 l c h / 2)",
    "oklch(from #ff0000 l c h / )",
    "oklch(0.5 0.1 200)",
  ])("rejects the relative oklch() it cannot read or the browser may map: %s", (value) => {
    expect(() => resolveColor(value, {})).toThrow();
  });
});
