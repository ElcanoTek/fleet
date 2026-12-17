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
 * breaks, at the row's edge; one that is cut short (`truncate` or
 * `line-clamp-*`, with `min-w-0`) is a value too, and is never split.
 *
 * A close button is the exception: it is never part of a wrapping heading
 * row, or it could drop to a line of its own. A row whose only other item is
 * the close button (and decorations hidden from screen readers) does not
 * wrap, and the block holding the heading keeps `min-w-0` there: the close
 * button is small and fixed, so every word of ours fits beside it, which the
 * browser guard measures.
 *
 * This guard reads the source: a heading element (h1–h4, Flag's titles, a
 * component's `Heading`) wears none of the classes that let it split a word,
 * and `min-w-0` only when it is cut short or its only neighbour is a close
 * button; a `min-w-0` block does not hold a heading as its first child, with
 * the same exception; no wrapping row holds a heading and a close button;
 * and the picker dialogs' shared title class keeps its minimum.
 * e2e/mocked/layout-long-values.spec.ts (with _headingRows.ts) checks the
 * result in a browser, on the main pages and the dialogs with heading rows.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);
const SRC_DIR = join(APP_DIR, "..");

// path (relative to src) → the headings with `min-w-0` that are neither cut
// short nor beside a close button alone, and why they may keep it.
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
// first child (and not beside a close button alone), and why they may.
const ALLOWED_BLOCKS: Record<string, { count: number; why: string }> = {
  "app/shared/ui/PageTopBar.tsx": {
    count: 1,
    why: "the top bar's title and subtitle; the bar measures itself (layout-top-bar.spec.ts)",
  },
};

// path (relative to src) → the wrapping rows that hold a heading and a close
// button, and why the close button cannot leave its corner there.
const ALLOWED_WRAPPING_CLOSE: Record<string, { count: number; why: string }> = {
  "app/shared/ui/PromptLibrary.tsx": {
    count: 1,
    why: "below sm the actions take a line of their own (w-full) and the close stays in the title line; from sm the row does not wrap (sm:flex-nowrap)",
  },
};

const HEADING = /^(h[1-4]|Heading|HeadingTag|DialogTitle|SheetTitle|CardTitle|AlertDialogTitle)$/;
const HEADING_TAG = /<(h[1-4]|Heading|HeadingTag|DialogTitle|SheetTitle|CardTitle|AlertDialogTitle)\b([^>]*)>/g;
const SPLITS_WORDS = /\[overflow-wrap:anywhere\]|\bwrap-anywhere\b|\bbreak-all\b|\[word-break:break-all\]/;
const BREAKS_ALL = /\bbreak-all\b|\[word-break:break-all\]/;
const CUT_SHORT = /(^|\s)(truncate|line-clamp-(\d+|\[[^\]]+\]))(\s|$)/;
const MIN_W_0 = /(^|\s)min-w-0(\s|$)/;
const WRAPS = /(^|\s)flex-wrap(\s|$)/;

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

// A JSX element as written: its name, its attributes, where it starts and
// ends, its child elements, and whether anything else ({expressions}, text)
// sits among them.
type Element = { name: string; attrs: string; start: number; end: number; kids: Element[]; other: boolean };

