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
  "1 person": language === "es" ? "1 persona" : "1 pessoa",
  "{0} people": language === "es" ? "{0} personas" : "{0} pessoas",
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
  // Choices that do not choose the count they look at.
  "src/app/refuse/other-count.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const g = (page: number, n: number) => (page === 1 ? t("{0} files", [n]) : t("Delete"));',
  ].join("\n"),
  "src/app/refuse/no-return.tsx": [
    'import { t } from "@/app/lib/i18n";',
    "export function h(n: number) {",
    '  if (n === 1) console.log("one");',
    '  return t("{0} files", [n]);',
    "}",
  ].join("\n"),
  "src/app/refuse/same.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const i = (n: number) => (n === 1 ? t("{0} files", [n]) : t("{0} files", [n]));',
  ].join("\n"),
  "src/app/refuse/template.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const j = (n: number) => t("{0} files", [`${n}`]);',
  ].join("\n"),
  "src/app/refuse/people.tsx": [
    'import { t } from "@/app/lib/i18n";',
    'export const k = (n: number) => t("{0} people", [n]);',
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
    'export const g = (d: { files: number }) => (d.files === 1 ? t("1 file") : t("{0} files", [d.files]));',
    "export function h(rows: string[]) {",
    "  const count = rows.length;",
    '  return count === 1 ? t("1 file") : t("{0} files", [String(rows.length)]);',
    "}",
    "export function i(n: number) {",
    '  if (n === 1) throw new Error("one file");',
    '  return t("{0} files", [`${n}`]);',
    "}",
    'export const j = (n: number) => (n > 1 ? t("{0} people", [n]) : t("1 person"));',
  ].join("\n"),
};
for (const [file, text] of Object.entries(countFiles)) {
  mkdirSync(dirname(join(countRoot, file)), { recursive: true });
  writeFileSync(join(countRoot, file), text + "\n");
}

describe("check-localizations, counted messages", () => {
  const everyCount = (site: string, noun: string) =>
    `${site}: "${noun}" puts a count before "${noun}" for every count, so Spanish and Portuguese cannot make its words agree with 1; choose the message by comparing that count with 1 (n === 1 ? t("1 …") : t("{0} …", [n])), or mark a count that is never 1 with // never-one: <reason>`;
  it("refuses a message written once for every count, a choice that does not choose its count, plural() inside a sentence, a hedged plural and a stray never-one marker", () => {
    const run = spawnSync(process.execPath, [join(WEB, "tools/check-localizations.cjs"), countRoot], { encoding: "utf8" });
    expect(run.status).toBe(1);
    expect(run.stderr.trim().split("\n").sort()).toEqual([
      'es: "Paused {0} item(s)" hedges a plural in "Se pausaron {0} elemento(s)"; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)',
      'pt: "Paused {0} item(s)" hedges a plural in "{0} item(ns) pausado(s)"; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)',
      everyCount("src/app/refuse/counted.tsx:2", "{0} files"),
      'src/app/refuse/hedge.tsx:2: "Paused {0} item(s)" hedges a plural; choose the message by count (n === 1 ? t("1 …") : t("{0} …", [n])), or by how many things it names',
      "src/app/refuse/marker.tsx:2: a // never-one: marker with no message under it that puts a count before a plural noun; remove it",
      // An earlier if that does not return chooses nothing.
      everyCount("src/app/refuse/no-return.tsx:4", "{0} files"),
      // page === 1 compares another count.
      everyCount("src/app/refuse/other-count.tsx:2", "{0} files"),
      everyCount("src/app/refuse/people.tsx:2", "{0} people"),
      'src/app/refuse/plural.tsx:3: "{0} will become Only you" puts plural()\'s "N things" into a sentence at {0}, where Spanish and Portuguese words around it cannot agree with the count; choose the whole message by count, or keep the phrase a label between separators',
      'src/app/refuse/same.tsx:2: "{0} files" is chosen for a count of 1 yet still says "{0} files"; write the one-form with 1 ("1 …")',
      // `${n}` is the count, not text.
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
const wholeCatalog = (language: "es" | "pt") => JSON.stringify(Object.fromEntries(wholeSources.map((source) => [source, `${source} (${language})`])));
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
      '"Archived" is a word the catalogs translate per noun ("Archived\\u0004chats"); give its uses a noun and remove its entry without one from es.json and pt.json',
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
    : "Até 2 GB/GBs por ficheiro por http/https ou ws/wss; IDs/ID indicados",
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
      'es.json, pt.json: "more field(s)" hedges a plural; write the message once for 1 and once for more where it is made, and remove this entry if nothing uses it',
      'es.json, pt.json: "{0} action/actions left" hedges a plural; write the message once for 1 and once for more where it is made, and remove this entry if nothing uses it',
      translation("es", "Connector enabled", "Conector(es) activado(s)"),
      translation("es", "the 2 matches were removed", "Se eliminaron las 2 coincidencia(s)"),
      translation("es", "{0} has restarted itself {1} times{2}", "{0} se ha reiniciado {1} vez/veces{2}"),
      translation("es", "{0} tasks already exist: {1}", "Ya existen {0} tarea(s): {1}"),
      translation("pt", "Connector enabled", "Conector/conectores ativado"),
      translation("pt", "Saved the change", "Alteração/alterações guardada"),
      translation("pt", "{0} has restarted itself {1} times{2}", "{0} reiniciou-se {1} vez/vezes{2}"),
      'src/app/card.tsx:2: "Enabling connector(s)…" hedges a plural; choose the message by count (n === 1 ? t("1 …") : t("{0} …", [n])), or by how many things it names',
    ]);
  }, 30_000);
});
