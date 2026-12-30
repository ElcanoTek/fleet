import { formatDate, t as tr } from "@/app/lib/i18n";

// A request the server refused because of a budget (docs/BUDGETS.md): the
// budget of the person who asked is at its limit (402), or could not be read
// (503). Nothing was started, so the caller still holds what was written.

export type BudgetRefusal =
  | {
      kind: "reached";
      /** Whose budget it is (an email). */
      person: string;
      /** When its window ends, in Unix seconds. */
      opensAt: number;
    }
  | { kind: "unavailable" };

/** The refusal in a failed response's body, or null when it is something else. */
export function parseBudgetRefusal(status: number, body: string): BudgetRefusal | null {
  if (status !== 402 && status !== 503) return null;
  let parsed: { code?: unknown; person?: unknown; opens_at?: unknown };
  try {
    parsed = JSON.parse(body) as typeof parsed;
  } catch {
    return null;
  }
  if (parsed?.code === "budget_unavailable") return { kind: "unavailable" };
  if (parsed?.code !== "budget_reached" || typeof parsed.opens_at !== "number") return null;
  return { kind: "reached", person: typeof parsed.person === "string" ? parsed.person : "", opensAt: parsed.opens_at };
}

/** The refusal in a failed response, or null when it is something else. The
 * response can still be read afterwards. */
export async function readBudgetRefusal(res: Response): Promise<BudgetRefusal | null> {
  if (res.status !== 402 && res.status !== 503) return null;
  return parseBudgetRefusal(res.status, await res.clone().text().catch(() => ""));
}

/** When a budget opens, in the reader's language and time zone. */
export function budgetOpensAt(unixSeconds: number): string {
  return formatDate(unixSeconds * 1000, { dateStyle: "medium", timeStyle: "short" });
}

/** What to tell the person whose message was refused. */
export function budgetMessageRefusal(refusal: BudgetRefusal): string {
  if (refusal.kind === "unavailable") {
    return tr("Your budget could not be checked, so your message was not sent. It is kept here. Try again in a moment.");
  }
  return tr(
    "The budget of {0} has reached its limit, so your message was not sent. It is kept here. The budget opens again on {1}, or sooner if an administrator raises the limit.",
    [refusal.person, budgetOpensAt(refusal.opensAt)],
  );
}

/** What to tell the person whose Run now was refused. */
export function budgetRunRefusal(refusal: BudgetRefusal): string {
  if (refusal.kind === "unavailable") {
    return tr("Your budget could not be checked, so this did not run. Try again in a moment.");
  }
  return tr(
    "The budget of {0} has reached its limit, so this did not run. The budget opens again on {1}, or sooner if an administrator raises the limit.",
    [refusal.person, budgetOpensAt(refusal.opensAt)],
  );
}
