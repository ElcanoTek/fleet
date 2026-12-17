import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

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
 * components listed below, found through the file's imports, that render
 * such an element and pass the attribute on to it, unless the element is
 * given a role. ALLOWED lists the places where a label stays on purpose, and
 * why; it is compared exactly. web/e2e/mocked/a11y.spec.ts fails on
 * aria-prohibited-attr's "needs review" too, on the pages it checks.
 *
 * What it does not see: a role or label in a spread of a variable (an object
 * literal, {...(c ? { role: "group", "aria-label": x } : {})}, is read); a
 * component that passes its props to such an element further down than its
 * first; and a Radix or other package part imported from the package itself
 * rather than through components/ui.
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

// Components that render such an element and pass aria-label on to it, by
// the module that exports them (relative to src, no extension) and with the
// element. A tag counts when it is imported from that module, under any local
// name ({ Avatar as FlagAvatar }, or UI.Card from import * as UI). A role
// passed in makes the element nameable, except where cmdk sets its own after
// the props (roleDropped); Flag's Separator is role="none" unless it is
// decorative={false}. The second check below finds every component in src
// whose markup starts with such an element and hands it its rest props; the
// Radix and cmdk parts and Badge (its element is a variable) are listed by
// hand, and the third fails on a listed name its module no longer exports.
type Entry = string | { renders: string; roleDropped?: true; nameableWhenFalse?: string };
const UNNAMEABLE_COMPONENTS: Record<string, Record<string, Entry>> = {
  "components/ui/alert": { AlertTitle: "div", AlertDescription: "div" },
  "components/ui/alert-dialog": {
    AlertDialogHeader: "div",
    AlertDialogFooter: "div",
    AlertDialogMedia: "div",
    AlertDialogDescription: "p (Radix AlertDialog.Description)",
  },
  "components/ui/avatar": {
    Avatar: "span (Radix Avatar.Root)",
    AvatarFallback: "span (Radix Avatar.Fallback)",
    AvatarBadge: "span",
    AvatarGroup: "div",
    AvatarGroupCount: "div",
  },
  "components/ui/badge": { Badge: "span, unless asChild" },
  "components/ui/card": {
    Card: "div",
    CardHeader: "div",
    CardTitle: "div",
    CardDescription: "div",
    CardAction: "div",
    CardContent: "div",
    CardFooter: "div",
  },
  "components/ui/command": {
    Command: "div (cmdk Command)",
    CommandEmpty: { renders: 'div role="presentation" (cmdk Command.Empty)', roleDropped: true },
    CommandGroup: { renders: 'div role="presentation" (cmdk Command.Group; its heading names the group inside)', roleDropped: true },
    CommandSeparator: 'div role="none"',
    CommandShortcut: "span",
  },
  "components/ui/dialog": { DialogHeader: "div", DialogFooter: "div", DialogDescription: "p (Radix Dialog.Description)" },
  "components/ui/dropdown-menu": { DropdownMenuLabel: "div (Radix DropdownMenu.Label)", DropdownMenuShortcut: "span" },
  "components/ui/empty-state": {
    EmptyState: "div",
    EmptyStateIcon: "div",
    EmptyStateTitle: "div",
    EmptyStateDescription: "div",
    EmptyStateActions: "div",
  },
  "components/ui/kbd": { Kbd: "kbd", KbdGroup: "kbd" },
  "components/ui/label": { Label: "label (Radix Label.Root)" },
  "components/ui/popover": { PopoverHeader: "div", PopoverTitle: "div", PopoverDescription: "p" },
  "components/ui/scroll-area": { ScrollArea: "div (Radix ScrollArea.Root)" },
  "components/ui/select": { SelectLabel: "div (Radix Select.Label)" },
  "components/ui/separator": {
    Separator: { renders: 'div role="none" (Radix Separator; Flag\'s is decorative by default)', nameableWhenFalse: "decorative" },
  },
  "components/ui/sheet": { SheetHeader: "div", SheetFooter: "div", SheetDescription: "p (Radix Dialog.Description)" },
  "components/ui/skeleton": { Skeleton: "div" },
  "components/ui/table": { TableCaption: "caption" },
  "components/ui/tabs": { Tabs: "div (Radix Tabs.Root)" },
  "app/shared/ui/StatusChip": { StatusChip: "span (a Badge)" },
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

// attributesOf reads an opening tag's attribute names, its role (a string
// when written as one, "?" when computed) and the props written as {false}.
function attributesOf(opening: Node): { names: Set<string>; role?: string; falses: Set<string> } {
  const names = new Set<string>();
  const falses = new Set<string>();
  let role: string | undefined;
  for (const attr of opening.attributes as Node[]) {
    if (attr.type === "JSXAttribute") {
      const name = jsxName(attr.name as Node);
      names.add(name);
      if (name === "role") role = literalString(attr.value as Node) ?? "?";
      const value = attr.value as Node | null;
      const expression = value?.type === "JSXExpressionContainer" ? (value.expression as Node) : undefined;
      if (expression?.type === "Literal" && expression.value === false) falses.add(name);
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
  return { names, role, falses };
}

// moduleOf turns an import's source into the module's path relative to src,
// without extension ("@/components/ui/card", "./StatusChip"), or null for a
// package.
function moduleOf(file: string, source: string): string | null {
  let path: string;
  if (source.startsWith("@/")) path = source.slice(2);
  else if (source.startsWith(".")) path = relative(SRC_DIR, resolve(dirname(file), source)).split("\\").join("/");
  else return null;
  return path.replace(/\.tsx?$/, "");
}

// importsOf maps each name a file imports to its module and exported name
// ("*" for a namespace import).
function importsOf(file: string, program: Node): Map<string, { module: string; name: string }> {
  const out = new Map<string, { module: string; name: string }>();
  for (const decl of program.body as Node[]) {
    if (decl.type !== "ImportDeclaration") continue;
    const module = moduleOf(file, (decl.source as Node).value as string);
    if (!module) continue;
    for (const spec of decl.specifiers as Node[]) {
      const local = (spec.local as Node).name as string;
      if (spec.type === "ImportSpecifier") {
        const imported = spec.imported as Node;
        out.set(local, { module, name: (imported.name ?? imported.value) as string });
      } else if (spec.type === "ImportDefaultSpecifier") out.set(local, { module, name: "default" });
      else if (spec.type === "ImportNamespaceSpecifier") out.set(local, { module, name: "*" });
    }
  }
  return out;
}

// listedComponent finds the list entry a JSX tag renders, through the file's
// imports: <Card>, <FlagCard> for { Card as FlagCard }, <UI.Card> for
// import * as UI.
function listedComponent(
  tag: Node,
  imports: Map<string, { module: string; name: string }>,
): { key: string; entry: Entry } | undefined {
  let found: { module: string; name: string } | undefined;
  if (tag.type === "JSXIdentifier") found = imports.get(tag.name as string);
  else if (tag.type === "JSXMemberExpression" && (tag.object as Node).type === "JSXIdentifier") {
    const ns = imports.get((tag.object as Node).name as string);
    if (ns?.name === "*") found = { module: ns.module, name: (tag.property as Node).name as string };
  }
  const entry = found ? UNNAMEABLE_COMPONENTS[found.module]?.[found.name] : undefined;
  return found && entry !== undefined ? { key: `${found.module}#${found.name}`, entry } : undefined;
}

// unnameable says whether an opening tag renders an element that may not be
// named, given what was written on it.
function unnameable(
  opening: Node,
  attrs: { names: Set<string>; role?: string; falses: Set<string> },
  imports: Map<string, { module: string; name: string }>,
): boolean {
  const tag = jsxName(opening.name as Node);
  const listed = listedComponent(opening.name as Node, imports);
  if (listed) {
    const entry = listed.entry;
    if (typeof entry !== "string" && entry.roleDropped) return true;
    if (typeof entry !== "string" && entry.nameableWhenFalse && attrs.falses.has(entry.nameableWhenFalse)) return false;
    if (listed.key === "components/ui/badge#Badge" && attrs.names.has("asChild")) return false;
    return attrs.role === undefined || UNNAMEABLE_ROLES.has(attrs.role);
  }
  if (attrs.role !== undefined) return UNNAMEABLE_ROLES.has(attrs.role);
  return /^[a-z]/.test(tag) && (UNNAMEABLE_TAGS.has(tag) || (tag === "a" && !attrs.names.has("href")));
}

// componentsOf lists a file's components: a capitalised function declaration,
// or a capitalised const set to an arrow or function expression (also inside
// forwardRef(…) or memo(…)).
function componentsOf(program: Node): Array<{ name: string; fn: Node }> {
  const out: Array<{ name: string; fn: Node }> = [];
  walk(program, (n) => {
    if (n.type === "FunctionDeclaration" && n.id) {
      out.push({ name: (n.id as Node).name as string, fn: n });
    } else if (n.type === "VariableDeclarator" && (n.id as Node).type === "Identifier" && n.init) {
      let init = n.init as Node;
      if (init.type === "CallExpression" && (init.arguments as Node[])[0]) init = (init.arguments as Node[])[0];
      if (init.type === "ArrowFunctionExpression" || init.type === "FunctionExpression") {
        out.push({ name: (n.id as Node).name as string, fn: init });
      }
    }
  });
  return out.filter((c) => /^[A-Z]/.test(c.name));
}

// exportsOf lists the names a module exports.
function exportsOf(program: Node): Set<string> {
  const out = new Set<string>();
  for (const decl of program.body as Node[]) {
    if (decl.type !== "ExportNamedDeclaration") continue;
    for (const spec of (decl.specifiers as Node[]) ?? []) {
      const exported = spec.exported as Node;
      out.add((exported.name ?? exported.value) as string);
    }
    const d = decl.declaration as Node | null;
    if (d?.type === "FunctionDeclaration" && d.id) out.add((d.id as Node).name as string);
    if (d?.type === "VariableDeclaration") {
      for (const v of d.declarations as Node[]) if ((v.id as Node).type === "Identifier") out.add((v.id as Node).name as string);
    }
  }
  return out;
}

function sources(dir: string, withUi = false, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      // Flag's registry code (unless asked for), generated API types, the
      // vendored highlighter and fonts.
      if ((path === UI_DIR && !withUi) || ["generated", "highlight", "fonts"].includes(name)) continue;
      sources(path, withUi, out);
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
      const imports = importsOf(file, program);
      walk(program, (n) => {
        if (n.type !== "JSXOpeningElement") return;
        const attrs = attributesOf(n);
        if (!attrs.names.has("aria-label") && !attrs.names.has("aria-labelledby")) return;
        labelled += 1;
        if (!unnameable(n, attrs, imports)) return;
        const tag = jsxName(n.name as Node);
        const key = `${rel} <${tag}>`;
        found[key] = (found[key] ?? 0) + 1;
        where.push(`${rel}:${lineOf(code, n.start)} <${tag}${attrs.role ? ` role="${attrs.role}"` : ""}>`);
      });
    }
    // The scan reached the app's labels, rather than passing on nothing.
    expect(labelled).toBeGreaterThan(300);
    const expected = Object.fromEntries(Object.entries(ALLOWED).map(([key, v]) => [key, v.count]));
    expect(found, where.join("\n")).toEqual(expected);
  });

  it("lists every component whose markup starts with such an element and gets its rest props", () => {
    const missing: string[] = [];
    let components = 0;
    for (const file of sources(SRC_DIR, true)) {
      const module = relative(SRC_DIR, file).split("\\").join("/").replace(/\.tsx$/, "");
      const { program } = parse(file);
      const imports = importsOf(file, program);
      for (const { name, fn } of componentsOf(program)) {
        components += 1;
        // The first element the component writes is the one its props reach…
        let first: Node | undefined;
        walk(fn.body, (m) => {
          if (m.type === "JSXOpeningElement" && (!first || m.start < first.start)) first = m;
        });
        if (!first) continue;
        // …and only if it is given the component's rest props: { a, ...props }.
        const param = (fn.params as Node[])[0];
        const rest = param?.type === "ObjectPattern" ? (param.properties as Node[]).find((p) => p.type === "RestElement") : undefined;
        const restName = (rest?.argument as Node | undefined)?.name;
        const passesProps = (first.attributes as Node[]).some(
          (a) => a.type === "JSXSpreadAttribute" && (a.argument as Node).type === "Identifier" && (a.argument as Node).name === restName,
        );
        if (!restName || !passesProps) continue;
        const attrs = attributesOf(first);
        // The role the component writes, as if a caller wrote no role of its own.
        if (unnameable(first, attrs, imports) && UNNAMEABLE_COMPONENTS[module]?.[name] === undefined) {
          missing.push(`${module}: ${name} <${jsxName(first.name as Node)}>`);
        }
      }
    }
    expect(components).toBeGreaterThan(500);
    expect(missing).toEqual([]);
  });

  it("lists only names their module still exports", () => {
    const stale: string[] = [];
    for (const [module, entries] of Object.entries(UNNAMEABLE_COMPONENTS)) {
      const file = join(SRC_DIR, `${module}.tsx`);
      const exported = existsSync(file) ? exportsOf(parse(file).program) : new Set<string>();
      for (const name of Object.keys(entries)) if (!exported.has(name)) stale.push(`${module}#${name}`);
    }
    expect(stale).toEqual([]);
  });
});
