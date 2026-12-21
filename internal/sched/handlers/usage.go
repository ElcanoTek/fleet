package handlers

// GET /admin/usage (#601 part 1): the usage-analytics read model. Rolls the
// ALREADY-persisted metering up by principal/project/model/time-bucket over a
// requested window — task-side from task_iterations (sched DB; the rows carry
// their task's creator, key and model and outlive the task, so a deleted
// task's spend still counts), chat-side from turn_metrics via the
// ChatUsageProvider seam (chat store DB).
// The two databases are separate, so the merge happens here, keyed on the
// bucket key, with per-source subtotals kept so the report stays honest about
// where each number came from. No new accounting path is introduced anywhere
// in this file — it only reads what the governed core recorded.

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// usageGroupByValues is the closed set GET /admin/usage accepts. It doubles as
// the validation gate: group_by never reaches SQL as raw caller input (the DB
// layers each map these to fixed expressions).
var usageGroupByValues = map[string]bool{
	"user": true, "key": true, "project": true, "model": true, "day": true, "week": true,
}

// usageSplitValues is the closed set of split= values GET /admin/usage
// accepts, valid with group_by=day|week only. Like usageGroupByValues it is
// the validation gate: a split value reaches SQL only as one of the DB
// layers' fixed expressions.
var usageSplitValues = map[string]bool{"model": true}

// usageMaxWindow caps the report window so an arbitrary from= can't turn the
// aggregation into an unbounded table scan. One year + a leap day, mirroring
// the SLA report's clamp-don't-error convention.
const usageMaxWindow = 366 * 24 * time.Hour

// usagePricingNote is the honest-scope caveat (#289) every response carries:
// cost coverage depends on pricing configuration, token totals do not.
const usagePricingNote = "Cost figures cover only runs with model pricing available; " +
	"native-provider runs accrue no cost unless a pricing override is configured (#289). " +
	"Token totals are complete regardless of pricing configuration."

// ChatUsageProvider aggregates the chat store's turn_metrics over [from, to)
// for one group_by value. Injected by cmd/fleet via SetChatUsageProvider —
// the chat store is a separate database, so handlers reach it through this
// seam rather than a second DSN. nil = chat metering unavailable (the report
// says so via its sources list instead of silently under-counting).
type ChatUsageProvider func(ctx context.Context, from, to time.Time, groupBy string) ([]models.UsageBucket, error)

// SetChatUsageProvider wires the chat-side usage aggregation (see
// ChatUsageProvider). Call before serving traffic.
func (h *Handlers) SetChatUsageProvider(fn ChatUsageProvider) {
	h.chatUsage = fn
}

// ChatUsageSplitProvider aggregates the chat store's turn_metrics over
// [from, to) by time bucket (groupBy: day|week) and split value (split:
// model) at once, for GET /admin/usage split=model. The same seam as
// ChatUsageProvider, injected by cmd/fleet via SetChatUsageSplitProvider.
type ChatUsageSplitProvider func(ctx context.Context, from, to time.Time, groupBy, split string) ([]models.UsageSplitRow, error)

// SetChatUsageSplitProvider wires the chat side of split=model (see
// ChatUsageSplitProvider). Call before serving traffic.
func (h *Handlers) SetChatUsageSplitProvider(fn ChatUsageSplitProvider) {
	h.chatUsageSplit = fn
}

