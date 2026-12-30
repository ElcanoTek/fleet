import type { Approval } from "./history";

// An email provider that refuses an email answers its tool call normally, with
// the refusal in the answer ({"status_code":400,"error":"…"}). The call did not
// fail, so nothing but the answer says the email did not go out. This file is
// the one place the web reads that; internal/httpapi/approval_email_outcome.go
// is the server's, and testdata/contracts/email-send-results.json pins the two
// to each other.

/** What an email sender's answer says. */
export type EmailSendAnswer = {
  /** The email did not go out. */
  refused: boolean;
  /** The provider's status, null when it gives none. */
  status: number | null;
  /** The provider's own words for why, "" when it gives none. */
  reason: string;
};

/**
 * The provider's answer as an object, or null when the text is not one (a plain
 * error, the APPROVAL_REQUIRED placeholder): callers show the text itself.
 */
export function parseEmailSendPayload(text: string): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(text);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/** status_code is a number, or text that starts with one ("400 Bad Request"). */
function answerStatus(value: unknown): number | null {
  if (typeof value === "number") return value;
  const text = typeof value === "string" ? /^(\d{3})(?: |$)/.exec(value.trim()) : null;
  return text ? Number(text[1]) : null;
}

/** Whether an answer's error field says anything. */
function hasError(value: unknown): boolean {
  if (typeof value === "string") return value.trim() !== "";
  if (value && typeof value === "object") return Object.keys(value).length > 0;
  return Boolean(value);
}

function errorReason(value: unknown): string {
  const message = value && typeof value === "object" ? (value as Record<string, unknown>).message : value;
  return typeof message === "string" ? message.trim() : "";
}

export function readEmailSendAnswer(answer: Record<string, unknown>): EmailSendAnswer {
  const status = answerStatus(answer.status_code);
  return {
    refused: hasError(answer.error) || answer.success === false || (status !== null && (status < 200 || status >= 300)),
    status,
    reason: errorReason(answer.error),
  };
}

/** A tool that sends an email, as the server names them (agentcore.IsOutboundEmailTool). */
function isOutboundEmailTool(tool: string): boolean {
  return /(^|_)send_(template_)?email$/.test(tool);
}

/** Whether `text` is an email sender's answer that says the email did not go out. */
export function emailSendRefused(tool: string, text: string | undefined): boolean {
  if (!text || !isOutboundEmailTool(tool)) return false;
  const answer = parseEmailSendPayload(text);
  return answer !== null && readEmailSendAnswer(answer).refused;
}

/**
 * The card of an email its provider refused, as a failed one. The server says
 * so itself (is_err); this keeps a card's title from ever saying "sent" over a
 * result that says it was not.
 */
export function asEmailAnswered(approval: Approval): Approval {
  return approval.status === "approved" && emailSendRefused(approval.tool, approval.resultText)
    ? { ...approval, status: "failed", resultCard: undefined }
    : approval;
}
