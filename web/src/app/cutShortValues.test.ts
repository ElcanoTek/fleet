import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { parseSync } from "vite";
import { describe, expect, it } from "vitest";

/**
 * A value cut short has all of it somewhere a touch screen shows.
 *
 * A value too long for its box (a tag, a name, an address) is often cut short
 * with an ellipsis (`truncate`, `line-clamp-*`, or a stylesheet class that
 * sets `text-overflow: ellipsis`), with all of it in a `title` tooltip. A
 * tooltip needs a pointer that hovers: on a phone or a tablet it never shows,
 * so there the rest of the value is gone. Background tasks' tag chips were
 * one (#2102 QA, follow-up FU-38): a 60-character tag was cut short on its
 * chip, on the chip that said the board was filtered by it, and nowhere else,
 * so on a phone it could not be read once it was the board's filter.
 *
 * So a value cut short with its whole text in a tooltip also shows all of it
 * without one: in full elsewhere on the same screen, in the details one tap
 * away (a task's summary lists its tags and its creator), or the element
 * stops cutting it short. This guard finds every element in src/ that is cut
 * short while it, or the element around it, carries a `title`; ALLOWED lists
 * each place, per file and tag, with where a touch screen shows the whole
 * value (or why the tooltip holds no value at all). It is compared exactly,
 * so a new one fails until it says where its value can be read.
 *
 * What it does not see: a class list built in a variable or a helper outside
 * the className attribute, a title passed through a spread, a title passed
 * to a component that cuts its text short inside it, a box that clips with
 * `overflow: hidden` but no ellipsis, a value cut short in code
 * (`id.slice(0, 8)`), and a value cut short with no tooltip at all (there the
 * rest is gone on every screen, not only a touch one). The places a "shown:"
 * entry sends a reader to are pinned below where they are headings of their
 * own (WHOLE), so they cannot start cutting the value short unnoticed.
 * web/e2e/mocked/task-tags-readable.spec.ts checks Background tasks in a
 * phone window, by tapping alone, with a 60-character tag, a long creator
 * and a 120-character title.
 */

const SRC_DIR = join(import.meta.dirname ?? __dirname, "..");
const UI_DIR = join(SRC_DIR, "components", "ui");
const CSS = join(SRC_DIR, "app", "globals.css");

// "path (relative to src) <Tag>" → how many there are, and where a touch
// screen shows the whole value. Each reason starts with one of:
//  - "shown:" the whole value is on the same screen, or one tap away;
//  - "not a value:" the text cut short is ours, or the tooltip is not the
//    text it sits on (an explanation, a reason), so there is no value of a
//    person's to read whole (a word of ours cut short is another rule's);
//  - "not yet:" a touch screen cannot read the whole value anywhere. These
//    are what is left to fix, and the list only shrinks.
const ALLOWED: Record<string, { count: number; why: string }> = {
  "app/orchestrator/TasksTable.tsx <span>": {
    count: 2,
    why: "shown: a row's or card's tag chip and a row's creator: the task's summary (the task's name opens it) lists every tag and the creator whole, and the filter bar's chip shows a tag whole once it is pressed",
  },
  "app/orchestrator/LogTimeline.tsx <span>": {
    count: 1,
    why: "shown: a step's tool name: the tap that opens the step shows its whole name and summary in its row (.lt-step--open)",
  },
  "app/orchestrator/UpcomingPanel.tsx <span>": {
    count: 1,
    why: "shown: the Week board's run name (two lines at most): the List view shows it whole; the tooltip's prompt is the first card of the task's record",
  },
  "app/chat/ui/ConversationSidebar.tsx <span>": {
    count: 1,
    why: "shown: a project row's name: the project's home, which the row opens, shows it whole in its heading",
  },
  "app/chat/ui/PatrolBanner.tsx <span>": {
    count: 1,
    why: "shown: the tooltip is the patrol's prompt, which Patrols & timers (the composer's patrol button) shows whole under Each run, as does the patrol on the Patrols page",
  },
  "app/chat/ui/Composer.tsx <span>": {
    count: 2,
    why: "shown: the model button's label (two renderings, one per width): the picker it opens lists every model's whole name; the tooltip is the slug hint or the model error, which also shows under the composer",
  },
  "app/shared/ui/PageTopBar.tsx <span>": {
    count: 1,
    why: "shown: the support button's label is the bundle's, not a person's; the dialog it opens shows the support title (or this label) and the address",
  },
  "app/chat/ui/sidebar/RetentionNotices.tsx <span>": {
    count: 1,
    why: "not a value: a sentence of ours with an explanation of ours in its tooltip",
  },
  "app/shared/ui/AgentCapacityIndicator.tsx <span>": {
    count: 1,
    why: "not a value: the capacity summary is ours, and the button opens a popover with the whole breakdown",
  },
  "app/shared/ui/Menu.tsx <span>": {
    count: 1,
    why: "not a value: a menu item's tooltip is a longer explanation of ours (the sidebar's Lockdown item)",
  },
  "app/chat/ui/AccountGroupChips.tsx <span>": {
    count: 1,
    why: "not yet: an account group's name past 14rem has no tooltip; the tooltip is why the group cannot change, which a touch screen does not show either",
  },
  "app/chat/ui/ToolsPickerParts.tsx <span>": {
    count: 1,
    why: "not yet: an account's label has no tooltip of its own; the tooltip says why it is locked, which a touch screen does not show",
  },
  "app/settings/admin/page.tsx <span>": {
    count: 1,
    why: "not yet: an MCP catalog chip's name past the card's width; the tooltip says whether it is on by default, which a touch screen does not show",
  },
  "app/chat/ui/QueuedInputs.tsx <span>": {
    count: 2,
    why: "not yet: a queued message (the person's own, up to 160 characters) and its status; whole, the message would take many lines beside the row's buttons on a phone, so the row needs restacking first",
  },
  "app/chat/ui/sidebar/ChatRow.tsx <span>": {
    count: 1,
    why: "not yet: a chat's title in the sidebar; the chat's header cuts it short too",
  },
  "app/chat/ui/chat-experience.tsx <button>": {
    count: 1,
    why: "not yet: the chat header's title; the Share dialog's heading shows it whole, to its owner and a team viewer alike, but its owner's tap opens a one-line rename field that does not show a long title on a phone (FU-62)",
  },
  "app/chat/ui/dashboard/DashboardView.tsx <h1>": {
    count: 1,
    why: "not yet: the dashboard's title, the chat's, cut short as in the chat's header",
  },
};