// parseUsageTime accepts RFC 3339 ("2026-07-01T00:00:00Z") or a bare date
// ("2026-07-01", read as midnight UTC) for the from=/to= query params.
func parseUsageTime(raw string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

// GetUsageReport handles GET /admin/usage?group_by=&from=&to= (#601 part 1).
//
// Admin-only, but reachable from the web UI: registered behind
// AdminOrUserAuthMiddleware and gated HERE on PermissionAdmin, exactly like
// GET /sla-report (#458) — the web tier can never send the admin X-API-Key,
// so the bare admin-key middleware would make the panel unreachable for every
// dashboard admin. The report is GLOBAL (all principals' spend), so exposing
// it to a non-admin member would leak other users' activity — hence 403 for
// anyone without the admin permission.
//
// group_by defaults to "user"; from/to default to the trailing 30 days and
// the window is clamped to usageMaxWindow. to is exclusive. split=model
// (group_by=day|week, JSON only) adds each bucket's per-model split.
func (h *Handlers) GetUsageReport(w http.ResponseWriter, r *http.Request) {
	if !h.principalFromRequest(r).hasPermission(models.PermissionAdmin) {
		writeError(w, http.StatusForbidden, "Admin access required")
		return
	}

	groupBy := strings.TrimSpace(r.URL.Query().Get("group_by"))
	if groupBy == "" {
		groupBy = "user"
	}
	if !usageGroupByValues[groupBy] {
		writeError(w, http.StatusBadRequest, "Invalid group_by (want user|key|project|model|day|week)")
		return
	}
	split := strings.TrimSpace(r.URL.Query().Get("split"))
	if split != "" {
		if !usageSplitValues[split] {
			writeError(w, http.StatusBadRequest, "Invalid split (want model)")
			return
		}
		if groupBy != "day" && groupBy != "week" {
			writeError(w, http.StatusBadRequest, "split=model needs group_by=day or week")
			return
		}
		// The CSV has one row per bucket; a split has no column there.
		if f := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("format"))); f != "" && f != "json" {
			writeError(w, http.StatusBadRequest, "split=model is JSON only")
			return
		}
	}

	to := time.Now().UTC()
	if raw := r.URL.Query().Get("to"); raw != "" {
		t, ok := parseUsageTime(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid to (want RFC 3339 or YYYY-MM-DD)")
			return
		}
		to = t
	}
	from := to.Add(-30 * 24 * time.Hour)
	if raw := r.URL.Query().Get("from"); raw != "" {
		t, ok := parseUsageTime(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid from (want RFC 3339 or YYYY-MM-DD)")
			return
		}
		from = t
	}
	if !from.Before(to) {
		writeError(w, http.StatusBadRequest, "from must be before to")
		return
	}
	if to.Sub(from) > usageMaxWindow {
		from = to.Add(-usageMaxWindow)
	}

	ctx := r.Context()
	if split != "" {
		h.writeUsageSplit(w, r, groupBy, split, from, to)
		return
	}
	taskRows, err := h.storage.TaskUsage(ctx, from, to, groupBy)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to aggregate task usage")
		return
	}
	sources := []string{"tasks"}
	var chatRows []models.UsageBucket
	if h.chatUsage != nil {
		chatRows, err = h.chatUsage(ctx, from, to, groupBy)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to aggregate chat usage")
			return
		}
		sources = append(sources, "chat")
	}

	report := mergeUsage(groupBy, taskRows, chatRows)
	h.labelUsageBuckets(ctx, groupBy, report)
	sortUsageBuckets(report, groupBy)

	out := &models.UsageReport{
		GroupBy: groupBy,
		From:    from,
		To:      to,
		Buckets: report,
		Totals:  usageTotals(report),
		Sources: sources,
		Note:    usagePricingNote,
	}

	switch strings.TrimSpace(strings.ToLower(r.URL.Query().Get("format"))) {
	case "", "json":
		writeJSON(w, r, http.StatusOK, out)
	case "csv":
		writeUsageCSV(w, out)
	default:
		writeError(w, http.StatusBadRequest, "Invalid format (want json|csv)")
	}
}

// writeUsageSplit answers split=model: the day or week report, each bucket
// with its per-model split (UsageBucket.Models) and the totals with the
// window's. Both meters are read once on (bucket, model), and the buckets
// are summed from those same rows by mergeUsage, so a bucket's figures are
// the ones group_by=day|week gives and its models' tokens add up to its
// own. A model's part is named and priced as its group_by=model bucket is:
// the meters' model keys and costs as they are, so the parts' costs add up to
// the bucket's.
func (h *Handlers) writeUsageSplit(w http.ResponseWriter, r *http.Request, groupBy, split string, from, to time.Time) {
	ctx := r.Context()
	taskCells, err := h.storage.TaskUsageSplit(ctx, from, to, groupBy, split)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to aggregate task usage")
		return
	}
	sources := []string{"tasks"}
	var chatCells []models.UsageSplitRow
	if h.chatUsage != nil {
		// Wired for the report but not for its split: answering without the
		// chat side would under-count every bucket without saying so.
		if h.chatUsageSplit == nil {
			writeError(w, http.StatusInternalServerError, "Failed to aggregate chat usage")
			return
		}
		chatCells, err = h.chatUsageSplit(ctx, from, to, groupBy, split)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to aggregate chat usage")
			return
		}
		sources = append(sources, "chat")
	}

	taskRows := make([]models.UsageBucket, 0, len(taskCells))
	for _, c := range taskCells {
		taskRows = append(taskRows, models.UsageBucket{
			Key: c.Bucket, TaskCostUSD: c.CostUSD, PromptTokens: c.PromptTokens,
			CompletionTokens: c.CompletionTokens, TaskIterations: c.Units,
		})
	}
	chatRows := make([]models.UsageBucket, 0, len(chatCells))
	for _, c := range chatCells {
		chatRows = append(chatRows, models.UsageBucket{
			Key: c.Bucket, ChatCostUSD: c.CostUSD, PromptTokens: c.PromptTokens,
			CompletionTokens: c.CompletionTokens, CachedTokens: c.CachedTokens, ChatTurns: c.Units,
		})
	}
	report := mergeUsage(groupBy, taskRows, chatRows)
	sortUsageBuckets(report, groupBy)
	cells := append(append(make([]models.UsageSplitRow, 0, len(taskCells)+len(chatCells)), taskCells...), chatCells...)
	byBucket := map[string][]models.UsageSplitRow{}
	for _, c := range cells {
		byBucket[c.Bucket] = append(byBucket[c.Bucket], c)
	}
	for i := range report {
		report[i].Models = splitByModel(byBucket[report[i].Key])
	}
	totals := usageTotals(report)
	totals.Models = splitByModel(cells)

	writeJSON(w, r, http.StatusOK, &models.UsageReport{
		GroupBy: groupBy,
		Split:   split,
		From:    from,
		To:      to,
		Buckets: report,
		Totals:  totals,
		Sources: sources,
		Note:    usagePricingNote,
	})
}

