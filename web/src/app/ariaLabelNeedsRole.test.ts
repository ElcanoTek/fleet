import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { parseSync } from "vite";
import { describe, expect, it } from "vitest";

/**
 * aria-label goes only on an element that has a role.
 *
 * aria-label and aria-labelledby give an element its spoken name, and ARIA
 * lets only some roles have one. A <div>, <span>, <label>, <p> or <kbd> with
 * no role of its own is generic (or a paragraph, or nothing at all), and ARIA
 * prohibits both attributes there, so screen readers may ignore the label or
 * read it in place of the text, each in its own way. axe files it under
 * aria-prohibited-attr, but as a violation only when the element has no text;
 * with text, which is nearly always, it is "needs review", which an axe check
 * that fails on violations does not catch. The #2102 QA round found fifteen:
 * a stat card, the → between an old value and a new one, an upload's ✓, a
 * model's "Free", a run's step strip, a check list's ✓ and ✗, a radio's and a
 * checkbox's <label>, a tab's count of fields to fix, a chat row's Live chip
 * and link glyph, and a chat's totals line; this guard found a sixteenth, a
 * connection's "Connected" chip.
 *
 * The words go where a screen reader reads them instead:
 *  - a role that takes a name: group for a set of controls, img for a glyph
 *    that means something (✓, ✗, →, …), region rarely (landmarks.test.ts);
 *  - text: visible, or an sr-only span beside the glyph it stands for, with
 *    the glyph aria-hidden;
 *  - the control itself (an <input> inside a <label>, not the label);
 *  - or nowhere, when the label only repeated the visible text.
 *
 * This guard finds aria-label and aria-labelledby on such an element in src/
 * (Flag's registry code in components/ui is Flag's), on an element whose role
 * ARIA does not let be named either (presentation, paragraph, …), and on the
 * components below that render such an element and pass the attribute on to
 * it, unless the element is given a role. A role or label passed in a spread
 * is seen when the spread is an object literal ({...(c ? { role: "group",
 * "aria-label": x } : {})}), not when it is a variable. ALLOWED lists the
 * places where a label stays on purpose, and why; it is compared exactly.
 * web/e2e/mocked/a11y.spec.ts fails on aria-prohibited-attr's "needs review"
 * too, on the pages it checks.
 */

const SRC_DIR = join(import.meta.dirname ?? __dirname, "..");
const UI_DIR = join(SRC_DIR, "components", "ui");

// Elements ARIA does not let be named without a role: the generic ones (div,
// span, b, i, …), those whose role may not be named (p is a paragraph, code,
// em, strong, del, ins, sub, sup, mark, caption, time) and those with no role
// at all (label, kbd, legend, figcaption, abbr, cite, …). It is axe 4.14's
// list (namingProhibited); an <a> without an href is generic too.
const UNNAMEABLE_TAGS = new Set([
  "abbr", "b", "bdi", "bdo", "caption", "cite", "code", "data", "dd", "del", "div", "em", "figcaption",
  "i", "ins", "kbd", "label", "legend", "mark", "p", "pre", "q", "rp", "rt", "s", "samp", "small",
  "span", "strong", "sub", "sup", "time", "u", "var",
]);

// Roles that may not be named either (WAI-ARIA 1.2, "Roles which cannot be
// named"; axe 4.14).
const UNNAMEABLE_ROLES = new Set([
  "caption", "code", "deletion", "emphasis", "generic", "insertion", "mark", "none", "paragraph",
  "presentation", "strong", "subscript", "suggestion", "superscript",
]);

