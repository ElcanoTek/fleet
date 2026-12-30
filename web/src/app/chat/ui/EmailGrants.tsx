// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md), wherever
// it is shown: the choice on a pending email card, the receipt of an email
// that went on it, and the list of what the person allowed.

import { useId, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { formatList, languageDir, t as tr } from "@/app/lib/i18n";
import { rich, richList } from "@/app/lib/i18n/rich";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import {
  deleteEmailGrant,
  dropEmailGrant,
  type EmailGrant,
  type EmailGrantChoice,
  type emailGrantChoices,
  type EmailGrantEntry,
  type EmailGrantScope,
  listedEmailGrant,
  refreshEmailGrants,
  type UsedEmailGrant,
  useEmailGrants,
} from "./emailGrant";

/** What a grant allows, in words: the address, or anyone at the domain. */
export function emailGrantName(grant: EmailGrantEntry): string {
  return grant.kind === "domain" ? tr("Anyone with an address at {0}", [grant.value]) : grant.value;
}

/** Addresses read left to right in every language. */
function GrantValue({ children }: { children: string }) {
  return (
    <bdi dir="ltr" translate="no" className="[overflow-wrap:anywhere]">
      {children}
    </bdi>
  );
}

function GrantName({ grant }: { grant: EmailGrantEntry }) {
  return grant.kind === "domain" ? rich("Anyone with an address at {0}", <GrantValue>{grant.value}</GrantValue>) : <GrantValue>{grant.value}</GrantValue>;
}

export type EmailGrantPick = "off" | "exact" | "domains";

/** The request's `email_grant` for what is picked, or undefined for nothing. */
export function pickedEmailGrant(
  choices: ReturnType<typeof emailGrantChoices>,
  pick: EmailGrantPick,
): EmailGrantChoice | undefined {
  return pick === "off" ? undefined : choices?.[pick];
}

const HINT = "text-[0.72rem] leading-[1.45] text-[var(--color-card-text-muted)]";

/** The choice on a pending email card: off, these addresses, or their domains. */
export function EmailGrantPicker({
  choices,
  pick,
  onPick,
}: {
  choices: NonNullable<ReturnType<typeof emailGrantChoices>>;
  pick: EmailGrantPick;
  onPick: (pick: EmailGrantPick) => void;
}) {
  const id = useId();
  const on = pickedEmailGrant(choices, pick) !== undefined;
  const options = (["exact", "domains"] as const).filter((o) => choices[o]);
  return (
    <div data-testid="email-grant" className="grid min-w-0 gap-1.5">
      <div className="flex items-center gap-2">
        <Checkbox
          id={id}
          data-testid="email-grant-on"
          checked={on}
          onCheckedChange={(v) => onPick(v === true ? options[0] : "off")}
        />
        <Label htmlFor={id} className="text-[0.75rem] font-normal text-[var(--color-text-secondary)]">
          {tr("Don't ask again in this chat for these recipients")}
        </Label>
      </div>
      {on ? (
        <div className="grid min-w-0 gap-2 ps-6">
          <RadioGroup
            // Radix lays its group out left to right unless told otherwise.
            dir={languageDir()}
            value={pick}
            onValueChange={(v) => onPick(v as EmailGrantPick)}
            aria-label={tr("Don't ask again in this chat for these recipients")}
            className="gap-1.5"
          >
            {options.map((option) => {
              const { addresses, domains } = choices[option] as EmailGrantChoice;
              const names = [
                ...domains.map((value) => ({ kind: "domain", value }) as const),
                ...addresses.map((value) => ({ kind: "address", value }) as const),
              ];
              return (
                <div key={option} className="flex min-w-0 items-start gap-2">
                  <RadioGroupItem id={`${id}-${option}`} value={option} data-testid={`email-grant-${option}`} className="mt-0.5" />
                  <Label
                    htmlFor={`${id}-${option}`}
                    className="block min-w-0 text-[0.75rem] leading-[1.5] font-normal text-[var(--color-text-primary)]"
                  >
                    {option === "exact"
                      ? rich("Only {0}", richList(names.map((n) => <GrantName key={n.value} grant={n} />)))
                      : richList(names.map((n) => <GrantName key={n.value} grant={n} />))}
                  </Label>
                </div>
              );
            })}
          </RadioGroup>
          <p className={`m-0 ${HINT}`}>
            {tr("After you send this, emails in this chat that go only to them, or to you, are sent without this card (up to 20 in 24 hours), each with a receipt. Remove this at any time in Patrols & timers or in Settings.")}
          </p>
        </div>
      ) : null}
    </div>
  );
}

/** Why the choice is not there: a grant is for emails as Private as the
 * assistant's own, so one given with Private changed would never apply. */
export function EmailGrantNotWithPrivate() {
  return (
    <p data-testid="email-grant-not-private" className={`m-0 ${HINT}`}>
      {tr("You changed Private for this email, so you can't also choose not to be asked again: the next email wouldn't have that change.")}
    </p>
  );
}

/** Why an email the chat's grants cover is asked about after all. */
export function EmailGrantHeld() {
  return (
    <p data-testid="email-grant-held" className={`m-0 ${HINT}`}>
      {tr("You chose not to be asked about these recipients, but 20 emails already went without asking in this chat in the last 24 hours, so this one needs you.")}
    </p>
  );
}

/** On the card just sent: what the person allowed with it, as long as it holds. */
export function EmailGrantGiven({ choice, scope }: { choice: EmailGrantChoice; scope: EmailGrantScope }) {
  const { grants, fresh } = useEmailGrants();
  const entries: EmailGrantEntry[] = [
    ...choice.domains.map((value) => ({ kind: "domain", value }) as const),
    ...choice.addresses.map((value) => ({ kind: "address", value }) as const),
  ];
  const held = fresh ? entries.filter((e) => listedEmailGrant(grants, e, scope)) : entries;
  return (
    <p data-testid="email-grant-given" className={`m-0 mt-2 [overflow-wrap:anywhere] ${HINT}`}>
      {held.length > 0
        ? tr("You won't be asked again in this chat for: {0}", [formatList(held.map(emailGrantName))])
        : tr("Removed: emails ask again")}
    </p>
  );
}

/** Where the keyboard goes when a grant's Remove button goes away with it: the
 * next Remove in the same list, or the line that says none is left. Read
 * before the button is gone; does nothing when the focus was elsewhere. */
function focusAfterRemoval(button: HTMLButtonElement | null): () => void {
  const list = button?.closest("[data-email-grant-list]");
  if (!button || !list || document.activeElement !== button) return () => {};
  const buttons = [...list.querySelectorAll<HTMLElement>("[data-email-grant-remove]")];
  const at = buttons.indexOf(button);
  const next = buttons[at + 1] ?? buttons[at - 1];
  return () => (next?.isConnected ? next : list.querySelector<HTMLElement>("[data-email-grant-gone]"))?.focus();
}

function RemoveGrantButton({ grant, onRemoved }: { grant: UsedEmailGrant; onRemoved?: () => void }) {
  const button = useRef<HTMLButtonElement>(null);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  return (
    <span className="flex shrink-0 flex-wrap items-center gap-2">
      <Button
        ref={button}
        type="button"
        variant="outline"
        size="sm"
        data-email-grant-remove
        data-testid="email-grant-remove"
        aria-label={tr("Remove {0}", [emailGrantName(grant)])}
        aria-disabled={busy}
        onClick={async () => {
          if (busy) return;
          setBusy(true);
          setFailed(false);
          try {
            await deleteEmailGrant(grant.id);
            const moveFocus = focusAfterRemoval(button.current);
            flushSync(() => {
              onRemoved?.();
              dropEmailGrant(grant.id);
            });
            moveFocus();
          } catch {
            setFailed(true);
          } finally {
            setBusy(false);
          }
        }}
      >
        {busy ? tr("Removing…") : tr("Remove")}
      </Button>
      {failed ? (
        <span role="alert" className="text-[0.72rem] text-[var(--color-status-error-fg)]">
          {tr("Couldn't remove it. Try again.")}
        </span>
      ) : null}
    </span>
  );
}

/** On the receipt of an email that went without a card: which grants let it. */
export function EmailGrantReceipt({ grants, scope }: { grants: UsedEmailGrant[]; scope: EmailGrantScope }) {
  const { grants: listed, removed, fresh } = useEmailGrants();
  return (
    <div data-testid="email-grant-receipt" className="mt-2 grid min-w-0 gap-1.5 border-t border-[var(--color-border-subtle)] pt-2">
      <p className={`m-0 ${HINT}`}>{tr("You chose not to be asked again in this chat for:")}</p>
      <ul className="m-0 grid list-none gap-1.5 p-0">
        {grants.map((g) => {
          const now = listedEmailGrant(listed, g, scope);
          return (
            <li
              key={g.id}
              data-email-grant-list
              className="flex min-w-0 flex-wrap items-center justify-between gap-2 text-[0.78rem] text-[var(--color-text-primary)]"
            >
              <span className="min-w-0">
                <GrantName grant={g} />
              </span>
              {!now && (fresh || removed.has(g.id)) ? (
                <span data-email-grant-gone tabIndex={-1} data-testid="email-grant-removed" className={HINT}>
                  {tr("Removed: emails ask again")}
                </span>
              ) : (
                <RemoveGrantButton grant={now ?? g} />
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function GrantRows({ grants, onRemoved }: { grants: EmailGrant[]; onRemoved?: () => void }) {
  // Two connector accounts may each be allowed the same address.
  const twice = (g: EmailGrant) => grants.some((o) => o.id !== g.id && o.kind === g.kind && o.value === g.value);
  return (
    <ul className="m-0 grid list-none gap-1.5 p-0">
      {grants.map((g) => (
        <li
          key={g.id}
          data-testid="email-grant-row"
          className="flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] px-2.5 py-1.5 text-[0.8rem] text-[var(--color-text-primary)]"
        >
          <span className="min-w-0">
            <GrantName grant={g} />
            {twice(g) && g.mcp_server ? (
              <span translate="no" className={`${HINT} block`}>
                {[g.mcp_server, g.mcp_account].filter(Boolean).join(" · ")}
              </span>
            ) : null}
          </span>
          <RemoveGrantButton grant={g} onRemoved={onRemoved} />
        </li>
      ))}
    </ul>
  );
}

/** The list is on the page but could not be read again. */
function GrantsUnread() {
  return (
    <span className="flex flex-wrap items-center gap-2">
      {tr("Couldn't load this list.")}
      <Button type="button" variant="outline" size="sm" onClick={() => void refreshEmailGrants()}>
        {tr("Try again")}
      </Button>
    </span>
  );
}

/** One chat's grants, beside its approval mode. Nothing when there are none,
 * unless the last one was removed here: then it says so. */
export function ChatEmailGrants({ conversationId, labelClass }: { conversationId: string; labelClass: string }) {
  const { grants, failed } = useEmailGrants();
  const headingId = useId();
  const [removedIn, setRemovedIn] = useState<string | null>(null);
  const own = grants?.filter((g) => g.conversation_id === conversationId) ?? [];
  if (own.length === 0 && removedIn !== conversationId) return null;
  return (
    <section
      aria-labelledby={headingId}
      data-email-grant-list
      data-testid="chat-email-grants"
      className="grid content-start gap-2"
    >
      <h3 id={headingId} className={`${labelClass} m-0`}>
        {tr("Emails sent without asking")}
      </h3>
      {own.length === 0 ? (
        <p data-email-grant-gone tabIndex={-1} data-testid="chat-email-grants-gone" className={`m-0 ${HINT}`}>
          {tr("Removed: emails ask again")}
        </p>
      ) : (
        <>
          <GrantRows grants={own} onRemoved={() => setRemovedIn(conversationId)} />
          {failed ? <GrantsUnread /> : null}
          <p className="m-0 text-[0.78rem] leading-[1.45] text-[var(--color-text-muted)]">
            {tr("In every approval mode, emails in this chat that go only to them, or to you, are sent without a card. Remove one to be asked again.")}
          </p>
        </>
      )}
    </section>
  );
}

/** Every grant the person holds, by chat, for Settings. */
export function AllEmailGrants() {
  const { grants, failed } = useEmailGrants();
  if (!grants) return failed ? <GrantsUnread /> : <span>{tr("Loading…")}</span>;
  const chats = [...new Set(grants.map((g) => g.conversation_id))];
  return (
    <div data-email-grant-list className="grid gap-3">
      {grants.length === 0 ? (
        <span data-email-grant-gone tabIndex={-1} data-testid="email-grants-none">
          {tr("None yet.")}
        </span>
      ) : null}
      {failed ? <GrantsUnread /> : null}
      {chats.map((id) => {
        const own = grants.filter((g) => g.conversation_id === id);
        return (
          <div key={id} className="grid min-w-0 gap-1.5">
            <a
              href={`/chat?c=${encodeURIComponent(id)}`}
              className="w-fit max-w-full truncate text-[0.8rem] font-medium text-[var(--color-link)] underline underline-offset-2"
            >
              {own[0].conversation_title || tr("Untitled")}
            </a>
            <GrantRows grants={own} />
          </div>
        );
      })}
    </div>
  );
}
