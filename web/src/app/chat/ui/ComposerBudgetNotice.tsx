import { t as tr } from "@/app/lib/i18n";
import { budgetMessageRefusal, type BudgetRefusal } from "@/app/shared/lib/budgetRefusal";
import { cn } from "@/lib/utils";
import { Icon } from "./Icon";

// ComposerBudgetNotice: a strip along the composer's top edge, drawn after a
// message was refused because its sender's budget is at its limit
// (docs/BUDGETS.md). It says whose budget and when it opens; what was written
// is back in the composer under it. The next send takes it away.
export function ComposerBudgetNotice({
  refusal,
  atTop,
  onDismiss,
}: {
  refusal: BudgetRefusal | null;
  atTop: boolean;
  onDismiss?: () => void;
}) {
  return (
    // The live region stays mounted while empty, so the notice is announced
    // when it appears.
    <div role="status">
      {refusal ? (
        <div
          data-testid="composer-budget-notice"
          className={cn(
            "flex items-start gap-[0.45rem] border-b border-[color-mix(in_srgb,var(--color-danger)_30%,transparent)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-[1.05rem] py-[0.45rem] text-[0.75rem] text-[var(--color-text-secondary)]",
            atTop && "rounded-t-[calc(var(--radius-xl)-1px)]",
          )}
        >
          <Icon name="alert-triangle" className="mt-[0.1rem] size-[0.8rem] shrink-0 text-[var(--color-danger-strong)]" />
          <span className="min-w-0 flex-1 break-words">{budgetMessageRefusal(refusal)}</span>
          {onDismiss ? (
            <button
              type="button"
              aria-label={tr("Dismiss")}
              className="shrink-0 rounded p-1 transition hover:bg-[var(--color-overlay-soft)]"
              onClick={onDismiss}
            >
              <Icon name="close" className="size-3" />
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
