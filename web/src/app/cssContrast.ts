// cssContrast — a small, dependency-free evaluator for the CSS color values
// globals.css declares, so contrast tests can measure the colors the browser
// will actually paint instead of a hand-copied hex table that drifts.
//
// It understands exactly what the token blocks use: hex, rgb()/rgba(),
// `transparent`, `var(--x[, fallback])` and `color-mix(in srgb, …)` (nested),
// with color-mix's alpha handling as CSS Color 5 specifies it (premultiplied
// interpolation; percentages that sum under 100% scale the result's alpha),
// and the relative `oklch(from <color> L C H[ / A])` the usage bars' tones
// use (L a number, a percentage or `l`; C a number, `c` or
// `min(c, <number>)`; H a number or `h`; A a number from 0 to 1 or a
// percentage, the origin's alpha when absent). A relative color outside
// sRGB throws: browsers map it into gamut in ways that differ, so a token
// must stay inside.
// Anything else throws, so a token written in a new syntax fails the test
// loudly rather than being skipped. Test-only: nothing in the app imports it.

export type RGBA = [number, number, number, number];
export type RGB = [number, number, number];
export type Theme = Record<string, string>;

/** The custom properties declared directly in one top-level block of `css`. */
export function blockDeclarations(css: string, selector: string): Theme {
  const start = css.indexOf(`\n${selector} {`);
  if (start < 0) throw new Error(`no top-level "${selector} {" block`);
  const body = css.slice(css.indexOf("{", start) + 1, css.indexOf("\n}", start));
  const out: Theme = {};
  // Comments first: they may contain `;` and `--words`.
  const clean = body.replace(/\/\*[\s\S]*?\*\//g, "");
  for (const m of clean.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/gi)) {
    out[m[1]] = m[2].replace(/\s+/g, " ").trim();
  }
  return out;
}

/** fleet's two themes: dark is the `:root` default, light overlays it. */
export function themesFrom(css: string): { dark: Theme; light: Theme } {
  const root = blockDeclarations(css, ":root");
  const light = blockDeclarations(css, ':root[data-theme="light"]');
  return { dark: { ...root }, light: { ...root, ...light } };
}

/** Split on commas that are not inside parentheses. */
function splitTopLevel(s: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let cur = "";
  for (const ch of s) {
    if (ch === "(") depth++;
    if (ch === ")") depth--;
    if (ch === "," && depth === 0) {
      parts.push(cur.trim());
      cur = "";
    } else cur += ch;
  }
  parts.push(cur.trim());
  return parts;
}

/** `name(args)` when the whole string is one call, else null. */
function call(s: string): { name: string; args: string } | null {
  const m = /^([a-z-]+)\(([\s\S]*)\)$/i.exec(s.trim());
  if (!m) return null;
  // Reject "a(...) b(...)" — the closing paren must match the first open.
  let depth = 0;
  for (let i = m[1].length; i < s.trim().length; i++) {
    const ch = s.trim()[i];
    if (ch === "(") depth++;
    if (ch === ")") depth--;
    if (depth === 0 && i < s.trim().length - 1) return null;
  }
  return { name: m[1].toLowerCase(), args: m[2] };
}

function hex(h: string): RGBA {
  let x = h.slice(1);
  if (x.length === 3 || x.length === 4) x = [...x].map((c) => c + c).join("");
  const n = (i: number) => parseInt(x.slice(i, i + 2), 16) / 255;
  return [n(0), n(2), n(4), x.length === 8 ? n(6) : 1];
}

/**
 * rgb()/rgba() in comma or space syntax, each channel a number (0-255) or a
 * percentage, alpha a number (0-1) or a percentage. Wrong arity or a
 * component that is not a finite number throws: a NaN channel would make
 * every ratio NaN, and `NaN < min` is false, so a broken token would pass.
 * Out-of-range values clamp, as CSS does.
 */
