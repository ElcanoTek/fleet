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
  inTeam = false,
  teamChatsByDefault = false,
  onChanged,
  onResolved,
}: {
  memories: UserMemory[];
  /** The user has a team, whose chats can use what is saved. */
  inTeam?: boolean;
  /** New chats here start shared with the team, so new memories start allowed there. */
  teamChatsByDefault?: boolean;
  /** Reload the list: a press saved or dismissed something. */
  onChanged: () => void;
  /** Tells the open chat, whose reply may show the same suggestions. */
  onResolved?: (ids: string[], outcome: ProposalOutcome) => void;
}) {
  // Answered here but still in `memories` until the reload lands.
  const [answered, setAnswered] = useState<ReadonlySet<string>>(new Set());
  // "Use in team chats" where the user has changed it.
  const [teamChats, setTeamChats] = useState<Readonly<Record<string, boolean>>>({});
  // Retain resolution warnings (target_pinned / target_changed) per suggestion
  // so subsequent or concurrent decisions never erase an unread conflict note.
  const [notes, setNotes] = useState<readonly { id: string; text: string }[]>([]);
  const { busy, errors, bulkError, save, dismiss, dismissAll } = useMemoryProposalActions({
    onResolved: (ids, outcome) => {
      setAnswered((cur) => new Set([...cur, ...ids]));
      if (outcome.status === "saved" && outcome.resolutionNote) {
        const key = ids[0] ?? outcome.resolutionNote;
        const text = outcome.resolutionNote;
        setNotes((cur) => (cur.some((n) => n.id === key) ? cur : [...cur, { id: key, text }]));
      }
      onResolved?.(ids, outcome);
    },
    onSettled: onChanged,
  });

  const suggestions = memories.filter((m) => isSuggestion(m) && !answered.has(m.id));
  // What became of an older memory is said nowhere else, so it outlives the
  // last suggestion.
  const noteLine =
    notes.length > 0 ? (
      <div role="status" className="grid gap-1">
        {notes.map((n) => (
          <p key={n.id} className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-text-muted)]">
            {n.text}
          </p>
        ))}
      </div>
    ) : null;
  if (suggestions.length === 0) return noteLine;

  const usesTeamChats = (m: UserMemory) => inTeam && (teamChats[m.id] ?? (teamChatsByDefault || Boolean(m.team_chats)));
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
              teamChats={inTeam ? usesTeamChats(m) : undefined}
              onTeamChats={(next) => setTeamChats((cur) => ({ ...cur, [m.id]: next }))}
              onSave={() => void save(m.id, null, usesTeamChats(m))}
              onSkip={() => void dismiss(m.id)}
            />
          </li>
        ))}
      </ul>
      {noteLine}
    </section>
  );
}
