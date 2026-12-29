// Messages this tab sent that the server never stored. Such a prompt, with the
// failed reply under it, exists only in this tab, so a reload of the chat in
// the background carries it over (carryUnsent) instead of dropping what the
// person wrote, and it keeps its Retry and Edit wherever later turns leave it.

import { isStoredCopyOf } from "./genui/model";
import { isAssistantReply, isResendablePrompt, turnOpeningIndex, type Message } from "./history";

/** What the server says became of a send (useTurnStream's submissionLanded). */
export type SendOutcome = "queued" | "yes" | "no" | "unknown";

const gaveUp = (m: Message): boolean =>
  m.state === "done" && m.dbId === undefined && Boolean(m.failed || m.cancelled || m.modelRequired);

/**
 * Where the unsent prompt at idx ends (its replies included), or -1 when the
 * message there is not one: a prompt this tab sent, with no stored row, whose
 * reply has given up. A send still in progress, or being recovered, is not.
 */
export function unsentEnd(messages: readonly Message[], idx: number): number {
  const m = messages[idx];
  if (!m || m.role !== "user" || m.sentAs === undefined || m.dbId !== undefined || m.steered) return -1;
  let end = idx + 1;
  while (end < messages.length && messages[end].role !== "user" && gaveUp(messages[end])) end++;
  return end > idx + 1 ? end : -1;
}

/** The reply's id → its prompt's id, for every unsent message. */
export function unsentPrompts(messages: readonly Message[]): Map<number, number> {
  const out = new Map<number, number>();
  messages.forEach((m, i) => {
    for (let j = i + 1; j < unsentEnd(messages, i); j++) out.set(messages[j].id, m.id);
  });
  return out;
}

/** The input_ids to ask the server about before a reload is applied. */
export function unsentInputIds(messages: readonly Message[]): string[] {
  return messages.flatMap((m, i) => (m.sentAs && unsentEnd(messages, i) > 0 ? [m.sentAs] : []));
}

/**
 * carryUnsent puts the unsent messages of `before` into `loaded`, the server's
 * copy of the chat. One the server did take (its response was lost) is left
 * out: `loaded` has it, or the queue does. `outcomes` holds the server's word
 * for that, by input_id. Where it has none (the first message of a chat is
 * sent without an id, or the server could not be asked), a prompt of the
 * viewer's with the same text that was not on screen yet is taken for it.
 *
 * Each goes before the stored prompt it was above, or to the end; but above a
 * prompt still waiting for its reply, which must stay last because the reply
 * is streamed in under it.
 */
export function carryUnsent(
  before: readonly Message[],
  loaded: Message[],
  outcomes: ReadonlyMap<string, SendOutcome>,
  viewerEmail: string | undefined,
): Message[] {
  if (!before.some((_, i) => unsentEnd(before, i) > 0)) return loaded;
  const stored = new Map<number, Message>();
  for (const m of loaded) if (m.role === "user" && m.dbId !== undefined) stored.set(m.dbId, m);
  const unseen = new Set(stored.values());
  for (const m of before) {
    const shown = m.dbId === undefined ? undefined : stored.get(m.dbId);
    if (shown) unseen.delete(shown);
  }
  const storedCopy = (m: Message): Message | undefined => {
    for (const c of unseen) {
      if (!isResendablePrompt(c, viewerEmail)) continue;
      if (c.content.trim() === m.content.trim() || isStoredCopyOf(c.content, m.content)) {
        unseen.delete(c);
        return c;
      }
    }
    return undefined;
  };
  // In the order sent, so that two sends of one text take their copies in it.
  const placeOf = before.map((m, i): Message | "carry" | undefined => {
    if (m.role !== "user") return undefined;
    if (m.dbId !== undefined) return stored.get(m.dbId);
    if (unsentEnd(before, i) < 0) return undefined;
    const outcome = outcomes.get(m.sentAs ?? "") ?? "unknown";
    if (outcome === "no") return "carry";
    return storedCopy(m) ?? (outcome === "unknown" ? "carry" : undefined);
  });

  const ahead = new Map<Message | undefined, Message[]>();
  let next = waitingPrompt(loaded);
  for (let i = before.length - 1; i >= 0; i--) {
    const place = placeOf[i];
    if (place === "carry") {
      ahead.set(next, [...before.slice(i, unsentEnd(before, i)), ...(ahead.get(next) ?? [])]);
    } else if (place) {
      next = place;
    }
  }
  if (ahead.size === 0) return loaded;
  return [...loaded.flatMap((m) => [...(ahead.get(m) ?? []), m]), ...(ahead.get(undefined) ?? [])];
}

// The prompt at the end of the transcript whose turn has no reply yet.
function waitingPrompt(messages: readonly Message[]): Message | undefined {
  let last = messages.length - 1;
  while (last >= 0 && messages[last].role !== "user") {
    if (isAssistantReply(messages[last]) && !messages[last].cardHolder) return undefined;
    last--;
  }
  if (last >= 0 && messages[last].steered) last = turnOpeningIndex(messages, last);
  return messages[last];
}
