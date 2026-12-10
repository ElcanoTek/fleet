import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import postcss from "postcss";
import { describe, expect, it } from "vitest";

// The stacking layers (globals.css, docs/WEB-UI-RULES.md "Layers").
//
// Between 640 and 900px wide the expanded sidebar floats over the page on a
// scrim at z-[380]/z-[390], and every DialogShell dialog sat at z-50: a
// dialog opened from the sidebar (Delete, Share, Transfer, a project's
// dialogs, the bulk delete...) was drawn behind it, and the sidebar's scrim
// took the clicks meant for its buttons. Only the dialogs that had asked for
// a "rail" layer of their own were above it. The order is now one scale of
// tokens, the sidebar below every dialog and menu by construction, and these
// tests keep it that way: the order itself, Flag's overlay components on it,
// and the full-screen overlays they can read (one-line `fixed inset-0`
// classes in .tsx files, `position: fixed; inset: 0` rules in stylesheets)
// on or above the dialog layer, but for the ones named below. A class list
// built over several lines or an inline style is not read: DialogShell's is
// pinned by DialogShell.test.tsx. The browser check is
// web/e2e/mocked/sidebar-overlay-dialogs.spec.ts.

const APP_DIR = import.meta.dirname ?? __dirname;
const SRC_DIR = join(APP_DIR, "..");
const GLOBALS_CSS = join(APP_DIR, "globals.css");
const UI_DIR = join(SRC_DIR, "components", "ui");

const css = postcss.parse(readFileSync(GLOBALS_CSS, "utf8"));

function readLayers(): Map<string, number> {
  const layers = new Map<string, number>();
  css.walkDecls(/^--layer-/, (decl) => {
    const rule = decl.parent;
    if (rule?.type !== "rule" || (rule as postcss.Rule).selector !== ":root") return;
    layers.set(decl.prop, Number(decl.value));
  });
  return layers;
}

function zIndexOf(selector: string): number {
  let value: number | undefined;
  css.walkRules((rule) => {
    if (rule.selector !== selector) return;
    rule.walkDecls("z-index", (decl) => {
      value = Number(decl.value);
    });
  });
  if (value === undefined) throw new Error(`no z-index for ${selector} in globals.css`);
  return value;
}

const layers = readLayers();
const layer = (name: string): number => {
  const value = layers.get(`--layer-${name}`);
  if (value === undefined || Number.isNaN(value)) throw new Error(`--layer-${name} is not a number in :root`);
  return value;
};

