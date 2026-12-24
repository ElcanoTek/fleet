import type { Approval, AutoSavedMemory, ConnectorReauth, MemoryProposal, Message } from "./history";

// One card per approval, and one per memory proposal, wherever the transcript
// got them from.
//
// A reload in the middle of a turn reads the turn's cards from the
// conversation before the turn's tool calls are in its history, so each card
// lands on the message before (historyWindow's fallback for a card whose call
// it cannot find), or, when the conversation has no reply yet, on an empty
// reply made to hold them (Message.cardHolder). The stream then replays the
// turn from its first event, and that replay announces the same cards again,
// on the turn's own reply. Every event after the announcement names its card
// by id. So the announcement moves the copy already on screen to the reply
// rather than adding a second one (placeApproval, placeMemoryProposal), and
// every later event updates the card wherever it is (patchApproval). Before,
// the second copy took the live updates while the first kept saying what the
// reload read, such as "running" next to "ran", or a pending card a click
// could no longer answer.

type Keyed = { id: string };

// place puts `incoming` on the message assistantId, as the only card with its
// id. A copy already in the transcript moves there, as `keep` says.
//
// What the copy may be: the reload read it from the server after the card's
// row was created, and the replay can have changed it before the card's
// announcement only through an older server's supersede (below). Every other
// event the client acts on names its card by id, and none names it before its
// announcement (tool.approval_card_fallback, just before it, is a diagnostic
// no client acts on). But the row is written in steps before it is announced:
// a record is inserted pending, then marked running (RecordAction,
// recordAutonomousAction), and a staged card is inserted before it is armed,
// grouped, narrowed and given its described card (stage). A reload between
// those steps reads a copy that is pending and incomplete, while the
// announcement carries the row as it was finished.
//
// So a copy still undecided (pending, not running: nobody has answered it)
// takes the announcement, merged over it so what only the copy holds (the
// call id a reload read, a decision error) stays. A copy that is decided
// (answered, settled, or running) moves as it is: it was read after the
// announcement's row was finished, or a person's answer changed it, and it is
// at least as new. A memory proposal follows the same rule.
//
// An empty reply made only to hold cards (Message.cardHolder) goes once its
// last card has moved. With no message assistantId in the transcript the
// transcript is returned as it is: the card stays where it was.
function place<T extends Keyed>(
  messages: Message[],
  assistantId: number,
  incoming: T,
  read: (m: Message) => T[] | undefined,
  write: (m: Message, items: T[]) => Message,
  keep: (existing: T, incoming: T) => T,
): Message[] {
  if (!messages.some((m) => m.id === assistantId)) return messages;
  let existing: T | undefined;
  const emptied = new Set<number>();
  const without = messages.map((m) => {
    const items = read(m);
    if (m.id === assistantId || !items?.some((c) => c.id === incoming.id)) return m;
    existing ??= items.find((c) => c.id === incoming.id);
    const left = write(m, items.filter((c) => c.id !== incoming.id));
    if (left.cardHolder && !left.content && !left.approvals?.length && !left.memoryProposals?.length) {
      emptied.add(m.id);
    }
    return left;
  });
  return without
    .filter((m) => !emptied.has(m.id))
    .map((m) => {
      if (m.id !== assistantId) return m;
      const items = read(m) ?? [];
      const here = items.findIndex((c) => c.id === incoming.id);
      const found = here >= 0 ? items[here] : existing;
      const card = found ? keep(found, incoming) : incoming;
      return write(m, here >= 0 ? items.map((c, i) => (i === here ? card : c)) : [...items, card]);
    });
}

// placeApproval places an announced approval card (place). A copy that an
// older server's supersede cancelled by tool (Approval.beforeToolSupersede)
// is first put back as it was: its announcement comes after that supersede,
// so the supersede came before the card existed and did not reject it.
// Keeping the cancelled copy would hide a card the server still holds
// pending. Then an undecided copy takes the announcement, and a decided one
// moves as it is.
export function placeApproval(messages: Message[], assistantId: number, incoming: Approval): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.approvals,
    (m, approvals) => ({ ...m, approvals }),
    (existing, announced) => {
      const copy = existing.beforeToolSupersede ?? existing;
      return copy.status === "pending" && !copy.executing ? { ...copy, ...announced } : copy;
    },
  );
}

export function placeMemoryProposal(messages: Message[], assistantId: number, incoming: MemoryProposal): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.memoryProposals,
    (m, memoryProposals) => ({ ...m, memoryProposals }),
    (existing, announced) => (existing.status === "pending" ? { ...existing, ...announced } : existing),
  );
}

// placeAutoSavedMemory notes a memory saved without a click on the reply it
// followed. A replay of the event keeps what the user already did with it.
export function placeAutoSavedMemory(messages: Message[], assistantId: number, incoming: AutoSavedMemory): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.autoSavedMemories,
    (m, autoSavedMemories) => ({ ...m, autoSavedMemories }),
    (existing) => existing,
  );
}

// placeConnectorReauth puts a "sign in again" card on the reply whose tool call
// found the connection dead. A replay of the event leaves a dismissed card so.
export function placeConnectorReauth(messages: Message[], assistantId: number, incoming: ConnectorReauth): Message[] {
  return place(
    messages,
    assistantId,
    incoming,
    (m) => m.connectorReauths,
    (m, connectorReauths) => ({ ...m, connectorReauths }),
    (existing) => existing,
  );
}