// splitByModel sums meter cells into one part per model — tokens and cost as
// recorded, as mergeUsage sums its buckets — and marks the parts whose tokens
// recorded no cost on a model that is not zero-rated. Largest first: tokens, then cost, then
// the key, so the order is the same on every call.
func splitByModel(cells []models.UsageSplitRow) []models.UsageModelSplit {
	byKey := map[string]*models.UsageModelSplit{}
	for _, c := range cells {
		p, ok := byKey[c.Key]
		if !ok {
			p = &models.UsageModelSplit{Key: c.Key}
			byKey[c.Key] = p
		}
		p.CostUSD += c.CostUSD
		p.PromptTokens += c.PromptTokens
		p.CompletionTokens += c.CompletionTokens
	}
	out := make([]models.UsageModelSplit, 0, len(byKey))
	for _, p := range byKey {
		zeroRated := p.Key != "" && agentcore.IsZeroRatedModel(p.Key)
		p.Unpriced = !zeroRated && p.CostUSD == 0 && p.PromptTokens+p.CompletionTokens > 0
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		ti := out[i].PromptTokens + out[i].CompletionTokens
		tj := out[j].PromptTokens + out[j].CompletionTokens
		if ti != tj {
			return ti > tj
		}
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// writeUsageCSV streams the report as a CSV attachment — the admin "Download
// CSV" button. Columns match the on-screen table (UsagePanel); a trailing
// TOTAL row mirrors the report's Totals. The dollar-figures caveat from
// UsageReport.Note is not repeated here (the header names the token columns,
// which are the coverage-independent signal).
func writeUsageCSV(w http.ResponseWriter, out *models.UsageReport) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q", fmt.Sprintf("fleet-usage-%s-%s.csv", out.GroupBy, csvWindowStamp(out.From, out.To))))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		out.GroupBy, "label", "cost_usd", "task_cost_usd", "chat_cost_usd",
		"prompt_tokens", "completion_tokens", "cached_tokens", "uncached_tokens", "cache_hit_rate_pct", "task_iterations", "chat_turns",
	})
	row := func(b models.UsageBucket) []string {
		return []string{
			b.Key, b.Label,
			strconv.FormatFloat(b.CostUSD, 'f', 4, 64),
			strconv.FormatFloat(b.TaskCostUSD, 'f', 4, 64),
			strconv.FormatFloat(b.ChatCostUSD, 'f', 4, 64),
			strconv.FormatInt(b.PromptTokens, 10),
			strconv.FormatInt(b.CompletionTokens, 10),
			strconv.FormatInt(b.CachedTokens, 10),
			strconv.FormatInt(b.UncachedTokens, 10),
			strconv.FormatFloat(b.CacheHitRatePct, 'f', 1, 64),
			strconv.FormatInt(b.TaskIterations, 10),
			strconv.FormatInt(b.ChatTurns, 10),
		}
	}
	for _, b := range out.Buckets {
		_ = cw.Write(row(b))
	}
	totals := out.Totals
	totals.Key = "TOTAL"
	totals.Label = ""
	_ = cw.Write(row(totals))
	cw.Flush()
}

// csvWindowStamp names a report's window in its CSV filename as
// FIRSTDAY-LASTDAY (YYYYMMDD, UTC; `to` is exclusive, so the last day is the
// one holding the instant before it), so exports over different windows get
// different names and the file says which window it covers (#2105 QA). The
// handlers reject from >= to before writing, so `from` <= the last instant.
func csvWindowStamp(from, to time.Time) string {
	return from.UTC().Format("20060102") + "-" + to.Add(-time.Nanosecond).UTC().Format("20060102")
}

