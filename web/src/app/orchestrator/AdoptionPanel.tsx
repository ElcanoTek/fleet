import { CreditsValue } from "@/app/shared/ui/CreditsValue";
import { formatCredits } from "@/app/shared/lib/credits";
import { rich } from "@/app/lib/i18n/rich";
import { getLanguage, tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import { localizeServerMessage } from "@/app/lib/i18n/errors";
import { engagementTierLabel, GONE_PRINCIPAL_STATES, usageSourceLabel, type EngagementTier } from "@/app/lib/i18n/ownedLabels";
import { useCallback, useMemo, useState } from "react";
import { orchestratorApi, type AdoptionDay, type AdoptionReport, type AdoptionUser } from "@/app/shared/lib/orchestratorApi";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { usePageMemory } from "@/app/shared/hooks/usePageMemory";
import { gonePrincipal, principalName } from "./principalName";
import { downloadFile } from "@/app/shared/lib/downloadFile";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { formatSlotDate, gridLabelGutter } from "./chartAxis";
import { TimeColumns, type SlotDetails } from "./TimeColumns";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

// AdoptionPanel — the Operations Center's executive Adoption view: who is
// actually using the agents, how often, and is that growing. Driven by
// GET /admin/usage/adoption (admin-only), which merges both meters per user ×
// UTC day and carries an equal-length previous window for the trend deltas.
//
// Dataviz notes: adoption is read on TOKEN volume (the coverage-independent
// meter, #289 — unpriced runs cost $0 but still count tokens), so tokens lead
// everywhere and dollars ride along. All marks are single-measure magnitude
// and wear the one validated hue (--usage-bar); the two daily trends are
// small multiples sharing one x-axis — never a dual-axis chart. Deltas pair
// an arrow glyph with the color so direction is never color-alone, and the
// leaderboard table is the WCAG-clean twin carrying every value the
// sparklines only sketch.
//
// Honest scope: the server note carries both caveats — dollar coverage
// depends on pricing config, and token volume measures activity, not output
// quality. It shows translated (localizeServerMessage), and as the server
// wrote it when this UI does not know its English.

const RANGE_OPTIONS = [7, 30, 90] as const;

const compact = new Intl.NumberFormat(getLanguage(), { notation: "compact", maximumFractionDigits: 1 });
const plain = new Intl.NumberFormat(getLanguage());

function tokensOf(u: AdoptionUser): number {
  return u.prompt_tokens + u.completion_tokens;
}

// engagementTier buckets a user by how much of the window they were active:
// a habit signal that raw volume can't carry (one huge batch day ≠ adoption).
// The cell shows engagementTierLabel(tier), never the tier itself.
function engagementTier(activeDays: number, windowDays: number): EngagementTier {
  if (windowDays <= 0) return "light";
  const share = activeDays / windowDays;
  if (share >= 0.5) return "power";
  if (share >= 0.2) return "regular";
  return "light";
}

// DeltaChip — change vs the previous equal-length window. The arrow glyph
// carries direction alongside the color (never color-alone); "new" marks
// activity with no previous-window baseline to compare against.
function DeltaChip({ cur, prev, what }: { cur: number; prev: number; what: string }) {
  if (prev <= 0 && cur <= 0) return null;
  if (prev <= 0) {
    return (
      <span className="adoption-delta adoption-delta-new" title={tr("No {0} in the previous period", [what])}>
        {tr("new")}
      </span>
    );
  }
  const pct = Math.round(((cur - prev) / prev) * 100);
  if (pct === 0) {
    return (
      <span className="adoption-delta" title={tr("Unchanged vs the previous period")}>
        ±0%
      </span>
    );
  }
  const up = pct > 0;
  return (
    <span
      className={`adoption-delta ${up ? "adoption-delta-up" : "adoption-delta-down"}`}
      title={
        up
          ? tr("Up {0}% vs the previous period ({1})", [Math.abs(pct), what])
          : tr("Down {0}% vs the previous period ({1})", [Math.abs(pct), what])
      }
    >
      {up ? "▲" : "▼"} {Math.abs(pct)}%
    </span>
  );
}

export function AdoptionPanel() {
  // Kept across a switch to another Analytics tab (usePageMemory).
  const [rangeDays, setRangeDays] = usePageMemory<number>("adoption.rangeDays", 30);
  // A failed CSV download is shown in place (the button used to navigate).
  const [downloadError, setDownloadError] = useState<string | null>(null);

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
      return orchestratorApi.adoption({ from }, signal);
    }, [rangeDays]),
    [rangeDays],
  );

  return (
    <div className="section" role="region" aria-labelledby="adoptionHeading">
      <div className="section-header">
        <h2 id="adoptionHeading">{tr("AI Adoption")}</h2>
        <div className="usage-controls">
          <label htmlFor="adoptionRange">{tr("Range")}</label>
          <NativeSelect
            id="adoptionRange"
            className="w-auto"
            aria-label={tr("Adoption window in days")}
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
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="btn"
            aria-label={tr("Download the per-user adoption report as CSV")}
            data-testid="adoption-download-csv"
            onClick={() => {
              const from = new Date(Date.now() - rangeDays * 24 * 60 * 60 * 1000)
                .toISOString()
                .slice(0, 10);
              const qs = new URLSearchParams({ format: "csv", from });
              // Fetch-then-save (downloadFile) instead of navigating: a 401/500
              // used to replace the dashboard with the server's error body.
              void downloadFile(`/api/orchestrator/admin/usage/adoption?${qs.toString()}`, `adoption-${from}.csv`).catch(
                (err: unknown) => setDownloadError(errorMessage(err, tr("download failed"))),
              );
            }}
          >
            {tr("Download CSV")}
          </Button>
        </div>
      </div>

      {downloadError ? (
        <div className="table-error" role="alert" data-testid="adoption-download-error">
        {rich("Couldn't download the CSV: {0}", downloadError)}
      </div>
      ) : null}
      {error ? (
        <div className="table-error">
        {rich("Failed to load adoption report: {0}", error)}
      </div>
      ) : !report && loading ? (
        <div className="loading">
          <p>{tr("Loading adoption report…")}</p>
        </div>
      ) : !report ? null : (
        <div className={loading ? "usage-refetching" : undefined}>
          <AdoptionTotalsTiles report={report} />
          <p className="usage-note" data-testid="adoption-note">
            {localizeServerMessage(report.note)}
          </p>
          {report.users.length === 0 ? (
            <div className="table-empty">{tr("No recorded activity in this window.")}</div>
          ) : (
            <>
              <AdoptionTrends report={report} />
              <AdoptionLeaderboard report={report} />
            </>
          )}
          <InactiveSeats report={report} />
          <p className="refresh-note">
        {rich("{0} → {1} · compared with {2} → {3} · sources: {4}", report.from.slice(0, 10), report.to.slice(0, 10), report.prev_from.slice(0, 10), report.from.slice(0, 10), report.sources.map(usageSourceLabel).join(" + "))}
      </p>
        </div>
      )}
    </div>
  );
}