// Reads the JSX elements of a file. Enough for this guard, not a parser:
// comments are blanked first (so a tag named in one is not read), strings and
// {…} are skipped, and an element it cannot read is null, which the checks
// treat as "not shown to be safe".
function jsx(source: string) {
  const blank = (m: string) => m.replace(/[^\n]/g, " ");
  const code = source
    .replace(/\{\/\*[\s\S]*?\*\/\}/g, blank)
    .replace(/^[ \t]*\/\*[\s\S]*?\*\//gm, blank)
    .replace(/^[ \t]*\/\/.*$/gm, blank);
  const memo = new Map<number, Element | null>();

  const skipString = (i: number): number => {
    const quote = code[i];
    for (let j = i + 1; j < code.length; j++) {
      if (code[j] === "\\") j++;
      else if (code[j] === quote) return j + 1;
      else if (quote === "`" && code[j] === "$" && code[j + 1] === "{") j = skipBraces(j + 1) - 1;
    }
    return code.length;
  };
  // From the "{" at i to just past its matching "}".
  const skipBraces = (i: number): number => {
    let depth = 0;
    for (let j = i; j < code.length; ) {
      const c = code[j];
      if (c === '"' || c === "'" || c === "`") {
        j = skipString(j);
        continue;
      }
      if (c === "<" && /[A-Za-z]/.test(code[j + 1] ?? "") && !/[\w$.)\]]/.test(code[j - 1] ?? "")) {
        const el = element(j);
        if (el) {
          j = el.end;
          continue;
        }
      }
      if (c === "{") depth++;
      else if (c === "}" && --depth === 0) return j + 1;
      j++;
    }
    return code.length;
  };
  const element = (i: number): Element | null => {
    if (memo.has(i)) return memo.get(i) ?? null;
    memo.set(i, null);
    let name = "";
    let attrs = "";
    let j: number;
    if (code.startsWith("<>", i)) {
      j = i + 2;
    } else {
      const m = /^<([A-Za-z][\w.]*)/.exec(code.slice(i, i + 80));
      if (!m) return null;
      name = m[1];
      j = i + m[0].length;
      for (;;) {
        if (j >= code.length) return null;
        const c = code[j];
        if (c === '"' || c === "'") j = skipString(j);
        else if (c === "{") j = skipBraces(j);
        else if (c === ">") break;
        else j++;
      }
      const selfClosing = code[j - 1] === "/";
      attrs = code.slice(i + m[0].length, selfClosing ? j - 1 : j);
      j++;
      if (selfClosing) {
        const el = { name, attrs, start: i, end: j, kids: [], other: false };
        memo.set(i, el);
        return el;
      }
    }
    const kids: Element[] = [];
    let other = false;
    while (j < code.length) {
      const c = code[j];
      if (code.startsWith("</", j)) {
        const close = code.indexOf(">", j);
        if (close < 0) return null;
        const el = { name, attrs, start: i, end: close + 1, kids, other };
        memo.set(i, el);
        return el;
      }
      if (/\s/.test(c)) j++;
      else if (c === "{") {
        other = true;
        j = skipBraces(j);
      } else if (c === "<") {
        const kid = element(j);
        if (!kid) return null;
        kids.push(kid);
        j = kid.end;
      } else {
        other = true;
        while (j < code.length && code[j] !== "<" && code[j] !== "{") j++;
      }
    }
    return null;
  };

  // The element that holds the one starting at `start` as a direct child.
  const tagStarts = Array.from(code.matchAll(/<[A-Za-z>]/g), (m) => m.index).filter((p) => !/[\w$.)\]]/.test(code[p - 1] ?? ""));
  const parentOf = (start: number): Element | null => {
    for (let k = tagStarts.length - 1; k >= 0; k--) {
      const p = tagStarts[k];
      if (p >= start) continue;
      const el = element(p);
      if (el && el.end > start && el.kids.some((kid) => kid.start === start)) return el;
    }
    return null;
  };
  return { code, element, parentOf };
}

// Its only neighbours in a row that does not wrap are one close button and
// decorations hidden from screen readers.
function besideACloseAlone(parent: Element | null, start: number): boolean {
  if (!parent || parent.other || WRAPS.test(classNames(parent.attrs))) return false;
  let closes = 0;
  for (const kid of parent.kids) {
    if (kid.start === start) continue;
    if (kid.name === "CloseButton") closes++;
    else if (!/aria-hidden(="true"|=\{true\})/.test(kid.attrs)) return false;
  }
  return closes === 1;
}

