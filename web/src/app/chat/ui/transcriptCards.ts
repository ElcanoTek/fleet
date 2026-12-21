import type { Approval, MemoryProposal, Message } from "./history";

// One card per approval, and one per memory proposal, wherever the transcript
// got them from.
//
// A reload in the middle of a turn reads the turn's cards from the
// conversation before the turn's tool calls are in its history, so each card
// lands on the message before (historyWindow's fallback for a card whose call
// it cannot find). The stream then replays the turn from its first event, and
// that replay announces the same cards again, on the turn's own reply. Every
// event after the announcement names its card by id. So the announcement moves
// the copy already on screen to the reply rather than adding a second one
// (placeApproval, placeMemoryProposal), and every later event updates the
// card wherever it is (patchApproval). Before, the second copy took the live
// updates while the first kept saying what the reload read, such as "running"
// next to "ran", or a pending card a click could no longer answer.

type Keyed = { id: string };

// place puts `incoming` on the message assistantId, as the only card with its
// id. A copy already in the transcript moves there as it is: the announcement
// is the card's first event, so a copy that exists was read from the server
// after it (the conversation's cards are the same payloads, complete), or is
// the same announcement replayed, and it is at least as new. A card the reload
// read as settled stays settled until the replay's own later events reach it.
function place<T extends Keyed>(
  messages: Message[],
  assistantId: number,
  incoming: T,
  read: (m: Message) => T[] | undefined,
  write: (m: Message, items: T[]) => Message,
): Message[] {
  let existing: T | undefined;
  const without = messages.map((m) => {
    const items = read(m);
    if (m.id === assistantId || !items?.some((c) => c.id === incoming.id)) return m;
    existing ??= items.find((c) => c.id === incoming.id);
    return write(m, items.filter((c) => c.id !== incoming.id));
  });
  return without.map((m) => {
    if (m.id !== assistantId) return m;
    const items = read(m) ?? [];
    const here = items.findIndex((c) => c.id === incoming.id);
    const card = (here >= 0 ? items[here] : existing) ?? incoming;
    return write(m, here >= 0 ? items.map((c, i) => (i === here ? card : c)) : [...items, card]);
  });
}

export function placeApproval(messages: Message[], assistantId: number, incoming: Approval): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.approvals,
    (m, approvals) => ({ ...m, approvals }),
  );
}

export function placeMemoryProposal(messages: Message[], assistantId: number, incoming: MemoryProposal): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.memoryProposals,
    (m, memoryProposals) => ({ ...m, memoryProposals }),
  );
}

// patchApproval applies update to the card approvalId on every message that
// has it. A transcript it leaves as it was is returned as it was.
export function patchApproval(
  messages: Message[],
  approvalId: string,
  update: (a: Approval) => Approval,
): Message[] {
  let changed = false;
  const out = messages.map((m) => {
    const approvals = m.approvals;
    if (!approvals?.some((a) => a.id === approvalId)) return m;
    const next = approvals.map((a) => (a.id === approvalId ? update(a) : a));
    if (next.every((a, i) => a === approvals[i])) return m;
    changed = true;
    return { ...m, approvals: next };
  });
  return changed ? out : messages;
}
