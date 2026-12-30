import { t as tr } from "@/app/lib/i18n";

// How a patrol is doing (docs/PATROL-ALERTS.md): the server says how the last
// run ended and why, from a closed set; here that becomes a colour and a
// sentence in the reader's language. The Patrols page and the chat's Patrol
// bar both read it, so they never disagree.

/** The health fields of a chat schedule or a Patrols page row (store.PatrolHealth). */
export type PatrolHealth = {
  /** How the last run that says something ended. Absent before the first one. */
  last_result?: "succeeded" | "problem" | "failed" | string;
  last_cause?: string;
  /** The connectors a problem is about, comma separated. */
  last_detail?: string;
  last_result_at?: number;
  /** Failed scheduled runs in a row. */
  failed_runs?: number;
  /** Set when fleet paused the patrol ("failures"); absent when a person did. */
  pause_reason?: string;
  pause_cause?: string;
  /** Something went wrong and its person has not looked yet. */
  alert_unseen?: boolean;
};

/** ok: the last run went well. none: nothing to say (no run yet, or runs from
 *  before results were recorded). warn: it finished with a problem. bad: it
 *  failed, or fleet paused the patrol. */
export type PatrolTone = "ok" | "none" | "warn" | "bad";

export function patrolTone(p: PatrolHealth): PatrolTone {
  if (p.pause_reason || p.last_result === "failed") return "bad";
  if (p.last_result === "problem") return "warn";
  return p.last_result === "succeeded" ? "ok" : "none";
}

/** Why a run went wrong. The English is patrolCauseText's, internal/httpapi/patrol_alerts.go. */
export function patrolCauseText(cause: string | undefined): string {
  switch (cause) {
    case "connector_sign_in":
      return tr("A connector needs signing in again.");
    case "model_unavailable":
      return tr("The AI model did not answer.");
    case "credits_exhausted":
      return tr("The AI provider account is out of credits.");
    case "context_too_large":
      return tr("The chat has grown too long for its model.");
    case "model_error":
      return tr("The AI model refused the request.");
    case "model_not_available":
      return tr("The chat's model is no longer available.");
    case "time_limit":
      return tr("The run reached its time limit.");
    case "cost_limit":
      return tr("The run reached its cost limit.");
    case "blocked":
      return tr("A safety check stopped the run.");
    case "could_not_start":
      return tr("The run could not start.");
    default:
      return tr("Something went wrong during the run.");
  }
}

function problemText(cause: string | undefined, detail: string | undefined): string {
  return cause === "connector_sign_in" && detail
    ? tr("Needs signing in again: {0}", [detail])
    : patrolCauseText(cause);
}

/** The line under a patrol that is not doing well, "" for one that is. */
export function patrolHealthText(p: PatrolHealth): string {
  if (p.pause_reason) {
    return tr("Paused because its runs kept failing. {0}", [patrolCauseText(p.pause_cause)]);
  }
  if (p.last_result === "failed") return tr("The last run failed. {0}", [patrolCauseText(p.last_cause)]);
  if (p.last_result === "problem") {
    return tr("The last run finished with a problem. {0}", [problemText(p.last_cause, p.last_detail)]);
  }
  return "";
}

/** Whether signing a connector in again is what the patrol waits for. */
export function patrolNeedsSignIn(p: PatrolHealth): boolean {
  return p.last_result === "problem" && p.last_cause === "connector_sign_in";
}

/** How one run in the history ended: its colour and its words ("" says nothing
 *  beyond that it ran). */
export function runResult(run: { result?: string; cause?: string; detail?: string }): { tone: PatrolTone; text: string } {
  switch (run.result) {
    case "succeeded":
      return { tone: "ok", text: "" };
    case "problem":
      return { tone: "warn", text: problemText(run.cause, run.detail) };
    case "failed":
      return { tone: "bad", text: tr("Failed: {0}", [patrolCauseText(run.cause)]) };
    case "stopped":
      return { tone: "none", text: tr("Stopped by a person") };
    case "interrupted":
      return { tone: "none", text: tr("Cut off by a restart") };
    case "running":
      return { tone: "none", text: tr("Still running") };
    default:
      return { tone: "none", text: "" };
  }
}

/** A dot's fill for a tone. */
export function patrolDotClass(tone: PatrolTone): string {
  switch (tone) {
    case "ok":
      return "bg-[var(--color-state-ok)]";
    case "warn":
      return "bg-[var(--color-warning)]";
    case "bad":
      return "bg-[var(--color-danger-text)]";
    default:
      return "bg-[var(--color-text-subtle)]";
  }
}
