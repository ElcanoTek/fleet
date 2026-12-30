// What only this tab has, and the one step that keeps it.
//
// A chat on screen is the server's transcript plus what the server does not
// store: a message whose send failed, with the failed reply under it, and the
// reply of a turn that gave up before it stored anything but its prompt (its
// reason, its Retry, its model picker). A background reload reads the server's
// part again. The rule it follows (mergeReload):
//
//   A background reload replaces what the server stores and nothing else.
//   What only this tab has stays, once, in its place among the messages it
//   was among, until the server has it, or until the turn it belongs to is
//   deleted. And no reply is left in progress without something that will
//   finish it: a stream, or recovery.
//
// What this tab made is marked where it is made (Message.sentAs on a prompt it
// sent, Message.madeHere on a reply it is writing), never deduced from what a
// message lacks: a stored row can lack an id too. The second sentence is
// loadConversation's to keep, since only the server can say how a turn ended.
//
// Which stored row a send became is never guessed from its text: the reload
// asks by the input_id the message was sent with (Message.sentAs, ?sent=).

import { t as tr } from "@/app/lib/i18n";
import { isAssistantReply, type Message } from "./history";
import { keepLiveNotes } from "./transcriptCards";

/**
 * What the server holds of a send (store.SentInput). messageId is the row its
 * prompt is stored as, 0 for none; turnId is the turn started for it.
 */
export type SentInput = { state: string; messageId: number; turnId?: string };
/** By input_id. No entry: the server never took that send. */
export type SentInputs = ReadonlyMap<string, SentInput>;

/** The `sent` object of a chat read; undefined when the server gave none. */
export function parseSentInputs(v: unknown): SentInputs | undefined {
  if (!v || typeof v !== "object") return undefined;
  return new Map(
    Object.entries(v as Record<string, { state?: unknown; message_id?: unknown; turn_id?: unknown } | null>).map(([key, s]) => [
      key,
      {
        state: String(s?.state ?? ""),
        messageId: typeof s?.message_id === "number" ? s.message_id : 0,
        turnId: typeof s?.turn_id === "string" ? s.turn_id : undefined,
      },
    ]),
  );
}

// The server answers for this many (maxSentInputsAsked).
const MAX_ASKED = 100;

/** The chat read's URL, asking what became of each send with no known row. */
export function askingAfterSends(url: string, messages: readonly Message[]): string {
  const asked = messages.flatMap((m) => (m.sentAs && m.dbId === undefined ? [`sent=${encodeURIComponent(m.sentAs)}`] : []));
  if (asked.length === 0) return url;
  return `${url}${url.includes("?") ? "&" : "?"}${asked.slice(-MAX_ASKED).join("&")}`;
}

/**
 * The transcript with the stored row of each send the server named one for.
 * From then on the message is a stored one: Retry and Edit delete its turn
 * before they send it again, and it is not an unsent message (unsentEnd).
 */
export function withSentRows(messages: Message[], sent: SentInputs | undefined): Message[] {
  const rowOf = (m: Message) => (m.sentAs && m.dbId === undefined ? sent?.get(m.sentAs)?.messageId : 0);
  if (!messages.some(rowOf)) return messages;
  return messages.map((m) => {
    const dbId = rowOf(m);
    return dbId ? { ...m, dbId, notSent: false } : m;
  });
}

type Turn = { prompt?: Message; rest: Message[]; at: number };

// A turn is a prompt and what follows it, messages steered into it included.
function turnsOf(messages: readonly Message[]): Turn[] {
  const turns: Turn[] = [];
  messages.forEach((m, at) => {
    if (m.role === "user" && !m.steered) turns.push({ prompt: m, rest: [], at });
    else if (turns.length > 0) turns[turns.length - 1].rest.push(m);
    else turns.push({ rest: [m], at });
  });
  return turns;
}

const inProgress = (m: Message): boolean => m.role === "assistant" && m.state !== "done";
const settledReply = (m: Message): boolean =>
  isAssistantReply(m) &&
  m.state === "done" &&
  Boolean(
    m.failed || m.cancelled || m.modelRequired || m.content.trim() || m.reasoning?.trim() || m.toolCalls?.length,
  );
const tabOnly = (m: Message): boolean => m.madeHere === true && m.dbId === undefined;