// mergeUsage folds the two meters' rows into one bucket list keyed on the
// group value — for group_by=user the person's account key
// (models.UsageBucketKey), so one person is one row whatever capitals a meter
// stored their email in. Chat rows carry their spend in CostUSD/ChatCostUSD
// and the chat-only CachedTokens; task rows carry TaskCostUSD/TaskIterations.
// A chat row's tokens are also kept apart (ChatPromptTokens,
// ChatCompletionTokens), so tokens split between tasks and chat as cost does.
// Neither side's subtotal is ever recomputed from the other — they are summed
// as recorded, and no bucket's cost is rewritten afterwards: a step on a
// zero-rated model already recorded $0 (its pricing override, or the
// provider's $0 for a ":free" slug), so whatever cost a bucket holds was
// billed, and every grouping of the same window sums to the same total —
// the one the budgets and the adoption report count. Zeroing a model's
// bucket here once let that report's totals disagree with the user, day and
// project groupings, and erased paid spend filed under a model that is
// zero-rated now (F-81).
func mergeUsage(groupBy string, taskRows, chatRows []models.UsageBucket) []models.UsageBucket {
	byKey := map[string]*models.UsageBucket{}
	order := []string{}
	get := func(key string) *models.UsageBucket {
		if b, ok := byKey[key]; ok {
			return b
		}
		b := &models.UsageBucket{Key: key}
		byKey[key] = b
		order = append(order, key)
		return b
	}
	for _, r := range taskRows {
		b := get(models.UsageBucketKey(groupBy, r.Key))
		b.TaskCostUSD += r.TaskCostUSD
		b.TaskIterations += r.TaskIterations
		b.CostUSD += r.TaskCostUSD
		b.PromptTokens += r.PromptTokens
		b.CompletionTokens += r.CompletionTokens
	}
	for _, r := range chatRows {
		b := get(models.UsageBucketKey(groupBy, r.Key))
		b.ChatCostUSD += r.ChatCostUSD
		b.ChatTurns += r.ChatTurns
		b.CostUSD += r.ChatCostUSD
		b.PromptTokens += r.PromptTokens
		b.ChatPromptTokens += r.PromptTokens
		b.CompletionTokens += r.CompletionTokens
		b.ChatCompletionTokens += r.CompletionTokens
		b.CachedTokens += r.CachedTokens
		if b.Label == "" {
			b.Label = r.Label
		}
	}
	out := make([]models.UsageBucket, 0, len(order))
	for _, key := range order {
		b := byKey[key]
		finalizeUsageCacheFields(b)
		out = append(out, *b)
	}
	return out
}

func finalizeUsageCacheFields(b *models.UsageBucket) {
	denom := b.ChatPromptTokens
	if denom == 0 && b.CachedTokens > 0 {
		denom = b.PromptTokens
	}
	if denom > 0 {
		b.UncachedTokens = max(int64(0), denom-b.CachedTokens)
		b.CacheHitRatePct = float64(b.CachedTokens) / float64(denom) * 100.0
	}
}

// sortUsageBuckets orders time buckets chronologically (their key is the
// YYYY-MM-DD bucket start, so a string sort is a date sort) and every other
// grouping by spend — cost first, then tokens (the coverage-independent
// signal when pricing isn't configured, #289), then key for determinism.
func sortUsageBuckets(buckets []models.UsageBucket, groupBy string) {
	if groupBy == "day" || groupBy == "week" {
		sort.Slice(buckets, func(i, j int) bool { return buckets[i].Key < buckets[j].Key })
		return
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].CostUSD != buckets[j].CostUSD {
			return buckets[i].CostUSD > buckets[j].CostUSD
		}
		ti := buckets[i].PromptTokens + buckets[i].CompletionTokens
		tj := buckets[j].PromptTokens + buckets[j].CompletionTokens
		if ti != tj {
			return ti > tj
		}
		return buckets[i].Key < buckets[j].Key
	})
}

// usageTotals sums the bucket list into the report-level roll-up.
func usageTotals(buckets []models.UsageBucket) models.UsageBucket {
	var t models.UsageBucket
	for _, b := range buckets {
		t.CostUSD += b.CostUSD
		t.PromptTokens += b.PromptTokens
		t.ChatPromptTokens += b.ChatPromptTokens
		t.ChatCompletionTokens += b.ChatCompletionTokens
		t.CompletionTokens += b.CompletionTokens
		t.CachedTokens += b.CachedTokens
		t.TaskCostUSD += b.TaskCostUSD
		t.ChatCostUSD += b.ChatCostUSD
		t.TaskIterations += b.TaskIterations
		t.ChatTurns += b.ChatTurns
	}
	finalizeUsageCacheFields(&t)
	return t
}
