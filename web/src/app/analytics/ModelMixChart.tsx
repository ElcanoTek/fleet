import { useCallback, useId, useMemo } from "react";
import { getLanguage, t as tr } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { localizeServerMessage } from "@/app/lib/i18n/errors";
import { formatCredits } from "@/app/shared/lib/credits";
import { orchestratorApi } from "@/app/shared/lib/orchestratorApi";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { usePageMemory } from "@/app/shared/hooks/usePageMemory";
import { gridLabelGutter } from "@/app/orchestrator/chartAxis";
import { TimeColumns } from "@/app/orchestrator/TimeColumns";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import type { PinnedModelMeta } from "./modelTiers";
import { mixColumns, mixLegend, mixPlan, type MixMeasure } from "./modelMix";

// ModelMixChart — Analytics → Models & Cost's chart of the model mix over
// time (#2105 QA): one stacked column per day, or per week over 90 days,
// from GET /admin/usage split=model over the tab's range. What a column
// stacks and how a model keeps its colour: modelMix.ts. The chart itself is
// TimeColumns (Spend & Budgets' and Team Adoption's day/week chart), so its
// date labels, details on hover, tap and keyboard, and phone layout are
// theirs. The table below lists every model's figures for the range.

const compact = new Intl.NumberFormat(getLanguage(), { notation: "compact", maximumFractionDigits: 1 });

// The hatch that marks tokens with no price data, so the segment differs
// from "Other" by texture and not by a second grey alone. One chart per
// page, so a fixed id; globals.css fills .model-mix-unpriced with it.
const HATCH_ID = "model-mix-unpriced-hatch";