// Whether the message is a turn's reply as the server stored it. That it is an
// assistant message with a row is not enough: the outcome of an answered card
// and a notice are stored the moment they happen, also while a turn runs, and
// what a load makes of one under the turn's prompt is a message of its own
// until the turn's rows join it (besideTurn).
const storedReply = (m: Message): boolean =>
  m.dbId !== undefined && (settledReply(m) || (isAssistantReply(m) && m.state === "done" && m.summary !== undefined));
const besideTurn = (m: Message): boolean =>
  m.role === "assistant" && m.kind !== "summary" && m.state === "done" && !m.madeHere && !settledReply(m) && !m.summary;

/**
 * The turn /inflight names: the row of its prompt (0 while that is not stored,
 * undefined when the server did not say), and the send it was started for.
 */
export type RunningTurn = { row?: number; sentAs?: string };

const isPromptOf = ({ row, sentAs }: RunningTurn, m: Message | undefined): boolean =>
  Boolean(m && ((row && m.dbId === row) || (sentAs && m.sentAs === sentAs)));
// Known to be another turn's prompt. One whose turn failed is stored with no
// reply, and the next turn's reply is right below it.
const isOthers = (running: RunningTurn, m: Message): boolean =>
  !m.steered &&
  !isPromptOf(running, m) &&
  (m.dbId !== undefined ? running.row !== undefined : Boolean(m.sentAs && running.sentAs));

/** Where the prompt answered in `slotId` stands, right above it but for what
 * was stored beside the turn; -1 when another message stands there. */
export function promptAbove(messages: readonly Message[], slotId: number, running: RunningTurn = {}): number {
  let i = messages.findIndex((m) => m.id === slotId) - 1;
  while (i >= 0 && besideTurn(messages[i])) i -= 1;
  return i >= 0 && messages[i].role === "user" && !isOthers(running, messages[i]) ? i : -1;
}

/** Whether a prompt stored after `row` is on screen: the turn of `row` is over. */
export function laterPromptShown(messages: readonly Message[], row: number): boolean {
  return turnsOf(messages).some((t) => (t.prompt?.dbId ?? 0) > row);
}

/** The prompt whose reply this tab is waiting for, undefined for none. */
export function awaitedPrompt(messages: readonly Message[]): Message | undefined {
  const { prompt, rest } = turnsOf(messages).at(-1) ?? { rest: [] };
  return rest.some(inProgress) && !rest.some(settledReply) ? prompt : undefined;
}

/** Whether the turn of the prompt stored as `row` is on screen with its stored reply. */
export function storedTurnShown(messages: readonly Message[], row: number): boolean {
  const turn = turnsOf(messages).find((t) => t.prompt?.dbId === row);
  return turn?.rest.some(storedReply) ?? false;
}

/**
 * The transcript with the running turn last, where its reply streams in. Only
 * unsent messages can stand below it. What was stored beside the turn stands
 * above a reply this tab already has, and opens one it does not have yet, as it
 * does once the turn's rows have joined it.
 */
export function withTurnLast(messages: Message[], running: RunningTurn): Message[] {
  const turns = turnsOf(messages);
  const turn = turns.find((t) => isPromptOf(running, t.prompt));
  const last = turn?.rest.at(-1);
  const reply = turn?.rest.findLast((m) => m.role === "assistant" && !besideTurn(m));
  const opens = last !== undefined && besideTurn(last) && (!reply || tabOnly(reply));
  if (!turn?.prompt || (turn === turns.at(-1) && !opens)) return messages;
  const own = [turn.prompt, ...turn.rest];
  if (opens) {
    own.splice(own.indexOf(reply ?? last), 1);
    own.push(reply ?? { ...last, dbId: undefined, cardHolder: undefined, state: "thinking", madeHere: true });
  }
  return [...messages.slice(0, turn.at), ...messages.slice(turn.at + own.length), ...own];
}

/**
 * The reply the running turn is replayed into, undefined when it has none yet.
 * A turn that failed goes on for a while after it said so, and its reply is
 * then this tab's own: the turn is told again there, not a second time below.
 */
export function replySlot(messages: readonly Message[], running: RunningTurn): number | undefined {
  const { prompt, rest } = turnsOf(messages).at(-1) ?? { rest: [] };
  const last = rest.at(-1);
  if (!last || last.role !== "assistant") return undefined;
  return inProgress(last) || (tabOnly(last) && isPromptOf(running, prompt)) ? last.id : undefined;
}

