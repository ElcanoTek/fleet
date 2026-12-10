import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";

/**
 * A row or a card that opens something is not itself a control.
 *
 * The Background tasks list made each table row a <tr role="button"> and each
 * phone card a <button>, with the row's tag chips and run, edit, stop and
 * delete buttons inside (the card's as spans wearing role="button"). A
 * control inside a button cannot be reached by assistive technology (axe
 * nested-interactive, WCAG 4.1.2), and a row's name cannot hold every word
 * the row shows (label-content-name-mismatch, WCAG 2.5.3). The pattern now is
 * TableRow's (components/ui/table.tsx): pass `interactive` and mark the one
 * control that names the row `data-row-primary`; a click elsewhere on the row
 * is handed to it (lib/clickRowPrimary.ts; a card built the same way calls
 * clickRowPrimary itself). This guard keeps the old pattern out: no element
 * wears role="button" (a <button> is always there to use), no row is a Tab
 * stop or takes a role of its own, and every `interactive` row, and every
 * element whose onClick is clickRowPrimary, holds its primary control (or a
 * component of the same file that renders one), so the click it hands on has
 * somewhere to go. A file below may hold a role="button" or a row with a role
 * or tabIndex, only as many as listed, and the entry says why a <button> or a
 * primary control would not do (a row of an ARIA grid, which moves the focus
 * between its own cells, would be one). e2e/mocked/a11y.spec.ts runs axe over
 * the list itself.
 */

const SRC_DIR = join(import.meta.dirname ?? __dirname, "..");

// path (relative to src) → how many role="button" elements and rows with a
// role or tabIndex it may write, and why. None today.
const ALLOWED: Record<string, { roleButtons: number; rowsWithRole: number; why: string }> = {};

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      if (name === "highlight" || name === "fonts" || name === "generated") continue;
      sources(path, out);
    } else if (/\.tsx$/.test(name) && !/\.test\.tsx$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

function count(code: string, pattern: RegExp): number {
  return code.match(pattern)?.length ?? 0;
}

// The components a file declares that render a primary control: the nearest
// `function Name` or `const Name =` above each data-row-primary.
function primaryComponents(code: string): string[] {
  const names = new Set<string>();
  for (const m of code.matchAll(/data-row-primary/g)) {
    const decls = [...code.slice(0, m.index).matchAll(/\b(?:function|const)\s+([A-Z]\w*)/g)];
    const last = decls.at(-1);
    if (last) names.add(last[1]);
  }
  return [...names];
}

// Each clickable row or card in a file, from its opening tag to its closing
// one (rows and cards do not nest), so the primary check is per row, not per
// file: a second table without a primary control in a file that has one is
// still caught.
function clickables(code: string): { tag: string; body: string }[] {
  const out: { tag: string; body: string }[] = [];
  for (const m of code.matchAll(/<(TableRow)\b[^>]*\binteractive\b|<(\w+)\b[^>]*\bonClick=\{clickRowPrimary\}/g)) {
    const tag = m[1] ?? m[2];
    const end = code.indexOf(`</${tag}>`, m.index);
    out.push({ tag, body: code.slice(m.index, end < 0 ? undefined : end) });
  }
  return out;
}

describe("clickable rows", () => {
  it("no element wears role=\"button\", no row is a Tab stop, and a clickable row or card holds its primary control", () => {
    const found: Record<string, { roleButtons: number; rowsWithRole: number }> = {};
    const wrong: string[] = [];
    let clickableRows = 0;
    for (const file of [...sources(join(SRC_DIR, "app")), ...sources(join(SRC_DIR, "components"))]) {
      // Code only, not mentions in comments.
      const code = readFileSync(file, "utf8").replace(/\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
      const name = relative(SRC_DIR, file).split("\\").join("/");
      // A JSX attribute, not a CSS selector such as [role="button"].
      const roleButtons = count(code, /(?:^|\s)role=\{?["']button["']/gm);
      // The opening tag of a row, up to its first ">" (attributes here hold
      // no arrow function before the ones this looks for). `data-role=` is
      // not a role.
      const rowsWithRole = (code.match(/<(?:TableRow|tr)\b[^>]*>/g) ?? []).filter((tag) =>
        /(?<![\w-])(?:tabIndex|role)=/.test(tag),
      ).length;
      if (roleButtons > 0 || rowsWithRole > 0) found[name] = { roleButtons, rowsWithRole };
      const components = primaryComponents(code);
      for (const { tag, body } of clickables(code)) {
        clickableRows++;
        if (!body.includes("data-row-primary") && !components.some((c) => new RegExp(`<${c}\\b`).test(body))) {
          wrong.push(`${name}: a clickable <${tag}> with no data-row-primary control inside it`);
        }
      }
    }
    // The scan found the rows it is about (Background tasks' Recent Tasks:
    // the table row and the phone card).
    expect(clickableRows).toBeGreaterThanOrEqual(2);
    expect(wrong, wrong.join("\n")).toEqual([]);
    const expected = Object.fromEntries(
      Object.entries(ALLOWED).map(([file, { roleButtons, rowsWithRole }]) => [file, { roleButtons, rowsWithRole }]),
    );
    expect(found).toEqual(expected);
  });
});
