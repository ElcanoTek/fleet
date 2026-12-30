// The email card's edit mode (docs/APPROVAL-EMAIL-EDIT.md): the fields a
// person may change, the Send and Cancel edit buttons, and what the card says
// when it closed before the changes were sent. The email card and the generic
// card (a template email) share them. The draft itself is in emailEdit.ts.

import { useEffect, useId, useRef } from "react";
import { t as tr } from "@/app/lib/i18n";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import type { ApprovalStatus } from "./history";
import {
  EMAIL_EDIT_FIELDS,
  type EmailBodyLock,
  type EmailCopy,
  type EmailDraft,
  emailDraftChanges,
  type EmailEditField,
  setEmailDraft,
} from "./emailEdit";

export function emailFieldLabel(field: EmailEditField): string {
  switch (field) {
    case "to":
      return tr("To:");
    case "cc":
      return tr("Cc:");
    case "bcc":
      return tr("Bcc:");
    case "subject":
      return tr("Subject:");
    case "body":
      return tr("Body:");
  }
}

function lockedBodyText(lock: EmailBodyLock): string {
  switch (lock) {
    case "formatted":
      return tr("This email has a designed layout, so its text can't be edited here. To change the text, cancel and ask the assistant.");
    case "large":
      return tr("This email is too long to edit its text here. To change the text, cancel and ask the assistant.");
    case "absent":
      return tr("This email's text is not part of this request (a template may fill it in), so it can't be edited here.");
    case "copied":
      return tr("This email carries its text a second time in another field, so it can't be edited here. To change the text, cancel and ask the assistant.");
  }
}

// A field shown in its place in the form without a box, and why.
function LockedField({ testId, label, children }: { testId: string; label?: string; children: string }) {
  return (
    <p data-testid={testId} className="text-[0.75rem] text-[var(--color-text-secondary)]">
      {label ? <span className="font-medium text-[var(--color-text-primary)]">{label} </span> : null}
      {children}
    </p>
  );
}

/** What the email carries beside the fields the card shows, under the call's own names. */
export function EmailCopies({ copies }: { copies: EmailCopy[] }) {
  if (copies.length === 0) return null;
  return (
    <div
      data-testid="email-copies"
      className="mt-2 grid min-w-0 gap-1 rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 py-1.5 text-[0.78rem] text-[var(--color-text-secondary)]"
    >
      <p>{tr("This email also has these fields. The mail connector decides which copy it uses:")}</p>
      {copies.map((copy, i) => (
        <div key={i} className="min-w-0">
          <code dir="ltr" className="text-[0.72rem] text-[var(--color-card-text-muted)]">{copy.name}</code>
          <pre
            dir="auto"
            className="mt-0.5 max-h-40 min-w-0 max-w-full overflow-auto whitespace-pre-wrap rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)] [overflow-wrap:anywhere]"
            style={{ fontFamily: "var(--font-code)" }}
          >
            {copy.text}
          </pre>
        </div>
      ))}
    </div>
  );
}

export function EmailEditFields({
  approvalId,
  draft,
  readOnly,
  focusFirst,
}: {
  approvalId: string;
  draft: EmailDraft;
  // While it is being sent: read-only, not disabled, so a field keeps the focus.
  readOnly: boolean;
  // Only right after Edit is pressed: a card that mounts again with a draft
  // (scrolled back into view) must not take the focus.
  focusFirst: boolean;
}) {
  const id = useId();
  const rootRef = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    if (focusFirst) rootRef.current?.querySelector<HTMLElement>("input, textarea")?.focus();
  }, [focusFirst]);
  const { base, values } = draft;
  const change = (field: EmailEditField, text: string) =>
    setEmailDraft(approvalId, { base, values: { ...values, [field]: text } });
  const fields = EMAIL_EDIT_FIELDS.filter((field) => base.fields[field] !== undefined);
  const hasRecipients = fields.some((field) => field !== "subject" && field !== "body");

  return (
    <div
      ref={rootRef}
      role="group"
      aria-label={tr("Edit the email")}
      data-testid="email-edit-form"
      className="grid min-w-0 gap-2.5"
    >
      {fields.map((field) => {
        const inputId = `${id}-${field}`;
        const hintId =
          field === "body" ? (base.bodyFormat === "html" ? `${id}-html` : undefined) : field === "subject" ? undefined : `${id}-list`;
        const shared = {
          id: inputId,
          value: values[field] ?? "",
          readOnly,
          "aria-describedby": hintId,
          "data-testid": `email-edit-${field}`,
        };
        return (
          <div key={field} className="grid min-w-0 gap-1">
            <Label htmlFor={inputId}>{emailFieldLabel(field)}</Label>
            {field === "subject" ? (
              <Input {...shared} type="text" dir="auto" onChange={(e) => change(field, e.target.value)} />
            ) : field === "body" ? (
              <Textarea
                {...shared}
                dir={base.bodyFormat === "html" ? "ltr" : "auto"}
                className="max-h-[24rem] min-h-40 overflow-y-auto break-words"
                onChange={(e) => change(field, e.target.value)}
              />
            ) : (
              // A text area, so a long list of addresses wraps and stays in
              // view. Addresses read left to right in every language.
              <Textarea
                {...shared}
                dir="ltr"
                rows={1}
                autoCapitalize="off"
                autoCorrect="off"
                spellCheck={false}
                className="max-h-40 min-h-10 overflow-y-auto [overflow-wrap:anywhere]"
                onChange={(e) => change(field, e.target.value)}
              />
            )}
            {field === "body" && base.bodyFormat === "html" ? (
              <p id={`${id}-html`} className="text-[0.72rem] text-[var(--color-card-text-muted)]">
                {tr("This text is HTML. Keep its tags; only simple ones without styles can be used.")}
              </p>
            ) : null}
          </div>
        );
      })}
      {hasRecipients ? (
        <p id={`${id}-list`} className="text-[0.72rem] text-[var(--color-card-text-muted)]">
          {tr("Separate addresses with commas. The sender and the attachments stay the same.")}
        </p>
      ) : null}
      {(base.copied ?? []).map((field) => (
        <LockedField key={field} testId={`email-edit-${field}-locked`} label={emailFieldLabel(field)}>
          {tr("This email names these recipients a second time in another field, so they can't be edited here. To change them, cancel and ask the assistant.")}
        </LockedField>
      ))}
      {base.bodyLocked ? <LockedField testId="email-edit-body-locked">{lockedBodyText(base.bodyLocked)}</LockedField> : null}
    </div>
  );
}