function rgbComponents(value: string, args: string): RGBA {
  const bad = () => new Error(`unsupported color value: ${value}`);
  // The two grammars the browser accepts, never mixed: legacy commas
  // `r, g, b[, a]`, or modern spaces with an optional slash `r g b[ / a]`.
  let parts: string[];
  if (args.includes(",")) {
    if (args.includes("/")) throw bad();
    parts = args.split(",").map((p) => p.trim());
    if (parts.some((p) => p === "" || /\s/.test(p))) throw bad();
    // Legacy syntax: the three channels are all numbers or all percentages.
    if (new Set(parts.slice(0, 3).map((p) => p.endsWith("%"))).size > 1) throw bad();
  } else {
    const [rgb, alpha, ...rest] = args.split("/");
    if (rest.length) throw bad();
    parts = rgb.trim().split(/\s+/).filter(Boolean);
    if (parts.length !== 3) throw bad();
    if (alpha !== undefined) {
      const a = alpha.trim();
      if (!a || /\s/.test(a)) throw bad();
      parts.push(a);
    }
  }
  if (parts.length !== 3 && parts.length !== 4) throw bad();
  const num = (s: string, scale: number): number => {
    const pct = s.endsWith("%");
    const n = Number(pct ? s.slice(0, -1) : s);
    // A CSS <number>: digits with an optional fraction that has digits after
    // the dot ("255." is not one), or ".5", with an optional exponent.
    if (!/^[+-]?(\d+(\.\d+)?|\.\d+)(e[+-]?\d+)?%?$/i.test(s) || !Number.isFinite(n)) {
      throw new Error(`unsupported color value: ${value}`);
    }
    return Math.min(Math.max(pct ? (n / 100) * scale : n, 0), scale);
  };
  return [num(parts[0], 255) / 255, num(parts[1], 255) / 255, num(parts[2], 255) / 255, parts[3] ? num(parts[3], 1) : 1];
}

// OKLab (Björn Ottosson's matrices, as CSS Color 4 uses them) for oklch().
const toLinear = (c: number) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
const fromLinear = (c: number) => (c <= 0.0031308 ? 12.92 * c : 1.055 * c ** (1 / 2.4) - 0.055);

/** An sRGB color as OKLCH: lightness 0-1, chroma, hue in degrees. */
export function toOklch([r, g, b]: RGB): [number, number, number] {
  const [R, G, B] = [r, g, b].map(toLinear);
  const l = Math.cbrt(0.4122214708 * R + 0.5363325363 * G + 0.0514459929 * B);
  const m = Math.cbrt(0.2119034982 * R + 0.6806995451 * G + 0.1073969566 * B);
  const s = Math.cbrt(0.0883024619 * R + 0.2817188376 * G + 0.6299787005 * B);
  const L = 0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s;
  const a = 1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s;
  const bb = 0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s;
  return [L, Math.hypot(a, bb), ((Math.atan2(bb, a) * 180) / Math.PI + 360) % 360];
}

/** OKLCH back to sRGB channels, unclamped (outside 0-1 is out of gamut). */
export function fromOklch(L: number, C: number, H: number): RGB {
  const a = C * Math.cos((H * Math.PI) / 180);
  const b = C * Math.sin((H * Math.PI) / 180);
  const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3;
  return [
    4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s,
    -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s,
    -0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s,
  ].map(fromLinear) as RGB;
}

/** `oklch(from <color> L C H[ / A])`, the forms resolveColor's header lists. */
function relativeOklch(value: string, args: string, theme: Theme, seen: string[]): RGBA {
  const bad = () => new Error(`unsupported color value: ${value}`);
  const m = /^from\s+([\s\S]+?)\s+(\S+)\s+(min\(\s*c\s*,\s*[\d.]+\s*\)|\S+)\s+([^\s/]+)(?:\s*\/\s*(\S+))?$/.exec(args.trim());
  if (!m) throw bad();
  const origin = resolveColor(m[1], theme, seen);
  const [l0, c0, h0] = toOklch([origin[0], origin[1], origin[2]]);
  const number = (s: string) => {
    if (!/^(\d+(\.\d+)?|\.\d+)$/.test(s)) throw bad();
    return Number(s);
  };
  const L = m[2] === "l" ? l0 : m[2].endsWith("%") ? number(m[2].slice(0, -1)) / 100 : number(m[2]);
  const cap = /^min\(\s*c\s*,\s*([\d.]+)\s*\)$/.exec(m[3]);
  const C = m[3] === "c" ? c0 : cap ? Math.min(c0, number(cap[1])) : number(m[3]);
  const H = m[4] === "h" ? h0 : number(m[4]);
  let alpha = origin[3];
  if (m[5] !== undefined) {
    alpha = m[5].endsWith("%") ? number(m[5].slice(0, -1)) / 100 : number(m[5]);
    if (alpha > 1) throw bad();
  }
  const rgb = fromOklch(L, C, H);
  if (rgb.some((ch) => ch < -0.001 || ch > 1.001)) throw new Error(`${value} is outside sRGB for this theme`);
  return [...rgb.map((ch) => Math.min(Math.max(ch, 0), 1)), alpha] as RGBA;
}

