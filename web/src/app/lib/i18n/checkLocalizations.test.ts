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
// pasará a Solo tú" and "1 conversa … serão movidos". A message with a count
// is written twice, whole, and tCount or richCount chooses between them: a
// counted message passes only as the other-form of one whose n is its count,
// or under never-one. A count's label ("N things") is never part of a
// sentence; a translation does not hedge a plural with "(s)".
const countRoot = mkdtempSync(join(tmpdir(), "check-localizations-counts-"));
afterAll(() => rmSync(countRoot, { recursive: true, force: true }));

const catalog = (language: "es" | "pt") => JSON.stringify({
  Delete: "Eliminar",
  "1 file": language === "es" ? "1 archivo" : "1 arquivo",
  "1 file in {1}": language === "es" ? "1 archivo en {1}" : "1 arquivo em {1}",
  "{0} file": language === "es" ? "{0} archivo" : "{0} arquivo",
  "{0} files": language === "es" ? "{0} archivos" : "{0} arquivos",
  "{0} files in 1 folder": language === "es" ? "{0} archivos en 1 carpeta" : "{0} arquivos em 1 pasta",
  "{0} files in {1} folders": language === "es" ? "{0} archivos en {1} carpetas" : "{0} arquivos em {1} pastas",
  "1 shared chat": language === "es" ? "1 chat compartido" : "1 chat partilhado",
  "{0} shared chats": language === "es" ? "{0} chats compartidos" : "{0} chats partilhados",
  "{0} will become Only you": language === "es" ? "{0} pasará a Solo tú" : "{0} passará a Apenas para si",
  "Paused {0} item(s)": language === "es" ? "Se pausaron {0} elemento(s)" : "{0} item(ns) pausado(s)",
  "Window: {0} · {1}": language === "es" ? "Periodo: {0} · {1}" : "Período: {0} · {1}",
  "{0} members can open it": language === "es" ? "Los miembros de {0} pueden abrirlo" : "Os membros de {0} podem abri-lo",
  "1 person": language === "es" ? "1 persona" : "1 pessoa",
  "{0} people": language === "es" ? "{0} personas" : "{0} pessoas",
});
const countFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": catalog("es"),
  "src/app/lib/i18n/pt.json": catalog("pt"),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  // A counted message with no one-form: wrong at 1.
  "src/app/refuse/counted.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (n: number) => t("{0} files", [n]);',
  ].join("\n"),
  "src/app/refuse/people.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const k = (n: number) => t("{0} people", [n]);',
  ].join("\n"),
  // `${n}` is the count, not text.
  "src/app/refuse/template.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const j = (n: number) => t("{0} files", [`${n}`]);',
  ].join("\n"),
  // A comparison by hand is no longer read as choosing the count.
  "src/app/refuse/by-hand.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (n: number) => (n === 1 ? t("1 file") : t("{0} files", [n]));',
    'export const b = (n: number) => t(n === 1 ? "1 file" : "{0} files", [n]);',
    "export function c(n: number) {",
    '  if (n === 1) return t("1 file");',
    '  return t("{0} files", [n]);',
    "}",
  ].join("\n"),
  // One-forms that do not match their other-form.
  "src/app/refuse/same.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const i = (n: number) => tCount(n, "{0} files", "{0} files");',
  ].join("\n"),
  "src/app/refuse/swapped.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const i = (n: number) => tCount(n, "{0} files", "1 file");',
  ].join("\n"),
  "src/app/refuse/extra-placeholder.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const i = (n: number, dir: string) => tCount(n, "1 file in {1}", "{0} files", [n, dir]);',
  ].join("\n"),
  // The count shown is not the count that chooses.
  "src/app/refuse/other-count.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const g = (page: number, n: number) => tCount(page, "1 file", "{0} files", [n]);',
  ].join("\n"),
  "src/app/refuse/not-literal.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'const one = "1 file";',
    'export const g = (n: number, other: string) => tCount(n, one, other);',
  ].join("\n"),
  "src/app/refuse/count-form.tsx": [
    'import { countForm, t } from "@/app/lib/i18n";',
    'export const g = (n: number) => t(countForm(n, "1 file", "{0} files"), [n]);',
  ].join("\n"),
  // The check knows a count's call by its name.
  "src/app/refuse/import-count-form.tsx": [
    'import { countForm as pick } from "@/app/lib/i18n";',
    "export const f = pick;",
  ].join("\n"),
  "src/app/refuse/renamed.tsx": [
    'import { tCount as count } from "@/app/lib/i18n";',
    'import { richCount as richCounted } from "@/app/lib/i18n/rich";',
    'export const a = (n: number) => count(n, "1 file", "{0} files");',
    'export const b = (n: number) => richCounted(n, "1 file", "{0} files");',
  ].join("\n"),
  "src/app/refuse/namespace.tsx": [
    'import * as i18n from "@/app/lib/i18n";',
    'import * as rich from "@/app/lib/i18n/rich";',
    'export const a = (n: number) => i18n.tCount(n, "1 file", "{0} files");',
    'export const b = (n: number) => i18n.t(i18n.countForm(n, "1 file", "{0} files"), [n]);',
    'export const c = (n: number) => rich.richCount(n, "1 file", "{0} files");',
  ].join("\n"),
  "src/app/refuse/label.tsx": [
    'import { t, tCount } from "@/app/lib/i18n";',
    'export const b = (n: number) => t("{0} will become Only you", [tCount(n, "1 shared chat", "{0} shared chats")]);',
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
    'import { formatNumber, t, tCount } from "@/app/lib/i18n";',
    'import { richCount } from "@/app/lib/i18n/rich";',
    'export const a = (n: number) => tCount(n, "1 file", "{0} files");',
    'export const b = (n: number) => tCount(n, "1 file", "{0} files", [formatNumber(n)]);',
    'export const c = (d: { files: number }) => tCount(d.files, "1 file", "{0} files");',
    "export function h(rows: string[]) {",
    "  const count = rows.length;",
    '  return tCount(count, "1 file", "{0} files", [String(rows.length)]);',
    "}",
    'export const j = (n: number) => tCount(n, "1 person", "{0} people");',
    // A one-form may show the count's placeholder with its singular noun.
    'export const k = (n: number) => tCount(n, "{0} file", "{0} files");',
    'export const l = (n: number) => richCount(n, "1 file", "{0} files", <b>{n}</b>);',
    // A count's label between separators.
    'export const e = (n: number) => t("Window: {0} · {1}", [t("Delete"), tCount(n, "{0} file", "{0} files")]);',
    'export const f = (team: string) => t("{0} members can open it", [team]);',
    "// never-one: MAX_FILES is 20.",
    'export const d = t("{0} files", [20]);',
    // Two counts: one chosen by its own comparison, the other by tCount.
    "export function m(files: number, folders: number) {",
    '  if (files === 1) return t("Delete");',
    "  // never-one: {0} is the files' count; one file returns above.",
    '  return tCount(folders, "{0} files in 1 folder", "{0} files in {1} folders", [files, folders]);',
    "}",
  ].join("\n"),
};
for (const [file, text] of Object.entries(countFiles)) {
  mkdirSync(dirname(join(countRoot, file)), { recursive: true });
  writeFileSync(join(countRoot, file), text + "\n");
}

