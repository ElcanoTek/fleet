import { rich, richList, richCount } from "@/app/lib/i18n/rich";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { useEffect, useId, useState } from "react";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { Button } from "@/components/ui/button";
import { TeamChip } from "./MoveChatConfirmDialog";
import { fetchConversationOutputs } from "./teamSharing";

// BulkDeleteConfirmModal is the multi-select bulk-delete confirmation (#279).
// It shows the exact selection count and disables the confirm button for a
// 3-second window (with a visible countdown) so an impulsive bulk wipe can't
// fire the instant the modal opens. Cancel is always available.
//
// The parent mounts this component only while the modal is open, so the
// countdown state initializes fresh (to COUNTDOWN_SECONDS) on each open — no
// reset logic is needed inside an effect, and there's no cascading-render
// hazard.
const COUNTDOWN_SECONDS = 3;

// BulkSharedLoss is one audience's part of a bulk selection (B33 for many):
// the selected chats shared with that team, and the team. Deleting them ends
// the team's access exactly as a single delete does, so the confirm says so —
// a bulk delete must not be the quiet way around the shared-chat warning. A
// selection can span audiences (chats in projects shared with different
// teams), so the modal takes one group per team and names every one.
export type BulkSharedLoss = {
  conversationIds: string[];
  team?: string;
};

// Counting a selection's shared files costs one outputs read per shared chat,
// so it is bounded: at most SHARED_COUNT_CONCURRENCY reads in flight, and past
// MAX_COUNTED_SHARED_CHATS selected shared chats it is not attempted at all —
// the copy says "and their shared files" without a number straight away (the
// same copy a failed count gets) rather than firing dozens of reads and
// holding the confirm on them.
export const MAX_COUNTED_SHARED_CHATS = 25;
export const SHARED_COUNT_CONCURRENCY = 4;

// mapLimited is Promise.all over items with at most `limit` calls in flight.
async function mapLimited<T, R>(items: T[], limit: number, fn: (item: T) => Promise<R>): Promise<R[]> {
  const out: R[] = new Array(items.length);
  let next = 0;
  const worker = async () => {
    while (next < items.length) {
      const i = next++;
      out[i] = await fn(items[i]);
    }
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
  return out;
}

// useSummedSharedFiles sums shared_count over ids: undefined while loading,
// null when any count failed or the selection is too large to count (the copy
// then drops the number), else the sum.
function useSummedSharedFiles(ids: string[] | undefined): number | null | undefined {
  const key = (ids ?? []).join("\n");
  const tooMany = (ids?.length ?? 0) > MAX_COUNTED_SHARED_CHATS;
  const [state, setState] = useState<{ key: string; total: number | null } | null>(null);
  useEffect(() => {
    if (!key || tooMany) return;
    let cancelled = false;
    void mapLimited(key.split("\n"), SHARED_COUNT_CONCURRENCY, (id) =>
      fetchConversationOutputs(id)
        .then((r) => (typeof r.shared_count === "number" ? r.shared_count : null))
        .catch(() => null),
    ).then((counts) => {
      if (cancelled) return;
      const total = counts.some((c) => c === null)
        ? null
        : counts.reduce<number>((a, c) => a + (c ?? 0), 0);
      setState({ key, total });
    });
    return () => {
      cancelled = true;
    };
  }, [key, tooMany]);
  if (!key) return 0;
  if (tooMany) return null;
  return state?.key === key ? state.total : undefined;
}

export function BulkDeleteConfirmModal({
  count,
  sharedLoss,
  replyNote,
  checkingReplies = false,
  scheduleNote,
  onCancel,
  onConfirm,
}: {
  count: number;
  // The team-shared chats in the selection, grouped by audience; empty or
  // absent when none are shared.
  sharedLoss?: BulkSharedLoss[];
  // Says how many of the selected chats are still replying, and that the
  // delete stops those replies (bulkDeleteStopsRepliesText); empty when none
  // is.
  replyNote?: string;
  // The server has not yet said which of the chats are still replying
  // (runningReplies.ts, bounded by its deadline): the delete waits for it, as
  // it waits for the shared-file count.
  checkingReplies?: boolean;
  // Says that the selection's patrols and timers stop with it
  // (bulkDeleteStopsSchedulesText); empty when none of the chats has one.
  scheduleNote?: string;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const [remaining, setRemaining] = useState(COUNTDOWN_SECONDS);
  const groups = (sharedLoss ?? []).filter((g) => g.conversationIds.length > 0);
  const sharedIds = groups.length > 0 ? groups.flatMap((g) => g.conversationIds) : undefined;
  const sharedFiles = useSummedSharedFiles(sharedIds);

  useEffect(() => {
    const start = Date.now();
    const id = window.setInterval(() => {
      const elapsed = (Date.now() - start) / 1000;
      setRemaining(Math.max(0, Math.ceil(COUNTDOWN_SECONDS - elapsed)));
    }, 100);
    return () => window.clearInterval(id);
  }, []);

  // Held until the shared-file count is known (or known to have failed), so
  // the confirm never fires over copy that is still missing its number.
  const ready = remaining <= 0 && sharedFiles !== undefined && !checkingReplies;
  // The heading is also the dialog's accessible name, so it is built once.
  const heading = tCount(count, "Delete 1 conversation?", "Delete {0} conversations?", [formatNumber(count)]);
  // Everything the confirm warns about is its description, read out when it
  // opens.
  const bodyId = `${useId()}-body`;

  return (
    <DialogShell
      label={heading}
      scrimLabel={tr("Close bulk delete confirmation")}
      onDismiss={onCancel}
      describedBy={bodyId}
      className="max-w-[26rem] p-5"
    >
      <h2 className="mb-1 text-[1rem] font-semibold text-[var(--color-text-primary)]">
        {heading}
      </h2>
      <div id={bodyId}>
      <p className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
        {tCount(
          count,
          "{0} conversation will be removed. This cannot be undone.",
          "{0} conversations will be removed. This cannot be undone.",
        )}
      </p>
      {sharedIds ? (
        <SharedLossCopy groups={groups} total={count} files={sharedFiles} />
      ) : null}
      {/* Always there, and polite: the server says which chats are replying
          after the dialog opened, and a live region that already exists is
          read out when its text lands. Empty, it takes no room. */}
      <p aria-live="polite" data-testid="bulk-delete-replying" className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)] empty:mb-0">
        {replyNote || null}
      </p>
      {scheduleNote ? (
        <p data-testid="bulk-delete-schedules" className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
          {scheduleNote}
        </p>
      ) : null}
      </div>
      <div className="flex items-center justify-end gap-2">
        <Button
          type="button"
          variant="secondary"
          onClick={onCancel}
        >
          {tr("Cancel")}</Button>
        <Button
          type="button"
          variant="destructive"
          disabled={!ready}
          className={
            // The foreground travels with the fill. --color-surface-1 is the
            // theme-aware readable foreground on a saturated fill (dark in the
            // dark theme, white in the light one) — white was 2.77:1 on the
            // dark theme's #e08080. The countdown state is a genuinely
            // disabled control, so it takes the muted treatment rather than a
            // high-contrast label on a half-alpha fill.
            ready
              ? "bg-[var(--color-danger)] text-[var(--color-surface-1)] enabled:hover:bg-[var(--color-danger)] enabled:hover:opacity-90"
              : "bg-[var(--color-danger)]/50 text-[var(--color-text-muted)] disabled:opacity-100"
          }
          onClick={onConfirm}
        >
          {ready ? tr("Delete {0}", [count]) : remaining > 0 ? tr("Wait {0}s…", [remaining]) : tr("Checking…")}
        </Button>
      </div>
    </DialogShell>
  );
}

