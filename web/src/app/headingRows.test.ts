import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import postcss from "postcss";
import { describe, expect, it } from "vitest";

/**
 * A heading is never narrower than its longest word.
 *
 * The Patrols page's form heading sat in a row with "Use guided setup"
 * beside it, as `min-w-0 flex-1` in a row that did not wrap: in Spanish and
 * Portuguese at 390px the row gave the heading less room than "patrulla", so
 * the word broke as "patrull/a". `min-w-0` lets a flex item become narrower
 * than its longest word, `overflow-wrap: anywhere` and `break-all` let the
 * text itself; `truncate` cuts our words short instead. The rule now
 * (docs/WEB-UI-RULES.md, "Heading rows"): a heading row wraps, and the
 * heading, or the block that holds it and its description, keeps the default
 * `min-width: auto`, so what sits beside it drops to the next line before a
 * word is split. A heading that shows a value (a chat's or a connector's
 * name) takes `max-w-full` too, so only a word wider than the whole row
 * breaks, at the row's edge; one that is cut short on one line (`truncate`
 * with `min-w-0`) is a value too, and is never split.
 *
 * This guard reads the source: a heading element (h1–h4, Flag's titles, a
 * component's `Heading`) wears none of the classes that let it split a word,
 * and `min-w-0` only together with `truncate`; a `min-w-0` block does not
 * hold a heading as its first child; and the picker dialogs' shared title
 * class keeps its minimum. e2e/mocked/layout-long-values.spec.ts checks the
 * result in a browser, on the main pages and the dialogs with heading rows.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);
const SRC_DIR = join(APP_DIR, "..");

// path (relative to src) → the headings with `min-w-0` that are not cut short
// (`truncate`) and why they may keep it.
const ALLOWED: Record<string, { count: number; why: string }> = {
  "app/shared/ui/PageTopBar.tsx": {
    count: 1,
    why: "the top bar measures itself and shows its buttons as icons before the title would split a word (layout-top-bar.spec.ts)",
  },
  "app/chat/ui/chat-experience.tsx": {
    count: 1,
    why: "the chat's name, cut short on one line by the rename button inside the heading",
  },
};

// path (relative to src) → the `min-w-0` blocks that hold a heading as their
// first child, and why they may.
const ALLOWED_BLOCKS: Record<string, { count: number; why: string }> = {
  "app/shared/ui/PageTopBar.tsx": {
    count: 1,
    why: "the top bar's title and subtitle; the bar measures itself (layout-top-bar.spec.ts)",
  },
};

const HEADING_TAG = /<(h[1-4]|Heading|HeadingTag|DialogTitle|SheetTitle|CardTitle|AlertDialogTitle)\b([^>]*)>/g;
const SPLITS_WORDS = /\[overflow-wrap:anywhere\]|\bwrap-anywhere\b|\bbreak-all\b|\[word-break:break-all\]/;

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

// The class names a JSX opening tag's attributes give it, as written:
// className="…", className={`…`} or className={cn("…", …)}.
function classNames(attrs: string): string {
  const m = attrs.match(/className=(?:"([^"]*)"|\{`([^`]*)`\}|\{cn\(([^)]*)\)\})/);
  return m ? (m[1] ?? m[2] ?? m[3] ?? "") : "";
}

function lineOf(code: string, index: number): number {
  return code.slice(0, index).split("\n").length;
}

describe("heading rows", () => {
  const files = sources(SRC_DIR);

  it("no heading wears a class that lets it split a word, or min-w-0 unless it is cut short", () => {
    const offenders: string[] = [];
    const minW0: Record<string, number> = {};
    for (const file of files) {
      const code = readFileSync(file, "utf8");
      const rel = relative(SRC_DIR, file);
      for (const m of code.matchAll(HEADING_TAG)) {
        const classes = classNames(m[2]);
        const where = `${rel}:${lineOf(code, m.index)} <${m[1]} className="${classes}">`;
        if (SPLITS_WORDS.test(classes)) offenders.push(`${where} lets the heading split a word`);
        if (/(^|\s)min-w-0(\s|$)/.test(classes) && !/(^|\s)truncate(\s|$)/.test(classes)) {
          minW0[rel] = (minW0[rel] ?? 0) + 1;
          if (!ALLOWED[rel]) offenders.push(`${where} may become narrower than its longest word`);
        }
      }
    }
    for (const [rel, { count }] of Object.entries(ALLOWED)) {
      // An entry that no longer matches is stale: drop it, or fix the count.
      expect(minW0[rel] ?? 0, `${rel} in ALLOWED`).toBe(count);
    }
    // Fix: drop min-w-0 and let the row wrap (flex-wrap), so what sits beside
    // the heading drops to the next line; for a heading that shows a value,
    // add max-w-full. See docs/WEB-UI-RULES.md, "Heading rows".
    expect(offenders).toEqual([]);
  });

  it("no min-w-0 block holds a heading as its first child", () => {
    const offenders: string[] = [];
    const blocks: Record<string, number> = {};
    const wrapper = /<div className="([^"]*)">\s*<(h[1-4]|Heading)\b([^>]*)>/g;
    for (const file of files) {
      const code = readFileSync(file, "utf8");
      const rel = relative(SRC_DIR, file);
      for (const m of code.matchAll(wrapper)) {
        if (!/(^|\s)min-w-0(\s|$)/.test(m[1])) continue;
        // A heading cut short on one line shows a value; its block may shrink.
        if (/(^|\s)truncate(\s|$)/.test(classNames(m[3]))) continue;
        blocks[rel] = (blocks[rel] ?? 0) + 1;
        if (!ALLOWED_BLOCKS[rel]) offenders.push(`${rel}:${lineOf(code, m.index)} <div className="${m[1]}"> holds a <${m[2]}>`);
      }
    }
    for (const [rel, { count }] of Object.entries(ALLOWED_BLOCKS)) {
      expect(blocks[rel] ?? 0, `${rel} in ALLOWED_BLOCKS`).toBe(count);
    }
    // Fix: drop min-w-0 from the block (flex-1 keeps it filling the row) and
    // let the row wrap; a value in the block that must not widen it (a line
    // cut short) takes [contain:inline-size].
    expect(offenders).toEqual([]);
  });

  it("keeps the picker dialogs' title at least as wide as its longest word", () => {
    const root = postcss.parse(readFileSync(join(APP_DIR, "globals.css"), "utf8"));
    const decls: string[] = [];
    root.walkRules((rule) => {
      if (!rule.selectors.some((sel) => sel.trim() === ".picker-modal__title")) return;
      rule.walkDecls((d) => {
        decls.push(`${d.prop}: ${d.value}`);
      });
    });
    expect(decls).toContain("flex: 1");
    expect(decls).not.toContain("min-width: 0");
    expect(decls.filter((d) => /^(overflow-wrap|word-break):/.test(d))).toEqual([]);
  });
});