// "path (relative to src) <Tag>" → the expression a heading there shows,
// which a "shown:" entry above names as the place its whole value is read.
const WHOLE: Record<string, string> = {
  "app/chat/ui/ProjectHome.tsx <h1>": "project.name",
};

type Node = { type: string; start: number; [key: string]: unknown };

function isNode(v: unknown): v is Node {
  return typeof v === "object" && v !== null && typeof (v as Node).type === "string";
}

// walk calls visit on every node with the JSX element around it, if any.
function walk(node: unknown, visit: (n: Node, parent: Node | undefined) => void, parent?: Node) {
  if (Array.isArray(node)) {
    for (const child of node) walk(child, visit, parent);
    return;
  }
  if (!isNode(node)) return;
  visit(node, parent);
  const next = node.type === "JSXElement" ? node : parent;
  for (const [key, value] of Object.entries(node)) {
    if (key !== "type" && typeof value === "object" && value !== null) walk(value, visit, next);
  }
}

function jsxName(name: Node): string {
  if (name.type === "JSXIdentifier") return name.name as string;
  if (name.type === "JSXMemberExpression") return `${jsxName(name.object as Node)}.${jsxName(name.property as Node)}`;
  return "?";
}

function attribute(element: Node, name: string): Node | undefined {
  const opening = element.openingElement as Node;
  return (opening.attributes as Node[]).find(
    (a) => a.type === "JSXAttribute" && (a.name as Node).type === "JSXIdentifier" && (a.name as Node).name === name,
  );
}

// hasTitle: a title attribute that is not written as {undefined}.
function hasTitle(element: Node | undefined): boolean {
  if (!element) return false;
  const attr = attribute(element, "title");
  if (!attr) return false;
  const value = attr.value as Node | null;
  const expression = value?.type === "JSXExpressionContainer" ? (value.expression as Node) : undefined;
  return !(expression?.type === "Identifier" && expression.name === "undefined");
}

// classWords collects every word in the strings of a className attribute:
// "…", {"…"}, {`…`}, {cn("…", c && "…")}, {[…].join(" ")}.
function classWords(element: Node): string[] {
  const attr = attribute(element, "className");
  if (!attr) return [];
  const words: string[] = [];
  walk(attr.value, (n) => {
    if (n.type === "Literal" && typeof n.value === "string") words.push(...n.value.split(/\s+/));
    if (n.type === "TemplateElement") words.push(...String((n.value as { raw: string }).raw).split(/\s+/));
  });
  // A variant (sm:truncate) cuts short too, at the widths it names.
  return words.filter(Boolean).map((w) => w.slice(w.lastIndexOf(":") + 1));
}