describe("check-localizations, counted messages", () => {
  const everyCount = (site: string, noun: string) =>
    `${site}: "${noun}" puts a count before "${noun}" for every count, so Spanish and Portuguese cannot make its words agree with 1; write it with its one-form, tCount(n, "1 …", "{0} …") (lib/i18n; richCount for elements), or mark a count that is never 1 with // never-one: <reason>`;
  it("refuses a counted message outside tCount, a one-form that does not match, a count that does not choose, a helper the check cannot read by name, a label inside a sentence, a hedged plural and a stray never-one marker", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), countRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'es: "Paused {0} item(s)" hedges a plural in "Se pausaron {0} elemento(s)"; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)',
      'pt: "Paused {0} item(s)" hedges a plural in "{0} item(ns) pausado(s)"; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)',
      // A comparison by hand, in each of its shapes, is a message for every count.
      everyCount("src/app/refuse/by-hand.tsx:2", "{0} files"),
      everyCount("src/app/refuse/by-hand.tsx:3", "{0} files"),
      everyCount("src/app/refuse/by-hand.tsx:6", "{0} files"),
      'src/app/refuse/count-form.tsx:1: imports countForm: countForm() hides a count\'s two messages from this check; call tCount (lib/i18n) or richCount (lib/i18n/rich) with both messages',
      'src/app/refuse/count-form.tsx:2: countForm() hides a count\'s two messages from this check; call tCount (lib/i18n) or richCount (lib/i18n/rich) with both messages',
      everyCount("src/app/refuse/counted.tsx:2", "{0} files"),
      'src/app/refuse/extra-placeholder.tsx:2: the one-form "1 file in {1}" fills {1}, which the other-form "{0} files" does not have; both forms take the same values, so number the one-form\'s placeholders as the other-form does',
      'src/app/refuse/hedge.tsx:2: "Paused {0} item(s)" hedges a plural; write the message with its one-form (tCount(n, "1 …", "{0} …")), or choose it by how many things it names',
      'src/app/refuse/import-count-form.tsx:1: imports countForm: countForm() hides a count\'s two messages from this check; call tCount (lib/i18n) or richCount (lib/i18n/rich) with both messages',
      'src/app/refuse/label.tsx:2: "{0} will become Only you" puts a count\'s label ("N things") into a sentence at {0}, where Spanish and Portuguese words around it cannot agree with the count; write the whole message with tCount, or keep the phrase a label between separators',
      "src/app/refuse/marker.tsx:2: a // never-one: marker with no message under it that puts a count before a plural noun; remove it",
      'src/app/refuse/namespace.tsx:3: i18n.tCount() is not read by this check, which knows a count\'s call by its name; import tCount by name from lib/i18n and call tCount(…)',
      'src/app/refuse/namespace.tsx:4: countForm() hides a count\'s two messages from this check; call tCount (lib/i18n) or richCount (lib/i18n/rich) with both messages',
      'src/app/refuse/namespace.tsx:5: rich.richCount() is not read by this check, which knows a count\'s call by its name; import richCount by name from lib/i18n/rich and call richCount(…)',
      "src/app/refuse/not-literal.tsx:3: tCount takes its one-form and its other-form as string literals, which this check reads; write both messages at the call",
      // page chooses, n is shown.
      'src/app/refuse/other-count.tsx:2: "{0} files" puts a count before "{0} files", but {0} is not tCount\'s n (page); give that count a tCount of its own, or mark a count that is never 1 there with // never-one: <reason>',
      everyCount("src/app/refuse/people.tsx:2", "{0} people"),
      'src/app/refuse/renamed.tsx:1: imports tCount as count; this check reads a count\'s two messages only in a call named tCount, so import it by that name from lib/i18n',
      'src/app/refuse/renamed.tsx:2: imports richCount as richCounted; this check reads a count\'s two messages only in a call named richCount, so import it by that name from lib/i18n/rich',
      'src/app/refuse/same.tsx:2: "{0} files" is both the one-form and the other-form; write the one-form for a count of 1 ("1 …")',
      'src/app/refuse/swapped.tsx:2: "{0} files" is the one-form for a count of 1 yet still says "{0} files"; write the one-form with 1 ("1 …")',
      everyCount("src/app/refuse/template.tsx:2", "{0} files"),
    ]);
  }, 30_000);
});

// QA #2102: "Bento isn’t shared with Elcano, so “Q3” will stop being shared,
// along with 3 shared files" was five translated pieces around two chips,
// which Spanish and Portuguese could neither reorder nor make agree. A
// sentence is one message; the check refuses a message shaped like a piece
// of one, a piece glued to other words, and an element built from several
// messages with words between them.
const wholeRoot = mkdtempSync(join(tmpdir(), "check-localizations-whole-"));
afterAll(() => rmSync(wholeRoot, { recursive: true, force: true }));

const wholeSources = [
  "Delete", ", along with your files", "No skills match “", "every", "Shared with", "or pick a different model",
  " and by public link", "Retrying", "Please wait", "and repair", "{0} {1}", "Shared with {0}", "Add to",
  "— No team", " · Please wait", " — missing: {0}", "· last by", "shared by your team", "Read in {0:every} chat", "Owner:", "Add to:",
];
// A translation writes its language's quotes (« »), as quoteEntries asks.
const wholeCatalog = (language: "es" | "pt") =>
  JSON.stringify(Object.fromEntries(wholeSources.map((source) => [source, `${source.replace("“", "«")} (${language})`])));
const wholeFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": wholeCatalog("es"),
  "src/app/lib/i18n/pt.json": wholeCatalog("pt"),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/refuse/punctuation.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ name }: { name: string }) => <p>{name}{t(", along with your files")}</p>;',
  ].join("\n"),
  "src/app/refuse/opener.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ q }: { q: string }) => <p>{t("No skills match “")}{q}”.</p>;',
  ].join("\n"),
  "src/app/refuse/alone.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = t("every");',
  ].join("\n"),
  "src/app/refuse/space.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = t(" and by public link");',
  ].join("\n"),
  "src/app/refuse/glued-end.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ team }: { team: string }) => <p>{t("Shared with")} {team}</p>;',
  ].join("\n"),
  "src/app/refuse/glued-start.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ name }: { name: string }) => <p>{name} {t("or pick a different model")}</p>;',
  ].join("\n"),
  // Inside a phrase element that holds only the message, it is glued where
  // that element is.
  "src/app/refuse/phrase.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ n }: { n: number }) => <p>{n} <strong>{t("and repair")}</strong></p>;',
  ].join("\n"),
  "src/app/refuse/plus.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (team: string) => t("Shared with") + team;',
  ].join("\n"),
  "src/app/refuse/value.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (team: string) => t("{0} {1}", [t("Shared with"), team]);',
  ].join("\n"),
  "src/app/refuse/pieces.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ code }: { code: number }) => <p>{t("Retrying")} {code} {t("Please wait")}</p>;',
  ].join("\n"),
  "src/app/refuse/template.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "export const a = (title: string) => `${t(\"Delete\")} ${title}?`;",
  ].join("\n"),
  "src/app/refuse/marker.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "// whole-message: nothing below is a piece of a sentence.",
    'export const a = t("Delete");',
  ].join("\n"),
  // A " · " label that ends on a word needing what follows it.
  "src/app/refuse/dot-label.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ size, name }: { size: string; name: string }) => <p>{size}{" "}{t("· last by")} {name}</p>;',
  ].join("\n"),
  // A count's words after the count: "1 compartidos" in Spanish.
  "src/app/refuse/after-value.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = ({ count }: { count: number }) => <button>{count} {t("shared by your team")}</button>;',
  ].join("\n"),
  // t() does not fill a wrap slot: the page would read "{0:every}".
  "src/app/refuse/wrap-in-t.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = t("Read in {0:every} chat");',
  ].join("\n"),
  // A marker names its reason, and covers one finding.
  "src/app/refuse/marker-reason.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "export const A = () => (",
    "  <p>",
    "    {/* whole-message: label */}",
    '    {t("Add to")}',
    '    <button>{t("Delete")}</button>',
    "  </p>",
    ");",
  ].join("\n"),
  "src/app/refuse/marker-twice.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "// whole-message: the first label on this line stands alone.",
    'export const a = (team: string) => [t("Shared with") + team, t("Shared with") + team];',
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { rich } from "@/app/lib/i18n/rich";',
    "export const A = ({ team, name, missing }: { team: string; name: string; missing: string }) => (",
    "  <div>",
    "    <p>{t(\"Owner:\")} {name}</p>",
    "    <p>{t(\"Add to:\")}<button>{t(\"Delete\")}</button></p>",
    "    <p>{rich(\"Read in {0:every} chat\", (words) => <b>{words}</b>)}</p>",
    "    <p>{rich(\"Shared with {0}\", <strong>{team}</strong>)}</p>",
    "    <p>{t(\"Retrying\")}<span> · </span>{t(\"Please wait\")}</p>",
    "    <p>{t(\"Delete\")}{t(\" · Please wait\")}</p>",
    "    <p>{name} {t(\"— No team\")}</p>",
    "    <div><h3>{t(\"Delete\")}</h3>{t(\"Please wait\")}</div>",
    "    <p>",
    "      {/* whole-message: the label of the buttons after it. */}",
    "      {t(\"Add to\")}",
    "      <button>{t(\"Delete\")}</button>",
    "    </p>",
    "    <p>",
    "      {name}",
    "      {/* whole-message: a label of its own after the name. */}",
    "      {missing",
    "        ? t(\" — missing: {0}\", [missing])",
    "        : \"\"}",
    "    </p>",
    "  </div>",
    ");",
  ].join("\n"),
};
for (const [file, text] of Object.entries(wholeFiles)) {
  mkdirSync(dirname(join(wholeRoot, file)), { recursive: true });
  writeFileSync(join(wholeRoot, file), text + "\n");
}

describe("check-localizations, whole sentences", () => {
  const advice = "write the whole sentence as one message with placeholders (rich() for elements), or mark a message that is whole by itself with // whole-message: <reason>";
  const piece = (site: string, source: string, why: string) =>
    `${site}: ${JSON.stringify(source)} ${why}: it is a piece of a sentence, which Spanish and Portuguese cannot reorder or make agree; ${advice}`;
  it("refuses a message shaped like a piece, a piece glued to other words, an element built from pieces and a stray whole-message marker, and lets labels, separators and marked messages through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), wholeRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      `src/app/refuse/after-value.tsx:2: "shared by your team" starts in lowercase right after {count} in its element: it is a piece of a sentence, which Spanish and Portuguese cannot reorder or make agree; ${advice}`,
      piece("src/app/refuse/alone.tsx:2", "every", "is a single word of a sentence"),
      piece("src/app/refuse/dot-label.tsx:2", "· last by", 'ends with "by" and is glued to other words here (beside other words in its element)'),
      piece("src/app/refuse/glued-end.tsx:2", "Shared with", 'ends with "with" and is glued to other words here (beside other words in its element)'),
      piece("src/app/refuse/glued-start.tsx:2", "or pick a different model", 'starts with "or" and is glued to other words here (beside other words in its element)'),
      "src/app/refuse/marker-reason.tsx:4: a // whole-message: marker without its reason; say in a few words why the message is whole there",
      piece("src/app/refuse/marker-reason.tsx:5", "Add to", 'ends with "to" and is glued to other words here (beside other words in its element)'),
      piece("src/app/refuse/marker-twice.tsx:3", "Shared with", 'ends with "with" and is glued to other words here (in a + with other text)'),
      "src/app/refuse/marker.tsx:2: a // whole-message: marker with no message or element under it that the check would refuse as a piece of a sentence; remove it",
      piece("src/app/refuse/opener.tsx:2", "No skills match “", "ends on an opening bracket or quote"),
      piece("src/app/refuse/phrase.tsx:2", "and repair", 'starts with "and" and is glued to other words here (beside other words in its element)'),
      `src/app/refuse/pieces.tsx:2: <p> builds a sentence from 2 messages and the text, values or elements between them, which Spanish and Portuguese cannot reorder or make agree; ${advice}`,
      piece("src/app/refuse/plus.tsx:2", "Shared with", 'ends with "with" and is glued to other words here (in a + with other text)'),
      piece("src/app/refuse/punctuation.tsx:2", ", along with your files", 'starts in the middle of a sentence (",")'),
      piece("src/app/refuse/space.tsx:2", " and by public link", 'starts with " and", to follow other text'),
      `src/app/refuse/template.tsx:2: "Delete" is glued into \`\${t("Delete")} \${title}?\`, whose own words or punctuation Spanish and Portuguese cannot reorder; ${advice}`,
      piece("src/app/refuse/value.tsx:2", "Shared with", 'ends with "with" and is glued to other words here (as a value of another message)'),
      'src/app/refuse/wrap-in-t.tsx:2: "Read in {0:every} chat" has a wrap slot ({0:…}), which only rich() fills; t() would show it as it is',
    ]);
  }, 30_000);
});

