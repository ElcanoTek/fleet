// Editing an email on its approval card (docs/APPROVAL-EMAIL-EDIT.md): what
// the server says may be edited, what the person has typed so far, and what
// was sent. The server checks every edit again; nothing here is trusted.

import { useSyncExternalStore } from "react";

/** The editable fields, in card order, under the names the server uses. */
export const EMAIL_EDIT_FIELDS = ["to", "cc", "bcc", "subject", "body"] as const;
export type EmailEditField = (typeof EMAIL_EDIT_FIELDS)[number];

/** Why a body cannot be edited: its design, its length, not in the call, or in it twice. */
export type EmailBodyLock = "formatted" | "large" | "absent" | "copied";

/** What a pending email card offers to edit: each editable field's staged text. */
export type EmailEditable = {
  fields: Partial<Record<EmailEditField, string>>;
  bodyFormat?: "plain" | "html";
  bodyLocked?: EmailBodyLock;
  /** Recipient fields the call names a second time, so they cannot be edited. */
  copied?: EmailEditField[];
};

/** The fields an approved email was sent with instead of the staged ones. */
export type EmailEdit = { to?: string[]; cc?: string[]; bcc?: string[]; subject?: string; body?: string };

function record(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

function strings(value: unknown): string[] | null {
  return Array.isArray(value) && value.every((v) => typeof v === "string") ? (value as string[]) : null;
}

/**
 * Re-checks a pending card's `email_editable`. The body to start from is the
 * staged argument itself (`frozen_args.args.content`), never the card's
 * preview, which may be cut. Undefined when nothing can be edited.
 */
export function parseEmailEditable(value: unknown, frozenArgs: unknown): EmailEditable | undefined {
  const v = record(value);
  const offered = strings(v?.fields);
  if (!v || !offered) return undefined;
  const fields: EmailEditable["fields"] = {};
  for (const field of EMAIL_EDIT_FIELDS) {
    if (!offered.includes(field)) continue;
    if (field === "subject") {
      if (typeof v.subject !== "string") return undefined;
      fields.subject = v.subject;
    } else if (field === "body") {
      const body = record(record(frozenArgs)?.args)?.content;
      if (typeof body !== "string") return undefined;
      // A text box holds \n only, so the start text does too.
      fields.body = body.replaceAll("\r\n", "\n");
    } else {
      const list = strings(v[field]);
      if (!list) return undefined;
      fields[field] = list.join(", ");
    }
  }
  if (Object.keys(fields).length === 0) return undefined;
  const locked = v.body_locked;
  const copied = EMAIL_EDIT_FIELDS.filter((field) => strings(v.copied)?.includes(field));
  return {
    fields,
    bodyFormat: v.body_format === "html" ? "html" : v.body_format === "plain" ? "plain" : undefined,
    bodyLocked: locked === "formatted" || locked === "large" || locked === "absent" || locked === "copied" ? locked : undefined,
    ...(copied.length > 0 ? { copied } : {}),
  };
}

/** A second copy of an email's recipients or text, under the call's own name for it. */
export type EmailCopy = { name: string; text: string };

export function parseEmailCopies(value: unknown): EmailCopy[] {
  if (!Array.isArray(value)) return [];
  return value.flatMap((entry) => {
    const { name, text } = record(entry) ?? {};
    return typeof name === "string" && typeof text === "string" ? [{ name, text }] : [];
  });
}

/** Re-checks a settled card's `email_edit`: the changed fields as sent. */
export function parseEmailEdit(value: unknown): EmailEdit | undefined {
  const v = record(value);
  if (!v) return undefined;
  const out: EmailEdit = {};
  for (const field of ["to", "cc", "bcc"] as const) {
    if (!(field in v)) continue;
    const list = strings(v[field]);
    if (!list) return undefined;
    out[field] = list;
  }
  for (const field of ["subject", "body"] as const) {
    if (!(field in v)) continue;
    if (typeof v[field] !== "string") return undefined;
    out[field] = v[field] as string;
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

/**
 * An edit in progress. `base` is the staged text it started from, kept because
 * a settled card no longer says what was editable.
 */
export type EmailDraft = { base: EmailEditable; values: Partial<Record<EmailEditField, string>> };

// The drafts live outside the cards, by approval id: a card unmounts when the
// transcript scrolls it away, when another chat is opened and when a poll
// re-reads the chat, and none of those may lose what a person typed. They are
// kept in memory only: an unsent email is not written to browser storage.
const drafts = new Map<string, EmailDraft>();
const listeners = new Set<() => void>();

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function emailDraft(id: string): EmailDraft | undefined {
  return drafts.get(id);
}

export function setEmailDraft(id: string, draft: EmailDraft | undefined) {
  if (draft) drafts.set(id, draft);
  else if (!drafts.delete(id)) return;
  for (const listener of listeners) listener();
}

/** Starts editing, or goes on with the draft the card already has. */
export function beginEmailDraft(id: string, base: EmailEditable) {
  if (!drafts.has(id)) setEmailDraft(id, { base, values: { ...base.fields } });
}

// The grouped card opens an email's form on another card, which mounts after
// the click: it asks here whether the focus is to come with it.
let focusOnMount: string | null = null;

/** beginEmailDraft for a form that opens on a card about to mount. */
export function beginEmailDraftElsewhere(id: string, base: EmailEditable) {
  focusOnMount = id;
  beginEmailDraft(id, base);
}

export function emailDraftTakesFocus(id: string): boolean {
  return focusOnMount === id;
}

export function emailDraftTookFocus(id: string) {
  if (focusOnMount === id) focusOnMount = null;
}

export function useEmailDraft(id: string): EmailDraft | undefined {
  return useSyncExternalStore(subscribe, () => drafts.get(id));
}

/** How many of these cards hold changes that have not been sent. */
export function useUnsentEmailDrafts(ids: string[]): number {
  return useSyncExternalStore(subscribe, () =>
    ids.reduce((n, id) => {
      const draft = drafts.get(id);
      return draft && Object.keys(emailDraftChanges(draft)).length > 0 ? n + 1 : n;
    }, 0),
  );
}

/** The changed fields, as the approve request's `email_edits` sends them. */
export function emailDraftChanges(draft: EmailDraft): Partial<Record<EmailEditField, string>> {
  const out: Partial<Record<EmailEditField, string>> = {};
  for (const field of EMAIL_EDIT_FIELDS) {
    const text = draft.values[field];
    if (text !== undefined && text !== draft.base.fields[field]) out[field] = text;
  }
  return out;
}

/** Recipients compare by their list: the server re-writes the separators. */
function comparable(field: EmailEditField, text: string): string {
  if (field === "body") return text.replaceAll("\r\n", "\n");
  if (field === "subject") return text.trim();
  return text
    .split(/[,;\n]/)
    .map((part) => part.trim())
    .filter(Boolean)
    .join(", ");
}

/**
 * Whether an approved email's record holds everything in the draft. It does
 * when the draft's own Send won but its answer never arrived; the draft is
 * then finished, not unsent.
 */
export function emailDraftWasSent(draft: EmailDraft, edit: EmailEdit | undefined): boolean {
  return EMAIL_EDIT_FIELDS.every((field) => {
    const changed = emailDraftChanges(draft)[field];
    if (changed === undefined) return true;
    const sent = edit?.[field];
    if (sent === undefined) return comparable(field, changed) === comparable(field, draft.base.fields[field] ?? "");
    return comparable(field, Array.isArray(sent) ? sent.join(", ") : sent) === comparable(field, changed);
  });
}