// A Tailwind z-index utility's value: z-50, z-[1100], z-(--layer-dialog) or
// z-[calc(var(--layer-popover)+1)].
const Z_CLASS = /(?<![\w-])z-(?:(\d+)|\[(\d+)\]|\((--layer-[\w-]+)\)|\[calc\(var\((--layer-[\w-]+)\)\+(\d+)\)\])(?=[\s"'`]|$)/g;
function zValues(line: string): Array<{ text: string; value: number }> {
  const out: Array<{ text: string; value: number }> = [];
  for (const m of line.matchAll(Z_CLASS)) {
    const [text, bare, bracket, token, calcToken, calcPlus] = m;
    const value =
      bare !== undefined
        ? Number(bare)
        : bracket !== undefined
          ? Number(bracket)
          : token !== undefined
            ? layer(token.replace(/^--layer-/, ""))
            : layer(calcToken.replace(/^--layer-/, "")) + Number(calcPlus);
    out.push({ text, value });
  }
  return out;
}

function walk(dir: string, ext: string, out: string[] = []): string[] {
  for (const entry of readdirSync(dir)) {
    if (entry === "node_modules") continue;
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) walk(full, ext, out);
    else if (entry.endsWith(ext) && !entry.includes(".test.")) out.push(full);
  }
  return out;
}

// A CSS z-index value: a number or var(--layer-x).
function cssZ(value: string): number {
  const token = /^var\((--layer-[\w-]+)\)$/.exec(value.trim());
  return token ? layer(token[1].replace(/^--layer-/, "")) : Number(value);
}

// The stylesheet's full-screen overlays drawn below the dialog layer, each
// named with its z-index and why it stays there.
const CSS_OVERLAYS_BELOW_DIALOG: Record<string, number> = {
  // The Operations Center's dialogs (task, log). Above the sidebar and the
  // labels; its confirm dialog (.modal-overlay.confirm-overlay, 1100) is
  // ordered against them, so they keep their number.
  ".modal-overlay": 1000,
  // The shared page's background picture, behind the page and click-through.
  "body:has(> .shared-page)::before": -1,
};

describe("stacking layers", () => {
  it("declares the layers in :root, lowest to highest", () => {
    const order = ["sidebar-scrim", "sidebar", "dialog", "dialog-stacked", "popover", "toast"];
    expect([...layers.keys()].sort()).toEqual(order.map((name) => `--layer-${name}`).sort());
    const values = order.map(layer);
    // Strictly increasing: each layer paints above the one before it.
    expect(values).toEqual([...values].sort((a, b) => a - b));
    expect(new Set(values).size).toBe(values.length);
  });

  it("draws the labels beside the floating sidebar above it and below every dialog", () => {
    for (const selector of [".conv-tooltip", ".rail-tip"]) {
      const z = zIndexOf(selector);
      expect(z, selector).toBeGreaterThan(layer("sidebar"));
      expect(z, selector).toBeLessThan(layer("dialog"));
    }
  });

  it("keeps the toasts of the Operations Center on the toast layer", () => {
    const values: string[] = [];
    css.walkRules(".toast-container", (rule) => {
      rule.walkDecls("z-index", (decl) => {
        values.push(decl.value);
      });
    });
    expect(values).toEqual(["var(--layer-toast)"]);
  });

  // Flag's overlay components portal to <body> with a z-index of their own.
  // A fresh `npx shadcn add` brings the registry's value back, which is below
  // the sidebar: a Sheet or Select opened from it would be drawn behind it.
  it.each([
    ["dialog.tsx", "dialog"],
    ["alert-dialog.tsx", "dialog"],
    ["sheet.tsx", "dialog"],
    ["popover.tsx", "popover"],
    ["select.tsx", "popover"],
    ["dropdown-menu.tsx", "popover"],
    ["tooltip.tsx", "popover"],
  ])("puts Flag's %s on the %s layer", (file, name) => {
    const found = readFileSync(join(UI_DIR, file), "utf8").split("\n").flatMap(zValues);
    expect(found.length, `${file} sets no z-index`).toBeGreaterThan(0);
    for (const { text, value } of found) expect(value, `${file}: ${text}`).toBe(layer(name));
  });

  it("knows every Flag component that portals out of the page", () => {
    const portalled = readdirSync(UI_DIR)
      .filter((file) => file.endsWith(".tsx") && !file.includes(".test."))
      .filter((file) => readFileSync(join(UI_DIR, file), "utf8").includes("Portal"))
      .sort();
    // A new one needs a row in the table above.
    expect(portalled).toEqual(
      ["alert-dialog.tsx", "dialog.tsx", "dropdown-menu.tsx", "popover.tsx", "select.tsx", "sheet.tsx", "tooltip.tsx"],
    );
  });

  // A full-screen overlay (a `fixed inset-0` scrim or wrapper) is a dialog.
  // One drawn below the sidebar's layer is covered by the sidebar where it
  // floats, and the sidebar's scrim takes its clicks: that was the bug. Only
  // the sidebar's own scrims sit lower, on purpose. This reads one source
  // line at a time: `fixed`, `inset-0` and the `z-` class must share a line.
  it("puts no one-line fixed inset-0 overlay below the dialog layer but the sidebar's scrims", () => {
    const files = walk(SRC_DIR, ".tsx");
    expect(files.length).toBeGreaterThan(100);
    const offenders: string[] = [];
    let overlays = 0;
    for (const file of files) {
      readFileSync(file, "utf8")
        .split("\n")
        .forEach((line, i) => {
          if (!/(^|[\s"'`])fixed(?=[\s"'`]|$)/.test(line) || !/(^|[\s"'`])inset-0(?=[\s"'`]|$)/.test(line)) return;
          for (const { text, value } of zValues(line)) {
            overlays++;
            if (value >= layer("dialog") || text === "z-(--layer-sidebar-scrim)") continue;
            offenders.push(`${relative(SRC_DIR, file)}:${i + 1} ${text}`);
          }
        });
    }
    // Guards the scan itself: the sidebar's scrims and the pickers match it.
    expect(overlays).toBeGreaterThan(5);
    expect(offenders).toEqual([]);
  });

  // The same rule for the stylesheets: a rule with `position: fixed` that
  // covers the viewport (`inset: 0`, or all four sides at 0) is a full-screen
  // overlay. Those below the dialog layer must be the ones named above, at
  // the value named; one missing its z-index counts as below.
  it("names every full-screen stylesheet overlay below the dialog layer", () => {
    const zero = (value: string | undefined) =>
      value !== undefined && value.trim().split(/\s+/).every((part) => /^0(px|rem|%)?$/.test(part));
    const files = walk(SRC_DIR, ".css");
    expect(files).toContain(GLOBALS_CSS);
    const below: Record<string, number> = {};
    let overlays = 0;
    for (const file of files) {
      postcss.parse(readFileSync(file, "utf8")).walkRules((rule) => {
        const decls = new Map<string, string>();
        rule.each((node) => {
          if (node.type === "decl") decls.set(node.prop, node.value);
        });
        if (decls.get("position") !== "fixed") return;
        const sides = ["top", "right", "bottom", "left"].map((side) => decls.get(side));
        if (!zero(decls.get("inset")) && !sides.every(zero)) return;
        overlays++;
        const z = decls.has("z-index") ? cssZ(decls.get("z-index") as string) : Number.NEGATIVE_INFINITY;
        if (z >= layer("dialog")) return;
        below[rule.selector.replace(/\s+/g, " ")] = z;
      });
    }
    // Guards the scan itself: the two named overlays and the pickers' scrim.
    expect(overlays).toBeGreaterThanOrEqual(3);
    expect(below).toEqual(CSS_OVERLAYS_BELOW_DIALOG);
    // The Operations Center's dialogs still clear the sidebar.
    expect(below[".modal-overlay"]).toBeGreaterThan(layer("sidebar"));
  });
});