// QA #2102 (FU-39): Admin → Chats called a patrol "ACTIVO" / "ATIVO" because
// it shared the tasks' "active". A word the catalogs translate per noun
// ("active\u0004patrol") is never used without one, in any case or after a
// " · ", the catalogs keep no entry without one beside the pairs, each noun
// is one the check knows the gender of, and each pair's word agrees with it
// unless the phrase holds a noun of its own. A describing word shown alone
// on a badge or as an option's label names its noun before any pair exists.
const nounRoot = mkdtempSync(join(tmpdir(), "check-localizations-nouns-"));
afterAll(() => rmSync(nounRoot, { recursive: true, force: true }));
const nounCatalog = (language: "es" | "pt") =>
  JSON.stringify(
    language === "es"
      ? {
        Archived: "Archivado", "Archived\u0004chats": "Archivados", "active\u0004patrol": "activo", "active\u0004task": "activa",
        "paused\u0004patrol": "en pausa", "ok\u0004widget": "correcto", "alerted\u0004budget": "alerta enviada",
        "Hidden\u0004item": "Oculto", Pinned: "Fijado", All: "Todos", Patrol: "Patrulla", Untitled: "Sin título", Created: "Creado",
      }
      : {
        Archived: "Arquivado", "Archived\u0004chats": "Arquivados", "active\u0004patrol": "ativa", "active\u0004task": "ativa",
        "paused\u0004patrol": "em pausa", "ok\u0004widget": "correto", "alerted\u0004budget": "alerta enviado",
        "Hidden\u0004item": "Oculto", Pinned: "Fixado", All: "Todos", Patrol: "Patrulha", Untitled: "Sem título", Created: "Criado",
      },
  );
const nounFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": nounCatalog("es"),
  "src/app/lib/i18n/pt.json": nounCatalog("pt"),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/refuse/bare.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = () => <span>{t("active")}</span>;',
  ].join("\n"),
  "src/app/refuse/case.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = () => <span>{t("archived")}</span>;',
    'export const B = () => <span>{t(" · Archived")}</span>;',
  ].join("\n"),
  "src/app/refuse/badge.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const A = () => <ConnBadge>{t("Pinned")}</ConnBadge>;',
  ].join("\n"),
  "src/app/refuse/option.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const OPTIONS = [{ value: "all", label: t("All") }];',
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "export const A = () => (",
    "  <ul>",
    '    <li>{t("Archived\\u0004chats")}</li>',
    '    <li>{t("Archived")}</li>',
    '    <li>{t("active\\u0004patrol")}</li>',
    '    <li>{t("active\\u0004task")}</li>',
    '    <li>{t("paused\\u0004patrol")}</li>',
    '    <li>{t("ok\\u0004widget")}</li>',
    '    <li>{t("alerted\\u0004budget")}</li>',
    '    <li><ConnBadge>{t("Hidden\\u0004item")}</ConnBadge></li>',
    '    <li><ConnBadge>{t("Patrol")}</ConnBadge></li>',
    '    <li><StatusChip>{t("Untitled")}</StatusChip></li>',
    "  </ul>",
    ");",
    'export const FIELDS = [{ label: t("Created"), node: null }];',
  ].join("\n"),
};
for (const [file, text] of Object.entries(nounFiles)) {
  mkdirSync(dirname(join(nounRoot, file)), { recursive: true });
  writeFileSync(join(nounRoot, file), text + "\n");
}

describe("check-localizations, words that agree with a noun", () => {
  const bare = (site: string, source: string, pairs: string) =>
    `${site}: ${JSON.stringify(source)} agrees with the thing it describes in Spanish and Portuguese, and the catalogs translate it per noun (${pairs}); name its noun after \\u0004: t(${JSON.stringify(`${source}\u0004<noun>`).replace("\u0004", "\\u0004")})`;
  it("refuses a word used without its noun (any case, after a \" · \"), an entry kept without one, an unknown noun, a word of the other gender and a describing word alone on a badge or an option, and lets phrases with nouns of their own, nouns and fields through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), nounRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      '"Archived" is a word the catalogs translate per noun ("Archived\\u0004chats"); give its uses a noun and remove its entry without one from every catalog',
      '"ok\\u0004widget" names the noun "widget", which tools/check-localizations.cjs does not know; add it to NOUNS with the gender and number of its Spanish and Portuguese word',
      'es: "activo" for "active\\u0004patrol" is masculine singular, but the es word for a patrol is feminine singular (NOUNS)',
      bare("src/app/accept.tsx:5", "Archived", '"Archived\\u0004chats"'),
      'src/app/refuse/badge.tsx:2: "Pinned" is shown alone in <ConnBadge>, where it describes a thing it does not name, and es "Fijado" agrees with one thing; name the thing after \\u0004: t("Pinned\\u0004<noun>")',
      bare("src/app/refuse/bare.tsx:2", "active", '"active\\u0004patrol", "active\\u0004task"'),
      bare("src/app/refuse/case.tsx:2", "archived", '"Archived\\u0004chats"'),
      bare("src/app/refuse/case.tsx:3", " · Archived", '"Archived\\u0004chats"'),
      'src/app/refuse/option.tsx:2: "All" is shown alone as an option\'s label, where it describes a thing it does not name, and es "Todos" agrees with one thing; name the thing after \\u0004: t("All\\u0004<noun>")',
    ]);
  }, 30_000);
});

// QA #2102: server messages read "1 task(s) already exist" and "se ha
// reiniciado automáticamente 1 vez/veces", the connector card "MCP
// connector(s) enabled ✓". A message with a count is written once for 1 and
// once for more; no message the browser shows, made by Go or by a t() call,
// and no translation in the catalogs hedges a plural, whether or not the
// message holds its count.
const serverRoot = mkdtempSync(join(tmpdir(), "check-localizations-server-"));
afterAll(() => rmSync(serverRoot, { recursive: true, force: true }));