/**
 * The transcript as it is before a turn's first event, for a replay from the
 * start into the reply `slotId`, which this tab may have half written: that
 * reply is empty, and what was steered into the turn is told again. Its cards
 * and notices stay: the replay announces a card as it was before the person
 * answered it, and finds here what became of it (transcriptCards.ts).
 */
export function beforeReplay(messages: Message[], slotId: number): Message[] {
  const at = messages.findIndex((m) => m.id === slotId);
  if (at < 0) return messages;
  const from = messages.findLastIndex((m, i) => i < at && ((m.role === "user" && !m.steered) || settledReply(m)));
  return messages.flatMap((m, i) => {
    if (m.id === slotId) {
      const { id, role, approvals, memoryProposals, autoSavedMemories, connectorReauths, notices, noticeItems } = m;
      const kept = { approvals, memoryProposals, autoSavedMemories, connectorReauths, notices, noticeItems };
      return [{ ...kept, id, role, content: "", state: m.state === "done" ? "thinking" : m.state, madeHere: true }];
    }
    return i > from && i < at && m.steered && tabOnly(m) ? [] : [m];
  });
}

/** A reply whose turn is over and never said how. What arrived of it stays. */
export const cutOff = (m: Message): Message => ({
  ...m,
  content: m.content || tr("The connection dropped before the response finished."),
  state: "done",
  failed: true,
});

/**
 * The stored row of the prompt whose reply this tab is waiting for: 0 when the
 * server has none, undefined when that is not known or nothing is waited for.
 */
export function openPromptRow(messages: readonly Message[], sent?: SentInputs): number | undefined {
  const { prompt, rest } = turnsOf(messages).at(-1) ?? { rest: [] };
  if (!prompt || rest.length === 0 || rest.some(settledReply)) return undefined;
  if (prompt.dbId !== undefined) return prompt.dbId;
  return sent && prompt.sentAs ? (sent.get(prompt.sentAs)?.messageId ?? 0) : undefined;
}

/** Whether `loaded` holds a finished reply in the turn of the prompt stored as `row`. */
export function answersPrompt(loaded: readonly Message[], row: number): boolean {
  const turn = turnsOf(loaded).find((t) => t.prompt?.dbId === row);
  return turn?.rest.some((m) => storedReply(m) && !m.failed) ?? false;
}

/**
 * mergeReload puts what only this tab has of `before` into `loaded`, the
 * server's copy (the rule above).
 *
 * Placement: a kept reply stays under its stored prompt. A kept message stays
 * above the next message it was above, or at the end, but above a prompt that
 * is new here and has no reply yet: that turn is running, and its reply is
 * streamed in at the end. A turn whose reply is still streaming in stays last
 * for the same reason; when the server went on to a later prompt that turn is
 * over, and its reply ends where it stands.
 *
 * `freshId`, when given, keeps the ids of the rows on screen (withHeldIds).
 * `adopt` is the reply's owner, recovery, replacing the turn it could not
 * follow with the server's copy: the unfinished reply goes.
 */
