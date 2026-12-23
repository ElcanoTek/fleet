import { rich } from "@/app/lib/i18n/rich";
import { t as tr, tCount } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
// GenerativeCard — renders a show_ui card (docs/GENERATIVE-UI.md) from the
// tool call's own arguments. The spec is model-authored and therefore
// untrusted: only the catalog below renders (anything else is skipped), every
// string is drawn as text (the one markdown surface disallows raw HTML and
// images, so nothing is fetched on render), links must be https and open with
// noopener, and the only "logic" is the side-effect-free expression language
// in expr.ts. The card never calls a tool or an API: a submit composes a user
// message (model.ts buildSubmissionMessage) and hands it to onSubmit, which
// sends it through the normal chat turn — so whatever the agent does next
// passes the same governed loop and approval cards as anything typed.

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import ReactMarkdown from "react-markdown";
import { MODEL_MARKDOWN_PLUGINS } from "@/app/shared/lib/markdownPlugins";
import { evaluateSafe, renderActionTemplate, renderTemplate, toText, truthy, type Scope } from "./expr";
import {
  buildReplyMessage,
  parseListText,
  scanListText,
  buildSubmissionMessage,
  children,
  collect,
  initialValues,
  normalizeValues,
  parseReplyMessage,
  parseSubmissionMessage,
  passwordFieldIds,
  storedFormKey,
  storedValuesKey,
  isInput,
  isVisible,
  MAX_CHOICE_ITEMS,
  MAX_SUBMISSION_BYTES,
  RESEND_EVENT,
  takeRetryHold,
  type ResendDetail,
  submissionBytes,
  newItem,
  optionsOf,
  scopeFor,
  tabsOf,
  walkInputs,
  type Action,
  type AutoSubmitPauseResult,
  type CardSpec,
  type Component,
  type IncludeExclude,
  type Reply,
  type Submission,
  type Tone,
  type UIAutoSubmitState,
  type Values,
} from "./model";
import { GenUiContext } from "./transcript";
import { copyText } from "@/app/shared/lib/clipboard";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { escapeUsed } from "@/app/shared/ui/escapeLayers";

// ───────────────────────── context ─────────────────────────

// disabled: the enclosing repeater is disabled, so its fields are too.
type ItemCtx = { repeater: string; index: number; item: Values; disabled?: boolean };

type CardCtx = {
  cardId: string;
  values: Values;
  locked: boolean;
  /** Errors shown inline, by path ("id" or "rep[i].field"). */
  errors: Record<string, string>;
  setField: (id: string, v: unknown, item?: ItemCtx) => void;
  setValues: (fn: (v: Values) => Values) => void;
  focusField: (path: string) => void;
  /** Paths of inputs currently shown and enabled — the ones Fix can reach. */
  visible: Set<string>;
  /** Bumped whenever the values are replaced wholesale (an adopted answer,
   *  a restored draft, a cancelled edit): per-item UI state then starts over. */
  epoch: number;
};

const Ctx = createContext<CardCtx | null>(null);
const ItemContext = createContext<ItemCtx | null>(null);

function useCard(): CardCtx {
  const c = useContext(Ctx);
  if (!c) throw new Error(tr("GenerativeCard context missing"));
  return c;
}

function useScope(): Scope {
  const { values } = useCard();
  const item = useContext(ItemContext);
  return useMemo(() => (item ? scopeFor(values, item.item, item.index) : scopeFor(values)), [values, item]);
}

const str = (v: unknown, fallback = ""): string => (typeof v === "string" ? v : fallback);
const numOr = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) ? v : undefined);

const TONE: Record<Tone, { border: string; fg: string; bg: string }> = {
  neutral: { border: "var(--color-border-strong)", fg: "var(--color-text-secondary)", bg: "var(--color-overlay-soft)" },
  info: { border: "var(--color-accent)", fg: "var(--color-text-primary)", bg: "var(--color-overlay-soft)" },
  // The status tones follow the chip/banner palette (DESIGN.md): a -strong
  // border and 15% tint, with -soft as the foreground. -soft is a TEXT color;
  // painting it as the fill put pale text on a solid pastel (1.1:1).
  success: {
    border: "var(--color-success-strong)",
    fg: "var(--color-success-soft)",
    bg: "color-mix(in srgb, var(--color-success-strong) 15%, transparent)",
  },
  warning: {
    border: "var(--color-warning-strong)",
    fg: "var(--color-warning-soft)",
    bg: "color-mix(in srgb, var(--color-warning-strong) 15%, transparent)",
  },
  danger: {
    border: "var(--color-danger-strong)",
    fg: "var(--color-danger-soft)",
    bg: "color-mix(in srgb, var(--color-danger-strong) 15%, transparent)",
  },
};

function tone(v: unknown, fallback: Tone = "neutral"): Tone {
  return typeof v === "string" && v in TONE ? (v as Tone) : fallback;
}

const inputClass =
  "w-full min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-[var(--color-bg)] px-2.5 py-1.5 text-[0.8125rem] text-[var(--color-text-primary)] outline-none transition focus:border-[var(--color-accent)] disabled:opacity-60";
// A choice chip (adds a value to a pick list) stays a pill; a text action in
// the same small outline style (Back, Previous, Next) takes the button radius.
const chipButton =
  "rounded-full border border-[var(--color-border-strong)] px-2.5 py-1 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50";
const actionButton =
  "rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 py-1 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:text-[var(--color-text-primary)] disabled:opacity-50";

// ───────────────────────── card shell ─────────────────────────

export type GenerativeCardProps = {
  cardId: string;
  spec: CardSpec;
  /** The user's submission of this card, found in the transcript. */
  submission?: Submission | null;
  /** The message action (quick reply) the user answered this card with. */
  reply?: Reply | null;
  /** A later card named this one in `replaces`. */
  superseded?: boolean;
  /**
   * How many earlier cards in the conversation used this card id (a
   * provider can reuse tool-call ids). A later occurrence keeps its draft
   * and pending hold under its own key, never an earlier card's.
   */
  occurrence?: number;
  /** Shared / read-only transcripts: render, never submit. */
  readOnly?: boolean;
  /**
   * "panel": drawn inside a dashboard panel (docs/DASHBOARD-VIEW.md), which
   * supplies the frame and the title, so the card drops its own border,
   * background and title row. Behaviour is identical.
   */
  variant?: "inline" | "panel";
  /**
   * Namespaces this card's browser-stored draft and pending hold, normally by
   * conversation id. A branched conversation copies the tool call — card id
   * included — so without it a draft typed in one would appear in the other.
   */
  storageScope?: string;
  /**
   * The card predates the conversation's summary (shown only when the user
   * expands compacted history). The model no longer has its definition in
   * context, so an answer would arrive as ids and values it cannot read: the
   * card renders locked and says to ask for it again.
   */
  retired?: boolean;
  /** Sends a user turn (the submission message or a quick reply). */
  // Resolves false when the message was refused (nothing was sent).
  // onUnsent: called later if a send reported as held turns out never to
  // have reached the server (see submitPrompt), so the hold is released.
  // onHeld: the conversation and queue row the held send is watched by; the
  // card stores them with its hold so a reload can resume the watch.
  // stillHeld: whether this card still holds the send (false once the user
  // pressed Unlock), so server checks for it stop.
  // model: send on this model rather than the selected one (a resend that is
  // part of a switch to the advanced model).
  // card.inputId: the send's input_id (#785), which the server dedupes on:
  // a resend of an answer that did not land passes the id its first send
  // had, so the server answers with that send if it arrived after all.
  // card.onInputId: the server had settled that id as never run, so the
  // send went out under this new one.
  // card.onLanded: the server says the send ran.
  // A send the chat accepted that has not settled when this resolves is
  // still being followed: one of onLanded or onUnsent comes later.
  onSubmit?: (
    message: string,
    onUnsent?: () => void,
    onHeld?: (convId: string, submissionId: string) => void,
    stillHeld?: () => boolean,
    model?: string,
    card?: { inputId?: string; onInputId?: (inputId: string) => void; onLanded?: () => void },
  ) => void | Promise<void | boolean>;
  /**
   * Resumes the server watch on a hold restored after a page load (the
   * in-page watcher did not survive it): the server is asked about the
   * send's input_id until it settles; onUnsent releases the hold if it never
   * ran, onLanded ends it if it ran.
   */
  onResumeHeld?: (
    convId: string,
    submissionId: string,
    onUnsent: () => void,
    stillHeld?: () => boolean,
    onLanded?: () => void,
    // The hold was stored by an earlier frontend, which named the send by
    // its submission_id (generated apart from its input_id).
    bySubmission?: boolean,
  ) => void;
  /** Server-owned Autonomous 10s auto-submit state for this card, if any. */
  autoSubmit?: UIAutoSubmitState | null;
  /** Pauses a pending server auto-submit countdown for this card. */
  onPauseAutoSubmit?: (cardId: string) => void | Promise<void | AutoSubmitPauseResult>;
  /** Notifies the host when a pending countdown reaches its server deadline. */
  onAutoSubmitDue?: (cardId: string) => void;
};

const DRAFT_PREFIX = "fleet.genui.draft.";

// Drafts are bounded: an unsent card is usually abandoned (replaced by a
// newer card, its conversation deleted), and nothing else would ever reclaim
// its entry. A draft older than DRAFT_TTL_MS is dropped, and at most
// MAX_DRAFTS are kept — the least recently edited go first.
const DRAFT_TTL_MS = 7 * 24 * 60 * 60 * 1000;
const MAX_DRAFTS = 20;

// A draft records the answer it edits (`after`, the answer key — "" before
// the first answer), so "Edit and resend" changes survive a remount too: a
// draft whose answer is still the transcript's reopens the card for editing,
// and one whose answer has moved on is spent. `sent` is the answer key of
// the resend made from it: once the transcript's answer is that one, the
// draft is spent even though resending identical values leaves `after`
// matching too.
// `after` and `sent` are stored as digests (keyDigest), not the answer keys
// themselves: an answer key embeds the whole answer, so a near-limit answer
// would otherwise be stored two or three times over in one draft.
type StoredDraft = { values: Values; at: number; after: string; cleared?: string[]; sent?: string };

// keyDigest stands in for an answer key in storage: its length and a 53-bit
// hash (cyrb53). "" (no answer yet) stays "". Recent digests are memoized:
// a key is hashed once, not on every render that compares it.
const digests = new Map<string, string>();
export function keyDigest(key: string): string {
  if (key === "") return "";
  let d = digests.get(key);
  if (d === undefined) {
    let h1 = 0xdeadbeef;
    let h2 = 0x41c6ce57;
    for (let i = 0; i < key.length; i++) {
      const c = key.charCodeAt(i);
      h1 = Math.imul(h1 ^ c, 2654435761);
      h2 = Math.imul(h2 ^ c, 1597334677);
    }
    h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
    h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
    d = `${key.length}:${(4294967296 * (2097151 & h2) + (h1 >>> 0)).toString(36)}`;
    if (digests.size >= 64) digests.delete(digests.keys().next().value as string);
    digests.set(key, d);
  }
  return d;
}

// Drafts are also kept in memory for this page's life (bounded like the
// stored ones), so a card that remounts — dashboard view draws it on the
// board, normal view in the transcript — keeps what was typed even when
// localStorage is blocked. The memory copy is read only when storage
// throws; while storage works it is the one source.
const memoryDrafts = new Map<string, string>();
// Keys whose last write did not reach storage (blocked writes, a full
// quota): storage holds an older draft or none, so memory is read instead.
const memoryOnlyDrafts = new Set<string>();
function rememberDraft(key: string, json: string) {
  memoryDrafts.delete(key);
  memoryDrafts.set(key, json);
  while (memoryDrafts.size > MAX_DRAFTS) memoryDrafts.delete(memoryDrafts.keys().next().value as string);
}

function readDraft(key: string): StoredDraft | null {
  let raw: string | null;
  if (memoryOnlyDrafts.has(key)) raw = memoryDrafts.get(key) ?? null;
  else {
    try {
      raw = window.localStorage.getItem(key);
    } catch {
      // Storage unusable: the in-memory copy is the only one.
      raw = memoryDrafts.get(key) ?? null;
    }
  }
  if (!raw) return null;
  const v = JSON.parse(raw) as Partial<StoredDraft> | null;
  if (!v || typeof v.at !== "number" || !v.values || typeof v.values !== "object" || Array.isArray(v.values)) return null;
  const cleared = Array.isArray(v.cleared) ? v.cleared.filter((x): x is string => typeof x === "string") : [];
  const sent = typeof v.sent === "string" && v.sent ? v.sent : undefined;
  return { values: v.values, at: v.at, after: typeof v.after === "string" ? v.after : "", cleared, sent };
}

// The draft's values, and the server field_errors the user already answered
// by editing (so a remount does not bring those errors back).
function loadDraft(cardId: string, answerKey: string, storedKey: string): StoredDraft | null {
  const key = DRAFT_PREFIX + cardId;
  try {
    const d = readDraft(key);
    const k = keyDigest(answerKey);
    if (d && Date.now() - d.at <= DRAFT_TTL_MS && d.after === k && !draftSpent(cardId, d, answerKey, storedKey)) return d;
    memoryDrafts.delete(key);
    memoryOnlyDrafts.delete(key);
    window.localStorage.removeItem(key);
    return null;
  } catch {
    return null;
  }
}

/** The stored draft, without dropping a stale one (see loadDraft). */
function peekDraft(storeId: string): StoredDraft | null {
  try {
    const d = readDraft(DRAFT_PREFIX + storeId);
    return d && Date.now() - d.at <= DRAFT_TTL_MS ? d : null;
  } catch {
    return null;
  }
}

/** Every other draft, newest first; expired or unreadable ones get at -1. */
function otherDrafts(keep: string): { key: string; at: number }[] {
  const out: { key: string; at: number }[] = [];
  for (let i = 0; i < window.localStorage.length; i++) {
    const key = window.localStorage.key(i);
    if (!key || !key.startsWith(DRAFT_PREFIX) || key === keep) continue;
    let d: StoredDraft | null = null;
    try {
      d = readDraft(key);
    } catch {
      d = null;
    }
    out.push({ key, at: !d || Date.now() - d.at > DRAFT_TTL_MS ? -1 : d.at });
  }
  return out.sort((a, b) => b.at - a.at);
}

/** Drops expired or unreadable drafts, then the oldest past MAX_DRAFTS - 1. */
function pruneDrafts(keep: string) {
  for (const [i, d] of otherDrafts(keep).entries()) {
    if (d.at < 0 || i >= MAX_DRAFTS - 1) window.localStorage.removeItem(d.key);
  }
}

function saveDraft(cardId: string, values: Values | null, after = "", cleared: Iterable<string> = []) {
  const key = DRAFT_PREFIX + cardId;
  if (!values) {
    sentMemory.delete(cardId);
    memoryDrafts.delete(key);
    memoryOnlyDrafts.delete(key);
  } else {
    sentMemory.delete(cardId);
    rememberDraft(key, JSON.stringify({ values, at: Date.now(), after: keyDigest(after), cleared: [...cleared] }));
  }
  try {
    if (!values) {
      window.localStorage.removeItem(key);
      return;
    }
    // Pruning scans every draft: only when this card starts one, not per edit.
    if (window.localStorage.getItem(key) === null) pruneDrafts(key);
    if (putDraft(key, memoryDrafts.get(key) as string)) memoryOnlyDrafts.delete(key);
    else memoryOnlyDrafts.add(key);
  } catch {
    if (values) memoryOnlyDrafts.add(key);
    // Private mode: a draft is a convenience, never state we rely on.
  }
}

/** Writes a draft (or a hold); true once stored. */
function putDraft(key: string, json: string): boolean {
  try {
    window.localStorage.setItem(key, json);
    return true;
  } catch {
    // A long pasted list can fill the origin's quota. Only now, make room
    // by dropping other drafts, least recently edited first,
    // until it fits.
  }
  const others = otherDrafts(key);
  for (;;) {
    const victim = others.pop();
    if (!victim) return false;
    window.localStorage.removeItem(victim.key);
    try {
      window.localStorage.setItem(key, json);
      return true;
    } catch {
      // still full: drop the next one
    }
  }
}

// A draft's `sent` marker that could not be stored (the quota is full even
// after evicting other drafts): kept for this page's life, so a remount still
// sees the resend it records.
const sentMemory = new Map<string, string>();

/** Records (or, with "", clears) the answer key a draft was resent as. */
function markDraftSent(storeId: string, sentKey: string) {
  const key = DRAFT_PREFIX + storeId;
  const sent = keyDigest(sentKey);
  if (sent) sentMemory.set(storeId, sent);
  else sentMemory.delete(storeId);
  try {
    const d = readDraft(key);
    if (!d) return;
    const json = JSON.stringify({ ...d, sent: sent || undefined });
    // The page copy carries the marker too, whichever copy is read later.
    rememberDraft(key, json);
    if (putDraft(key, json)) {
      sentMemory.delete(storeId);
      memoryOnlyDrafts.delete(key);
    } else memoryOnlyDrafts.add(key);
  } catch {
    // A draft is a convenience; the in-memory marker still holds.
  }
}

/** The digest of the answer a draft was resent as (stored, or in memory). */
function draftSent(storeId: string, d: StoredDraft): string | undefined {
  return d.sent ?? sentMemory.get(storeId);
}

// An answer's values serialize to its identity key. The transcript caches
// each parsed answer (transcript.ts), so the same values object comes back on
// every streamed render; serializing a near-1 MiB answer once per object,
// not once per render, keeps a long reply smooth.
const valuesKeys = new WeakMap<object, string>();
function valuesKey(values: Values): string {
  let k = valuesKeys.get(values);
  if (k === undefined) {
    k = JSON.stringify(values);
    valuesKeys.set(values, k);
  }
  return k;
}

