import { Fragment, type ReactNode } from "react";
import { formatListParts, t } from "./index";

/** An element a message puts around words of its own: `{0:every}` in
 * "…reads them in {0:every} chat…" calls the value with "every", or with the
 * words a translation puts there ("…los lee en {0:todos} los chats…"). So a
 * sentence that emphasises or links some of its words stays one message, and
 * the language chooses which of its words the element holds. */
export type RichWrap = (words: string) => ReactNode;

/** A complete translated sentence may reorder links and emphasized words.
 * Slots are React nodes, never HTML. User text is rendered once and escaped by
 * React, so braces or markup in a value cannot create another interpolation. */
export function rich(source: string, ...values: readonly (ReactNode | RichWrap)[]): ReactNode {
  return t(source).split(/(\{\d+(?::[^{}]*)?\})/g).map((part, index) => {
    const slot = /^\{(\d+)(?::([^{}]*))?\}$/.exec(part);
    const given = slot && Number(slot[1]) < values.length ? values[Number(slot[1])] : undefined;
    let value: ReactNode = part;
    if (slot && slot[2] !== undefined) value = typeof given === "function" ? given(slot[2]) : slot[2];
    else if (slot && Number(slot[1]) < values.length) value = typeof given === "function" ? null : given;
    return <Fragment key={index}>{value}</Fragment>;
  });
}

/** A list of React nodes, written as formatList writes a list of words:
 * the interface language's own commas and "and" between them. */
export function richList(items: readonly ReactNode[], type: Intl.ListFormatType = "conjunction"): ReactNode {
  return formatListParts(items.length, type).map((part, index) => (
    <Fragment key={index}>{part.type === "element" ? items[Number(part.value)] : part.value}</Fragment>
  ));
}