export function mergeReload(
  before: Message[],
  loaded: Message[],
  options: { sent?: SentInputs; freshId?: number; adopt?: boolean } = {},
): Message[] {
  const { sent, freshId, adopt = false } = options;
  const rowOf = (m: Message): number | undefined =>
    m.dbId ?? ((m.sentAs && sent?.get(m.sentAs)?.messageId) || undefined);
  const loadedTurns = turnsOf(loaded);
  const lastTurn = loadedTurns.at(-1);
  const byRow = new Map(loadedTurns.flatMap((t) => (t.prompt?.dbId === undefined ? [] : [[t.prompt.dbId, t] as const])));
  const shown = new Set<string>();
  for (const m of loaded) for (const c of [...(m.approvals ?? []), ...(m.memoryProposals ?? [])]) shown.add(c.id);

  // What stays of each turn on screen, and the server's copy of its prompt.
  const kept = turnsOf(before).map(({ prompt, rest }) => {
    const copy = prompt && byRow.get(rowOf(prompt) ?? NaN);
    // A slot opened for a turn that never got to say which it was stands under
    // a reply that is over. If that turn still runs, it is attached to anew.
    const over = rest.findIndex(settledReply);
    let own = rest.filter((m, i) => tabOnly(m) && !(inProgress(m) && over >= 0 && i > over)).map((m) => withoutStored(m, shown));
    if (copy) {
      const replaced = copy.rest.some(storedReply);
      if (adopt) own = own.filter((m) => !inProgress(m));
      if (copy !== lastTurn) own = own.map((m) => (inProgress(m) ? cutOff(m) : m));
      if (replaced || !own.some((m) => inProgress(m) || settledReply(m))) return { copy, own: [] };
      return { copy, own: withOutcomes(own, copy.rest.filter(outcomeOnly)) };
    }
    if (!prompt || prompt.sentAs === undefined || prompt.dbId !== undefined) return { own: [] };
    const record = sent?.get(prompt.sentAs);
    // In the queue, steered into a running turn, or stored and deleted since.
    // Or known to the server by a key this tab was not told: it ran its turn.
    const elsewhere = record ? !record.messageId && !["running", "cancelled"].includes(record.state) : Boolean(sent && prompt.madeHere);
    // No word from the server: recovery adopts only a copy that covers the
    // turn it was waiting on.
    const covered = adopt && !sent && rest.some(inProgress);
    return { own: elsewhere || covered ? [] : [prompt, ...own] };
  });

  const keptIds = new Set(kept.flatMap((k) => k.own.map((m) => m.id)));
  const ided = freshId === undefined ? loaded : withHeldIds(before.filter((m) => !keptIds.has(m.id)), loaded, rowOf, freshId);
  const rows = keepLiveNotes(before, ided);
  if (keptIds.size === 0) return rows;

  const keptUnder = new Set(kept.flatMap((k) => (k.copy && k.own.length > 0 ? [k.copy] : [])));
  const awaiting =
    lastTurn?.prompt && !lastTurn.rest.some(storedReply) && !kept.some((k) => k.copy === lastTurn);
  const above = new Map<Turn | undefined, Message[]>();
  const under = new Map<Turn, Message[]>();
  const running: Message[] = [];
  const lifted = new Set<Turn>();
  const slice = (t: Turn) =>
    rows.slice(t.at, t.at + (t.prompt ? 1 : 0) + t.rest.length).filter((m) => !keptUnder.has(t) || !outcomeOnly(m));
  let next = awaiting ? lastTurn : undefined;
  for (const { copy, own } of kept.toReversed()) {
    if (own.some(inProgress)) {
      if (copy) lifted.add(copy);
      running.unshift(...(copy ? slice(copy) : []), ...own);
      continue;
    }
    if (copy) {
      under.set(copy, own);
      next = copy;
    } else if (own.length > 0) {
      above.set(next, [...own, ...(above.get(next) ?? [])]);
    }
  }
  return [
    ...loadedTurns.flatMap((t) => {
      if (lifted.has(t)) return above.get(t) ?? [];
      const [first, ...rest] = slice(t);
      // Its Retry is offered on the last message, so a card that waits is above.
      // It is on a message of its own, or on a notice.
      const waits = rest.filter((m) => besideTurn(m) && (m.approvals?.length || m.memoryProposals?.length));
      return [...(above.get(t) ?? []), first, ...waits, ...(under.get(t) ?? []), ...rest.filter((m) => !waits.includes(m))];
    }),
    ...(above.get(undefined) ?? []),
    ...running,
  ];
}

// A card the server's copy shows is not shown on the kept reply too, nor is a
// notice, which only the server writes.
function withoutStored(m: Message, shown: ReadonlySet<string>): Message {
  const has = (c: { id: string }) => shown.has(c.id);
  if (!m.approvals?.some(has) && !m.memoryProposals?.some(has) && !m.notices) return m;
  return {
    ...m,
    approvals: m.approvals?.filter((c) => !has(c)),
    memoryProposals: m.memoryProposals?.filter((c) => !has(c)),
    notices: undefined,
    noticeItems: undefined,
  };
}

// The message a load makes of a card's outcome alone. It says nothing itself.
const outcomeOnly = (m: Message): boolean => besideTurn(m) && m.dbId !== undefined && !m.notices?.length;

