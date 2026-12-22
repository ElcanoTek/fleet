import { CreditsValue } from "@/app/shared/ui/CreditsValue";
import { formatCredits } from "@/app/shared/lib/credits";
import { runStateLabel } from "@/app/shared/ui/StatusChip";
import { formatFixed, tCount } from "@/app/lib/i18n";
import { rich, richCount } from "@/app/lib/i18n/rich";
import { getLanguage } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import { signOutAfter } from "@/app/shared/signOut";
import { useCallback, useMemo, useState } from "react";
import { orchestratorApi } from "@/app/shared/lib/orchestratorApi";
import { useOrchestratorSession } from "@/app/shared/hooks/useOrchestratorSession";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { PageMemoryProvider, usePageMemory } from "@/app/shared/hooks/usePageMemory";
import { useClientConfig } from "@/app/lib/useClientConfig";
import { Link } from "@/app/lib/Link";
import { useRailCollapse } from "@/app/shared/ui/NavRail";
import { AppSidebar } from "@/app/shared/sidebar/AppSidebar";
import { PageTopBar } from "@/app/shared/ui/PageTopBar";
import { ToastProvider } from "@/app/shared/ui/Toast";
import { UsagePanel } from "@/app/orchestrator/UsagePanel";
import {
  CacheNotRecorded,
  CacheNotRecordedNote,
  bucketHasCacheData,
  cacheNotRecordedHint,
  cacheNotRecordedTitle,
} from "@/app/orchestrator/usageCache";
import { AdoptionPanel } from "@/app/orchestrator/AdoptionPanel";
import { gonePrincipalLabel } from "@/app/lib/i18n/ownedLabels";
import { classifyModelBucket, modelDisplayName } from "./modelTiers";
import { ModelMixChart } from "./ModelMixChart";
import { ServerStatsView } from "@/app/settings/admin/server/page";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { responseErrorText } from "@/app/lib/responseError";
import { readPref, writePref } from "@/app/shared/lib/storage";
import { Icon } from "@/app/shared/ui/Icon";
import { ZoneName } from "@/app/shared/ui/ZoneName";
import { cadenceZone, cronInZone } from "@/app/shared/lib/cadenceZone";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

const ANALYTICS_TABS = ["models", "outliers", "usage", "adoption", "server"] as const;
export type AnalyticsTab = (typeof ANALYTICS_TABS)[number];

function initialAnalyticsTab(): AnalyticsTab {
  if (typeof window === "undefined") return "models";
  const want = new URLSearchParams(window.location.search).get("tab");
  return want && (ANALYTICS_TABS as readonly string[]).includes(want)
    ? (want as AnalyticsTab)
    : "models";
}

type UserSignalRow = {
  email: string;
  conversation_count: number;
  pinned_count: number;
  last_activity: number;
  total_cost_usd: number;
  total_turns: number;
  total_prompt_tokens: number;
  total_cached_tokens: number;
  uncached_prompt_tokens: number;
  cache_hit_rate_pct: number;
  frustrated_messages: number;
  struggle_signals: number;
  advanced_switches: number;
};

type ConversationOutlierRow = {
  conversation_id: string;
  title: string;
  user_email: string;
  model: string;
  turns: number;
  prompt_tokens: number;
  completion_tokens: number;
  cached_tokens: number;
  cost_usd: number;
  frustrated_messages: number;
  struggle_signals: number;
  advanced_switches: number;
  updated_at: number;
};

type TaskOutlierRow = {
  task_id: string;
  title: string;
  owner_email: string;
  // No account has the task's creator id now, normally because the account
  // was deleted: owner_email is empty, but this is not a task with no
  // account (#2105 QA).
  owner_deleted?: boolean;
  status: string;
  model: string;
  recurrence?: string;
  // The task's own zone, the one its recurrence fires in (unless the cron
  // carries a CRON_TZ= prefix: cronInZone). Older servers omit it.
  timezone?: string;
  iterations: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  error_message?: string;
};

type AdminStatsResponse = {
  users: UserSignalRow[];
  top_conversations?: ConversationOutlierRow[];
  top_tasks?: TaskOutlierRow[];
};

type AdminSettingItem = {
  key: string;
  value: string;
  default_value: string;
  source: "default" | "admin";
};

type AdminSettingsResponse = {
  settings: AdminSettingItem[];
};

const compact = new Intl.NumberFormat(getLanguage(), {
  notation: "compact",
  maximumFractionDigits: 1,
});
const plain = new Intl.NumberFormat(getLanguage());

function fmtTokens(v: number): string {
  return compact.format(v);
}

// The month's token split: one label per tier, each agreeing with its own
// count of tokens ("1 incluido", "2 incluidos"; FU-70). A count the
// formatter shortens ("2 M") is still chosen by the count itself.
function tierSplitText(included: number, billed: number, unpriced: number, format: (v: number) => string): string {
  return [
    tCount(included, "1 included", "{0} included", [format(included)]),
    tCount(billed, "1 billed", "{0} billed", [format(billed)]),
    // "sin datos de precios" agrees with nothing, so it is one message.
    ...(unpriced > 0 ? [tr("{0} no price data", [format(unpriced)])] : []),
  ].join(" · ");
}

function currentUTCMonthStart(): string {
  const now = new Date();
  const y = now.getUTCFullYear();
  const m = String(now.getUTCMonth() + 1).padStart(2, "0");
  return `${y}-${m}-01`;
}

