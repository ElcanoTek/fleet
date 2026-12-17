// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT
// TypeScript 5 is the existing generator workspace's dev-only dependency.
// TypeScript 7's CLI does not expose the compiler API.
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");
const ts = createRequire(path.join(__dirname, "openapi-typescript/package.json"))("typescript");
const root = path.resolve(__dirname, "..");
const catalogs = ["es", "pt"].map((language) => [language, JSON.parse(fs.readFileSync(path.join(root, `src/app/lib/i18n/${language}.json`), "utf8"))]);
const failures = [];
const placeholders = (s) => [...s.matchAll(/\{[\w]+\}/g)].map((m) => m[0]).sort().join("|");
const keys = new Set(Object.keys(catalogs[0][1]));
for (const [language, catalog] of catalogs) {
  for (const source of new Set([...keys, ...Object.keys(catalog)])) {
    const value = catalog[source];
    if (typeof value !== "string" || !value.trim()) failures.push(`${language}: missing ${JSON.stringify(source)}`);
    else if (placeholders(source) !== placeholders(value)) failures.push(`${language}: changed placeholders in ${JSON.stringify(source)}`);
    if (!keys.has(source)) failures.push(`${language}: unexpected key ${JSON.stringify(source)}`);
  }
}
for (const file of ["backend-messages.json", "server-display-messages.json"]) {
  const errors = JSON.parse(fs.readFileSync(path.join(root, "src/app/lib/i18n", file), "utf8"));
  for (const source of [...errors.exact, ...errors.formatted.map((entry) => entry.message)]) {
    for (const [language, catalog] of catalogs) if (!Object.hasOwn(catalog, source)) failures.push(`${language}: missing server message ${JSON.stringify(source)}`);
  }
}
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
// identifiers (text with "_", "/" or "@") need no marker. Attribute values and
// text that arrives through a variable are not followed. Flag's registry
// copies (src/components/ui) are left to upstream and not edited here.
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
// exported finds the exported const an import names in another source file
// of this program (imports are not resolved: the program is built with
// noResolve, so "@/…" and relative paths are followed here).
function exported(specifier) {
  const from = specifier.parent.parent.parent.moduleSpecifier.text;
  const base = from.startsWith("@/") ? path.join(root, "src", from.slice(2))
    : from.startsWith(".") ? path.resolve(path.dirname(specifier.getSourceFile().fileName), from) : null;
  if (!base) return [];
  const name = (specifier.propertyName ?? specifier.name).text;
  for (const candidate of [base, `${base}.ts`, `${base}.tsx`, path.join(base, "index.ts"), path.join(base, "index.tsx")]) {
    const target = program.getSourceFile(candidate);
    if (!target) continue;
    return target.statements.filter((st) => ts.isVariableStatement(st) && st.modifiers?.some((m) => m.kind === ts.SyntaxKind.ExportKeyword))
      .flatMap((st) => st.declarationList.declarations.filter((d) => ts.isIdentifier(d.name) && d.name.text === name));
  }
  return [];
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
for (const file of files) {
  const sourceFile = program.getSourceFile(file);
  const registry = path.relative(root, file).split(path.sep).join("/").startsWith("src/components/ui/");
  const machineText = (node) => {
    for (let p = node.parent; p; p = p.parent) {
      if (ts.isJsxElement(p) && (MACHINE_TEXT_TAGS.has(p.openingElement.tagName.getText(sourceFile)) || translateNo(p.openingElement))) return true;
    }
    return false;
  };
  const untranslated = (node, what) => {
    const line = sourceFile.getLineAndCharacterOfPosition(node.getStart()).line + 1;
    failures.push(`${path.relative(root, file)}:${line}: ${what}`);
  };
  // machineFormatMarker is the line (0-based) of the "// machine-format:"
  // comment on a formatter's line or in the comment lines just above it, or -1.
  const lines = sourceFile.text.split("\n");
  const usedMarkers = new Set();
  const machineFormatMarker = (node) => {
    let line = sourceFile.getLineAndCharacterOfPosition(node.getStart()).line;
    if (MACHINE_FORMAT.test(lines[line])) return line;
    while (--line >= 0 && /^\s*\/\//.test(lines[line])) if (MACHINE_FORMAT.test(lines[line])) return line;
    return -1;
  };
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
    if (ts.isCallExpression(node) && /^(?:t|tr|rich|bundleText)$/.test(node.expression.getText(sourceFile))) {
      for (const source of literals(node.arguments[0])) {
        if (!source.trim()) continue;
        if (LIST_GLUE.test(source)) untranslated(node, `${JSON.stringify(source)} glues a list by hand; use formatList (lib/i18n) or richList (lib/i18n/rich)`);
        messages.add(source);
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
  });
}
if (failures.length) {
  process.stderr.write([...new Set(failures)].join("\n") + "\n");
  process.exitCode = 1;
} else {
  process.stdout.write(`Localization: ${messages.size} source messages and ${keys.size} catalog entries checked for es/pt.\n`);
}
