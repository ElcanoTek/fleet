import { CreditsValue } from "@/app/shared/ui/CreditsValue";
import { formatCreditAmount, formatCredits } from "@/app/shared/lib/credits";
import {
  budgetScopeLabel,
  budgetStateLabel,
  budgetWindowLabel,
  usageSourceLabel,
  type BudgetState,
} from "@/app/lib/i18n/ownedLabels";
import { localizeServerMessage } from "@/app/lib/i18n/errors";
import { formatDate, formatFixed, tCount, formatNumber } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { getLanguage } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import { useCallback, useMemo, useState } from "react";
import {
  orchestratorApi,
  type BudgetCreate,
  type BudgetStatus,
  type UsageBucket,
  type UsageGroupBy,
  type UsageReport,
} from "@/app/shared/lib/orchestratorApi";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { usePageMemory, useReadAfterWrite } from "@/app/shared/hooks/usePageMemory";
import {
  CacheNotRecorded,
  CacheNotRecordedNote,
  bucketChatPromptTokens,
  bucketHasCacheData,
  cacheNotRecordedHint,
  cacheNotRecordedTitle,
} from "./usageCache";
import { principalName } from "./principalName";
import { downloadFile } from "@/app/shared/lib/downloadFile";
import { formatSlotDate, gridLabelGutter } from "./chartAxis";
import { TimeColumns, type SlotDetails } from "./TimeColumns";
import { usageTimeAxis, type UsageAxisSlot } from "./usageTimeAxis";
import { UsageBars } from "./UsageBars";
import {
  bucketCacheHitPct,
  bucketDisplayName,
  fmtMeasure,
  measureOf,
  type PreviousUsage,
  type UsageMeasure,
} from "./usageBars";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { ConfirmDialog } from "@/app/shared/ui/ConfirmDialog";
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

// UsagePanel — the Operations Center Usage tab (#601 part 1): cost/token
// roll-ups over the persisted metering (task iterations + chat turns), grouped
// by principal, API key, project, model, or day/week time bucket. Driven by
// GET /admin/usage (admin-only).
//
// Dataviz notes: this is a single-measure magnitude chart, so it uses ONE hue
// (--usage-bar, validated per theme for ≥3:1 contrast, in-band lightness and
// the chroma floor) — never a categorical palette. Bars are thin with a 4px
// rounded data-end (square at the baseline), values are direct-labeled at bar
// tips for entity groupings, and the full table view below the chart carries
// every value, so the chart never gates the data. While a refetch is in
// flight the previous render is held at reduced opacity (no skeleton flash).
//
// Honest scope (#289): dollar totals depend on pricing config — native-provider
// runs accrue $0 unless a pricing override is set — so the panel always shows
// token totals alongside dollars and surfaces the server's note (translated
// when this UI knows its English, localizeServerMessage).

const RANGE_OPTIONS = [7, 30, 90] as const;

const GROUP_OPTIONS: { value: UsageGroupBy; label: string }[] = [
  { value: "user", label: tr("User") },
  { value: "key", label: tr("API key") },
  { value: "project", label: tr("Project") },
  { value: "model", label: tr("Model") },
  { value: "day", label: tr("Day") },
  { value: "week", label: tr("Week") },
];

type BudgetStops = BudgetStatus["stops"];

const compact = new Intl.NumberFormat(getLanguage(), { notation: "compact", maximumFractionDigits: 1 });
const plain = new Intl.NumberFormat(getLanguage());