/** A transcript answer without its message id (see loadPending, loadDraft). */
function answerKeyOf(submission: Submission | null | undefined, reply: Reply | null | undefined): string {
  if (submission) return `s\u0000${submission.actionId}\u0000${valuesKey(submission.values)}`;
  if (reply) return `r\u0000${reply.actionId}`;
  return "";
}

// storedValuesKey per answer, memoized like valuesKey (a card's password
// field ids are fixed by its spec, so one answer object has one stored key).
const storedKeys = new WeakMap<object, string>();

/**
 * An answer key in the form the server stores the answer (storedValuesKey):
 * what a draft's `sent` marker records. A resend that changes only a
 * password is stored exactly like the answer before it, and comparing the
 * typed values with the stored ones would never see it land.
 */
function storedAnswerKeyOf(
  submission: Submission | null | undefined,
  reply: Reply | null | undefined,
  passwordIds: ReadonlySet<string>,
): string {
  if (submission) {
    let k = storedKeys.get(submission.values);
    if (k === undefined) {
      k = storedValuesKey(submission.values, passwordIds);
      storedKeys.set(submission.values, k);
    }
    return `s\u0000${submission.actionId}\u0000${k}`;
  }
  return answerKeyOf(null, reply);
}

/**
 * Whether a draft's resend is the transcript's answer: its `sent` marker is
 * that answer's stored-form key (or, for a draft marked before markers were
 * stored-form, its plain key), and no hold is waiting on a send of it. A
 * resend that changed only a password reads exactly like the answer before
 * it, so the marker matches while that resend is still queued, or after it
 * failed and the transcript rolled back: its hold is what says it has not
 * landed, and the edit session the draft keeps (Edit mode, the fields
 * changed, the server errors already answered) must survive it.
 */
function draftSpent(storeId: string, d: StoredDraft, answerKey: string, storedKey: string): boolean {
  const sent = draftSent(storeId, d);
  return (
    sent !== undefined &&
    (sent === keyDigest(storedKey) || sent === keyDigest(answerKey)) &&
    loadPending(storeId, answerKey, storedKey) === null
  );
}

const PENDING_PREFIX = "fleet.genui.pending.";
// A queued message normally echoes within a turn; past this a stale marker
// (a cancelled queue item, a closed tab) stops holding the card. It must
// outlast the longest turn an operator can configure (the per-turn limit is
// 30 minutes by default), or another tab could re-enable a card whose answer
// is still being processed; a hold that is truly stale has Unlock.
const PENDING_TTL_MS = 6 * 60 * 60 * 1000;

// A hold records the transcript answer it was armed after (`after`: that
// answer's action and values, "" for a first answer — message ids are not
// stable across a history reload, so they are left out). If the answer has
// changed by the time the card mounts, the held message echoed while the
// card was unmounted (virtualized off-screen) and the hold is spent. An
// identical resend cannot be told apart from the answer before it: its hold
// ends when the chat reports the send landed (`landed`, set by landedHeld)
// and the transcript shows the answer it was held for (`heldAs`, the digest
// of that answer's stored-form key, storedAnswerKeyOf). Until then it is
// shown only under Edit, can be dismissed, and expires.
// A hold is also kept in memory for the page's life: it guards against a
// duplicate queued answer, so it must survive a remount even when storage is
// full or blocked (localStorage then only carries it across a reload).
// `send` names the send that set the hold, so a late verdict about an older
// send (one the user unlocked and replaced) cannot release a newer hold.
// `watch` (set once the server has taken the send) names its conversation
// and input_id (`input`), so a reloaded page, or another tab, asks the server
// what became of that send instead of holding the card until the TTL. A hold
// stored by an earlier frontend has `sid` instead: a submission_id, which
// that frontend generated apart from the input_id, so it is never asked
// about as one (see pendingWatch).
type PendingWatch = { conv: string; input: string } | { conv: string; sid: string };
type Hold = { action: string; at: number; after: string; send?: string; watch?: PendingWatch; heldAs?: string; landed?: boolean };
const pendingMemory = new Map<string, Hold>();

/** Forgets in-memory holds (tests; the page itself never needs to). */
export function resetPendingHolds() {
  pendingMemory.clear();
  sentMemory.clear();
  inputMemory.clear();
}

// A hold that names its queue row (`watch`) ends when the server says the
// row is gone (the queue watcher, or the check a reloaded card runs), not on
// the clock: a long queue can hold an answer past PENDING_TTL_MS, and an
// expired hold would invite a duplicate the original row then also runs.
// WATCHED_HOLD_TTL_MS only bounds what an abandoned hold leaves in storage.
const WATCHED_HOLD_TTL_MS = 7 * 24 * 60 * 60 * 1000;

function holdTTL(watch: unknown): number {
  return watch ? WATCHED_HOLD_TTL_MS : PENDING_TTL_MS;
}

// A landed hold whose answer the transcript now shows (currentStoredKey) is
// spent; one whose answer it does not show yet still holds, or a card with no
// answer on screen would open as a blank form over an answer that ran.
function landedAndShown(v: { heldAs?: unknown; landed?: unknown }, currentStoredKey: string | undefined): boolean {
  return v.landed === true && currentStoredKey !== undefined && v.heldAs === keyDigest(currentStoredKey);
}

function loadPending(cardId: string, currentKey: string, currentStoredKey?: string): string | null {
  const mem = pendingMemory.get(cardId);
  if (mem) {
    if (Date.now() - mem.at <= holdTTL(mem.watch) && mem.after === keyDigest(currentKey)) {
      if (!landedAndShown(mem, currentStoredKey)) return mem.action;
      // Spent: stored too, or a remount would read it back.
      pendingMemory.delete(cardId);
      if (pendingStored(cardId)?.send === mem.send) window.localStorage.removeItem(PENDING_PREFIX + cardId);
      return null;
    }
    pendingMemory.delete(cardId);
  }
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    if (!raw) return null;
    const v = JSON.parse(raw) as { action?: unknown; at?: unknown; after?: unknown; watch?: unknown; heldAs?: unknown; landed?: unknown };
    if (typeof v.action !== "string" || typeof v.at !== "number" || Date.now() - v.at > holdTTL(v.watch)) {
      window.localStorage.removeItem(PENDING_PREFIX + cardId);
      return null;
    }
    // A hold typed against another answer is not this tab's: its answer has
    // moved on here. It is left in place (not removed) for a tab whose
    // transcript has not caught up yet; the TTL clears it. One whose send
    // landed guards nothing any more (the server ran it, and the answer
    // moved on past it), so it goes: kept, it would hold the card again if
    // the transcript ever came back to the answer it was typed against (an
    // earlier prompt edited and resent).
    if (v.after !== keyDigest(currentKey)) {
      if (v.landed === true) window.localStorage.removeItem(PENDING_PREFIX + cardId);
      return null;
    }
    if (!landedAndShown(v, currentStoredKey)) return v.action;
    window.localStorage.removeItem(PENDING_PREFIX + cardId);
    return null;
  } catch {
    return null;
  }
}

/** The stored copy of the card's hold, if it parses. */
function pendingStored(cardId: string): { send?: unknown; heldAs?: unknown; landed?: unknown } | null {
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    const v: unknown = raw ? JSON.parse(raw) : null;
    return v && typeof v === "object" ? (v as { send?: unknown; heldAs?: unknown; landed?: unknown }) : null;
  } catch {
    return null;
  }
}

// heldAs: the stored-form key of the answer the send carries (see Hold).
function savePending(cardId: string, action: string | null, afterKey = "", send?: string, heldAs?: string) {
  const after = keyDigest(afterKey);
  // Re-saving the same send's hold keeps the server watch it was given, the
  // answer it holds for, and whether it landed.
  const prev = send ? pendingWatch(cardId) : null;
  const watch = prev && prev.send === send ? prev.watch : undefined;
  const mem = pendingMemory.get(cardId);
  const stored = mem ? null : pendingStored(cardId);
  const same = send !== undefined && (mem ? mem.send === send : stored?.send === send);
  const keptAs = same ? (mem ? mem.heldAs : typeof stored?.heldAs === "string" ? stored.heldAs : undefined) : undefined;
  const held = heldAs !== undefined ? keyDigest(heldAs) : keptAs;
  const landed = same && (mem ? mem.landed === true : stored?.landed === true) ? true : undefined;
  const hold: Hold | null = action ? { action, at: Date.now(), after, send, watch, heldAs: held, landed } : null;
  if (hold) pendingMemory.set(cardId, hold);
  else pendingMemory.delete(cardId);
  try {
    // A hold is small, but a full quota would still refuse it and leave
    // other tabs unaware of the send: make room by dropping drafts.
    if (hold) putDraft(PENDING_PREFIX + cardId, JSON.stringify(hold));
    else window.localStorage.removeItem(PENDING_PREFIX + cardId);
  } catch {
    // Convenience only, like drafts.
  }
}

// Send ids are unique within the page; a stored hold from an earlier page
// load carries the load's timestamp prefix, so it never matches either.
const PAGE_LOAD = Date.now().toString(36);
let sendSeq = 0;
function nextSendId(): string {
  sendSeq += 1;
  return `${PAGE_LOAD}-${sendSeq}`;
}

// The input_id (#785) of a card's latest send that has not landed, so a
// resend of the same answer (Try again after "Not sent", a Retry) reuses it:
// if that send did reach the server after all, the server answers with it
// instead of running the answer twice. A different answer, or a send after
// one that landed, takes a new id. Stored with the digest of the answer's
// stored form (password fields vaulted, so no password is kept), and for
// this page with the message itself, so a password-only change made on this
// page reads as a different answer.
const INPUT_PREFIX = "fleet.genui.input.";
const MAX_INPUTS = 20;
const inputMemory = new Map<string, { input: string; message: string }>();

function inputFor(storeId: string, message: string, stored: string): string {
  const mem = inputMemory.get(storeId);
  if (mem) return mem.message === message ? mem.input : crypto.randomUUID();
  try {
    const raw = window.localStorage.getItem(INPUT_PREFIX + storeId);
    const v = raw ? (JSON.parse(raw) as { input?: unknown; stored?: unknown; at?: unknown }) : null;
    if (
      v &&
      typeof v.input === "string" &&
      v.input !== "" &&
      v.stored === stored &&
      typeof v.at === "number" &&
      Date.now() - v.at <= WATCHED_HOLD_TTL_MS
    )
      return v.input;
  } catch {
    // Unreadable: a new id (a resend then runs as a new send, as before).
  }
  return crypto.randomUUID();
}

function keepInput(storeId: string, input: string, message: string, stored: string) {
  inputMemory.set(storeId, { input, message });
  try {
    const key = INPUT_PREFIX + storeId;
    // Bounded like drafts: an abandoned card's entry is dropped by age, and
    // at most MAX_INPUTS are kept.
    const others: { key: string; at: number }[] = [];
    for (let i = 0; i < window.localStorage.length; i++) {
      const k = window.localStorage.key(i);
      if (!k || !k.startsWith(INPUT_PREFIX) || k === key) continue;
      let at = -1;
      try {
        const v = JSON.parse(window.localStorage.getItem(k) ?? "null") as { at?: unknown } | null;
        if (typeof v?.at === "number" && Date.now() - v.at <= WATCHED_HOLD_TTL_MS) at = v.at;
      } catch {
        at = -1;
      }
      others.push({ key: k, at });
    }
    others.sort((a, b) => b.at - a.at);
    for (const [i, o] of others.entries()) if (o.at < 0 || i >= MAX_INPUTS - 1) window.localStorage.removeItem(o.key);
    window.localStorage.setItem(key, JSON.stringify({ input, stored, at: Date.now() }));
  } catch {
    // The page copy still holds.
  }
}

/** The send with this input_id landed: its id is not reused. */
function forgetInput(storeId: string, input: string) {
  const mem = inputMemory.get(storeId);
  if (mem && mem.input === input) inputMemory.delete(storeId);
  try {
    const raw = window.localStorage.getItem(INPUT_PREFIX + storeId);
    const v = raw ? (JSON.parse(raw) as { input?: unknown }) : null;
    if (v?.input === input) window.localStorage.removeItem(INPUT_PREFIX + storeId);
  } catch {
    // Nothing to clear.
  }
}

/** Adds the server watch to the hold `send` set, if that hold is current. */
function notePendingWatch(cardId: string, send: string, watch: PendingWatch) {
  const mem = pendingMemory.get(cardId);
  if (mem && mem.send === send) pendingMemory.set(cardId, { ...mem, watch });
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    if (!raw) return;
    const v = JSON.parse(raw) as { send?: unknown };
    if (v.send !== send) return;
    putDraft(PENDING_PREFIX + cardId, JSON.stringify({ ...v, watch }));
  } catch {
    // Convenience only: without it a reload holds the card until the TTL.
  }
}

/**
 * The stored hold's send id and server watch, if it has one: the watch as
 * stored, the id it names, and whether that id is a submission_id (a hold an
 * earlier frontend stored) rather than an input_id.
 */
function pendingWatch(cardId: string): { send: string; watch: PendingWatch; id: string; bySubmission: boolean } | null {
  const read = (send: unknown, w: unknown) => {
    if (typeof send !== "string" || !send || !w || typeof (w as { conv?: unknown }).conv !== "string") return null;
    const { input, sid } = w as { input?: unknown; sid?: unknown };
    if (typeof input === "string" && input) return { send, watch: w as PendingWatch, id: input, bySubmission: false };
    if (typeof sid === "string" && sid) return { send, watch: w as PendingWatch, id: sid, bySubmission: true };
    return null;
  };
  const mem = pendingMemory.get(cardId);
  if (mem) return read(mem.send, mem.watch);
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    const v = raw ? (JSON.parse(raw) as { send?: unknown; watch?: unknown }) : null;
    return v ? read(v.send, v.watch) : null;
  } catch {
    return null;
  }
}

/** When the card's current hold expires (ms since epoch), if it has one. */
function pendingExpiry(cardId: string): number | null {
  const mem = pendingMemory.get(cardId);
  if (mem) return mem.at + holdTTL(mem.watch);
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    const v = raw ? (JSON.parse(raw) as { at?: unknown; watch?: unknown }) : null;
    return typeof v?.at === "number" ? v.at + holdTTL(v.watch) : null;
  } catch {
    return null;
  }
}

/** The send that set the card's current hold, if any. */
function pendingSend(cardId: string): string | undefined {
  const mem = pendingMemory.get(cardId);
  if (mem) return mem.send;
  try {
    const raw = window.localStorage.getItem(PENDING_PREFIX + cardId);
    const v = raw ? (JSON.parse(raw) as { send?: unknown }) : null;
    return typeof v?.send === "string" ? v.send : undefined;
  } catch {
    return undefined;
  }
}

// How many frames focusField keeps revealing before it gives up: every
// container layer (the validator allows nesting 12 deep, MaxDepth in
// internal/genui/spec.go) mounts only after the one around it opens, and a
// layer can take a frame to commit and another to open.
const REVEAL_FRAMES = 2 * 12 + 2;

// A held send that never reached the server (detail: the card's store id).
const UNSENT_EVENT = "genui:unsent";


// A held send the server proved landed (detail: the card's store id).
const LANDED_EVENT = "genui:landed";

/**
 * The chat proved a held send landed (a stored copy beyond what it knew of
 * when it sent). The hold is marked, not dropped: it ends once the card's
 * transcript shows the answer it was held for (loadPending), so a card whose
 * transcript has not caught up does not open for a duplicate answer, and an
 * answer that reads exactly like the one before it (a resend that changed
 * only a password) still ends it. The card that sent may have unmounted
 * (virtualized transcript), so the mark is stored, and the mounted instance
 * is told.
 */
function landedHeld(storeId: string, send: string) {
  if (pendingSend(storeId) !== send) return;
  const held = pendingWatch(storeId);
  if (held && !held.bySubmission) forgetInput(storeId, held.id);
  const mem = pendingMemory.get(storeId);
  if (mem) pendingMemory.set(storeId, { ...mem, landed: true });
  try {
    const v = pendingStored(storeId);
    if (v?.send === send) putDraft(PENDING_PREFIX + storeId, JSON.stringify({ ...v, landed: true }));
  } catch {
    // Convenience only, like the hold itself.
  }
  window.dispatchEvent(new CustomEvent(LANDED_EVENT, { detail: storeId }));
}

/** The server proved a held send never arrived: release that send's hold. */
function releaseHeld(storeId: string, send: string) {
  // Only this send's own hold: one the user unlocked (and perhaps replaced
  // with a newer send) is not this verdict's to release.
  if (pendingSend(storeId) !== send) return;
  // The instance that sent may have unmounted (virtualized transcript):
  // clear the stored hold, and tell whichever instance is mounted now.
  savePending(storeId, null);
  markDraftSent(storeId, "");
  window.dispatchEvent(new CustomEvent(UNSENT_EVENT, { detail: storeId }));
}

export default function GenerativeCard(props: GenerativeCardProps) {
  const { spec, superseded } = props;
  const [expanded, setExpanded] = useState(false);
  if (superseded && !expanded) {
    return (
      <div
        data-testid="genui-card"
        data-card-id={props.cardId}
        data-state="superseded"
        className="flex items-center gap-2 rounded-[var(--radius-lg)] border border-[var(--color-border)] px-3 py-2 text-[0.75rem] text-[var(--color-text-muted)]"
      >
        <span aria-hidden>◧</span>
        <span className="min-w-0 flex-1 truncate">
        {rich("{0} · replaced by an updated card below", spec.title)}
      </span>
        <button type="button" className="underline hover:text-[var(--color-text-primary)]" onClick={() => setExpanded(true)}>
          {tr("Show")}
        </button>
      </div>
    );
  }
  return <CardBody {...props} />;
}

