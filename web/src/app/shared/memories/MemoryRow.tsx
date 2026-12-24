import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { getLanguage } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// MemoryRow — one saved memory in both memory managers: its text, how it
// stands, and what can be done with it.

import { useState, type ReactNode } from "react";
import type { MemoryPatch, UserMemory } from "@/app/shared/lib/memoriesApi";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { Button } from "@/components/ui/button";

const EXTEND_SECONDS = 30 * 24 * 60 * 60;

const day = (seconds: number): string => new Date(seconds * 1000).toLocaleDateString(getLanguage());

function sourceLabel(memory: UserMemory): string {
  if (memory.source === "proposed") return tr("Proposed\u0004memory");
  if (memory.source !== "chat") return tr("Manual");
  return memory.origin === "auto" ? tr("Auto-extracted from chat") : tr("Saved from chat");
}

function RowButton({ label, title, onClick }: { label: string; title?: string; onClick: () => void }) {
  return (
    <Button size="xs" variant="ghost" className="hit-area-touch border-border" title={title} onClick={onClick}>
      {label}
    </Button>
  );
}

// Deleting is for good, so it takes a second press; leaving the button or
// Escape takes the first one back.
function DeleteButton({ onDelete }: { onDelete: () => void }) {
  const [armed, setArmed] = useState(false);
  return (
    <Button
      size="xs"
      variant={armed ? "destructive" : "ghost"}
      className={`hit-area-touch ${armed ? "" : "border-border hover:text-[var(--color-danger)]"}`}
      onClick={() => {
        setArmed(!armed);
        if (armed) onDelete();
      }}
      onBlur={() => setArmed(false)}
      onKeyDown={(e) => {
        // Used here, so a layer beside the page stays for the next one. Chat's
        // dialog takes the key first and closes, which deletes nothing.
        if (e.key === "Escape" && armed) {
          e.preventDefault();
          setArmed(false);
        }
      }}
    >
      {armed ? tr("Confirm delete") : tr("Delete")}
    </Button>
  );
}

export function MemoryRow({
  memory,
  readOnly = false,
  inTeam = false,
  onPatch,
  onEdit,
  onMove,
  onDelete,
  children,
}: {
  memory: UserMemory;
  readOnly?: boolean;
  /** The user has a team, whose chats can use the memory. */
  inTeam?: boolean;
  onPatch: (patch: MemoryPatch) => void;
  onEdit: () => void;
  /** Move to team learnings; absent with no team project to move to. */
  onMove?: () => void;
  /** After the second press. */
  onDelete: () => void;
  children?: ReactNode;
}) {
  const retired = memory.retired_at != null;
  const expired = !retired && Boolean(memory.expired);
  return (
    <div
      data-testid="memory-row"
      className={`rounded-[var(--radius-md)] border px-3.5 py-3 transition ${
        memory.pinned && !retired
          ? "border-[var(--color-selected-border)] bg-[var(--color-selected-bg)]"
          : "border-[var(--color-border)] bg-[var(--color-surface-2)]"
      } ${retired ? "opacity-60" : ""}`}
    >
      <p className="m-0 whitespace-pre-wrap text-[0.85rem] leading-[1.5] text-[var(--color-text-primary)]">
        {memory.pinned ? <span title={tr("Pinned\u0004memory")}>📌 </span> : null}
        {memory.content}
      </p>
      <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-[0.7rem] text-[var(--color-text-muted)]">
        <span className="flex flex-wrap items-center gap-1.5">
          {memory.pinned ? <StatusChip tone="neutral">{tr("Pinned\u0004memory")}</StatusChip> : null}
          {memory.kind ? <StatusChip tone="neutral">{memoryKindLabel(memory.kind)}</StatusChip> : null}
          {memory.team_chats && !retired ? <StatusChip tone="neutral">{tr("Team chats")}</StatusChip> : null}
          {expired ? <StatusChip tone="warning">{tr("Expired\u0004memory")}</StatusChip> : null}
          {retired ? <StatusChip tone="warning">{tr("Retired\u0004memory")}</StatusChip> : null}
          <span>
            {sourceLabel(memory)}
            {memory.learned_at ? tr(" · learned {0}", [day(memory.learned_at)]) : ""}
            {memory.valid_to ? tr(" · valid until {0}", [day(memory.valid_to)]) : ""}
          </span>
        </span>
        {readOnly ? null : (
          <div className="flex flex-wrap items-center gap-1.5">
            {retired ? (
              <RowButton label={tr("Restore")} onClick={() => onPatch({ retired: false })} />
            ) : (
              <>
                {expired ? (
                  <>
                    <RowButton
                      label={tr("Extend (+30d)")}
                      title={tr("Use it again for 30 days from today")}
                      onClick={() => onPatch({ valid_to: Math.floor(Date.now() / 1000) + EXTEND_SECONDS })}
                    />
                    <RowButton
                      label={tr("Clear expiry")}
                      title={tr("Use it again, with no end date")}
                      onClick={() => onPatch({ valid_to: 0 })}
                    />
                  </>
                ) : (
                  <RowButton
                    label={memory.pinned ? tr("Unpin") : tr("Pin")}
                    onClick={() => onPatch({ pinned: !memory.pinned })}
                  />
                )}
                {inTeam ? (
                  <RowButton
                    label={memory.team_chats ? tr("Stop using in team chats") : tr("Use in team chats")}
                    title={tr("In a chat others in your team can read, the assistant may repeat it in its replies.")}
                    onClick={() => onPatch({ team_chats: !memory.team_chats })}
                  />
                ) : null}
                <RowButton label={tr("Edit")} onClick={onEdit} />
                <RowButton
                  label={tr("Retire")}
                  title={tr("Keep for the record, stop giving to the assistant")}
                  onClick={() => onPatch({ retired: true })}
                />
                {onMove ? (
                  <RowButton
                    label={tr("Move to team learnings")}
                    title={tr("Move this memory into a project's team learnings")}
                    onClick={onMove}
                  />
                ) : null}
              </>
            )}
            <DeleteButton onDelete={onDelete} />
          </div>
        )}
      </div>
      {children}
    </div>
  );
}
