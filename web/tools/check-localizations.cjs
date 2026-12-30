// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT
// TypeScript 5 is the existing generator workspace's dev-only dependency.
// TypeScript 7's CLI does not expose the compiler API.
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");
const ts = createRequire(path.join(__dirname, "openapi-typescript/package.json"))("typescript");
// The tree checked is web/, or the root given (the checker's own fixture test).
const defaultRoot = path.resolve(path.join(__dirname, ".."));
const root = path.resolve(process.argv[2] ?? defaultRoot);
const ALL_LANGUAGES = ["es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"];
const ROMANCE_LANGUAGES = new Set(["es", "pt"]);
const catalogLanguages = root === defaultRoot
  ? ALL_LANGUAGES
  : ALL_LANGUAGES.filter((language) => fs.existsSync(path.join(root, `src/app/lib/i18n/${language}.json`)));
const catalogs = catalogLanguages.map((language) => [language, JSON.parse(fs.readFileSync(path.join(root, `src/app/lib/i18n/${language}.json`), "utf8"))]);
const romanceCatalogs = catalogs.filter(([language]) => ROMANCE_LANGUAGES.has(language));
const failures = [];
// A rich() slot that wraps words of the message ("{0:every}") keeps its
// number and holds the language's own words, which may differ.
const placeholders = (s) => [...s.matchAll(/\{(\w+)(:[^{}]*)?\}/g)].map((m) => (m[2] === undefined ? `{${m[1]}}` : `{${m[1]}:…}`)).sort().join("|");
const keys = new Set(Object.keys(catalogs[0][1]));
for (const [language, catalog] of catalogs) {
  for (const source of new Set([...keys, ...Object.keys(catalog)])) {
    const value = catalog[source];
    if (typeof value !== "string" || !value.trim()) failures.push(`${language}: missing ${JSON.stringify(source)}`);
    else if (placeholders(source) !== placeholders(value)) failures.push(`${language}: changed placeholders in ${JSON.stringify(source)}`);
    if (!keys.has(source)) failures.push(`${language}: unexpected key ${JSON.stringify(source)}`);
  }
}
// A word that describes a thing (a state, a badge, a filter, a heading of a
// list) takes that thing's gender and number in Spanish and Portuguese: a
// patrol is "activa", a chat "activo", a list of archived chats
// "Archivados". The patrol badge in Admin → Chats read "ACTIVO" for a
// "patrulla" while it shared the tasks' "active" (QA #2102). So where one
// English word needs different words for different things, each message
// names its thing after "\u0004", the character gettext uses for its
// context mark (t("active\u0004patrol"); English shows "active"), and the
// catalogs translate each pair. The check fails on:
//  - a message used without a noun when the catalogs translate its word per
//    noun (t("Active"), t("active") or t(" · active") where
//    "Active\u0004skill" exists), so a new place that shows the word chooses
//    its noun instead of taking another thing's gender, and on the catalogs
//    keeping an entry without one for it;
//  - a noun NOUNS below does not know: each says which gender and number
//    the word for it has in each language (es "recuerdo" is masculine, pt
//    "memória" feminine), as the interface names it;
//  - a translation whose word that agrees (past "no", "siempre", an
//    article) ends in the other gender's or number's ending ("-o", "-a",
//    "-os", "-as") for its noun ("active\u0004patrol": "activo"). A phrase
//    that starts with a preposition ("en pausa", "sin título") or with a
//    noun of its own followed by its participle ("alerta enviada") agrees
//    with nothing and is let through;
//  - one word shown alone on a badge, a chip, a tag or as a filter's option
//    (<ConnBadge>, <StatusChip>, <option>, an options array's label:) whose
//    translation ends like a word that agrees, without a noun: such a word
//    describes a thing it does not name (BADGE_WORDS, in the file loop).
// It reads the catalogs and those places, not the screen: a word whose every
// use describes one thing has no pairs yet, so its first use elsewhere for a
// thing of another gender is not caught; give it a noun then
// (docs/LOCALIZATION.md).
const NOUN_CONTEXT = "\u0004";
const englishText = (source) => source.split(NOUN_CONTEXT)[0];
// bareWord: a message's English as the check compares it, so "Archived",
// "archived" and " · archived" are one word.
const bareWord = (source) => englishText(source).trim().replace(/^·\s*/, "").toLowerCase();
const NOUNS = {
  task: { es: "f", pt: "f" }, // tarea, tarefa
  run: { es: "f", pt: "f" }, // ejecución, execução
  patrol: { es: "f", pt: "f" }, // patrulla, patrulha
  turn: { es: "m", pt: "m" }, // turno
  step: { es: "m", pt: "m" }, // paso, passo (of a run's log, of the Launchpad)
  reason: { es: "m", pt: "m" }, // motivo
  memory: { es: "m", pt: "f" }, // recuerdo, memória
  memories: { es: "m.pl", pt: "f.pl" },
  learning: { es: "m", pt: "f" }, // aprendizaje, aprendizagem (a team learning)
  skill: { es: "f", pt: "f" }, // habilidad, competência
  multiplayer: { es: "m", pt: "m" }, // chat colaborativo
  persona: { es: "m", pt: "m" }, // perfil
  personas: { es: "m.pl", pt: "m.pl" },
  prompt: { es: "f", pt: "f" }, // instrucción, instrução
  email: { es: "m", pt: "m" }, // correo, email
  prompts: { es: "f.pl", pt: "f.pl" },
  seat: { es: "f", pt: "f" }, // cuenta, conta (a connector login)
  server: { es: "m", pt: "m" }, // servidor
  provider: { es: "m", pt: "m" }, // proveedor, fornecedor
  model: { es: "m", pt: "m" }, // modelo
  tokens: { es: "m.pl", pt: "m.pl" },
  connector: { es: "m", pt: "m" }, // conector
  connectors: { es: "m.pl", pt: "m.pl" },
  categories: { es: "f.pl", pt: "f.pl" }, // categorías, categorias
  icon: { es: "m", pt: "m" }, // icono, ícone
  item: { es: "m", pt: "m" }, // elemento (of the sidebar, of a list)
  "alert rule": { es: "f", pt: "f" }, // regla, regra
  items: { es: "m.pl", pt: "m.pl" },
  chat: { es: "m", pt: "m" },
  chats: { es: "m.pl", pt: "m.pl" },
  conversation: { es: "f", pt: "f" }, // conversación, conversa
  conversations: { es: "f.pl", pt: "f.pl" }, // (the sidebar's list)
  panel: { es: "m", pt: "m" }, // panel, painel (a dashboard card)
  file: { es: "m", pt: "m" }, // archivo, arquivo
  attachment: { es: "m", pt: "m" }, // adjunto, anexo
  check: { es: "f", pt: "f" }, // comprobación, verificação
  budget: { es: "m", pt: "m" }, // presupuesto, orçamento
  log: { es: "m", pt: "m" }, // registro
  limit: { es: "m", pt: "m" }, // límite, limite
  user: { es: "m", pt: "m" }, // usuario, usuário
  duration: { es: "f", pt: "f" }, // duración, duração
  access: { es: "m", pt: "m" }, // acceso, acesso
  value: { es: "m", pt: "m" }, // valor (a setting's)
  mode: { es: "m", pt: "m" }, // modo (of approval)
  schedule: { es: "m", pt: "m" }, // horario, horário
  palette: { es: "f", pt: "f" }, // paleta
  theme: { es: "m", pt: "m" }, // tema
  density: { es: "f", pt: "f" }, // densidad, densidade
  resources: { es: "m.pl", pt: "m.pl" }, // recursos
  statuses: { es: "m.pl", pt: "m.pl" }, // estados (a filter's "All")
  creators: { es: "m.pl", pt: "m.pl" }, // creadores, criadores
  tags: { es: "f.pl", pt: "f.pl" }, // etiquetas
  types: { es: "m.pl", pt: "m.pl" }, // tipos
  call: { es: "f", pt: "f" }, // llamada, chamada (a tool call's chip)
  record: { es: "m", pt: "m" }, // registro (of an approved action's result card)
  page: { es: "f", pt: "f" }, // página (of a paged list)
};
// Words that come before the word that agrees ("en pausa", "no compartida",
// "sempre ativo"), and nouns of a state phrase that agree with nothing.
const LEADING_WORDS = { es: /^(?:no|siempre|ya|muy|la|el|los|las|un|una)$/, pt: /^(?:não|sempre|já|muito|o|os|as|um|uma)$/ };
// A phrase that starts with a preposition ("en pausa", "sin título", "em
// espera") holds a noun of its own and agrees with nothing.
const PREPOSITIONS = { es: /^(?:en|sin|de|por|con|para|a)$/, pt: /^(?:em|sem|de|por|com|para|a|à)$/ };
const UNINFLECTED = new Set(["pausa", "espera", "cola", "fila", "ejecución", "execução", "éxito", "sucesso", "error", "erro", "padrão"]);
// A participle after a phrase's first word agrees with that word, a noun of
// the phrase's own ("alerta enviada", "límite alcanzado", "teste falhado").
const PARTICIPLE = /^(?:\p{L}+(?:ad|id|íd)[oa]s?|(?:puest|hech|abiert|escrit|vist|vuelt|dich|abert|feit|post)[oa]s?)$/u;
const lowerWords = (value, language) => value.toLocaleLowerCase(language).split(/[^\p{L}]+/u).filter(Boolean);
// agreeingWord: the word of a translation that agrees with the thing it is
// about (past "no", "siempre", an article), or null for a phrase that
// agrees with nothing: one that starts with a preposition, a noun of state
// (UNINFLECTED) or a noun with its own participle.
function agreeingWord(value, language) {
  const words = lowerWords(value, language);
  const at = words.findIndex((w) => !LEADING_WORDS[language].test(w));
  const word = words[at];
  if (!word || PREPOSITIONS[language].test(word) || UNINFLECTED.has(word) || PARTICIPLE.test(words[at + 1] ?? "")) return null;
  return word;
}
const ENDINGS = [[/os$/, "m.pl"], [/as$/, "f.pl"], [/o$/, "m"], [/a$/, "f"]];
const NUMBER_NAME = { m: "masculine singular", f: "feminine singular", "m.pl": "masculine plural", "f.pl": "feminine plural" };
// nounPairs: each English message the catalogs translate per noun, with
// those messages.
const nounPairs = new Map();
for (const source of keys) {
  if (!source.includes(NOUN_CONTEXT)) continue;
  const [english, noun] = source.split(NOUN_CONTEXT);
  nounPairs.set(bareWord(english), [...(nounPairs.get(bareWord(english)) ?? []), source]);
  if (!Object.hasOwn(NOUNS, noun)) {
    failures.push(`${JSON.stringify(source)} names the noun "${noun}", which tools/check-localizations.cjs does not know; add it to NOUNS with the gender and number of its Spanish and Portuguese word`);
    continue;
  }
  for (const [language, catalog] of romanceCatalogs) {
    const value = catalog[source];
    if (typeof value !== "string") continue;
    const word = agreeingWord(value, language);
    if (!word) continue;
    const reads = ENDINGS.find(([ending]) => ending.test(word))?.[1];
    const wants = NOUNS[noun][language];
    if (reads && reads !== wants) {
      failures.push(`${language}: ${JSON.stringify(value)} for ${JSON.stringify(source)} is ${NUMBER_NAME[reads]}, but the ${language} word for a ${noun} is ${NUMBER_NAME[wants]} (NOUNS)`);
    }
  }
}
for (const source of keys) {
  const pairs = source.includes(NOUN_CONTEXT) ? null : nounPairs.get(bareWord(source));
  if (pairs) failures.push(`${JSON.stringify(source)} is a word the catalogs translate per noun (${pairs.map((p) => JSON.stringify(p)).join(", ")}); give its uses a noun and remove its entry without one from every catalog`);
}
// A count picks its whole message, in Go as in the browser, so no message
// and no translation hedges a plural: "task(s)", "tarea(s)",
// "cartão(ões)", or a word and its plural joined by a slash ("1
// vez/veces", "vez/vezes"). "http(s)" and "http/https" are schemes, and
// "GB/GBs" an abbreviation, not a count. Checked here: the server's
// messages (backend-messages.json, server-display-messages.json, generated
// from the Go handlers), and every entry of the catalogs, its English and
// its translations, whether the browser, the server or a bundle uses it
// (hedgedEntries, after the file loop). Each message the
// browser's t() calls use is checked where it is used (the literal loop,
// below). The Go side has its own check of every string literal
// (scripts/check_hedged_plurals_test.go).
const HEDGED_PLURAL = /[\p{L}]\((?:s|es|ies|ns|as|os|ões)\)/u;
// NOT_A_PLURAL: pairs that look like a word and its plural and are not.
const NOT_A_PLURAL = new Set(["http/https", "ws/wss", "ftp/ftps", "smtp/smtps", "imap/imaps", "pop/pops"]);
// pluralOf: whether other is a plural of one in English, Spanish or
// Portuguese ("task/tasks", "match/matches", "entry/entries", "vez/veces",
// "vez/vezes", "tarea/tareas", "ação/ações", "papel/papéis").
function pluralOf(one, other) {
  const a = one.toLowerCase();
  const b = other.toLowerCase();
  return b === `${a}s` || b === `${a}es` ||
    (a.endsWith("y") && b === `${a.slice(0, -1)}ies`) ||
    (a.endsWith("z") && b === `${a.slice(0, -1)}ces`) ||
    (a.endsWith("ão") && (b === `${a.slice(0, -2)}ões` || b === `${a.slice(0, -2)}ães`)) ||
    (/[aeo]l$/u.test(a) && b === `${a.slice(0, -2)}${{ a: "ai", e: "éi", o: "ói" }[a.at(-2)]}s`);
}
function slashPlural(text) {
  for (const [pair, one, other] of text.matchAll(/(?<![\p{L}\p{N}])(\p{L}+)\/(\p{L}+)(?![\p{L}\p{N}])/gu)) {
    // An abbreviation ("GB/GBs", "ID/IDs") is not a word that agrees.
    if (NOT_A_PLURAL.has(pair.toLowerCase()) || one === one.toUpperCase()) continue;
    if (pluralOf(one, other)) return true;
  }
  return false;
}
function hedgesPlural(text) {
  const words = text.replace(/https?\(s\)/giu, "");
  return HEDGED_PLURAL.test(words) || slashPlural(words);
}
// reportedHedges: English messages whose hedge is already reported where
// the message is made (a Go handler, a t() call), so its catalog entry is
// not reported a second time.
const reportedHedges = new Set();
for (const file of ["backend-messages.json", "server-display-messages.json"]) {
  const errors = JSON.parse(fs.readFileSync(path.join(root, "src/app/lib/i18n", file), "utf8"));
  for (const source of [...errors.exact, ...errors.formatted.map((entry) => entry.message)]) {
    for (const [language, catalog] of catalogs) if (!Object.hasOwn(catalog, source)) failures.push(`${language}: missing server message ${JSON.stringify(source)}`);
    if (hedgesPlural(source)) {
      reportedHedges.add(source);
      failures.push(`${file}: ${JSON.stringify(source)} hedges a plural; write the Go message once for 1 and once for more (internal/plural), then npm run gen:localizations`);
    }
  }
}
// hedgedEntries reports, after the file loop, each catalog entry that
// hedges: its English (unless reported where it is made) and each
// translation.
function hedgedEntries() {
  for (const source of keys) {
    if (!reportedHedges.has(source) && hedgesPlural(englishText(source))) {
      failures.push(`lib/i18n/*.json: ${JSON.stringify(source)} hedges a plural; write the message once for 1 and once for more where it is made, and remove this entry from every catalog if nothing uses it`);
    }
    for (const [language, catalog] of catalogs) {
      if (typeof catalog[source] === "string" && hedgesPlural(catalog[source])) {
        failures.push(`${language}: ${JSON.stringify(source)} hedges a plural in ${JSON.stringify(catalog[source])}; translate it in words that agree with its count (a message whose count can be 1 has a one-form of its own)`);
      }
    }
  }
}
// Quote marks belong to the language: English writes “Q3”, Spanish «Q3»,
// with “ ” only inside « » (and ‘ ’ inside those). The Portuguese catalog
// keeps that rule, the European usage, though it has been Brazilian
// Portuguese since #2463, which quotes “Q3”: moving it to “ ” is an open
// choice that would take "pt" out of this rule (docs/LOCALIZATION.md,
// "Portuguese").
// Titles, names and queries once reached Spanish and Portuguese pages in
// English quotes from three places: a translation that kept them, a value
// quoted in code (`“${title}”`) and English quotes in JSX text around a
// value (QA #2102). A message that quotes a value writes the quotes in the
// message, so each translation writes its own; a quoted value no message
// holds goes through quoted() (lib/i18n), whose message is "“{0}”". The
// check fails on:
//  - a translation that quotes with “ ” or ‘ ’ outside « » (quoteEntries,
//    after the file loop): a name, a value or the words of a button alike;
//  - a translation that wraps a placeholder in straight quotes ("{0}",
//    '{0}'). Straight quotes around words are code there (a JSON key, an
//    option value: "archive" or "unarchive") and pass. A message whose
//    straight quotes mark a machine value the assistant or a program reads
//    as it is (a template's id in a prompt) carries a
//    "// literal-quote: <reason>" comment at its t() call, which lets its
//    translations keep them;
//  - quote marks glued around a value in code: in a template literal
//    (`“${title}”`, `"${name}"`), in JSX text (“{title}”, &quot;{title}&quot;)
//    or with + ("“" + title + "”"). An attribute's value in a selector or in
//    markup (`[data-id="${id}"]`, `href="${url}"`) is code and passes, and so
//    does anything inside machine text or translate="no", and a console.*
//    argument (a developer's log line). Other code quoting carries the
//    literal-quote marker on the quoted value's line or just above it (in
//    JSX, above the child that shows the value, not the element around it).
// A marker covers one finding; one without a reason, or with nothing under
// it that the check would refuse, fails too. A server message's plain %q
// value is quoted again in the interface language's marks (requote,
// errors.ts); one with Go's escapes stays as the server sent it.
const LITERAL_QUOTE = /(?:\/\/|\/\*)\s*literal-quote:(?:\s+[\p{L}\p{N}"“‘'(][^\s]*){3,}/u;
const LITERAL_QUOTE_ANY = /(?:\/\/|\/\*)\s*literal-quote:/;
const OPENING_QUOTE = /[“‘«„‚‹]$/u;
const PLACEHOLDER_IN_STRAIGHT_QUOTES = /(?<![\p{L}\p{N}])(["'])[^"'\n]*\{\d+(?::[^{}]*)?\}[^"'\n]*\1(?![\p{L}\p{N}])/u;
// literalQuoted: messages whose straight quotes a literal-quote marker at
// their t() call keeps (the file loop fills it).
const literalQuoted = new Set();
// curlyOutsideGuillemets: the first “ ” or ‘ a translation writes outside
// « » (’ alone is an apostrophe), or "".
function curlyOutsideGuillemets(value) {
  let depth = 0;
  for (const ch of value) {
    if (ch === "«") depth++;
    else if (ch === "»") depth = Math.max(0, depth - 1);
    else if (depth === 0 && (ch === "“" || ch === "”" || ch === "‘")) return ch;
  }
  return "";
}
function quoteEntries() {
  for (const source of keys) {
    for (const [language, catalog] of catalogs) {
      const value = catalog[source];
      if (typeof value !== "string") continue;
      if (ROMANCE_LANGUAGES.has(language)) {
        const curly = curlyOutsideGuillemets(value);
        if (curly) {
          failures.push(`${language}: ${JSON.stringify(source)} quotes with ${curly === "‘" ? "‘ ’" : "“ ”"} in ${JSON.stringify(value)}; the Spanish and Portuguese catalogs quote with « », and “ ” only inside « » (docs/LOCALIZATION.md)`);
        }
      }
      const straight = PLACEHOLDER_IN_STRAIGHT_QUOTES.exec(value);
      if (straight && !literalQuoted.has(source)) {
        failures.push(`${language}: ${JSON.stringify(source)} wraps a value in straight quotes (${straight[0]}) in ${JSON.stringify(value)}; quote a name or a value a person reads with ${ROMANCE_LANGUAGES.has(language) ? "« »" : "the language's own quote marks"}, or mark a machine value the message quotes with // literal-quote: <reason> at its t() call`);
      }
    }
  }
}
// The quote characters a JSX child shows as text: JSX text with its
// entities decoded, or a string literal in braces; null for anything else.
// JSX drops whitespace that holds a line break at either end of its text,
// so “⏎{title}⏎” shows “Q3” and is glued as tightly as “{title}”.
const QUOTE_ENTITIES = { "&ldquo;": "“", "&rdquo;": "”", "&lsquo;": "‘", "&rsquo;": "’", "&laquo;": "«", "&raquo;": "»", "&bdquo;": "„", "&quot;": '"', "&apos;": "'", "&#34;": '"', "&#39;": "'", "&#8220;": "“", "&#8221;": "”", "&#x201c;": "“", "&#x201d;": "”" };
function childText(child) {
  if (ts.isJsxText(child)) {
    return child.text.replace(/^\s*\n\s*|\s*\n\s*$/g, "").replace(/&(?:[a-z]+|#\d+|#x[\da-f]+);/gi, (e) => QUOTE_ENTITIES[e.toLowerCase()] ?? e);
  }
  if (ts.isJsxExpression(child) && child.expression && ts.isStringLiteralLike(child.expression)) return child.expression.text;
  return null;
}
// straightAround: whether straight quote `q` ends `before` and starts
// `after`, around a value, outside an attribute's syntax (="…").
const straightAround = (before, after) => {
  const q = /["']$/.exec(before)?.[0];
  return !!q && after.startsWith(q) && !/=\s*["']$/.test(before) ? q : "";
};
// lastLiteral / firstLiteral: the string literal a + chain ends or starts with.
const plusChain = (node) => ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken;
const lastLiteral = (node) => (ts.isStringLiteralLike(node) ? node : plusChain(node) ? lastLiteral(node.right) : null);
const firstLiteral = (node) => (ts.isStringLiteralLike(node) ? node : plusChain(node) ? firstLiteral(node.left) : null);
// gluedQuotes: where `node` glues quote marks around a value, as findings:
// `text` names the quoting, `at` is the node a finding and its marker sit on
// (in JSX the child that shows the value, so a marker above one child
// covers that child, not the element's others).
function gluedQuotes(node) {
  if (ts.isTemplateExpression(node)) {
    let before = node.head.text;
    for (const span of node.templateSpans) {
      const after = span.literal.text;
      if (OPENING_QUOTE.test(before) || straightAround(before, after)) return [{ text: node.getText().split("\n")[0], at: node }];
      before = after;
    }
    return [];
  }
  if (ts.isJsxElement(node) || ts.isJsxFragment(node)) {
    const children = node.children;
    const found = [];
    for (let i = 0; i + 1 < children.length; i++) {
      const before = childText(children[i]);
      const value = children[i + 1];
      // A comment ({/* … */}) shows nothing.
      if (before === null || childText(value) !== null || (ts.isJsxExpression(value) && !value.expression)) continue;
      const after = i + 2 < children.length ? childText(children[i + 2]) ?? "" : "";
      const open = OPENING_QUOTE.exec(before)?.[0] ?? straightAround(before, after);
      if (open) found.push({ text: `${open}${value.getText()}${after.slice(0, 1)}`, at: value });
    }
    return found;
  }
  if (plusChain(node) && !firstLiteral(node.right) && !ts.isStringLiteralLike(node.right)) {
    const before = lastLiteral(node.left)?.text ?? "";
    if (OPENING_QUOTE.test(before)) return [{ text: node.getText().split("\n")[0], at: node }];
    const outer = node.parent;
    if (outer && plusChain(outer) && outer.left === node && straightAround(before, firstLiteral(outer.right)?.text ?? "")) return [{ text: outer.getText().split("\n")[0], at: outer }];
  }
  return [];
}
// consoleText is whether `node` is an argument of console.*(…), directly or
// through + chains, parentheses and template spans: a developer's log line,
// never shown on a page. A call in between (console.warn(showToast(…)))
// shows its own argument, so the climb stops there.
const consoleText = (node) => {
  let child = node;
  let p = node.parent;
  while (p && (plusChain(p) || ts.isParenthesizedExpression(p) || ts.isTemplateSpan(p) || ts.isTemplateExpression(p))) {
    child = p;
    p = p.parent;
  }
  return !!p && ts.isCallExpression(p) && p.arguments.includes(child) && ts.isPropertyAccessExpression(p.expression) &&
    ts.isIdentifier(p.expression.expression) && p.expression.expression.text === "console";
};
const files = [];
function walk(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const file = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (!["generated", "highlight", "fonts", "test"].includes(entry.name)) walk(file);
    } else if (/\.tsx?$/.test(file) && !/\.(?:test|spec|d)\.tsx?$/.test(file)) files.push(file);
  }
}
walk(path.join(root, "src"));
const program = ts.createProgram(files, { jsx: ts.JsxEmit.ReactJSX, noResolve: true, noLib: true });
const checker = program.getTypeChecker();
const messages = new Set();
function literals(node, seen = new Set()) {
  if (!node || seen.has(node)) return [];
  const visited = new Set(seen).add(node);
  if (ts.isStringLiteralLike(node)) return [node.text];
  if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isSatisfiesExpression(node)) return literals(node.expression, visited);
  if (ts.isConditionalExpression(node)) return [...literals(node.whenTrue, visited), ...literals(node.whenFalse, visited)];
  if (ts.isArrayLiteralExpression(node)) return node.elements.flatMap((el) => literals(el, visited));
  if (ts.isElementAccessExpression(node)) return literals(node.expression, visited);
  if (ts.isIdentifier(node)) {
    const declarations = checker.getSymbolAtLocation(node)?.declarations ?? [];
    return declarations.flatMap((declaration) => ts.isVariableDeclaration(declaration) ? literals(declaration.initializer, visited) : []);
  }
  // API-owned labels use bundle catalogs. Dynamic values are not guessed or
  // extracted from user records; the bundle loader validates those catalogs.
  return [];
}
// An English word must not reach the screen past the catalog: JSX text, a
// string or template literal rendered as a JSX child (also as a branch of ?:,
// ??, || or &&), or a record's enum-like field rendered as it was sent
// ({patrol.status}; give it a label map, see ownedLabels.ts). A sleeping
// task's wake summary once read "timer" between two Spanish halves this way.
// Text that is not words in any language (a product or language name, a
// number, an id) opts out with translate="no" on its element or an ancestor:
// HTML's own marker, which also keeps a browser's page translation off it.
// Machine text inside <code>, <pre>, <kbd>, <Kbd>, <samp> or <CodeChip> and
// identifiers (text with "_", "/" or "@") need no marker. Text that arrives
// through a variable or a call is not followed (attributes and props: below).
// Flag's registry copies (src/components/ui) are left to upstream and not
// edited here; a use site that would show their English fails (below).
const MACHINE_TEXT_TAGS = new Set(["code", "pre", "kbd", "Kbd", "samp", "CodeChip"]);
const ENUM_FIELD = /^(?:status|state|kind|trigger|outcome|phase|severity|role|mode|tier)$/;
const shownWords = (text) => {
  const plain = text.replace(/&[a-z]+;/gi, "").trim();
  return /[a-z]{2}/.test(plain) && !/[_/@]/.test(plain);
};
// translateNo is whether a JSX element carries translate="no".
const translateNo = (element) => element.attributes.properties.some((a) => {
  if (!ts.isJsxAttribute(a) || a.name.getText() !== "translate" || !a.initializer) return false;
  const value = ts.isJsxExpression(a.initializer) ? a.initializer.expression : a.initializer;
  return !!value && ts.isStringLiteralLike(value) && value.text === "no";
});
// machineText is whether `node` sits inside machine text or translate="no"
// (on an element around it, or on the self-closing element whose attribute
// it is: <input translate="no" placeholder={example} />).
const machineText = (node) => {
  for (let p = node.parent; p; p = p.parent) {
    if (ts.isJsxElement(p) && (MACHINE_TEXT_TAGS.has(p.openingElement.tagName.getText()) || translateNo(p.openingElement))) return true;
    if (ts.isJsxSelfClosingElement(p) && translateNo(p)) return true;
  }
  return false;
};
// templateText is a template literal's own text, without its substitutions.
const templateText = (node) => [node.head.text, ...node.templateSpans.map((span) => span.literal.text)].join(" ");
// rendered is the JSX child expression that shows `node`, through the
// operators that pass a value on unchanged, or null.
function rendered(node) {
  let value = node;
  for (;;) {
    const p = value.parent;
    const passes = p && (ts.isParenthesizedExpression(p) ||
      (ts.isConditionalExpression(p) && p.condition !== value) ||
      (ts.isBinaryExpression(p) && (p.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
        p.operatorToken.kind === ts.SyntaxKind.BarBarToken ||
        (p.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken && p.right === value))));
    if (!passes) break;
    value = p;
  }
  const container = value.parent;
  return container && ts.isJsxExpression(container) && (ts.isJsxElement(container.parent) || ts.isJsxFragment(container.parent)) ? container : null;
}
// Numbers, dates, times and lists are written in the interface language,
// never the browser's: a date formatted with no locale named read
// "24.12.2026" on a Spanish page in a German browser (QA #2102). So a
// toLocaleString / toLocaleDateString / toLocaleTimeString call and an Intl
// formatter name the interface language: getLanguage() (however it is
// imported), or a constant, a parameter's default, a property or a binding
// set from it, here or in the module it is imported from. A formatter whose
// output code reads back and never shows (a zone's name, a wall clock's
// digits) carries a "// machine-format: <reason>" comment on its line or in
// the comment just above it; a marker with no such formatter under it fails.
const INTL_FORMATTER = /^(?:DateTimeFormat|NumberFormat|ListFormat|PluralRules|RelativeTimeFormat|DisplayNames|DurationFormat)$/;
const TO_LOCALE = /^toLocale(?:Date|Time)?String$/;
const LANGUAGE_FN = /^(?:getLanguage|detectLanguage)$/;
const MACHINE_FORMAT = /\/\/\s*machine-format:\s*\S/;
// languageCall is whether `node` calls the i18n module's getLanguage().
function languageCall(node) {
  if (!ts.isCallExpression(node) || node.arguments.length > 0) return false;
  const callee = node.expression;
  if (ts.isPropertyAccessExpression(callee)) return LANGUAGE_FN.test(callee.name.text);
  if (!ts.isIdentifier(callee)) return false;
  if (LANGUAGE_FN.test(callee.text)) return true;
  return (checker.getSymbolAtLocation(callee)?.declarations ?? [])
    .some((d) => ts.isImportSpecifier(d) && LANGUAGE_FN.test((d.propertyName ?? d.name).text));
}
// moduleFile is the source file of this program that a module specifier
// names, or undefined (imports are not resolved: the program is built with
// noResolve, so "@/…" and relative paths are followed here).
function moduleFile(from, importer) {
  const base = from.startsWith("@/") ? path.join(root, "src", from.slice(2))
    : from.startsWith(".") ? path.resolve(path.dirname(importer.fileName), from) : null;
  if (!base) return undefined;
  for (const candidate of [base, `${base}.ts`, `${base}.tsx`, path.join(base, "index.ts"), path.join(base, "index.tsx")]) {
    const target = program.getSourceFile(candidate);
    if (target) return target;
  }
  return undefined;
}
const exportedStatement = (st) => !!st.modifiers?.some((m) => m.kind === ts.SyntaxKind.ExportKeyword);
// exported finds the exported const an import names in another source file
// of this program.
function exported(specifier) {
  const target = moduleFile(specifier.parent.parent.parent.moduleSpecifier.text, specifier.getSourceFile());
  if (!target) return [];
  const name = (specifier.propertyName ?? specifier.name).text;
  return target.statements.filter((st) => ts.isVariableStatement(st) && exportedStatement(st))
    .flatMap((st) => st.declarationList.declarations.filter((d) => ts.isIdentifier(d.name) && d.name.text === name));
}
// initialiser is the value a declaration starts with: a const's, a
// parameter's default, a class field's, an object property's or a
// destructured binding's default. A let may be reassigned, so it has none.
function initialiser(d) {
  if (ts.isVariableDeclaration(d)) return ts.getCombinedNodeFlags(d) & ts.NodeFlags.Const ? d.initializer : undefined;
  if (ts.isParameter(d) || ts.isBindingElement(d) || ts.isPropertyDeclaration(d) || ts.isPropertyAssignment(d)) return d.initializer;
  return undefined;
}
function declarations(node) {
  return (checker.getSymbolAtLocation(ts.isPropertyAccessExpression(node) ? node.name : node)?.declarations ?? [])
    .flatMap((d) => (ts.isImportSpecifier(d) ? exported(d) : [d]));
}
// interfaceLocale is whether `node` is the interface language.
function interfaceLocale(node, seen = new Set()) {
  if (!node || seen.has(node)) return false;
  seen = new Set(seen).add(node);
  if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isSatisfiesExpression(node)) return interfaceLocale(node.expression, seen);
  if (ts.isCallExpression(node)) return languageCall(node);
  if (ts.isArrayLiteralExpression(node)) return node.elements.length > 0 && node.elements.every((e) => interfaceLocale(e, seen));
  if (!ts.isIdentifier(node) && !ts.isPropertyAccessExpression(node)) return false;
  return declarations(node).some((d) => interfaceLocale(initialiser(d), seen));
}
// localeParameter names the parameter a formatter's locale comes from when
// that parameter has no interface-language default, or "".
function localeParameter(node) {
  if (!node || !ts.isIdentifier(node)) return "";
  return declarations(node).some((d) => ts.isParameter(d)) ? node.text : "";
}
// A list a person reads goes through formatList or richList (lib/i18n), in
// the language's own commas and "and": "lunes, miércoles y viernes", where
// commas and a translated ", and " glued by hand put an English comma before
// "y" (QA #2102). So no message is list glue (" and ", ", and ", " or ",
// "{0} and {1}", "{0}, or {1}", …), no list is cut before its last item to
// glue one in (.slice(0, -1).join), and a .join(", ") rendered as a JSX child
// is either words, which go through formatList, or identifiers inside
// machine text or translate="no".
const LIST_GLUE = /^(?:(?:,\s*|\s+)(?:and|or)\s+|\{0\},? (?:and|or) \{1\})$/;
const commaJoin = (node) => ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression) &&
  node.expression.name.text === "join" && node.arguments.length === 1 &&
  ts.isStringLiteralLike(node.arguments[0]) && node.arguments[0].text.trim() === ",";
const allButLast = (node) => ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression) &&
  node.expression.name.text === "slice" && node.arguments.length === 2 &&
  node.arguments[0].getText() === "0" && node.arguments[1].getText() === "-1";
// A count decides the words around it in Spanish and Portuguese: the noun,
// its article and adjectives, the participle and the verb ("1 chat
// compartido pasará", "2 chats compartidos pasarán"). English often shows
// only the noun's "s", so a message written once for every count read "2
// chats compartidos pasará a Solo tú" and "1 conversa … serão movidos" (QA
// #2102). So a message with a count is written twice, whole, and tCount
// (lib/i18n) or richCount (lib/i18n/rich), the one place the count chooses,
// picks one: tCount(n, "1 chat left", "{0} chats left"). The check fails on:
//  - a message whose English puts a placeholder before a plural noun ("{0}
//    files", "{0} shared files", "of {1} chats", "{0} people") anywhere but
//    as the other-form of a tCount or richCount whose n is the count that
//    placeholder shows (values[i] names n, through formatters and the
//    const it was set from; with no values given, {0} is n). A count that
//    is never 1 there (a fixed option list, a constant, a branch past a
//    threshold, a second count chosen by a branch around the call) carries
//    a "// never-one: <reason>" comment (in JSX, {/* never-one: <reason> */})
//    on the call's line or in the comment lines just above it;
//  - a one-form that does not match its other-form: the same message, one
//    that still puts n's placeholder before the plural noun ("{0} files":
//    it says "1 …"), or one with a placeholder the other-form does not
//    have (both are filled from the same values);
//  - a tCount or richCount whose messages are not string literals at the
//    call, and outside lib/i18n countForm imported or called, tCount or
//    richCount imported under another name, or either called through a
//    namespace (i18n.tCount): the check knows a count's call by its name,
//    so it reads none of these;
//  - a counted label ("{0} chats", from tCount or richCount) filling a
//    placeholder that has words beside it: the phrase is a label, so it
//    goes between separators (" · ", brackets, ", ", ": ") or alone, never
//    into a sentence whose other words would have to agree with it;
//  - a translation that hedges a plural ("tarea(s)", "fijada(s)",
//    "cartão(ões)") in a message with a placeholder.
// The check reads the source, not values: a count that arrives through a
// function's return is not followed.
const NEVER_ONE = /(?:\/\/|\/\*)\s*never-one:\s*\S/;
// English words that end in "s" and are not a plural noun.
const NOT_PLURAL = new Set(["ms", "pts", "is", "was", "has", "does", "its", "this", "as", "us", "plus", "minus", "status", "always", "across", "less", "unless", "thus", "previous", "various", "bonus", "series", "news", "yes", "his", "hers", "ours", "yours", "theirs", "whereas", "perhaps", "afterwards", "towards", "sometimes"]);
const COUNTED_NOUN = /\{(\d+)\}((?:[^\S\n]+(?:[a-z]+(?:-[a-z]+)?))*?)[^\S\n]+((?:[a-z]+-)?(?:[a-z]+s|people|children|men|women))\b/g;
function countedNouns(source) {
  const found = [];
  for (const m of englishText(source).matchAll(COUNTED_NOUN)) {
    const between = m[2].trim().split(/\s+/).filter(Boolean);
    if (between.length > 2) continue;
    if (between.some((w) => NOT_PLURAL.has(w) || /^(?:and|or|to|in|for|from|with|at|by|on|per|the|a|an)$/.test(w))) continue;
    const noun = m[3];
    if (NOT_PLURAL.has(noun) || /(?:ss|us|is)$/.test(noun)) continue;
    found.push({ index: Number(m[1]), text: `{${m[1]}}${m[2]} ${noun}` });
  }
  return found;
}
// A participle or an adjective after an amount agrees with it in Spanish
// and Portuguese, where English shows nothing: "{0} used" is "{0} usados",
// "{0} included" "{0} incluidos", "{0} available" "{0} disponibles", and at
// 1 those read "1 usados" (FU-70, QA #2102). countedNouns reads the
// English, so it cannot see them; agreeingAmounts reads each translation
// for a placeholder right before a word that agrees in the plural: a
// participle ("usados", "faturadas", "incluídos") or an adjective of
// PLURAL_ADJECTIVES. A preposition or an article after the placeholder
// ("{0} en caché", "{0} de {1}") is not one. In a part of a whole ("{0} de
// {1} seleccionados", "{0}/{1} completados") the word agrees with the part,
// the first amount. With literalOne it also reads a written 1 ("1 B
// usados"), for a one-form's translation, where the amount is that 1.
const AMOUNT_AT = String.raw`(?:\{(\d+)\}|(?<![\p{L}\p{N}.,{])(1))`;
// A unit's symbol ("{0} MB usados", "1 GiB libre") or a "de" phrase ("{0} de
// intercambio usados") between the amount and its word belongs to the
// amount.
const AMOUNT_WORD = new RegExp(String.raw`${AMOUNT_AT}(?:[^\S\n]+(?:[KMGTP]i?B|kB|B)\b)?(?:[^\S\n]+(?:de|do|da)[^\S\n]+\p{L}+)?[^\S\n]+(\p{L}+)`, "gu");
const PART_OF = new RegExp(String.raw`${AMOUNT_AT}[^\S\n]*(?:\/|(?:de|of)(?:[^\S\n]+(?:los|las|estos|estas))?|dos|das|destes|destas)[^\S\n]*$`, "u");
// Each plural adjective, with its singular (FU-70's inventory check reads
// the singular after a server amount).
const AMOUNT_ADJECTIVES = new Map([
  ["disponibles", "disponible"], ["libres", "libre"], ["restantes", "restante"], ["pendientes", "pendiente"], ["totales", "total"],
  ["nuevos", "nuevo"], ["nuevas", "nueva"], ["activos", "activo"], ["activas", "activa"], ["inactivos", "inactivo"], ["inactivas", "inactiva"],
  ["visibles", "visible"], ["recurrentes", "recurrente"], ["anteriores", "anterior"],
  ["disponíveis", "disponível"], ["indisponíveis", "indisponível"], ["livres", "livre"], ["pendentes", "pendente"], ["totais", "total"],
  ["novos", "novo"], ["novas", "nova"], ["ativos", "ativo"], ["ativas", "ativa"], ["inativos", "inativo"], ["inativas", "inativa"],
  ["visíveis", "visível"], ["recorrentes", "recorrente"],
]);
const PLURAL_ADJECTIVES = new Set(AMOUNT_ADJECTIVES.keys());
const SINGULAR_ADJECTIVES = new Set(AMOUNT_ADJECTIVES.values());
const PARTICIPLE_STEM = String.raw`(?:\p{L}+(?:ad|id|íd)|puest|hech|abiert|escrit|vist|vuelt|dich|cubiert|rot|abert|feit|post|dit|pag|ganh|gast)`;
const PLURAL_PARTICIPLE = new RegExp(String.raw`^${PARTICIPLE_STEM}[oa]s$`, "u");
const SINGULAR_PARTICIPLE = new RegExp(String.raw`^${PARTICIPLE_STEM}[oa]$`, "u");
// amountsIn: each amount in one translation with the word after it, and
// whether that word agrees in the plural or the singular. index is the
// placeholder's number, or null for a written 1.
function amountsIn(value, language, literalOne = false) {
  const found = [];
  for (const m of value.matchAll(AMOUNT_WORD)) {
    if (m[2] !== undefined && !literalOne) continue;
    const word = m[3].toLocaleLowerCase(language);
    const plural = PLURAL_PARTICIPLE.test(word) || PLURAL_ADJECTIVES.has(word);
    if (!plural && !SINGULAR_PARTICIPLE.test(word) && !SINGULAR_ADJECTIVES.has(word)) continue;
    let index = m[1] === undefined ? null : Number(m[1]);
    for (let before = value.slice(0, m.index), part; (part = PART_OF.exec(before)); before = before.slice(0, part.index)) {
      if (part[2] !== undefined && !literalOne) break;
      index = part[1] === undefined ? null : Number(part[1]);
    }
    found.push({ index, language, word, value, plural });
  }
  return found;
}
function agreeingAmounts(source, literalOne = false) {
  const found = [];
  for (const [language, catalog] of romanceCatalogs) {
    const value = catalog[source];
    if (typeof value !== "string") continue;
    found.push(...amountsIn(value, language, literalOne).filter((amount) => amount.plural));
  }
  return found;
}
// The server's messages (backend-messages.json, server-display-messages.json)
// write an amount of 1 as a message of its own, with the literal 1, as they
// do a count ("…, 1 B free" beside "…, %s free"), so a template's amount is
// never a bare 1: the word that agrees with it is plural, and a written 1's
// is singular. The inventory says only how a value is formatted, not where
// it comes from, so this reads the amounts the English names: a placeholder
// right before "used", "free", "available", … Whether a %d amount can be 1
// is the Go side's to say (a constant cap, "{0} pending" of 20, cannot).
const SERVER_AMOUNT = /\{(\d+)\}[^\S\n]+(?:used|free|available|remaining|left|pending|billed|included|selected|active|inactive|total)\b/gu;
function serverAmounts() {
  for (const file of ["backend-messages.json", "server-display-messages.json"]) {
    const errors = JSON.parse(fs.readFileSync(path.join(root, "src/app/lib/i18n", file), "utf8"));
    for (const source of [...errors.exact, ...errors.formatted.map((entry) => entry.message)]) {
      const named = new Set([...source.matchAll(SERVER_AMOUNT)].map((m) => Number(m[1])));
      const one = /(?<![\p{L}\p{N}.,{])1[^\S\n]+(?:[KMGTP]i?B|kB|B)?[^\S\n]*(?:used|free|available|remaining|left|pending|billed|included|selected|active|inactive|total)\b/u.test(source);
      if (named.size === 0 && !one) continue;
      for (const [language, catalog] of romanceCatalogs) {
        const value = catalog[source];
        if (typeof value !== "string") continue;
        for (const amount of amountsIn(value, language, true)) {
          if (amount.index === null && one && amount.plural) {
            failures.push(`${language}: server message ${JSON.stringify(source)} is ${JSON.stringify(value)}, whose "${amount.word}" agrees with 1 in the plural; write the singular`);
          } else if (amount.index !== null && named.has(amount.index) && !amount.plural) {
            failures.push(`${language}: server message ${JSON.stringify(source)} is ${JSON.stringify(value)}, whose "${amount.word}" after {${amount.index}} is singular; the server writes an amount of 1 as a message of its own (with the literal 1), so this amount is never a bare 1: write the plural`);
          }
        }
      }
    }
  }
}
// notCount: a value that is plainly not a number: text, an element, a
// translated phrase, or a name (a team, a person, a project, a model), as a
// variable, a property or a call (fieldLabel(…), quoted(…)) names it. A
// template with no words of its own (`${n}`) is what it holds.
const NAME_LIKE = /(?:name|email|team|title|label|owner|who|person|user|pick|project|persona|model|quoted)$/i;
function notCount(value) {
  if (!value) return false;
  while (ts.isParenthesizedExpression(value) || ts.isAsExpression(value) || ts.isNonNullExpression(value)) value = value.expression;
  if (ts.isTemplateExpression(value) && !/\p{L}/u.test(templateText(value))) return value.templateSpans.every((span) => notCount(span.expression));
  if (ts.isStringLiteralLike(value) || ts.isTemplateExpression(value) || ts.isJsxElement(value) || ts.isJsxSelfClosingElement(value) || ts.isJsxFragment(value)) return true;
  if (ts.isCallExpression(value) && /^(?:t|tr|rich|bundleText|tCount|richCount)$/.test(value.expression.getText())) return true;
  const named = ts.isCallExpression(value) ? value.expression : value;
  const name = ts.isPropertyAccessExpression(named) ? named.name.text : ts.isIdentifier(named) ? named.text : "";
  return NAME_LIKE.test(name);
}
// countTerms: the names a count is written with: a variable, a property
// chain (data.total, rows.length) or an element (step[1]), as a value
// reaches them through formatters, conversions and arithmetic
// (formatNumber(n), String(n), n.toLocaleString(), `${n}`, total - shown),
// and the variable each was set from.
function countTerms(node, terms = new Set(), seen = new Set()) {
  if (!node || seen.has(node)) return terms;
  seen.add(node);
  if (ts.isIdentifier(node)) {
    terms.add(node.text);
    for (const d of checker.getSymbolAtLocation(node)?.declarations ?? []) {
      if (ts.isVariableDeclaration(d) && d.initializer) countTerms(d.initializer, terms, seen);
    }
  } else if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) {
    terms.add(node.getText().replace(/\s+/g, "").replace(/\?\./g, "."));
  } else if (ts.isCallExpression(node)) {
    // A conversion writes its object (n.toFixed(0), s.padStart(2, "0"));
    // other methods (rows.slice(0, k).reduce(…)) only work with theirs.
    const callee = node.expression;
    if (ts.isPropertyAccessExpression(callee) && /^(?:to[A-Z]\w*|padStart|padEnd|trim)$/.test(callee.name.text)) countTerms(callee.expression, terms, seen);
    for (const argument of node.arguments) countTerms(argument, terms, seen);
  } else if (!ts.isFunctionLike(node)) {
    ts.forEachChild(node, (child) => { countTerms(child, terms, seen); });
  }
  return terms;
}
const bare = (node) => (unwraps(node) ? bare(node.expression) : node);
// valueNodes: a message's values, as an array literal or a const set from one.
function valueNodes(node) {
  if (node && ts.isIdentifier(node)) {
    const declaration = (checker.getSymbolAtLocation(node)?.declarations ?? []).find(ts.isVariableDeclaration);
    node = declaration?.initializer;
  }
  return node && ts.isArrayLiteralExpression(bare(node)) ? [...bare(node).elements] : [];
}
// The message calls: t (imported as tr in most files), rich and
// bundleText take their message first; tCount and richCount take a count,
// its one-form and its other-form.
const COUNT_CALL = /^(?:tCount|richCount)$/;
const countCall = (node) => ts.isCallExpression(node) && COUNT_CALL.test(node.expression.getText());
// messageArgs: the arguments of a message call that are messages.
const messageArgs = (call) => (countCall(call) ? call.arguments.slice(1, 3) : call.arguments.slice(0, 1));
// messageValues: the values of a message call: its array (t, tCount) or
// its own arguments (rich, richCount), and n when a count call has none.
function messageValues(call) {
  const callee = call.expression.getText();
  if (callee === "rich") return call.arguments.slice(1);
  if (callee === "richCount") return call.arguments.length > 3 ? call.arguments.slice(3) : [call.arguments[0]];
  if (callee === "tCount") return call.arguments.length > 3 ? valueNodes(call.arguments[3]) : [call.arguments[0]];
  return valueNodes(call.arguments[1]);
}
// countLabel: a value that is a count's label, a tCount or richCount whose
// other-form is only "{0} things", directly, through ?: or parentheses, or
// from a const set from one.
function countLabel(node, seen = new Set()) {
  if (!node || seen.has(node)) return false;
  const visited = new Set(seen).add(node);
  if (countCall(node)) {
    const other = node.arguments[2];
    if (!other || !ts.isStringLiteralLike(other)) return false;
    const text = englishText(other.text).trim();
    return countedNouns(text).some((noun) => noun.text === text);
  }
  if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node)) return countLabel(node.expression, visited);
  if (ts.isConditionalExpression(node)) return countLabel(node.whenTrue, visited) || countLabel(node.whenFalse, visited);
  if (ts.isIdentifier(node)) {
    const declarations = checker.getSymbolAtLocation(node)?.declarations ?? [];
    return declarations.some((d) => ts.isVariableDeclaration(d) && !!d.parent && (d.parent.flags & ts.NodeFlags.Const) !== 0 && countLabel(d.initializer, visited));
  }
  return false;
}
// A label's edges: the start or end of the message, or a separator.
const LABEL_BEFORE = /(?:^|[·(:,—–]\s*|\(\s*)$/;
const LABEL_AFTER = /^(?:$|\s*[·),;:.—–])/;
// A sentence is one message. A confirmation once read "Bento isn’t shared
// with Elcano, so “Q3” will stop being shared, along with 3 shared files.
// Teammates lose access…", built from five translated pieces around two
// chips and a title ("isn’t shared with", "so", "will stop being shared",
// ", along with {0} shared files", ". Teammates lose access…"): Spanish and
// Portuguese could translate each piece, but neither reorder them nor make
// one agree with another (QA #2102). So a sentence with values or elements
// in it is one message with placeholders: t("{0} is shared with {1}.", [a,
// b]), or rich() when a value is an element (a chip, <strong>, <kbd>, a
// link). The check fails on:
//  - a message that can only be a piece of a sentence, wherever it is used:
//    one that starts with continuing punctuation (", along with…", ".
//    Teammates…", ") — members…", " — showing…"; a " · " that starts a
//    label of its own is not one), one that ends on an opening bracket or
//    quote ("Share with my team (", "No skills match “"), a lone function
//    word ("every", "your"), or one with a space before a connective,
//    preposition or verb it starts with, or after one it ends with, to join
//    it to other text (" and by public link", "…then load it with ");
//  - a message that starts or ends with such a word ("so", "to send", "will
//    lose access to this chat", "Archiving stops sharing this chat with")
//    where it is glued to other words: beside text, a value or an element
//    in the same JSX element, in a template or a + with other text, or as a
//    value of another message;
//  - a JSX element whose children mix two or more messages with text, a
//    value or an element ("Owner:", {name}, ". Only the owner can…";
//    "Retrying", " (HTTP {0})…"). A message that starts with " · " is a
//    label of its own and does not count, and whitespace, a separator, an
//    icon or a form control is not words;
//  - a message in a template literal that has words or sentence
//    punctuation of its own (`${t("Delete")} ${title}?`);
//  - a " · " label that ends with such a word where words follow it
//    ("· last by" + a name);
//  - a message that starts in lowercase right after a value in its JSX
//    element ({count} {t("shared by your team")}: "1 compartidos");
//  - a wrap slot ("{0:every}") given to t(), which shows it as it is.
// A message that is whole by itself beside other text (a screen-reader
// label after the visible one) carries a "// whole-message: <reason>"
// comment ({/* whole-message: <reason> */} in JSX), its reason in a few
// words, on its line or in the comment lines just above it, or above the
// JSX expression that shows it. A marker covers one finding; one without a
// reason, or with nothing under it that the check would refuse, fails too.
// The marker names its reason in a few words; one without fails.
const WHOLE_MESSAGE = /(?:\/\/|\/\*)\s*whole-message:(?:\s+[\p{L}\p{N}"“‘'(][^\s]*){3,}/u;
const WHOLE_MESSAGE_ANY = /(?:\/\/|\/\*)\s*whole-message:/;
const JOINING = "and|or|but|nor|so|to|for|with|without|of|from|in|into|on|onto|at|by|as|than|that|via|per|using|plus|then|also|because|unless|if|when|while";
const PIECE_START = new RegExp(`^(${JOINING}|is|are|was|were|will|would|can|could|has|have|had|isn[’']t|aren[’']t|wasn[’']t|won[’']t|doesn[’']t|don[’']t|where|which|who)\\b`);
const PIECE_END = new RegExp(`\\b(${JOINING}|the|a|an|is|are|was|were|be|its|their|your|our|my|every|each|about|between|through|after|before|since|until)$`);
const PIECE_ALONE = /^(?:your|my|our|their|its|his|her|every|each|the|a|an|this|that|these|those|some|any|all|no)$/;
// pieceShape: why a message's English reads as a piece of a sentence, and
// whether that holds wherever it is used (always) or only where it is
// glued to other words; null for a message that can stand alone.
function pieceShape(message) {
  const source = englishText(message);
  const text = source.trim();
  if (!text || text.startsWith("…")) return null;
  // A " · " label stands alone, unless it ends on a word that needs what
  // follows it ("· last by" + a name).
  if (text.startsWith("·")) {
    const end = PIECE_END.exec(text)?.[1];
    return end ? { always: false, side: 1, why: `ends with "${end}"` } : null;
  }
  if (PIECE_ALONE.test(text)) return { always: true, why: "is a single word of a sentence" };
  // A dash before a capital starts a label of its own ("— No team").
  if (/^(?:[,;.:)\]]|[—–]\s*[\p{Ll}{])/u.test(text)) return { always: true, why: `starts in the middle of a sentence ("${text.slice(0, 1)}")` };
  if (/(?:[(“‘[]|\(\/)$/.test(text)) return { always: true, why: "ends on an opening bracket or quote" };
  const start = PIECE_START.exec(text)?.[1];
  const end = PIECE_END.exec(text)?.[1];
  if (start && /^\s/.test(source)) return { always: true, why: `starts with " ${start}", to follow other text` };
  if (end && /\s$/.test(source)) return { always: true, why: `ends with "${end} ", to go before other text` };
  if (start) return { always: false, side: -1, why: `starts with "${start}"` };
  if (end) return { always: false, side: 1, why: `ends with "${end}"` };
  return null;
}
const MESSAGE_CALL = /^(?:t|tr|rich|tCount|richCount)$/;
const messageCall = (node) => ts.isCallExpression(node) && MESSAGE_CALL.test(node.expression.getText());
// carried is the expression that passes `node` on unchanged: through ?:,
// ??, ||, && (its right side) and parentheses.
function carried(node) {
  let value = node;
  for (let p = value.parent; p; p = value.parent) {
    if (ts.isParenthesizedExpression(p) || (ts.isConditionalExpression(p) && p.condition !== value) ||
      (ts.isBinaryExpression(p) && (p.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken || p.operatorToken.kind === ts.SyntaxKind.BarBarToken ||
        (p.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken && p.right === value)))) value = p;
    else break;
  }
  return value;
}
// messagesIn: the message calls an expression can be, through the same
// operators.
function messagesIn(node) {
  if (!node) return [];
  if (messageCall(node)) return [node];
  if (ts.isParenthesizedExpression(node)) return messagesIn(node.expression);
  if (ts.isConditionalExpression(node)) return [...messagesIn(node.whenTrue), ...messagesIn(node.whenFalse)];
  if (ts.isBinaryExpression(node) && [ts.SyntaxKind.QuestionQuestionToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.AmpersandAmpersandToken].includes(node.operatorToken.kind)) {
    return [...(node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken ? [] : messagesIn(node.left)), ...messagesIn(node.right)];
  }
  return [];
}
// Text that is not words: whitespace and the separators between labels.
const SEPARATOR = /^[\s·•|/–—-]*$/;
// Elements that show no words of their own beside a message: icons,
// spinners and form controls.
const NO_WORDS = /^(?:Icon|Spinner|Dots|Separator|\w*Glyph|Switch|Checkbox|Input|Textarea|NativeSelect|Select)$/;
// words is whether a JSX child shows words or a value beside its siblings.
function words(child) {
  if (ts.isJsxText(child)) return !SEPARATOR.test(child.text);
  if (ts.isJsxExpression(child)) return !!child.expression && valueWords(child.expression);
  if (ts.isJsxSelfClosingElement(child)) return /^[A-Z]/.test(child.tagName.getText()) && !NO_WORDS.test(child.tagName.getText());
  if (ts.isJsxElement(child)) {
    const tag = child.openingElement.tagName.getText();
    return !NO_WORDS.test(tag) && !["svg", "select", "textarea", "input"].includes(tag) && child.children.some(words);
  }
  if (ts.isJsxFragment(child)) return child.children.some(words);
  return false;
}
function valueWords(node) {
  if (ts.isParenthesizedExpression(node)) return valueWords(node.expression);
  if (ts.isStringLiteralLike(node)) return !SEPARATOR.test(node.text);
  if (node.kind === ts.SyntaxKind.NullKeyword || node.kind === ts.SyntaxKind.FalseKeyword || (ts.isIdentifier(node) && node.text === "undefined")) return false;
  if (ts.isConditionalExpression(node)) return valueWords(node.whenTrue) || valueWords(node.whenFalse);
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) return valueWords(node.right);
  if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node) || ts.isJsxFragment(node)) return words(node);
  return true;
}
// separatorLabel: a message child whose every message starts with " · ".
const separatorLabel = (child) => ts.isJsxExpression(child) && !!child.expression && messagesIn(child.expression).length > 0 &&
  messagesIn(child.expression).every((call) => messageArgs(call).flatMap((arg) => literals(arg)).every((source) => source.trim().startsWith("·")));
// Phrase elements that hold words inside a sentence: a message that is
// all of one (<strong>{t("and repair")}</strong>) is glued where it is.
const PHRASE_TAGS = /^(?:strong|b|em|i|u|mark|code|kbd|q|small|a|Link)$/;
// neighbour is the sibling just before (side -1) or after (side 1) a JSX
// child, past whitespace.
function neighbour(children, child, side) {
  for (let i = children.indexOf(child) + side; i >= 0 && i < children.length; i += side) {
    const c = children[i];
    if (ts.isJsxText(c) && !c.text.trim()) continue;
    if (ts.isJsxExpression(c) && (!c.expression || (ts.isStringLiteralLike(c.expression) && !c.expression.text.trim()))) continue;
    return c;
  }
  return undefined;
}
// gluedTo says where a message call is glued to other words on the side its
// shape joins (before a message that starts with a connective, after one
// that ends with one; either when side is 0), or null.
function gluedTo(call, side = 0) {
  let value = carried(call);
  for (;;) {
    const p = value.parent;
    const child = p && ts.isJsxExpression(p) ? p : value;
    const container = child.parent;
    if (!container || !(ts.isJsxElement(container) || ts.isJsxFragment(container)) || (child === value && !ts.isJsxElement(value) && !ts.isJsxSelfClosingElement(value))) break;
    const sides = side === 0 ? [-1, 1] : [side];
    if (sides.some((s) => { const n = neighbour(container.children, child, s); return !!n && words(n); })) return "beside other words in its element";
    if (!ts.isJsxElement(container) || !PHRASE_TAGS.test(container.openingElement.tagName.getText()) || container.children.some((c) => c !== child && words(c))) return null;
    value = carried(container);
  }
  const p = value.parent;
  if (!p) return null;
  if (ts.isBinaryExpression(p) && p.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const other = p.left === value ? p.right : p.left;
    return ts.isStringLiteralLike(other) && SEPARATOR.test(other.text) ? null : "in a + with other text";
  }
  if (ts.isTemplateSpan(p)) return p.parent.templateSpans.length > 1 || /[\p{L}\p{N}]/u.test(templateText(p.parent)) ? "in a template with other text" : null;
  if (ts.isArrayLiteralExpression(p) && ts.isCallExpression(p.parent) && messageCall(p.parent) && p.parent.arguments[countCall(p.parent) ? 3 : 1] === p) return "as a value of another message";
  if (ts.isCallExpression(p) && /^rich(?:Count)?$/.test(p.expression.getText()) && p.arguments.indexOf(value) > (countCall(p) ? 2 : 0)) return "as a value of another message";
  return null;
}
// valueBefore: the value shown just before a message in its JSX element
// (`{count} {t("shared by your team")}`), past whitespace; null when the
// sibling before it is text, an element or another message.
function valueBefore(call) {
  const value = carried(call);
  const child = value.parent;
  if (!child || !ts.isJsxExpression(child) || !child.parent || !(ts.isJsxElement(child.parent) || ts.isJsxFragment(child.parent))) return null;
  const before = neighbour(child.parent.children, child, -1);
  if (!before || !ts.isJsxExpression(before) || !before.expression) return null;
  const expression = before.expression;
  if (messagesIn(expression).length > 0 || ts.isStringLiteralLike(expression) || ts.isJsxElement(expression) || ts.isJsxSelfClosingElement(expression) || ts.isJsxFragment(expression)) return null;
  return valueWords(expression) ? expression : null;
}
// templateWords: a template literal's own text has words or sentence
// punctuation (not a separator, a quote or a unit's space).
const templateWords = (template) => /[\p{L}?!.,;]/u.test(templateText(template));
// Attributes a person reads or hears are words too: a tooltip (title, and
// the data-tip, data-tip-top and data-tip-bottom attributes globals.css
// shows), a spoken name, description or value (aria-*), a placeholder, an
// image's alt text, and label= on <option>, <optgroup> and <track>. The
// chat's "Dashboard view (D)" tooltip read English on a Spanish page this way
// (QA #2102). So does a prop that one of our components shows, as a JSX
// child or in such an attribute (an approval card's verb="Runs as"):
// textProps finds those in each component's definition, so a literal passed
// to one is checked like an attribute, and the finding names where the
// component shows it: an id or an emoji it shows is marked translate="no"
// there, not at each use. The value's string and template
// literals are checked, through ?:, ??, ||, && (its right side), +,
// parentheses and casts, and a const of the same file set from them; a value
// that arrives otherwise (a let, a parameter, a call, a prop spread) is not
// followed.
const SHOWN_ATTRIBUTE = /^(?:title|alt|placeholder|aria-(?:label|description|placeholder|valuetext|roledescription|braillelabel|brailleroledescription)|data-tip(?:-top|-bottom)?)$/;
const LABEL_TAGS = new Set(["option", "optgroup", "track"]);
const isRegistry = (sf) => path.relative(root, sf.fileName).split(path.sep).join("/").startsWith("src/components/ui/");
const passesOn = (op) => op === ts.SyntaxKind.QuestionQuestionToken || op === ts.SyntaxKind.BarBarToken || op === ts.SyntaxKind.PlusToken;
const unwraps = (node) => ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isSatisfiesExpression(node) || ts.isNonNullExpression(node);
// shownStrings is the literal text a value can be, each as { text, quoted }:
// quoted is how a finding names it (a template as it is written).
function shownStrings(node, seen = new Set()) {
  if (!node || seen.has(node)) return [];
  seen.add(node);
  if (ts.isStringLiteralLike(node)) return [{ text: node.text, quoted: JSON.stringify(node.text) }];
  if (ts.isTemplateExpression(node)) return [{ text: templateText(node), quoted: node.getText() }];
  if (unwraps(node)) return shownStrings(node.expression, seen);
  if (ts.isConditionalExpression(node)) return [...shownStrings(node.whenTrue, seen), ...shownStrings(node.whenFalse, seen)];
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) return shownStrings(node.right, seen);
  if (ts.isBinaryExpression(node) && passesOn(node.operatorToken.kind)) return [...shownStrings(node.left, seen), ...shownStrings(node.right, seen)];
  if (!ts.isIdentifier(node)) return [];
  return (checker.getSymbolAtLocation(node)?.declarations ?? []).flatMap((d) => ts.isVariableDeclaration(d) &&
    d.getSourceFile() === node.getSourceFile() && ts.getCombinedNodeFlags(d) & ts.NodeFlags.Const ? shownStrings(d.initializer, seen) : []);
}
// destination is where a value goes when the operators around it pass it on
// unchanged (those above, and a template it is a part of): a JSX child
// ({ child }: the expression that shows it), an attribute ({ attribute }), or
// null. A property named like a shown attribute in an object literal
// ({ "aria-label": x }, spread onto an element) counts as a child: it is shown.
function destination(node) {
  let value = node;
  for (let p = value.parent; p; p = value.parent) {
    if (unwraps(p) || (ts.isConditionalExpression(p) && p.condition !== value) ||
      (ts.isBinaryExpression(p) && (passesOn(p.operatorToken.kind) || (p.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken && p.right === value)))) value = p;
    else if (ts.isTemplateSpan(p)) value = p.parent;
    else break;
  }
  const container = value.parent;
  if (container && ts.isJsxExpression(container)) {
    if (ts.isJsxElement(container.parent) || ts.isJsxFragment(container.parent)) return { child: container };
    if (ts.isJsxAttribute(container.parent)) return { attribute: container.parent };
  }
  if (container && ts.isPropertyAssignment(container) && container.initializer === value &&
    (ts.isStringLiteral(container.name) || ts.isIdentifier(container.name)) && SHOWN_ATTRIBUTE.test(container.name.text)) return { child: container };
  // A const set from it passes it on too ({ variable }: followed to its uses).
  if (container && ts.isVariableDeclaration(container) && container.initializer === value && ts.isIdentifier(container.name) &&
    ts.getCombinedNodeFlags(container) & ts.NodeFlags.Const) return { variable: checker.getSymbolAtLocation(container.name) };
  return null;
}
// componentFunction is the function a declaration defines when it is a
// component: a PascalCase function, or a PascalCase const set to an arrow, a
// function expression, or a forwardRef/memo call around one.
function componentFunction(d) {
  if (!d) return null;
  if (ts.isFunctionDeclaration(d)) return d.name && /^[A-Z]/.test(d.name.text) && d.body ? d : null;
  if (!ts.isVariableDeclaration(d) || !ts.isIdentifier(d.name) || !/^[A-Z]/.test(d.name.text)) return null;
  let value = d.initializer;
  while (value && ts.isCallExpression(value)) value = value.arguments[0];
  return value && (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) ? value : null;
}
// moduleComponent is the component a module defines under `name`, or as its
// default export when `name` is null: a function or const of its own, or one
// named in its export { … } list (followed into the module it re-exports from).
function moduleComponent(target, name, seen = new Set()) {
  if (!target || seen.has(`${target.fileName}#${name}`)) return null;
  seen.add(`${target.fileName}#${name}`);
  const local = (local) => {
    for (const st of target.statements) {
      if (ts.isFunctionDeclaration(st) && st.name?.text === local) return componentFunction(st);
      if (ts.isVariableStatement(st)) {
        const d = st.declarationList.declarations.find((v) => ts.isIdentifier(v.name) && v.name.text === local);
        if (d) return componentFunction(d);
      }
    }
    return null;
  };
  for (const st of target.statements) {
    if (name === null) {
      if (ts.isFunctionDeclaration(st) && st.modifiers?.some((m) => m.kind === ts.SyntaxKind.DefaultKeyword)) return componentFunction(st);
      if (ts.isExportAssignment(st) && ts.isIdentifier(st.expression)) return local(st.expression.text);
      continue;
    }
    if ((ts.isFunctionDeclaration(st) || ts.isVariableStatement(st)) && exportedStatement(st)) {
      const found = local(name);
      if (found) return found;
    }
    if (ts.isExportDeclaration(st) && st.exportClause && ts.isNamedExports(st.exportClause)) {
      const spec = st.exportClause.elements.find((e) => e.name.text === name);
      if (!spec) continue;
      const original = (spec.propertyName ?? spec.name).text;
      return st.moduleSpecifier ? moduleComponent(moduleFile(st.moduleSpecifier.text, target), original, seen) : local(original);
    }
  }
  return null;
}
// componentOf is the definition of the component a JSX tag names, or null.
const componentCache = new Map();
function componentOf(tag) {
  if (componentCache.has(tag)) return componentCache.get(tag);
  let fn = null;
  if (ts.isIdentifier(tag) && /^[A-Z]/.test(tag.text)) {
    for (const d of checker.getSymbolAtLocation(tag)?.declarations ?? []) {
      if (ts.isImportSpecifier(d)) fn = moduleComponent(moduleFile(d.parent.parent.parent.moduleSpecifier.text, d.getSourceFile()), (d.propertyName ?? d.name).text);
      else if (ts.isImportClause(d)) fn = moduleComponent(moduleFile(d.parent.moduleSpecifier.text, d.getSourceFile()), null);
      else fn = componentFunction(d);
      if (fn) break;
    }
  }
  componentCache.set(tag, fn);
  return fn;
}
// propBindings maps the symbol of each local a component's props are read
// into (a destructured parameter, or `const { … } = props`) to the prop's
// name and binding, and returns the props parameter's own symbol, if any.
function propBindings(fn) {
  const bindings = new Map();
  const bind = (pattern) => {
    for (const el of pattern.elements) {
      if (el.dotDotDotToken || !ts.isIdentifier(el.name)) continue;
      const key = el.propertyName ?? el.name;
      const symbol = checker.getSymbolAtLocation(el.name);
      if (symbol && (ts.isIdentifier(key) || ts.isStringLiteral(key))) bindings.set(symbol, { prop: key.text, element: el });
    }
  };
  const first = fn.parameters[0];
  if (!first) return { bindings, props: undefined };
  if (ts.isObjectBindingPattern(first.name)) bind(first.name);
  const props = ts.isIdentifier(first.name) ? checker.getSymbolAtLocation(first.name) : undefined;
  if (props && fn.body) {
    (function visit(node) {
      if (ts.isVariableDeclaration(node) && ts.isObjectBindingPattern(node.name) && node.initializer &&
        ts.isIdentifier(node.initializer) && checker.getSymbolAtLocation(node.initializer) === props) bind(node.name);
      ts.forEachChild(node, visit);
    })(fn.body);
  }
  return { bindings, props };
}
// The props each component shows: a fixed point, since a component can show
// a prop by handing it to another component that shows it.
const propUses = new Map();
for (const sourceFile of program.getSourceFiles()) {
  (function visit(node) {
    const fn = componentFunction(node);
    if (fn && fn.body && !propUses.has(fn)) {
      const { bindings, props } = propBindings(fn);
      const reads = [];
      const refs = new Map();
      (function walk(n) {
        const declares = (ts.isBindingElement(n.parent) || ts.isVariableDeclaration(n.parent) || ts.isParameter(n.parent)) && n.parent.name === n;
        if (ts.isIdentifier(n) && !declares) {
          const symbol = checker.getSymbolAtLocation(n);
          if (symbol) refs.set(symbol, [...(refs.get(symbol) ?? []), n]);
          if (bindings.has(symbol)) reads.push({ prop: bindings.get(symbol).prop, node: n });
        }
        if (props && ts.isPropertyAccessExpression(n) && ts.isIdentifier(n.expression) && checker.getSymbolAtLocation(n.expression) === props) reads.push({ prop: n.name.text, node: n });
        ts.forEachChild(n, walk);
      })(fn.body);
      // reach lists where a value read at `node` ends up, through consts.
      const reach = (node, seen = new Set()) => {
        const dest = machineText(node) ? null : destination(node);
        if (!dest?.variable) return dest ? [dest] : [];
        if (seen.has(dest.variable)) return [];
        seen.add(dest.variable);
        return (refs.get(dest.variable) ?? []).flatMap((ref) => reach(ref, seen));
      };
      const uses = reads.flatMap(({ prop, node }) => reach(node).map((dest) => ({ prop, dest })));
      propUses.set(fn, { uses, bindings });
    }
    ts.forEachChild(node, visit);
  })(sourceFile);
}
// textProps maps each component to the props it shows, each to the first
// place found that shows it (a JSX child or a shown attribute, in this
// component or in one it hands the prop to), which a finding names.
const textProps = new Map();
// shownSite is where an attribute's value reaches a person: the attribute
// itself, the place the component it is a prop of shows it, or null.
function shownSite(attribute) {
  const name = attribute.name.getText();
  if (SHOWN_ATTRIBUTE.test(name)) return attribute;
  const tag = attribute.parent.parent.tagName;
  if (name === "label" && ts.isIdentifier(tag) && LABEL_TAGS.has(tag.text)) return attribute;
  const fn = componentOf(tag);
  return (fn && textProps.get(fn)?.get(name)) || null;
}
const shownAttribute = (attribute) => !!shownSite(attribute);
const where = (node) => `${path.relative(root, node.getSourceFile().fileName)}:${node.getSourceFile().getLineAndCharacterOfPosition(node.getStart()).line + 1}`;
for (let grew = true; grew;) {
  grew = false;
  for (const [fn, { uses }] of propUses) {
    for (const { prop, dest } of uses) {
      const site = textProps.get(fn)?.has(prop) ? null : dest.child || shownSite(dest.attribute);
      if (!site) continue;
      if (!textProps.has(fn)) textProps.set(fn, new Map());
      textProps.get(fn).set(prop, site);
      grew = true;
    }
  }
}
// A Flag registry component (src/components/ui) can show English of its own:
// a sheet's or dialog's screen-reader "Close", a copy button's "Copy". Those
// files are Flag's and are not edited here (flag.lock, web/AGENTS.md), so a
// use site that would show such English fails instead: give the prop that
// replaces it (label={t(…)}), or turn the part off (showCloseButton={false})
// and add our own control with t(). registryEnglish lists, per registry
// component, its English JSX text and shown-attribute literals with the
// boolean props that guard them (`{showCloseButton && …}`, either branch of
// `?:`) and its English defaults of shown props (label = "Copy"). A guard
// that is not a prop of the component is taken as met, and a registry
// component that shows another one's English (a CommandDialog's
// DialogContent "Close") is not followed.
const registryEnglish = new Map();
for (const [fn, { bindings }] of propUses) {
  if (!isRegistry(fn.getSourceFile())) continue;
  const texts = [];
  const defaults = [];
  const propDefault = (identifier) => ts.isIdentifier(identifier) ? bindings.get(checker.getSymbolAtLocation(identifier)) : undefined;
  const guardsOf = (n) => {
    const guards = [];
    for (let child = n, p = n.parent; p && p !== fn; child = p, p = p.parent) {
      const condition = ts.isBinaryExpression(p) && p.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken && p.right === child ? { node: p.left, when: true }
        : ts.isConditionalExpression(p) && p.condition !== child ? { node: p.condition, when: p.whenTrue === child } : null;
      const binding = condition && propDefault(condition.node);
      if (binding) guards.push({ prop: binding.prop, when: condition.when, initial: binding.element.initializer?.kind === ts.SyntaxKind.TrueKeyword });
    }
    return guards;
  };
  (function walk(n) {
    if (ts.isJsxText(n) && shownWords(n.text) && !machineText(n)) texts.push({ text: JSON.stringify(n.text.trim()), guards: guardsOf(n) });
    if (ts.isJsxAttribute(n) && n.initializer && shownAttribute(n) && !machineText(n)) {
      const value = ts.isJsxExpression(n.initializer) ? n.initializer.expression : n.initializer;
      for (const { text, quoted } of shownStrings(value)) if (shownWords(text)) texts.push({ text: `${n.name.getText()}=${quoted}`, guards: guardsOf(n) });
    }
    ts.forEachChild(n, walk);
  })(fn.body);
  for (const { prop, element } of bindings.values()) {
    if (element.initializer && ts.isStringLiteralLike(element.initializer) && shownWords(element.initializer.text) && textProps.get(fn)?.has(prop)) {
      defaults.push({ prop, text: element.initializer.text });
    }
  }
  if (texts.length || defaults.length) registryEnglish.set(fn, { texts, defaults });
}
// registryEnglishShown lists the Flag English a JSX element shows.
function registryEnglishShown(element) {
  const fn = componentOf(element.tagName);
  const english = fn && registryEnglish.get(fn);
  if (!english) return [];
  const given = new Map(element.attributes.properties.filter(ts.isJsxAttribute).map((a) => [a.name.getText(), a]));
  const value = (prop, initial) => {
    const attribute = given.get(prop);
    if (!attribute) return initial;
    if (!attribute.initializer) return true;
    const expression = ts.isJsxExpression(attribute.initializer) ? attribute.initializer.expression : attribute.initializer;
    if (expression?.kind === ts.SyntaxKind.FalseKeyword) return false;
    if (expression?.kind === ts.SyntaxKind.TrueKeyword) return true;
    return undefined; // decided at run time: either may happen
  };
  const file = path.relative(root, fn.getSourceFile().fileName);
  const shown = english.texts.filter(({ guards }) => guards.every((g) => { const v = value(g.prop, g.initial); return v === undefined || v === g.when; }))
    .map(({ text, guards }) => `${text} (${file}); ${guards.length ? `pass ${guards.map((g) => `${g.prop}={${!g.when}}`).join(" ")} and add our own control with t()` : "ask Flag for a prop that replaces it"}`);
  for (const { prop, text } of english.defaults) if (!given.has(prop)) shown.push(`default ${prop}=${JSON.stringify(text)} (${file}); pass ${prop}={t(…)}`);
  return shown;
}
// BADGE_WORDS: one word shown alone on a badge, a chip or a tag, or as a
// filter's option, describes a thing it does not name ("Active" on a skill's
// badge, "All" over a list of memories), so a translation that agrees ("-o",
// "-a", "-os", "-as") agrees with whatever thing it was first written for
// (pt "Todos" over "memórias"). badgePlace says where such a word is shown
// alone, or null.
// The English is one describing word: a participle ("Pinned", "Hidden") or
// an adjective or pronoun such words stand for ("Active", "All", "Mine").
// A noun ("Patrol", "Week") names its own thing and is let through, and so
// is "Done", which is mostly a button's word ("Listo", "Concluído").
const ONE_WORD = /^(?:·\s*)?(?:\p{L}{2,}(?:ed|en)|active|inactive|all|none|mine|yours|ours|default|custom|private|public|new|open|live|idle|autonomous|comfortable|compact|light|dark|inline|unknown|ready|manual|automatic|optional|required|available|unavailable|primary|personal|current)$/iu;
const AGREES = /^\p{L}+(?:o|a|os|as)$/u;
const BADGE_TAG = /(?:Badge|Chip|Pill|Tag)$/;
const OPTION_TAG = /^(?:option|NativeSelectOption|SelectItem)$/;
function badgePlace(node) {
  const value = carried(node);
  const p = value.parent;
  if (p && ts.isJsxExpression(p) && p.parent && ts.isJsxElement(p.parent)) {
    const tag = p.parent.openingElement.tagName.getText();
    if (BADGE_TAG.test(tag) || OPTION_TAG.test(tag)) return `in <${tag}>`;
  }
  // An option: { value | id, label } in an array (a summary's { label, node }
  // rows are fields, which name what they show).
  if (p && ts.isPropertyAssignment(p) && p.initializer === value && p.name.getText() === "label" &&
    ts.isObjectLiteralExpression(p.parent) && p.parent.parent && ts.isArrayLiteralExpression(p.parent.parent) &&
    p.parent.properties.some((prop) => prop.name && ["value", "id"].includes(prop.name.getText()))) return "as an option's label";
  return null;
}
for (const file of files) {
  const sourceFile = program.getSourceFile(file);
  const registry = isRegistry(sourceFile);
  const untranslated = (node, what) => {
    const line = sourceFile.getLineAndCharacterOfPosition(node.getStart()).line + 1;
    failures.push(`${path.relative(root, file)}:${line}: ${what}`);
  };
  // machineFormatMarker is the line (0-based) of the "// machine-format:"
  // comment on a formatter's line or in the comment lines just above it, or -1.
  const lines = sourceFile.text.split("\n");
  const usedMarkers = new Set();
  const markerAbove = (node, marker) => {
    let line = sourceFile.getLineAndCharacterOfPosition(node.getStart()).line;
    if (marker.test(lines[line])) return line;
    while (--line >= 0 && /^\s*(?:\/\/|\{?\/\*)/.test(lines[line])) if (marker.test(lines[line])) return line;
    return -1;
  };
  const machineFormatMarker = (node) => markerAbove(node, MACHINE_FORMAT);
  const usedNeverOne = new Set();
  const usedWholeMessage = new Set();
  const usedLiteralQuote = new Set();
  // literalQuoteMarker: whether a literal-quote marker above `node` covers
  // it (one finding a marker).
  const literalQuoteMarker = (node) => {
    const marker = markerAbove(node, LITERAL_QUOTE);
    if (marker < 0 || usedLiteralQuote.has(marker)) return false;
    usedLiteralQuote.add(marker);
    return true;
  };
  // pieceFinding records a whole-message finding unless a marker covers it:
  // above the node, or above the JSX expression that shows it ({cond ?
  // t(…) : ""} spread over lines).
  // A marker covers one finding: a second one under it is reported.
  const pieceFinding = (node, what) => {
    const holder = carried(node).parent;
    for (const anchor of holder && ts.isJsxExpression(holder) ? [node, holder] : [node]) {
      const marker = markerAbove(anchor, WHOLE_MESSAGE);
      if (marker >= 0 && !usedWholeMessage.has(marker)) return void usedWholeMessage.add(marker);
    }
    untranslated(node, what);
  };
  const WRITE_WHOLE = "write the whole sentence as one message with placeholders (rich() for elements), or mark a message that is whole by itself with // whole-message: <reason>";
  function visit(node) {
    if (!registry) {
      if (ts.isJsxText(node) && shownWords(node.text) && !machineText(node)) {
        untranslated(node, `English text shown without t(): ${JSON.stringify(node.text.trim())}`);
      } else if ((ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) && shownWords(node.text) && rendered(node) && !machineText(node)) {
        untranslated(node, `English text shown without t(): ${JSON.stringify(node.text)}`);
      } else if (ts.isTemplateExpression(node) && shownWords(templateText(node)) && rendered(node) && !machineText(node)) {
        untranslated(node, `English text shown without t(): ${node.getText(sourceFile)}`);
      } else if (ts.isPropertyAccessExpression(node) && ENUM_FIELD.test(node.name.text) && rendered(node) && !machineText(node)) {
        untranslated(node, `{${node.getText(sourceFile)}} shows a value as it was sent; give it a label map (ownedLabels.ts) or, if it is not words (a number, an id), mark it translate="no"`);
      } else if (commaJoin(node) && rendered(node) && !machineText(node)) {
        untranslated(node, `${node.getText(sourceFile)} shows a list joined by hand; write words with formatList, or mark identifiers translate="no"`);
      } else if (ts.isJsxAttribute(node) && node.initializer && shownAttribute(node) && !machineText(node)) {
        const value = ts.isJsxExpression(node.initializer) ? node.initializer.expression : node.initializer;
        const site = shownSite(node);
        const name = node.name.getText(sourceFile);
        const tag = node.parent.parent.tagName.getText(sourceFile);
        for (const { text, quoted } of shownStrings(value)) {
          if (!shownWords(text)) continue;
          if (site === node) untranslated(node, `${name}=${quoted} is English a person reads or hears; give it t(), or mark text that is not words translate="no"`);
          else untranslated(node, `${name}=${quoted} goes to <${tag}>, which shows ${name} (${where(site)}); give it t(), or mark where ${tag} shows it translate="no"`);
        }
      }
      if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && !translateNo(node) && !machineText(node)) {
        for (const english of registryEnglishShown(node)) untranslated(node, `<${node.tagName.getText(sourceFile)}> shows Flag's English ${english}`);
      }
      if ((ts.isCallExpression(node) || ts.isNewExpression(node)) && ts.isPropertyAccessExpression(node.expression)) {
        const { name, expression } = node.expression;
        const formats = (ts.isCallExpression(node) && TO_LOCALE.test(name.text)) ||
          (INTL_FORMATTER.test(name.text) && expression.getText(sourceFile) === "Intl");
        const locale = node.arguments?.[0];
        if (formats && !interfaceLocale(locale)) {
          const marker = machineFormatMarker(node);
          const call = node.getText(sourceFile).split("\n")[0];
          if (marker >= 0) usedMarkers.add(marker);
          else if (localeParameter(locale)) untranslated(node, `${call} formats in the locale parameter "${localeParameter(locale)}", which this check does not follow to its callers; give it getLanguage() as its default`);
          else untranslated(node, `${call} formats without the interface language (the browser's, or a fixed one); name getLanguage(), or mark a value code reads back and never shows with // machine-format: <reason>`);
        }
      }
      if (commaJoin(node) && allButLast(node.expression.expression)) {
        untranslated(node, `${node.getText(sourceFile)} glues a list by hand; use formatList (lib/i18n) or richList (lib/i18n/rich)`);
      }
    }
    if (!registry && (ts.isTemplateExpression(node) || ts.isJsxElement(node) || ts.isJsxFragment(node) || plusChain(node)) && !machineText(node) &&
      !consoleText(node) &&
      !(ts.isJsxElement(node) && (MACHINE_TEXT_TAGS.has(node.openingElement.tagName.getText(sourceFile)) || translateNo(node.openingElement)))) {
      for (const { text, at } of gluedQuotes(node)) {
        if (literalQuoteMarker(at)) continue;
        untranslated(at, `${text} glues quote marks around a value in code, so Spanish and Portuguese pages show English quotes; quote it with quoted() (lib/i18n), write the quotes into the whole message, or mark code quoting with // literal-quote: <reason>`);
      }
    }
    if (!registry && (ts.isJsxElement(node) || ts.isJsxFragment(node))) {
      const shown = node.children.filter(words);
      const pieces = shown.filter((c) => ts.isJsxExpression(c) && !!c.expression && messagesIn(c.expression).length > 0 && !separatorLabel(c));
      if (pieces.length >= 2 && shown.some((c) => !pieces.includes(c) && !separatorLabel(c))) {
        const tag = ts.isJsxElement(node) ? `<${node.openingElement.tagName.getText(sourceFile)}>` : "<>";
        pieceFinding(node, `${tag} builds a sentence from ${pieces.length} messages and the text, values or elements between them, which Spanish and Portuguese cannot reorder or make agree; ${WRITE_WHOLE}`);
      }
    }
    if (!registry && messageCall(node)) {
      const template = carried(node).parent && ts.isTemplateSpan(carried(node).parent) ? carried(node).parent.parent : null;
      const rich = /^rich(?:Count)?$/.test(node.expression.getText(sourceFile));
      for (const source of new Set(messageArgs(node).flatMap((arg) => literals(arg)))) {
        if (!rich && /\{\d+:[^{}]*\}/.test(source)) {
          untranslated(node, `${JSON.stringify(source)} has a wrap slot ({0:…}), which only rich() fills; t() would show it as it is`);
          break;
        }
        const shape = pieceShape(source);
        const glue = shape && !shape.always ? gluedTo(node, shape.side) : null;
        if (shape && (shape.always || glue)) {
          pieceFinding(node, `${JSON.stringify(source)} ${shape.why}${shape.always ? "" : ` and is glued to other words here (${glue})`}: it is a piece of a sentence, which Spanish and Portuguese cannot reorder or make agree; ${WRITE_WHOLE}`);
          break;
        }
        if (template && templateWords(template)) {
          pieceFinding(node, `${JSON.stringify(source)} is glued into ${template.getText(sourceFile).split("\n")[0]}, whose own words or punctuation Spanish and Portuguese cannot reorder; ${WRITE_WHOLE}`);
          break;
        }
        const value = /^\s*\p{Ll}/u.test(source) ? valueBefore(node) : null;
        if (value) {
          pieceFinding(node, `${JSON.stringify(source)} starts in lowercase right after {${value.getText(sourceFile)}} in its element: it is a piece of a sentence, which Spanish and Portuguese cannot reorder or make agree; ${WRITE_WHOLE}`);
          break;
        }
      }
    }
    // The check knows a count's call by its name, so outside lib/i18n the
    // helpers are imported and called by their own names: countForm not at
    // all, tCount and richCount neither renamed nor through a namespace.
    if (!path.relative(root, file).split(path.sep).join("/").startsWith("src/app/lib/i18n/")) {
      const COUNT_FORM = "countForm() hides a count's two messages from this check; call tCount (lib/i18n) or richCount (lib/i18n/rich) with both messages";
      const helper = (name) => (name === "richCount" ? "lib/i18n/rich" : "lib/i18n");
      if (ts.isImportSpecifier(node)) {
        const imported = (node.propertyName ?? node.name).text;
        if (imported === "countForm") untranslated(node, `imports countForm: ${COUNT_FORM}`);
        else if (COUNT_CALL.test(imported) && node.name.text !== imported) {
          untranslated(node, `imports ${imported} as ${node.name.text}; this check reads a count's two messages only in a call named ${imported}, so import it by that name from ${helper(imported)}`);
        }
      }
      if (ts.isCallExpression(node)) {
        const callee = node.expression;
        const name = ts.isIdentifier(callee) ? callee.text : ts.isPropertyAccessExpression(callee) ? callee.name.text : "";
        if (name === "countForm") untranslated(node, COUNT_FORM);
        else if (COUNT_CALL.test(name) && !ts.isIdentifier(callee)) {
          untranslated(node, `${callee.getText(sourceFile)}() is not read by this check, which knows a count's call by its name; import ${name} by name from ${helper(name)} and call ${name}(…)`);
        }
      }
    }
    if (ts.isCallExpression(node) && /^(?:t|tr|rich|bundleText|tCount|richCount)$/.test(node.expression.getText(sourceFile))) {
      // A message whose translations keep straight quotes around a value
      // (quoteEntries) passes only under a literal-quote marker.
      const quotedSources = messageArgs(node).flatMap((arg) => literals(arg));
      if (quotedSources.some((source) => catalogs.some(([, catalog]) => typeof catalog[source] === "string" && PLACEHOLDER_IN_STRAIGHT_QUOTES.test(catalog[source]))) &&
        literalQuoteMarker(node)) {
        for (const source of quotedSources) literalQuoted.add(source);
      }
      const count = countCall(node);
      const values = messageValues(node);
      const neverOne = () => {
        const marker = markerAbove(node, NEVER_ONE);
        if (marker >= 0) usedNeverOne.add(marker);
        return marker >= 0;
      };
      if (count) {
        const [n, one, other] = node.arguments;
        const nTerms = countTerms(n);
        const showsN = (value) => !!value && [...countTerms(value)].some((term) => nTerms.has(term));
        if (!one || !other || !ts.isStringLiteralLike(one) || !ts.isStringLiteralLike(other)) {
          untranslated(node, `${node.expression.getText(sourceFile)} takes its one-form and its other-form as string literals, which this check reads; write both messages at the call`);
        } else {
          for (const noun of countedNouns(other.text)) {
            const value = values[noun.index];
            if (notCount(value) || showsN(value) || neverOne()) continue;
            untranslated(node, `${JSON.stringify(other.text)} puts a count before "${noun.text}", but {${noun.index}} is not ${node.expression.getText(sourceFile)}'s n (${n.getText(sourceFile)}); give that count a tCount of its own, or mark a count that is never 1 there with // never-one: <reason>`);
            break;
          }
          // The one-form: a message of its own, which never shows n before
          // a plural noun, and fills only placeholders the other-form has.
          const extra = [...one.text.matchAll(/\{(\d+)(?::[^{}]*)?\}/g)].map((m) => m[1]).find((index) => !new RegExp(`\\{${index}(?::[^{}]*)?\\}`).test(other.text));
          let mismatch = one.text === other.text ? `${JSON.stringify(one.text)} is both the one-form and the other-form; write the one-form for a count of 1 ("1 …")` : null;
          for (const noun of mismatch ? [] : countedNouns(one.text)) {
            const value = values[noun.index];
            if (notCount(value)) continue;
            if (showsN(value)) mismatch = `${JSON.stringify(one.text)} is the one-form for a count of 1 yet still says "${noun.text}"; write the one-form with 1 ("1 …")`;
            else if (!neverOne()) mismatch = `${JSON.stringify(one.text)} puts a count before "${noun.text}", but {${noun.index}} is not ${node.expression.getText(sourceFile)}'s n (${n.getText(sourceFile)}); give that count a tCount of its own, or mark a count that is never 1 there with // never-one: <reason>`;
            if (mismatch) break;
          }
          if (!mismatch && extra !== undefined) {
            mismatch = `the one-form ${JSON.stringify(one.text)} fills {${extra}}, which the other-form ${JSON.stringify(other.text)} does not have; both forms take the same values, so number the one-form's placeholders as the other-form does`;
          }
          // A one-form's translation that still makes a word agree with
          // more than one after n ("{0} B usados" for "1 B used").
          for (const amount of mismatch ? [] : agreeingAmounts(one.text, true)) {
            if (amount.index !== null && !showsN(values[amount.index])) continue;
            const where = amount.index === null ? "1" : `{${amount.index}}`;
            mismatch = `the one-form ${JSON.stringify(one.text)} is for an amount of 1, but its ${amount.language} ${JSON.stringify(amount.value)} says "${amount.word}" after ${where}; write the singular`;
            break;
          }
          if (mismatch) untranslated(node, mismatch);
          for (const amount of agreeingAmounts(other.text)) {
            const value = values[amount.index];
            if (notCount(value) || showsN(value) || neverOne()) continue;
            untranslated(node, `${JSON.stringify(other.text)} is ${amount.language} ${JSON.stringify(amount.value)}, whose "${amount.word}" agrees with {${amount.index}}, but {${amount.index}} is not ${node.expression.getText(sourceFile)}'s n (${n.getText(sourceFile)}); give that amount a tCount of its own, or mark an amount that is never 1 there with // never-one: <reason>`);
            break;
          }
        }
      } else {
        for (const source of new Set(literals(node.arguments[0]))) {
          for (const noun of countedNouns(source)) {
            if (notCount(values[noun.index]) || neverOne()) continue;
            untranslated(node, `${JSON.stringify(source)} puts a count before "${noun.text}" for every count, so Spanish and Portuguese cannot make its words agree with 1; write it with its one-form, tCount(n, "1 …", "{0} …") (lib/i18n; richCount for elements), or mark a count that is never 1 with // never-one: <reason>`);
            break;
          }
          for (const amount of agreeingAmounts(source)) {
            if (notCount(values[amount.index]) || neverOne()) continue;
            untranslated(node, `${JSON.stringify(source)} is ${amount.language} ${JSON.stringify(amount.value)}, whose "${amount.word}" agrees with the amount at {${amount.index}} in the plural for every amount, so it reads wrong at 1; write it with its one-form, tCount(n, "1 …", "{0} …") (lib/i18n; richCount for elements), with n the amount in its smallest unit (bytes, tokens), or mark an amount that is never 1 with // never-one: <reason>`);
            break;
          }
        }
      }
      for (const source of new Set(messageArgs(node).flatMap((arg) => literals(arg)))) {
        values.forEach((value, index) => {
          if (!countLabel(value)) return;
          for (const m of source.matchAll(new RegExp(`\\{${index}\\}`, "g"))) {
            const before = source.slice(0, m.index);
            const after = source.slice(m.index + m[0].length);
            if (!LABEL_BEFORE.test(before) || !LABEL_AFTER.test(after)) {
              untranslated(node, `${JSON.stringify(source)} puts a count's label ("N things") into a sentence at {${index}}, where Spanish and Portuguese words around it cannot agree with the count; write the whole message with tCount, or keep the phrase a label between separators`);
              break;
            }
          }
        });
      }
      for (const source of messageArgs(node).flatMap((arg) => literals(arg))) {
        if (!source.trim()) continue;
        if (LIST_GLUE.test(englishText(source))) untranslated(node, `${JSON.stringify(source)} glues a list by hand; use formatList (lib/i18n) or richList (lib/i18n/rich)`);
        if (hedgesPlural(englishText(source))) {
          reportedHedges.add(source);
          untranslated(node, `${JSON.stringify(source)} hedges a plural; write the message with its one-form (tCount(n, "1 …", "{0} …")), or choose it by how many things it names`);
        }
        messages.add(source);
        const pairs = source.includes(NOUN_CONTEXT) ? null : nounPairs.get(bareWord(source));
        if (pairs) {
          untranslated(node, `${JSON.stringify(source)} agrees with the thing it describes in Spanish and Portuguese, and the catalogs translate it per noun (${pairs.map((p) => JSON.stringify(p)).join(", ")}); name its noun after \\u0004: t(${JSON.stringify(`${source}${NOUN_CONTEXT}<noun>`)})`);
          continue;
        }
        const place = source.includes(NOUN_CONTEXT) || !ONE_WORD.test(source.trim()) ? null : badgePlace(node);
        const agrees = place && romanceCatalogs.map(([language, catalog]) => [language, catalog[source]])
          .find(([language, value]) => typeof value === "string" && AGREES.test(agreeingWord(value, language) ?? ""));
        if (agrees) {
          untranslated(node, `${JSON.stringify(source)} is shown alone ${place}, where it describes a thing it does not name, and ${agrees[0]} ${JSON.stringify(agrees[1])} agrees with one thing; name the thing after \\u0004: t(${JSON.stringify(`${source}${NOUN_CONTEXT}<noun>`)})`);
        }
        for (const [language, catalog] of catalogs) if (!Object.hasOwn(catalog, source)) {
          const line = sourceFile.getLineAndCharacterOfPosition(node.getStart()).line + 1;
          failures.push(`${path.relative(root, file)}:${line}: ${language} missing ${JSON.stringify(source)}`);
        }
      }
    }
    ts.forEachChild(node, visit);
  }
  visit(sourceFile);
  lines.forEach((text, line) => {
    if (MACHINE_FORMAT.test(text) && !usedMarkers.has(line)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // machine-format: marker with no formatter under it that names another locale; remove it`);
    }
    if (WHOLE_MESSAGE_ANY.test(text) && !WHOLE_MESSAGE.test(text)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // whole-message: marker without its reason; say in a few words why the message is whole there`);
    } else if (WHOLE_MESSAGE.test(text) && !usedWholeMessage.has(line)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // whole-message: marker with no message or element under it that the check would refuse as a piece of a sentence; remove it`);
    }
    if (LITERAL_QUOTE_ANY.test(text) && !LITERAL_QUOTE.test(text)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // literal-quote: marker without its reason; say in a few words what reads the quoted value as it is`);
    } else if (LITERAL_QUOTE.test(text) && !usedLiteralQuote.has(line)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // literal-quote: marker with no quoted value under it that the check would refuse; remove it`);
    }
    if (NEVER_ONE.test(text) && !usedNeverOne.has(line)) {
      failures.push(`${path.relative(root, file)}:${line + 1}: a // never-one: marker with no message under it that puts a count before a plural noun; remove it`);
    }
  });
}
hedgedEntries();
serverAmounts();
quoteEntries();
// The Portuguese catalog is Brazilian Portuguese (#2463), but European
// words outlived the move in places (FU-86). Each pattern below matches only
// as a whole word and only European Portuguese writes it, so the check
// refuses it in pt.json. "equipa" is refused even as the verb "equipar"
// (it equips), which the catalog does not use; "-ámos" is the European
// spelling of a past tense ("acabámos"). "estar a" with an infinitive, in
// any form of "estar", is the European progressive; "está a par" (is
// aware), and "está a seguir" at the end of a sentence or clause (comes
// next), are Brazilian too, so they pass. A word both variants use
// with a sense of their own ("guardar", "ligação", "introduzir", "falhado")
// is not listed: the check cannot tell its senses apart. public/sw.js's
// Portuguese push prefixes are pinned in serviceWorkerPush.test.ts, and
// internal/webui's TestServerFallbackMatchesCatalog holds the server's
// fallback strings to pt.json (and to every other catalog).
const EUROPEAN_PORTUGUESE = [
  [/ficheiros?/, "arquivo"],
  [/ecrãs?/, "tela"],
  [/utilizador(?:a|es|as)?/, "usuário"],
  [/equipas?/, "equipe"],
  [/registos?/, "registro"],
  [/palavras?-passe/, "senha"],
  [/telemóve(?:l|is)/, "celular"],
  [/folhas? de cálculo/, "planilha"],
  [/multimédia/, "multimídia"],
  [/planeamentos?/, "planejamento"],
  [/contentor(?:es)?/, "contêiner"],
  [/subti(?:l|s|lmente|leza)/, "sutil"],
  [/\p{L}+ámos/, "-amos (acabamos)"],
  [/(?:estar|estou|estás|está|estamos|estão|estava|estavas|estávamos|estavam|estive|estiveste|esteve|estivemos|estiveram|estivera|estiveras|estivéramos|estarei|estarás|estará|estaremos|estarão|estaria|estarias|estaríamos|estariam|esteja|estejas|estejamos|estejam|estivesse|estivesses|estivéssemos|estivessem|estiver|estiveres|estivermos|estiverem|estando) a (?!par(?![\p{L}\p{N}])|seguir\s*(?:[.,;:!?…)\]»”"]|$))\p{L}+(?:ar|er|ir)/, "the gerund (está usando)"],
].map(([word, brazilian]) => [new RegExp(`(?<![\\p{L}\\p{N}])(?:${word.source})(?![\\p{L}\\p{N}])`, "iu"), brazilian]);
function europeanPortuguese() {
  for (const [source, value] of Object.entries(catalogs.find(([language]) => language === "pt")?.[1] ?? {})) {
    if (typeof value !== "string") continue;
    for (const [word, brazilian] of EUROPEAN_PORTUGUESE) {
      const found = word.exec(value);
      if (found) failures.push(`pt: ${JSON.stringify(source)} is ${JSON.stringify(value)}: "${found[0]}" is European Portuguese, and the Portuguese catalog is Brazilian; write ${brazilian}`);
    }
  }
}
europeanPortuguese();
if (failures.length) {
  process.stderr.write([...new Set(failures)].join("\n") + "\n");
  process.exitCode = 1;
} else {
  process.stdout.write(`Localization: ${messages.size} source messages and ${keys.size} catalog entries checked for ${catalogLanguages.join("/")}.\n`);
}
