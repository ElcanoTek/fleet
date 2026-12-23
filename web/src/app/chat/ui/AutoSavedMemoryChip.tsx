import { t as tr } from "@/app/lib/i18n";
// AutoSavedMemoryChip — a memory fleet saved without asking (ADR-0128), said
// on the reply it followed, with Undo. Undo deletes it and records it as
// dismissed, so it is not suggested again.

import { useState } from "react";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { MemoriesApiError, undoAutoSavedMemory } from "@/app/shared/lib/memoriesApi";
import { sendToSignIn } from "@/app/shared/lib/sessionExpired";
import { Button } from "@/components/ui/button";
import type { AutoSavedMemory } from "./history";
import { Icon } from "./Icon";

export function AutoSavedMemoryChip({
  memory,
  onUndone,
}: {
  memory: AutoSavedMemory;
  onUndone: () => void;
}) {
  const [busy, setBusy] = useState(false);
  // "gone" is a 404: the memory was already undone or deleted elsewhere, so
  // there is nothing to retry.
  const [problem, setProblem] = useState<{ text: string; gone?: boolean } | null>(null);

  const undo = async () => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await undoAutoSavedMemory(memory.id, tr("Unable to undo"));
      onUndone();
    } catch (err) {
      const status = err instanceof MemoriesApiError ? err.status : 0;
      if (status === 401) setProblem({ text: sendToSignIn() });
      else if (status === 404) setProblem({ text: tr("Nothing to undo: this memory was already removed."), gone: true });
      else setProblem({ text: errorMessage(err, tr("Unable to undo")) });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      data-testid="auto-saved-memory"
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[0.75rem] leading-[1.5] text-[var(--color-card-text-muted)]"
    >
      <span className="flex min-w-0 items-start gap-1.5">
        <Icon name="brain" className="mt-0.5 size-3.5 shrink-0" />
        <span className={`min-w-0 ${memory.undone ? "line-through" : ""}`}>
          {memory.teamChats
            ? tr("Saved to memory, for team chats too: {0}", [memory.content])
            : tr("Saved to memory: {0}", [memory.content])}
        </span>
      </span>
      {memory.undone ? (
        <span role="status">{tr("Undone")}</span>
      ) : problem?.gone ? null : (
        <Button size="xs" variant="link" className="hit-area-touch px-0" disabled={busy} onClick={() => void undo()}>
          {tr("Undo")}
        </Button>
      )}
      {problem ? <span role="alert">{problem.text}</span> : null}
    </div>
  );
}
