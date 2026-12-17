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