const serverCatalog = (language: "es" | "pt") => JSON.stringify({
  "{0} task(s) already exist: {1}": language === "es" ? "Ya existen {0} tareas: {1}" : "Já existem {0} tarefas: {1}",
  "1 task already exists: {0}": language === "es" ? "Ya existe 1 tarea: {0}" : "Já existe 1 tarefa: {0}",
  "{0} tasks already exist: {1}": language === "es" ? "Ya existen {0} tarea(s): {1}" : "Já existem {0} tarefas: {1}",
  "{0} has restarted itself {1} times{2}": language === "es" ? "{0} se ha reiniciado {1} vez/veces{2}" : "{0} reiniciou-se {1} vez/vezes{2}",
  "the 2 matches were removed": language === "es" ? "Se eliminaron las 2 coincidencia(s)" : "Foram removidas as 2 correspondências",
  "{0}: want an http(s) URL": language === "es" ? "{0}: se espera una URL http(s)" : "{0}: é esperado um URL http(s)",
  "read/write and entrada/salida": language === "es" ? "lectura/escritura y entrada/salida" : "leitura/escrita e entrada/saída",
  // Schemes and abbreviations joined by a slash are not a hedge.
  "Up to 2 GB/GBs per file over http/https or ws/wss; IDs/ID listed": language === "es"
    ? "Hasta 2 GB/GBs por archivo por http/https o ws/wss; IDs/ID indicados"
    : "Até 2 GB/GBs por arquivo por http/https ou ws/wss; IDs/ID indicados",
  // Entries no message made today uses, and a message without its count.
  "more field(s)": language === "es" ? "campos más" : "mais campos",
  "{0} action/actions left": language === "es" ? "Quedan {0} acciones" : "Restam {0} ações",
  "Connector enabled": language === "es" ? "Conector(es) activado(s)" : "Conector/conectores ativado",
  "Saved the change": language === "es" ? "Cambio guardado" : "Alteração/alterações guardada",
  // Used by a t() call below.
  "Enabling connector(s)…": language === "es" ? "Activando conectores…" : "A ativar conectores…",
});
const serverFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": serverCatalog("es"),
  "src/app/lib/i18n/pt.json": serverCatalog("pt"),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({
    exact: ["the 2 matches were removed", "read/write and entrada/salida"],
    formatted: [
      { message: "{0} task(s) already exist: {1}", fields: ["%d", "%s"] },
      { message: "1 task already exists: {0}", fields: ["%s"] },
      { message: "{0} tasks already exist: {1}", fields: ["%d", "%s"] },
      { message: "{0}: want an http(s) URL", fields: ["%s"] },
    ],
  }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({
    exact: [],
    formatted: [{ message: "{0} has restarted itself {1} times{2}", fields: ["%s", "%d", "%s"] }],
  }),
  "src/app/card.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = t("Enabling connector(s)…");',
    'export const b = t("Up to 2 GB/GBs per file over http/https or ws/wss; IDs/ID listed");',
  ].join("\n"),
};
for (const [file, text] of Object.entries(serverFiles)) {
  mkdirSync(dirname(join(serverRoot, file)), { recursive: true });
  writeFileSync(join(serverRoot, file), text + "\n");
}

describe("check-localizations, hedged plurals in every message and translation", () => {
  const translation = (language: string, source: string, value: string) =>
    `${language}: ${JSON.stringify(source)} hedges a plural in ${JSON.stringify(value)}; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)`;
  it("refuses a hedge in a server message, a t() message, a catalog entry or a translation, with or without a count, and lets http(s), schemes and abbreviations through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), serverRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'backend-messages.json: "{0} task(s) already exist: {1}" hedges a plural; write the Go message once for 1 and once for more (internal/plural), then npm run gen:localizations',
      translation("es", "Connector enabled", "Conector(es) activado(s)"),
      translation("es", "the 2 matches were removed", "Se eliminaron las 2 coincidencia(s)"),
      translation("es", "{0} has restarted itself {1} times{2}", "{0} se ha reiniciado {1} vez/veces{2}"),
      translation("es", "{0} tasks already exist: {1}", "Ya existen {0} tarea(s): {1}"),
      'lib/i18n/*.json: "more field(s)" hedges a plural; write the message once for 1 and once for more where it is made, and remove this entry from every catalog if nothing uses it',
      'lib/i18n/*.json: "{0} action/actions left" hedges a plural; write the message once for 1 and once for more where it is made, and remove this entry from every catalog if nothing uses it',
      translation("pt", "Connector enabled", "Conector/conectores ativado"),
      translation("pt", "Saved the change", "Alteração/alterações guardada"),
      translation("pt", "{0} has restarted itself {1} times{2}", "{0} reiniciou-se {1} vez/vezes{2}"),
      'src/app/card.tsx:2: "Enabling connector(s)…" hedges a plural; write the message with its one-form (tCount(n, "1 …", "{0} …")), or choose it by how many things it names',
    ]);
  }, 30_000);
});

// QA #2102: titles and names reached Spanish and Portuguese pages in English
// quotes (“Q3” where their catalogs write «Q3»): from translations that kept
// them, and from quotes glued around a value in code. A translation quotes
// with « » (“ ” only inside them) and never wraps a placeholder in straight
// quotes unless a literal-quote marker says a program reads that value as it
// is; code never glues quote marks around a value.
const quoteRoot = mkdtempSync(join(tmpdir(), "check-localizations-quotes-"));
afterAll(() => rmSync(quoteRoot, { recursive: true, force: true }));

