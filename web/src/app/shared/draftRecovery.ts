import { readPref, removePref, writePref } from "@/app/shared/lib/storage";

// draftRecovery — carries the chat's unsent message text across the full-page
// navigation of a same-tab "Sign in again" (SessionExpiredModal).
//
// The composer keeps its drafts in React state only, so leaving for /login
// would lose them. usePerConvComposerState writes them here while the session
// is expired and takes them back once when the chat next mounts. The entry is
// sessionStorage: this tab only, gone when the tab closes. It holds the draft
// text, the chats it belongs to and the account that typed it (so the next
// person to sign in in this tab is never shown it), and nothing else. Attached
// File objects cannot be stored this way; signing in from a new tab is what
// keeps those.

const DRAFT_RECOVERY_STORAGE = "fleet.chat.draftRecovery.v1";

export type RecoveredDrafts = {
  /** Unsent text per composer key (a conversation id or the new-chat key). */
  drafts: Map<string, string>;
  /** The composer key that was on screen. */
  activeKey: string;
};

/** Stores the drafts, replacing any earlier entry; no drafts clears it. */
export function saveDraftRecovery(
  email: string,
  activeKey: string,
  drafts: ReadonlyMap<string, string>,
): void {
  if (!email || drafts.size === 0) {
    clearDraftRecovery();
    return;
  }
  // Pairs, not an object: the keys are server-issued ids (see the Map note in
  // usePerConvComposerState).
  writePref(
    DRAFT_RECOVERY_STORAGE,
    JSON.stringify({ email, activeKey, drafts: [...drafts] }),
    "session",
  );
}

/** The drafts stored for this account, or null. Does not clear the entry. */
export function readDraftRecovery(email: string): RecoveredDrafts | null {
  const raw = readPref(DRAFT_RECOVERY_STORAGE, "session");
  if (!raw || !email) return null;
  try {
    const entry = JSON.parse(raw) as {
      email?: unknown;
      activeKey?: unknown;
      drafts?: unknown;
    } | null;
    if (entry?.email !== email || typeof entry.activeKey !== "string") return null;
    if (!Array.isArray(entry.drafts)) return null;
    const drafts = new Map<string, string>();
    for (const pair of entry.drafts as unknown[]) {
      if (!Array.isArray(pair)) continue;
      const [key, text] = pair as unknown[];
      if (typeof key === "string" && typeof text === "string" && text) drafts.set(key, text);
    }
    return drafts.size > 0 ? { drafts, activeKey: entry.activeKey } : null;
  } catch {
    return null;
  }
}

export function clearDraftRecovery(): void {
  removePref(DRAFT_RECOVERY_STORAGE, "session");
}