// The stylesheet's classes that cut their text short.
function ellipsisClasses(): Set<string> {
  const css = readFileSync(CSS, "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const out = new Set<string>();
  for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    if (!/text-overflow:\s*ellipsis|line-clamp/.test(m[2])) continue;
    for (const selector of m[1].split(",")) {
      const last = selector.trim().split(/\s+/).pop() ?? "";
      const cls = last.match(/^\.([\w-]+)/);
      if (cls) out.add(cls[1]);
    }
  }
  return out;
}

function cutsShort(words: string[], cssClasses: Set<string>): boolean {
  return words.some((w) => w === "truncate" || w === "text-ellipsis" || /^line-clamp-(\d|\[)/.test(w) || cssClasses.has(w));
}

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      // Flag's registry code, generated API types, the vendored highlighter
      // and fonts.
      if (path === UI_DIR || ["generated", "highlight", "fonts"].includes(name)) continue;
      sources(path, out);
    } else if (/\.tsx$/.test(name) && !/\.test\.tsx$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

function lineOf(code: string, offset: number): number {
  return code.slice(0, offset).split("\n").length;
}

describe("a value cut short has all of it somewhere a touch screen shows", () => {
  it("every element cut short under a tooltip is listed with where its whole value shows", () => {
    const cssClasses = ellipsisClasses();
    const found: Record<string, number> = {};
    const where: string[] = [];
    let cut = 0;
    for (const file of sources(SRC_DIR)) {
      const rel = relative(SRC_DIR, file).split("\\").join("/");
      const code = readFileSync(file, "utf8");
      const result = parseSync(file, code, { lang: "tsx" });
      if (result.errors.length > 0) throw new Error(`${file}: ${result.errors[0].message}`);
      walk(result.program, (n, parent) => {
        if (n.type !== "JSXElement" || !cutsShort(classWords(n), cssClasses)) return;
        cut += 1;
        if (!hasTitle(n) && !hasTitle(parent)) return;
        const tag = jsxName((n.openingElement as Node).name as Node);
        const key = `${rel} <${tag}>`;
        found[key] = (found[key] ?? 0) + 1;
        where.push(`${rel}:${lineOf(code, n.start)} <${tag}>`);
      });
    }
    // The scan reached the app's cut-short elements, rather than passing on
    // nothing.
    expect(cut).toBeGreaterThan(100);
    const expected = Object.fromEntries(Object.entries(ALLOWED).map(([key, v]) => [key, v.count]));
    expect(found, where.join("\n")).toEqual(expected);
  });

  it("keeps whole the headings a shown: entry sends the reader to", () => {
    const cssClasses = ellipsisClasses();
    for (const [key, expression] of Object.entries(WHOLE)) {
      const [rel, tag] = key.split(" ");
      const file = join(SRC_DIR, rel);
      const code = readFileSync(file, "utf8");
      const result = parseSync(file, code, { lang: "tsx" });
      const headings: Node[] = [];
      walk(result.program, (n) => {
        if (n.type !== "JSXElement" || `<${jsxName((n.openingElement as Node).name as Node)}>` !== tag) return;
        const children = n.children as Node[];
        const shows = children.some(
          (c) =>
            c.type === "JSXExpressionContainer" &&
            code.slice((c.expression as Node).start, (c.expression as { end: number }).end) === expression,
        );
        if (shows) headings.push(n);
      });
      expect(headings, `${key} showing {${expression}}`).toHaveLength(1);
      const words = classWords(headings[0]);
      expect(cutsShort(words, cssClasses), `${key}: ${words.join(" ")}`).toBe(false);
      expect(words, key).not.toContain("min-w-0");
    }
  });

  it("finds the stylesheet's ellipsis classes", () => {
    const classes = ellipsisClasses();
    for (const cls of ["task-tag-chip", "live-activity-title", "upcoming-week-run-name", "lt-step-action"]) {
      expect(classes).toContain(cls);
    }
    // A task record's title and the Upcoming list's names wrap now.
    expect(classes).not.toContain("modal-log-title");
    expect(classes).not.toContain("upcoming-run-name");
  });
});
