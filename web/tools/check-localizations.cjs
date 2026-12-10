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
      }
    }
    if (ts.isCallExpression(node) && /^(?:t|tr|rich|bundleText)$/.test(node.expression.getText(sourceFile))) {
      for (const source of literals(node.arguments[0])) {
        if (!source.trim()) continue;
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
}
if (failures.length) {
  process.stderr.write([...new Set(failures)].join("\n") + "\n");
  process.exitCode = 1;
} else {
  process.stdout.write(`Localization: ${messages.size} source messages and ${keys.size} catalog entries checked for es/pt.\n`);
}
