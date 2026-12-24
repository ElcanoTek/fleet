import { useEffect, useState, type ReactNode } from "react";
import { severityFor } from "@/app/lib/contextUsage";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { formatCreditAmount, formatCredits } from "@/app/shared/lib/credits";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { formatTokens } from "./formatters";
import { humanToolLabel, toolActivityLabel, type ToolCall } from "./history";
import { Icon } from "./Icon";
import { formatClock, type TurnProgress } from "./liveTurn";

// The running turn's own numbers, above the message box while it works
// (docs/LIVE-TURN-BAR.md). Rendered only with "Show details" on: time, tool
// calls, context and credits are how the work is done, not its outcome.
// Finishing early is an outcome control, so it lives beside Stop for everyone
// (FinishTurnButton).
export function RunningTurnBar({
  progress,
  finishing,
  calls = [],
}: {
  progress: TurnProgress;
  finishing: boolean;
  // The running reply's tool calls.
  calls?: readonly ToolCall[];
}) {
  const elapsed = useElapsed(progress);
  const { toolCalls, toolErrors, retries, contextTokens, contextLimit, costUsd, budgetUsd } = progress;
  // The transcript's own calls, so the bar and the status line under the
  // conversation always say the same; the snapshot's tool when it has none.
  const activity = finishing
    ? tr("Answering now…")
    : toolActivityLabel(calls) || (progress.currentTool ? humanToolLabel(progress.currentTool) : tr("Thinking"));
  const troubles = [
    toolErrors > 0 ? tCount(toolErrors, "1 error", "{0} errors", [formatNumber(toolErrors)]) : "",
    retries > 0 ? tCount(retries, "1 retry", "{0} retries", [formatNumber(retries)]) : "",
  ].filter(Boolean);
  const fraction = contextLimit > 0 ? contextTokens / contextLimit : undefined;

  return (
    <div
      role="group"
      aria-label={tr("This turn so far")}
      data-testid="running-turn-bar"
      className="mx-auto mb-1 flex w-full max-w-[53rem] flex-wrap items-center gap-x-3 gap-y-1 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3 py-1.5 text-xs text-[var(--color-text-muted)] tabular-nums sm:mb-1.5"
    >
      <span className="flex min-w-0 flex-1 basis-40 items-center gap-1.5">
        <Icon name="activity" className="size-3.5 shrink-0" />
        <span dir="ltr" className="shrink-0 font-medium text-[var(--color-text-secondary)]" data-testid="running-turn-elapsed">
          {formatClock(elapsed)}
        </span>
        <span className="min-w-0 break-words" data-testid="running-turn-activity">
          {activity}
        </span>
      </span>
      {toolCalls > 0 || troubles.length > 0 ? (
        <span data-testid="running-turn-tools">
          {tCount(toolCalls, "1 tool call", "{0} tool calls", [formatNumber(toolCalls)])}
          {troubles.length > 0 ? (
            <span className="text-[var(--color-status-warning-fg)]">{` · ${troubles.join(" · ")}`}</span>
          ) : null}
        </span>
      ) : null}
      {contextTokens > 0 ? (
        <Popover>
          <PopoverTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              data-testid="running-turn-context"
              className={`h-auto px-1 py-0.5 text-xs font-normal tabular-nums underline decoration-dotted underline-offset-2 ${CONTEXT_TONE[severityFor(fraction)]}`}
            >
              {fraction === undefined
                ? tr("{0} ctx", [formatTokens(contextTokens)])
                : tr("Context {0}%", [formatNumber(Math.min(100, Math.round(fraction * 100)))])}
            </Button>
          </PopoverTrigger>
          <PopoverContent align="end" aria-label={tr("This turn so far")} className="text-xs">
            <TokenDetail progress={progress} />
          </PopoverContent>
        </Popover>
      ) : null}
      <span className="font-medium text-[var(--color-text-secondary)]" data-testid="running-turn-credits">
        {budgetUsd === undefined
          ? formatCredits(costUsd)
          :
            // never-one: a ceiling is an amount with decimals ("1.00 credits")
            tr("{0} of {1} credits", [formatCreditAmount(costUsd), formatCreditAmount(budgetUsd)])}
      </span>
    </div>
  );
}