export function ModelMixChart({
  rangeDays,
  pinned,
}: {
  rangeDays: number;
  pinned: ReadonlyArray<PinnedModelMeta> | undefined;
}) {
  const [measure, setMeasure] = usePageMemory<MixMeasure>("models.chartMeasure", "tokens");
  // What to ask for; what is drawn follows the report on screen, which is
  // the previous range's until the new one lands.
  const requestUnit = rangeDays >= 90 ? "week" : "day";
  const {
    data: report,
    loading,
    error,
  } = useCancellableFetch(
    useCallback(
      (signal: AbortSignal) => {
        // The tab's own window: the same `from` as its table's report.
        const from = new Date(Date.now() - rangeDays * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
        return orchestratorApi.usage({ groupBy: requestUnit, from, split: "model" }, signal);
      },
      [rangeDays, requestUnit],
    ),
    [rangeDays, requestUnit],
  );
  const unit = report?.group_by === "week" ? "week" : "day";
  // A report without buckets (none recorded, or not one this chart can
  // read) charts nothing; it never takes the tab down with it.
  const recorded = (report?.buckets ?? []).length > 0;
  const plan = useMemo(() => mixPlan(report?.totals?.models, pinned), [report, pinned]);
  const columns = useMemo(
    () => (report && recorded ? mixColumns(report, plan, measure) : []),
    [report, recorded, plan, measure],
  );
  const legend = useMemo(() => mixLegend(plan, measure), [plan, measure]);
  const keys = useMemo(() => columns.map((c) => c.key), [columns]);
  const details = useMemo(() => columns.map((c) => c.details), [columns]);
  const descriptionId = useId();

  const controls = (
    <div className="model-mix-header">
      <h3 className="usage-subheading">
        {tr("Model mix over time")}
      </h3>
      <div className="usage-controls">
        <label htmlFor="modelMixMeasure">{tr("Measure")}</label>
        <NativeSelect
          id="modelMixMeasure"
          className="w-auto"
          aria-label={tr("Model mix measure")}
          value={measure}
          onChange={(e) => setMeasure(e.target.value as MixMeasure)}
          data-testid="model-mix-measure"
        >
          <NativeSelectOption value="tokens">{tr("Tokens")}</NativeSelectOption>
          <NativeSelectOption value="cost">{tr("Cost (credits)")}</NativeSelectOption>
        </NativeSelect>
      </div>
    </div>
  );

  if (error) {
    return (
      <div className="model-mix" data-testid="model-mix">
        {controls}
        <div className="table-error" role="alert">
          {rich("Could not load model usage: {0}", error)}
        </div>
      </div>
    );
  }
  if (!report) {
    return (
      <div className="model-mix" data-testid="model-mix">
        {controls}
        <p className="usage-note">{loading ? tr("Loading…") : null}</p>
      </div>
    );
  }
  // Nothing recorded in the range: the table below says so.
  if (!recorded) return null;
  // Usage, but not split by model: the report answers another question (the
  // browser gateway once dropped split=model). There is nothing to stack, and
  // saying no tokens were recorded would be false.
  if (report.split !== "model") {
    return (
      <div className="model-mix" data-testid="model-mix">
        {controls}
        <div className="table-error" role="alert" data-testid="model-mix-unsplit">
          {tr("Could not load model usage: the report is not split by model.")}
        </div>
      </div>
    );
  }

  const values = columns.map((c) => c.total);
  const peak = Math.max(0, ...values.map((v) => v ?? 0));
  const max = peak || 1;
  const gridValues = peak > 0 ? [max, max / 2] : [];
  const gridLabel = (v: number) => (measure === "cost" ? formatCredits(v) : compact.format(v));
  const withUsage = columns.filter((c) => c.total !== null).length;
  const measureLabel = measure === "cost" ? tr("Cost") : tr("Tokens");
  const first = keys[0] ?? "";
  const last = keys[keys.length - 1] ?? "";
  const label =
    unit === "week"
      ? tr("{0} per week by model from {1} to {2}; weeks with usage: {3} of {4}", [measureLabel, first, last, withUsage, keys.length])
      : tr("{0} per day by model from {1} to {2}; days with usage: {3} of {4}", [measureLabel, first, last, withUsage, keys.length]);

  return (
    <div className={loading ? "model-mix usage-refetching" : "model-mix"} data-testid="model-mix">
      {controls}
      <p id={descriptionId} className="usage-note" data-testid="model-mix-description">
        {measure === "cost"
          ? tr("Each column stacks the credits of up to five billed models, those that cost the most in this range. The other billed models are grouped as Other. Included models count 0 credits, and models with no price data are left out.")
          : tr("Each column stacks the tokens of up to five included or billed models, those with the most tokens in this range. The other included and billed models are grouped as Other, and models with no price data as No price data.")}
      </p>
      {legend.length === 0 ? (
        <p className="usage-note" data-testid="model-mix-nothing">
          {measure === "cost" ? tr("No billed model spent credits in this range.") : tr("No tokens were recorded in this range.")}
        </p>
      ) : null}
      {keys.length > 0 ? (
        <>
          {legend.length > 0 ? (
            <ul className="model-mix-legend" data-testid="model-mix-legend" aria-label={tr("Legend")}>
              {legend.map((entry) => (
                <li key={entry.series} className="model-mix-legend-item" data-series={entry.series}>
                  <span aria-hidden="true" className={`chart-key ${entry.className}`} />
                  <span className="model-mix-legend-label">{entry.label}</span>
                </li>
              ))}
            </ul>
          ) : null}
          <div className="usage-columns-wrap">
            <TimeColumns
              className="model-mix-columns"
              label={label}
              describedBy={descriptionId}
              keys={keys}
              unit={unit}
              values={values}
              segments={columns.map((c) => c.segments)}
              details={details}
              max={max}
              gridValues={gridValues}
              gridLabel={gridLabel}
              padLeft={gridLabelGutter(gridValues.map(gridLabel))}
              height={200}
              padTop={12}
              maxBarWidth={24}
              fallbackWidth={720}
              defs={
                <pattern id={HATCH_ID} width="4" height="4" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                  <rect width="4" height="4" className="model-mix-hatch-ground" />
                  <line x1="0" y1="0" x2="0" y2="4" className="model-mix-hatch-line" />
                </pattern>
              }
            />
          </div>
        </>
      ) : null}
      {measure === "cost" ? (
        <p className="usage-note" data-testid="model-mix-cost-note">
          {localizeServerMessage(report.note)}
        </p>
      ) : null}
    </div>
  );
}