// German quotes „Q3“ and is not held to « », so its straight-quoted value is
// refused with the language's own quote marks in the advice.
const germanQuotes = {
  Delete: "Löschen",
  "“{0}”": "„{0}“",
  "Delete “{0}”?": "„{0}“ löschen?",
  'Run "{0}"': 'Ausführen "{0}"',
  "Mode '{0}'": "Modus „{0}“",
  "Reset with “Reset”": "Mit „Zurücksetzen“ zurücksetzen",
  "Name ‘{0}’": "Name „{0}“",
  "Say “the {0} template”": "Sag „die Vorlage ‚{0}‘“",
  "Rock ’n’ roll": "Rock ’n’ roll",
  'Pick "archive" or "unarchive"': 'Wähle "archive" oder "unarchive"',
  'Use the template "{0}"': 'Verwende die Vorlage "{0}"',
};
const quoteCatalog = (language: "es" | "pt") => JSON.stringify({
  Delete: "Eliminar",
  "“{0}”": "«{0}»",
  "Delete “{0}”?": language === "es" ? "¿Eliminar “{0}”?" : "Eliminar «{0}»?",
  'Run "{0}"': language === "es" ? 'Ejecutar "{0}"' : "Executar «{0}»",
  "Mode '{0}'": language === "es" ? "Modo '{0}'" : "Modo «{0}»",
  "Reset with “Reset”": language === "es" ? "Restablece con «Restablecer»" : "Repor com “Repor”",
  "Name ‘{0}’": language === "es" ? "Nombre ‘{0}’" : "Nome «{0}»",
  // Quotes inside « », an apostrophe and code words in straight quotes pass.
  "Say “the {0} template”": language === "es" ? "Di «la plantilla “{0}”»" : "Diga «o modelo “{0}”»",
  "Rock ’n’ roll": "Rock ’n’ roll",
  'Pick "archive" or "unarchive"': language === "es" ? 'Elige "archive" o "unarchive"' : 'Escolha "archive" ou "unarchive"',
  'Use the template "{0}"': language === "es" ? 'Usa la plantilla "{0}"' : 'Use o modelo "{0}"',
});
const quoteFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": quoteCatalog("es"),
  "src/app/lib/i18n/pt.json": quoteCatalog("pt"),
  "src/app/lib/i18n/de.json": JSON.stringify(germanQuotes),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/refuse/template-quotes.tsx": "export const a = (title: string) => `“${title}”`;",
  "src/app/refuse/straight-template.tsx": 'export const b = (name: string) => `"${name}"`;',
  "src/app/refuse/jsx-quotes.tsx": [
    "export const C = ({ title }: { title: string }) => <p>“{title}”</p>;",
    "export const D = ({ title }: { title: string }) => <strong>&quot;{title}&quot;</strong>;",
  ].join("\n"),
  "src/app/refuse/plus.tsx": 'export const d = (title: string) => "“" + title + "”";',
  // JSX drops the line breaks around {title}: it still shows “Q3”.
  "src/app/refuse/jsx-lines.tsx": [
    "export const E = ({ title }: { title: string }) => (",
    "  <p>",
    "    “",
    "    {title}",
    "    ”",
    "  </p>",
    ");",
  ].join("\n"),
  "src/app/refuse/jsx-element.tsx": "export const F = ({ x }: { x: string }) => <p>“<strong>{x}</strong>”</p>;",
  // Only a direct console.* argument is a log line: a toast inside one shows.
  "src/app/refuse/console-call.tsx": [
    "declare function showToast(message: string): string;",
    "export const i = (x: string) => console.warn(showToast(`“${x}”`));",
  ].join("\n"),
  // A marker covers one finding: the second one under it is reported.
  "src/app/refuse/marker-one.tsx": [
    "// literal-quote: the ids the CLI reads back as they are",
    "export const g = (a: string, b: string) => [`\"${a}\"`, `\"${b}\"`];",
    "// literal-quote: the ids the CLI reads back as they are",
    "export const G = ({ a, b }: { a: string; b: string }) => <p>“{a}”, “{b}”</p>;",
  ].join("\n"),
  "src/app/refuse/marker.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "// literal-quote: nothing below quotes a value",
    'export const e = t("Delete");',
    "// literal-quote: id",
    'export const f = (id: string) => `"${id}"`;',
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { quoted, t } from "@/app/lib/i18n";',
    "export const a = (title: string) => quoted(title);",
    "export const b = (id: string) => document.querySelector(`[data-id=\"${id}\"]`);",
    "export const c = (url: string) => `<base href=\"${url}\">`;",
    'export const C = ({ cmd }: { cmd: string }) => <code>"{cmd}"</code>;',
    'export const D = ({ name }: { name: string }) => <span translate="no">“{name}”</span>;',
    "// literal-quote: the template's id, which the assistant passes on as it is",
    'export const e = (id: string) => t(\'Use the template "{0}"\', [id]);',
    "export const f = t('Pick \"archive\" or \"unarchive\"');",
    "// literal-quote: a JSON key the server reads as it is",
    "export const g = (key: string) => `\"${key}\": true`;",
    // A developer's log line is never shown on a page.
    "export const h = (id: string) => console.warn(`no row \"${id}\"`, (\"“\" + id + \"”\"));",
    // The marker sits above the child that shows the value, inside the element.
    "export const H = ({ id }: { id: string }) => (",
    "  <p>",
    "    {/* literal-quote: the id the CLI reads back as it is */}",
    "    “{id}”",
    "  </p>",
    ");",
  ].join("\n"),
};
for (const [file, text] of Object.entries(quoteFiles)) {
  mkdirSync(dirname(join(quoteRoot, file)), { recursive: true });
  writeFileSync(join(quoteRoot, file), text + "\n");
}

describe("check-localizations, quote marks", () => {
  const GLUED = "glues quote marks around a value in code, so Spanish and Portuguese pages show English quotes; quote it with quoted() (lib/i18n), write the quotes into the whole message, or mark code quoting with // literal-quote: <reason>";
  const curly = (language: string, source: string, value: string, marks = "“ ”") =>
    `${language}: ${JSON.stringify(source)} quotes with ${marks} in ${JSON.stringify(value)}; the Spanish and Portuguese catalogs quote with « », and “ ” only inside « » (docs/LOCALIZATION.md)`;
  const straight = (language: string, source: string, quotedValue: string, value: string, marks = "« »") =>
    `${language}: ${JSON.stringify(source)} wraps a value in straight quotes (${quotedValue}) in ${JSON.stringify(value)}; quote a name or a value a person reads with ${marks}, or mark a machine value the message quotes with // literal-quote: <reason> at its t() call`;
  it("refuses English quotes in a translation, straight quotes around its value, quotes glued around a value in code and a stray or reasonless literal-quote marker, and lets « », inner quotes, code words, selectors, machine text and marked code through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), quoteRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      straight("de", 'Run "{0}"', '"{0}"', 'Ausführen "{0}"', "the language's own quote marks"),
      curly("es", "Delete “{0}”?", "¿Eliminar “{0}”?"),
      straight("es", "Mode '{0}'", "'{0}'", "Modo '{0}'"),
      curly("es", "Name ‘{0}’", "Nombre ‘{0}’", "‘ ’"),
      straight("es", 'Run "{0}"', '"{0}"', 'Ejecutar "{0}"'),
      curly("pt", "Reset with “Reset”", "Repor com “Repor”"),
      `src/app/refuse/console-call.tsx:2: \`“\${x}”\` ${GLUED}`,
      `src/app/refuse/jsx-element.tsx:1: “<strong>{x}</strong>” ${GLUED}`,
      `src/app/refuse/jsx-lines.tsx:4: “{title}” ${GLUED}`,
      `src/app/refuse/jsx-quotes.tsx:1: “{title}” ${GLUED}`,
      `src/app/refuse/jsx-quotes.tsx:2: "{title}" ${GLUED}`,
      `src/app/refuse/marker-one.tsx:2: \`"\${b}"\` ${GLUED}`,
      `src/app/refuse/marker-one.tsx:4: “{b}” ${GLUED}`,
      "src/app/refuse/marker.tsx:2: a // literal-quote: marker with no quoted value under it that the check would refuse; remove it",
      "src/app/refuse/marker.tsx:4: a // literal-quote: marker without its reason; say in a few words what reads the quoted value as it is",
      `src/app/refuse/marker.tsx:5: \`"\${id}"\` ${GLUED}`,
      `src/app/refuse/plus.tsx:1: "“" + title ${GLUED}`,
      `src/app/refuse/straight-template.tsx:1: \`"\${name}"\` ${GLUED}`,
      `src/app/refuse/template-quotes.tsx:1: \`“\${title}”\` ${GLUED}`,
    ]);
  }, 30_000);
});

