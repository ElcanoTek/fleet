import { t as tr } from "@/app/lib/i18n";
// The user-side bubble for a card submission. The message itself is the
// machine-readable "[UI submission] card=… action=…" + JSON the model reads;
// people get the card's title, the button they pressed, and their answers by
// label — with the raw message one click away, so nothing the model saw is
// hidden from the person who sent it.

import { useContext, useState } from "react";
import type { Message } from "../history";
import type { Reply, Submission } from "./model";
import { fieldLabels, GenUiContext, passwordFields, summarizeValue } from "./transcript";

// A card answer the server refused (or never received) stays in the
// transcript until a reload; it says so, rather than reading as sent.
function NotSentNote() {
  return (
    <div role="status" data-testid="genui-not-sent" className="mt-1 text-[0.72rem] text-[var(--color-danger)]">
      {tr("Not sent. The card is still open to try again.")}
    </div>
  );
}

export function SubmissionBubble({
  submission,
  raw,
  notSent,
  message,
}: {
  submission: Submission;
  raw: string;
  notSent?: boolean;
  /** The answer's message: labels come from the card it answered. */
  message?: Message;
}) {
  const { cards, answerSpecs } = useContext(GenUiContext);
  const spec = (message && answerSpecs.get(message)) ?? cards.get(submission.cardId);
  const labels = fieldLabels(spec);
  const secrets = passwordFields(spec);
  const action = spec?.actions?.find((a) => a.id === submission.actionId)?.label ?? submission.actionId;
  const [showRaw, setShowRaw] = useState(false);
  const entries = Object.entries(submission.values);
  const isSecretEntry = (k: string, v: unknown) =>
    (secrets.has(k) || (typeof v === "string" && v.startsWith("$secret:"))) &&
    v !== null &&
    v !== undefined &&
    v !== "";
  const safeRaw = (() => {
    if (secrets.size === 0 && !entries.some(([k, v]) => isSecretEntry(k, v))) {
      return raw;
    }
    const redactVal = (val: unknown): unknown => {
      if (Array.isArray(val)) return val.map(redactVal);
      if (val && typeof val === "object") {
        const out: Record<string, unknown> = {};
        for (const [k, v] of Object.entries(val as Record<string, unknown>)) {
          out[k] = isSecretEntry(k, v) ? "••••••••" : redactVal(v);
        }
        return out;
      }
      return val;
    };
    const openIdx = raw.indexOf("{");
    const closeIdx = raw.lastIndexOf("}");
    if (openIdx < 0 || closeIdx <= openIdx) return raw;
    try {
      const parsed = JSON.parse(raw.slice(openIdx, closeIdx + 1));
      return `${raw.slice(0, openIdx)}${JSON.stringify(redactVal(parsed), null, 2)}${raw.slice(closeIdx + 1)}`;
    } catch {
      return raw;
    }
  })();
  return (
    <div
      data-testid="genui-submission-bubble"
      data-card-id={submission.cardId}
      className="user-bubble min-w-0 [overflow-wrap:anywhere] rounded-[1.1rem] bg-[var(--chat-bubble-user)] px-3 py-2.5 text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)] sm:rounded-[1.25rem] sm:px-4 sm:py-3"
    >
      <div className="flex flex-wrap items-center gap-1.5 font-medium">
        <span aria-hidden>◧</span>
        <span>{spec?.title ?? tr("Card")}</span>
        <span className="text-[var(--color-text-muted)]">· {action}</span>
        {submission.autoSubmitted ? (
          <span
            data-testid="genui-auto-submitted"
            className="rounded-full border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] px-2 py-0.5 text-[0.68rem] font-normal text-[var(--color-text-muted)]"
          >
            {tr("Auto-submitted")}
          </span>
        ) : null}
      </div>
      {entries.length > 0 ? (
        <dl className="mt-1.5 grid grid-cols-[minmax(5rem,auto)_1fr] gap-x-3 gap-y-0.5 text-[0.78rem]">
          {entries.slice(0, 12).map(([k, v]) => (
            <div key={k} className="contents">
              <dt className="text-[var(--color-text-muted)]">{labels.get(k) ?? k}</dt>
              <dd className="m-0 min-w-0">{isSecretEntry(k, v) ? "••••••••" : summarizeValue(v)}</dd>
            </div>
          ))}
        </dl>
      ) : null}
      {entries.length > 12 ? (
        <div className="mt-1 text-[0.72rem] text-[var(--color-text-muted)]">
        {entries.length - 12 === 1 ? tr("+1 more field") : tr("+{0} more fields", [entries.length - 12])}
      </div>
      ) : null}
      <button
        type="button"
        className="mt-1.5 text-[0.7rem] text-[var(--color-text-muted)] underline hover:text-[var(--color-text-primary)]"
        aria-expanded={showRaw}
        onClick={() => setShowRaw((s) => !s)}
      >
        {showRaw ? tr("Hide what was sent") : tr("Show what was sent")}
      </button>
      {notSent ? <NotSentNote /> : null}
      {showRaw ? (
        <pre
          className="mt-1 max-h-60 overflow-auto whitespace-pre-wrap break-all rounded-md bg-[var(--color-surface-inset)] p-2 text-[0.72rem]"
          style={{ fontFamily: "var(--font-code)" }}
        >
          {safeRaw}
        </pre>
      ) : null}
    </div>
  );
}

/**
 * The user-side bubble for a quick reply: the button's text as the message,
 * with the card it answered named underneath (the marker line is for the
 * model and the transcript, not for reading).
 */
export function ReplyBubble({ reply, notSent, message }: { reply: Reply; notSent?: boolean; message?: Message }) {
  const { cards, answerSpecs } = useContext(GenUiContext);
  const spec = (message && answerSpecs.get(message)) ?? cards.get(reply.cardId);
  const action = spec?.actions?.find((a) => a.id === reply.actionId)?.label ?? reply.actionId;
  return (
    <div
      data-testid="genui-reply-bubble"
      data-card-id={reply.cardId}
      className="user-bubble min-w-0 [overflow-wrap:anywhere] rounded-[1.1rem] bg-[var(--chat-bubble-user)] px-3 py-2.5 text-[0.875rem] leading-[1.55] text-[var(--color-text-primary)] sm:rounded-[1.25rem] sm:px-4 sm:py-3"
    >
      <div className="whitespace-pre-wrap">{reply.text}</div>
      <div className="mt-1 flex items-center gap-1.5 text-[0.7rem] text-[var(--color-text-muted)]">
        <span aria-hidden>◧</span>
        <span>
          {spec?.title ?? tr("Card")} · {action}
        </span>
      </div>
      {notSent ? <NotSentNote /> : null}
    </div>
  );
}