// Components (matched by name) that render such an element and pass
// aria-label on to it, with the element. The second check below finds every
// components/ui component whose own markup starts with one; the Radix and
// cmdk parts, Badge (its element is a variable) and fleet's own are listed by
// hand.
const UNNAMEABLE_COMPONENTS: Record<string, string> = {
  AlertDescription: "div",
  AlertDialogDescription: "p (Radix AlertDialog.Description)",
  AlertDialogFooter: "div",
  AlertDialogHeader: "div",
  AlertDialogMedia: "div",
  AlertTitle: "div",
  Avatar: "span (Radix Avatar.Root)",
  AvatarBadge: "span",
  AvatarFallback: "span (Radix Avatar.Fallback)",
  AvatarGroup: "div",
  AvatarGroupCount: "div",
  Badge: "span, unless asChild",
  Card: "div",
  CardAction: "div",
  CardContent: "div",
  CardDescription: "div",
  CardFooter: "div",
  CardHeader: "div",
  CardTitle: "div",
  CommandEmpty: "div (cmdk Command.Empty)",
  CommandSeparator: 'div role="none"',
  CommandShortcut: "span",
  DialogDescription: "p (Radix Dialog.Description)",
  DialogFooter: "div",
  DialogHeader: "div",
  DropdownMenuLabel: "div (Radix DropdownMenu.Label)",
  DropdownMenuShortcut: "span",
  EmptyState: "div",
  EmptyStateActions: "div",
  EmptyStateDescription: "div",
  EmptyStateIcon: "div",
  EmptyStateTitle: "div",
  Kbd: "kbd",
  KbdGroup: "kbd",
  Label: "label (Radix Label.Root)",
  PopoverDescription: "p",
  PopoverHeader: "div",
  PopoverTitle: "div",
  ScrollArea: "div (Radix ScrollArea.Root)",
  SelectLabel: "div (Radix Select.Label)",
  SheetDescription: "p (Radix Dialog.Description)",
  SheetFooter: "div",
  SheetHeader: "div",
  Skeleton: "div",
  TableCaption: "caption",
  Tabs: "div (Radix Tabs.Root)",
  // fleet's own
  StatusChip: "span (a Badge; shared/ui/StatusChip.tsx)",
};

// "path (relative to src) <Tag>" → how many may carry a label anyway, and why.
const ALLOWED: Record<string, { count: number; why: string }> = {};

type Node = { type: string; start: number; [key: string]: unknown };

function isNode(v: unknown): v is Node {
  return typeof v === "object" && v !== null && typeof (v as Node).type === "string";
}

// walk calls visit on every node of the tree, parents first.
function walk(node: unknown, visit: (n: Node) => void) {
  if (Array.isArray(node)) {
    for (const child of node) walk(child, visit);
    return;
  }
  if (!isNode(node)) return;
  visit(node);
  for (const [key, value] of Object.entries(node)) {
    if (key !== "type" && typeof value === "object" && value !== null) walk(value, visit);
  }
}

function parse(file: string): { code: string; program: Node } {
  const code = readFileSync(file, "utf8");
  const result = parseSync(file, code, { lang: "tsx" });
  if (result.errors.length > 0) throw new Error(`${file}: ${result.errors[0].message}`);
  return { code, program: result.program as unknown as Node };
}

function jsxName(name: Node): string {
  if (name.type === "JSXIdentifier") return name.name as string;
  if (name.type === "JSXMemberExpression") return `${jsxName(name.object as Node)}.${jsxName(name.property as Node)}`;
  if (name.type === "JSXNamespacedName") return `${jsxName(name.namespace as Node)}:${jsxName(name.name as Node)}`;
  return "?";
}

// The object literals a spread can be: { … }, c ? { … } : { … }, a && { … }.
function spreadObjects(e: Node | undefined): Node[] {
  if (!e) return [];
  switch (e.type) {
    case "ObjectExpression":
      return [e];
    case "ConditionalExpression":
      return [...spreadObjects(e.consequent as Node), ...spreadObjects(e.alternate as Node)];
    case "LogicalExpression":
      return [...spreadObjects(e.left as Node), ...spreadObjects(e.right as Node)];
    case "ParenthesizedExpression":
    case "TSAsExpression":
    case "TSSatisfiesExpression":
      return spreadObjects(e.expression as Node);
    default:
      return [];
  }
}

function literalString(v: Node | null | undefined): string | undefined {
  if (!v) return undefined;
  if (v.type === "Literal" && typeof v.value === "string") return v.value;
  if (v.type === "JSXExpressionContainer") return literalString(v.expression as Node);
  return undefined;
}

