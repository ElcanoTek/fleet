// jsxTags: read JSX opening tags out of a source file, for guard tests that
// check one element's props together (escapeLayers.test.ts, the cmdk check
// in useKeyboardShortcuts.test.ts). Not a parser: enough of one to find where
// a tag ends, which a regex cannot (a prop's arrow function has a ">" in it,
// and so does a class name like "[&>svg]:size-4").

export type JsxTag = { name: string; line: number; text: string };

// Skips a quoted string starting at `i` (the quote); returns the index of
// its closing quote.
function skipString(text: string, i: number): number {
  const quote = text[i];
  for (let j = i + 1; j < text.length; j++) {
    if (text[j] === "\\") j++;
    else if (text[j] === quote) return j;
  }
  return text.length;
}

/** The opening tag that starts at `start` (its "<"), up to its closing ">". */
export function openingTagAt(text: string, start: number): string {
  let depth = 0;
  for (let i = start + 1; i < text.length; i++) {
    const c = text[i];
    if (c === '"' || c === "'" || c === "`") i = skipString(text, i);
    else if (c === "{") depth++;
    else if (c === "}") depth--;
    else if (c === ">" && depth === 0) return text.slice(start, i + 1);
  }
  return text.slice(start);
}

/** Every opening tag of a capitalised element (a component) in `text`. */
export function jsxOpeningTags(text: string): JsxTag[] {
  const tags: JsxTag[] = [];
  for (const m of text.matchAll(/<([A-Z][\w.]*)(?=[\s>/])/g)) {
    const start = m.index ?? 0;
    tags.push({
      name: m[1],
      line: text.slice(0, start).split("\n").length,
      text: openingTagAt(text, start),
    });
  }
  return tags;
}

/**
 * The value of `prop` in an opening tag: what is inside its braces, or its
 * string. Null when the tag does not set it.
 */
export function propValue(tag: string, prop: string): string | null {
  const m = new RegExp(`\\s${prop}=([{"'])`).exec(tag);
  if (!m) return null;
  const open = m.index + m[0].length - 1;
  if (m[1] !== "{") return tag.slice(open + 1, skipString(tag, open));
  let depth = 0;
  for (let i = open; i < tag.length; i++) {
    const c = tag[i];
    if (c === '"' || c === "'" || c === "`") i = skipString(tag, i);
    else if (c === "{") depth++;
    else if (c === "}" && --depth === 0) return tag.slice(open + 1, i);
  }
  return tag.slice(open + 1);
}
