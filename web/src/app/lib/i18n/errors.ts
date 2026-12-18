import messages from "./backend-messages.json";
import displayMessages from "./server-display-messages.json";
import { getLanguage, translate, type Language } from "./index";

function prepare(catalog: typeof messages) {
  return {
    exact: new Set(catalog.exact),
    // A Go error wraps by prefixing its context ("apply %s: %w"), so the
    // template with the longest fixed start is the outermost one; a template
    // that starts with a value ("%s is required") would otherwise match a
    // wrapped message by its innermost words. Ties go to the most fixed text.
    formatted: catalog.formatted
      .map(({ message, fields }) => ({ message, fields, parts: message.split(/\{\d+\}/g) }))
      .sort((a, b) => b.parts[0].length - a.parts[0].length || b.parts.join("").length - a.parts.join("").length),
  };
}
const errors = prepare(messages);
const display = prepare(displayMessages);

// Only templates extracted from Fleet's HTTP error surfaces are recognized.
// Matching uses bounded string scans; the only regexes run over a captured
// value check its shape (digits, a quoted string, one token) in linear time.
// Captures are interpolated once. A capture of %v or %w (where Go puts a
// wrapped error, "invalid setting value: %w") is itself translated when it is
// a known message, so a refusal built from two of them reads in one
// language; anything else in it (a name, a filename, a tool's error, an ID, a
// %s or %q value) stays literal, though a plain %q value takes the language's
// quote marks (requote). Surrounding whitespace is ignored: Go's http.Error
// ends every body with a newline.
export function localizeError(source: string, language: Language = getLanguage()): string {
  return localizeKnownMessage(source, language, errors, MAX_NESTING);
}

/** Only use for owned doctor/forecast fields, the usage and adoption reports'
 * notes and the host-statistics warnings, never user text or tool errors.
 * Its captures hold machine values (a podman error, a path), so they are
 * never translated; a plain %q value only takes the language's quote marks. */
export function localizeServerMessage(source: string, language: Language = getLanguage()): string {
  return localizeKnownMessage(source, language, display, 1);
}

/** A connection test's detail (Settings → Admin → Providers, and the
 * guardrail test in Features): a display message the server owns, or, where
 * the test stopped on a refusal the HTTP inventory holds (a provider row's
 * region or base_url, the detector's own errors), that error. Anything else
 * (a library's error inside "endpoint unreachable: …", the detector's
 * reason) stays as sent. */
export function localizeProbeDetail(source: string, language: Language = getLanguage()): string {
  const display = localizeServerMessage(source, language);
  return display !== source ? display : localizeError(source, language);
}

// A wrapped error is a few levels deep: "apply guardrail_mode: guardrail
// mode block requires guardrail_url: guardrail detector URL is required" is
// three, a sidebar layout item's refusal four.
const MAX_NESTING = 5;
const NESTED_FIELD = /^%[vw]$/;
const SINGLE_TOKEN = /^\S+$/;
// What Go's %q prints: a quoted string (inner quotes escaped), a quoted
// rune, a backquoted string (%#q), or a list of them ([]string).
const QUOTED = /^(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|`[^`]*`|\[[\s\S]*\])$/;

// Go's %q quotes a value as Go code does ("big.mov"). In a Spanish or
// Portuguese sentence that value is a name a person reads, which those
// languages quote «big.mov»: the server's 413 for a file over the upload
// limit read "big.mov" where the browser's own check for the same file read
// «big.mov» (QA #2102). So a %q capture that is one plain quoted string is
// quoted again in the interface language's marks. One with an escape (\",
// \n, \u00a0) keeps Go's form, whose escapes show what the string holds, and
// so do a rune ('x'), a backquoted string (%#q) and a list; so does a value
// that holds « or » itself, which would read ««x»», and one the template
// writes as key=value (kind="remote"), which is code.
const PLAIN_QUOTED = /^"[^"\\«»]*"$/;
function requote(field: string, value: string, language: Language, before: string): string {
  return field === "%q" && !before.endsWith("=") && PLAIN_QUOTED.test(value)
    ? translate(language, "“{0}”", [value.slice(1, -1)])
    : value;
}

// fits is whether value can be what Go printed for field: digits for %d,
// and for %q one quoted string, so it cannot swallow the words of a template
// that wraps this one ("…model %q" inside "%w; choose …").
function fits(field: string, value: string): boolean {
  if (/d$/.test(field)) return /^-?\d+$/.test(value);
  if (/q$/.test(field)) return QUOTED.test(value);
  return true;
}

function localizeKnownMessage(source: string, language: Language, catalog: ReturnType<typeof prepare>, depth: number): string {
  if (language === "en" || typeof source !== "string") return source;
  const trimmed = source.trim();
  const localized = localizeTrimmed(trimmed, language, catalog, depth, false);
  return localized === trimmed ? source : localized;
}

function localizeTrimmed(
  source: string,
  language: Language,
  catalog: ReturnType<typeof prepare>,
  depth: number,
  nested: boolean,
): string {
  const { exact, formatted } = catalog;
  if (exact.has(source)) return translate(language, source);
  if (source.length > 4096) return source;
  for (const { message, parts, fields } of formatted) {
    if (!source.startsWith(parts[0])) continue;
    const values: string[] = [];
    let offset = parts[0].length;
    let matched = true;
    for (let index = 0; index < fields.length; index += 1) {
      const delimiter = parts[index + 1];
      const field = fields[index];
      let end: number;
      if (index === fields.length - 1) {
        end = source.endsWith(delimiter) ? source.length - delimiter.length : -1;
      } else {
        // A value ends at the first delimiter it fits before: a quoted value
        // may hold the delimiter itself ("Ops: daily" before ": ").
        end = delimiter ? source.indexOf(delimiter, offset) : -1;
        for (let tries = 0; end >= offset && !fits(field, source.slice(offset, end)) && tries < 32; tries += 1) {
          end = source.indexOf(delimiter, end + 1);
        }
      }
      if (end < offset || !fits(field, source.slice(offset, end))) { matched = false; break; }
      values.push(source.slice(offset, end));
      offset = end + delimiter.length;
    }
    if (!matched || offset !== source.length) continue;
    const localized = depth > 1
      ? values.map((value, index) => (NESTED_FIELD.test(fields[index]) ? localizeTrimmed(value, language, catalog, depth - 1, true) : value))
      : values;
    // Inside a wrapped error, a template that starts with a value ("%s is
    // required") would also match a tool's or a library's own text that
    // happens to end the same way ("400 Bad Request: issuer is required"),
    // and half-translate it. There it counts only when that leading value is
    // one token, such as a setting key ("%s: invalid number %q"), or is
    // itself a known message ("%w; choose a workspace model …").
    if (nested && parts[0] === "" && !SINGLE_TOKEN.test(values[0] ?? "") && localized[0] === values[0]) continue;
    return translate(language, message, localized.map((value, index) => requote(fields[index], value, language, parts[index])));
  }
  return source;
}
