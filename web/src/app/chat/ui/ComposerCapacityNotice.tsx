import { t as tr } from "@/app/lib/i18n";
import { useEffect, useRef } from "react";
import { useAgentCapacity } from "@/app/shared/hooks/useAgentCapacity";
import { fetchAgentCapacity } from "@/app/shared/lib/agentCapacity";
import { cn } from "@/lib/utils";
import { Icon } from "./Icon";

// ComposerCapacityNotice: a strip along the composer's top edge, drawn only
// while every agent is busy: then a message sent now waits a few seconds for
// one to finish and is otherwise turned away ("the workspace is at
// capacity"). The sidebar's indicator (shared/ui/AgentCapacityIndicator)
// always shows the pool; this says it where the message is written. Both read
// the same store and poll.
//
// A turn starting or ending re-reads at once, so a message that is waiting
// for a slot, or was just turned away, shows the warning without waiting for
// the next 15s poll.

export function ComposerCapacityNotice({ isStreaming, atTop }: { isStreaming: boolean; atTop: boolean }) {
  const reading = useAgentCapacity();
  const wasStreaming = useRef(isStreaming);
  useEffect(() => {
    if (wasStreaming.current === isStreaming) return;
    wasStreaming.current = isStreaming;
    void fetchAgentCapacity({ fresh: true });
  }, [isStreaming]);

  const full = reading !== null && reading.available <= 0;
  return (
    // The live region stays mounted while empty, so the warning is announced
    // when it appears rather than only when a reader reaches it.
    <div role="status">
      {full ? (
        <div
          data-testid="composer-capacity-warning"
          className={cn(
            "flex items-start gap-[0.45rem] border-b border-[color-mix(in_srgb,var(--color-danger)_30%,transparent)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-[1.05rem] py-[0.45rem] text-[0.75rem] text-[var(--color-text-secondary)]",
            // First child of the p-0 shell (no sealed strip above it): its
            // top corners follow the composer's radius.
            atTop && "rounded-t-[calc(var(--radius-xl)-1px)]",
          )}
        >
          <Icon name="alert-triangle" className="mt-[0.1rem] size-[0.8rem] shrink-0 text-[var(--color-danger-strong)]" />
          <span>
            {reading.total === 1
              ? tr("The one agent is busy, so a message sent now may be turned away. If it is, wait a minute and send it again.")
              : tr(
                  "All {0} agents are busy, so a message sent now may be turned away. If it is, wait a minute and send it again.",
                  [reading.total],
                )}
          </span>
        </div>
      ) : null}
    </div>
  );
}