export function EmailEditActions({
  submitting,
  expired,
  error,
  onSend,
  onCancelEdit,
}: {
  submitting: "send" | "cancel" | null;
  expired: boolean;
  // What the server asked to change, in its words.
  error: string | null;
  onSend: () => void;
  onCancelEdit: () => void;
}) {
  return (
    <>
      {error ? (
        <p
          role="alert"
          data-testid="email-edit-error"
          className="break-words text-[0.78rem] leading-[1.45]"
          style={{ color: "var(--color-danger-text)" }}
        >
          {tr("Not sent yet: {0}", [error])}
        </p>
      ) : null}
      {expired ? (
        <p role="status" data-testid="email-edit-expired" className="text-[0.78rem] text-[var(--color-text-secondary)]">
          {tr("This card timed out, so your changes were not sent. Your text stays here so you can copy it.")}
        </p>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        <Button type="button" size="sm" data-testid="email-edit-send" disabled={submitting !== null || expired} onClick={onSend}>
          {submitting === "send" ? tr("Sending…") : tr("Send edited email")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="outline"
          data-testid="email-edit-cancel"
          disabled={submitting !== null}
          onClick={onCancelEdit}
        >
          {tr("Cancel edit")}
        </Button>
      </div>
    </>
  );
}

/**
 * A closed card whose draft was never sent: says so, and keeps what the person
 * wrote until they dismiss it.
 */
export function EmailEditUnsent({
  approvalId,
  draft,
  status,
}: {
  approvalId: string;
  draft: EmailDraft;
  status: ApprovalStatus;
}) {
  const changes = emailDraftChanges(draft);
  return (
    <Alert data-testid="email-edit-unsent" className="mt-2">
      <AlertDescription className="grid min-w-0 gap-1.5">
        <p>
          {status === "rejected"
            ? tr("This card closed before you sent your changes, so they were not sent. This is what you wrote:")
            : tr("This card was approved without your changes, so they were not sent. This is what you wrote:")}
        </p>
        <EmailFieldList values={changes} />
        <div>
          <Button type="button" size="sm" variant="outline" onClick={() => setEmailDraft(approvalId, undefined)}>
            {tr("Dismiss")}
          </Button>
        </div>
      </AlertDescription>
    </Alert>
  );
}

/** The given fields as text, in card order. An emptied field shows a dash. */
export function EmailFieldList({ values }: { values: Partial<Record<EmailEditField, string>> }) {
  return (
    <div className="grid min-w-0 gap-1 text-[0.78rem] text-[var(--color-text-secondary)]">
      {EMAIL_EDIT_FIELDS.filter((field) => values[field] !== undefined).map((field) => (
        <div key={field} className="min-w-0 [overflow-wrap:anywhere]" data-field={field}>
          <span className="text-[var(--color-card-text-muted)]">{emailFieldLabel(field)} </span>
          {field === "body" ? (
            <pre
              dir="auto"
              className="mt-0.5 max-h-[16rem] min-w-0 max-w-full overflow-auto whitespace-pre-wrap rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.75rem] text-[var(--color-text-primary)] [overflow-wrap:anywhere]"
              style={{ fontFamily: "var(--font-code)" }}
            >
              {values.body}
            </pre>
          ) : (
            <bdi>{values[field] || "—"}</bdi>
          )}
        </div>
      ))}
    </div>
  );
}