// FU-70 (QA #2102): a participle or an adjective after an amount agrees with
// it in Spanish and Portuguese where English shows nothing: "{0} used" is
// "{0} usados", which read "1 B usados" at one byte. The English has no
// plural noun for countedNouns to see, so the check reads the translations:
// a placeholder right before a plural participle or adjective (past a unit
// and a "de" phrase, and in a part of a whole the first amount) is a count
// like any other, and a one-form's written 1 takes the singular. A server
// message writes its 1 as a message of its own, so a template's amount is
// never a bare 1 and its word is plural.
const amountRoot = mkdtempSync(join(tmpdir(), "check-localizations-amounts-"));
afterAll(() => rmSync(amountRoot, { recursive: true, force: true }));

const amountCatalog = (language: "es" | "pt") => JSON.stringify({
  "1 B used": language === "es" ? "1 B usados" : "1 B utilizado",
  "1 B available": language === "es" ? "1 B disponible" : "1 B disponível",
  "1 included": language === "es" ? "1 incluidos" : "1 incluído",
  "{0} included": language === "es" ? "{0} incluidos" : "{0} incluídos",
  "{0} inactive": language === "es" ? "{0} inactivos" : "{0} inativos",
  "{0} unavailable": language === "es" ? "{0} no disponibles" : "{0} indisponíveis",
  "{0} GiB free": language === "es" ? "{0} GiB libres" : "{0} GiB livres",
  // The server's messages (the inventories below).
  "{0} free on disk": language === "es" ? "{0} libre en el disco" : "{0} livres no disco",
  "1 B free on disk": language === "es" ? "1 B libres en el disco" : "1 B livre no disco",
  "{0} of {1} free": language === "es" ? "{0} de {1} libres" : "{0} de {1} livres",
  "{0} used": language === "es" ? "{0} usados" : "{0} utilizados",
  "{0} B used": language === "es" ? "{0} B usados" : "{0} B utilizados",
  "{0} swap used": language === "es" ? "{0} de intercambio usados" : "{0} de swap utilizados",
  "{0} cached": language === "es" ? "{0} en caché" : "{0} em cache",
  "{0} available": language === "es" ? "{0} disponibles" : "{0} disponíveis",
  "1 of {1} selected": language === "es" ? "1 de {1} seleccionado" : "1 de {1} selecionado",
  "{0} of 1 selected": language === "es" ? "{0} de 1 seleccionados" : "{0} de 1 selecionados",
  "{0} of {1} selected": language === "es" ? "{0} de {1} seleccionados" : "{0} de {1} selecionados",
});
const amountFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": amountCatalog("es"),
  "src/app/lib/i18n/pt.json": amountCatalog("pt"),
  // A server amount is never a bare 1 (its 1 is a message of its own), so
  // "libre" after it is wrong; "1 B libres" is wrong the other way.
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [{ message: "{0} of {1} free", fields: ["%s", "%s"] }] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({
    exact: ["1 B free on disk"],
    formatted: [{ message: "{0} free on disk", fields: ["%s"] }],
  }),
  "src/app/bytes.ts": "export const formatBytes = (n: number) => `${n} B`;",
  // One message for every amount: "1 B usados".
  "src/app/refuse/used.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { formatBytes } from "@/app/bytes";',
    'export const a = (used: number) => t("{0} used", [formatBytes(used)]);',
  ].join("\n"),
  // Past a "de" phrase: "1 B de intercambio usados".
  "src/app/refuse/swap.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'import { formatBytes } from "@/app/bytes";',
    'export const a = (swap: number) => t("{0} swap used", [formatBytes(swap)]);',
  ].join("\n"),
  // A one-form whose translation still agrees with more than one.
  "src/app/refuse/one-form.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const a = (used: number) => tCount(used, "{0} B used", "{0} used", [used]);',
  ].join("\n"),
  // The word agrees with the part, {0}, which is not the count that chooses.
  "src/app/refuse/part.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'export const a = (picked: number, total: number) => tCount(total, "{0} of 1 selected", "{0} of {1} selected", [picked, total]);',
  ].join("\n"),
  // A written 1 in a one-form's translation is the amount (FU-70 review).
  "src/app/refuse/written-one.tsx": [
    'import { tCount } from "@/app/lib/i18n";',
    'import { formatBytes } from "@/app/bytes";',
    'export const a = (used: number) => tCount(used, "1 B used", "{0} used", [formatBytes(used)]);',
    'export const b = (tokens: number) => tCount(tokens, "1 included", "{0} included", [tokens]);',
  ].join("\n"),
  // More adjectives, and binary and decimal units.
  "src/app/refuse/more-words.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const a = (n: number) => t("{0} inactive", [n]);',
    'export const b = (n: number) => t("{0} unavailable", [n]);',
    'export const c = (gib: number) => t("{0} GiB free", [gib]);',
  ].join("\n"),
  "src/app/accept.tsx": [
    'import { t, tCount } from "@/app/lib/i18n";',
    'import { formatBytes } from "@/app/bytes";',
    'export const a = (free: number) => tCount(free, "1 B available", "{0} available", [formatBytes(free)]);',
    // "en caché" agrees with nothing.
    'export const b = (n: number) => t("{0} cached", [n]);',
    // A name is not an amount.
    'export const c = (label: string) => t("{0} available", [label]);',
    'export const d = (picked: number, total: number) => tCount(picked, "1 of {1} selected", "{0} of {1} selected", [picked, total]);',
    "// never-one: the cache always holds at least 2 bytes here.",
    'export const e = (n: number) => t("{0} used", [formatBytes(n)]);',
  ].join("\n"),
};
for (const [file, text] of Object.entries(amountFiles)) {
  mkdirSync(dirname(join(amountRoot, file)), { recursive: true });
  writeFileSync(join(amountRoot, file), text + "\n");
}