function CardBody({
  cardId,
  spec,
  variant,
  submission,
  reply,
  superseded,
  readOnly,
  retired,
  storageScope,
  occurrence,
  onSubmit,
  onResumeHeld,
  autoSubmit,
  onPauseAutoSubmit,
  onAutoSubmitDue,
}: GenerativeCardProps) {
  const genUiCtx = useContext(GenUiContext);
  // The key this card's draft and pending hold are stored under.
  const occId = occurrence ? `${cardId}#${occurrence}` : cardId;
  const storeId = storageScope ? `${storageScope}:${occId}` : occId;
  // An unsent draft wins over the submitted values: it is an edit of that
  // submission in progress, so the card reopens for editing.
  // The ids the server vaults this card's answers under (storedFormKey).
  const passwordIds = useMemo(() => passwordFieldIds(spec), [spec]);
  const [initialDraft] = useState(() =>
    readOnly ? null : loadDraft(storeId, answerKeyOf(submission, reply), storedAnswerKeyOf(submission, reply, passwordIds)),
  );
  const [values, setValuesState] = useState<Values>(() =>
    normalizeValues(spec, initialDraft?.values ?? (submission ? submission.values : null)),
  );
  const [epoch, setEpoch] = useState(0);
  const replaceValues = (v: Values) => {
    setValuesState(v);
    setEpoch((e) => e + 1);
  };
  const [editing, setEditing] = useState(() => !!submission && initialDraft !== null);
  const [sending, setSending] = useState<string | null>(null);
  const [showErrors, setShowErrors] = useState(false);
  const [confirming, setConfirming] = useState<Action | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  // Server-sent field_errors stay until the user edits that field.
  const [clearedServerErrors, setClearedServerErrors] = useState<Set<string>>(() => new Set(initialDraft?.cleared ?? []));
  // The same set, readable when a draft is saved (setField updates both).
  const clearedRef = useRef(clearedServerErrors);
  useEffect(() => {
    clearedRef.current = clearedServerErrors;
  }, [clearedServerErrors]);
  const rootRef = useRef<HTMLDivElement | null>(null);

  // The card locks on the TRANSCRIPT's submission, never optimistically: a
  // send that was refused (a rejected queue request, an upload failure) must
  // leave the card editable and its draft intact. When a new submission
  // lands (first send, or an edit resent), adopt its values and drop the
  // draft.
  // A quick reply answers the card as surely as a submit does: both lock it.
  const submittedAction = submission?.actionId ?? reply?.actionId ?? null;
  // Keyed by the transcript message, not the payload: resending identical
  // values is a new submission and must lock the card again.
  const submissionKey = submission
    ? `s\u0000${submission.messageId ?? ""}\u0000${submission.actionId}\u0000${valuesKey(submission.values)}`
    : reply
      ? `r\u0000${reply.messageId ?? ""}\u0000${reply.actionId}`
      : "";
  const answerKey = answerKeyOf(submission, reply);
  const answerKeyRef = useRef(answerKey);
  useEffect(() => {
    answerKeyRef.current = answerKey;
  }, [answerKey]);
  // The same answer in the form the server stores it (storedAnswerKeyOf):
  // what a hold's `heldAs` and a draft's `sent` marker are compared with.
  const storedKey = storedAnswerKeyOf(submission, reply, passwordIds);
  const storedKeyRef = useRef(storedKey);
  useEffect(() => {
    storedKeyRef.current = storedKey;
  }, [storedKey]);
  const [seenSubmission, setSeenSubmission] = useState(submissionKey);
  // The answer (values, not message) last seen, to tell a transcript reload
  // re-numbering the same answer from a new one.
  const [seenAnswerKey, setSeenAnswerKey] = useState(answerKey);
  // The message id of the answer last seen, to tell a rollback (a withdrawn
  // resend uncovers an OLDER message) from a new answer with the same values.
  const [seenMessageId, setSeenMessageId] = useState<number | null>(submission?.messageId ?? reply?.messageId ?? null);
  const submissionKeyRef = useRef(submissionKey);
  useEffect(() => {
    submissionKeyRef.current = submissionKey;
  }, [submissionKey]);
  // An accepted submit that has not reached the transcript yet — a message
  // queued behind a running turn is accepted but not echoed until that turn
  // ends. Actions stay disabled so a second click cannot queue a duplicate.
  // Kept in localStorage too: the transcript is virtualized (an off-screen
  // card unmounts), and a remount must not re-enable a button whose message
  // is still queued.
  const [awaiting, setAwaitingState] = useState<string | null>(() =>
    readOnly ? null : loadPending(storeId, answerKey, storedKey),
  );
  const setAwaiting = useCallback(
    (a: string | null, send?: string) => {
      setAwaitingState(a);
      if (!readOnly) savePending(storeId, a, answerKeyRef.current, send);
    },
    [storeId, readOnly],
  );
  const heldOnReId =
    seenSubmission !== submissionKey &&
    seenAnswerKey === answerKey &&
    !!(submission || reply) &&
    !readOnly &&
    loadPending(storeId, answerKey, storedKey) !== null &&
    pendingWatch(storeId) !== null;
  if (heldOnReId) {
    // The same answer under a new message id (a transcript reload numbers
    // every message afresh) while a send the chat queued is still held
    // against it. The same answer is no proof that send arrived, so the
    // edit, its values and the hold stand as they are (a smaller id is not a
    // rollback either) until the chat reports the send landed, which ends
    // both. A direct send's hold has no queue watch: the same answer
    // arriving is its own echo, and the usual arrival handles it.
    setSeenSubmission(submissionKey);
    setSeenMessageId(submission?.messageId ?? reply?.messageId ?? null);
  } else if (seenSubmission !== submissionKey) {
    setSeenSubmission(submissionKey);
    setSeenAnswerKey(answerKey);
    // The transcript can move BACK to an earlier answer: a resend from
    // "Edit and resend" was refused and its optimistic message withdrawn. If
    // the stored draft was typed against the answer now current, it is that
    // unsent edit — restore it and reopen editing, so the changes are not
    // replaced by the older values.
    // A card's first answer withdrawn (no answer left at all) is a rollback
    // too: the edits typed before it was sent must come back.
    const withdrawn = !submission && !reply && seenSubmission !== "";
    const rolledBack =
      withdrawn ||
      (!!submission && submission.messageId !== undefined && seenMessageId !== null && submission.messageId < seenMessageId);
    // A hold still waiting on this answer outlives the new message (one
    // whose answer reads exactly like it is not proof the held send landed).
    // Any other hold is stale against the new answer (loadPending drops
    // this tab's copy of it).
    const heldNow = readOnly ? null : loadPending(storeId, answerKey, storedKey);
    if (submission || reply) {
      setEditing(false);
      setAwaitingState(heldNow);
      // A confirmation opened before this answer arrived (from another tab,
      // say) belongs to an edit session that is over; so does a "Not sent"
      // notice from an earlier attempt — the answer is in now.
      setConfirming(null);
      setNotice(null);
      // The draft is NOT deleted here: an optimistic answer can still be
      // refused and vanish, and the user's values must survive that. A draft
      // records the answer it was typed against, so once this answer holds,
      // the next load finds it stale and drops it.
      // The stored hold stays for a tab whose transcript has not caught up.
      // One held for an answer that reads exactly like this one still holds:
      // a new message with the same answer is not proof that it is the held
      // send's, so that hold ends when the chat reports the send landed.
    }
    // Either kind of answer counts: a refused quick reply withdrawn over an
    // older submission is a rollback too.
    setSeenMessageId(submission?.messageId ?? reply?.messageId ?? null);
    const edit = rolledBack && !readOnly ? peekDraft(storeId) : null;
    if (
      edit &&
      edit.after === keyDigest(answerKey) &&
      !draftSpent(storeId, edit, answerKey, storedKey)
    ) {
      replaceValues(normalizeValues(spec, edit.values));
      // Editing is a mode of an answered card; with none left it is just open.
      setEditing(!!submission || !!reply);
      setClearedServerErrors(new Set(edit.cleared ?? []));
    } else if (submission) {
      replaceValues(normalizeValues(spec, submission.values));
    } else if (reply) {
      // A quick reply sends only its fixed text: show what a reload would
      // (the defaults), not edits that were never sent.
      replaceValues(normalizeValues(spec, null));
    }
  }
  const locked = !!readOnly || !!retired || !!superseded || (submittedAction !== null && !editing);
  const baseFieldsLocked = locked || awaiting !== null || sending !== null;

  const effectiveAutoSubmit =
    autoSubmit !== undefined ? autoSubmit : (genUiCtx.autoSubmits?.get(cardId) ?? null);
  const effectivePauseHandler = onPauseAutoSubmit ?? genUiCtx.onPauseAutoSubmit;
  const effectiveDueHandler = onAutoSubmitDue ?? genUiCtx.onAutoSubmitDue;
  const [localPausedKey, setLocalPausedKey] = useState<string | null>(null);
  const [localFiredKey, setLocalFiredKey] = useState<string | null>(null);
  const pauseSentRef = useRef<string | null>(null);
  const autoSubmitKey = effectiveAutoSubmit
    ? `${cardId}:${effectiveAutoSubmit.id ?? effectiveAutoSubmit.deadline_ms}`
    : "";
  const [autoSubmitNowMs, setAutoSubmitNowMs] = useState<number>(() => Date.now());
  const [anchoredDeadline, setAnchoredDeadline] = useState<{ key: string; ms: number } | null>(null);
  if (autoSubmitKey !== "" && effectiveAutoSubmit && anchoredDeadline?.key !== autoSubmitKey) {
    const anchoredMs =
      typeof effectiveAutoSubmit.client_deadline_ms === "number"
        ? effectiveAutoSubmit.client_deadline_ms
        : typeof effectiveAutoSubmit.remaining_ms === "number"
          ? autoSubmitNowMs + Math.max(0, effectiveAutoSubmit.remaining_ms)
          : effectiveAutoSubmit.deadline_ms;
    setAnchoredDeadline({ key: autoSubmitKey, ms: anchoredMs });
  }
  const effectiveDeadlineMs = !effectiveAutoSubmit
    ? 0
    : typeof effectiveAutoSubmit.client_deadline_ms === "number"
      ? effectiveAutoSubmit.client_deadline_ms
      : anchoredDeadline?.key === autoSubmitKey
        ? anchoredDeadline.ms
        : typeof effectiveAutoSubmit.remaining_ms === "number"
          ? autoSubmitNowMs + Math.max(0, effectiveAutoSubmit.remaining_ms)
          : effectiveAutoSubmit.deadline_ms;

  const autoSubmitStatus =
    !effectiveAutoSubmit || readOnly || baseFieldsLocked || submittedAction !== null
      ? null
      : localFiredKey === autoSubmitKey || effectiveAutoSubmit.status === "fired"
        ? "fired"
        : effectiveAutoSubmit.status === "pending" && localPausedKey === autoSubmitKey
          ? "paused"
          : effectiveAutoSubmit.status;

  const remainingAutoSubmitMs = effectiveAutoSubmit ? effectiveDeadlineMs - autoSubmitNowMs : 0;
  const remainingAutoSubmitSec = Math.max(0, Math.ceil(remainingAutoSubmitMs / 1000));
  const autoSubmitSubmitting =
    !baseFieldsLocked &&
    submittedAction === null &&
    (autoSubmitStatus === "fired" || (autoSubmitStatus === "pending" && remainingAutoSubmitMs <= 0));
  const fieldsLocked = baseFieldsLocked || autoSubmitSubmitting;

  const pauseAutoSubmit = useCallback(() => {
    if (!effectiveAutoSubmit || effectiveAutoSubmit.status !== "pending" || autoSubmitSubmitting) return;
    const key = `${cardId}:${effectiveAutoSubmit.id ?? effectiveAutoSubmit.deadline_ms}`;
    setLocalPausedKey(key);
    if (pauseSentRef.current === key) return;
    pauseSentRef.current = key;
    if (effectivePauseHandler) {
      void Promise.resolve(effectivePauseHandler(cardId)).then((resStatus) => {
        if (resStatus === "fired") {
          setLocalPausedKey((cur) => (cur === key ? null : cur));
          setLocalFiredKey(key);
          effectiveDueHandler?.(cardId);
        } else if (resStatus === "cancelled" || resStatus === "error") {
          setLocalPausedKey((cur) => (cur === key ? null : cur));
          if (resStatus === "error") pauseSentRef.current = null;
        }
      });
    } else if (storageScope && !readOnly) {
      void fetch(
        `/api/chat/conversations/${encodeURIComponent(storageScope)}/autosubmit/pause`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ call_id: cardId }),
        },
      )
        .then(async (res) => {
          if (!res.ok) {
            setLocalPausedKey((cur) => (cur === key ? null : cur));
            pauseSentRef.current = null;
            return;
          }
          const body = (await res.json().catch(() => null)) as {
            ui_autosubmits?: UIAutoSubmitState[];
          } | null;
          const rows = Array.isArray(body?.ui_autosubmits) ? body.ui_autosubmits : [];
          const matched = rows.find((r) => r?.call_id === cardId) ?? rows[0];
          if (matched?.status === "fired") {
            setLocalPausedKey((cur) => (cur === key ? null : cur));
            setLocalFiredKey(key);
            effectiveDueHandler?.(cardId);
          } else if (!matched || matched.status !== "paused") {
            setLocalPausedKey((cur) => (cur === key ? null : cur));
            pauseSentRef.current = null;
          }
        })
        .catch(() => {
          setLocalPausedKey((cur) => (cur === key ? null : cur));
          pauseSentRef.current = null;
        });
    }
  }, [
    autoSubmitSubmitting,
    cardId,
    effectiveAutoSubmit,
    effectiveDueHandler,
    effectivePauseHandler,
    readOnly,
    storageScope,
  ]);

  const dueNotifiedRef = useRef<string | null>(null);
  useEffect(() => {
    if (autoSubmitStatus !== "pending" || !effectiveAutoSubmit) return;
    const tick = () => {
      const now = Date.now();
      setAutoSubmitNowMs(now);
      if (now >= effectiveDeadlineMs && dueNotifiedRef.current !== autoSubmitKey) {
        dueNotifiedRef.current = autoSubmitKey;
        effectiveDueHandler?.(cardId);
      }
    };
    tick();
    const id = window.setInterval(tick, 250);
    return () => window.clearInterval(id);
  }, [autoSubmitStatus, autoSubmitKey, cardId, effectiveAutoSubmit, effectiveDeadlineMs, effectiveDueHandler]);

  // The queue row the stored hold is watched by. A sending tab writes the
  // hold before its POST and the watch after the server queues it: two
  // storage events, the second changing nothing else here, and the resume
  // below must still run for it.
  const [heldWatch, setHeldWatch] = useState<string | null>(() =>
    readOnly ? null : (pendingWatch(storeId)?.id ?? null),
  );
  // Another tab holding (or releasing) this card: storage events reach every
  // other tab, so the same card open twice cannot queue the same answer twice.
  useEffect(() => {
    if (readOnly) return;
    const key = PENDING_PREFIX + storeId;
    const onStorage = (e: StorageEvent) => {
      if (e.key !== key && e.key !== null) return;
      // This tab's in-memory copy is stale once another tab wrote the key.
      pendingMemory.delete(storeId);
      setAwaitingState(loadPending(storeId, answerKeyRef.current, storedKeyRef.current));
      setHeldWatch(pendingWatch(storeId)?.id ?? null);
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [storeId, readOnly]);

  // The stored-form key of the answer a message carries (a hold's heldAs).
  const heldAsOf = (message: string) =>
    storedAnswerKeyOf(parseSubmissionMessage(message), parseReplyMessage(message), passwordIds);

  // A hold restored from an earlier page load lost the in-page watcher that
  // would release it if its queue row were removed: resume that watch.
  useEffect(() => {
    if (!awaiting || readOnly || !onResumeHeld) return;
    const held = pendingWatch(storeId);
    if (!held || held.send.startsWith(`${PAGE_LOAD}-`)) return;
    const { send, watch } = held;
    onResumeHeld(
      watch.conv,
      held.id,
      () => releaseHeld(storeId, send),
      () => pendingSend(storeId) === send,
      () => landedHeld(storeId, send),
      held.bySubmission,
    );
    // The resume is keyed by the held send and its watch (heldWatch);
    // onResumeHeld is re-created every render and dedupes by queue row
    // itself.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [awaiting, heldWatch, storeId, readOnly]);

  // A Retry of this card's answer sent while the card was scrolled out of
  // the transcript left its hold with the chat; the card takes it over now,
  // so its actions stay held (and watched) until the retried answer lands.
  useEffect(() => {
    if (readOnly) return;
    const r = takeRetryHold(cardId);
    if (!r) return;
    const send = nextSendId();
    savePending(storeId, r.actionId, answerKeyRef.current, send, heldAsOf(r.message));
    notePendingWatch(storeId, send, { conv: r.conv, input: r.sid });
    // The hold was just taken from the chat's retry store (an external
    // system), and the card must show it held in the same commit.
    // oxlint-disable-next-line react/set-state-in-effect
    setAwaitingState(r.actionId);
    onResumeHeld?.(
      r.conv,
      r.sid,
      () => releaseHeld(storeId, send),
      () => pendingSend(storeId) === send,
      () => landedHeld(storeId, send),
    );
    // Once per mount; the hold is then the card's own.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cardId, readOnly]);

  // A hold lasts PENDING_TTL_MS. Checked only on load, one that expired while
  // the card stayed mounted (its sender gone after a reload, the answer lost)
  // would lock the card for good: re-check it when it is due.
  useEffect(() => {
    if (!awaiting || readOnly) return;
    const due = pendingExpiry(storeId);
    if (due === null) return;
    const timer = window.setTimeout(
      () => setAwaitingState(loadPending(storeId, answerKeyRef.current, storedKeyRef.current)),
      Math.max(0, due - Date.now()) + 1000,
    );
    return () => window.clearTimeout(timer);
  }, [awaiting, storeId, readOnly]);

  useEffect(() => {
    if (!awaiting) return;
    const onUnsent = (e: Event) => {
      if ((e as CustomEvent<string>).detail !== storeId) return;
      setAwaitingState(null);
      setNotice(tr("Not sent. Try again."));
    };
    window.addEventListener(UNSENT_EVENT, onUnsent);
    return () => window.removeEventListener(UNSENT_EVENT, onUnsent);
  }, [awaiting, storeId]);

  // The held send landed (landedHeld). Nothing to tell the user: the hold
  // ends now if the transcript shows the answer it was held for, and
  // otherwise when it does (a new answer arriving ends any hold).
  // An edit that was the held send's ends with it: the answer it was typed
  // as is in, so the card shows that answer, answered, as a remount would.
  const endSentEdit = useRef(() => {});
  useEffect(() => {
    endSentEdit.current = () => {
      if (!editing || (!submission && !reply)) return;
      setEditing(false);
      setShowErrors(false);
      replaceValues(normalizeValues(spec, submission?.values ?? null));
      saveDraft(storeId, null);
      clearedRef.current = new Set();
      setClearedServerErrors(clearedRef.current);
    };
  });
  useEffect(() => {
    if (!awaiting) return;
    const onLanded = (e: Event) => {
      if ((e as CustomEvent<string>).detail !== storeId) return;
      const held = loadPending(storeId, answerKeyRef.current, storedKeyRef.current);
      setAwaitingState(held);
      if (held === null) endSentEdit.current();
    };
    window.addEventListener(LANDED_EVENT, onLanded);
    return () => window.removeEventListener(LANDED_EVENT, onLanded);
  }, [awaiting, storeId]);

  const setValues = useCallback(
    (fn: (v: Values) => Values) => {
      pauseAutoSubmit();
      setValuesState((prev) => {
        const next = fn(prev);
        if (!readOnly) {
          const safe = { ...next };
          walkInputs(spec.components, (c) => {
            if (c.id && c.type === "text_input" && c.format === "password") {
              delete safe[c.id];
            } else if (c.id && c.type === "repeater" && Array.isArray(safe[c.id])) {
              const pwIds = new Set<string>();
              walkInputs(children(c, "fields"), (fc) => {
                if (fc.id && fc.type === "text_input" && fc.format === "password") {
                  pwIds.add(fc.id);
                }
              });
              if (pwIds.size > 0) {
                safe[c.id] = (safe[c.id] as Values[]).map((row) => {
                  if (!row || typeof row !== "object") return row;
                  const copy = { ...row };
                  for (const pid of pwIds) delete copy[pid];
                  return copy;
                });
              }
            }
          });
          saveDraft(storeId, safe, answerKeyRef.current, clearedRef.current);
        }
        return next;
      });
    },
    [pauseAutoSubmit, storeId, readOnly, spec.components],
  );

  const setField = useCallback(
    (id: string, v: unknown, item?: ItemCtx) => {
      const path = item ? `${item.repeater}[${item.index}].${id}` : id;
      setNotice(null);
      const n = new Set(clearedRef.current).add(path);
      // Editing an item also answers an error on the repeater as a whole
      // ("lines"), which a fixed-size repeater could otherwise never clear.
      // A separate key, so sibling items' errors stay.
      if (item) n.add(`${item.repeater}\u0000root`);
      clearedRef.current = n;
      setClearedServerErrors(n);
      setValues((prev) => {
        if (!item) return { ...prev, [id]: v };
        const arr = Array.isArray(prev[item.repeater]) ? [...(prev[item.repeater] as Values[])] : [];
        arr[item.index] = { ...(arr[item.index] ?? {}), [id]: v };
        return { ...prev, [item.repeater]: arr };
      });
    },
    [setValues],
  );

  const { values: submitValues, errors: liveErrors, visible } = useMemo(() => collect(spec, values), [spec, values]);

  // A server error clears when its field is edited, or — for a repeater
  // field — when the repeater itself changes shape (add / duplicate /
  // remove re-index the items, so "lines[2].cpm" no longer names the row
  // the agent meant).
  const serverErrorCleared = useCallback(
    (field: string) =>
      clearedServerErrors.has(field) ||
      (field.includes("[") ? clearedServerErrors.has(field.split("[")[0]) : clearedServerErrors.has(`${field}\u0000root`)),
    [clearedServerErrors],
  );

  const errors = useMemo(() => {
    const out: Record<string, string> = {};
    if (!locked) {
      for (const fe of spec.field_errors ?? []) {
        if (!serverErrorCleared(fe.field) && typeof fe.message === "string") out[fe.field] = fe.message;
      }
    }
    if (showErrors && !locked) Object.assign(out, liveErrors);
    return out;
  }, [spec.field_errors, serverErrorCleared, showErrors, liveErrors, locked]);

  const focusField = useCallback((path: string) => {
    const root = rootRef.current;
    if (!root) return;
    const sel = `[data-genui-field="${CSS.escape(path)}"]`;
    // A field inside an inactive tab is not mounted; ask the tabs to reveal it.
    // Tabs, collapsed sections and closed repeater items listen and open.
    // Containers can nest (a collapsed section inside an inactive tab): the
    // inner one only mounts after the outer opens, so the event is sent
    // again each frame until the field is in the DOM.
    const reveal = () => root.dispatchEvent(new CustomEvent("genui:reveal", { detail: path }));
    reveal();
    let tries = 0;
    const find = () => {
      const el = root.querySelector<HTMLElement>(sel);
      if (!el) {
        if (++tries < REVEAL_FRAMES) {
          reveal();
          window.requestAnimationFrame(find);
        }
        return;
      }
      el.scrollIntoView?.({ block: "center", behavior: "smooth" });
      el.querySelector<HTMLElement>("input,select,textarea,button")?.focus({ preventScroll: true });
    };
    window.requestAnimationFrame(find);
  }, []);

  const ctx = useMemo<CardCtx>(
    // Fields freeze while an answer is on its way too (sending, or held
    // until it reaches the transcript): an edit made then would be typed
    // against the answer being replaced and lost when it lands.
    () => ({ cardId, values, locked: fieldsLocked, errors, setField, setValues, focusField, visible, epoch }),
    [cardId, values, fieldsLocked, errors, setField, setValues, focusField, visible, epoch],
  );

  const scope = scopeFor(values);
  const defaults = useMemo(() => initialValues(spec), [spec]);
  const isModified = useMemo(() => JSON.stringify(values) !== JSON.stringify(defaults), [values, defaults]);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const copyTimerRef = useRef<number | null>(null);
  useEffect(
    () => () => {
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
    },
    [],
  );

  const resetCard = useCallback(() => {
    pauseAutoSubmit();
    const next = initialValues(spec);
    replaceValues(next);
    clearedRef.current = new Set();
    setClearedServerErrors(clearedRef.current);
    if (!readOnly) {
      saveDraft(storeId, editing ? next : null, answerKeyRef.current, clearedRef.current);
    }
    setShowErrors(false);
    setNotice(null);
    setConfirming(null);
  }, [pauseAutoSubmit, spec, readOnly, storeId, editing]);

  const send = async (action: Action) => {
    if (!onSubmit) return;
    // A direct send resolves only after the whole turn streams, by which
    // time its message has usually echoed (and cleared any hold). Hold only
    // if the transcript has not moved on since the click.
    const keyAtClick = submissionKeyRef.current;
    setConfirming(null);
    setNotice(null);
    setSending(action.id);
    try {
      const message =
        action.kind === "message"
          ? buildReplyMessage(cardId, action.id, str(action.message))
          : buildSubmissionMessage(cardId, action.id, submitValues);
      const bytes = submissionBytes(message);
      if (bytes > MAX_SUBMISSION_BYTES) {
        setNotice(
          tr("Too large to send ({0} KB; the chat takes up to {1} KB). Shorten the longest list.", [Math.ceil(bytes / 1024).toLocaleString(getLanguage()), (MAX_SUBMISSION_BYTES / 1024).toLocaleString(getLanguage())]),
        );
        return;
      }
      // In stored form (storedAnswerKeyOf), as the transcript will hold it.
      const sentKey =
        action.kind === "message"
          ? answerKeyOf(null, { cardId, actionId: action.id, text: "" })
          : storedAnswerKeyOf({ cardId, actionId: action.id, values: submitValues }, null, passwordIds);
      if (!readOnly) markDraftSent(storeId, sentKey);
      await deliver(message, action.id, keyAtClick);
    } catch {
      if (!readOnly) markDraftSent(storeId, "");
      setNotice(tr("Could not send. Try again."));
    } finally {
      setSending(null);
    }
  };

  // Sends a built message under a hold, and returns how to take that hold
  // back. Shared by a click and by a Retry of this card's answer (RESEND_EVENT),
  // so a retried answer holds the card exactly as the original did.
  const deliver = async (message: string, actionId: string, keyAtClick: string, model?: string): Promise<void> => {
    if (!onSubmit) return;
    const sendId = nextSendId();
    // Publish the hold before the send, not after: a direct send resolves
    // only once its whole turn has run, and the same card open in another
    // tab must lock now (storage events reach it), or a click there could
    // queue a duplicate. Refused (or thrown), it is taken back below.
    if (!readOnly) savePending(storeId, actionId, answerKeyRef.current, sendId, heldAsOf(message));
    const release = () => {
      if (!readOnly && pendingSend(storeId) === sendId) savePending(storeId, null);
    };
    // The send's input_id: the one its answer's last unlanded send had, or
    // a new one (inputFor).
    const stored = keyDigest(storedFormKey(message, passwordIds));
    let inputId = readOnly ? crypto.randomUUID() : inputFor(storeId, message, stored);
    if (!readOnly) keepInput(storeId, inputId, message, stored);
    try {
      // What the chat has said of the send so far: it ran, or it never ran.
      // Neither yet, once onSubmit resolves, is a send it still follows.
      let settled: "landed" | "unsent" | null = null;
      const onUnsent = () => {
        settled = "unsent";
        if (!readOnly) releaseHeld(storeId, sendId);
      };
      const onHeld = (conv: string, sid: string) => {
        if (!readOnly) notePendingWatch(storeId, sendId, { conv, input: sid });
      };
      const stillHeld = () => !readOnly && pendingSend(storeId) === sendId;
      const card = {
        inputId,
        onInputId: (fresh: string) => {
          inputId = fresh;
          if (!readOnly) keepInput(storeId, fresh, message, stored);
        },
        onLanded: () => {
          settled = "landed";
          if (!readOnly) landedHeld(storeId, sendId);
          forgetInput(storeId, inputId);
        },
      };
      // The model goes along only on a resend that switches models; a click
      // sends on the selected model, as it always has.
      const accepted = await onSubmit(message, onUnsent, onHeld, stillHeld, model, card);
      if (accepted === false) {
        release();
        // A rollback before this may have shown the hold just released.
        setAwaitingState(readOnly ? null : loadPending(storeId, answerKeyRef.current, storedKeyRef.current));
        if (!readOnly) markDraftSent(storeId, "");
        setNotice(tr("Not sent. Try again."));
      } else if (settled === "landed") {
        // It ran: its hold lasts only until the transcript shows the answer
        // (at once, if it already does), even one that reads exactly like
        // the answer before it.
        if (submissionKeyRef.current === keyAtClick && !readOnly) {
          const held = loadPending(storeId, answerKeyRef.current, storedKeyRef.current);
          setAwaitingState(held);
          // Spent already: the answer on screen reads exactly like it (a
          // resend that changed only a password). The edit it was typed in
          // is over, as when the chat reports a held send landed.
          if (held === null) endSentEdit.current();
        }
      } else if (settled === "unsent") {
        // Released already (UNSENT_EVENT shows the notice).
      } else if (submissionKeyRef.current === keyAtClick) {
        // Hold the actions until the message reaches the transcript (a
        // queued message is accepted long before it is echoed), so a second
        // click cannot queue a duplicate — quick replies included.
        setAwaiting(actionId, sendId);
      }
    } catch (err) {
      release();
      throw err;
    }
  };


  // Retry on this card's failed answer: the chat hands the message back here
  // so it is sent with this card's hold and queue watch (a Retry the server
  // queues must not leave the card open for a duplicate). Only the card that
  // owns the id answers (an older, read-only occurrence never does).
  const deliverRef = useRef(deliver);
  useEffect(() => {
    deliverRef.current = deliver;
  });
  useEffect(() => {
    if (readOnly) return;
    const onResend = (e: Event) => {
      const d = (e as CustomEvent<ResendDetail>).detail;
      if (!d || d.handled || d.cardId !== cardId) return;
      d.handled = true;
      d.done = deliverRef.current(d.message, d.actionId, submissionKeyRef.current, d.model).catch(() => {
        setNotice(tr("Could not send. Try again."));
      });
    };
    window.addEventListener(RESEND_EVENT, onResend);
    return () => window.removeEventListener(RESEND_EVENT, onResend);
  }, [cardId, readOnly]);

  // Every path that blocks a validated submit: the live checks, plus server
  // field_errors the user has not edited yet (a value the agent just reported
  // as failing a live-system check must be changed before it is resent).
  const blockingPaths = () => {
    const paths = Object.keys(liveErrors);
    for (const fe of spec.field_errors ?? []) {
      // Only a field the user can still see and fix may block.
      if (visible.has(fe.field) && !serverErrorCleared(fe.field) && !paths.includes(fe.field)) paths.push(fe.field);
    }
    return paths;
  };

  /** Runs the action's gates; true when it may proceed. */
  const passesGates = (action: Action): boolean => {
    if (!isVisible(action, scope)) return false;
    if (action.kind === "reset" && !isModified) return false;
    if (typeof action.disabled_if === "string" && truthy(evaluateSafe(action.disabled_if, scope, false))) return false;
    const isSubmit = !action.kind || action.kind === "submit";
    if (isSubmit && action.validate !== false) {
      const paths = blockingPaths();
      if (paths.length > 0) {
        setShowErrors(true);
        setNotice(tCount(paths.length, "Fix 1 field to continue.", "Fix {0} fields to continue."));
        focusField(paths[0]);
        return false;
      }
    }
    return true;
  };

  const runAction = (action: Action) => {
    if (action.kind === "reset") {
      if (!isModified) return;
      resetCard();
      return;
    }
    if (action.kind === "copy") {
      const text = renderActionTemplate(str(action.message), submitValues, MAX_SUBMISSION_BYTES + 1);
      const bytes = submissionBytes(text);
      if (bytes > MAX_SUBMISSION_BYTES) {
        setCopiedId(null);
        setNotice(
          tr("Too large to copy ({0} KB; max {1} KB). Shorten the longest list.", [Math.ceil(bytes / 1024).toLocaleString(getLanguage()), (MAX_SUBMISSION_BYTES / 1024).toLocaleString(getLanguage())]),
        );
        return;
      }
      setNotice(null);
      void copyText(text).then((ok) => {
        if (!ok) {
          setCopiedId(null);
          setNotice(tr("Could not copy. Try again."));
          return;
        }
        setCopiedId(action.id);
        if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = window.setTimeout(() => setCopiedId((cur) => (cur === action.id ? null : cur)), 2000);
      });
      return;
    }
    void send(action);
  };

  const onAction = (action: Action) => {
    const isLocal = action.kind === "copy" || action.kind === "reset";
    if (!isLocal && autoSubmitSubmitting) return;
    if (action.kind !== "copy") pauseAutoSubmit();
    if (!passesGates(action)) return;
    if (typeof action.confirm === "string" && action.confirm.trim()) {
      setConfirming(action);
      return;
    }
    runAction(action);
  };

  // The card stays editable while the confirmation is open, so the gates run
  // again on the values actually being sent.
  const onConfirm = (action: Action) => {
    // Another tab may have sent from this card while the confirmation was
    // open: its hold turns the buttons off here too, Yes included.
    const held = awaiting ?? (readOnly ? null : loadPending(storeId, answerKeyRef.current, storedKeyRef.current));
    if (held) {
      setAwaitingState(held);
      setConfirming(null);
      return;
    }
    if (!passesGates(action)) {
      setConfirming(null);
      return;
    }
    setConfirming(null);
    runAction(action);
  };

  const actions = (spec.actions ?? []).filter((a) => isVisible(a, scope));
  // A confirmation whose action has since become hidden (its visible_if no
  // longer holds) closes rather than offering a Yes for an unavailable action.
  // So does one opened before another tab's send put this card on hold.
  const confirmingVisible = confirming && !awaiting && isVisible(confirming, scope) ? confirming : null;
  const hasUsableFooterReset =
    !locked &&
    !awaiting &&
    sending === null &&
    actions.some(
      (a) =>
        a.kind === "reset" &&
        !(typeof a.disabled_if === "string" && truthy(evaluateSafe(a.disabled_if, scope, false))),
    );
  const showHeaderReset = !fieldsLocked && !confirmingVisible && isModified && !hasUsableFooterReset;
  // Discard it outright, so it does not silently return if the action shows again.
  if (confirming && !confirmingVisible) setConfirming(null);
  // Keyboard focus follows the confirmation: the action row it replaces
  // unmounts the focused button, so focus moves to Yes when it opens and
  // back to the originating action when the user backs out.
  const confirmId = confirmingVisible?.id ?? null;
  const confirmYesRef = useRef<HTMLButtonElement | null>(null);
  // The action's own confirm text describes the inline confirm, so a screen
  // reader reads it with the focused Yes button (QA #2102).
  const confirmTextId = useId();
  const refocusRef = useRef<string | null>(null);
  useEffect(() => {
    if (confirmId) {
      confirmYesRef.current?.focus();
      return;
    }
    const back = refocusRef.current;
    refocusRef.current = null;
    if (back) rootRef.current?.querySelector<HTMLElement>(`[data-action-id="${CSS.escape(back)}"]`)?.focus();
  }, [confirmId]);
  const backOut = () => {
    refocusRef.current = confirming?.id ?? null;
    setConfirming(null);
  };
  // Escape backs out from anywhere in the card while the confirmation is
  // open: the fields stay editable, so focus may be in one of them. Unless
  // something nearer the focus used it; one the Customize panel passed on
  // is the confirmation's (escapeLayers.ts).
  const backOutRef = useRef(backOut);
  useEffect(() => {
    backOutRef.current = backOut;
  });
  useEffect(() => {
    const root = rootRef.current;
    if (!confirmId || !root) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !escapeUsed(e)) {
        e.preventDefault();
        backOutRef.current();
      }
    };
    root.addEventListener("keydown", onKey);
    return () => root.removeEventListener("keydown", onKey);
  }, [confirmId]);

  const sentLabel = submittedAction
    ? (spec.actions ?? []).find((a) => a.id === submittedAction)?.label ?? submittedAction
    : null;

  return (
    <Ctx.Provider value={ctx}>
      <div
        ref={rootRef}
        data-testid="genui-card"
        data-card-id={cardId}
        data-state={superseded ? "superseded" : submittedAction && !editing ? "submitted" : "open"}
        data-variant={variant ?? "inline"}
        onPointerDownCapture={
          !fieldsLocked
            ? (e) => {
                const el = e.target as HTMLElement | null;
                if (el?.closest?.('[data-action-id], [data-testid="genui-autosubmit-pause"]')) return;
                pauseAutoSubmit();
              }
            : undefined
        }
        onFocusCapture={
          !fieldsLocked
            ? (e) => {
                const el = e.target as HTMLElement | null;
                if (el?.closest?.('[data-action-id], [data-testid="genui-autosubmit-pause"]')) return;
                pauseAutoSubmit();
              }
            : undefined
        }
        className={
          variant === "panel"
            ? "min-w-0 text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]"
            : "min-w-0 rounded-[var(--radius-lg)] border border-[var(--color-border-strong)] bg-[color-mix(in_srgb,var(--color-overlay-soft)_55%,transparent)] text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]"
        }
      >
        {variant === "panel" ? (
          spec.description || showHeaderReset ? (
            <div className="flex items-start justify-between gap-2 px-3.5 pt-2">
              <div className="min-w-0 text-[0.75rem] text-[var(--color-text-muted)]">
                {spec.description ? renderTemplate(spec.description, scope) : null}
              </div>
              {showHeaderReset ? (
                <button
                  type="button"
                  data-testid="genui-reset"
                  onClick={resetCard}
                  className="shrink-0 rounded-[var(--radius-sm)] px-2 py-0.5 text-[0.72rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-strong)] hover:text-[var(--color-text-primary)]"
                >
                  {tr("Reset")}
                </button>
              ) : null}
            </div>
          ) : null
        ) : (
          <div className="flex items-start justify-between gap-2 border-b border-[var(--color-border)] px-3.5 py-2.5">
            <div className="min-w-0">
              <div className="font-medium">{spec.title}</div>
              {spec.description ? (
                <div className="text-[0.75rem] text-[var(--color-text-muted)]">{renderTemplate(spec.description, scope)}</div>
              ) : null}
            </div>
            {showHeaderReset ? (
              <button
                type="button"
                data-testid="genui-reset"
                onClick={resetCard}
                className="shrink-0 rounded-[var(--radius-sm)] px-2 py-0.5 text-[0.72rem] text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-strong)] hover:text-[var(--color-text-primary)]"
              >
                {tr("Reset")}
              </button>
            ) : null}
          </div>
        )}
        {/* Inputs disable themselves when locked (InputField); layout controls
            — tabs, collapsible sections, repeater items — stay usable so a
            submitted card can still be read in full. */}
        <div className="grid min-w-0 gap-3 px-3.5 py-3">
          <Nodes list={spec.components} />
        </div>
        {actions.length > 0 || sentLabel || (retired && !readOnly && !superseded) || autoSubmitStatus === "pending" || autoSubmitStatus === "paused" || autoSubmitStatus === "fired" ? (
          <div className="flex flex-col gap-2 border-t border-[var(--color-border)] px-3.5 py-2.5">
            {retired && !readOnly && !superseded && !sentLabel ? (
              <div data-testid="genui-retired" className="text-[0.75rem] text-[var(--color-text-muted)]">
                {tr("From before this conversation was summarized — ask the assistant to show it again to answer it.")}
              </div>
            ) : null}
            {locked && sentLabel && !superseded ? (
              <div className="flex flex-wrap items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]">
                <span data-testid="genui-submitted">
        {rich("Sent · {0}", sentLabel)}
      </span>
                {submission?.autoSubmitted ? (
                  <span
                    data-testid="genui-submitted-auto"
                    className="rounded-full border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] px-2 py-0.5 text-[0.68rem] text-[var(--color-text-muted)]"
                  >
                    {tr("Auto-submitted")}
                  </span>
                ) : null}
                {!readOnly && !retired && onSubmit && submission && (spec.actions ?? []).some((a) => !a.kind || a.kind === "submit") ? (
                  <button type="button" className="underline hover:text-[var(--color-text-primary)]" onClick={() => setEditing(true)}>
                    {tr("Edit and resend")}
                  </button>
                ) : null}
              </div>
            ) : null}
            {!locked && !awaiting && sending === null && (autoSubmitStatus === "pending" || autoSubmitStatus === "fired") ? (
              <div
                role="status"
                data-testid="genui-autosubmit-countdown"
                className="flex min-h-[1.75rem] flex-wrap items-center justify-between gap-2 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] bg-[var(--color-warning-tint)] px-2.5 py-1 text-[0.75rem] text-[var(--color-warning-text)]"
              >
                <span>
                  {autoSubmitStatus === "pending" && remainingAutoSubmitSec > 0
                    ? tr("Auto-submitting in {0}s", [remainingAutoSubmitSec])
                    : tr("Auto-submitting...")}
                </span>
                {autoSubmitStatus === "pending" && remainingAutoSubmitMs > 0 ? (
                  <button
                    type="button"
                    data-testid="genui-autosubmit-pause"
                    onClick={pauseAutoSubmit}
                    className="rounded-[var(--radius-sm)] border border-[var(--color-warning-border)] bg-[var(--color-surface-1)] px-2 py-0.5 text-[0.72rem] font-semibold text-[var(--color-text-primary)] transition hover:bg-[var(--color-surface-2)]"
                  >
                    {tr("Pause")}
                  </button>
                ) : null}
              </div>
            ) : !locked && !awaiting && sending === null && autoSubmitStatus === "paused" ? (
              <div
                role="status"
                data-testid="genui-autosubmit-paused"
                className="flex min-h-[1.75rem] flex-wrap items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-2.5 py-1 text-[0.75rem] text-[var(--color-text-muted)]"
              >
                <span>{tr("Auto-submit paused")}</span>
              </div>
            ) : null}
            {!locked && awaiting ? (
              <div className="flex flex-wrap items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]" role="status">
                <span data-testid="genui-awaiting">
        {rich("Sent · {0} — waiting to reach the assistant", (spec.actions ?? []).find((a) => a.id === awaiting)?.label ?? awaiting)}
      </span>
                <button type="button" className="underline hover:text-[var(--color-text-primary)]" onClick={() => setAwaiting(null)}>
                  {tr("Unlock")}
                </button>
              </div>
            ) : null}
            {!locked && confirmingVisible ? (
              <div className="flex flex-wrap items-center gap-2" role="alertdialog" aria-label={tr("Confirm")} aria-describedby={confirmTextId}>
                <span id={confirmTextId} className="text-[0.78rem]">{confirmingVisible.confirm}</span>
                <button
                  ref={confirmYesRef}
                  type="button"
                  className="rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)]"
                  onClick={() => onConfirm(confirmingVisible)}
                >
        {rich("Yes, {0}", confirmingVisible.label.toLowerCase())}
      </button>
                <button type="button" className={actionButton} onClick={backOut}>
                  {tr("Back")}
                </button>
              </div>
            ) : null}
            {!locked && !confirmingVisible && !awaiting && actions.length > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                {actions.map((a) => {
                  const isLocal = a.kind === "copy" || a.kind === "reset";
                  const disabled =
                    sending !== null ||
                    (!isLocal && (!onSubmit || autoSubmitSubmitting)) ||
                    (a.kind === "reset" && !isModified) ||
                    (typeof a.disabled_if === "string" && truthy(evaluateSafe(a.disabled_if, scope, false)));
                  const style = a.style ?? (a.kind === "message" || isLocal ? "secondary" : "primary");
                  return (
                    <button
                      key={a.id}
                      type="button"
                      data-action-id={a.id}
                      disabled={disabled}
                      onClick={() => onAction(a)}
                      className={
                        style === "primary"
                          ? "rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] disabled:opacity-50"
                          : style === "danger"
                            ? "rounded-[var(--radius-md)] border border-[var(--color-danger-border)] px-3 py-1.5 text-[0.75rem] text-[var(--color-danger)] transition hover:opacity-90 disabled:opacity-50"
                            : actionButton + " py-1.5"
                      }
                    >
                      {sending === a.id ? tr("Sending…") : copiedId === a.id ? tr("Copied") : a.label}
                    </button>
                  );
                })}
                {editing ? (
                  <button type="button" className="text-[0.75rem] text-[var(--color-text-muted)] underline" onClick={() => {
                      // Back to exactly what was sent: unsent edits must not
                      // sit under the "Sent" label.
                      setEditing(false);
                      setShowErrors(false);
                      replaceValues(normalizeValues(spec, submission?.values));
                      saveDraft(storeId, null);
                      // The sent values are back, so are their server errors.
                      clearedRef.current = new Set();
                      setClearedServerErrors(clearedRef.current);
                    }}>
                    {tr("Cancel edit")}
                  </button>
                ) : null}
              </div>
            ) : null}
            {notice ? (
              <div role="status" className="text-[0.75rem] text-[var(--color-danger)]">
                {notice}
              </div>
            ) : null}
          </div>
        ) : null}
      </div>
    </Ctx.Provider>
  );
}

// ───────────────────────── node dispatch ─────────────────────────

function Nodes({ list }: { list: Component[] }) {
  return (
    <>
      {list.map((c, i) => (
        <Node key={`${c.type}-${c.id ?? i}`} c={c} />
      ))}
    </>
  );
}

function Node({ c }: { c: Component }) {
  const scope = useScope();
  if (!isVisible(c, scope)) return null;
  const R = RENDERERS[c.type];
  if (!R) return null; // unknown component: the server refuses these; draw nothing
  if (isInput(c)) return <InputField c={c} Render={R} />;
  return <R c={c} />;
}

type Renderer = (p: { c: Component; value?: unknown; onChange?: (v: unknown) => void; inputId?: string }) => ReactNode;

// ───────────────────────── layout ─────────────────────────

/** The input id a field path starts with ("lines[2].cpm" → "lines"). */
const rootOfPath = (path: string) => path.split(/[[.]/)[0];

/**
 * The input id a container should look a field path up by. At card level
 * that is the path's root ("lines[2].cpm" → "lines", owned by whatever holds
 * the repeater). Inside a repeater item it is the field's own id, and only
 * for this item's paths ("lines[2].cpm" → "cpm" in item 2, nothing in item
 * 0), since a section or tabs in the repeater's fields owns item fields.
 */
function containerKey(path: string, item: ItemCtx | null): string | null {
  if (!item) return rootOfPath(path);
  const prefix = `${item.repeater}[${item.index}].`;
  return path.startsWith(prefix) ? rootOfPath(path.slice(prefix.length)) : null;
}

/**
 * Subscribe a container to the card's "genui:reveal" event (dispatched by
 * focusField with the target field path) so collapsed content opens before
 * the field is looked up.
 */
function useReveal(ref: { current: HTMLElement | null }, onReveal: (path: string) => void) {
  const handler = useRef(onReveal);
  useEffect(() => {
    handler.current = onReveal;
  });
  useEffect(() => {
    const card = ref.current?.closest("[data-testid='genui-card']");
    if (!card) return;
    const listener = (e: Event) => handler.current((e as CustomEvent<string>).detail);
    card.addEventListener("genui:reveal", listener);
    return () => card.removeEventListener("genui:reveal", listener);
  }, [ref]);
}

/** Every input id under a component list, repeater fields included. */
function idsUnder(list: Component[]): Set<string> {
  const ids = new Set<string>();
  walkInputs(list, (f) => {
    if (f.id) ids.add(f.id);
    if (f.type === "repeater") walkInputs(children(f, "fields"), (g) => g.id && ids.add(g.id));
  });
  return ids;
}

function Section({ c }: { c: Component }) {
  const scope = useScope();
  const collapsible = c.collapsible === true;
  const [open, setOpen] = useState(!(collapsible && c.collapsed === true));
  // A collapsible section always has a toggle; the validator requires a
  // title, and the renderer still never strands content behind no header.
  const title = str(c.title).trim() || (collapsible ? tr("Details") : "");
  const ref = useRef<HTMLElement | null>(null);
  const owned = useMemo(() => idsUnder(children(c)), [c]);
  const item = useContext(ItemContext);
  useReveal(ref, (path) => {
    const key = containerKey(path, item);
    if (key !== null && owned.has(key)) setOpen(true);
  });
  return (
    <section ref={ref} className="grid min-w-0 gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-border)] p-3">
      {title || c.description ? (
        <div>
          {collapsible ? (
            <button
              type="button"
              aria-expanded={open}
              onClick={() => setOpen((o) => !o)}
              className="flex w-full items-center gap-1.5 text-left font-medium"
            >
              <span aria-hidden className="text-[0.7rem] text-[var(--color-text-muted)]">
                {open ? "▾" : "▸"}
              </span>
              {title}
            </button>
          ) : title ? (
            <div className="font-medium">{title}</div>
          ) : null}
          {c.description ? (
            <div className="text-[0.75rem] text-[var(--color-text-muted)]">{renderTemplate(str(c.description), scope)}</div>
          ) : null}
        </div>
      ) : null}
      {open ? <Nodes list={children(c)} /> : null}
    </section>
  );
}

function Columns({ c }: { c: Component }) {
  const kids = children(c);
  const cols = Math.min(4, Math.max(1, kids.length));
  const grid = ["", "sm:grid-cols-1", "sm:grid-cols-2", "sm:grid-cols-3", "sm:grid-cols-4"][cols];
  return (
    <div className={`grid min-w-0 grid-cols-1 gap-3 ${grid}`}>
      {kids.map((k, i) => (
        <div key={i} className="grid min-w-0 content-start gap-3">
          <Node c={k} />
        </div>
      ))}
    </div>
  );
}

function Tabs({ c }: { c: Component }) {
  const tabs = tabsOf(c);
  const steps = c.variant === "steps";
  const [active, setActive] = useState(0);
  const { errors } = useCard();
  const baseId = useId();

  // Which tab owns each input id, for error dots and reveal-on-jump.
  const owner = useMemo(() => {
    const m = new Map<string, number>();
    tabs.forEach((t, i) =>
      walkInputs(t.children, (f) => {
        if (f.id) m.set(f.id, i);
        if (f.type === "repeater") walkInputs(children(f, "fields"), (g) => g.id && m.set(g.id, i));
      }),
    );
    return m;
  }, [tabs]);
  const item = useContext(ItemContext);
  const ownerOf = (path: string) => {
    const key = containerKey(path, item);
    return key === null ? undefined : owner.get(key);
  };
  const errCount = (i: number) => Object.keys(errors).filter((p) => ownerOf(p) === i).length;

  const ref = useRef<HTMLDivElement | null>(null);
  useReveal(ref, (path) => {
    const i = ownerOf(path);
    if (i !== undefined) setActive(i);
  });

  // The tab-widget keys: arrows move (wrapping), Home / End jump; focus and
  // selection move together. Only the selected tab is in the page's Tab
  // order (roving tabIndex).
  const onTabKey = (e: ReactKeyboardEvent<HTMLButtonElement>) => {
    const last = tabs.length - 1;
    const shown = Math.min(active, last);
    const to =
      e.key === "ArrowRight" ? (shown + 1) % tabs.length
      : e.key === "ArrowLeft" ? (shown - 1 + tabs.length) % tabs.length
      : e.key === "Home" ? 0
      : e.key === "End" ? last
      : null;
    if (to === null) return;
    e.preventDefault();
    setActive(to);
    document.getElementById(`${baseId}-tab-${to}`)?.focus();
  };

  const current = tabs[Math.min(active, tabs.length - 1)];
  if (!current) return null;
  return (
    <div ref={ref} className="grid min-w-0 gap-3">
      <div role="tablist" className="flex min-w-0 flex-wrap gap-1 border-b border-[var(--color-border)]">
        {tabs.map((t, i) => {
          const n = errCount(i);
          const selected = i === Math.min(active, tabs.length - 1);
          return (
            <button
              key={i}
              type="button"
              role="tab"
              id={`${baseId}-tab-${i}`}
              aria-selected={selected}
              aria-controls={`${baseId}-panel`}
              tabIndex={selected ? 0 : -1}
              onKeyDown={onTabKey}
              onClick={() => setActive(i)}
              className={[
                "-mb-px flex items-center gap-1.5 border-b-2 px-2.5 py-1.5 text-[0.78rem] transition",
                selected
                  ? "border-[var(--color-accent)] text-[var(--color-text-primary)]"
                  : "border-transparent text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]",
              ].join(" ")}
            >
              {steps ? (
                <span className="inline-flex size-4 items-center justify-center rounded-full border border-current text-[0.65rem]">
                  {i + 1}
                </span>
              ) : null}
              {t.label}
              {n > 0 ? (
                <span className="rounded-full bg-[color-mix(in_srgb,var(--color-danger-strong)_15%,transparent)] px-1.5 text-[0.65rem] text-[var(--color-danger-soft)]">
                  <span aria-hidden="true">{n}</span>
                  <span className="sr-only"> {tr("{0} to fix", [n])}</span>
                </span>
              ) : null}
            </button>
          );
        })}
      </div>
      {/* Keyed by tab: each tab's subtree is its own, so a section opened
          in one tab never carries over to the same-shaped section in the
          next. */}
      <div
        key={Math.min(active, tabs.length - 1)}
        role="tabpanel"
        id={`${baseId}-panel`}
        aria-labelledby={`${baseId}-tab-${Math.min(active, tabs.length - 1)}`}
        className="grid min-w-0 gap-3"
      >
        <Nodes list={current.children} />
      </div>
      {steps && tabs.length > 1 ? (
        <div className="flex items-center gap-2">
          {active > 0 ? (
            <button type="button" className={actionButton} onClick={() => setActive(active - 1)}>
              ← {tabs[active - 1].label}
            </button>
          ) : null}
          {active < tabs.length - 1 ? (
            <button type="button" className={actionButton} onClick={() => setActive(active + 1)}>
              {tabs[active + 1].label} →
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

// ───────────────────────── display ─────────────────────────

function Heading({ c }: { c: Component }) {
  const scope = useScope();
  return <div className="text-[0.875rem] font-semibold">{renderTemplate(str(c.text), scope)}</div>;
}

function Markdown({ text }: { text: string }) {
  return (
    <div className="genui-md min-w-0 break-words [&_a]:underline [&_code]:font-mono [&_ol]:list-decimal [&_ol]:pl-5 [&_p]:my-1 [&_table]:text-[0.78rem] [&_td]:border [&_td]:border-[var(--color-border)] [&_td]:px-1.5 [&_th]:border [&_th]:border-[var(--color-border)] [&_th]:px-1.5 [&_ul]:list-disc [&_ul]:pl-5">
      <ReactMarkdown
        remarkPlugins={MODEL_MARKDOWN_PLUGINS}
        // No raw HTML (react-markdown's default), and no images: a card must
        // never make the browser fetch a model-chosen URL on render.
        disallowedElements={["img"]}
        urlTransform={(url) => (/^https:\/\//i.test(url) ? url : "")}
        components={{
          a: ({ href, children: kids }) =>
            href ? (
              <a href={href} target="_blank" rel="noopener noreferrer nofollow">
                {kids}
              </a>
            ) : (
              <span>{kids}</span>
            ),
        }}
      >
        {text}
      </ReactMarkdown>
    </div>
  );
}

function Text({ c }: { c: Component }) {
  const scope = useScope();
  const text = renderTemplate(str(c.text), scope);
  const muted = c.tone === "muted";
  return (
    <div className={muted ? "text-[0.78rem] text-[var(--color-text-muted)]" : "text-[var(--color-text-secondary)]"}>
      {c.markdown === true ? <Markdown text={text} /> : <div className="whitespace-pre-wrap break-words">{text}</div>}
    </div>
  );
}

function Callout({ c }: { c: Component }) {
  const scope = useScope();
  const t = TONE[tone(c.tone, "info")];
  return (
    <div className="rounded-[var(--radius-md)] border px-3 py-2" style={{ borderColor: t.border, background: t.bg }} role="note">
      {c.title ? (
        <div className="font-medium" style={{ color: t.fg }}>
          {str(c.title)}
        </div>
      ) : null}
      <div className="whitespace-pre-wrap break-words text-[var(--color-text-secondary)]">{renderTemplate(str(c.text), scope)}</div>
    </div>
  );
}

function objs(v: unknown): Record<string, unknown>[] {
  return Array.isArray(v) ? (v.filter((x) => x && typeof x === "object" && !Array.isArray(x)) as Record<string, unknown>[]) : [];
}

function Badges({ c }: { c: Component }) {
  const scope = useScope();
  return (
    <div className="flex flex-wrap gap-1.5">
      {objs(c.items).map((b, i) => {
        const t = TONE[tone(b.tone)];
        return (
          <span key={i} className="rounded-full border px-2 py-0.5 text-[0.72rem]" style={{ borderColor: t.border, color: t.fg, background: t.bg }}>
            {renderTemplate(str(b.text), scope)}
          </span>
        );
      })}
    </div>
  );
}

function Stat({ c }: { c: Component }) {
  const scope = useScope();
  const t = TONE[tone(c.tone)];
  return (
    <div className="min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border)] px-3 py-2">
      <div className="text-[0.72rem] text-[var(--color-text-muted)]">{str(c.label).trim()}</div>
      <div
        className="truncate text-[1.25rem] font-semibold tabular-nums"
        style={tone(c.tone) === "neutral" ? undefined : { color: t.fg }}
        data-testid="genui-stat-value"
      >
        {renderTemplate(str(c.value), scope) || "—"}
      </div>
      {c.caption ? <div className="text-[0.72rem] text-[var(--color-text-muted)]">{renderTemplate(str(c.caption), scope)}</div> : null}
    </div>
  );
}

function Facts({ c }: { c: Component }) {
  const scope = useScope();
  return (
    <dl className="grid min-w-0 grid-cols-[minmax(6rem,auto)_1fr] gap-x-3 gap-y-1">
      {objs(c.items).map((f, i) => (
        <div key={i} className="contents">
          <dt className="text-[var(--color-text-muted)]">{str(f.label)}</dt>
          <dd className="m-0 min-w-0 break-words">{renderTemplate(str(f.value), scope) || "—"}</dd>
        </div>
      ))}
    </dl>
  );
}

function cellText(v: unknown, scope?: Scope): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "number") return Number.isInteger(v) ? v.toLocaleString(getLanguage()) : toText(v);
  if (typeof v === "boolean") return v ? tr("Yes") : tr("No");
  if (typeof v === "string") return scope ? renderTemplate(v, scope) : v;
  return String(v);
}

function Table({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  // A selectable table is an input: InputField wraps it and binds value /
  // onChange (to the card, or to the current repeater item) and draws its
  // label and errors. A display-only table renders bare.
  const { locked } = useCard();
  const scope = useScope();
  // One radio group per single-select table, so arrow keys move between rows
  // and assistive technology announces the rows as one exclusive choice.
  const groupName = useId();
  const item = useContext(ItemContext);
  const wrapped = onChange !== undefined;
  const cols = objs(c.columns).map((col) => ({
    key: str(col.key),
    label: str(col.label).trim() || str(col.key),
    align: col.align === "right" || col.align === "center" ? (col.align as string) : "left",
  }));
  const rows = objs(c.rows);
  const mode = c.select === "single" || c.select === "multi" ? (c.select as string) : "none";
  const rowKey = str(c.row_key);
  const selected = wrapped ? value : undefined;
  const canToggle = wrapped && !locked && c.disabled !== true && item?.disabled !== true;
  const keyAt = (r: Record<string, unknown>, i: number) => (rowKey && typeof r[rowKey] === "string" ? (r[rowKey] as string) : String(i));
  const allKeys = mode === "multi" ? rows.map(keyAt) : [];
  const selectedSet = new Set(mode === "multi" && Array.isArray(selected) ? (selected as string[]) : []);
  const selectedCount = mode === "multi" ? allKeys.filter((k) => selectedSet.has(k)).length : 0;
  // The footer counts the selected values as given; selectedCount counts only those a row lists.
  const picked = Array.isArray(selected) ? selected.length : 0;
  const allSelected = mode === "multi" && allKeys.length > 0 && selectedCount === allKeys.length;
  const someSelected = mode === "multi" && selectedCount > 0 && !allSelected;
  const selectAllRef = useRef<HTMLInputElement | null>(null);
  useEffect(() => {
    if (selectAllRef.current) selectAllRef.current.indeterminate = someSelected;
  }, [someSelected, allSelected]);
  const isSel = (k: string) => (mode === "multi" ? selectedSet.has(k) : selected === k);
  const toggle = (k: string) => {
    // The row is clickable markup, not a form control, so the disabled
    // fieldset around it does not stop it: check every disabling source.
    if (!canToggle) return;
    if (mode === "single") onChange?.(selected === k ? "" : k);
    else {
      const cur = Array.isArray(selected) ? (selected as string[]) : [];
      onChange?.(cur.includes(k) ? cur.filter((x) => x !== k) : [...cur, k]);
    }
  };
  const toggleAll = () => {
    if (!canToggle || mode !== "multi" || allKeys.length === 0) return;
    onChange?.(allSelected ? [] : allKeys);
  };
  // A selectable table is one question: name the group by the field's label
  // (InputField draws it), so its row checkboxes are told apart from another
  // table's rows with the same keys.
  const group = wrapped && inputId ? { role: "group", id: inputId, tabIndex: -1, "aria-labelledby": `${inputId}-label` } : {};
  return (
    <div className="grid min-w-0 gap-1" {...group}>
      {!wrapped && c.label ? <div className="text-[0.78rem] font-medium">{str(c.label).trim()}</div> : null}
      <div className="max-h-[22rem] min-w-0 overflow-auto rounded-[var(--radius-md)] border border-[var(--color-border)]">
        <table
          className="w-full border-collapse text-[0.78rem]"
          // Named by the field's label when it is an input, else by its own.
          {...(wrapped && inputId ? { "aria-labelledby": `${inputId}-label` } : { "aria-label": str(c.label).trim() || tr("Table") })}
        >
          <thead className="sticky top-0 bg-[var(--color-bg)]">
            <tr>
              {mode === "multi" && allKeys.length > 0 ? (
                <th className="w-8 border-b border-[var(--color-border)] px-2 text-center">
                  <input
                    ref={(el) => {
                      selectAllRef.current = el;
                      if (el) el.indeterminate = someSelected;
                    }}
                    type="checkbox"
                    checked={allSelected}
                    disabled={!canToggle}
                    aria-label={allSelected ? tr("Deselect all rows") : tr("Select all rows")}
                    onChange={toggleAll}
                    className="accent-[var(--color-primary)]"
                  />
                </th>
              ) : mode !== "none" ? (
                <th className="w-8 border-b border-[var(--color-border)]" aria-label={tr("Select")} />
              ) : null}
              {cols.map((col) => (
                <th
                  key={col.key}
                  className="border-b border-[var(--color-border)] px-2 py-1.5 font-medium text-[var(--color-text-muted)]"
                  style={{ textAlign: col.align as "left" | "right" | "center" }}
                >
                  {col.label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((r, i) => {
              // The validator requires a unique string row_key per row on a
              // selectable table; submit that exact value, never display text.
              const k = keyAt(r, i);
              const on = mode !== "none" && isSel(k);
              return (
                <tr
                  key={i}
                  className={on ? "bg-[var(--color-overlay-strong)]" : mode !== "none" ? "cursor-pointer hover:bg-[var(--color-overlay-soft)]" : ""}
                  onClick={mode !== "none" ? () => toggle(k) : undefined}
                >
                  {mode !== "none" ? (
                    <td className="border-b border-[var(--color-border)] px-2 text-center">
                      <input
                        type={mode === "single" ? "radio" : "checkbox"}
                        name={mode === "single" ? groupName : undefined}
                        checked={on}
                        aria-label={tr("Select {0}", [k])}
                        onChange={() => toggle(k)}
                        onClick={(e) => e.stopPropagation()}
                        className="accent-[var(--color-primary)]"
                      />
                    </td>
                  ) : null}
                  {cols.map((col) => (
                    <td
                      key={col.key}
                      className="border-b border-[var(--color-border)] px-2 py-1.5 tabular-nums"
                      style={{ textAlign: col.align as "left" | "right" | "center" }}
                    >
                      {cellText(Object.prototype.hasOwnProperty.call(r, col.key) ? r[col.key] : undefined, c.templates === true ? scope : undefined)}
                    </td>
                  ))}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {mode !== "none" ? (
        <div className="flex flex-wrap items-center gap-2 text-[0.72rem] text-[var(--color-text-muted)]">
          <span>
            {mode === "multi" ? tCount(picked, "1 of {1} selected", "{0} of {1} selected", [picked, rows.length]) : selected ? tr("Selected: {0}", [String(selected)]) : tr("Select a row")}
          </span>
          {/* A checked native radio cannot be unchecked from the keyboard, and
              the row itself is not focusable: an optional single choice
              needs an explicit way back to "none". */}
          {mode === "single" && selected && c.required !== true && !locked && c.disabled !== true && item?.disabled !== true ? (
            <button type="button" className="underline hover:text-[var(--color-text-primary)]" onClick={() => onChange?.("")}>
              {tr("Clear selection")}
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

const STATUS_GLYPH: Record<string, { glyph: string; color: string; label: string }> = {
  pass: { glyph: "✓", color: "var(--color-success)", label: tr("Pass") },
  fail: { glyph: "✗", color: "var(--color-danger)", label: tr("Fail") },
  warn: { glyph: "!", color: "var(--color-warning-strong)", label: tr("Warning") },
  info: { glyph: "i", color: "var(--color-accent)", label: tr("Info") },
  pending: { glyph: "…", color: "var(--color-text-muted)", label: tr("Pending") },
};

function StatusList({ c }: { c: Component }) {
  const scope = useScope();
  const { focusField, locked, visible } = useCard();
  return (
    <ul className="m-0 grid list-none gap-1 p-0">
      {objs(c.items).map((it, i) => {
        const s = STATUS_GLYPH[str(it.status)] ?? STATUS_GLYPH.info;
        const field = str(it.field);
        return (
          <li key={i} className="flex min-w-0 items-start gap-2" data-status={str(it.status)}>
            <span
              role="img"
              aria-label={s.label}
              className="mt-0.5 inline-flex size-4 shrink-0 items-center justify-center rounded-full border text-[0.65rem] font-semibold"
              style={{ color: s.color, borderColor: s.color }}
            >
              {s.glyph}
            </span>
            <div className="min-w-0 flex-1">
              <div className="break-words">{renderTemplate(str(it.label), scope)}</div>
              {it.detail ? <div className="text-[0.75rem] text-[var(--color-text-muted)]">{renderTemplate(str(it.detail), scope)}</div> : null}
            </div>
            {/* Only where Fix can land: a field hidden by visible_if,
                disabled, or in a removed repeater item cannot be focused. */}
            {field && !locked && visible.has(field) ? (
              <button type="button" className="shrink-0 text-[0.72rem] text-[var(--color-accent)] underline" onClick={() => focusField(field)}>
                {tr("Fix")}
              </button>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}

function Progress({ c }: { c: Component }) {
  const scope = useScope();
  const max = numOr(c.max) ?? 100;
  const raw = Number(evaluateSafe(str(c.value), scope, 0));
  const v = Number.isFinite(raw) ? raw : 0;
  const pct = max > 0 ? Math.max(0, Math.min(100, (v / max) * 100)) : 0;
  const t = c.tone ? TONE[tone(c.tone)].fg : "var(--color-accent)";
  return (
    <div className="grid gap-1">
      <div className="flex items-center justify-between text-[0.75rem] text-[var(--color-text-muted)]">
        <span>{str(c.label).trim()}</span>
        <span className="tabular-nums">
          {c.caption ? renderTemplate(str(c.caption), scope) : `${toText(v)} / ${toText(max)}`}
        </span>
      </div>
      <div
        className="h-1.5 overflow-hidden rounded-full bg-[var(--color-overlay-strong)]"
        role="progressbar"
        aria-valuemin={0}
        aria-valuemax={max}
        // The bar and its ARIA value stay in range; the label shows the raw value.
        aria-valuenow={max > 0 ? Math.max(0, Math.min(max, v)) : 0}
        aria-label={str(c.label).trim() || tr("Progress")}
      >
        <div className="h-full rounded-full transition-[width] duration-150" style={{ width: `${pct}%`, background: t }} />
      </div>
    </div>
  );
}

const SERIES_COLORS = [
  "var(--color-accent)",
  "var(--color-success)",
  "var(--color-warning)",
  "var(--color-danger)",
  "var(--color-secondary)",
  "var(--color-text-secondary)",
  "var(--color-syntax-keyword)",
  "var(--color-syntax-string)",
];

function Chart({ c }: { c: Component }) {
  const scope = useScope();
  const labels = Array.isArray(c.labels) ? c.labels.map((l) => String(l)) : [];
  const series = objs(c.series).map((s, si) => ({
    name: str(s.name).trim() || tr("Series {0}", [si + 1]),
    values: Array.isArray(s.values)
      ? s.values.map((v) => {
          if (typeof v === "number") return Number.isFinite(v) ? v : null;
          if (typeof v === "string") {
            const raw = v.trim();
            const src = raw.startsWith("{{") && raw.endsWith("}}") && !raw.slice(2, -2).includes("{{") ? raw.slice(2, -2).trim() : raw;
            const res = evaluateSafe(src, scope, null);
            if (res === null || res === undefined || res === "" || typeof res === "boolean") return null;
            const n = typeof res === "number" ? res : Number(res);
            return Number.isFinite(n) ? n : null;
          }
          return null;
        })
      : [],
  }));
  const unit = str(c.unit);
  const all = series.flatMap((s) => s.values.filter((v): v is number => v !== null));
  const maxV = Math.max(0, ...all);
  const minV = Math.min(0, ...all);
  // Halved before subtracting: maxV - minV overflows to Infinity for values
  // near ±1.7e308, which would turn every coordinate into NaN.
  const span = maxV / 2 - minV / 2 || 1;
  const W = 600;
  const H = 200;
  const padL = 44;
  const padB = 22;
  const plotW = W - padL - 8;
  const plotH = H - padB - 8;
  const y = (v: number) => 8 + plotH - ((v / 2 - minV / 2) / span) * plotH;
  const n = Math.max(1, labels.length);
  const band = plotW / n;
  // Four significant digits for axis and tooltip labels; a value near the
  // largest double can round past it, and then keeps its own finite form.
  const short = (v: number) => {
    const r = Number(v.toPrecision(4));
    return toText(Number.isFinite(r) ? r : v);
  };
  const fmt = (v: number) => `${unit === "$" ? "$" : ""}${short(v)}${unit && unit !== "$" ? ` ${unit}` : ""}`;
  const labelEvery = Math.ceil(n / 12);
  return (
    <figure className="m-0 grid min-w-0 gap-1">
      {c.title ? <figcaption className="text-[0.78rem] font-medium">{str(c.title)}</figcaption> : null}
      {/* The drawing is visual only; the table below carries the same data
          for assistive technology (an SVG image is announced by its name
          alone, and its <title> tooltips are not reachable). */}
      <svg viewBox={`0 0 ${W} ${H}`} className="h-auto w-full" aria-hidden="true">
        <line x1={padL} x2={W - 8} y1={y(0)} y2={y(0)} stroke="var(--color-border-strong)" />
        <text x={padL - 4} y={y(maxV) + 4} textAnchor="end" fontSize="11" fill="var(--color-text-muted)">
          {fmt(maxV)}
        </text>
        {minV < 0 ? (
          <text x={padL - 4} y={y(minV) + 4} textAnchor="end" fontSize="11" fill="var(--color-text-muted)">
            {fmt(minV)}
          </text>
        ) : (
          <text x={padL - 4} y={y(0) + 4} textAnchor="end" fontSize="11" fill="var(--color-text-muted)">
            0
          </text>
        )}
        {labels.map((l, i) =>
          i % labelEvery === 0 ? (
            <text key={i} x={padL + band * (i + 0.5)} y={H - 6} textAnchor="middle" fontSize="11" fill="var(--color-text-muted)">
              {l.length > 10 ? l.slice(0, 9) + "…" : l}
            </text>
          ) : null,
        )}
        {c.kind === "line"
          ? series.map((s, si) => {
              const pts = s.values
                .map((v, i) => (v === null ? null : `${padL + band * (i + 0.5)},${y(v)}`))
                .reduce<string[][]>((segs, p) => {
                  if (p === null) segs.push([]);
                  else segs[segs.length - 1].push(p);
                  return segs;
                }, [[]])
                .filter((seg) => seg.length > 0);
              const color = SERIES_COLORS[si % SERIES_COLORS.length];
              return (
                <g key={si}>
                  {pts.map((seg, k) => (
                    <polyline key={k} points={seg.join(" ")} fill="none" stroke={color} strokeWidth="2" />
                  ))}
                  {s.values.map((v, i) =>
                    v === null ? null : (
                      <circle key={i} cx={padL + band * (i + 0.5)} cy={y(v)} r="3" fill={color}>
                        <title>{`${s.name} · ${labels[i] ?? ""}: ${fmt(v)}`}</title>
                      </circle>
                    ),
                  )}
                </g>
              );
            })
          : series.map((s, si) => {
              const bw = (band * 0.8) / Math.max(1, series.length);
              const color = SERIES_COLORS[si % SERIES_COLORS.length];
              return s.values.map((v, i) => {
                if (v === null) return null;
                const x = padL + band * i + band * 0.1 + bw * si;
                const top = Math.min(y(v), y(0));
                return (
                  <rect key={`${si}-${i}`} x={x} y={top} width={Math.max(1, bw - 1)} height={Math.abs(y(v) - y(0))} fill={color} rx="2">
                    <title>{`${s.name} · ${labels[i] ?? ""}: ${fmt(v)}`}</title>
                  </rect>
                );
              });
            })}
      </svg>
      <table className="sr-only">
        <caption>{str(c.title).trim() || tr("Chart")}</caption>
        <thead>
          <tr>
            <th scope="col">{tr("Label")}</th>
            {series.map((s, si) => (
              <th key={si} scope="col">
                {s.name}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {labels.map((l, i) => (
            <tr key={i}>
              <th scope="row">{l}</th>
              {series.map((s, si) => (
                <td key={si}>{s.values[i] == null ? tr("No value") : fmt(s.values[i] as number)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {series.length > 1 ? (
        <div className="flex flex-wrap gap-3 text-[0.72rem] text-[var(--color-text-muted)]">
          {series.map((s, si) => (
            <span key={si} className="flex items-center gap-1">
              <span className="inline-block size-2 rounded-sm" style={{ background: SERIES_COLORS[si % SERIES_COLORS.length] }} />
              {s.name}
            </span>
          ))}
        </div>
      ) : null}
    </figure>
  );
}

function Code({ c }: { c: Component }) {
  return (
    <pre
      className="m-0 max-h-72 min-w-0 overflow-auto whitespace-pre-wrap break-all rounded-[var(--radius-md)] bg-[var(--color-surface-inset)] p-2 text-[0.75rem]"
      style={{ fontFamily: "var(--font-code)" }}
      data-language={str(c.language) || undefined}
    >
      {str(c.text)}
    </pre>
  );
}

function LinkNode({ c }: { c: Component }) {
  const url = str(c.url);
  // Re-checked here: the validator refuses non-https URLs, but the renderer
  // never trusts that a spec went through it.
  if (!/^https:\/\//i.test(url)) return <span>{str(c.text)}</span>;
  return (
    <a href={url} target="_blank" rel="noopener noreferrer nofollow" className="text-[var(--color-accent)] underline">
      {str(c.text)}
    </a>
  );
}

function Diff({ c }: { c: Component }) {
  // Before / after are told apart by color and strikethrough on screen; the
  // visually hidden header row and "none" text say it to assistive tech.
  const empty = (
    <>
      <span aria-hidden>—</span>
      <span className="sr-only">{tr("none\u0004value")}</span>
    </>
  );
  const title = str(c.title).trim();
  return (
    <div className="grid min-w-0 gap-1">
      {title ? <div className="text-[0.78rem] font-medium">{title}</div> : null}
      <div className="overflow-auto rounded-[var(--radius-md)] border border-[var(--color-border)]">
        <table className="w-full border-collapse text-[0.78rem]" aria-label={title || tr("Changes")}>
          <thead className="sr-only">
            <tr>
              <th scope="col">{tr("Field")}</th>
              <th scope="col">{tr("Before")}</th>
              <th scope="col">{tr("After")}</th>
            </tr>
          </thead>
          <tbody>
            {objs(c.rows).map((r, i) => (
              <tr key={i} className="border-b border-[var(--color-border)] last:border-b-0">
                <th scope="row" className="px-2 py-1.5 text-left font-normal text-[var(--color-text-muted)]">
                  {str(r.label)}
                </th>
                <td className="px-2 py-1.5 text-[var(--color-danger)] line-through decoration-[var(--color-danger)]/60">
                  {r.before === undefined || r.before === "" ? <span className="no-underline">{empty}</span> : str(r.before)}
                </td>
                <td className="px-2 py-1.5 text-[var(--color-success)]">{r.after === undefined || r.after === "" ? empty : str(r.after)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

function Divider() {
  return <hr className="m-0 border-0 border-t border-[var(--color-border)]" />;
}

// ───────────────────────── inputs ─────────────────────────

function FieldError({ text, id }: { text: string; id?: string }) {
  return (
    <div id={id} className="text-[0.72rem] text-[var(--color-danger)]" role="alert">
      {text}
    </div>
  );
}

/** Label + help + error chrome around one input, bound to the value store. */
function InputField({ c, Render }: { c: Component; Render: Renderer }) {
  const { values, setField, errors, locked } = useCard();
  const item = useContext(ItemContext);
  const scope = useScope();
  const inputId = useId();
  const id = str(c.id);
  const path = item ? `${item.repeater}[${item.index}].${id}` : id;
  const value = item ? item.item[id] : values[id];
  const onChange = (v: unknown) => setField(id, v, item ?? undefined);
  const err = errors[path];
  const label = str(c.label).trim();
  const help = c.help ? renderTemplate(str(c.help), scope) : "";
  // Tie the help text and the error to the control (or its group) itself, so
  // a screen reader hears them on the field, not only as stray text below.
  // Every renderer puts inputId on its control; set the attributes on it
  // directly rather than threading them through each renderer.
  useEffect(() => {
    const el = document.getElementById(inputId);
    if (!el) return;
    const described = [help ? `${inputId}-help` : "", err ? `${inputId}-error` : ""].filter(Boolean).join(" ");
    if (described) el.setAttribute("aria-describedby", described);
    else el.removeAttribute("aria-describedby");
    if (err) el.setAttribute("aria-invalid", "true");
    else el.removeAttribute("aria-invalid");
  });
  return (
    <div className="grid min-w-0 content-start gap-1" data-genui-field={path} data-invalid={err ? "true" : undefined}>
      {!label && c.type !== "toggle" ? (
        // No visible label: the field id still names the control for
        // assistive technology (the validator allows label-less inputs).
        <label id={`${inputId}-label`} htmlFor={inputId} className="sr-only">
          {id}
          {c.required === true ? tr(" (required)") : null}
        </label>
      ) : null}
      {label && c.type !== "toggle" ? (
        <label id={`${inputId}-label`} htmlFor={inputId} className="text-[0.78rem] font-medium text-[var(--color-text-secondary)]">
          {label}
          {c.required === true ? (
            <>
              <span className="ml-0.5 text-[var(--color-danger)]" aria-hidden>
                *
              </span>
              {/* The asterisk is visual only. Every control and group is named
                  by this label, so this is how a screen reader hears that the
                  field is required, whatever the control type. */}
              <span className="sr-only"> {tr("(required)")}</span>
            </>
          ) : null}
        </label>
      ) : null}
      {c.type === "repeater" ? (
        // A repeater's own fields lock themselves; its expand buttons must not.
        <Render c={c} value={value} onChange={onChange} inputId={inputId} />
      ) : (
        // The fieldset only carries `disabled` to the control inside; it has
        // no legend, so it is not announced as an unnamed group.
        <fieldset role="none" disabled={locked || c.disabled === true || item?.disabled === true} className="m-0 min-w-0 border-0 p-0">
          <Render c={c} value={value} onChange={onChange} inputId={inputId} />
        </fieldset>
      )}
      {help ? (
        <div id={`${inputId}-help`} className="text-[0.72rem] text-[var(--color-text-muted)]">
          {help}
        </div>
      ) : null}
      {err ? <FieldError text={err} id={`${inputId}-error`} /> : null}
    </div>
  );
}

function TextInput({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const [revealed, setRevealed] = useState(false);
  const v = typeof value === "string" ? value : "";
  const common = {
    id: inputId,
    value: v,
    placeholder: str(c.placeholder) || undefined,
    maxLength: numOr(c.max_length),
    required: c.required === true,
    className: inputClass,
  };
  if (c.multiline === true && c.format !== "password") {
    return <textarea {...common} rows={3} onChange={(e) => onChange?.(e.target.value)} />;
  }
  if (c.format === "password") {
    return (
      <div className="flex min-w-0 items-center gap-1.5">
        <input
          {...common}
          type={revealed ? "text" : "password"}
          autoComplete="new-password"
          onChange={(e) => onChange?.(e.target.value)}
        />
        {v ? (
          <button
            type="button"
            className={actionButton + " shrink-0"}
            aria-label={revealed ? tr("Hide secret") : tr("Show secret")}
            onClick={() => setRevealed((r) => !r)}
          >
            {revealed ? tr("Hide") : tr("Show")}
          </button>
        ) : null}
      </div>
    );
  }
  const type = c.format === "email" ? "email" : c.format === "url" ? "url" : "text";
  return <input {...common} type={type} onChange={(e) => onChange?.(e.target.value)} />;
}

function Adorned({ prefix, suffix, children: kids }: { prefix?: string; suffix?: string; children: ReactNode }) {
  if (!prefix && !suffix) return <>{kids}</>;
  return (
    <div className="flex min-w-0 items-center gap-1.5">
      {prefix ? <span className="text-[var(--color-text-muted)]">{prefix}</span> : null}
      <div className="min-w-0 flex-1">{kids}</div>
      {suffix ? <span className="text-[var(--color-text-muted)]">{suffix}</span> : null}
    </div>
  );
}

function NumberInput({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const [text, setText] = useState(typeof value === "number" ? String(value) : "");
  // Re-sync when the value changes from outside (Undo, a replaced card).
  const [seen, setSeen] = useState(value);
  if (seen !== value) {
    setSeen(value);
    // Keep the user's own spelling ("1.50") of the same number, but never a
    // blank box over a real value: Number("") is 0.
    if (!(typeof value === "number" && text.trim() !== "" && Number(text) === value)) {
      setText(typeof value === "number" ? String(value) : "");
    }
  }
  return (
    <Adorned prefix={str(c.prefix) || undefined} suffix={str(c.suffix) || undefined}>
      <input
        id={inputId}
        type="number"
        inputMode="decimal"
        className={inputClass + " tabular-nums"}
        value={text}
        min={numOr(c.min)}
        max={numOr(c.max)}
        step={numOr(c.step) ?? "any"}
        placeholder={str(c.placeholder) || undefined}
        onChange={(e) => {
          setText(e.target.value);
          const t = e.target.value.trim();
          onChange?.(t === "" ? null : Number.isFinite(Number(t)) ? Number(t) : t);
        }}
      />
    </Adorned>
  );
}

function Slider({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const min = numOr(c.min) ?? 0;
  const max = numOr(c.max) ?? 100;
  const v = typeof value === "number" ? value : min;
  const prefix = str(c.prefix);
  const suffix = str(c.suffix) ? ` ${str(c.suffix)}` : "";
  return (
    <div className="grid min-w-0 gap-1">
      <div className="flex min-w-0 items-center gap-3">
        <input
          id={inputId}
          type="range"
          className="min-w-0 flex-1 accent-[var(--color-primary)]"
          min={min}
          max={max}
          step={numOr(c.step) ?? 1}
          value={v}
          onChange={(e) => onChange?.(Number(e.target.value))}
        />
        <span className="shrink-0 font-medium tabular-nums text-[var(--color-text-primary)]" data-testid="genui-slider-value">
          {prefix}
          {v.toLocaleString(getLanguage())}
          {suffix}
        </span>
      </div>
      <div className="flex items-center justify-between text-[0.68rem] tabular-nums text-[var(--color-text-muted)]" aria-hidden="true">
        <span>
          {prefix}
          {min.toLocaleString(getLanguage())}
          {suffix}
        </span>
        <span>
          {prefix}
          {max.toLocaleString(getLanguage())}
          {suffix}
        </span>
      </div>
    </div>
  );
}

function Filter({ value, onChange, label }: { value: string; onChange: (s: string) => void; label: string }) {
  return (
    <input
      type="search"
      aria-label={label}
      placeholder={tr("Filter…")}
      className={inputClass + " mb-1"}
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}

const FILTER_AT = 12;

function matches(o: { value: string; label: string; description?: string }, q: string) {
  if (!q) return true;
  const s = q.toLowerCase();
  return o.label.toLowerCase().includes(s) || o.value.toLowerCase().includes(s) || (o.description ?? "").toLowerCase().includes(s);
}

function Select({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const opts = optionsOf(c);
  const [q, setQ] = useState("");
  const v = typeof value === "string" ? value : "";
  const shown = opts.filter((o) => matches(o, q) || o.value === v);
  const desc = opts.find((o) => o.value === v)?.description;
  return (
    <div className="grid min-w-0 gap-0.5">
      {opts.length > FILTER_AT ? <Filter value={q} onChange={setQ} label={tr("Filter {0}", [str(c.label).trim() || tr("options")])} /> : null}
      <select id={inputId} className={inputClass} value={v} onChange={(e) => onChange?.(e.target.value)}>
        <option value="">{str(c.placeholder) || tr("Choose…")}</option>
        {shown.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
      {desc ? <div className="text-[0.72rem] text-[var(--color-text-muted)]">{desc}</div> : null}
    </div>
  );
}

function Choice({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const { locked: cardLocked } = useCard();
  const item = useContext(ItemContext);
  const locked = cardLocked || c.disabled === true || item?.disabled === true;
  const opts = optionsOf(c);
  const v = typeof value === "string" ? value : "";
  const name = useId();
  // A radiogroup is not labelable by <label for>; name it from the field's
  // visible label (InputField gives it this id), or the id as a fallback.
  const groupLabel = str(c.label).trim()
    ? { "aria-labelledby": `${inputId}-label` }
    : { "aria-label": str(c.id) || tr("Choice") };
  if (c.variant === "radio") {
    return (
      <div className="grid gap-1">
      <div role="radiogroup" id={inputId} {...groupLabel} className="grid gap-1">
        {opts.map((o) => (
          <label key={o.value} className="flex cursor-pointer items-start gap-2">
            <input
              type="radio"
              name={name}
              className="mt-1 accent-[var(--color-primary)]"
              checked={v === o.value}
              onChange={() => onChange?.(o.value)}
            />
            <span>
              {o.label}
              {o.description ? <span className="block text-[0.72rem] text-[var(--color-text-muted)]">{o.description}</span> : null}
            </span>
          </label>
        ))}
      </div>
      {/* Native radios can only select; an optional choice needs a way back
          to "no answer" (the segmented variant toggles off instead). */}
      {c.required !== true && v !== "" && !locked ? (
        <button
          type="button"
          className="justify-self-start text-[0.72rem] text-[var(--color-text-muted)] underline hover:text-[var(--color-text-primary)]"
          onClick={() => onChange?.("")}
        >
          {tr("Clear choice")}
        </button>
      ) : null}
      </div>
    );
  }
  // Radio-group keys (radioGroupKeys.ts): arrows move selection and focus
  // (wrapping), Home / End jump; only the selected option (else the first)
  // is in the page's Tab order, so a long list is one Tab stop. A locked
  // card's options sit in a disabled fieldset, which the keys skip.
  const current = opts.findIndex((o) => o.value === v);
  return (
    <div role="radiogroup" id={inputId} {...groupLabel} className="flex min-w-0 flex-wrap gap-1">
      {opts.map((o, i) => {
        const on = v === o.value;
        return (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={on}
            tabIndex={radioTabIndex(i, current)}
            title={o.description}
            onKeyDown={onRadioGroupKeyDown}
            onClick={() => onChange?.(on && c.required !== true ? "" : o.value)}
            className={[
              "rounded-[var(--radius-md)] border px-2.5 py-1 text-[0.78rem] transition disabled:opacity-60",
              on
                ? "border-[var(--color-accent)] bg-[var(--color-overlay-strong)] text-[var(--color-text-primary)]"
                : "border-[var(--color-border-strong)] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)]",
            ].join(" ")}
          >
            {o.label}
          </button>
        );
      })}
    </div>
  );
}

function Chip({ text, onRemove, extra }: { text: string; onRemove?: () => void; extra?: ReactNode }) {
  return (
    <span className="inline-flex max-w-full items-center gap-1 rounded-full border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] py-0.5 pl-2 pr-1 text-[0.75rem]">
      <span className="truncate">{text}</span>
      {extra}
      {onRemove ? (
        <button type="button" aria-label={tr("Remove {0}", [text])} onClick={onRemove} className="rounded-full px-1 text-[var(--color-text-muted)] hover:text-[var(--color-danger)]">
          ×
        </button>
      ) : null}
    </span>
  );
}

/** An add-a-value control: a filtered option list and/or free entry. */
function Adder({
  c,
  taken,
  onAdd,
  inputId,
  labelledBy,
}: {
  c: Component;
  taken: Set<string>;
  onAdd: (v: string) => void;
  inputId?: string;
  labelledBy?: string;
}) {
  const opts = optionsOf(c).filter((o) => !taken.has(o.value));
  const custom = c.allow_custom === true;
  const [q, setQ] = useState("");
  const { locked } = useCard();
  if (locked) return null;
  const shown = opts.filter((o) => matches(o, q)).slice(0, 50);
  const commit = () => {
    const t = q.trim();
    if (!t) return;
    const exact = opts.find((o) => o.label.toLowerCase() === t.toLowerCase() || o.value === t);
    if (exact) onAdd(exact.value);
    else if (custom) onAdd(t);
    else return;
    setQ("");
  };
  return (
    <div className="grid min-w-0 gap-1">
      <input
        id={inputId}
        aria-labelledby={labelledBy}
        type="text"
        className={inputClass}
        placeholder={str(c.placeholder) || (custom ? tr("Type and press Enter…") : tr("Search options…"))}
        value={q}
        onChange={(e) => setQ(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            commit();
          }
        }}
      />
      {opts.length > 0 && (q || opts.length <= FILTER_AT) ? (
        <div className="flex max-h-32 flex-wrap gap-1 overflow-auto">
          {shown.map((o) => (
            <button key={o.value} type="button" title={o.description} className={chipButton} onClick={() => onAdd(o.value)}>
              + {o.label}
            </button>
          ))}
          {shown.length === 0 && !custom ? <span className="text-[0.72rem] text-[var(--color-text-muted)]">{tr("No match")}</span> : null}
        </div>
      ) : null}
    </div>
  );
}

function labelFor(c: Component, v: string): string {
  return optionsOf(c).find((o) => o.value === v)?.label ?? v;
}

function MultiSelect({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const v = Array.isArray(value) ? (value as string[]) : [];
  const { locked } = useCard();
  // The protocol cap applies even when the card sets no max_items.
  const max = Math.min(numOr(c.max_items) ?? MAX_CHOICE_ITEMS, MAX_CHOICE_ITEMS);
  // The adder disappears at max_items, so the field's id, label, help and
  // error state live on this always-rendered group instead.
  const labelId = inputId ? `${inputId}-label` : undefined;
  return (
    <div className="grid min-w-0 gap-1.5" role="group" id={inputId} aria-labelledby={labelId}>
      {v.length > 0 ? (
        <div className="flex flex-wrap gap-1">
          {v.map((x) => (
            <Chip key={x} text={labelFor(c, x)} onRemove={locked ? undefined : () => onChange?.(v.filter((y) => y !== x))} />
          ))}
        </div>
      ) : null}
      {v.length < max ? (
        <Adder
          c={c}
          taken={new Set(v)}
          onAdd={(x) => onChange?.(v.includes(x) ? v : [...v, x])}
          inputId={inputId ? `${inputId}-add` : undefined}
          labelledBy={labelId}
        />
      ) : null}
    </div>
  );
}

function Toggle({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const on = value === true;
  return (
    <label htmlFor={inputId} className="flex cursor-pointer items-center gap-2">
      <button
        id={inputId}
        type="button"
        role="switch"
        aria-checked={on}
        aria-label={`${str(c.label).trim() || str(c.id) || tr("Toggle")}${c.required === true ? tr(" (required)") : ""}`}
        onClick={() => onChange?.(!on)}
        className={[
          "relative h-5 w-9 shrink-0 rounded-full transition disabled:opacity-60",
          on ? "bg-[var(--color-primary-fill)]" : "bg-[var(--color-overlay-strong)]",
        ].join(" ")}
      >
        <span className={["absolute top-0.5 size-4 rounded-full transition-all", on ? "start-[1.125rem] bg-[var(--color-on-primary-fill)]" : "start-0.5 bg-[var(--color-white)]"].join(" ")} />
      </button>
      <span className="text-[0.8125rem]">
        {str(c.label).trim()}
        {/* The same visual marker as every other required field; the
            switch's accessible name already says "(required)". */}
        {c.required === true ? (
          <span className="ms-0.5 text-[var(--color-danger)]" aria-hidden data-testid="genui-required-mark">
            *
          </span>
        ) : null}
      </span>
    </label>
  );
}

function DateInput({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  return (
    <input
      id={inputId}
      type="date"
      className={inputClass}
      value={typeof value === "string" ? value : ""}
      min={str(c.min) || undefined}
      max={str(c.max) || undefined}
      onChange={(e) => onChange?.(e.target.value)}
    />
  );
}

export { parseListText };

function ListInput({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const v = Array.isArray(value) ? (value as string[]) : [];
  const [text, setText] = useState(v.join("\n"));
  const dedupe = c.dedupe !== false;
  const max = numOr(c.max_items);
  const [seen, setSeen] = useState(value);
  if (seen !== value) {
    setSeen(value);
    if (parseListText(text, dedupe).join("\n") !== v.join("\n")) setText(v.join("\n"));
  }
  // Parsed once per edit, not on every render of the card.
  const parsed = useMemo(() => parseListText(text, dedupe), [text, dedupe]);
  const raw = useMemo(() => (dedupe ? parseListText(text, false).length : parsed.length), [text, dedupe, parsed]);
  return (
    <div className="grid min-w-0 gap-1">
      <textarea
        id={inputId}
        rows={4}
        className={inputClass + " font-mono text-[0.75rem]"}
        placeholder={str(c.placeholder) || tr("One per line")}
        value={text}
        onChange={(e) => {
          // Keep only the text the entries came from: a paste far past
          // the item cap is cut where scanning stopped, not held whole.
          const { items, end } = scanListText(e.target.value, dedupe);
          setText(end < e.target.value.length ? e.target.value.slice(0, end) : e.target.value);
          onChange?.(items);
        }}
      />
      <div className="text-[0.72rem] text-[var(--color-text-muted)]">
        {tCount(parsed.length, "{0} item", "{0} items", [parsed.length.toLocaleString(getLanguage())])}
        {dedupe && raw > parsed.length ? tCount(raw - parsed.length, " · {0} duplicate removed", " · {0} duplicates removed") : ""}
        {max !== undefined ? tr(" · max {0}", [max.toLocaleString(getLanguage())]) : ""}
      </div>
    </div>
  );
}

function IncludeExcludeInput({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const v: IncludeExclude =
    value && typeof value === "object" && !Array.isArray(value)
      ? {
          include: Array.isArray((value as IncludeExclude).include) ? (value as IncludeExclude).include : [],
          exclude: Array.isArray((value as IncludeExclude).exclude) ? (value as IncludeExclude).exclude : [],
        }
      : { include: [], exclude: [] };
  const [side, setSide] = useState<"include" | "exclude">("include");
  const { locked } = useCard();
  const names = { include: str(c.include_label).trim() || tr("Include"), exclude: str(c.exclude_label).trim() || tr("Exclude") };
  // The adder is gone once the card locks, so the field's id, label, help
  // and error state live on this always-rendered group (as for multi_select).
  const labelId = inputId ? `${inputId}-label` : undefined;
  const taken = new Set([...v.include, ...v.exclude]);
  const set = (next: IncludeExclude) => onChange?.(next);
  const lane = (k: "include" | "exclude") => {
    const other = k === "include" ? "exclude" : "include";
    return (
      <div className="grid min-w-0 content-start gap-1 rounded-[var(--radius-md)] border border-[var(--color-border)] p-2" data-lane={k}>
        <div className="text-[0.72rem] font-medium" style={{ color: k === "include" ? "var(--color-success)" : "var(--color-danger)" }}>
          {names[k]} ({v[k].length})
        </div>
        <div className="flex flex-wrap gap-1">
          {v[k].length === 0 ? <span className="text-[0.72rem] text-[var(--color-text-muted)]">{tr("None\u0004item")}</span> : null}
          {v[k].map((x) => (
            <Chip
              key={x}
              text={labelFor(c, x)}
              onRemove={locked ? undefined : () => set({ ...v, [k]: v[k].filter((y) => y !== x) })}
              extra={
                locked ? undefined : (
                  <button
                    type="button"
                    title={tr("Move to {0}", [names[other]])}
                    aria-label={tr("Move {0} to {1}", [x, names[other]])}
                    className="rounded-full px-1 text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
                    onClick={() => set({ ...v, [k]: v[k].filter((y) => y !== x), [other]: [...v[other], x] })}
                  >
                    ⇄
                  </button>
                )
              }
            />
          ))}
        </div>
      </div>
    );
  };
  return (
    <div className="grid min-w-0 gap-1.5" role="group" id={inputId} aria-labelledby={labelId}>
      <div className="grid min-w-0 grid-cols-1 gap-1.5 sm:grid-cols-2">
        {lane("include")}
        {lane("exclude")}
      </div>
      {!locked && taken.size < MAX_CHOICE_ITEMS ? (
        <div className="grid min-w-0 gap-1">
          <div className="flex items-center gap-1 text-[0.72rem] text-[var(--color-text-muted)]">
            {tr("Add to:")}
            {(["include", "exclude"] as const).map((k) => (
              <button
                key={k}
                type="button"
                aria-pressed={side === k}
                onClick={() => setSide(k)}
                className={[
                  "rounded-full border px-2 py-0.5",
                  side === k ? "border-[var(--color-accent)] text-[var(--color-text-primary)]" : "border-[var(--color-border-strong)]",
                ].join(" ")}
              >
                {names[k]}
              </button>
            ))}
          </div>
          <Adder
            c={c}
            taken={taken}
            inputId={inputId ? `${inputId}-add` : undefined}
            labelledBy={labelId}
            onAdd={(x) => set({ ...v, [side]: [...v[side], x] })}
          />
        </div>
      ) : null}
    </div>
  );
}

// Repeater items get client-side identities for React keys and open state:
// keyed by position, an item's stateful controls (an adder's half-typed
// query, an include/exclude lane choice) would move to the next item after a
// remove or duplicate.
let itemKeySeq = 0;
function freshKeys(n: number): number[] {
  return Array.from({ length: n }, () => ++itemKeySeq);
}

function Repeater({ c, value, onChange, inputId }: Parameters<Renderer>[0]) {
  const { values, locked: cardLocked, epoch } = useCard();
  // A disabled repeater (or one nested in a disabled scope) keeps its expand
  // toggles usable but offers no add / duplicate / remove, and its fields
  // disable through ItemContext.
  const locked = cardLocked || c.disabled === true;
  const fields = children(c, "fields");
  const items = Array.isArray(value) ? (value as Values[]) : [];
  const id = str(c.id);
  const min = numOr(c.min_items) ?? 0;
  const max = numOr(c.max_items) ?? 200;
  const [keys, setKeys] = useState<number[]>(() => freshKeys(items.length));
  // The first item starts open.
  const [openKeys, setOpenKeys] = useState<Set<number>>(() => new Set(keys.slice(0, 1)));
  // The value was replaced from outside (a restored draft, an adopted answer
  // — the card bumps its epoch — or a length this repeater did not make):
  // identities can no longer be matched, so the items start afresh.
  const [seenEpoch, setSeenEpoch] = useState(epoch);
  let itemKeys = keys;
  if (keys.length !== items.length || seenEpoch !== epoch) {
    itemKeys = freshKeys(items.length);
    setKeys(itemKeys);
    setSeenEpoch(epoch);
    setOpenKeys(new Set(itemKeys.slice(0, 1)));
  }
  const toggleOpen = (k: number) =>
    setOpenKeys((s) => {
      const n = new Set(s);
      if (n.has(k)) n.delete(k);
      else n.add(k);
      return n;
    });
  const update = (next: Values[], nextKeys: number[], open?: number) => {
    setKeys(nextKeys);
    if (open !== undefined) setOpenKeys((s) => new Set(s).add(open));
    onChange?.(next);
  };
  const labelTpl = str(c.item_label);
  const ref = useRef<HTMLDivElement | null>(null);
  const keysRef = useRef(itemKeys);
  useEffect(() => {
    keysRef.current = itemKeys;
  });
  useReveal(ref, (path) => {
    // Paths into this repeater read "<id>[<index>].<field>".
    if (!path.startsWith(`${id}[`)) return;
    const i = Number.parseInt(path.slice(id.length + 1), 10);
    const k = Number.isInteger(i) ? keysRef.current[i] : undefined;
    if (k !== undefined) setOpenKeys((s) => new Set(s).add(k));
  });
  return (
    // One labelled group: the field label names it, and InputField ties the
    // help, error and required state to it.
    <div ref={ref} className="grid min-w-0 gap-1.5" role="group" id={inputId} aria-labelledby={inputId ? `${inputId}-label` : undefined}>
      {items.map((item, i) => {
        const k = itemKeys[i];
        const scope = scopeFor(values, item, i);
        // A template can render blank (an empty field it reads): fall back
        // so the expand button keeps a name.
        const label = (labelTpl ? renderTemplate(labelTpl, scope).trim() : "") || tr("Item {0}", [i + 1]);
        const open = openKeys.has(k);
        return (
          <div key={k} className="min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border)]" data-repeater-item={i}>
            <div className="flex min-w-0 items-center gap-2 px-2.5 py-1.5">
              <button type="button" aria-expanded={open} onClick={() => toggleOpen(k)} className="flex min-w-0 flex-1 items-center gap-1.5 text-left">
                <span aria-hidden className="text-[0.7rem] text-[var(--color-text-muted)]">
                  {open ? "▾" : "▸"}
                </span>
                <span className="truncate font-medium">{label}</span>
              </button>
              {!locked ? (
                <>
                  {items.length < max ? (
                    <button
                      type="button"
                      className="text-[0.72rem] text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
                      onClick={() => {
                        const [dup] = freshKeys(1);
                        update(
                          [...items.slice(0, i + 1), { ...item }, ...items.slice(i + 1)],
                          [...itemKeys.slice(0, i + 1), dup, ...itemKeys.slice(i + 1)],
                          dup,
                        );
                      }}
                    >
                      {tr("Duplicate")}
                    </button>
                  ) : null}
                  {items.length > min ? (
                    <button
                      type="button"
                      className="text-[0.72rem] text-[var(--color-text-muted)] hover:text-[var(--color-danger)]"
                      onClick={() =>
                        update(
                          items.filter((_, j) => j !== i),
                          itemKeys.filter((_, j) => j !== i),
                        )
                      }
                    >
                      {tr("Remove")}
                    </button>
                  ) : null}
                </>
              ) : null}
            </div>
            {open ? (
              <div className="grid min-w-0 gap-3 border-t border-[var(--color-border)] p-2.5">
                <ItemContext.Provider value={{ repeater: id, index: i, item, disabled: c.disabled === true }}>
                  <Nodes list={fields} />
                </ItemContext.Provider>
              </div>
            ) : null}
          </div>
        );
      })}
      {!locked && items.length < max ? (
        <div>
          <button
            type="button"
            className={actionButton}
            onClick={() => {
              const [added] = freshKeys(1);
              update([...items, newItem(fields)], [...itemKeys, added], added);
            }}
          >
            + {str(c.add_label).trim() || tr("Add")}
          </button>
        </div>
      ) : null}
    </div>
  );
}

// ───────────────────────── registry ─────────────────────────

// Keep in step with internal/genui/spec.go `components` and
// internal/genui/testdata/catalog.json (GenerativeCard.test.tsx pins it).
export const RENDERERS: Record<string, Renderer> = {
  section: Section,
  columns: Columns,
  tabs: Tabs,
  divider: Divider,
  heading: Heading,
  text: Text,
  callout: Callout,
  badges: Badges,
  stat: Stat,
  facts: Facts,
  table: Table,
  status_list: StatusList,
  progress: Progress,
  chart: Chart,
  code: Code,
  link: LinkNode,
  diff: Diff,
  text_input: TextInput,
  number: NumberInput,
  slider: Slider,
  select: Select,
  choice: Choice,
  multi_select: MultiSelect,
  toggle: Toggle,
  date: DateInput,
  list_input: ListInput,
  include_exclude: IncludeExcludeInput,
  repeater: Repeater,
};