describe("heading rows", () => {
  const files = sources(SRC_DIR).map((file) => {
    const code = readFileSync(file, "utf8");
    return { code, rel: relative(SRC_DIR, file), tree: jsx(code) };
  });

  it("no heading wears a class that lets it split a word, or min-w-0 unless it is cut short or beside a close button alone", () => {
    const offenders: string[] = [];
    const minW0: Record<string, number> = {};
    for (const { code, rel, tree } of files) {
      for (const m of tree.code.matchAll(HEADING_TAG)) {
        const classes = classNames(m[2]);
        const where = `${rel}:${lineOf(code, m.index)} <${m[1]} className="${classes}">`;
        if (SPLITS_WORDS.test(classes)) {
          // overflow-wrap: anywhere lets a heading with no neighbour break
          // only a word wider than its whole line, a value's last resort;
          // break-all splits any word.
          const parent = tree.parentOf(m.index);
          const alone = !!parent && !parent.other && parent.kids.length === 1;
          if (BREAKS_ALL.test(classes) || !alone) offenders.push(`${where} lets the heading split a word`);
        }
        if (MIN_W_0.test(classes) && !CUT_SHORT.test(classes) && !besideACloseAlone(tree.parentOf(m.index), m.index)) {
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

  it("no min-w-0 block holds a heading as its first child, unless its only neighbour is a close button", () => {
    const offenders: string[] = [];
    const blocks: Record<string, number> = {};
    for (const { code, rel, tree } of files) {
      for (const m of tree.code.matchAll(/<div className="([^"]*)">/g)) {
        if (!MIN_W_0.test(m[1])) continue;
        const first = tree.element(m.index)?.kids[0];
        if (!first || !HEADING.test(first.name)) continue;
        // A heading cut short shows a value; its block may shrink.
        if (CUT_SHORT.test(classNames(first.attrs))) continue;
        if (besideACloseAlone(tree.parentOf(m.index), m.index)) continue;
        blocks[rel] = (blocks[rel] ?? 0) + 1;
        if (!ALLOWED_BLOCKS[rel]) offenders.push(`${rel}:${lineOf(code, m.index)} <div className="${m[1]}"> holds a <${first.name}>`);
      }
    }
    for (const [rel, { count }] of Object.entries(ALLOWED_BLOCKS)) {
      expect(blocks[rel] ?? 0, `${rel} in ALLOWED_BLOCKS`).toBe(count);
    }
    // Fix: drop min-w-0 from the block (flex-1 keeps it filling the row) and
    // let the row wrap; where the only other item is a close button, keep the
    // row from wrapping instead (docs/WEB-UI-RULES.md, "Heading rows").
    expect(offenders).toEqual([]);
  });

  it("no wrapping row holds a heading and a close button", () => {
    const offenders: string[] = [];
    const rows: Record<string, number> = {};
    for (const { code, rel, tree } of files) {
      for (const m of tree.code.matchAll(/<[A-Za-z][\w.]*/g)) {
        if (/[\w$.)\]]/.test(tree.code[m.index - 1] ?? "")) continue;
        const row = tree.element(m.index);
        if (!row || !WRAPS.test(classNames(row.attrs)) || !row.kids.some((kid) => kid.name === "CloseButton")) continue;
        if (!row.kids.some((kid) => HEADING.test(kid.name) || HEADING.test(kid.kids[0]?.name ?? ""))) continue;
        rows[rel] = (rows[rel] ?? 0) + 1;
        if (!ALLOWED_WRAPPING_CLOSE[rel]) {
          offenders.push(`${rel}:${lineOf(code, m.index)} <${row.name}> wraps, so its close button can drop to a line of its own`);
        }
      }
    }
    for (const [rel, { count }] of Object.entries(ALLOWED_WRAPPING_CLOSE)) {
      expect(rows[rel] ?? 0, `${rel} in ALLOWED_WRAPPING_CLOSE`).toBe(count);
    }
    // Fix: keep the close button out of the wrapping part: the row that holds
    // it does not wrap, and what wraps sits in a block beside it.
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