describe("check-localizations, amounts", () => {
  it("refuses a word that agrees with an amount for every amount, a one-form (or its written 1) that still agrees with more, a part chosen by the whole, and a server amount's word in the wrong number, and lets a counted amount, a name, words that agree with nothing and a never-one amount through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), amountRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    const everyAmount = (site: string, source: string, value: string, word: string) =>
      `${site}: ${JSON.stringify(source)} is es ${JSON.stringify(value)}, whose "${word}" agrees with the amount at {0} in the plural for every amount, so it reads wrong at 1; write it with its one-form, tCount(n, "1 …", "{0} …") (lib/i18n; richCount for elements), with n the amount in its smallest unit (bytes, tokens), or mark an amount that is never 1 with // never-one: <reason>`;
    const writtenOne = (site: string, one: string, value: string, word: string) =>
      `${site}: the one-form ${JSON.stringify(one)} is for an amount of 1, but its es ${JSON.stringify(value)} says "${word}" after 1; write the singular`;
    const everyAmountIn = (site: string, language: string, source: string, value: string, word: string) =>
      `${site}: ${JSON.stringify(source)} is ${language} ${JSON.stringify(value)}, whose "${word}" agrees with the amount at {0} in the plural for every amount, so it reads wrong at 1; write it with its one-form, tCount(n, "1 …", "{0} …") (lib/i18n; richCount for elements), with n the amount in its smallest unit (bytes, tokens), or mark an amount that is never 1 with // never-one: <reason>`;
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'es: server message "1 B free on disk" is "1 B libres en el disco", whose "libres" agrees with 1 in the plural; write the singular',
      'es: server message "{0} free on disk" is "{0} libre en el disco", whose "libre" after {0} is singular; the server writes an amount of 1 as a message of its own (with the literal 1), so this amount is never a bare 1: write the plural',
      everyAmountIn("src/app/refuse/more-words.tsx:2", "es", "{0} inactive", "{0} inactivos", "inactivos"),
      everyAmountIn("src/app/refuse/more-words.tsx:3", "pt", "{0} unavailable", "{0} indisponíveis", "indisponíveis"),
      everyAmountIn("src/app/refuse/more-words.tsx:4", "es", "{0} GiB free", "{0} GiB libres", "libres"),
      'src/app/refuse/one-form.tsx:2: the one-form "{0} B used" is for an amount of 1, but its es "{0} B usados" says "usados" after {0}; write the singular',
      'src/app/refuse/part.tsx:2: "{0} of {1} selected" is es "{0} de {1} seleccionados", whose "seleccionados" agrees with {0}, but {0} is not tCount\'s n (total); give that amount a tCount of its own, or mark an amount that is never 1 there with // never-one: <reason>',
      everyAmount("src/app/refuse/swap.tsx:3", "{0} swap used", "{0} de intercambio usados", "usados"),
      everyAmount("src/app/refuse/used.tsx:3", "{0} used", "{0} usados", "usados"),
      writtenOne("src/app/refuse/written-one.tsx:3", "1 B used", "1 B usados", "usados"),
      writtenOne("src/app/refuse/written-one.tsx:4", "1 included", "1 incluidos", "incluidos"),
    ]);
  }, 30_000);
});

// FU-86: the Portuguese catalog is Brazilian Portuguese (#2463), and
// European words outlived the move ("ficheiros", "está a usar"). The check
// refuses the words only European Portuguese uses, as whole words, and lets
// through words both variants use ("equipe", "registro", "equipamento",
// "guardar") and the Brazilian "está a par" and a closing "está a seguir.".
const ptRoot = mkdtempSync(join(tmpdir(), "check-localizations-pt-"));
afterAll(() => rmSync(ptRoot, { recursive: true, force: true }));
const ptEntries: Record<string, [string, string]> = {
  "Files": ["Archivos", "Ficheiros"],
  "The team": ["El equipo", "A equipa"],
  "Your team": ["Tu equipo", "A sua equipa"],
  "Team": ["Equipo", "Equipa"],
  "Teams": ["Equipos", "Equipas"],
  "Using it": ["Usándolo", "Está a usar"],
  "Spreadsheets": ["Hojas de cálculo", "Folhas de cálculo"],
  "Password": ["Contraseña", "Palavra-passe"],
  "Container": ["Contenedor", "Contentor"],
  "Subtle": ["Sutil", "Subtil"],
  "Your team, again": ["Tu equipo, otra vez", "A sua equipe, outra vez"],
  "Equipment list": ["Lista de equipos", "Lista de equipamento"],
  "Log": ["Registro", "Registro"],
  "Aware": ["Al tanto", "Está a par"],
  "The summary follows.": ["El resumen está a continuación.", "O resumo está a seguir."],
  "It is following the plan": ["Está siguiendo el plan", "Está a seguir o plano"],
  "It will be loading": ["Estará cargando", "Estará a carregar"],
  "We just made it": ["Lo acabamos de hacer", "Acabámos de fazê-lo"],
  "Save": ["Guardar", "Guardar"],
};
const ptFiles: Record<string, string> = {
  "src/app/lib/i18n/es.json": JSON.stringify(Object.fromEntries(Object.entries(ptEntries).map(([source, [es]]) => [source, es]))),
  "src/app/lib/i18n/pt.json": JSON.stringify(Object.fromEntries(Object.entries(ptEntries).map(([source, [, pt]]) => [source, pt]))),
  "src/app/lib/i18n/backend-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/lib/i18n/server-display-messages.json": JSON.stringify({ exact: [], formatted: [] }),
  "src/app/accept.tsx": 'import { t } from "@/app/lib/i18n";\nexport const a = () => t("Save");',
};
for (const [file, text] of Object.entries(ptFiles)) {
  mkdirSync(dirname(join(ptRoot, file)), { recursive: true });
  writeFileSync(join(ptRoot, file), text + "\n");
}

describe("check-localizations, European Portuguese", () => {
  it("refuses whole words and the progressive only European Portuguese uses, and lets words both variants use through", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), ptRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    const refused = (source: string, value: string, word: string, brazilian: string) =>
      `pt: ${JSON.stringify(source)} is ${JSON.stringify(value)}: "${word}" is European Portuguese, and the Portuguese catalog is Brazilian; write ${brazilian}`;
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      refused("Files", "Ficheiros", "Ficheiros", "arquivo"),
      refused("The team", "A equipa", "equipa", "equipe"),
      refused("Your team", "A sua equipa", "equipa", "equipe"),
      refused("Team", "Equipa", "Equipa", "equipe"),
      refused("Teams", "Equipas", "Equipas", "equipe"),
      refused("Using it", "Está a usar", "Está a usar", "the gerund (está usando)"),
      refused("Spreadsheets", "Folhas de cálculo", "Folhas de cálculo", "planilha"),
      refused("Password", "Palavra-passe", "Palavra-passe", "senha"),
      refused("Container", "Contentor", "Contentor", "contêiner"),
      refused("Subtle", "Subtil", "Subtil", "sutil"),
      refused("It is following the plan", "Está a seguir o plano", "Está a seguir", "the gerund (está usando)"),
      refused("It will be loading", "Estará a carregar", "Estará a carregar", "the gerund (está usando)"),
      refused("We just made it", "Acabámos de fazê-lo", "Acabámos", "-amos (acabamos)"),
    ].sort());
  }, 30_000);
});