export function UsagePanel() {
  // The filters outlive a switch to another Analytics tab (usePageMemory);
  // the download error below does not.
  const [rangeDays, setRangeDays] = usePageMemory<number>("usage.rangeDays", 30);
  // A failed CSV download is shown in place (the button used to navigate).
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const [groupBy, setGroupBy] = usePageMemory<UsageGroupBy>("usage.groupBy", "user");
  const [measure, setMeasure] = usePageMemory<UsageMeasure>("usage.measure", "cost");

  const {
    data: report,
    loading,
    error,
  } = useCancellableFetch(
    // `from` is computed inside the fetcher (an effect-driven callback, where
    // reading the clock is fine) rather than in render, keeping render pure.
    useCallback((signal: AbortSignal) => {
      const from = new Date(Date.now() - rangeDays * 24 * 60 * 60 * 1000)
        .toISOString()
        .slice(0, 10);
      return orchestratorApi.usage({ groupBy, from }, signal);
    }, [groupBy, rangeDays]),
    [groupBy, rangeDays],
  );
  const previous = usePreviousPeriod(report);

  return (
    <div className="section" role="region" aria-labelledby="usageHeading">
      <div className="section-header">
        <h2 id="usageHeading">{tr("Usage & Spend")}</h2>
        {/* One filter row scoping everything below; date range first. */}
        <div className="usage-controls">
          <label htmlFor="usageRange">{tr("Range")}</label>
          <NativeSelect
            id="usageRange"
            className="w-auto"
            aria-label={tr("Usage window in days")}
            value={rangeDays}
            onChange={(e) => setRangeDays(Number.parseInt(e.target.value, 10))}
          >
            {RANGE_OPTIONS.map((d) => (
              <NativeSelectOption key={d} value={d}>
                {/* never-one: RANGE_OPTIONS are 7, 30 and 90 days. */}
                {tr("Last {0} days", [d])}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          <label htmlFor="usageGroupBy">{tr("Group by")}</label>
          <NativeSelect
            id="usageGroupBy"
            className="w-auto"
            aria-label={tr("Usage grouping dimension")}
            value={groupBy}
            onChange={(e) => setGroupBy(e.target.value as UsageGroupBy)}
          >
            {GROUP_OPTIONS.map((o) => (
              <NativeSelectOption key={o.value} value={o.value}>
                {o.label}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          <label htmlFor="usageMeasure">{tr("Measure")}</label>
          <NativeSelect
            id="usageMeasure"
            className="w-auto"
            aria-label={tr("Chart measure")}
            value={measure}
            onChange={(e) => setMeasure(e.target.value as UsageMeasure)}
          >
            <NativeSelectOption value="cost">{tr("Cost (credits)")}</NativeSelectOption>
            <NativeSelectOption value="tokens">{tr("Tokens")}</NativeSelectOption>
            <NativeSelectOption value="cache">{tr("Cache hit %")}</NativeSelectOption>
          </NativeSelect>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="btn"
            aria-label={tr("Download the current usage report as CSV")}
            data-testid="usage-download-csv"
            onClick={() => {
              // Clock read + navigation in the click handler (not render) so the
              // component body stays pure; matches the fetcher's `from` window.
              const from = new Date(Date.now() - rangeDays * 24 * 60 * 60 * 1000)
                .toISOString()
                .slice(0, 10);
              const qs = new URLSearchParams({ format: "csv", group_by: groupBy, from });
              // Fetch-then-save (downloadFile) instead of navigating: a 401/500
              // used to replace the dashboard with the server's error body.
              void downloadFile(`/api/orchestrator/admin/usage?${qs.toString()}`, `usage-${groupBy}-${from}.csv`).catch(
                (err: unknown) => setDownloadError(errorMessage(err, tr("download failed"))),
              );
            }}
          >
            {tr("Download CSV")}
          </Button>
        </div>
      </div>

      {downloadError ? (
        <div className="table-error" role="alert" data-testid="usage-download-error">
        {rich("Couldn't download the CSV: {0}", downloadError)}
      </div>
      ) : null}
      {error ? (
        <div className="table-error">
        {rich("Failed to load usage report: {0}", error)}
      </div>
      ) : !report && loading ? (
        <div className="loading">
          <p>{tr("Loading usage report…")}</p>
        </div>
      ) : !report ? null : (
        <div className={loading ? "usage-refetching" : undefined}>
          <UsageTotals report={report} />
          <p className="usage-note" data-testid="usage-note">
            {localizeServerMessage(report.note)}
          </p>
          {report.buckets.length === 0 ? (
            <div className="table-empty">{tr("No recorded usage in this window.")}</div>
          ) : (
            <>
              <UsageChart report={report} measure={measure} previous={previous} />
              <UsageTable report={report} />
              <CacheNotRecordedNote buckets={report.buckets} />
            </>
          )}
          <p className="refresh-note">
        {rich("{0} → {1} · sources: {2} · {3}", new Date(report.from).toISOString().slice(0, 10), new Date(report.to).toISOString().slice(0, 10), report.sources.map(usageSourceLabel).join(" + "), tCount(report.buckets.length, "{0} bucket", "{0} buckets", [formatNumber(report.buckets.length)]))}
      </p>
        </div>
      )}
      <BudgetsSection />
    </div>
  );
}

// previousWindow is the period of the same length just before the report's,
// for its bars' change figures (UsageBars), or null for a day/week report or
// one with no rows to compare.
function previousWindow(report: UsageReport | null): { groupBy: UsageGroupBy; from: string; to: string } | null {
  if (!report || report.group_by === "day" || report.group_by === "week" || report.buckets.length === 0) return null;
  const from = Date.parse(report.from);
  const to = Date.parse(report.to);
  if (!Number.isFinite(from) || !(to > from)) return null;
  return { groupBy: report.group_by, from: new Date(from - (to - from)).toISOString(), to: new Date(from).toISOString() };
}

// A previous-period answer, tagged with the window it was asked for, so an
// answer (or a failure) for an older window never shows for a newer one.
type PreviousAnswer = { key: string; report: UsageReport } | { key: string; failed: true };

// usePreviousPeriod asks for the previous period's report, grouped the same
// way, once the report is in: the change figures in the bars' details are
// worked out here in the browser, matched on the bucket key. null for a
// report whose chart has no bars. Until the answer for this window is in,
// it is "loading"; a report for another window than the one asked for
// cannot be compared, so it reads as failed.
function usePreviousPeriod(report: UsageReport | null): PreviousUsage | null {
  const wanted = previousWindow(report);
  const key = wanted ? `${wanted.groupBy}|${wanted.from}|${wanted.to}` : "";
  const { data } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal): Promise<PreviousAnswer> => {
        const [groupBy, from, to] = key.split("|");
        return orchestratorApi.usage({ groupBy: groupBy as UsageGroupBy, from, to }, signal).then(
          (r) => ({ key, report: r }),
          (err: unknown) => {
            // A superseded request is the hook's to drop.
            if (signal.aborted) throw err;
            return { key, failed: true as const };
          },
        );
      },
      [key],
    ),
    [key],
    { enabled: key !== "" },
  );
  return useMemo((): PreviousUsage | null => {
    if (key === "") return null;
    if (!data || data.key !== key) return { state: "loading" };
    if ("failed" in data) return { state: "failed" };
    const [groupBy, from, to] = key.split("|");
    const r = data.report;
    if (r.group_by !== groupBy || Date.parse(r.from) !== Date.parse(from) || Date.parse(r.to) !== Date.parse(to)) {
      return { state: "failed" };
    }
    return { state: "ready", report: r };
  }, [key, data]);
}

// BudgetsSection — per-principal rolling budgets (#601 part 2) over this same
// metering, and what each one's hard limit stops (docs/BUDGETS.md). Create/delete live here (and on
// `fleet sched budget`); leftover project-scope rows still list but cannot
// be created.
function BudgetsSection() {
  const { data, error, reload } = useCancellableFetch(
    useCallback((signal: AbortSignal) => orchestratorApi.budgets(signal), []),
    [],
  );
  // An unsaved budget is kept like the report's filters, so a look at another
  // Analytics tab does not throw away what was typed; a save clears the fields
  // it sent, unless they were edited since. The saving and deleting flags are
  // kept too, so the panel never comes back offering to save a budget that is
  // still being saved, or to delete one that is still being deleted. The form
  // error starts over with the panel.
  const [scope, setScope] = usePageMemory<BudgetCreate["scope"]>("budgets.scope", "user");
  const [principal, setPrincipal] = usePageMemory<string>("budgets.principal", "");
  const [windowKind, setWindowKind] = usePageMemory<BudgetCreate["window"]>("budgets.window", "month");
  const [softUsd, setSoftUsd] = usePageMemory<string>("budgets.softUsd", "");
  const [hardUsd, setHardUsd] = usePageMemory<string>("budgets.hardUsd", "");
  const [softTokens, setSoftTokens] = usePageMemory<string>("budgets.softTokens", "");
  const [hardTokens, setHardTokens] = usePageMemory<string>("budgets.hardTokens", "");
  // "" until the person picks: the form then shows what an omitted choice
  // means, everything for a new budget and the saved one for a budget that
  // exists (budgetStops below).
  const [stops, setStops] = usePageMemory<BudgetStops | "">("budgets.stops", "");
  const [saving, setSaving] = usePageMemory<boolean>("budgets.saving", false);
  // The budget being switched to stop everything, by id ("" for none).
  const [widening, setWidening] = usePageMemory<string>("budgets.widening", "");
  // The budget being deleted, by id ("" for none).
  const [deleting, setDeleting] = usePageMemory<string>("budgets.deleting", "");
  const [formError, setFormError] = useState<string | null>(null);
  // A save or delete that lands after its panel closed still updates the
  // list: the panel open by then reads it again.
  const readAfterWrite = useReadAfterWrite("budgets.list", reload);

  const existing = data?.budgets.find(
    (b) =>
      b.scope === scope &&
      b.window === windowKind &&
      b.principal_id.toLowerCase() === principal.trim().toLowerCase(),
  );
  const budgetStops: BudgetStops = stops || existing?.stops || "everything";
  // A budget above a per-run ceiling whose "Stop everything" waits for a yes.
  const [widenAsk, setWidenAsk] = useState<BudgetStatus | null>(null);

  const submit = async () => {
    if (saving) return;
    setFormError(null);
    const body: BudgetCreate = {
      scope,
      principal_id: principal.trim(),
      window: windowKind,
    };
    const su = Number.parseFloat(softUsd);
    const hu = Number.parseFloat(hardUsd);
    const st = Number.parseInt(softTokens, 10);
    const ht = Number.parseInt(hardTokens, 10);
    if (softUsd.trim() && Number.isFinite(su)) body.soft_usd = su;
    if (hardUsd.trim() && Number.isFinite(hu)) body.hard_usd = hu;
    if (softTokens.trim() && Number.isFinite(st)) body.soft_tokens = st;
    if (hardTokens.trim() && Number.isFinite(ht)) body.hard_tokens = ht;
    // With the list unread nothing says whether this budget exists; left out,
    // the server keeps what it has.
    if (stops || data) body.stops = budgetStops;
    if (!body.principal_id) {
      setFormError(tr("Principal is required (user email or API key id)."));
      return;
    }
    if (
      body.soft_usd === undefined &&
      body.hard_usd === undefined &&
      body.soft_tokens === undefined &&
      body.hard_tokens === undefined
    ) {
      setFormError(tr("Set at least one bound (credits or tokens, soft or hard)."));
      return;
    }
    // What this save sent. The form can change while the request is out (and
    // the panel can close and open again, keeping its draft), so a field is
    // cleared afterwards only if it still holds what was sent.
    const sent = { principal, softUsd, hardUsd, softTokens, hardTokens, stops };
    const clearIfSent = (was: string) => (current: string) => (current === was ? "" : current);
    setSaving(true);
    try {
      await orchestratorApi.createBudget(body);
      setPrincipal(clearIfSent(sent.principal));
      setSoftUsd(clearIfSent(sent.softUsd));
      setHardUsd(clearIfSent(sent.hardUsd));
      setSoftTokens(clearIfSent(sent.softTokens));
      setHardTokens(clearIfSent(sent.hardTokens));
      setStops((current) => (current === sent.stops ? "" : current));
      await readAfterWrite();
    } catch (err) {
      setFormError(errorMessage(err, tr("Failed to save budget")));
    } finally {
      setSaving(false);
    }
  };

  // Saves the same budget again with only this changed.
  const stopEverything = async (b: BudgetStatus) => {
    if (widening || (b.scope !== "user" && b.scope !== "key")) return;
    setFormError(null);
    setWidening(b.id);
    try {
      await orchestratorApi.createBudget({
        scope: b.scope,
        principal_id: b.principal_id,
        window: b.window,
        soft_usd: b.soft_usd,
        hard_usd: b.hard_usd,
        soft_tokens: b.soft_tokens,
        hard_tokens: b.hard_tokens,
        stops: "everything",
      });
      await readAfterWrite();
    } catch (err) {
      setFormError(errorMessage(err, tr("Failed to save budget")));
    } finally {
      setWidening("");
    }
  };

  const remove = async (id: string) => {
    if (deleting) return;
    setFormError(null);
    setDeleting(id);
    try {
      await orchestratorApi.deleteBudget(id);
      await readAfterWrite();
    } catch (err) {
      setFormError(errorMessage(err, tr("Failed to delete budget")));
    } finally {
      setDeleting("");
    }
  };

  if (error) {
    return <div className="table-error">
        {rich("Failed to load budgets: {0}", error)}
      </div>;
  }
  const budgets = data?.budgets ?? [];
  return (
    <div data-testid="budgets-section">
      <h3 className="usage-subheading">{tr("Budgets")}</h3>
      {budgets.length === 0 ? (
        <p className="usage-note" data-testid="budgets-empty">
          {tr("No budgets yet. A budget limits what one person or API key spends per day, week or month: a soft limit sends an alert, and a hard limit stops new work until the window ends.")}
        </p>
      ) : (
        <Table
          data-testid="budgets-table"
          containerClassName="table-wrapper"
          pinnedColumn
          scrollLabel={tr("{0}, scrolls sideways", [tr("Budgets")])}
        >
          <TableHeader>
            <TableRow>
              <TableHead>{tr("Scope")}</TableHead>
              <TableHead pinned>{tr("Principal")}</TableHead>
              <TableHead>{tr("Window")}</TableHead>
              <TableHead>{tr("Status")}</TableHead>
              <TableHead>{tr("Hard limit stops")}</TableHead>
              <TableHead>{tr("Spend")}</TableHead>
              <TableHead>{tr("Soft / hard (credits)")}</TableHead>
              <TableHead>{tr("Soft / hard (tokens)")}</TableHead>
              <TableHead>{tr("Actions")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {budgets.map((b) => (
              <TableRow key={b.id} data-testid="budget-row">
                <TableCell data-testid="budget-scope">{budgetScopeLabel(b.scope)}</TableCell>
                <TableCell pinned className="prompt-cell whitespace-normal" title={b.principal_id} data-testid="budget-principal">
                  {budgetPrincipalName(b)}
                </TableCell>
                <TableCell data-testid="budget-window">{budgetWindowLabel(b.window)}</TableCell>
                <TableCell data-testid="budget-status">
                  {budgetStateLabel(budgetState(b))}
                  {b.exhausted ? <BudgetHeldWork budget={b} /> : null}
                </TableCell>
                <TableCell data-testid="budget-stops">
                  {b.hard_usd === undefined && b.hard_tokens === undefined ? (
                    "—"
                  ) : b.stops === "everything" ? (
                    tr("Everything")
                  ) : (
                    <>
                      <span className="block">{tr("New tasks only")}</span>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="btn btn-secondary mt-1"
                        data-testid="budget-stop-everything"
                        title={
                          b.scope === "key"
                            ? tr("Also stop the key's scheduled runs and triggers at this limit")
                            : tr("Also stop chat messages, patrols and scheduled runs at this limit")
                        }
                        disabled={widening !== ""}
                        onClick={() => (budgetCaps(b).length > 0 ? setWidenAsk(b) : void stopEverything(b))}
                      >
                        {widening === b.id ? tr("Saving…") : tr("Stop everything")}
                      </Button>
                    </>
                  )}
                </TableCell>
                <TableCell>
                  {formatCredits(b.spend_usd)} · {tr("{0} tok", [compact.format(b.spend_tokens)])}
                </TableCell>
                <TableCell>{budgetBound(b.soft_usd, b.hard_usd, b.effective_hard_usd, (v) => formatCreditAmount(v))}</TableCell>
                <TableCell>
                  {budgetBound(b.soft_tokens, b.hard_tokens, b.effective_hard_tokens, (v) =>
                    compact.format(v),
                  )}
                </TableCell>
                <TableCell>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="btn btn-secondary"
                    data-testid="budget-delete"
                    disabled={deleting === b.id}
                    onClick={() => void remove(b.id)}
                  >
                    {deleting === b.id ? tr("Deleting…") : tr("Delete")}
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      <form
        className="budget-form"
        data-testid="budget-create-form"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <div className="task-eyebrow">{tr("New budget")}</div>
        <div className="budget-form-grid">
          <label htmlFor="budgetScope">{tr("Scope")}</label>
          <NativeSelect
            id="budgetScope"
            aria-label={tr("Budget scope")}
            value={scope}
            onChange={(e) => setScope(e.target.value as BudgetCreate["scope"])}
          >
            <NativeSelectOption value="user">{tr("User")}</NativeSelectOption>
            <NativeSelectOption value="key">{tr("API key")}</NativeSelectOption>
          </NativeSelect>
          <label htmlFor="budgetPrincipal">{tr("Principal")}</label>
          <Input
            id="budgetPrincipal"
            type="text"
            aria-label={tr("Budget principal")}
            placeholder={scope === "user" ? "alice@example.com" : tr("key id")}
            value={principal}
            onChange={(e) => setPrincipal(e.target.value)}
          />
          <label htmlFor="budgetWindow">{tr("Window")}</label>
          <NativeSelect
            id="budgetWindow"
            aria-label={tr("Budget window")}
            value={windowKind}
            onChange={(e) => setWindowKind(e.target.value as BudgetCreate["window"])}
          >
            <NativeSelectOption value="day">{tr("Day")}</NativeSelectOption>
            <NativeSelectOption value="week">{tr("Week")}</NativeSelectOption>
            <NativeSelectOption value="month">{tr("Month")}</NativeSelectOption>
          </NativeSelect>
          <label htmlFor="budgetSoftUsd">{tr("Soft credits")}</label>
          <Input
            id="budgetSoftUsd"
            type="number"
            min={0}
            step="0.01"
            inputMode="decimal"
            aria-label={tr("Soft credit bound")}
            placeholder={tr("optional")}
            value={softUsd}
            onChange={(e) => setSoftUsd(e.target.value)}
          />
          <label htmlFor="budgetHardUsd">{tr("Hard credits")}</label>
          <div className="min-w-0">
            <Input
              id="budgetHardUsd"
              type="number"
              min={0}
              step="0.01"
              inputMode="decimal"
              aria-label={tr("Hard credit bound")}
              aria-describedby="budgetHardUsdCap"
              placeholder={tr("optional")}
              value={hardUsd}
              onChange={(e) => setHardUsd(e.target.value)}
            />
            <BudgetCapWarning
              id="budgetHardUsdCap"
              measure="credits"
              limit={hardUsd}
              cap={data?.ceilings?.max_cost_usd}
              scope={scope}
              stops={budgetStops}
            />
          </div>
          <label htmlFor="budgetSoftTokens">{tr("Soft tokens")}</label>
          <Input
            id="budgetSoftTokens"
            type="number"
            min={0}
            step={1}
            inputMode="numeric"
            aria-label={tr("Soft token bound")}
            placeholder={tr("optional")}
            value={softTokens}
            onChange={(e) => setSoftTokens(e.target.value)}
          />
          <label htmlFor="budgetHardTokens">{tr("Hard tokens")}</label>
          <div className="min-w-0">
            <Input
              id="budgetHardTokens"
              type="number"
              min={0}
              step={1}
              inputMode="numeric"
              aria-label={tr("Hard token bound")}
              aria-describedby="budgetHardTokensCap"
              placeholder={tr("optional")}
              value={hardTokens}
              onChange={(e) => setHardTokens(e.target.value)}
            />
            <BudgetCapWarning
              id="budgetHardTokensCap"
              measure="tokens"
              limit={hardTokens}
              cap={data?.ceilings?.max_total_tokens}
              scope={scope}
              stops={budgetStops}
            />
          </div>
          <label htmlFor="budgetStops">{tr("Hard limit stops")}</label>
          <NativeSelect
            id="budgetStops"
            aria-describedby="budgetStopsHint"
            value={budgetStops}
            onChange={(e) => setStops(e.target.value as BudgetStops)}
          >
            <NativeSelectOption value="everything">{tr("Everything")}</NativeSelectOption>
            <NativeSelectOption value="new_tasks">{tr("New tasks only")}</NativeSelectOption>
          </NativeSelect>
        </div>
        <p id="budgetStopsHint" className="usage-note" data-testid="budget-stops-hint">
          {stopsHint(scope, budgetStops)}
        </p>
        {formError ? (
          <div className="validation-error" role="alert" data-testid="budget-form-error">
            {formError}
          </div>
        ) : null}
        <Button type="submit" className="btn btn-primary" disabled={saving}>
          {saving ? tr("Saving…") : tr("Save budget")}
        </Button>
      </form>
      <p className="usage-note">
        {tr("A soft bound fires one alert per window; a hard bound stops new work until the window rolls over. Hard bounds never exceed the live global ceilings. Credit bounds cover only priced runs (see the note above) — zero-rated / included models (free: true or a zero pricing override) accrue 0 credits toward credit bounds while counting 100% of tokens toward token bounds.")}
      </p>
      <ConfirmDialog
        open={widenAsk !== null}
        title={tr("Stop everything")}
        message={widenAsk ? budgetCaps(widenAsk).map((c) => capSentence(c, widenAsk.scope, "everything")).join(" ") : ""}
        confirmLabel={tr("Stop everything")}
        onCancel={() => setWidenAsk(null)}
        onConfirm={() => {
          if (widenAsk) void stopEverything(widenAsk);
          setWidenAsk(null);
        }}
      />
    </div>
  );
}

// stopsHint says what a budget's hard limit stops. A key's budget never holds
// chat or patrols: those run on a person's account, not on a key.
function stopsHint(scope: BudgetStatus["scope"], stops: BudgetStops): string {
  if (stops === "everything") {
    return scope === "key"
      ? tr("At the hard limit, the key's new tasks, scheduled runs and triggers do not start until the window ends or you raise the limit. Work already running is not cut off.")
      : tr("At the hard limit, new chat messages, patrols, scheduled runs and new tasks do not start until the window ends or you raise the limit. Work already running is not cut off.");
  }
  return scope === "key"
    ? tr("At the hard limit, only the creation of new tasks is refused. The key's scheduled runs and triggers go on.")
    : tr("At the hard limit, only the creation of new tasks is refused. Chat, patrols and scheduled runs go on.");
}

type BudgetCap = { measure: "credits" | "tokens"; cap: number };

// budgetCaps: the hard limits of a saved budget that apply at a ceiling.
function budgetCaps(b: BudgetStatus): BudgetCap[] {
  const caps: BudgetCap[] = [];
  if (b.hard_usd !== undefined && b.effective_hard_usd !== undefined && b.effective_hard_usd < b.hard_usd) {
    caps.push({ measure: "credits", cap: b.effective_hard_usd });
  }
  if (b.hard_tokens !== undefined && b.effective_hard_tokens !== undefined && b.effective_hard_tokens < b.hard_tokens) {
    caps.push({ measure: "tokens", cap: b.effective_hard_tokens });
  }
  return caps;
}

// capSentence says at which number a budget above this server's per-run
// ceiling will really apply, and where that ceiling is set (docs/BUDGETS.md).
function capSentence({ measure, cap }: BudgetCap, scope: BudgetStatus["scope"], stops: BudgetStops): string {
  // never-one: the token ceiling is at least 10,000.
  const at = measure === "credits" ? formatCredits(cap) : tr("{0} tokens", [formatNumber(cap)]);
  const setting = measure === "credits" ? tr("Per-run cost ceiling") : tr("Per-run token ceiling");
  const place = tr("Settings → Admin → Features → {0}", [setting]);
  if (stops === "new_tasks") {
    return tr("This server caps every budget at {0}, so this one would refuse new tasks at {0} in each window. An administrator can raise the cap: {1}.", [at, place]);
  }
  if (scope === "key") {
    return tr("This server caps every budget at {0}, so this one would stop the key's new tasks and runs at {0} in each window. An administrator can raise the cap: {1}.", [at, place]);
  }
  return tr("This server caps every budget at {0}, so this one would stop the person's chats, patrols and runs at {0} in each window. An administrator can raise the cap: {1}.", [at, place]);
}

// BudgetCapWarning is that sentence under a limit being typed, while it is
// above the ceiling. The live region is always there, so it is read out.
function BudgetCapWarning({
  id,
  measure,
  limit,
  cap,
  scope,
  stops,
}: {
  id: string;
  measure: BudgetCap["measure"];
  limit: string;
  cap: number | undefined;
  scope: BudgetStatus["scope"];
  stops: BudgetStops;
}) {
  return (
    <div id={id} role="status" data-testid={`budget-cap-${measure}`}>
      {cap !== undefined && Number.parseFloat(limit) > cap ? (
        <p className="mb-0 mt-1 text-xs leading-[1.5] text-[var(--color-warning-text)]">
          {capSentence({ measure, cap }, scope, stops)}
        </p>
      ) : null}
    </div>
  );
}

// BudgetHeldWork says what a budget at its hard limit is stopping now, and
// until when.
function BudgetHeldWork({ budget: b }: { budget: BudgetStatus }) {
  const until = formatDate(new Date(b.window_end), { dateStyle: "medium", timeStyle: "short" });
  if (b.stops !== "everything") {
    return (
      <span className="block text-xs text-[var(--color-text-secondary)]" data-testid="budget-held">
        {tr("New tasks are refused until {0}", [until])}
      </span>
    );
  }
  const h = b.holding;
  const held = h
    ? [
        h.queued_messages > 0
          ? tCount(h.queued_messages, "{0} chat message waiting", "{0} chat messages waiting", [formatNumber(h.queued_messages)])
          : "",
        h.patrols > 0
          ? tCount(h.patrols, "{0} patrol or timer skipping its runs", "{0} patrols and timers skipping their runs", [formatNumber(h.patrols)])
          : "",
        h.scheduled_tasks > 0
          ? tCount(h.scheduled_tasks, "{0} scheduled task not starting", "{0} scheduled tasks not starting", [formatNumber(h.scheduled_tasks)])
          : "",
      ].filter(Boolean)
    : [];
  return (
    <span className="block text-xs text-[var(--color-text-secondary)]" data-testid="budget-held">
      <span className="block">{tr("No new work starts until {0}", [until])}</span>
      {held.map((line) => (
        <span key={line} className="block">
          {line}
        </span>
      ))}
    </span>
  );
}

// budgetPrincipalName names a budget's principal (#2105 QA): a key budget's
// key name beside its key_id, and a key or account nothing has now marked as
// deleted or, when nothing says it was, as missing. A live account's
// principal is its email, shown as is.
function budgetPrincipalName(b: BudgetStatus): string {
  if (b.scope === "key") return principalName(b.principal_id, "key", b.principal_label, b);
  if (b.scope === "user") return principalName(b.principal_id, "account", b.principal_label, b);
  return b.principal_id;
}

// budgetBound renders "soft / hard" with unset bounds as an em dash, and shows
// the effective (globally-clamped) hard value when it differs from the row's.
function budgetBound(
  soft: number | undefined,
  hard: number | undefined,
  effectiveHard: number | undefined,
  fmt: (v: number) => string,
): string {
  const softStr = soft === undefined ? "—" : fmt(soft);
  let hardStr = hard === undefined ? "—" : fmt(hard);
  if (hard !== undefined && effectiveHard !== undefined && effectiveHard < hard) {
    hardStr = tr("{0} (clamped from {1})", [fmt(effectiveHard), fmt(hard)]);
  }
  return `${softStr} / ${hardStr}`;
}

// budgetState summarizes where the window stands: exhausted (a hard bound
// reached), alerted (this window's soft alert fired), or ok. The table shows
// budgetStateLabel(state), never the state itself.
function budgetState(b: BudgetStatus): BudgetState {
  const hardUSD = b.effective_hard_usd ?? b.hard_usd;
  const hardTok = b.effective_hard_tokens ?? b.hard_tokens;
  if (
    (hardUSD !== undefined && b.spend_usd >= hardUSD) ||
    (hardTok !== undefined && b.spend_tokens >= hardTok)
  ) {
    return "exhausted";
  }
  return b.soft_alerted ? "alerted" : "ok";
}

function bucketUncachedTokens(b: UsageBucket): number {
  if (typeof b.uncached_tokens === "number") {
    return b.uncached_tokens;
  }
  return Math.max(0, bucketChatPromptTokens(b) - b.cached_tokens);
}

// UsageTotals — the KPI row: combined spend (with the per-source split as the
// sub-line) and the token totals that stay meaningful when pricing isn't
// configured.
function UsageTotals({ report }: { report: UsageReport }) {
  const t = report.totals;
  const hitPct = bucketCacheHitPct(t);
  const uncached = bucketUncachedTokens(t);
  return (
    <div className="usage-tiles" data-testid="usage-totals">
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Total cost")}</span>
        <span className="usage-tile-value"><CreditsValue value={t.cost_usd} /></span>
        <span className="usage-tile-sub">
        {rich("tasks {0} · chat {1}", formatCredits(t.task_cost_usd), formatCredits(t.chat_cost_usd))}
      </span>
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Prompt tokens")}</span>
        <span className="usage-tile-value">{compact.format(t.prompt_tokens)}</span>
        <span className="usage-tile-sub">
        {rich("{0} cached (chat)", compact.format(t.cached_tokens))}
      </span>
      </Card>
      <Card className="usage-tile" data-testid="usage-cache-tile">
        <span className="usage-tile-label">{tr("Cache efficiency")}</span>
        {bucketHasCacheData(t) ? (
          <>
            <span className="usage-tile-value">{formatFixed(hitPct, 1)}%</span>
            <span className="usage-tile-sub">
              {rich("{0} hit · {1} miss", compact.format(t.cached_tokens), compact.format(uncached))}
            </span>
          </>
        ) : (
          <>
            <span className="usage-tile-value" title={cacheNotRecordedTitle(t)}>
              <CacheNotRecorded />
            </span>
            {cacheNotRecordedHint(t) !== undefined ? (
              <span className="usage-tile-sub">{cacheNotRecordedHint(t)}</span>
            ) : null}
          </>
        )}
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Completion tokens")}</span>
        <span className="usage-tile-value">{compact.format(t.completion_tokens)}</span>
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Work units")}</span>
        <span className="usage-tile-value">{compact.format(t.task_iterations + t.chat_turns)}</span>
        <span className="usage-tile-sub">
        {[
          tCount(t.task_iterations, "1 task iteration", "{0} task iterations", [compact.format(t.task_iterations)]),
          tCount(t.chat_turns, "1 chat turn", "{0} chat turns", [compact.format(t.chat_turns)]),
        ].join(" · ")}
      </span>
      </Card>
    </div>
  );
}

// What the bars' change figures say when there is no previous report to
// compare with.
const NO_PREVIOUS: PreviousUsage = { state: "failed" };

function UsageChart({
  report,
  measure,
  previous,
}: {
  report: UsageReport;
  measure: UsageMeasure;
  previous: PreviousUsage | null;
}) {
  const timeSeries = report.group_by === "day" || report.group_by === "week";
  return timeSeries ? (
    <UsageColumns report={report} measure={measure} />
  ) : (
    <UsageBars report={report} measure={measure} previous={previous ?? NO_PREVIOUS} />
  );
}

// usageSlotDetails is what a day/week column's tooltip and accessible name
// say about its slot: the date (a week as its range inside the window), then
// cost with its task/chat split, tokens with the prompt/completion split, the
// cache hit rate ("—", not recorded, where the slot had no chat prompt
// tokens; see usageCache), task iterations and chat turns. A slot the server
// returned no bucket for had no usage.
export function usageSlotDetails(slot: UsageAxisSlot, report: UsageReport): SlotDetails {
  const unit = report.group_by === "week" ? "week" : "day";
  const title = formatSlotDate(slot.key, unit, report);
  const b = slot.bucket;
  if (!b) return { title, figures: null };
  return {
    title,
    figures: [
      {
        label: tr("Cost"),
        value: formatCredits(b.cost_usd),
        sub: tr("tasks {0} · chat {1}", [formatCredits(b.task_cost_usd), formatCredits(b.chat_cost_usd)]),
      },
      {
        label: tr("Tokens"),
        value: plain.format(b.prompt_tokens + b.completion_tokens),
        sub: tr("{0} prompt · {1} completion", [plain.format(b.prompt_tokens), plain.format(b.completion_tokens)]),
      },
      bucketHasCacheData(b)
        ? { label: tr("Cache hit %"), value: `${formatFixed(bucketCacheHitPct(b), 1)}%` }
        : { label: tr("Cache hit %"), value: "—", spoken: tr("Not recorded"), sub: cacheNotRecordedHint(b) },
      { label: tr("Task iterations"), value: plain.format(b.task_iterations) },
      { label: tr("Chat turns"), value: plain.format(b.chat_turns) },
    ],
  };
}

// UsageColumns — the day/week time series on a continuous time axis
// (usageTimeAxis), drawn by TimeColumns: thin columns from a zero baseline,
// two y gridlines with their values in a left gutter, as many date labels
// as the chart's width holds, and each slot's figures on hover, tap or
// keyboard focus. The table below carries every value.
function UsageColumns({ report, measure }: { report: UsageReport; measure: UsageMeasure }) {
  const axis = useMemo(() => usageTimeAxis(report), [report]);
  const keys = useMemo(() => axis.map((slot) => slot.key), [axis]);
  const details = useMemo(() => axis.map((slot) => usageSlotDetails(slot, report)), [axis, report]);
  const withUsage = axis.filter((slot) => slot.bucket).length;
  const values = axis.map((slot) => (slot.bucket ? measureOf(slot.bucket, measure) : null));
  const max = measure === "cache" ? 100 : Math.max(...values.map((v) => v ?? 0), 0) || 1;
  const gridValues = [max, max / 2];
  const gridLabel = (v: number) => fmtMeasure(v, measure);
  const measureLabel = measure === "cost" ? tr("Cost") : measure === "cache" ? tr("Cache hit %") : tr("Tokens");
  const first = axis[0].key;
  const last = axis[axis.length - 1].key;
  const label =
    report.group_by === "week"
      ? tr("{0} per week from {1} to {2}; weeks with usage: {3} of {4}", [measureLabel, first, last, withUsage, axis.length])
      : tr("{0} per day from {1} to {2}; days with usage: {3} of {4}", [measureLabel, first, last, withUsage, axis.length]);
  return (
    <div className="usage-columns-wrap">
      <TimeColumns
        className="usage-columns"
        label={label}
        keys={keys}
        unit={report.group_by === "week" ? "week" : "day"}
        values={values}
        details={details}
        max={max}
        gridValues={gridValues}
        gridLabel={gridLabel}
        padLeft={gridLabelGutter(gridValues.map(gridLabel))}
        height={200}
        // The top gridline's value is centered on it, so the plot starts
        // low enough for the label's upper half.
        padTop={12}
        maxBarWidth={24}
        fallbackWidth={720}
      />
    </div>
  );
}

// UsageTable — the WCAG-clean table twin: every bucket, every column, no
// hover required.
function UsageTable({ report }: { report: UsageReport }) {
  const groupLabel = GROUP_OPTIONS.find((o) => o.value === report.group_by)?.label ?? tr("Bucket");
  // A day or week ("2026-11-30") stays on one line; a name wraps as before.
  const dateKeys = report.group_by === "day" || report.group_by === "week";
  return (
    <Table
      data-testid="usage-table"
      containerClassName="table-wrapper"
      pinnedColumn
      scrollLabel={tr("{0}, scrolls sideways", [tr("Usage & Spend")])}
    >
      <TableHeader>
        <TableRow>
          <TableHead pinned>{groupLabel}</TableHead>
          <TableHead>{tr("Cost")}</TableHead>
          <TableHead>{tr("Task cost")}</TableHead>
          <TableHead>{tr("Chat cost")}</TableHead>
          <TableHead>{tr("Prompt tokens")}</TableHead>
          <TableHead>{tr("Completion tokens")}</TableHead>
          <TableHead>{tr("Cached (chat)")}</TableHead>
          <TableHead>{tr("Cache miss")}</TableHead>
          <TableHead>{tr("Cache hit %")}</TableHead>
          <TableHead>{tr("Iterations")}</TableHead>
          <TableHead>{tr("Turns")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {report.buckets.map((b) => (
          <TableRow key={b.key} data-testid="usage-row">
            <TableCell
              pinned
              className={dateKeys ? "prompt-cell" : "prompt-cell whitespace-normal"}
              title={bucketDisplayName(b, report.group_by)}
            >
              {bucketDisplayName(b, report.group_by)}
            </TableCell>
            <TableCell>{formatCredits(b.cost_usd)}</TableCell>
            <TableCell>{formatCredits(b.task_cost_usd)}</TableCell>
            <TableCell>{formatCredits(b.chat_cost_usd)}</TableCell>
            <TableCell className="usage-num">{plain.format(b.prompt_tokens)}</TableCell>
            <TableCell className="usage-num">{plain.format(b.completion_tokens)}</TableCell>
            {bucketHasCacheData(b) ? (
              <>
                <TableCell className="usage-num">{plain.format(b.cached_tokens)}</TableCell>
                <TableCell className="usage-num">{plain.format(bucketUncachedTokens(b))}</TableCell>
                <TableCell className="usage-num">{formatFixed(bucketCacheHitPct(b), 1)}%</TableCell>
              </>
            ) : (
              <>
                <TableCell className="usage-num" title={cacheNotRecordedTitle(b)}><CacheNotRecorded /></TableCell>
                <TableCell className="usage-num" title={cacheNotRecordedTitle(b)}><CacheNotRecorded /></TableCell>
                <TableCell className="usage-num" title={cacheNotRecordedTitle(b)}><CacheNotRecorded /></TableCell>
              </>
            )}
            <TableCell className="usage-num">{plain.format(b.task_iterations)}</TableCell>
            <TableCell className="usage-num">{plain.format(b.chat_turns)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

export default UsagePanel;
