// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT
// TypeScript 5 is the existing generator workspace's dev-only dependency.
// TypeScript 7's CLI does not expose the compiler API.
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");
const ts = createRequire(path.join(__dirname, "openapi-typescript/package.json"))("typescript");
// The tree checked is web/, or the root given (the checker's own fixture test).
const root = path.resolve(process.argv[2] ?? path.join(__dirname, ".."));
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
