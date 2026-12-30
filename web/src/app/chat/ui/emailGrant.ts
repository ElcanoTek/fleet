// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md): what a
// pending email card may offer, and the person's list of what they allowed.
// The server decides every time; nothing here is trusted.

import { useEffect, useState, useSyncExternalStore } from "react";
import { type EmailDraft } from "./emailEdit";
import { isPublicMailDomain } from "./publicMailDomains";

/** One allowed address or domain. */
export type EmailGrantEntry = { kind: "address" | "domain"; value: string };

/** A grant named on the receipt of an email it let go. */
export type UsedEmailGrant = EmailGrantEntry & { id: string };

/** Who a pending email goes to besides the chat's owner, and which of their
 * domains the server would allow whole. */
export type EmailGrantOffer = { owner: string; addresses: string[]; domains: string[]; replyTo: string[] };

/** The approve request's `email_grant`. */
export type EmailGrantChoice = { addresses: string[]; domains: string[] };

/** The server refuses a longer choice (maxEmailGrantEntries). */
const MAX_ENTRIES = 100;

function record(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

function strings(value: unknown): string[] | null {
  return Array.isArray(value) && value.every((v) => typeof v === "string") ? (value as string[]) : null;
}

export function parseEmailGrantOffer(value: unknown): EmailGrantOffer | undefined {
  const v = record(value);
  const addresses = strings(v?.addresses);
  const domains = strings(v?.domains);
  const replyTo = strings(v?.reply_to);
  if (!v || typeof v.owner !== "string" || !addresses || !domains || !replyTo) return undefined;
  return { owner: v.owner, addresses, domains, replyTo };
}

export function parseUsedEmailGrants(value: unknown): UsedEmailGrant[] | undefined {
  if (!Array.isArray(value) || value.length === 0) return undefined;
  const out: UsedEmailGrant[] = [];
  for (const item of value) {
    const v = record(item);
    if (!v || typeof v.id !== "string" || typeof v.value !== "string") return undefined;
    if (v.kind !== "address" && v.kind !== "domain") return undefined;
    out.push({ id: v.id, kind: v.kind, value: v.value });
  }
  return out;
}

// The one form addresses are compared in (emailgrant.Canonical): plain, ASCII,
// lower case. A name beside the address, or a domain in another script, has
// none, and such an email always gets its card. Both rules answer the same
// table of cases (internal/emailgrant/testdata/addresses.json).
const PLAIN_ADDRESS =
  /^(?=.{1,254}$)(?=[^@]{1,64}@)[a-z0-9_+'-]+(?:\.[a-z0-9_+'-]+)*@(?:(?!..--)[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?!..--)(?=[0-9-]*[a-z])[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;

export function plainAddress(text: string): string | null {
  const address = text.replace(/^ +| +$/g, "").replace(/[A-Z]/g, (c) => c.toLowerCase());
  return PLAIN_ADDRESS.test(address) ? address : null;
}

function draftAddresses(values: EmailDraft["values"]): string[] | null {
  const out: string[] = [];
  for (const field of ["to", "cc", "bcc"] as const) {
    for (const part of (values[field] ?? "").split(/[,;\n]/)) {
      if (!part.trim()) continue;
      const address = plainAddress(part);
      if (!address) return null;
      out.push(address);
    }
  }
  return out;
}

const domainOf = (address: string) => address.slice(address.lastIndexOf("@") + 1);

/**
 * What the card may offer for this email, the person's edits included: these
 * exact addresses, or the domains they are at. `exact` or `domains` is absent
 * when that choice would not let the same email go next time (a reply-to it
 * does not cover), or when every address is at a public mail provider. Null
 * offers nothing.
 */
export function emailGrantChoices(
  offer: EmailGrantOffer | undefined,
  draft: EmailDraft | undefined,
): { exact?: EmailGrantChoice; domains?: EmailGrantChoice } | null {
  if (!offer) return null;
  let addresses = offer.addresses;
  if (draft) {
    const edited = draftAddresses(draft.values);
    const base = draftAddresses(draft.base.fields);
    if (!edited || !base) return null;
    // A recipient in a field the card cannot edit stays on the email.
    addresses = [...offer.addresses.filter((a) => !base.includes(a)), ...edited];
  }
  addresses = [...new Set(addresses)].filter((a) => a !== offer.owner).sort();
  if (addresses.length === 0) return null;
  // The server has said which domains of the email as written it would allow;
  // one the person typed is judged here first, and by the server on Send.
  const staged = new Set(offer.addresses.map(domainOf));
  const open = addresses.filter((a) => {
    const domain = domainOf(a);
    return staged.has(domain) ? !offer.domains.includes(domain) : isPublicMailDomain(domain);
  });
  const domains = [...new Set(addresses.filter((a) => !open.includes(a)).map(domainOf))].sort();
  const covers = (c: EmailGrantChoice) =>
    c.addresses.length + c.domains.length <= MAX_ENTRIES &&
    offer.replyTo.every((a) => c.addresses.includes(a) || c.domains.includes(domainOf(a)));
  const exact = { addresses, domains: [] };
  const wide = { addresses: open, domains };
  const out = {
    ...(covers(exact) ? { exact } : {}),
    ...(domains.length > 0 && covers(wide) ? { domains: wide } : {}),
  };
  return out.exact || out.domains ? out : null;
}

/** A grant as GET /api/email-grants lists it. */
export type EmailGrant = UsedEmailGrant & {
  conversation_id: string;
  conversation_title: string;
  tool?: string;
  mcp_server?: string;
  mcp_account?: string;
};

/** Where a card's grants hold: its chat, tool and connector account. */
export type EmailGrantScope = { conversationId: string; tool: string; server?: string; account?: string };

/** The listed grant that lets this entry's emails go now: the same one, or one
 * given again since. */
export function listedEmailGrant(
  grants: EmailGrant[] | null,
  entry: EmailGrantEntry & { id?: string },
  scope: EmailGrantScope,
): EmailGrant | undefined {
  return (
    grants?.find((g) => g.id === entry.id) ??
    grants?.find(
      (g) =>
        g.kind === entry.kind &&
        g.value === entry.value &&
        g.conversation_id === scope.conversationId &&
        g.tool === scope.tool &&
        (g.mcp_server ?? "") === (scope.server ?? "") &&
        (g.mcp_account ?? "") === (scope.account ?? ""),
    )
  );
}

// The person's grants, shared by every card and list on the page. Reads are
// numbered as they start: `read` is the newest that gave the list, `failed`
// that the newest one to end did not. `removed` holds what this page removed,
// so a read that began before that, or one that fails after it, cannot bring a
// grant back.
type Snapshot = { grants: EmailGrant[] | null; failed: boolean; read: number; removed: ReadonlySet<string> };
const EMPTY: Snapshot = { grants: null, failed: false, read: 0, removed: new Set() };
let snapshot = EMPTY;
let started = 0;
let ended = 0;
let reading: Promise<void> | null = null;
const listeners = new Set<() => void>();

function set(next: Snapshot) {
  snapshot = next;
  for (const listener of listeners) listener();
}

export function refreshEmailGrants(): Promise<void> {
  const read = readEmailGrants().finally(() => {
    if (reading === read) reading = null;
  });
  reading = read;
  return read;
}

async function readEmailGrants(): Promise<void> {
  const mine = ++started;
  let grants: EmailGrant[] | null = null;
  try {
    const res = await fetch("/api/email-grants", { cache: "no-store" });
    const body = res.ok ? ((await res.json()) as { grants?: unknown }) : null;
    if (Array.isArray(body?.grants)) grants = body.grants as EmailGrant[];
  } catch {
    // The list says it could not be read; a receipt keeps its Remove button.
  }
  if (mine < ended) return;
  ended = mine;
  set(
    grants
      ? { ...snapshot, grants: grants.filter((g) => !snapshot.removed.has(g.id)), failed: false, read: mine }
      : { ...snapshot, failed: true },
  );
}

/** Reads the list unless a read later than number `after` has started. One on
 * its way that is older ends first, so at most one waits. */
function readLaterThan(after: number) {
  if (started > after) return;
  if (reading) void reading.then(() => readLaterThan(after));
  else void refreshEmailGrants();
}

/** Asks the server to remove a grant. Rejects when it did not confirm it. */
export async function deleteEmailGrant(id: string): Promise<void> {
  const res = await fetch(`/api/email-grants/${encodeURIComponent(id)}`, { method: "DELETE" });
  if (!res.ok) throw new Error(String(res.status));
}

/** Takes a grant the server confirmed removed off the page, whatever becomes
 * of the read after it. */
export function dropEmailGrant(id: string) {
  set({
    ...snapshot,
    grants: snapshot.grants?.filter((g) => g.id !== id) ?? null,
    removed: new Set([...snapshot.removed, id]),
  });
  void refreshEmailGrants();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** The person's grants. `fresh`: the list was read after this component
 * appeared, so a grant that is not in it is gone. Before that, the grant may
 * only be newer than the list. */
export function useEmailGrants(): Snapshot & { fresh: boolean } {
  const state = useSyncExternalStore(subscribe, () => snapshot);
  const [before] = useState(() => started);
  useEffect(() => readLaterThan(before), [before]);
  return { ...state, fresh: state.read > before };
}

/** For tests: forget what was read. */
export function resetEmailGrants() {
  ended = ++started;
  reading = null;
  set(EMPTY);
}