function MonthlyAllowanceBanner() {
  const { models } = useClientConfig();
  const pinnedModels = models?.pinned;
  const monthStart = useMemo(() => currentUTCMonthStart(), []);
  const { data: monthUsage, loading: usageLoading } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal) =>
        orchestratorApi.usage({ groupBy: "model", from: monthStart }, signal),
      [monthStart],
    ),
    [monthStart],
  );

  const [settingsNonce, setSettingsNonce] = useState(0);
  const [editingLimit, setEditingLimit] = useState(false);
  const [limitDraft, setLimitDraft] = useState("");
  const [savingLimit, setSavingLimit] = useState(false);
  const [limitError, setLimitError] = useState<string | null>(null);

  const { data: settingsData } = useCancellableFetch(
    useCallback(
      async (signal: AbortSignal): Promise<AdminSettingsResponse | null> => {
        try {
          const res = await fetch("/api/admin/settings", {
            credentials: "same-origin",
            signal,
          });
          if (!res.ok) return null;
          return (await res.json()) as AdminSettingsResponse;
        } catch {
          return null;
        }
      },
      [],
    ),
    [settingsNonce],
  );

  const limitItem = settingsData?.settings?.find(
    (s) => s.key === "monthly_soft_spend_limit_usd",
  );
  const parsedLimit = limitItem ? Number.parseFloat(limitItem.value) : 0;
  const softLimit =
    Number.isFinite(parsedLimit) && parsedLimit > 0 ? parsedLimit : 0;
  const limitSource: "default" | "admin" = limitItem?.source ?? "default";

  const saveSoftLimit = async (rawValue: string) => {
    setSavingLimit(true);
    setLimitError(null);
    try {
      const cleaned = rawValue.replace(/[$,_\s]/g, "").trim();
      const res = await fetch("/api/admin/settings/monthly_soft_spend_limit_usd", {
        method: "PUT",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ value: cleaned || "0" }),
      });
      if (!res.ok) {
        throw new Error(await responseErrorText(res, tr("Failed to update monthly soft spend limit")));
      }
      setSettingsNonce((n) => n + 1);
      setEditingLimit(false);
    } catch (err) {
      setLimitError(errorMessage(err, tr("Failed to update monthly soft spend limit")));
    } finally {
      setSavingLimit(false);
    }
  };

  const buckets = monthUsage?.buckets ?? [];
  const totalTokens =
    (monthUsage?.totals?.prompt_tokens ?? 0) +
    (monthUsage?.totals?.completion_tokens ?? 0);
  const totalCostUSD = monthUsage?.totals?.cost_usd ?? 0;
  const cacheHitPct = monthUsage?.totals?.cache_hit_rate_pct ?? 0;
  const monthTotals = monthUsage?.totals;
  const monthCacheNotRecorded = monthTotals !== undefined && !bucketHasCacheData(monthTotals);
  const monthCacheHint = monthTotals && monthCacheNotRecorded ? cacheNotRecordedHint(monthTotals) : undefined;

  let includedTokens = 0;
  let billedTokens = 0;
  // Tokens on models with no price data are neither included nor billed.
  // Left out, the "included · billed" line did not add up to the month's
  // total (#2105 QA: "0 included · 390 billed" under 405 tokens).
  let unpricedTokens = 0;
  for (const b of buckets) {
    const t = b.prompt_tokens + b.completion_tokens;
    const tier = classifyModelBucket(b, pinnedModels);
    if (tier === "included") {
      includedTokens += t;
    } else if (tier === "billed") {
      billedTokens += t;
    } else {
      unpricedTokens += t;
    }
  }
  // Billed spend is every credit the month recorded. An included model's runs
  // record 0 credits when they run (its $0 price), so a cost on its bucket was
  // charged: spend from before the model was rated free, or from turns
  // recorded under it before each turn kept its own model. Subtracting it hid
  // real spend from this card and the soft spend limit while the budgets and
  // Spend & Budgets counted it (F-81).
  const billedCostUSD = totalCostUSD;
  const billedChatCostUSD = monthUsage?.totals?.chat_cost_usd ?? 0;
  const billedTaskCostUSD = monthUsage?.totals?.task_cost_usd ?? 0;
  const includedSharePct =
    totalTokens > 0 ? (includedTokens / totalTokens) * 100 : 0;
  const limitPct = softLimit > 0 ? (billedCostUSD / softLimit) * 100 : 0;

  return (
    <Card
      className="mb-6 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface-1)] p-5 shadow-[var(--shadow-sm)]"
      role="region"
      aria-label={tr("Monthly spend allowance and model mix overview")}
      data-testid="analytics-monthly-banner"
    >
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <p className="text-[0.72rem] font-semibold uppercase tracking-[0.08em] text-[var(--color-text-muted)]">
        {rich("Current UTC Month (since {0})", monthStart)}
      </p>
          <h2 className="mt-0.5 font-heading text-[1.1rem] font-bold text-[var(--color-text-primary)]">
            {tr("Workspace Spend & Model Mix Overview")}</h2>
        </div>
        <div className="flex items-center gap-2">
          {!editingLimit ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="btn btn-ghost text-[0.78rem]"
              data-testid="edit-monthly-soft-limit"
              onClick={() => {
                setLimitDraft(softLimit > 0 ? String(softLimit) : "");
                setLimitError(null);
                setEditingLimit(true);
              }}
            >
              {softLimit > 0 ? tr("Edit monthly spend limit") : tr("Set monthly spend limit")}
            </Button>
          ) : (
            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                void saveSoftLimit(limitDraft);
              }}
            >
              <label htmlFor="monthlySoftSpendLimitInput" className="sr-only">
                {tr("Monthly soft spend limit (credits)")}</label>
              <Input
                id="monthlySoftSpendLimitInput"
                type="text"
                inputMode="decimal"
                placeholder={tr("e.g. 500 (credits, 0 = unlimited)")}
                value={limitDraft}
                onChange={(e) => setLimitDraft(e.target.value)}
                className="w-full max-w-full rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-[var(--color-surface-2)] px-2.5 py-1 font-[family-name:var(--font-code)] text-[0.8rem] text-[var(--color-text-primary)] sm:w-52"
                data-testid="monthly-soft-limit-input"
              />
              <Button
                type="submit"
                size="sm"
                disabled={savingLimit}
                className="btn text-[0.78rem]"
                data-testid="save-monthly-soft-limit"
              >
                {savingLimit ? tr("Saving…") : tr("Save")}
              </Button>
              {softLimit > 0 ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={savingLimit}
                  className="btn btn-ghost text-[0.78rem]"
                  onClick={() => void saveSoftLimit("0")}
                >
                  {tr("Clear")}
                </Button>
              ) : null}
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={savingLimit}
                className="btn btn-ghost text-[0.78rem]"
                onClick={() => setEditingLimit(false)}
              >
                {tr("Cancel")}
              </Button>
            </form>
          )}
        </div>
      </div>

      {limitError ? (
        <p
          role="alert"
          className="mt-2 text-[0.8rem] text-[var(--color-danger)]"
          data-testid="monthly-soft-limit-error"
        >
          {limitError}
        </p>
      ) : null}

      <div className="mt-4 grid grid-cols-1 gap-3.5 sm:grid-cols-2 lg:grid-cols-4">
        <Card className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3.5">
          <div className="text-[0.72rem] font-medium uppercase tracking-[0.06em] text-[var(--color-text-muted)]">
            {tr("Monthly Token Usage")}</div>
          <div
            className="mt-1 font-[family-name:var(--font-code)] text-[1.35rem] font-bold text-[var(--color-text-primary)]"
            title={plain.format(totalTokens)}
            data-testid="monthly-total-tokens"
          >
            {usageLoading && !monthUsage ? "…" : fmtTokens(totalTokens)}
          </div>
          <div className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]">
        {rich("{0} input · {1} output", fmtTokens(monthUsage?.totals?.prompt_tokens ?? 0), fmtTokens(monthUsage?.totals?.completion_tokens ?? 0))}
      </div>
        </Card>

        <Card className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3.5">
          <div className="text-[0.72rem] font-medium uppercase tracking-[0.06em] text-[var(--color-text-muted)]">
            {tr("Included / Zero-Cost Share")}</div>
          <div
            className="mt-1 font-[family-name:var(--font-code)] text-[1.35rem] font-bold text-[var(--color-text-primary)]"
            data-testid="monthly-included-share"
          >
            {usageLoading && !monthUsage ? "…" : `${formatFixed(includedSharePct, 1)}%`}
          </div>
          {/* Each compact figure is rounded on its own, so the title carries
              the exact counts that add up to the total (whose own title is
              exact too). */}
          <div
            className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]"
            data-testid="monthly-tier-split"
            title={
              usageLoading && !monthUsage
                ? undefined
                : tierSplitText(includedTokens, billedTokens, unpricedTokens, (v) => plain.format(v))
            }
          >
            {usageLoading && !monthUsage
              ? "…"
              : tierSplitText(includedTokens, billedTokens, unpricedTokens, fmtTokens)}
          </div>
        </Card>

        <Card className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3.5">
          <div className="text-[0.72rem] font-medium uppercase tracking-[0.06em] text-[var(--color-text-muted)]">
            {tr("Billed Model Spend (MTD)")}</div>
          <div
            className="mt-1 font-[family-name:var(--font-code)] text-[1.35rem] font-bold text-[var(--color-text-primary)]"
            data-testid="monthly-billed-spend"
          >
            {usageLoading && !monthUsage ? "…" : <CreditsValue value={billedCostUSD} />}
          </div>
          <div className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]">
        {rich("Chat {0} · Tasks {1}", formatCredits(billedChatCostUSD), formatCredits(billedTaskCostUSD))}
      </div>
          <div className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]">
            {softLimit > 0 ? (
              <span>
        {tr("{0}% of the {1} soft spend limit", [formatFixed(limitPct, 1), formatCredits(softLimit)])}
        {limitSource === "admin" ? tr(" · custom\u0004limit") : null}
      </span>
            ) : (
              <span>{tr("Soft spend limit: Unlimited (advisory)")}</span>
            )}
          </div>
          {softLimit > 0 ? (
            <div className="mt-2">
              <div className="h-2 w-full overflow-hidden rounded-full bg-[var(--color-surface-3)]">
                <div
                  className="h-full rounded-full transition-all"
                  style={{
                    width: `${Math.min(100, Math.max(2, limitPct))}%`,
                    backgroundColor:
                      limitPct >= 100
                        ? "var(--color-danger)"
                        : limitPct >= 80
                          ? "var(--color-warning)"
                          : "var(--color-success)",
                  }}
                />
              </div>
              {limitPct >= 100 ? (
                <p className="mt-1 text-[0.72rem] font-medium text-[var(--color-danger)]">
                  {tr("Soft spend limit exceeded — runs continue without interruption")}</p>
              ) : null}
            </div>
          ) : null}
        </Card>

        <Card className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3.5">
          <div className="text-[0.72rem] font-medium uppercase tracking-[0.06em] text-[var(--color-text-muted)]">
            {tr("Prompt Cache Hit Rate")}</div>
          <div
            className="mt-1 font-[family-name:var(--font-code)] text-[1.35rem] font-bold text-[var(--color-text-primary)]"
            data-testid="monthly-cache-hit-rate"
          >
            {usageLoading && !monthUsage ? (
              "…"
            ) : monthTotals && monthCacheNotRecorded ? (
              <span title={cacheNotRecordedTitle(monthTotals)}>
                <CacheNotRecorded />
              </span>
            ) : (
              `${formatFixed(cacheHitPct, 1)}%`
            )}
          </div>
          {monthCacheNotRecorded ? (
            monthCacheHint ? (
              <div className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]">{monthCacheHint}</div>
            ) : null
          ) : (
            <div className="mt-1 text-[0.76rem] text-[var(--color-text-secondary)]">
              {rich("{0} cached · {1} uncached", fmtTokens(monthTotals?.cached_tokens ?? 0), fmtTokens(monthTotals?.uncached_tokens ?? 0))}
            </div>
          )}
        </Card>
      </div>
    </Card>
  );
}