/** Resolve a CSS color value against a theme's custom properties. */
export function resolveColor(value: string, theme: Theme, seen: string[] = []): RGBA {
  const v = value.trim();
  // CSS hex is 3, 4, 6 or 8 digits; a 5- or 7-digit typo is invalid CSS and
  // must fail here, not be read as some opaque color.
  if (/^#(?:[0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})$/i.test(v)) return hex(v);
  if (v === "transparent") return [0, 0, 0, 0];
  const c = call(v);
  if (!c) throw new Error(`unsupported color value: ${v}`);
  if (c.name === "var") {
    const [name, ...fallback] = splitTopLevel(c.args);
    if (seen.includes(name)) throw new Error(`var() cycle through ${name}`);
    const decl = theme[name];
    if (decl !== undefined) return resolveColor(decl, theme, [...seen, name]);
    if (fallback.length) return resolveColor(fallback.join(","), theme, seen);
    throw new Error(`undefined custom property ${name}`);
  }
  if (c.name === "rgb" || c.name === "rgba") return rgbComponents(v, c.args);
  if (c.name === "oklch") return relativeOklch(v, c.args, theme, seen);
  if (c.name === "color-mix") {
    const args = splitTopLevel(c.args);
    if (args.length !== 3) throw new Error(`unsupported color value: ${v}`);
    const [space, a, b] = args;
    if (space.replace(/\s+/g, " ") !== "in srgb") throw new Error(`color-mix space ${space} unsupported`);
    const stop = (s: string): { color: string; pct: number | null } => {
      const m = /^([\s\S]*?)\s+(\d+(?:\.\d+)?)%$/.exec(s.trim());
      return m ? { color: m[1], pct: Number(m[2]) / 100 } : { color: s.trim(), pct: null };
    };
    const s1 = stop(a);
    const s2 = stop(b);
    // CSS rejects a percentage over 100% and a pair that sums to 0%.
    if ((s1.pct ?? 0) > 1 || (s2.pct ?? 0) > 1) throw new Error(`unsupported color value: ${v}`);
    let p1 = s1.pct ?? (s2.pct === null ? 0.5 : 1 - s2.pct);
    let p2 = s2.pct ?? 1 - p1;
    const sum = p1 + p2;
    if (!(sum > 0)) throw new Error(`unsupported color value: ${v}`);
    const alphaScale = sum < 1 ? sum : 1;
    p1 /= sum;
    p2 /= sum;
    const c1 = resolveColor(s1.color, theme, seen);
    const c2 = resolveColor(s2.color, theme, seen);
    const alpha = c1[3] * p1 + c2[3] * p2;
    if (alpha === 0) return [0, 0, 0, 0];
    const ch = (i: number) => (c1[i] * c1[3] * p1 + c2[i] * c2[3] * p2) / alpha;
    return [ch(0), ch(1), ch(2), alpha * alphaScale];
  }
  throw new Error(`unsupported color function ${c.name}()`);
}

/** Paint `top` (possibly translucent) over an opaque color. */
export function over(top: RGBA, under: RGB): RGB {
  const a = top[3];
  return [0, 1, 2].map((i) => top[i] * a + under[i] * (1 - a)) as RGB;
}

/** Paint layers bottom-to-top over an opaque backdrop. */
export function paint(backdrop: RGB, ...layers: RGBA[]): RGB {
  return layers.reduce<RGB>((acc, layer) => over(layer, acc), backdrop);
}

function luminance([r, g, b]: RGB): number {
  const lin = (c: number) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
  return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

/** WCAG 2.x contrast ratio between two opaque colors. */
export function contrastRatio(a: RGB, b: RGB): number {
  if (![...a, ...b].every(Number.isFinite)) throw new Error(`contrast of a non-finite color: ${a} / ${b}`);
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

export function toHex([r, g, b]: RGB): string {
  return `#${[r, g, b].map((c) => Math.round(c * 255).toString(16).padStart(2, "0")).join("")}`;
}
