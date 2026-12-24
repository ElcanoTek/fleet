// The running turn as the server reports it while it works: `turn.progress`
// frames (docs/LIVE-TURN-BAR.md). Each frame is a whole snapshot that replaces
// the last one.

export type TurnProgress = {
  // The turn's age when the frame was sent, and when it reached this browser
  // (performance clock). The server's own clock is never compared with ours.
  elapsedMs: number;
  receivedAt: number;
  toolCalls: number;
  toolErrors: number;
  retries: number;
  // The tool running now, "" while the model is working.
  currentTool: string;
  // One model call: how full the context window is.
  contextTokens: number;
  contextLimit: number;
  // Every model call of the turn added up. Far larger than the window on a
  // long turn, since each step sends the conversation again.
  cumulativeInputTokens: number;
  cumulativeOutputTokens: number;
  cachedTokens: number;
  costUsd: number;
  // The hard ceiling, and the amount at which the assistant pauses to ask.
  // undefined when the server has none.
  budgetUsd?: number;
  softBudgetUsd?: number;
};

export type LiveTurn = {
  // Which turn this is; undefined until the server has named it. A request to
  // finish always carries it, so it cannot reach the turn after this one.
  turnId?: string;
  progress: TurnProgress | null;
  // The turn was asked to finish with what it has: said by the server, or by
  // a click it has not answered yet.
  finishing: boolean;
  // The last click could not be delivered.
  finishFailed: boolean;
};

export const EMPTY_LIVE_TURN: LiveTurn = { progress: null, finishing: false, finishFailed: false };

const count = (v: unknown): number => (typeof v === "number" && Number.isFinite(v) && v > 0 ? v : 0);

export function parseTurnProgress(payload: unknown, now: number): { progress: TurnProgress; finishing: boolean } {
  const p = (payload && typeof payload === "object" ? payload : {}) as Record<string, unknown>;
  return {
    finishing: p.finishing === true,
    progress: {
      elapsedMs: count(p.elapsed_ms),
      receivedAt: now,
      toolCalls: count(p.tool_calls),
      toolErrors: count(p.tool_errors),
      retries: count(p.retries),
      currentTool: typeof p.current_activity === "string" ? p.current_activity : "",
      contextTokens: count(p.context_tokens),
      contextLimit: count(p.context_limit),
      cumulativeInputTokens: count(p.cumulative_input_tokens),
      cumulativeOutputTokens: count(p.cumulative_output_tokens),
      cachedTokens: count(p.cached_tokens),
      costUsd: count(p.cost_usd),
      budgetUsd: count(p.budget_usd) || undefined,
      softBudgetUsd: count(p.soft_budget_usd) || undefined,
    },
  };
}

// formatClock renders a running time as a clock: "01:24", "1:02:03".
export function formatClock(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const two = (n: number) => String(n).padStart(2, "0");
  const hours = Math.floor(total / 3600);
  const rest = `${two(Math.floor((total % 3600) / 60))}:${two(total % 60)}`;
  return hours > 0 ? `${hours}:${rest}` : rest;
}
