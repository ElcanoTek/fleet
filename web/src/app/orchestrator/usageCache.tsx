import { t as tr } from "@/app/lib/i18n";
import type { UsageBucket } from "@/app/shared/lib/orchestratorApi";

// The usage report (GET /admin/usage) counts cached tokens for chat turns
// only: it adds up background task runs from sched.task_iterations, which
// keeps their prompt and completion tokens but no cached-token count (a run's
// own log does show its cached tokens). A row, a time bucket or a window with
// no chat prompt tokens therefore has no cache data in this report, and
// showing it as "0" cached, "0" miss and "0.0%" hit read as a measured miss
// that was never measured (#2105 QA). The Spend & Budgets panel and the
// Models & Cost tab show CacheNotRecorded there instead. The CSV keeps the
// server's numeric zeros.

// bucketChatPromptTokens is the cache-hit denominator: the prompt tokens of
// chat turns alone. The server omits chat_prompt_tokens when it is zero, so
// an absent field is 0 even when the row has chat turns (a turn stopped
// before its first completion records no tokens).
export function bucketChatPromptTokens(b: UsageBucket): number {
  return b.chat_prompt_tokens ?? 0;
}

// bucketHasCacheData reports whether the row's cache figures measured
// anything.
export function bucketHasCacheData(b: UsageBucket): boolean {
  return bucketChatPromptTokens(b) > 0 || b.cached_tokens > 0;
}

function cacheNotRecordedReason(): string {
  return tr("Not recorded: this report counts cached tokens for chat turns only, not for background task runs.");
}

// cacheNotRecordedTitle is the tooltip for a CacheNotRecorded figure: the
// reason, when the row used prompt tokens that were not chat's. A row or
// window with no usage at all has nothing to explain, so it gets none.
export function cacheNotRecordedTitle(b: UsageBucket): string | undefined {
  return b.prompt_tokens > 0 ? cacheNotRecordedReason() : undefined;
}

// cacheNotRecordedHint is the short visible line under a CacheNotRecorded
// KPI value, on the same terms as cacheNotRecordedTitle, so the reason does
// not depend on hovering.
export function cacheNotRecordedHint(b: UsageBucket): string | undefined {
  return b.prompt_tokens > 0 ? tr("Counted for chat turns only") : undefined;
}

// CacheNotRecorded is the "—" a cache figure shows when nothing was measured;
// a screen reader reads "Not recorded" instead of the dash.
export function CacheNotRecorded() {
  return (
    <>
      <span aria-hidden="true">—</span>
      <span className="sr-only">{tr("Not recorded")}</span>
    </>
  );
}

// CacheNotRecordedNote is the visible reason under a table with a
// CacheNotRecorded row, for readers who cannot hover a tooltip (keyboard,
// touch). It renders nothing when every row has cache data.
export function CacheNotRecordedNote({ buckets }: { buckets: readonly UsageBucket[] }) {
  if (!buckets.some((b) => !bucketHasCacheData(b) && cacheNotRecordedTitle(b) !== undefined)) {
    return null;
  }
  return (
    <p className="usage-note usage-cache-note" data-testid="usage-cache-note">
      <span aria-hidden="true">— </span>
      {cacheNotRecordedReason()}
    </p>
  );
}
