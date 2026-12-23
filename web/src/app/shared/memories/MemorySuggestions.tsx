import { t as tr } from "@/app/lib/i18n";
// MemorySuggestions — the proposed memories waiting for an answer, at the top
// of both memory managers and apart from the saved ones: a suggestion is not
// used in any chat until it is saved. Save puts it in the user's own memory.
// It may come from any chat, so a team destination is offered only there, in
// the chat it was made in.

import { useState } from "react";
import type { UserMemory } from "@/app/shared/lib/memoriesApi";
import { Button } from "@/components/ui/button";
import { MemoryProposalRow } from "./MemoryProposalRow";
import { isSuggestion } from "./memoryStatus";
import { useMemoryProposalActions, type ProposalOutcome } from "./useMemoryProposalActions";

export function MemorySuggestions({
  memories,
  onChanged,
  onResolved,
}: {
  memories: UserMemory[];
  /** Reload the list: a press saved or dismissed something. */
  onChanged: () => void;
  /** Tells the open chat, whose reply may show the same suggestions. */
  onResolved?: (ids: string[], outcome: ProposalOutcome) => void;
}) {
  // Answered here but still in `memories` until the reload lands.
  const [answered, setAnswered] = useState<ReadonlySet<string>>(new Set());
  const [note, setNote] = useState<string | null>(null);
  const { busy, errors, bulkError, save, dismiss, dismissAll } = useMemoryProposalActions({
    onResolved: (ids, outcome) => {
      setAnswered((cur) => new Set([...cur, ...ids]));
      setNote(outcome.status === "saved" ? (outcome.resolutionNote ?? null) : null);
      onResolved?.(ids, outcome);
    },
    onSettled: onChanged,
  });

  const suggestions = memories.filter((m) => isSuggestion(m) && !answered.has(m.id));
  // What became of an older memory is said nowhere else, so it outlives the
  // last suggestion.
  const noteLine = note ? (
    <p role="status" className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-text-muted)]">
      {note}
    </p>
  ) : null;
  if (suggestions.length === 0) return noteLine;

  // An older memory already retired is not replaced by anything.
  const replaced = (m: UserMemory) =>
    m.supersedes ? memories.find((o) => o.id === m.supersedes && o.retired_at == null)?.content : undefined;

  return (
    <section
      aria-label={tr("Memory suggestions")}
      data-testid="memory-suggestions"
      className="mb-3 grid gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-selected-border)] bg-[var(--color-selected-bg)] px-3.5 py-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
        <h3 className="m-0 text-[0.875rem] font-semibold text-[var(--color-text-primary)]">
          {tr("Suggestions ({0})", [suggestions.length])}
        </h3>
        <Button
          size="xs"
          variant="ghost"
          className="hit-area-touch"
          disabled={Object.keys(busy).length > 0}
          onClick={() => void dismissAll(suggestions.map((m) => m.id))}
        >
          {busy.all ? tr("Dismissing...") : tr("Dismiss all")}
        </Button>
      </div>
      <p className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-text-secondary)]">
        {tr("Not used in any chat until you save them to your memory.")}
      </p>
      {bulkError ? (
        <p role="alert" className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-danger-text)]">
          {bulkError}
        </p>
      ) : null}
      <ul className="m-0 grid list-none gap-2.5 p-0">
        {suggestions.map((m) => (
          <li key={m.id}>
            <MemoryProposalRow
              content={m.content}
              kind={m.kind}
              replaces={replaced(m)}
              busy={busy[m.id]}
              disabled={busy.all !== undefined}
              error={errors[m.id]}
              onSave={() => void save(m.id, null)}
              onSkip={() => void dismiss(m.id)}
            />
          </li>
        ))}
      </ul>
      {noteLine}
    </section>
  );
}