// The turn's reply is here, so the cards on such a message are the reply's.
function withOutcomes(own: Message[], outcomes: Message[]): Message[] {
  const approvals = outcomes.flatMap((m) => m.approvals ?? []);
  const memoryProposals = outcomes.flatMap((m) => m.memoryProposals ?? []);
  if (approvals.length + memoryProposals.length === 0) return own;
  const at = own.findLastIndex((m) => m.role === "assistant");
  return own.map((m, i) =>
    i === at
      ? { ...m, approvals: [...(m.approvals ?? []), ...approvals], memoryProposals: [...(m.memoryProposals ?? []), ...memoryProposals] }
      : m,
  );
}

// withHeldIds gives the messages of a reload the ids they already have on
// screen. A row is keyed by its message's id, and a reload numbers its
// messages afresh, so without this every row is mounted anew: an opened tool
// result closes, a form half filled in empties, and the reader's place moves.
// A user message is matched by its stored row, a reply by its position after
// one (its own last row changes when a card in it settles). A message that is
// new takes an id from `freshId` on, which must be unused.
function withHeldIds(
  before: readonly Message[],
  loaded: Message[],
  rowOf: (m: Message) => number | undefined,
  freshId: number,
): Message[] {
  const held = new Map<string, number>();
  for (const [key, m] of rowKeys(before, rowOf)) {
    if (!held.has(key)) held.set(key, m.id);
  }
  if (held.size === 0) return loaded;
  let next = freshId;
  return rowKeys(loaded, rowOf).map(([key, m]) => {
    const id = held.get(key);
    held.delete(key);
    return { ...m, id: id ?? next++ };
  });
}

function rowKeys(messages: readonly Message[], rowOf: (m: Message) => number | undefined): Array<[string, Message]> {
  let anchor = "start";
  let n = 0;
  return messages.map((m, i): [string, Message] => {
    if (m.role === "user" || m.kind === "summary") {
      const row = rowOf(m);
      anchor = row === undefined ? `local:${i}:${m.id}` : `row:${row}`;
      n = 0;
      return [anchor, m];
    }
    n += 1;
    return [`${anchor}/${n}`, m];
  });
}

const gaveUp = (m: Message): boolean =>
  m.state === "done" && m.dbId === undefined && Boolean(m.failed || m.cancelled || m.modelRequired);

/**
 * Where the unsent message at idx ends (its replies included), or -1 when the
 * message there is not one: a prompt this tab sent, with no stored row, whose
 * reply has given up. A send still in progress, or being recovered, is not.
 * Re-sending an unsent message deletes nothing on the server, so it keeps its
 * Retry and Edit wherever later turns leave it.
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

/**
 * The transcript with a send only this tab has the text of, and its failed
 * reply, in its place: above the first of the `later` sends that is on screen,
 * else above a reply still in progress, which is a later turn's.
 */
export function withUnsentSend(
  messages: Message[],
  prompt: Message,
  reply: Message,
  later: ReadonlyArray<{ id: string; text: string }>,
): Message[] {
  if (messages.some((m) => m.sentAs === prompt.sentAs)) return messages;
  // A row the server stored carries no input_id.
  const placeOf = (send: { id: string; text: string }) => {
    const at = messages.findIndex((m) => m.sentAs === send.id);
    return at >= 0 ? at : messages.findLastIndex((m) => m.role === "user" && !m.steered && m.content === send.text);
  };
  let at = later.map(placeOf).find((i) => i >= 0) ?? -1;
  const last = turnsOf(messages).at(-1);
  if (at < 0 && last?.rest.some(inProgress)) at = last.rest.some(settledReply) ? messages.length - 1 : last.at;
  if (at < 0) at = messages.length;
  return [...messages.slice(0, at), prompt, reply, ...messages.slice(at)];
}

/** The transcript split into its unsent messages and all the rest. */
export function splitUnsent(messages: readonly Message[]): { unsent: Message[]; rest: Message[] } {
  const unsent: Message[] = [];
  const rest: Message[] = [];
  for (let i = 0; i < messages.length; ) {
    const end = unsentEnd(messages, i);
    if (end > 0) unsent.push(...messages.slice(i, end));
    else rest.push(messages[i]);
    i = end > 0 ? end : i + 1;
  }
  return { unsent, rest };
}
