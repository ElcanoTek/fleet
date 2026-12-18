import { Fragment, isValidElement, type ReactNode } from "react";
import { countForm, formatListParts, t } from "./index";

/** An element a message puts around words of its own: `{0:every}` in
 * "…reads them in {0:every} chat…" calls the value with "every", or with the
 * words a translation puts there ("…los lee en {0:todos} los chats…"). So a
 * sentence that emphasises or links some of its words stays one message, and
 * the language chooses which of its words the element holds. */
export type RichWrap = (words: string) => ReactNode;

/** A component whose element is a compact inline box (a name chip) sets
 * `keepsPunctuation = true`: where a translation puts closing punctuation
 * right after it ("Stop sharing with {0}?", "{1}, so…"), rich() holds the
 * two in one no-wrap span, so a "?" or "," never starts a line of its own.
 * A browser may break after an inline box otherwise (WebKit does). Only
 * such boxes opt in: a long name in <strong> must still wrap. */
export type KeepsPunctuation = { keepsPunctuation?: boolean };

const CLOSING_PUNCTUATION = /^[,.;:!?…)\]»”’]+/u;

/** A complete translated sentence may reorder links and emphasized words.
 * Slots are React nodes, never HTML. User text is rendered once and escaped by
 * React, so braces or markup in a value cannot create another interpolation. */
export function rich(source: string, ...values: readonly (ReactNode | RichWrap)[]): ReactNode {
  const parts = t(source).split(/(\{\d+(?::[^{}]*)?\})/g);
  const nodes: ReactNode[] = [];
  for (let index = 0; index < parts.length; index++) {
    const part = parts[index];
    const slot = /^\{(\d+)(?::([^{}]*))?\}$/.exec(part);
    const given = slot && Number(slot[1]) < values.length ? values[Number(slot[1])] : undefined;
    let value: ReactNode = part;
    if (slot && slot[2] !== undefined) value = typeof given === "function" ? given(slot[2]) : slot[2];
    else if (slot && Number(slot[1]) < values.length) value = typeof given === "function" ? null : given;
    const closing = index + 1 < parts.length ? CLOSING_PUNCTUATION.exec(parts[index + 1])?.[0] : undefined;
    if (slot && closing && isValidElement(value) && (value.type as KeepsPunctuation).keepsPunctuation) {
      value = <span className="whitespace-nowrap">{value}{closing}</span>;
      parts[index + 1] = parts[index + 1].slice(closing.length);
    }
    nodes.push(<Fragment key={index}>{value}</Fragment>);
  }
  return nodes;
}

/** tCount (lib/i18n) for a message whose values are elements: the one-form
 * for a count of 1, the other-form for every other count, both filled with
 * `values` as rich() fills them (`{0}` is n when none are given). */
export function richCount(n: number, one: string, other: string, ...values: readonly (ReactNode | RichWrap)[]): ReactNode {
  return rich(countForm(n, one, other), ...(values.length ? values : [n]));
}

/** A list of React nodes, written as formatList writes a list of words:
 * the interface language's own commas and "and" between them. */
export function richList(items: readonly ReactNode[], type: Intl.ListFormatType = "conjunction"): ReactNode {
  return formatListParts(items.length, type).map((part, index) => (
    <Fragment key={index}>{part.type === "element" ? items[Number(part.value)] : part.value}</Fragment>
  ));
}