// AdoptionTotalsTiles — the KPI row an exec reads first: headcounts with
// their trend, then the volume/spend totals. Token volume leads (#289).
function AdoptionTotalsTiles({ report }: { report: AdoptionReport }) {
  const t = report.totals;
  const seatsKnown = report.sources.includes("accounts") && t.registered_users > 0;
  const adoptionPct = seatsKnown ? Math.round((t.active_users / t.registered_users) * 100) : null;
  return (
    <div className="usage-tiles" data-testid="adoption-totals">
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Active users")}</span>
        <span className="usage-tile-value">
          {plain.format(t.active_users)}{" "}
          <DeltaChip cur={t.active_users} prev={t.prev_active_users} what={tr("active users")} />
        </span>
        <span className="usage-tile-sub">
          {seatsKnown
            // The one-form numbers its placeholders apart ({0} is the
            // adoption there), so this pair keeps its own comparison.
            ? t.registered_users === 1
              ? tr("1 seat · {0}% adoption", [adoptionPct])
              // never-one: one seat reads "1 seat" above.
              : tr("{0} seats · {1}% adoption", [plain.format(t.registered_users), adoptionPct])
            : tr("seat roster unavailable")}
        </span>
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("New this period")}</span>
        <span className="usage-tile-value">{plain.format(t.new_active_users)}</span>
        <span className="usage-tile-sub">{tr("active now, not in the previous period")}</span>
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Tokens")}</span>
        <span className="usage-tile-value">
          {compact.format(t.tokens)} <DeltaChip cur={t.tokens} prev={t.prev_tokens} what={tr("tokens")} />
        </span>
        <span className="usage-tile-sub">
        {rich("{0} cached (chat)", compact.format(t.cached_tokens))}
      </span>
      </Card>
      <Card className="usage-tile">
        <span className="usage-tile-label">{tr("Spend")}</span>
        <span className="usage-tile-value">
          <CreditsValue value={t.cost_usd} /> <DeltaChip cur={t.cost_usd} prev={t.prev_cost_usd} what={tr("spend")} />
        </span>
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

// AdoptionTrends — two small multiples over the shared day axis: daily token
// volume and daily active users. Two measures of different scale, so two
// charts (one hue each), never a dual-axis overlay. Both take the gutter of
// the wider gridline values, so a day sits at the same place in each, and
// each day's tooltip gives both figures.
function AdoptionTrends({ report }: { report: AdoptionReport }) {
  const tokens = report.daily.map((d) => d.tokens);
  const users = report.daily.map((d) => d.active_users);
  const fmtTokens = (v: number) => compact.format(v);
  const fmtUsers = (v: number) => plain.format(v);
  const padLeft = gridLabelGutter([...trendGridValues(tokens).map(fmtTokens), ...trendGridValues(users).map(fmtUsers)]);
  const details = useMemo(() => report.days.map((day, i) => adoptionDayDetails(day, report.daily[i])), [report]);
  return (
    <div className="adoption-trends">
      <TrendColumns title={tr("Tokens per day")} days={report.days} values={tokens} details={details} fmt={fmtTokens} padLeft={padLeft} />
      <TrendColumns title={tr("Active users per day")} days={report.days} values={users} details={details} fmt={fmtUsers} padLeft={padLeft} />
    </div>
  );
}

// adoptionDayDetails is what a trend column's tooltip and accessible name
// say about its day: the date, then the day's tokens and active users, or
// "No usage" for a day with nothing recorded.
export function adoptionDayDetails(day: string, d: AdoptionDay | undefined): SlotDetails {
  const title = formatSlotDate(day, "day");
  if (!d || (d.tokens === 0 && d.active_users === 0 && d.actions === 0 && d.cost_usd === 0)) {
    return { title, figures: null };
  }
  return {
    title,
    figures: [
      { label: tr("Tokens"), value: plain.format(d.tokens) },
      { label: tr("Active users"), value: plain.format(d.active_users) },
    ],
  };
}

// trendGridValues — a trend chart's gridlines: its peak and half of it.
// Integer measures (active users) get an integer mid gridline — "1.5 users"
// is not a value this chart can show. Dedupe when rounding collapses them.
// An all-zero series has no gridline: a window whose only activity is spend
// with no account (an API key's tasks) has no active users, and a "1" line
// would say otherwise.
function trendGridValues(values: number[]): number[] {
  const peak = Math.max(...values, 0);
  return [...new Set([peak, Math.round(peak / 2)])].filter((v) => v > 0);
}

// TrendColumns — one daily magnitude series as thin columns from a zero
// baseline (TimeColumns, the Spend & Budgets column chart at small-multiple
// size): two gridlines with their values in a left gutter padLeft wide, as
// many date labels as the chart's width holds, and each day's figures on
// hover, tap or keyboard focus.
function TrendColumns({
  title,
  days,
  values,
  details,
  fmt,
  padLeft,
}: {
  title: string;
  days: string[];
  values: number[];
  details: readonly SlotDetails[];
  fmt: (v: number) => string;
  padLeft: number;
}) {
  // The real peak names the chart; the scale takes 1 for an all-zero series
  // (no division by zero), which draws nothing above the baseline.
  const peak = Math.max(...values, 0);
  const max = peak || 1;
  return (
    <div className="adoption-trend">
      <h3 className="usage-subheading">{title}</h3>
      <TimeColumns
        className="adoption-trend-svg"
        label={tCount(days.length, "{0}, 1 day, peak {2}", "{0}, {1} days, peak {2}", [title, days.length, fmt(peak)])}
        keys={days}
        unit="day"
        values={values}
        details={details}
        max={max}
        gridValues={trendGridValues(values)}
        gridLabel={fmt}
        padLeft={padLeft}
        height={150}
        // Enough headroom that the top gridline's label renders inside the
        // chart instead of clipping against its top.
        padTop={14}
        maxBarWidth={18}
        fallbackWidth={360}
      />
    </div>
  );
}

// adoptionUserName names a leaderboard row: the empty user is spend with no
// account, a user whose account was deleted is marked as such beside its
// email or account id, and an email no account has is marked "(no account)"
// (#2105 QA).
function adoptionUserName(u: AdoptionUser): string {
  if (!u.user) return tr("(unattributed)");
  return principalName(u.user, "account", u.label, u);
}

// Sparkline — one user's daily token series at glanceable size. Decorative
// trend only: the row's numeric columns carry every real value, and the
// aria-label summarizes it for screen readers.
function Sparkline({ user, days }: { user: AdoptionUser; days: string[] }) {
  const values = user.daily_tokens;
  const max = Math.max(...values, 0);
  if (max <= 0) return null;
  const W = values.length * 4;
  const H = 20;
  return (
    <svg
      className="adoption-spark"
      role="img"
      aria-label={tCount(
        days.length,
        "Daily tokens for {0}: active {1} of 1 day",
        "Daily tokens for {0}: active {1} of {2} days",
        [adoptionUserName(user), user.active_days, days.length],
      )}
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
    >
      {values.map((v, i) =>
        v > 0 ? (
          <rect
            key={days[i]}
            x={i * 4}
            y={H - Math.max((v / max) * H, 1.5)}
            width={3}
            height={Math.max((v / max) * H, 1.5)}
            className="usage-bar-fill"
          />
        ) : null,
      )}
    </svg>
  );
}

// The kinds of leaderboard row that are not a person on the team: spend with
// no account (the empty user), a deleted account's rows (its tasks under its
// account id, its chats under its email) and an email no account has and
// none is known to have been deleted under (missing: a webhook can open chats
// for any address). The server counts none of them in any headcount (the
// active users, per day and in total); here they get no engagement tier.
// Each kind's reason is the tooltip on its "—" and a note under the table;
// the map is typed by the kind, so a kind without a reason fails the
// typecheck.
const NOT_A_PERSON_KINDS = ["unattributed", ...GONE_PRINCIPAL_STATES] as const;
type NotAPersonKind = (typeof NOT_A_PERSON_KINDS)[number];
const NOT_A_PERSON_REASON = {
  unattributed: tr("Spend with no account, such as a task created with an API key, is not a person and has no engagement tier"),
  deleted: tr("A deleted account is no longer a person on the team: its spend still counts, but it has no engagement tier and does not count as an active user"),
  missing: tr("An email address with no account, such as one a webhook opens chats for, is not a person on the team: its spend still counts, but it has no engagement tier and does not count as an active user"),
} satisfies Record<NotAPersonKind, string>;

// notAPerson says which kind of non-person a row is, or null for a person.
function notAPerson(u: AdoptionUser): NotAPersonKind | null {
  if (!u.user) return "unattributed";
  return gonePrincipal(u);
}

// AdoptionLeaderboard — the per-user audit table, token volume first. Every
// value the tiles/sparklines sketch is carried here in full.
function AdoptionLeaderboard({ report }: { report: AdoptionReport }) {
  const windowDays = report.days.length;
  return (
    <>
      <h3 className="usage-subheading">{tr("Usage by user")}</h3>
      <Table
        data-testid="adoption-table"
        containerClassName="table-wrapper"
        pinnedColumn
        scrollLabel={tr("{0}, scrolls sideways", [tr("Usage by user")])}
      >
        <TableHeader>
          <TableRow>
            <TableHead>#</TableHead>
            <TableHead pinned>{tr("User")}</TableHead>
            <TableHead>{tr("Trend")}</TableHead>
            <TableHead>{tr("Tokens")}</TableHead>
            <TableHead>{tr("vs prev")}</TableHead>
            <TableHead>{tr("Active days")}</TableHead>
            <TableHead>{tr("Engagement")}</TableHead>
            <TableHead>{tr("Cost")}</TableHead>
            <TableHead>{tr("Chat turns")}</TableHead>
            <TableHead>{tr("Task iterations")}</TableHead>
            <TableHead>{tr("Last active")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {report.users.map((u, i) => {
            // Spend with no account, a deleted account and an email with no
            // account are not people, so they have no engagement tier (nor do
            // they count in any headcount).
            const kind = notAPerson(u);
            const tier = kind ? null : engagementTier(u.active_days, windowDays);
            return (
              <TableRow key={u.user || "(unattributed)"} data-testid="adoption-row">
                <TableCell className="usage-num">{i + 1}</TableCell>
                <TableCell pinned className="prompt-cell whitespace-normal" title={adoptionUserName(u)}>
                  {adoptionUserName(u)}
                </TableCell>
                <TableCell>
                  <Sparkline user={u} days={report.days} />
                </TableCell>
                <TableCell className="usage-num">{plain.format(tokensOf(u))}</TableCell>
                <TableCell>
                  <DeltaChip cur={tokensOf(u)} prev={u.prev_tokens} what={tr("tokens")} />
                </TableCell>
                <TableCell className="usage-num">
                  {u.active_days}/{windowDays}
                </TableCell>
                <TableCell title={kind ? NOT_A_PERSON_REASON[kind] : undefined}>
                  {tier ? (
                    <span className={`adoption-tier adoption-tier-${tier}`}>{engagementTierLabel(tier)}</span>
                  ) : (
                    <>
                      <span aria-hidden="true">—</span>
                      <span className="sr-only">{tr("No engagement tier")}</span>
                    </>
                  )}
                </TableCell>
                <TableCell>{formatCredits(u.cost_usd)}</TableCell>
                <TableCell className="usage-num">{plain.format(u.chat_turns)}</TableCell>
                <TableCell className="usage-num">{plain.format(u.task_iterations)}</TableCell>
                <TableCell>{u.last_active ?? "—"}</TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
      <p className="usage-note">
        {tr("Engagement buckets by share of days active: power ≥ 50%, regular ≥ 20%, light below. Tokens count prompt + completion across chat and scheduled tasks.")}
      </p>
      {/* The reason for each kind of "—" in the table, visible for readers
          who cannot hover its tooltip (keyboard, touch). */}
      {NOT_A_PERSON_KINDS.filter((k) => report.users.some((u) => notAPerson(u) === k)).map((k) => (
        <p key={k} className="usage-note" data-testid={`adoption-${k}-note`}>
          <span aria-hidden="true">— </span>
          {NOT_A_PERSON_REASON[k]}
        </p>
      ))}
    </>
  );
}

// InactiveSeats — the other half of the adoption question: provisioned
// accounts with no metered activity in the window (churned or never started).
// Hidden when the account roster isn't wired (sources omits "accounts").
function InactiveSeats({ report }: { report: AdoptionReport }) {
  if (!report.sources.includes("accounts")) return null;
  const seats = report.inactive_users;
  return (
    <div data-testid="adoption-inactive">
      <h3 className="usage-subheading">
        {rich("Not yet active ({0})", seats.length)}
      </h3>
      {seats.length === 0 ? (
        <p className="usage-note">{tr("Every provisioned account was active in this window.")}</p>
      ) : (
        <ul className="adoption-seats">
          {seats.map((s) => (
            <li
              key={s.email}
              className="adoption-seat"
              title={tr("Provisioned {0}, no activity in this window", [s.created_at.slice(0, 10)])}
            >
              {s.email}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export default AdoptionPanel;