// keepLiveNotes carries the auto-saved notes and the sign-in cards over a
// reload of the transcript: the server's history does not hold them, and a
// refresh on returning to the tab must not take the Undo or the Reconnect
// away. Match by persisted dbId (set by history.persisted) so turns added or
// removed in another tab never shift a note onto a different reply; if the
// originating reply is absent, drop it.
export function keepLiveNotes(before: Message[], loaded: Message[]): Message[] {
  const withMemories = keepLive(
    before,
    loaded,
    (m) => m.autoSavedMemories,
    (m, autoSavedMemories) => ({ ...m, autoSavedMemories }),
  );
  return keepLive(
    before,
    withMemories,
    (m) => m.connectorReauths,
    (m, connectorReauths) => ({ ...m, connectorReauths }),
  );
}

function keepLive<T extends Keyed>(
  before: Message[],
  loaded: Message[],
  read: (m: Message) => T[] | undefined,
  write: (m: Message, items: T[]) => Message,
): Message[] {
  const byDbId = new Map<number, T[]>();
  for (const m of before) {
    const items = read(m);
    if (m.role !== "assistant" || !items?.length || m.dbId === undefined) continue;
    byDbId.set(m.dbId, [...(byDbId.get(m.dbId) ?? []), ...items]);
  }
  if (byDbId.size === 0) return loaded;
  let changed = false;
  const out = loaded.map((m) => {
    if (m.role !== "assistant" || m.dbId === undefined) return m;
    const notes = byDbId.get(m.dbId);
    if (!notes?.length) return m;
    changed = true;
    const existing = read(m) ?? [];
    const seen = new Set(existing.map((n) => n.id));
    return write(m, [...notes.filter((n) => !seen.has(n.id)), ...existing]);
  });
  return changed ? out : loaded;
}

// patchCards applies update to the item id in the list `read` gives on every
// message that has it. A transcript it leaves as it was is returned as it was.
function patchCards<T extends Keyed>(
  messages: Message[],
  id: string,
  update: (item: T) => T,
  read: (m: Message) => T[] | undefined,
  write: (m: Message, items: T[]) => Message,
): Message[] {
  let changed = false;
  const out = messages.map((m) => {
    const items = read(m);
    if (!items?.some((c) => c.id === id)) return m;
    const next = items.map((c) => (c.id === id ? update(c) : c));
    if (next.every((c, i) => c === items[i])) return m;
    changed = true;
    return write(m, next);
  });
  return changed ? out : messages;
}

// patchApproval applies update to the card approvalId on every message that
// has it, wherever the card has moved.
export function patchApproval(
  messages: Message[],
  approvalId: string,
  update: (a: Approval) => Approval,
): Message[] {
  return patchCards(messages, approvalId, update, (m) => m.approvals, (m, approvals) => ({ ...m, approvals }));
}

// patchMemoryProposal applies update to the proposal proposalId on every
// message that has it, as patchApproval does for approval cards.
export function patchMemoryProposal(
  messages: Message[],
  proposalId: string,
  update: (p: MemoryProposal) => MemoryProposal,
): Message[] {
  return patchCards(
    messages,
    proposalId,
    update,
    (m) => m.memoryProposals,
    (m, memoryProposals) => ({ ...m, memoryProposals }),
  );
}

// patchAutoSavedMemory does the same for a memory saved without a click.
export function patchAutoSavedMemory(
  messages: Message[],
  memoryId: string,
  update: (m: AutoSavedMemory) => AutoSavedMemory,
): Message[] {
  return patchCards(
    messages,
    memoryId,
    update,
    (m) => m.autoSavedMemories,
    (m, autoSavedMemories) => ({ ...m, autoSavedMemories }),
  );
}

// dismissConnectorReauth hides the card the user closed.
export function dismissConnectorReauth(messages: Message[], id: string): Message[] {
  return patchCards(
    messages,
    id,
    (c: ConnectorReauth) => ({ ...c, dismissed: true }),
    (m) => m.connectorReauths,
    (m, connectorReauths) => ({ ...m, connectorReauths }),
  );
}

// supersedeApprovals marks the pending cards a tool.approval_superseded event
// rejected. A server that names them (approval_ids) gets exactly those. An
// older one named only the tool, minus the batch the same turn kept
// (kept_approval_ids): every other pending card of the tool is marked, and
// keeps its copy from before (Approval.beforeToolSupersede), so a card whose
// own announcement follows is put back (placeApproval). A card still running
// is never marked.
export function supersedeApprovals(
  messages: Message[],
  ev: { tool: string; approvalIds?: string[]; keptIds?: string[] },
  resultText: string,
): Message[] {
  const named = ev.approvalIds ? new Set(ev.approvalIds) : undefined;
  const kept = new Set(ev.keptIds ?? []);
  let changed = false;
  const out = messages.map((m) => {
    const approvals = m.approvals;
    if (!approvals?.length) return m;
    const next = approvals.map((a): Approval => {
      if (a.status !== "pending" || a.executing) return a;
      if (named) return named.has(a.id) ? { ...a, status: "rejected", resultText } : a;
      if (a.tool !== ev.tool || kept.has(a.id)) return a;
      return { ...a, status: "rejected", resultText, beforeToolSupersede: a };
    });
    if (next.every((a, i) => a === approvals[i])) return m;
    changed = true;
    return { ...m, approvals: next };
  });
  return changed ? out : messages;
}