const CONTEXT_TONE = {
  ok: "text-[var(--color-text-muted)]",
  warn: "text-[var(--color-status-warning-fg)]",
  danger: "text-[var(--color-status-error-fg)]",
} as const;

// The two token figures people mix up, side by side with what each one is.
function TokenDetail({ progress: p }: { progress: TurnProgress }) {
  return (
    <dl className="flex flex-col gap-2.5 tabular-nums">
      <Figure
        label={tr("In the context window now")}
        value={
          p.contextLimit > 0
            ?
              // never-one: a model's context window is thousands of tokens
              tr("{0} of {1} tokens", [formatTokens(p.contextTokens), formatTokens(p.contextLimit)])
            : tCount(p.contextTokens, "1 token", "{0} tokens", [formatTokens(p.contextTokens)])
        }
        note={tr("How much of the conversation the model holds at once.")}
      />
      <Figure
        label={tr("Sent to the model this turn")}
        value={tCount(p.cumulativeInputTokens, "1 token", "{0} tokens", [formatTokens(p.cumulativeInputTokens)])}
        note={tr("Every step added up. Each step sends the conversation again, so this grows far past the window.")}
      />
      <Figure label={tr("Of that, read from cache")} value={tCount(p.cachedTokens, "1 token", "{0} tokens", [formatTokens(p.cachedTokens)])} />
      <Figure
        label={tr("Written by the model")}
        value={tCount(p.cumulativeOutputTokens, "1 token", "{0} tokens", [formatTokens(p.cumulativeOutputTokens)])}
      />
      {p.softBudgetUsd !== undefined ? (
        <Figure label={tr("Pauses to ask you at")} value={formatCredits(p.softBudgetUsd)} />
      ) : null}
    </dl>
  );
}

function Figure({ label, value, note }: { label: string; value: string; note?: ReactNode }) {
  return (
    <div>
      <div className="flex items-baseline justify-between gap-3">
        <dt className="text-[var(--color-text-muted)]">{label}</dt>
        <dd className="shrink-0 font-medium text-[var(--color-text-primary)]">{value}</dd>
      </div>
      {note ? <dd className="mt-0.5 text-[var(--color-text-muted)]">{note}</dd> : null}
    </div>
  );
}

// The turn's age now: the last snapshot's, plus the time since it arrived.
function useElapsed(progress: TurnProgress): number {
  const [now, setNow] = useState(() => performance.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(performance.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return progress.elapsedMs + Math.max(0, now - progress.receivedAt);
}

// "Answer now", beside Stop in the message box for everyone
// (details on or off), so it never shows a number. Once pressed it stays,
// disabled, and says what the turn is doing until the turn ends. `ready` is
// false until the server has named the turn: before that there is no turn to
// name in the request. It is `aria-disabled` then, and once pressed, never
// `disabled`: a disabled button takes no hover or focus, so its tooltip could
// not say what it is for, and disabling the button just pressed would drop
// keyboard focus. Flag's Button ignores the pointer while `aria-disabled`; this
// one does not, for the same tooltip (the click handler checks the state).
export function FinishTurnButton({ finishing, ready, onFinish }: { finishing: boolean; ready: boolean; onFinish: () => void }) {
  const label = finishing ? tr("Answering now…") : tr("Answer now");
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-disabled={finishing || !ready}
            aria-label={label}
            data-testid="finish-turn"
            className="h-[2.1rem] shrink-0 rounded-[var(--radius-pill)] px-2.5 text-xs aria-disabled:pointer-events-auto aria-disabled:cursor-default aria-disabled:opacity-60"
            onClick={() => {
              if (ready && !finishing) onFinish();
            }}
          >
            <Icon name={finishing ? "hourglass" : "check"} className="size-4" />
            {label}
          </Button>
        </TooltipTrigger>
        <TooltipContent side="top" collisionPadding={8} className="max-w-56">
          {finishing
            ? tr("Wrapping up now without running any more tools.")
            : tr("Stop using tools and answer now with what's already gathered.")}
        </TooltipContent>
      </Tooltip>
      <span role="status" className="sr-only">
        {finishing ? label : ""}
      </span>
    </TooltipProvider>
  );
}
