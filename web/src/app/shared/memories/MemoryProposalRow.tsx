import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { t as tr } from "@/app/lib/i18n";
import { useId } from "react";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { Button } from "@/components/ui/button";
import { MemoryTeamChatsBox } from "./MemoryTeamChatsBox";
import type { ProposalBusy } from "./useMemoryProposalActions";

/** One proposed memory waiting for an answer: its text, Save and Skip. */
export function MemoryProposalRow({
  content,
  kind,
  replaces,
  busy,
  disabled,
  error,
  teamChats,
  onTeamChats,
  onSave,
  onSkip,
}: {
  content: string;
  kind?: string;
  /** The saved memory this one would replace, shown so Save is an informed click. */
  replaces?: string;
  busy?: ProposalBusy;
  /** Something else is on its way for the whole list. */
  disabled?: boolean;
  error?: string;
  /** "Use in team chats", ticked or not; absent where it does not apply. */
  teamChats?: boolean;
  onTeamChats?: (next: boolean) => void;
  onSave: () => void;
  onSkip: () => void;
}) {
  const contentId = useId();
  const off = disabled || busy !== undefined;
  return (
    <div data-testid="memory-proposal-row" className="grid gap-1.5">
      <div className="flex flex-wrap items-start justify-between gap-x-3 gap-y-1.5">
        <div className="flex min-w-[min(12rem,100%)] flex-1 flex-wrap items-baseline gap-x-2 gap-y-1">
          {kind ? (
            <StatusChip tone="neutral" className="shrink-0 font-normal">
              {memoryKindLabel(kind)}
            </StatusChip>
          ) : null}
          <span
            id={contentId}
            className="min-w-0 whitespace-pre-wrap text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]"
          >
            {content}
          </span>
        </div>
        <span className="flex shrink-0 items-center gap-1.5">
          <Button
            size="xs"
            variant="secondary"
            className="hit-area-touch"
            aria-describedby={contentId}
            disabled={off}
            onClick={onSave}
          >
            {busy === "save" ? tr("Saving...") : tr("Save")}
          </Button>
          <Button
            size="xs"
            variant="ghost"
            className="hit-area-touch"
            aria-describedby={contentId}
            disabled={off}
            onClick={onSkip}
          >
            {busy === "dismiss" ? tr("Dismissing...") : tr("Skip")}
          </Button>
        </span>
      </div>
      {replaces ? (
        <p className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-card-text-muted)]">
          {tr("Replaces:")} <span className="line-through">{replaces}</span>
          <span className="ms-1">{tr("(the older fact is retired only if you save)")}</span>
        </p>
      ) : null}
      {teamChats !== undefined ? (
        <MemoryTeamChatsBox
          checked={teamChats}
          disabled={off}
          describedBy={contentId}
          onChange={(next) => onTeamChats?.(next)}
        />
      ) : null}
      {error ? (
        <p role="alert" className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-danger-text)]">
          {error}
        </p>
      ) : null}
    </div>
  );
}
