import { t as tr, tCount } from "@/app/lib/i18n";
import { useState } from "react";
import { useAgentCapacity } from "@/app/shared/hooks/useAgentCapacity";
import {
  capacityTone,
  fetchAgentCapacity,
  type AgentCapacity,
  type CapacityTone,
} from "@/app/shared/lib/agentCapacity";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { cn } from "@/lib/utils";

// AgentCapacityIndicator — "5 of 8 agents busy", pinned at the foot of the
// sidebar on every page (docs/SIDEBAR.md). The box runs a fixed number of
// agents at once, shared by chats and background tasks; when every one is
// busy a new chat message is turned away ("the workspace is at capacity").
// This makes that limit visible before anyone meets it. Pressing it opens the
// breakdown: background tasks, chats, free, and what to do when it is full.
//
// It draws nothing until the first reading arrives, and nothing on a server
// that does not report its pool (shared/lib/agentCapacity).

const DOT_CLASS: Record<CapacityTone, string> = {
  ok: "bg-[var(--color-success-strong)]",
  busy: "bg-[var(--color-warning-strong)]",
  full: "bg-[var(--color-danger-strong)]",
};

/**
 * The one-line status: what the button says and a screen reader announces.
 * Each count picks its whole label, so "busy" and "free" agree with it in
 * Spanish and Portuguese ("1 agente ocupado de 4", "2 de 4 agentes
 * ocupados"), and a pool of one is not "all 1 agents".
 */
export function capacitySummary(c: AgentCapacity): string {
  if (c.total === 1) return c.available <= 0 ? tr("The agent is busy") : tr("The agent is free");
  // never-one: a pool of one returns above.
  if (c.available <= 0) return tr("All {0} agents busy", [c.total]);
  // never-one: a pool of one returns above.
  if (c.in_use === 0) return tr("All {0} agents free", [c.total]);
  // never-one: {1} is the pool; a pool of one returns above.
  return tCount(c.in_use, "1 of {1} agents busy", "{0} of {1} agents busy", [c.in_use, c.total]);
}

export function AgentCapacityIndicator({ collapsed }: { collapsed: boolean }) {
  const reading = useAgentCapacity();
  const [open, setOpen] = useState(false);

  if (!reading) return null;
  const tone = capacityTone(reading);
  const summary = capacitySummary(reading);

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        // The breakdown is read when it opens, not up to 15s ago.
        if (next) void fetchAgentCapacity({ fresh: true });
      }}
    >
      <PopoverTrigger asChild>
        <button
          type="button"
          data-testid="agent-capacity"
          data-tone={tone}
          // The name is the button's own text (WCAG 2.5.3 Label in Name),
          // never an aria-label: in the icon strip the sentence and the free
          // count are only visually hidden, so the name still reads them,
          // and "5/8" is part of it. (A phone reports the rail collapsed
          // while its drawer draws the full row, which this keeps right.)
          title={collapsed ? summary : undefined}
          className={cn(
            "flex w-full min-w-0 items-center gap-2.5 rounded-[var(--radius-md)] px-2.5 py-1.5 text-start text-[0.8rem] text-[var(--color-text-secondary)] transition hover:bg-[var(--rail-hover)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] any-pointer-coarse:min-h-11",
            open && "bg-[var(--rail-active)] text-[var(--color-text-primary)]",
            // The icon strip: a 2.5rem square with the dot over "5/8".
            collapsed && "sm:mx-auto sm:size-10 sm:flex-col sm:justify-center sm:gap-1 sm:p-0",
          )}
        >
          <span aria-hidden="true" className={cn("size-2 shrink-0 rounded-full", DOT_CLASS[tone])} />
          <span className={cn("min-w-0 flex-1 truncate", collapsed && "sm:sr-only")}>{summary}</span>
          {/* Expanded, the free count sits at the row's end; in the strip,
              "busy/total" sits under the dot. */}
          <span
            className={cn(
              "shrink-0 tabular-nums text-[0.72rem] text-[var(--color-text-muted)]",
              collapsed && "sm:sr-only",
            )}
          >
            {tCount(reading.available, "1 free", "{0} free")}
          </span>
          {collapsed ? (
            <span className="hidden shrink-0 tabular-nums text-[0.66rem] leading-none text-[var(--color-text-muted)] sm:inline">
              {reading.in_use}/{reading.total}
            </span>
          ) : null}
          {/* whole-message: a second label after the visible count, as a list of two, not a sentence the count starts. */}
          <span className="sr-only">{tr(", agent capacity details")}</span>
        </button>
      </PopoverTrigger>
      {open ? (
        <PopoverContent
          side="top"
          align="start"
          collisionPadding={12}
          data-testid="agent-capacity-details"
          aria-label={tr("Agent capacity")}
          className="grid w-[19rem] gap-3"
        >
          <CapacityDetails reading={reading} tone={tone} />
        </PopoverContent>
      ) : null}
    </Popover>
  );
}

function CapacityDetails({ reading, tone }: { reading: AgentCapacity; tone: CapacityTone }) {
  const rows: Array<[label: string, value: number]> = [
    [tr("Background tasks"), reading.scheduled],
    [tr("Chats and patrols"), reading.interactive],
    [tr("Free now"), reading.available],
  ];
  const reservedForChat = reading.total - reading.scheduled_max;
  return (
    <>
      <div className="flex items-center gap-2">
        <span aria-hidden="true" className={cn("size-2 shrink-0 rounded-full", DOT_CLASS[tone])} />
        <h2 className="flex-1 text-[0.95rem] font-semibold text-[var(--color-text-primary)]">
          {capacitySummary(reading)}
        </h2>
      </div>
      <dl className="m-0 grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-1 text-[0.84rem]">
        {rows.map(([label, value]) => (
          <div key={label} className="contents">
            <dt className="text-[var(--color-text-secondary)]">{label}</dt>
            <dd className="m-0 text-right tabular-nums text-[var(--color-text-primary)]">{value}</dd>
          </div>
        ))}
      </dl>
      <p className="m-0 text-[0.78rem] leading-snug text-[var(--color-text-muted)]">
        {reservedForChat > 0
          ? tCount(
            reading.total,
            "This workspace runs 1 agent at a time, shared by chats and background tasks. Background tasks can use up to {1}; the rest are kept for chats.",
            "This workspace runs up to {0} agents at once, shared by chats and background tasks. Background tasks can use up to {1}; the rest are kept for chats.",
            [reading.total, reading.scheduled_max],
          )
          : tCount(
            reading.total,
            "This workspace runs 1 agent at a time, shared by chats and background tasks.",
            "This workspace runs up to {0} agents at once, shared by chats and background tasks.",
          )}
      </p>
      <p className="m-0 text-[0.78rem] leading-snug text-[var(--color-text-muted)]">
        {tone === "full"
          ? tr("All busy: a new message is turned away until one finishes. Wait a minute and send it again.")
          : tr("When all are busy, a new message is turned away for a moment. Scheduled tasks that start at different times, not all on the same minute, leave room for chats.")}
      </p>
    </>
  );
}
