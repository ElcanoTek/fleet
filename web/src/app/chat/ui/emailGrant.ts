// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md): what a
// pending email card may offer, and the person's list of what they allowed.
// The server decides every time; nothing here is trusted.

import { useEffect, useSyncExternalStore } from "react";
import { type EmailDraft } from "./emailEdit";
import { PUBLIC_MAIL_DOMAINS } from "./publicMailDomains";

/** One allowed address or domain. */
export type EmailGrantEntry = { kind: "address" | "domain"; value: string };

/** A grant named on the receipt of an email it let go. */
export type UsedEmailGrant = EmailGrantEntry & { id: string };

/** Who a pending email goes to besides the chat's owner. */
export type EmailGrantOffer = { owner: string; addresses: string[]; replyTo: string[] };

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
  const replyTo = strings(v?.reply_to);
  if (!v || typeof v.owner !== "string" || !addresses || !replyTo) return undefined;
  return { owner: v.owner, addresses, replyTo };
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
// none, and such an email always gets its card.
const PLAIN_ADDRESS = /^[a-z0-9!#$%&'*+/=?^_`{|}~.-]+@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]*[a-z][a-z0-9-]*$/;

function plainAddress(text: string): string | null {
  const address = text.trim().replace(/[A-Z]/g, (c) => c.toLowerCase());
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
  const open = addresses.filter((a) => PUBLIC_MAIL_DOMAINS.has(domainOf(a)));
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
  mcp_server?: string;
  mcp_account?: string;
};

// The person's grants, shared by every receipt and list on the page: read when
// the first one is shown, and again whenever one asks.
type Snapshot = { grants: EmailGrant[] | null; failed: boolean };
let snapshot: Snapshot = { grants: null, failed: false };
let latest = 0;
const listeners = new Set<() => void>();

function set(next: Snapshot) {
  snapshot = next;
  for (const listener of listeners) listener();
}

export async function refreshEmailGrants(): Promise<void> {
  const mine = ++latest;
  let grants: EmailGrant[] | null = null;
  try {
    const res = await fetch("/api/email-grants", { cache: "no-store" });
    const body = res.ok ? ((await res.json()) as { grants?: unknown }) : null;
    if (Array.isArray(body?.grants)) grants = body.grants as EmailGrant[];
  } catch {
    // The list says it could not be read; a receipt keeps its Remove button.
  }
  if (mine === latest) set({ grants: grants ?? snapshot.grants, failed: grants === null });
}

/** Removes a grant. Rejects when the server did not confirm it. */
export async function removeEmailGrant(id: string): Promise<void> {
  const res = await fetch(`/api/email-grants/${encodeURIComponent(id)}`, { method: "DELETE" });
  if (!res.ok) throw new Error(String(res.status));
  // A read already on its way may still hold the removed grant.
  await refreshEmailGrants();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** The person's grants. `active` false reads nothing. */
export function useEmailGrants(active = true): Snapshot {
  const state = useSyncExternalStore(subscribe, () => snapshot);
  useEffect(() => {
    if (active) void refreshEmailGrants();
  }, [active]);
  return state;
}

/** For tests: forget what was read. */
export function resetEmailGrants() {
  latest++;
  set({ grants: null, failed: false });
}
