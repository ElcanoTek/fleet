import { tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// MemoryProposalGroup — the memories a reply suggested, as one compact block
// instead of a card each. One suggestion is a row with Save and Skip. Several
// are a bar ("3 memory suggestions") that opens into those rows, with one
// destination for all of them. Once every one is answered it folds to a line.
//
// Save all shows only once the list is open, and leaves out a suggestion that
// would replace a saved memory: that one retires something the user saved, so
// it takes its own click, with what it replaces in view.

import { useId, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  MemoryDestinationPicker,
  useMemoryDestination,
  type MemoryProject,
} from "@/app/shared/memories/MemoryDestination";
import { MemoryProposalRow } from "@/app/shared/memories/MemoryProposalRow";
import {
  useMemoryProposalActions,
  type ProposalOutcome,
} from "@/app/shared/memories/useMemoryProposalActions";
import type { MemoryProposal } from "./history";
import { Icon } from "./Icon";

const MUTED = "text-[0.75rem] leading-[1.5] text-[var(--color-card-text-muted)]";

function outcomeText(p: MemoryProposal): string {
  if (p.status !== "saved") return tr("Dismissed.");
  const saved = p.savedTo ? tr("Saved to {0}’s team learnings.", [p.savedTo])
    : p.teamChats ? tr("Saved to memories, for team chats too.") : tr("Saved to memories.");
  return p.resolutionNote ? `${saved} ${p.resolutionNote}` : saved;
}

// settledText is the line a finished group folds to. What became of an older
// memory is said nowhere else, so its note stays.
function settledText(proposals: MemoryProposal[]): string {
  if (proposals.length === 1) return outcomeText(proposals[0]);
  const saved = proposals.filter((p) => p.status === "saved").length;
  const dismissed = proposals.length - saved;
  const counts = [
    saved > 0 ? tCount(saved, "1 saved", "{0} saved") : "",
    dismissed > 0 ? tCount(dismissed, "1 dismissed", "{0} dismissed") : "",
  ].filter(Boolean);
  const notes = new Set(proposals.map((p) => p.resolutionNote).filter(Boolean));
  return [counts.join(", "), ...notes].join(" · ");
}

export function MemoryProposalGroup({
  proposals,
  project,
  teamProjects = [],
  inTeam = false,
  teamChatsByDefault = false,
  onResolved,
  onSaved,
}: {
  proposals: MemoryProposal[];
  /** The chat's project, when it is in one; null leaves no destination to choose. */
  project?: MemoryProject | null;
  /** For a shared chat in no project: the team projects a suggestion can be
   * saved to instead. */
  teamProjects?: MemoryProject[];
  /** The user has a team, so a memory of theirs can be used in its chats. */
  inTeam?: boolean;
  /** New chats here start shared with the team, so new memories start allowed there. */
  teamChatsByDefault?: boolean;
  onResolved: (ids: string[], outcome: ProposalOutcome) => void;
  /** Once per press that saved or dismissed something. */
  onSaved?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [destination, setDestination] = useMemoryDestination(project);
  const { busy, errors, bulkError, save, dismiss, saveAll, dismissAll } = useMemoryProposalActions({
    onResolved,
    onSettled: onSaved,
  });
  const listId = useId();
  const [teamProjectId, setTeamProjectId] = useState<string | null>(null);
  // "Use in team chats" where the user has changed it. A suggestion made in
  // a team chat starts ticked: that team could read the message it is from.
  // So does every one where chats start shared with the team.
  const [teamChats, setTeamChats] = useState<Readonly<Record<string, boolean>>>({});
  const usesTeamChats = (id: string) =>
    teamChats[id] ?? ((inTeam && teamChatsByDefault) || Boolean(proposals.find((p) => p.id === id)?.teamChats));

  const pending = proposals.filter((p) => p.status === "pending");
  if (proposals.length === 0) return null;
  if (pending.length === 0) {
    return (
      <p role="status" data-testid="memory-proposals-settled" className={`m-0 flex items-start gap-1.5 ${MUTED}`}>
        <Icon name="brain" className="mt-0.5 size-3.5 shrink-0" />
        <span className="min-w-0">{settledText(proposals)}</span>
      </p>
    );
  }

  const teamProject = project ?? teamProjects.find((p) => p.id === teamProjectId) ?? teamProjects[0];
  const target = teamProject && destination === "project" ? { id: teamProject.id, name: teamProject.name } : null;
  const several = proposals.length > 1;
  const bulk = busy.all;
  const working = Object.keys(busy).length > 0;
  const saveable = pending.filter((p) => !p.supersedesContent);
  const replacing = pending.length - saveable.length;

  const picker = teamProject ? (
    <MemoryDestinationPicker
      project={teamProject}
      projects={project ? undefined : teamProjects}
      onProject={setTeamProjectId}
      value={destination}
      onChange={setDestination}
      disabled={working}
    />
  ) : null;
  const row = (p: MemoryProposal) => (
    <MemoryProposalRow
      content={p.content}
      kind={p.kind}
      replaces={p.supersedesContent}
      busy={busy[p.id]}
      disabled={bulk !== undefined}
      error={errors[p.id]}
      teamChats={!target && (inTeam || p.teamChats) ? usesTeamChats(p.id) : undefined}
      onTeamChats={(next) => setTeamChats((cur) => ({ ...cur, [p.id]: next }))}
      onSave={() => void save(p.id, target, usesTeamChats(p.id))}
      onSkip={() => void dismiss(p.id)}
    />
  );

  return (
    <section
      aria-label={tr("Memory suggestions")}
      data-testid="memory-proposals"
      className="rounded-[0.9rem] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-3 py-2"
    >
      {several ? (
        <>
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
            <span className="flex items-center gap-1.5 text-[0.8125rem] text-[var(--color-text-secondary)]">
              <Icon name="brain" className="size-3.5 shrink-0" />
              {tCount(pending.length, "1 memory suggestion", "{0} memory suggestions")}
            </span>
            <span className="flex flex-wrap items-center gap-1.5">
              <Button
                size="xs"
                variant="secondary"
                className="hit-area-touch"
                aria-expanded={open}
                aria-controls={listId}
                onClick={() => setOpen((o) => !o)}
              >
                {open ? tr("Hide") : tr("Review")}
              </Button>
              <Button
                size="xs"
                variant="ghost"
                className="hit-area-touch"
                disabled={working}
                onClick={() => void dismissAll(pending.map((p) => p.id))}
              >
                {bulk === "dismiss" ? tr("Dismissing...") : tr("Dismiss all")}
              </Button>
            </span>
          </div>
          {bulkError ? (
            <p role="alert" className="m-0 mt-1.5 text-[0.75rem] leading-[1.5] text-[var(--color-danger-text)]">
              {bulkError}
            </p>
          ) : null}
          <div id={listId} hidden={!open}>
            {open ? (
              <div className="mt-2 border-t border-[var(--color-border)] pt-2">
                {picker}
                <ul className="m-0 grid list-none gap-2.5 p-0">
                  {proposals.map((p) => (
                    <li key={p.id}>
                      {p.status === "pending" ? (
                        row(p)
                      ) : (
                        <p className={`m-0 ${MUTED}`}>
                          {p.content} · {outcomeText(p)}
                        </p>
                      )}
                    </li>
                  ))}
                </ul>
                {saveable.length > 1 ? (
                  <div className="mt-2.5 flex flex-wrap items-center gap-x-3 gap-y-1">
                    <Button
                      size="xs"
                      variant="secondary"
                      className="hit-area-touch"
                      disabled={working}
                      onClick={() => void saveAll(saveable.map((p) => p.id), target, usesTeamChats)}
                    >
                      {bulk === "save" ? tr("Saving...") : tr("Save all")}
                    </Button>
                    {replacing > 0 ? (
                      <span className={MUTED}>
                        {tr("Leaves out what would replace an older memory: save that on its own.")}
                      </span>
                    ) : null}
                  </div>
                ) : null}
              </div>
            ) : null}
          </div>
        </>
      ) : (
        <>
          {picker}
          {row(proposals[0])}
        </>
      )}
    </section>
  );
}