// A row's frustration signals: one label per count, each agreeing with it
// ("1 dificultad", "2 dificultades").
function signalsText(frustrated: number, struggles: number, upgrades: number, long: boolean): string {
  return [
    tCount(frustrated, "1 frustrated", "{0} frustrated"),
    tCount(struggles, "1 struggle", "{0} struggles"),
    long
      ? tCount(upgrades, "1 model upgrade", "{0} model upgrades")
      : tCount(upgrades, "1 upgrade", "{0} upgrades"),
  ].join(" · ");
}

const MODEL_RANGES = [
  { value: 7, label: tr("Last 7 days") },
  { value: 30, label: tr("Last 30 days") },
  { value: 90, label: tr("Last 90 days") },
] as const;

// Whether the "How model attribution … works" note is expanded; remembered
// per browser ("open" | "closed"), closed until the reader opens it.
const ATTRIBUTION_NOTE_PREF = "analytics-attribution-note";

function ModelUsageTab() {
  const { models } = useClientConfig();
  const pinnedModels = models?.pinned;
  const [rangeDays, setRangeDays] = usePageMemory<number>("models.rangeDays", 30);
  // The note's open state is remembered in the browser; page memory keeps
  // the choice across tabs too where the browser keeps no preference.
  const [savedNote] = useState(() => readPref(ATTRIBUTION_NOTE_PREF) === "open");
  const [pickedNote, setPickedNote] = usePageMemory<string>("models.attributionNote", "");
  const noteOpen = pickedNote === "open" || (pickedNote !== "closed" && savedNote);
  const {
    data: report,
    loading,
    error,
  } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal) => {
        const from = new Date(Date.now() - rangeDays * 24 * 60 * 60 * 1000)
          .toISOString()
          .slice(0, 10);
        return orchestratorApi.usage({ groupBy: "model", from }, signal);
      },
      [rangeDays],
    ),
    [rangeDays],
  );

  const buckets = useMemo(() => {
    const raw = report?.buckets ?? [];
    return [...raw].sort((a, b) => {
      const ta = a.prompt_tokens + a.completion_tokens;
      const tb = b.prompt_tokens + b.completion_tokens;
      if (tb !== ta) return tb - ta;
      return b.cost_usd - a.cost_usd;
    });
  }, [report]);

  const totalTokens =
    (report?.totals?.prompt_tokens ?? 0) + (report?.totals?.completion_tokens ?? 0);
  const totalCost = report?.totals?.cost_usd ?? 0;

  const includedBuckets = buckets.filter(
    (b) =>
      classifyModelBucket(b, pinnedModels) === "included" &&
      b.prompt_tokens + b.completion_tokens > 0,
  );
  const billedBuckets = buckets.filter(
    (b) => classifyModelBucket(b, pinnedModels) === "billed",
  );

  const includedTokens = includedBuckets.reduce(
    (acc, b) => acc + b.prompt_tokens + b.completion_tokens,
    0,
  );
  const billedTokens = billedBuckets.reduce(
    (acc, b) => acc + b.prompt_tokens + b.completion_tokens,
    0,
  );
  const includedRuns = includedBuckets.reduce(
    (acc, b) => acc + b.chat_turns + b.task_iterations,
    0,
  );
  const billedRuns = billedBuckets.reduce(
    (acc, b) => acc + b.chat_turns + b.task_iterations,
    0,
  );
  // Each card's credits are what its models recorded: an included model
  // records 0 when it runs, so a cost on it was charged (see
  // MonthlyAllowanceBanner) and shows on its card, and the two cards add up
  // to the range's spend.
  const includedCost = includedBuckets.reduce((acc, b) => acc + b.cost_usd, 0);
  const billedCost = Math.max(0, totalCost - includedCost);

  const includedPct = totalTokens > 0 ? (includedTokens / totalTokens) * 100 : 0;
  const billedPct = totalTokens > 0 ? (billedTokens / totalTokens) * 100 : 0;
  // The third tier, which neither card counts (see MonthlyAllowanceBanner).
  const unpricedTokens = buckets
    .filter((b) => classifyModelBucket(b, pinnedModels) === "unpriced")
    .reduce((acc, b) => acc + b.prompt_tokens + b.completion_tokens, 0);
  const unpricedPct = totalTokens > 0 ? (unpricedTokens / totalTokens) * 100 : 0;

  return (
    <div
      className="section"
      role="region"
      aria-labelledby="modelUsageHeading"
      data-testid="analytics-model-usage"
    >
      <div className="section-header">
        <div>
          <h2 id="modelUsageHeading">{tr("Model Mix & Cost Efficiency")}</h2>
          <p className="mt-0.5 text-[0.82rem] text-[var(--color-text-secondary)]">
            {tr("Compare zero-rated / included models against frontier billed models across Chat and Background Tasks.")}</p>
        </div>
        <div className="usage-controls">
          <label htmlFor="modelUsageRange">{tr("Range")}</label>
          <NativeSelect
            id="modelUsageRange"
            className="w-auto"
            aria-label={tr("Model usage window in days")}
            value={rangeDays}
            onChange={(e) => setRangeDays(Number.parseInt(e.target.value, 10))}
          >
            {MODEL_RANGES.map((r) => (
              <NativeSelectOption key={r.value} value={r.value}>
                {r.label}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </div>
      </div>

      {error ? (
        <div className="table-error" role="alert">
        {rich("Could not load model usage: {0}", error)}
      </div>
      ) : null}

      <div className="mb-5 grid grid-cols-1 gap-4 md:grid-cols-2">
        <Card
          className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] p-4"
          data-testid="tier-card-included"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-[0.76rem] font-semibold uppercase tracking-[0.06em] text-[var(--color-success)]">
              {tr("Included / Zero-Cost Models")}</span>
            <Badge variant="success" className="font-[family-name:var(--font-code)] text-[0.74rem] font-semibold">
              {/* never-one: credits show two decimals ("0,00 créditos"), plural in Spanish and, by the European rule the Portuguese catalog keeps, in Portuguese (docs/LOCALIZATION.md). */}
              {rich("{0} billed", formatCredits(includedCost))}
            </Badge>
          </div>
          <div className="mt-2 flex items-baseline gap-3">
            <span className="font-[family-name:var(--font-code)] text-[1.4rem] font-bold text-[var(--color-text-primary)]">
        {tCount(includedTokens, "1 token", "{0} tokens", [fmtTokens(includedTokens)])}
      </span>
            <span className="text-[0.82rem] text-[var(--color-text-secondary)]">
        {rich("({0}% of workspace volume)", formatFixed(includedPct, 1))}
      </span>
          </div>
          <p className="mt-1 text-[0.78rem] text-[var(--color-text-secondary)]">
        {tCount(
          includedRuns,
          "{0} · 1 chat turn or task iteration absorbed at no direct cost",
          "{0} · {1} chat turns & task iterations absorbed at no direct cost",
          [tCount(includedBuckets.length, "{0} model", "{0} models"), plain.format(includedRuns)],
        )}
      </p>
        </Card>

        <Card
          className="gap-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] p-4"
          data-testid="tier-card-billed"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-[0.76rem] font-semibold uppercase tracking-[0.06em] text-[var(--color-text-secondary)]">
              {tr("Frontier / Billed Models")}</span>
            <Badge variant="outline" className="border-[var(--color-border-strong)] bg-[var(--color-surface-3)] font-[family-name:var(--font-code)] text-[0.74rem] font-semibold text-[var(--color-text-primary)]">
        {/* never-one: credits show two decimals ("1,00 créditos"), plural in Spanish and, by the European rule the Portuguese catalog keeps, in Portuguese (docs/LOCALIZATION.md). */}
        {rich("{0} billed", formatCredits(billedCost))}
      </Badge>
          </div>
          <div className="mt-2 flex items-baseline gap-3">
            <span className="font-[family-name:var(--font-code)] text-[1.4rem] font-bold text-[var(--color-text-primary)]">
        {tCount(billedTokens, "1 token", "{0} tokens", [fmtTokens(billedTokens)])}
      </span>
            <span className="text-[0.82rem] text-[var(--color-text-secondary)]">
        {rich("({0}% of workspace volume)", formatFixed(billedPct, 1))}
      </span>
          </div>
          <p className="mt-1 text-[0.78rem] text-[var(--color-text-secondary)]">
        {tCount(
          billedRuns,
          "{0} · 1 chat turn or task iteration on metered models",
          "{0} · {1} chat turns & task iterations on metered models",
          [tCount(billedBuckets.length, "{0} model", "{0} models"), plain.format(billedRuns)],
        )}
      </p>
        </Card>
      </div>

      {unpricedTokens > 0 ? (
        <p
          className="-mt-2 mb-4 text-[0.78rem] text-[var(--color-text-secondary)]"
          data-testid="tier-unpriced-note"
        >
          {richCount(
            unpricedTokens,
            "1 token ({1}% of workspace volume) ran on a model marked {2} in the table below, so neither card counts it.",
            "{0} tokens ({1}% of workspace volume) ran on models marked {2} in the table below, so neither card counts them.",
            fmtTokens(unpricedTokens),
            formatFixed(unpricedPct, 1),
            <strong>{tr("No price data")}</strong>,
          )}
        </p>
      ) : null}

      {/* Reference reading, not data: closed by default so the breakdown table
          starts on the first screen, and the reader's choice is remembered.
          A native <details> keeps the text in the DOM (find-in-page opens it). */}
      <details
        className="group mb-4 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3.5 py-2.5 text-[0.78rem] leading-relaxed text-[var(--color-text-secondary)]"
        data-testid="model-attribution-note"
        open={noteOpen}
        onToggle={(e) => {
          const open = e.currentTarget.open;
          setPickedNote(open ? "open" : "closed");
          writePref(ATTRIBUTION_NOTE_PREF, open ? "open" : "closed");
        }}
      >
        <summary className="flex cursor-pointer list-none items-center gap-1.5 rounded-[var(--radius-sm)] font-semibold text-[var(--color-text-primary)] focus-visible:shadow-[var(--focus-ring)] focus-visible:outline-none [&::-webkit-details-marker]:hidden">
          <Icon name="chevron-right" className="size-3.5 shrink-0 text-[var(--color-text-muted)] transition-transform group-open:rotate-90" />
          {tr("How Model Attribution, Deleted Chats & Tiers Work")}
        </summary>
        <ul className="mt-1.5 list-disc space-y-1 pb-1 pl-4">
          <li>
        {rich("{0} Each chat turn is grouped under the model its conversation was set to when the turn ran, or under the model that answered if the turn fell back to another one (background task steps record the exact model used per step), so switching a conversation's model later, or migrating it in bulk, does not move its earlier turns. Turns recorded before per-turn models were kept are grouped under the model their conversation had at that point.", <strong className="text-[var(--color-text-primary)]">
              {tr("How Model Attribution Works:")}</strong>)}
      </li>
          <li>
        {rich("{0} When a user deletes a conversation, its messages are removed, but its completed turn metrics are retained for accurate monthly token and cost accounting and stay under the model each turn ran on. Default-model turns, and turns of conversations deleted before per-turn models were kept, appear under {1}.", <strong className="text-[var(--color-text-primary)]">
              {tr("Deleted Chats Are Included in Spend & Token Totals:")}</strong>, <code className="font-[family-name:var(--font-code)] text-[0.75rem]">
              {tr("(deleted chats & default-model turns)")}
            </code>)}
      </li>
          <li>
        {rich("{0} {1} models (pinned with {2} or a {3} pricing override) count 100% toward token volume and the monthly token allowance, and accrue {4} toward billed credit spend and credit budget lines. {5} models accrue metered provider or override rates. {6} indicates runs where no price was reported.", <strong className="text-[var(--color-text-primary)]">
              {tr("Model Tiers & Budget Impact:")}</strong>, <strong>{tr("Included (0 credits)")}</strong>, <code className="font-[family-name:var(--font-code)] text-[0.75rem]">free: true</code>, <code className="font-[family-name:var(--font-code)] text-[0.75rem]">0</code>, <strong>{formatCredits(0)}</strong>, <strong>{tr("Billed\u0004tokens")}</strong>, <strong>{tr("No price data")}</strong>)}
      </li>
        </ul>
      </details>

      <ModelMixChart rangeDays={rangeDays} pinned={pinnedModels} />

      {loading && !report ? (
        <div className="empty-state">
          <p>{tr("Loading model breakdown…")}</p>
        </div>
      ) : buckets.length === 0 ? (
        <div className="empty-state" data-testid="model-usage-empty">
          <p>
        {/* never-one: the range is one of MODEL_RANGES (7, 30, 90 days). */}
        {rich("No model usage recorded in the last {0} days.", rangeDays)}
      </p>
        </div>
      ) : (
        <Table
          className="tasks-table usage-table"
          containerClassName="table-wrapper overflow-x-auto [-webkit-overflow-scrolling:touch]"
          data-testid="model-breakdown-table"
          pinnedColumn
          scrollLabel={tr("{0}, scrolls sideways", [tr("Model Mix & Cost Efficiency")])}
        >
          <TableHeader>
            <TableRow>
              <TableHead pinned>{tr("Model")}</TableHead>
              <TableHead>{tr("Tier")}</TableHead>
              <TableHead>{tr("Token Share")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Total Tokens")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Cache Hit %")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Chat Turns")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Task Steps")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Total Spend")}</TableHead>
              <TableHead className="num text-right tabular-nums">
                {tr("Avg / Step")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {buckets.map((b) => {
              const tok = b.prompt_tokens + b.completion_tokens;
              const share = totalTokens > 0 ? (tok / totalTokens) * 100 : 0;
              const tier = classifyModelBucket(b, pinnedModels);
              const isIncluded = tier === "included";
              const isUnpriced = tier === "unpriced";
              const totalSteps = b.chat_turns + b.task_iterations;
              const avgCost = totalSteps > 0 ? b.cost_usd / totalSteps : 0;
              return (
                <TableRow key={b.key || "__default__"} data-testid="model-breakdown-row">
                  <TableCell pinned className="usage-key whitespace-normal font-[family-name:var(--font-code)] text-[0.8rem]">
                    {modelDisplayName(b, pinnedModels)}
                  </TableCell>
                  <TableCell>
                    {isIncluded ? (
                      <Badge variant="success" className="text-[0.7rem] font-semibold">
                        {tr("Included (0 credits)")}</Badge>
                    ) : isUnpriced ? (
                      <Badge variant="outline" className="bg-[var(--color-surface-2)] text-[0.7rem] font-medium text-[var(--color-text-muted)]">
                        {tr("No price data")}</Badge>
                    ) : (
                      <Badge variant="outline" className="border-[var(--color-border-strong)] bg-[var(--color-surface-3)] text-[0.7rem] font-medium text-[var(--color-text-secondary)]">
                        {tr("Billed\u0004tokens")}</Badge>
                    )}
                  </TableCell>
                  <TableCell
                    className="min-w-[8rem]"
                    aria-label={tr("{0}% token share", [formatFixed(share, 1)])}
                  >
                    <div className="flex items-center gap-2">
                      <div className="h-2 w-20 overflow-hidden rounded-full bg-[var(--color-surface-3)]">
                        <div
                          className="h-full rounded-full"
                          style={{
                            width: `${Math.min(100, Math.max(2, share))}%`,
                            backgroundColor: isIncluded
                              ? "var(--color-success)"
                              : "var(--usage-bar)",
                          }}
                        />
                      </div>
                      <span className="font-[family-name:var(--font-code)] text-[0.76rem] text-[var(--color-text-secondary)]">
                        {formatFixed(share, 1)}%
                      </span>
                    </div>
                  </TableCell>
                  <TableCell className="num text-right tabular-nums" title={plain.format(tok)}>
                    {fmtTokens(tok)}
                  </TableCell>
                  {bucketHasCacheData(b) ? (
                    <TableCell
                      className="num text-right tabular-nums"
                      title={tr("{0} cached / {1} uncached", [plain.format(b.cached_tokens), plain.format(b.uncached_tokens)])}
                    >
                      {`${formatFixed(b.cache_hit_rate_pct, 1)}%`}
                    </TableCell>
                  ) : (
                    <TableCell className="num text-right tabular-nums" title={cacheNotRecordedTitle(b)}>
                      <CacheNotRecorded />
                    </TableCell>
                  )}
                  <TableCell className="num text-right tabular-nums">{plain.format(b.chat_turns)}</TableCell>
                  <TableCell className="num text-right tabular-nums">{plain.format(b.task_iterations)}</TableCell>
                  <TableCell className="num text-right tabular-nums">
                    {isUnpriced ? "—" : formatCredits(b.cost_usd)}
                  </TableCell>
                  <TableCell className="num text-right tabular-nums">
                    {isUnpriced || totalSteps === 0 ? "—" : formatCredits(avgCost)}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
      <CacheNotRecordedNote buckets={buckets} />
    </div>
  );
}

type ConvSort = "cost" | "tokens" | "turns" | "friction";
type TaskSort = "cost" | "tokens" | "iterations" | "failures";

// taskOwnerName names a problem task's owner: its account's email, the
// deleted-account mark when that account was deleted, or "(unattributed)"
// for a task with no account at all (created with an API key).
function taskOwnerName(t: TaskOutlierRow): string {
  if (t.owner_deleted) return gonePrincipalLabel("account", "deleted");
  return t.owner_email || tr("(unattributed)");
}

// RecurrenceBadge is a problem task's repeat: its cron, and the zone the cron
// fires in when it fires at a set time of day, by the rule every schedule
// follows (shared/lib/cadenceZone.ts): "0 9 * * 1-5 · Europe/Prague". It
// wraps only where its cell does (globals.css .outlier-task-recurrence): in
// the pinned column past its width cap, after the dot or a slash of the zone,
// never inside the cron, so it stays in its column (ZoneName's pieces keep to
// one line where the cell does not wrap).
function RecurrenceBadge({ recurrence, timezone }: { recurrence: string; timezone?: string }) {
  const { cron, timezone: zoneOf } = cronInZone(recurrence, timezone);
  const zone = cadenceZone(cron, zoneOf);
  return (
    <Badge
      variant="outline"
      data-testid="outlier-task-recurrence"
      className="outlier-task-recurrence ml-2 rounded-[0.625rem] border-[var(--color-border-strong)] bg-[var(--color-surface-3)] text-[0.68rem] font-medium text-[var(--color-text-secondary)]"
    >
      <span>
        <span className="whitespace-nowrap">{cron}</span>
        {zone ? (
          <>
            {"\u00a0· "}
            <ZoneName zone={zone} />
          </>
        ) : null}
      </span>
    </Badge>
  );
}

function OutliersAndFrictionTab() {
  const [convSort, setConvSort] = usePageMemory<ConvSort>("outliers.convSort", "cost");
  const [taskSort, setTaskSort] = usePageMemory<TaskSort>("outliers.taskSort", "cost");

  const {
    data: adminStats,
    loading: statsLoading,
    error: statsError,
  } = useCancellableFetch(
    useCallback(async (signal: AbortSignal): Promise<AdminStatsResponse> => {
      const res = await fetch("/api/admin/stats", {
        credentials: "same-origin",
        signal,
      });
      if (!res.ok) {
        throw new Error(tr("HTTP {0}", [res.status]));
      }
      return (await res.json()) as AdminStatsResponse;
    }, []),
    [],
  );

  const sortedConversations = useMemo(() => {
    const list = [...(adminStats?.top_conversations ?? [])];
    list.sort((a, b) => {
      if (convSort === "tokens") {
        return (
          b.prompt_tokens +
          b.completion_tokens -
          (a.prompt_tokens + a.completion_tokens)
        );
      }
      if (convSort === "turns") {
        return b.turns - a.turns;
      }
      if (convSort === "friction") {
        const fa =
          a.frustrated_messages + a.struggle_signals + a.advanced_switches;
        const fb =
          b.frustrated_messages + b.struggle_signals + b.advanced_switches;
        if (fb !== fa) return fb - fa;
        return b.turns - a.turns;
      }
      if (b.cost_usd !== a.cost_usd) return b.cost_usd - a.cost_usd;
      return (
        b.prompt_tokens +
        b.completion_tokens -
        (a.prompt_tokens + a.completion_tokens)
      );
    });
    return list.slice(0, 20);
  }, [adminStats, convSort]);

  const sortedTasks = useMemo(() => {
    const list = [...(adminStats?.top_tasks ?? [])];
    const isFailed = (t: TaskOutlierRow) =>
      t.status === "error" ||
      t.status === "dead_lettered" ||
      !!t.error_message;
    list.sort((a, b) => {
      const ta = a.prompt_tokens + a.completion_tokens;
      const tb = b.prompt_tokens + b.completion_tokens;
      if (taskSort === "tokens") {
        if (tb !== ta) return tb - ta;
        return b.cost_usd - a.cost_usd;
      }
      if (taskSort === "iterations") {
        if (b.iterations !== a.iterations) return b.iterations - a.iterations;
        return tb - ta;
      }
      if (taskSort === "failures") {
        const fa = isFailed(a) ? 1 : 0;
        const fb = isFailed(b) ? 1 : 0;
        if (fb !== fa) return fb - fa;
        return b.cost_usd - a.cost_usd;
      }
      if (b.cost_usd !== a.cost_usd) {
        return b.cost_usd - a.cost_usd;
      }
      return tb - ta;
    });
    return list.slice(0, 20);
  }, [adminStats, taskSort]);

  const userSignals = useMemo(() => {
    const list = [...(adminStats?.users ?? [])];
    list.sort((a, b) => {
      const fa =
        a.frustrated_messages + a.struggle_signals + a.advanced_switches;
      const fb =
        b.frustrated_messages + b.struggle_signals + b.advanced_switches;
      if (fb !== fa) return fb - fa;
      return b.total_turns - a.total_turns;
    });
    return list;
  }, [adminStats]);

  return (
    <div className="space-y-6" data-testid="analytics-outliers">
      {/* Glossary / Signal Definitions */}
      <Card
        className="gap-0 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface-1)] p-4 shadow-[var(--shadow-sm)]"
        data-testid="friction-signals-explainer"
      >
        <h2 className="font-heading text-[0.95rem] font-bold text-[var(--color-text-primary)]">
          {tr("How Friction & Escalation Signals Work")}</h2>
        <div className="mt-2.5 grid grid-cols-1 gap-3 text-[0.78rem] leading-relaxed text-[var(--color-text-secondary)] sm:grid-cols-2">
          <div className="rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3">
            <div className="font-semibold text-[var(--color-text-primary)]">
              {tr("Frustrated (Frustrated Messages)")}</div>
            <p className="mt-0.5">
        {rich("User replies that push back on or correct the assistant (for example, {0}, {1}, {2}, or repeated corrections).", <em>{tr("“that's wrong”")}</em>, <em>{tr("“stop”")}</em>, <em>{tr("“you didn't follow instructions”")}</em>)}
      </p>
          </div>
          <div className="rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3">
            <div className="font-semibold text-[var(--color-text-primary)]">
              {tr("Struggles (Assistant Struggle Signals)")}</div>
            <p className="mt-0.5">
              {tr("Automated detections where the assistant ran into trouble during a turn — repeated tool failures, loop-guard blocks, context compaction, or turns requiring 25+ tool calls.")}</p>
          </div>
          <div className="rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3">
            <div className="font-semibold text-[var(--color-text-primary)]">
              {tr("Model Upgrades (Switched up / Model Escalations)")}</div>
            <p className="mt-0.5">
              {tr("Times a user accepted the in-chat prompt to switch mid-conversation from a lower-cost or non-fallback model up to the stronger frontier fallback model to finish a harder task.")}</p>
          </div>
          <div className="rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-3">
            <div className="font-semibold text-[var(--color-text-primary)]">
              {tr("Friction Score & Deleted Chats Scope")}</div>
            <p className="mt-0.5">
        {rich("{0} is the combined count of {1}. {2} and {3} below count {4} chats, whereas {5} and {6} retain completed turn metrics from deleted chats.", <strong>{tr("Friction")}</strong>, <strong>{tr("Frustrated + Struggles + Model Upgrades")}</strong>, <strong>{tr("Top Conversations")}</strong>, <strong>{tr("User Escalation Signals")}</strong>, <strong>{tr("live (non-deleted)")}</strong>, <strong>{tr("Chat Spend / Turns")}</strong>, <strong>{tr("Models & Cost")}</strong>)}
      </p>
          </div>
        </div>
      </Card>

      {/* Section 1: Top Conversations & Patrols */}
      <div className="section" role="region" aria-labelledby="outlierConvsHeading">
        <div className="section-header">
          <div>
            <h2 id="outlierConvsHeading">
              {tr("Top High-Spend, High-Token & High-Friction Chats")}
            </h2>
            <p className="mt-0.5 text-[0.82rem] text-[var(--color-text-secondary)]">
              {tr("Spot long-running patrol threads, heavy context growth, and conversations that triggered model escalations.")}
            </p>
          </div>
          <div className="usage-controls">
            <label htmlFor="convSortSelect">{tr("Rank by")}</label>
            <NativeSelect
              id="convSortSelect"
              className="w-auto"
              aria-label={tr("Rank outlier conversations by")}
              value={convSort}
              onChange={(e) => setConvSort(e.target.value as ConvSort)}
            >
              <NativeSelectOption value="cost">{tr("Cost (credits)")}</NativeSelectOption>
              <NativeSelectOption value="tokens">{tr("Total Tokens")}</NativeSelectOption>
              <NativeSelectOption value="turns">{tr("Turn Count")}</NativeSelectOption>
              <NativeSelectOption value="friction">{tr("Friction Signals")}</NativeSelectOption>
            </NativeSelect>
          </div>
        </div>

        {statsError ? (
          <div className="table-error" role="alert">
        {rich("Could not load conversation outliers: {0}", statsError)}
      </div>
        ) : statsLoading && !adminStats ? (
          <div className="empty-state">
            <p>{tr("Loading conversation outliers…")}</p>
          </div>
        ) : sortedConversations.length === 0 ? (
          <div className="empty-state" data-testid="outliers-conversations-empty">
            <p>{tr("No conversations recorded yet.")}</p>
          </div>
        ) : (
          <Table
            className="tasks-table usage-table"
            containerClassName="table-wrapper overflow-x-auto [-webkit-overflow-scrolling:touch]"
            data-testid="outliers-conversations-table"
            pinnedColumn
            scrollLabel={tr("{0}, scrolls sideways", [tr("Top High-Spend, High-Token & High-Friction Chats")])}
          >
            <TableHeader>
              <TableRow>
                <TableHead pinned>{tr("Conversation")}</TableHead>
                <TableHead>{tr("User")}</TableHead>
                <TableHead>{tr("Model")}</TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Turns")}
                </TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Tokens")}
                </TableHead>
                <TableHead
                  className="num text-right tabular-nums"
                  title={tr("Share of prompt tokens served from the provider prompt cache")}
                >
                  {tr("Cache Hit %")}</TableHead>
                <TableHead
                  className="num text-right tabular-nums"
                  title={tr("Combined count of frustrated user messages, assistant struggle signals, and mid-chat model upgrades")}
                >
                  {tr("Friction")}</TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Spend")}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {sortedConversations.map((c) => {
                const totalTok = c.prompt_tokens + c.completion_tokens;
                const hitRate =
                  c.prompt_tokens > 0
                    ? (c.cached_tokens / c.prompt_tokens) * 100
                    : 0;
                const isPatrol = /^patrol\b/i.test(c.title.trim());
                return (
                  <TableRow
                    key={c.conversation_id}
                    data-testid="outliers-conversation-row"
                  >
                    <TableCell pinned>
                      <Link
                        href={`/chat?c=${encodeURIComponent(c.conversation_id)}`}
                        className="font-medium text-[var(--color-accent)] hover:underline"
                      >
                        {c.title || tr("Chat {0}", [c.conversation_id.slice(0, 8)])}
                      </Link>
                      {isPatrol ? (
                        <Badge
                          variant="outline"
                          className="ml-2 border-[var(--color-border-strong)] bg-[var(--color-surface-3)] text-[0.68rem] font-medium text-[var(--color-text-secondary)]"
                          title={tr("Automated recurring patrol conversation")}
                        >
                          {tr("Patrol")}
                        </Badge>
                      ) : null}
                    </TableCell>
                    <TableCell className="font-[family-name:var(--font-code)] text-[0.78rem]">
                      {c.user_email || tr("(unattributed)")}
                    </TableCell>
                    <TableCell className="font-[family-name:var(--font-code)] text-[0.76rem] text-[var(--color-text-secondary)]">
                      {c.model || tr("(default model)")}
                    </TableCell>
                    <TableCell className="num text-right tabular-nums">{plain.format(c.turns)}</TableCell>
                    <TableCell className="num text-right tabular-nums" title={plain.format(totalTok)}>
                      {fmtTokens(totalTok)}
                    </TableCell>
                    <TableCell className="num text-right tabular-nums">
                      {c.prompt_tokens > 0 ? `${formatFixed(hitRate, 0)}%` : "—"}
                    </TableCell>
                    <TableCell
                      className="num text-right text-[0.75rem] tabular-nums"
                      title={signalsText(c.frustrated_messages, c.struggle_signals, c.advanced_switches, true)}
                    >
                      {c.frustrated_messages +
                        c.struggle_signals +
                        c.advanced_switches >
                      0
                        ? signalsText(c.frustrated_messages, c.struggle_signals, c.advanced_switches, false)
                        : "—"}
                    </TableCell>
                    <TableCell className="num text-right tabular-nums">{formatCredits(c.cost_usd)}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </div>

      {/* Section 2: Top Heavy / Failing Background Tasks */}
      <div className="section" role="region" aria-labelledby="outlierTasksHeading">
        <div className="section-header">
          <div>
            <h2 id="outlierTasksHeading">
              {tr("Top Heavy, High-Iteration & Failing Background Tasks")}
            </h2>
            <p className="mt-0.5 text-[0.82rem] text-[var(--color-text-secondary)]">
              {tr("Identify scheduled or ad-hoc runs with high token consumption, long tool-call loops, or terminal errors.")}
            </p>
          </div>
          <div className="usage-controls">
            <label htmlFor="taskSortSelect">{tr("Rank by")}</label>
            <NativeSelect
              id="taskSortSelect"
              className="w-auto"
              aria-label={tr("Rank background tasks by")}
              value={taskSort}
              onChange={(e) => setTaskSort(e.target.value as TaskSort)}
            >
              <NativeSelectOption value="cost">{tr("Cost (credits)")}</NativeSelectOption>
              <NativeSelectOption value="tokens">{tr("Total Tokens")}</NativeSelectOption>
              <NativeSelectOption value="iterations">{tr("Iterations Used")}</NativeSelectOption>
              <NativeSelectOption value="failures">{tr("Failures & Dead Letters")}</NativeSelectOption>
            </NativeSelect>
          </div>
        </div>

        {statsError ? (
          <div className="table-error" role="alert">
        {rich("Could not load background tasks: {0}", statsError)}
      </div>
        ) : statsLoading && !adminStats ? (
          <div className="empty-state">
            <p>{tr("Loading background task outliers…")}</p>
          </div>
        ) : sortedTasks.length === 0 ? (
          <div className="empty-state" data-testid="outliers-tasks-empty">
            <p>{tr("No background tasks recorded yet.")}</p>
          </div>
        ) : (
          <Table
            className="tasks-table usage-table"
            containerClassName="table-wrapper overflow-x-auto [-webkit-overflow-scrolling:touch]"
            data-testid="outliers-tasks-table"
            pinnedColumn
            scrollLabel={tr("{0}, scrolls sideways", [tr("Top Heavy, High-Iteration & Failing Background Tasks")])}
          >
            <TableHeader>
              <TableRow>
                <TableHead pinned>{tr("Task")}</TableHead>
                <TableHead>{tr("Owner")}</TableHead>
                <TableHead>{tr("Status")}</TableHead>
                <TableHead>{tr("Model")}</TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Iterations")}
                </TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Tokens")}
                </TableHead>
                <TableHead className="num text-right tabular-nums">
                  {tr("Spend")}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {sortedTasks.map((t) => {
                const tok = t.prompt_tokens + t.completion_tokens;
                const label =
                  t.title.trim() || tr("Task {0}", [t.task_id.slice(0, 8)]);
                return (
                  <TableRow key={t.task_id} data-testid="outliers-task-row">
                    <TableCell pinned>
                      <Link
                        href={`/orchestrator?task=${encodeURIComponent(t.task_id)}`}
                        className="font-medium text-[var(--color-accent)] hover:underline"
                      >
                        {label}
                      </Link>
                      {t.recurrence ? <RecurrenceBadge recurrence={t.recurrence} timezone={t.timezone} /> : null}
                    </TableCell>
                    <TableCell className="font-[family-name:var(--font-code)] text-[0.78rem]">
                      {taskOwnerName(t)}
                    </TableCell>
                    <TableCell>
                      <span
                        className="font-[family-name:var(--font-code)] text-[0.76rem]"
                        title={t.error_message || undefined}
                      >
                        {runStateLabel(t.status, "task")}
                      </span>
                    </TableCell>
                    <TableCell className="font-[family-name:var(--font-code)] text-[0.76rem] text-[var(--color-text-secondary)]">
                      {t.model || tr("(default)")}
                    </TableCell>
                    <TableCell className="num text-right tabular-nums">{plain.format(t.iterations)}</TableCell>
                    <TableCell className="num text-right tabular-nums" title={plain.format(tok)}>
                      {fmtTokens(tok)}
                    </TableCell>
                    <TableCell className="num text-right tabular-nums">{formatCredits(t.cost_usd)}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </div>

      {/* Section 3: User Struggle, Frustration & Model-Switch Signals */}
      <div
        className="section"
        role="region"
        aria-labelledby="userSignalsHeading"
      >
        <div className="section-header">
          <div>
            <h2 id="userSignalsHeading">
              {tr("User Struggle, Frustration & Model-Switch Signals")}
            </h2>
            <p className="mt-0.5 text-[0.82rem] text-[var(--color-text-secondary)]">
              {tr("Per-user totals across all completed turns: user messages expressing frustration or correction, turns where the assistant hit tool/loop trouble, and mid-chat upgrades to the stronger frontier model.")}
            </p>
          </div>
        </div>

        {userSignals.length === 0 ? (
          <div className="empty-state" data-testid="outliers-user-signals-empty">
            <p>{tr("No user activity signals recorded yet.")}</p>
          </div>
        ) : (
          <Table
            className="tasks-table usage-table"
            containerClassName="table-wrapper overflow-x-auto [-webkit-overflow-scrolling:touch]"
            data-testid="outliers-user-signals-table"
            pinnedColumn
            scrollLabel={tr("{0}, scrolls sideways", [tr("User Struggle, Frustration & Model-Switch Signals")])}
          >
            <TableHeader>
              <TableRow>
                <TableHead pinned>{tr("User")}</TableHead>
                <TableHead
                  className="num text-right tabular-nums"
                  title={tr("User replies expressing frustration, correction, or pushback")}
                >
                  {tr("Frustrated")}
                </TableHead>
                <TableHead
                  className="num text-right tabular-nums"
                  title={tr("Turns where the assistant hit repeated tool errors, loop guards, iteration caps, or timeouts")}
                >
                  {tr("Struggles")}
                </TableHead>
                <TableHead
                  className="num text-right tabular-nums"
                  title={tr("Times the user accepted the in-chat prompt to switch up to the stronger frontier model")}
                >
                  {tr("Switched up")}
                </TableHead>
                <TableHead className="num text-right tabular-nums" title={tr("Live (non-deleted) conversations owned by this user")}>
                  {tr("Chats")}
                </TableHead>
                <TableHead className="num text-right tabular-nums" title={tr("All completed chat turns (including deleted conversations)")}>
                  {tr("Turns")}
                </TableHead>
                <TableHead className="num text-right tabular-nums" title={tr("Share of prompt tokens served from the provider prompt cache")}>
                  {tr("Cache Hit %")}</TableHead>
                <TableHead className="num text-right tabular-nums" title={tr("Total chat spend across all completed turns")}>
                  {tr("Chat Spend")}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {userSignals.map((u) => (
                <TableRow key={u.email} data-testid="outliers-user-signal-row">
                  <TableCell pinned className="font-[family-name:var(--font-code)] text-[0.8rem]">
                    {u.email}
                  </TableCell>
                  <TableCell className="num text-right tabular-nums">{u.frustrated_messages}</TableCell>
                  <TableCell className="num text-right tabular-nums">{u.struggle_signals}</TableCell>
                  <TableCell className="num text-right tabular-nums">{u.advanced_switches}</TableCell>
                  <TableCell className="num text-right tabular-nums">{u.conversation_count}</TableCell>
                  <TableCell className="num text-right tabular-nums">{plain.format(u.total_turns)}</TableCell>
                  <TableCell className="num text-right tabular-nums">
                    {u.total_prompt_tokens > 0
                      ? `${formatFixed(u.cache_hit_rate_pct, 0)}%`
                      : "—"}
                  </TableCell>
                  <TableCell className="num text-right tabular-nums">{formatCredits(u.total_cost_usd)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
    </div>
  );
}

function AnalyticsInner() {
  const session = useOrchestratorSession();
  const railCollapse = useRailCollapse();
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [tab, setTab] = useState<AnalyticsTab>(initialAnalyticsTab);

  const switchTab = (next: AnalyticsTab) => {
    setTab(next);
    if (typeof window !== "undefined") {
      const url = new URL(window.location.href);
      if (next === "models") url.searchParams.delete("tab");
      else url.searchParams.set("tab", next);
      window.history.replaceState(window.history.state, "", url);
    }
  };

  const isAdmin = session.role === "admin";

  return (
    <div className="grid h-[100dvh] grid-cols-[minmax(0,1fr)] overflow-hidden text-[var(--color-text-primary)] sm:grid-cols-[auto_minmax(0,1fr)]">
      <AppSidebar
        activeView="analytics"
        sidebarOpen={sidebarOpen}
        setSidebarOpen={setSidebarOpen}
        collapse={railCollapse}
        onSignOut={() => void signOutAfter(session.logout())}
      />

      <main className="flex min-h-0 flex-col overflow-hidden">
        <PageTopBar title={tr("Analytics")} onMenu={() => setSidebarOpen(true)} />

        <div className="min-h-0 flex-1 overflow-y-auto [scrollbar-gutter:stable]">
          <div className="container">
            <div
              className="dashboard-content visible"
              data-testid="analytics-dashboard"
            >
              {!session.ready ? (
                <div className="empty-state">
                  <p>{tr("Loading analytics…")}</p>
                </div>
              ) : session.unreachable ? (
                // The session probe failed without an auth verdict (5xx or
                // network): the role is unknown, not "not an admin". Saying
                // "Admin access required" here told an administrator they had
                // lost access when the server was only restarting. Same card
                // as Background tasks shows in this state.
                <Card
                  className="section gap-0"
                  role="region"
                  aria-label={tr("Server unreachable")}
                  data-testid="analytics-unreachable"
                >
                  <h2>{tr("Can't reach the server")}</h2>
                  <p className="mt-2 text-[0.88rem] text-[var(--color-text-secondary)]">
                    {tr("The background-tasks server didn't answer — it may be restarting. Your sign-in state is untouched; try again in a moment.")}
                  </p>
                  <div className="mt-4">
                    <Button
                      type="button"
                      className="btn btn-primary"
                      onClick={() => window.location.reload()}
                    >
                      {tr("Retry")}
                    </Button>
                  </div>
                </Card>
              ) : !session.signedIn || !isAdmin ? (
                <Card
                  className="section gap-0"
                  role="region"
                  aria-label={tr("Admin access required")}
                  data-testid="analytics-admin-required"
                >
                  <h2>{tr("Admin access required")}</h2>
                  <p className="mt-2 text-[0.88rem] text-[var(--color-text-secondary)]">
                    {tr("Workspace usage, model mix, and adoption analytics are visible to workspace administrators.")}
                  </p>
                  <div className="mt-4">
                    <Button asChild variant="outline" className="btn">
                      <Link href="/chat">
                        {tr("Back to chat")}
                      </Link>
                    </Button>
                  </div>
                </Card>
              ) : (
                <>
                  <MonthlyAllowanceBanner />

                  <Tabs
                    value={tab}
                    onValueChange={(v) => switchTab(v as AnalyticsTab)}
                    className="gap-0"
                  >
                    <TabsList
                      variant="line"
                      className="dashboard-tabs w-full flex-wrap justify-start overflow-x-auto [-webkit-overflow-scrolling:touch]"
                      aria-label={tr("Analytics view")}
                    >
                      <TabsTrigger
                        value="models"
                        className={`tab-btn${tab === "models" ? " tab-btn-active" : ""}`}
                      >
                        {tr("Models & Cost")}
                      </TabsTrigger>
                      <TabsTrigger
                        value="outliers"
                        className={`tab-btn${tab === "outliers" ? " tab-btn-active" : ""}`}
                      >
                        {tr("Problem Chats & Friction")}
                      </TabsTrigger>
                      <TabsTrigger
                        value="usage"
                        className={`tab-btn${tab === "usage" ? " tab-btn-active" : ""}`}
                      >
                        {tr("Spend & Budgets")}
                      </TabsTrigger>
                      <TabsTrigger
                        value="adoption"
                        className={`tab-btn${tab === "adoption" ? " tab-btn-active" : ""}`}
                      >
                        {tr("Team Adoption")}
                      </TabsTrigger>
                      <TabsTrigger
                        value="server"
                        className={`tab-btn${tab === "server" ? " tab-btn-active" : ""}`}
                      >
                        {tr("Server & Live Agents")}
                      </TabsTrigger>
                    </TabsList>

                    <div className="dashboard-tab-panel">
                      <TabsContent value="outliers">
                        <OutliersAndFrictionTab />
                      </TabsContent>
                      <TabsContent value="usage">
                        <UsagePanel />
                      </TabsContent>
                      <TabsContent value="adoption">
                        <AdoptionPanel />
                      </TabsContent>
                      <TabsContent value="server">
                        <div className="section" data-testid="analytics-server-tab">
                          <div className="section-header mb-4">
                            <div>
                              <h2 id="serverAgentsHeading">
                                {tr("Server Resources & Live Agent Concurrency")}
                              </h2>
                              <p className="mt-0.5 text-[0.82rem] text-[var(--color-text-secondary)]">
                                {tr("Real-time bot execution counts, tool & LLM activity, warm sandboxes, host CPU/memory/disk, and read-only storage overview.")}
                              </p>
                            </div>
                          </div>
                          <ServerStatsView allowCleanup={false} />
                        </div>
                      </TabsContent>
                      <TabsContent value="models">
                        <ModelUsageTab />
                      </TabsContent>
                    </div>
                  </Tabs>
                </>
              )}
            </div>
          </div>
        </div>
      </main>
    </div>
  );
}

// Only the open tab's panel is mounted (switching tabs unmounts the others,
// so a hidden tab never fetches or polls). What a person picked on a tab —
// its range, grouping, sort or an unsaved budget — lives in this page's
// memory instead (usePageMemory), so it is still there when they come back
// to the tab; a reload or leaving Analytics starts from the defaults again.
export function AnalyticsPage() {
  return (
    <ToastProvider>
      <PageMemoryProvider>
        <AnalyticsInner />
      </PageMemoryProvider>
    </ToastProvider>
  );
}

export default AnalyticsPage;
