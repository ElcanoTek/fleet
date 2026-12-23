import { t as tr } from "@/app/lib/i18n";
// useMemoryProposalActions — Save and Skip for proposed memories: one at a
// time, all that can be saved together, or every one dismissed at once. The
// chat's suggestions (chat/ui/MemoryProposalGroup.tsx) and the memory
// manager's (MemorySuggestions.tsx) share it, so an expired session, a lost
// project membership and a replaced memory are reported the same way in both.
//
// A failed save is never a dismissal, and one failure among several never
// hides behind the others: the item keeps its own error and stays pending,
// because nothing was written and the server still holds the proposal.

import { useRef, useState } from "react";
import { sendToSignIn } from "@/app/shared/lib/sessionExpired";

/** The project a proposal is saved to; null is the user's own memory. */
export type ProposalTarget = { id: string; name: string } | null;

export type ProposalOutcome =
  | { status: "saved"; savedTo?: string; teamChats?: boolean; resolutionNote?: string }
  | { status: "dismissed" };

// supersedeNote is what became of the older memory a saved proposal claimed to
// replace (#515): the accept answer's "supersede".
function supersedeNote(outcome: string | undefined): string | undefined {
  switch (outcome) {
    case "retired":
      return tr("Replaced the older fact (kept for audit, no longer used).");
    case "target_pinned":
      return tr("The older fact is pinned, so it was kept — unpin it to let this replace it.");
    case "target_changed":
      return tr("The older fact was edited since this was proposed, so it was kept.");
    case "target_missing":
      return tr("The older fact had already been deleted.");
    case "target_retired":
      return tr("The older fact was already retired.");
    default:
      return undefined;
  }
}

type Answer = { outcome: ProposalOutcome } | { error: string; signedOut?: boolean };

const unreachable = (): Answer => ({
  error: tr("Couldn't reach the server — nothing was saved or dismissed."),
});

// Always says yes or no to team chats: left out, the server's default would
// decide, against a box the user has just cleared.
async function accept(id: string, target: ProposalTarget, teamChats: boolean): Promise<Answer> {
  let response: Response;
  try {
    response = await fetch(`/api/memories/${encodeURIComponent(id)}/accept`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(target ? { project_id: target.id } : { team_chats: teamChats }),
    });
  } catch {
    return unreachable();
  }
  if (response.status === 401) return { error: sendToSignIn(), signedOut: true };
  if (!response.ok) {
    // The team destination has a failure of its own, a membership check on
    // the server, and this is the only place the user sees it.
    return {
      error:
        response.status === 404 && target
          ? tr("Couldn't save to team learnings — you may no longer be a member of this project.")
          : tr("Couldn't save this memory (HTTP {0}).", [response.status]),
    };
  }
  let note: string | undefined;
  try {
    note = supersedeNote(((await response.json()) as { supersede?: string }).supersede);
  } catch {
    // The body is display-only; failing to read it never undoes the save.
  }
  return { outcome: { status: "saved", savedTo: target?.name, teamChats: (!target && teamChats) || undefined, resolutionNote: note } };
}

async function dismissOne(id: string): Promise<Answer> {
  try {
    const response = await fetch(`/api/memories/${encodeURIComponent(id)}`, { method: "DELETE" });
    if (response.status === 401) return { error: sendToSignIn(), signedOut: true };
    if (!response.ok) return { error: tr("Couldn't dismiss this memory (HTTP {0}).", [response.status]) };
    return { outcome: { status: "dismissed" } };
  } catch {
    return unreachable();
  }
}

// The server refuses more ids than this in one request.
const DISMISS_BATCH = 200;

export type ProposalBusy = "save" | "dismiss";

export function useMemoryProposalActions({
  onResolved,
  onSettled,
}: {
  /** Proposals the server has just saved or dismissed. */
  onResolved: (ids: string[], outcome: ProposalOutcome) => void;
  /** Once per press that changed something, after its last request. */
  onSettled?: () => void;
}) {
  // What is on its way: a proposal's id, or "all" for Save all / Dismiss all.
  const [busy, setBusy] = useState<Readonly<Record<string, ProposalBusy>>>({});
  const [errors, setErrors] = useState<Readonly<Record<string, string>>>({});
  const [bulkError, setBulkError] = useState<string | null>(null);
  // The state above is a render behind a fast second press; this is not.
  const inFlight = useRef(new Set<string>());

  const setError = (id: string, error: string | null) =>
    setErrors((cur) => {
      const { [id]: _old, ...rest } = cur;
      return error === null ? rest : { ...rest, [id]: error };
    });

  // hold runs work unless one of its keys, or a bulk action, is on its way.
  const hold = async (keys: string[], kind: ProposalBusy, work: () => Promise<void>) => {
    const held = inFlight.current;
    if (held.has("all") || (keys.includes("all") ? held.size > 0 : keys.some((k) => held.has(k)))) return;
    for (const k of keys) held.add(k);
    setBusy((cur) => ({ ...cur, ...Object.fromEntries(keys.map((k) => [k, kind])) }));
    setBulkError(null);
    try {
      await work();
    } finally {
      for (const k of keys) held.delete(k);
      setBusy((cur) => Object.fromEntries(Object.entries(cur).filter(([k]) => !keys.includes(k))));
    }
  };

  // settle records one answer, and says whether the server took it.
  const settle = (id: string, answer: Answer): boolean => {
    if ("error" in answer) {
      setError(id, answer.error);
      return false;
    }
    setError(id, null);
    onResolved([id], answer.outcome);
    return true;
  };

  // teamChats also allows the user's own memory in their team's chats.
  const save = (id: string, target: ProposalTarget, teamChats = false) =>
    hold([id], "save", async () => {
      if (settle(id, await accept(id, target, teamChats))) onSettled?.();
    });

  const dismiss = (id: string) =>
    hold([id], "dismiss", async () => {
      if (settle(id, await dismissOne(id))) onSettled?.();
    });

  // One request after another, each with its own answer. An expired session
  // stops it: the rest would fail the same way.
  const saveAll = (ids: string[], target: ProposalTarget, teamChats: (id: string) => boolean) =>
    hold(["all"], "save", async () => {
      let saved = false;
      for (const id of ids) {
        const answer = await accept(id, target, teamChats(id));
        saved = settle(id, answer) || saved;
        if ("signedOut" in answer && answer.signedOut) break;
      }
      if (saved) onSettled?.();
    });

  const dismissAll = (ids: string[]) =>
    hold(["all"], "dismiss", async () => {
      let dismissed = false;
      for (let i = 0; i < ids.length; i += DISMISS_BATCH) {
        const batch = ids.slice(i, i + DISMISS_BATCH);
        let error: string | null = null;
        try {
          const response = await fetch("/api/memories/proposals/dismiss", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ ids: batch }),
          });
          if (response.status === 401) error = sendToSignIn();
          else if (!response.ok) error = tr("Couldn't dismiss these suggestions (HTTP {0}).", [response.status]);
        } catch {
          error = tr("Couldn't reach the server — nothing was saved or dismissed.");
        }
        if (error !== null) {
          setBulkError(error);
          break;
        }
        for (const id of batch) setError(id, null);
        onResolved(batch, { status: "dismissed" });
        dismissed = true;
      }
      if (dismissed) onSettled?.();
    });

  return { busy, errors, bulkError, save, dismiss, saveAll, dismissAll };
}
