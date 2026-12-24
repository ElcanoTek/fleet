import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// MemoryCleanup — "Clean up & consolidate": the assistant reads the saved
// memories and proposes which to retire, merge or pin. Nothing changes until
// the user has seen the list, unticked what they disagree with and pressed
// Apply. The server skips a memory that was edited since the review.

import { useEffect, useId, useRef, useState } from "react";
import {
  applyConsolidation,
  previewConsolidation,
  type ConsolidationAction,
  type ConsolidationPreview,
  type ConsolidationResult,
} from "@/app/shared/lib/memoriesApi";
import { StatusChip } from "@/app/shared/ui/StatusChip";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { memoryRequestError } from "./memoryRequestError";

const ACTION_LABEL: Record<ConsolidationAction["type"], string> = {
  retire: tr("Retire"),
  merge: tr("Merge"),
  pin: tr("Pin"),
};

const SMALL = "m-0 text-[0.75rem] leading-[1.5]";

function ActionRow({
  action,
  checked,
  disabled,
  onToggle,
}: {
  action: ConsolidationAction;
  checked: boolean;
  disabled: boolean;
  onToggle: () => void;
}) {
  const id = useId();
  const ids = action.type === "merge" ? (action.source_ids ?? []) : [action.target_id ?? ""];
  const before = ids.map((memory) => action.previews?.[memory] ?? "").filter(Boolean);
  return (
    <li className="flex items-start gap-2.5">
      <Checkbox
        className="mt-0.5"
        aria-labelledby={id}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onToggle}
      />
      <div id={id} className="grid min-w-0 flex-1 gap-1">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <StatusChip tone={action.type === "retire" ? "warning" : "neutral"}>{ACTION_LABEL[action.type]}</StatusChip>
          {action.reason ? (
            <span className="min-w-0 text-[0.78rem] text-[var(--color-text-secondary)]">{action.reason}</span>
          ) : null}
        </div>
        <p className={`${SMALL} text-[var(--color-text-muted)]`}>{tr("Now:")}</p>
        <ul className="m-0 grid list-disc gap-0.5 ps-5 text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]">
          {before.map((text, i) => (
            <li key={ids[i]} className={action.type === "pin" ? "" : "line-through"}>
              {text}
            </li>
          ))}
        </ul>
        <p className={`${SMALL} text-[var(--color-text-muted)]`}>{tr("After:")}</p>
        {action.type === "merge" ? (
          <p className="m-0 flex flex-wrap items-baseline gap-x-2 gap-y-1 text-[0.8125rem] leading-[1.5] text-[var(--color-text-primary)]">
            <span className="min-w-0 whitespace-pre-wrap">{action.merged_content}</span>
            {action.merged_kind ? <StatusChip tone="neutral">{memoryKindLabel(action.merged_kind)}</StatusChip> : null}
          </p>
        ) : (
          <p className={`${SMALL} text-[var(--color-text-secondary)]`}>
            {action.type === "retire"
              ? tr("Kept for the record and no longer used. You can restore it.")
              : tr("Pinned, so chats are given it before any other memory.")}
          </p>
        )}
      </div>
    </li>
  );
}

function resultText(r: ConsolidationResult): string {
  const done = tr("Retired {0}, merged {1}, pinned {2}.", [r.retired, r.merged, r.pinned]);
  if (r.skipped === 0) return done;
  const skipped = tCount(
    r.skipped,
    "1 change was skipped because a memory was edited, pinned or removed after the review.",
    "{0} changes were skipped because a memory was edited, pinned or removed after the review.",
  );
  return `${done} ${skipped}`;
}

type Review = ConsolidationPreview & { chosen: ReadonlySet<number> };