// attributesOf reads an opening tag's attribute names and its role: a string
// when written as one, "?" when computed.
function attributesOf(opening: Node): { names: Set<string>; role?: string } {
  const names = new Set<string>();
  let role: string | undefined;
  for (const attr of opening.attributes as Node[]) {
    if (attr.type === "JSXAttribute") {
      const name = jsxName(attr.name as Node);
      names.add(name);
      if (name === "role") role = literalString(attr.value as Node) ?? "?";
    } else if (attr.type === "JSXSpreadAttribute") {
      for (const obj of spreadObjects(attr.argument as Node)) {
        for (const prop of obj.properties as Node[]) {
          if (prop.type !== "Property") continue;
          const key = prop.key as Node;
          const name = key.type === "Identifier" ? (key.name as string) : key.type === "Literal" ? String(key.value) : "";
          names.add(name);
          if (name === "role") role = literalString(prop.value as Node) ?? "?";
        }
      }
    }
  }
  return { names, role };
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

describe("aria-label goes only on an element that has a role", () => {
  it("no aria-label or aria-labelledby on a role-less div, span, label, p, … or a component that renders one", () => {
    const found: Record<string, number> = {};
    const where: string[] = [];
    let labelled = 0;
    for (const file of sources(SRC_DIR)) {
      const rel = relative(SRC_DIR, file).split("\\").join("/");
      const { code, program } = parse(file);
      walk(program, (n) => {
        if (n.type !== "JSXOpeningElement") return;
        const { names, role } = attributesOf(n);
        if (!names.has("aria-label") && !names.has("aria-labelledby")) return;
        labelled += 1;
        const tag = jsxName(n.name as Node);
        const unnamedElement = /^[a-z]/.test(tag)
          ? UNNAMEABLE_TAGS.has(tag) || (tag === "a" && !names.has("href"))
          : Object.hasOwn(UNNAMEABLE_COMPONENTS, tag) && !names.has("asChild");
        const wrong = role === undefined ? unnamedElement : UNNAMEABLE_ROLES.has(role);
        if (!wrong) return;
        const key = `${rel} <${tag}>`;
        found[key] = (found[key] ?? 0) + 1;
        where.push(`${rel}:${lineOf(code, n.start)} <${tag}${role ? ` role="${role}"` : ""}>`);
      });
    }
    // The scan reached the app's labels, rather than passing on nothing.
    expect(labelled).toBeGreaterThan(300);
    const expected = Object.fromEntries(Object.entries(ALLOWED).map(([key, v]) => [key, v.count]));
    expect(found, where.join("\n")).toEqual(expected);
  });

  it("lists every components/ui component whose markup starts with such an element", () => {
    const missing: string[] = [];
    for (const name of readdirSync(UI_DIR)) {
      if (!/\.tsx$/.test(name) || /\.test\.tsx$/.test(name)) continue;
      const { program } = parse(join(UI_DIR, name));
      walk(program, (n) => {
        if (n.type !== "FunctionDeclaration") return;
        const fn = (n.id as Node | null)?.name as string | undefined;
        if (!fn || !/^[A-Z]/.test(fn)) return;
        // The first element the component writes is the one its props reach.
        let first: Node | undefined;
        walk(n.body, (m) => {
          if (m.type === "JSXOpeningElement" && (!first || m.start < first.start)) first = m;
        });
        if (!first) return;
        // …and only if it is given the component's rest props: { a, ...props }.
        const param = (n.params as Node[])[0];
        const rest = param?.type === "ObjectPattern" ? (param.properties as Node[]).find((p) => p.type === "RestElement") : undefined;
        const restName = (rest?.argument as Node | undefined)?.name;
        const passesProps = (first.attributes as Node[]).some(
          (a) => a.type === "JSXSpreadAttribute" && (a.argument as Node).type === "Identifier" && (a.argument as Node).name === restName,
        );
        const tag = jsxName(first.name as Node);
        const { role } = attributesOf(first);
        const unnameable = role === undefined ? UNNAMEABLE_TAGS.has(tag) : UNNAMEABLE_ROLES.has(role);
        if (restName && passesProps && unnameable && !Object.hasOwn(UNNAMEABLE_COMPONENTS, fn)) missing.push(`${name}: ${fn} <${tag}>`);
      });
    }
    expect(missing).toEqual([]);
  });
});
