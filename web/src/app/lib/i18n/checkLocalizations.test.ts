import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

import { afterAll, describe, expect, it } from "vitest";

// tools/check-localizations.cjs (npm run lint) on a small fixture tree: what
// it refuses, in the words it refuses it with, and what it lets through. The
// whole of src/ is the real test; these pin the attribute and component-prop
// rules, the Flag registry rule and translate="no" in a few lines each.
const WEB = join(import.meta.dirname ?? __dirname, "../../../..");
const root = mkdtempSync(join(tmpdir(), "check-localizations-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));

const files: Record<string, string> = {
  "src/app/lib/i18n/es.json": JSON.stringify({ Delete: "Eliminar" }),
  "src/app/lib/i18n/pt.json": JSON.stringify({ Delete: "Eliminar" }),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  // A Flag registry copy with English of its own behind a boolean prop.
  "src/components/ui/sheet.tsx": [
    "export function SheetContent({ showCloseButton = true }: { showCloseButton?: boolean }) {",
    '  return <div>{showCloseButton && <button><span className="sr-only">Close</span></button>}</div>;',
    "}",
  ].join("\n"),
  "src/app/refuse/title.tsx": 'export const A = () => <button title="Delete the chat" />;',
  "src/app/refuse/template.tsx": "export const A = ({ n }: { n: number }) => <button title={`Tools, ${n} on`} />;",
  "src/app/refuse/prop.tsx": [
    "function Badge({ verb }: { verb: string }) {",
    "  return <span>{verb}</span>;",
    "}",
    'export const A = () => <Badge verb="Runs as" />;',
  ].join("\n"),
  "src/app/refuse/registry.tsx": [
    'import { SheetContent } from "@/components/ui/sheet";',
    "export const A = () => <SheetContent />;",
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { SheetContent } from "@/components/ui/sheet";',
    "function Slug({ example }: { example: string }) {",
    '  return <input translate="no" placeholder={example} />;',
    "}",
    "function Mono({ id }: { id: string }) {",
    '  return <span translate="no">{id}</span>;',
    "}",
    "export const A = () => (",
    "  <div>",
    '    <button title={t("Delete")} />',
    '    <Slug example="my-server" />',
    '    <Mono id="gmail" />',
    "    <SheetContent showCloseButton={false} />",
    '    <span title="python" translate="no" />',
    '    <img alt="" />',
    "  </div>",
    ");",
  ].join("\n"),
};
for (const [file, text] of Object.entries(files)) {
  mkdirSync(dirname(join(root, file)), { recursive: true });
  writeFileSync(join(root, file), text + "\n");
}

describe("check-localizations", () => {
  it("refuses English in attributes, shown props and Flag defaults, and names where it shows", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), root], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'src/app/refuse/prop.tsx:4: verb="Runs as" goes to <Badge>, which shows verb (src/app/refuse/prop.tsx:2); give it t(), or mark where Badge shows it translate="no"',
      'src/app/refuse/registry.tsx:2: <SheetContent> shows Flag\'s English "Close" (src/components/ui/sheet.tsx); pass showCloseButton={false} and add our own control with t()',
      "src/app/refuse/template.tsx:1: title=`Tools, ${n} on` is English a person reads or hears; give it t(), or mark text that is not words translate=\"no\"",
      'src/app/refuse/title.tsx:1: title="Delete the chat" is English a person reads or hears; give it t(), or mark text that is not words translate="no"',
    ]);
  }, 30_000);
});

// QA #2102: messages written once for every count read "2 chats compartidos
// pasará a Solo tú" and "1 conversa … serão movidos". A count picks its whole
// message; plural()'s "N things" is a label, never part of a sentence; a
// translation does not hedge a plural with "(s)".
const countRoot = mkdtempSync(join(tmpdir(), "check-localizations-counts-"));
afterAll(() => rmSync(countRoot, { recursive: true, force: true }));

const catalog = (language: "es" | "pt") => JSON.stringify({
  Delete: "Eliminar",
  "1 file": language === "es" ? "1 archivo" : "1 ficheiro",
  "{0} files": language === "es" ? "{0} archivos" : "{0} ficheiros",
  "{0} will become Only you": language === "es" ? "{0} pasará a Solo tú" : "{0} passará a Apenas para si",
  "Paused {0} item(s)": language === "es" ? "Se pausaron {0} elemento(s)" : "{0} item(ns) pausado(s)",
  "Window: {0} · {1}": language === "es" ? "Periodo: {0} · {1}" : "Período: {0} · {1}",
  "{0} members can open it": language === "es" ? "Los miembros de {0} pueden abrirlo" : "Os membros de {0} podem abri-lo",
});
const countFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": catalog("es"),
  "src/app/lib/i18n/pt.json": catalog("pt"),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/refuse/counted.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (n: number) => t("{0} files", [n]);',
  ].join("\n"),
  "src/app/refuse/plural.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { plural } from "@/app/shared/lib/format";',
    'export const b = (n: number) => t("{0} will become Only you", [plural(n, "shared chat")]);',
  ].join("\n"),
  "src/app/refuse/hedge.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const c = (n: number) => (n === 1 ? t("Delete") : t("Paused {0} item(s)", [n]));',
  ].join("\n"),
  "src/app/refuse/marker.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "// never-one: nothing below puts a count before a plural noun.",
    'export const d = t("Delete");',
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { plural } from "@/app/shared/lib/format";',
    'export const a = (n: number) => (n === 1 ? t("1 file") : t("{0} files", [n]));',
    'export const b = (n: number) => t(n === 1 ? "1 file" : "{0} files", [n]);',
    "export function c(n: number) {",
    '  if (n === 1) return t("1 file");',
    '  return t("{0} files", [n]);',
    "}",
    "// never-one: MAX_FILES is 20.",
    'export const d = t("{0} files", [20]);',
    'export const e = (n: number) => t("Window: {0} · {1}", [t("Delete"), plural(n, "file")]);',
    'export const f = (team: string) => t("{0} members can open it", [team]);',
  ].join("\n"),
};
for (const [file, text] of Object.entries(countFiles)) {
  mkdirSync(dirname(join(countRoot, file)), { recursive: true });
  writeFileSync(join(countRoot, file), text + "\n");
}

describe("check-localizations, counted messages", () => {
  it("refuses a message written once for every count, plural() inside a sentence, a hedged plural and a stray never-one marker", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), countRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'src/app/refuse/counted.tsx:2: "{0} files" puts a count before "{0} files" for every count, so Spanish and Portuguese cannot make its words agree with 1; choose the message by count (n === 1 ? t("1 …") : t("{0} …", [n])), or mark a count that is never 1 with // never-one: <reason>',
      'src/app/refuse/hedge.tsx:2: es hedges a plural in "Se pausaron {0} elemento(s)"; choose the message by count instead',
      'src/app/refuse/hedge.tsx:2: pt hedges a plural in "{0} item(ns) pausado(s)"; choose the message by count instead',
      "src/app/refuse/marker.tsx:2: a // never-one: marker with no message under it that puts a count before a plural noun; remove it",
      'src/app/refuse/plural.tsx:3: "{0} will become Only you" puts plural()\'s "N things" into a sentence at {0}, where Spanish and Portuguese words around it cannot agree with the count; choose the whole message by count, or keep the phrase a label between separators',
    ]);
  }, 30_000);
});