export function MemoryCleanup({ onChanged }: { onChanged: () => void }) {
  const [loading, setLoading] = useState(false);
  const [review, setReview] = useState<Review | null>(null);
  const [applying, setApplying] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<string | null>(null);
  // Cancel, or leaving, stops the review rather than letting it land later.
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);

  const start = async () => {
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setError(null);
    setResult(null);
    try {
      const preview = await previewConsolidation(tr("Unable to review your memories"), controller.signal);
      if (controller.signal.aborted) return;
      // Every change starts ticked; Apply is the consent.
      setReview({ ...preview, chosen: new Set(preview.actions.keys()) });
    } catch (err) {
      if (controller.signal.aborted) return;
      setError(memoryRequestError(err, tr("Unable to review your memories")));
    }
    setLoading(false);
  };

  const cancel = () => {
    request.current?.abort();
    setLoading(false);
    setReview(null);
    setError(null);
  };

  const apply = async () => {
    if (!review || applying) return;
    setApplying(true);
    setError(null);
    try {
      const done = await applyConsolidation(
        review.actions.filter((_, i) => review.chosen.has(i)),
        tr("Unable to clean up your memories"),
      );
      setResult(resultText(done));
      setReview(null);
      onChanged();
    } catch (err) {
      setError(memoryRequestError(err, tr("Unable to clean up your memories")));
    } finally {
      setApplying(false);
    }
  };

  const toggle = (i: number) =>
    setReview((cur) => {
      if (!cur) return cur;
      const chosen = new Set(cur.chosen);
      if (!chosen.delete(i)) chosen.add(i);
      return { ...cur, chosen };
    });

  const nothing = review !== null && review.actions.length === 0;
  return (
    <section
      aria-label={tr("Clean up & consolidate")}
      data-testid="memory-cleanup"
      className="mb-3 grid gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3.5 py-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
        <p className={`${SMALL} min-w-[min(14rem,100%)] flex-1 text-[var(--color-text-muted)]`}>
          {tr("The assistant looks for memories to retire, merge or pin. Nothing changes until you approve it.")}
        </p>
        {review && !nothing ? null : (
          <Button size="sm" variant="secondary" disabled={loading} onClick={() => void start()}>
            {tr("Clean up & consolidate")}
          </Button>
        )}
      </div>
      {loading ? (
        <div className="flex flex-wrap items-center gap-2">
          <p role="status" className={`${SMALL} text-[var(--color-text-secondary)]`}>
            {tr("Reviewing your memories… This can take up to 30 seconds.")}
          </p>
          <Button size="xs" variant="ghost" onClick={cancel}>
            {tr("Cancel")}
          </Button>
        </div>
      ) : null}
      {nothing ? (
        <p role="status" className={`${SMALL} text-[var(--color-text-secondary)]`}>
          {tr("Nothing to clean up.")}
        </p>
      ) : null}
      {review && review.reviewed < review.total ? (
        <p className={`${SMALL} text-[var(--color-text-muted)]`}>
          {tr("Reviewed {0} of {1}; the oldest were left out.", [review.reviewed, review.total])}
        </p>
      ) : null}
      {review && !nothing ? (
        <>
          <ul aria-label={tr("Proposed changes")} className="m-0 grid list-none gap-3 p-0">
            {review.actions.map((action, i) => (
              <ActionRow
                key={i}
                action={action}
                checked={review.chosen.has(i)}
                disabled={applying}
                onToggle={() => toggle(i)}
              />
            ))}
          </ul>
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" disabled={applying || review.chosen.size === 0} onClick={() => void apply()}>
              {applying
                ? tr("Applying…")
                : tCount(review.chosen.size, "Apply 1 change", "Apply {0} changes")}
            </Button>
            <Button size="sm" variant="ghost" disabled={applying} onClick={cancel}>
              {tr("Cancel")}
            </Button>
          </div>
        </>
      ) : null}
      {result ? (
        <p role="status" className={`${SMALL} text-[var(--color-text-primary)]`}>
          {result}
        </p>
      ) : null}
      {error ? (
        <p role="alert" className={`${SMALL} text-[var(--color-danger-text)]`}>
          {error}
        </p>
      ) : null}
    </section>
  );
}