// "2 of these are shared with Elcano. Elcano loses access to them and their 5
// shared files. Teammates who branched them keep their copies." — the B33
// copy, counted for a selection. A selection spanning teams names each one:
// "3 of these are shared with Quant and 1 with Ops. They lose access to them
// and their 5 shared files. …" — the file count summed across all of them.
function SharedLossCopy({
  groups,
  total,
  files,
}: {
  groups: BulkSharedLoss[];
  total: number;
  files: number | null | undefined;
}) {
  const shared = groups.reduce((n, g) => n + g.conversationIds.length, 0);
  const first = groups[0];
  const firstCount = first.conversationIds.length;
  // One conversation and several are different sentences (several name
  // each team in a list), so this choice keeps its own comparison.
  const lead = total === 1
    ? rich("This conversation is shared with {0}.", <TeamChip team={first.team} />)
    : <>{richList([
      richCount(
        firstCount,
        "{0} of these is shared with {1}",
        "{0} of these are shared with {1}",
        firstCount,
        <TeamChip team={first.team} />,
      ),
      ...groups.slice(1).map((group) => rich("{0} with {1}", group.conversationIds.length, <TeamChip team={group.team} />)),
    ])}.</>;
  const lossMessages = {
    "oneTeams": [
        "They lose access to it. Teammates who branched it keep their copies.",
        "They lose access to it and its 1 shared file. Teammates who branched it keep their copies.",
        "They lose access to it and its {1} shared files. Teammates who branched it keep their copies.",
        "They lose access to it and its shared files. Teammates who branched it keep their copies."
    ],
    "oneTeam": [
        "{0} loses access to it. Teammates who branched it keep their copies.",
        "{0} loses access to it and its 1 shared file. Teammates who branched it keep their copies.",
        "{0} loses access to it and its {1} shared files. Teammates who branched it keep their copies.",
        "{0} loses access to it and its shared files. Teammates who branched it keep their copies."
    ],
    "manyTeams": [
        "They lose access to them. Teammates who branched them keep their copies.",
        "They lose access to them and their 1 shared file. Teammates who branched them keep their copies.",
        "They lose access to them and their {1} shared files. Teammates who branched them keep their copies.",
        "They lose access to them and their shared files. Teammates who branched them keep their copies."
    ],
    "manyTeam": [
        "{0} loses access to them. Teammates who branched them keep their copies.",
        "{0} loses access to them and their 1 shared file. Teammates who branched them keep their copies.",
        "{0} loses access to them and their {1} shared files. Teammates who branched them keep their copies.",
        "{0} loses access to them and their shared files. Teammates who branched them keep their copies."
    ]
};
  const loss = shared === 1
    ? groups.length > 1 ? lossMessages.oneTeams : lossMessages.oneTeam
    : groups.length > 1 ? lossMessages.manyTeams : lossMessages.manyTeam;
  // A count of shared files picks its own sentence, so "its/their" and the
  // noun agree with it in Spanish and Portuguese ("su archivo compartido",
  // "sus 5 archivos compartidos").
  const fileMode = files === 0 ? 0 : files === 1 ? 1 : typeof files === "number" ? 2 : 3;
  return (
    <p data-testid="bulk-delete-shared-loss" className="mb-4 text-[0.875rem] leading-[1.6] text-[var(--color-text-secondary)]">
      {lead}{" "}
      {rich(loss[fileMode], <TeamChip team={first.team} />, typeof files === "number" ? formatNumber(files) : "")}
    </p>
  );
}
