package metrics

import (
	"runtime"
	"strings"
)

// Named metric families (#176) + thin record helpers. Kept separate from the
// registry mechanics so call sites read intent, not plumbing.

const (
	nameHTTPRequests = "fleet_http_requests_total"
	nameHTTPDuration = "fleet_http_request_duration_seconds"
	nameActiveAgents = "fleet_active_agents"
	nameCostUSD      = "fleet_cost_usd_total"
	//nolint:gosec // G101: this is a Prometheus metric NAME, not a credential — "token" refers to LLM tokens.
	nameTokenUsage            = "fleet_token_usage_total"
	nameSandboxPool           = "fleet_sandbox_pool_size"
	nameTurnTimeouts          = "fleet_turn_timeouts_total"
	nameRunsPruned            = "fleet_sched_runs_pruned_total"
	nameLogsArchived          = "fleet_sched_logs_archived_total"
	nameLogsArchBytes         = "fleet_sched_logs_archived_bytes_saved_total"
	nameIPBlocked             = "fleet_ip_blocked_total"
	nameDeadLettered          = "fleet_dead_letter_queued_total"
	nameTasksSkipped          = "fleet_tasks_skipped_total"
	nameRecurrenceRepaired    = "fleet_sched_recurrences_reconciled_total"
	nameWebhookTrig           = "fleet_webhook_triggers_total"
	nameChatRateLimited       = "fleet_chat_rate_limited_total"
	nameSSEReconnects         = "fleet_sse_reconnects_total"
	nameApprovalResumes       = "fleet_approval_resumes_total"
	nameToolOutputTruncations = "fleet_tool_output_truncations_total"
	nameToolOutputArtifacts   = "fleet_tool_output_artifacts_total"
	nameToolContextReductions = "fleet_tool_context_reductions_total"
	nameToolSchemaIssues      = "fleet_mcp_tool_schema_issues_total"
	nameToolContextTokens     = "fleet_tool_context_estimated_tokens"
	nameToolContextPressure   = "fleet_tool_context_pressure_ratio"

	// SLA monitoring (#274). Labeled by a BOUNDED task-name (the prompt's first
	// line truncated to 64 chars — see slamonitor.TaskName), NOT a free-form
	// prompt or per-run id, so the series set stays bounded across recurring
	// tasks. A raw prompt label would grow the time-series set without bound
	// (the cardinality anti-pattern the #263 sandbox gauges call out). Per-task
	// attribution lives in the structured task log + the SLA report.
	nameSLAWarn = "fleet_task_sla_warn_total"
	nameSLAFail = "fleet_task_sla_fail_total"

	// Per-task sandbox resource telemetry (#263). These are last-write-wins
	// gauges reflecting the most recently FINISHED sandbox run, deliberately
	// WITHOUT a task_id label: a task_id label would grow the time-series set
	// without bound (one new series per run, forever), the cardinality
	// anti-pattern Prometheus warns against. Per-task attribution belongs in
	// the structured task log, not the metrics stream; the gauge answers
	// "how hard is the sandbox being pushed lately" for alerting/right-sizing.
	nameSandboxCPUUsage     = "fleet_sandbox_cpu_usage_percent"
	nameSandboxMemUsage     = "fleet_sandbox_memory_usage_bytes"
	nameSandboxMemLimit     = "fleet_sandbox_memory_limit_bytes"
	nameSandboxIOBytes      = "fleet_sandbox_io_bytes"
	nameSandboxPidsPeak     = "fleet_sandbox_pids_peak"
	nameSandboxRunsObserved = "fleet_sandbox_runs_observed_total"

	// Host disk + Go runtime health. Both were previously visible ONLY in the
	// admin JSON panels (/admin/host-stats, /admin/health), which means nothing
	// could chart them and nothing could alert on them — a disk filling over a
	// week or a goroutine leak growing over a day were invisible until they
	// became an outage. Single-box service, so no path/instance label is
	// needed: one fleet process guards one data directory.
	nameDiskTotalBytes = "fleet_disk_total_bytes"
	nameDiskFreeBytes  = "fleet_disk_free_bytes"
	nameDiskFreeRatio  = "fleet_disk_free_ratio"
	nameDiskShedding   = "fleet_disk_shedding"
	nameGoroutines     = "fleet_goroutines"
	nameHeapBytes      = "fleet_memory_heap_bytes"
	nameSysBytes       = "fleet_memory_sys_bytes"
)

// RecordToolOutputTruncation counts one result reduced by the final
// model-visible boundary. The exported `tool` label is a fixed route class,
// not the catalog-provided name: remote MCP names can be user-controlled and a
// label per name would retain unbounded Prometheus series. Exact names remain
// available in the boundary log. format is one of text/json/media.
func RecordToolOutputTruncation(tool, format string) {
	tool = toolOutputMetricClass(tool)
	if format == "" {
		format = "text"
	}
	incCounter(nameToolOutputTruncations, "Tool results reduced by the final model-visible output boundary.",
		[]string{"tool", "format"}, []string{tool, format}, 1)
}

func toolOutputMetricClass(tool string) string {
	tool = strings.TrimSpace(tool)
	switch {
	case tool == "":
		return "unknown"
	case strings.HasPrefix(tool, "mcp_"):
		return "mcp"
	case tool == "tool_search" || tool == "tool_describe" || tool == "tool_call":
		return "disclosure"
	default:
		return "native"
	}
}

// RecordToolOutputArtifact counts attempts to retain governed full output in a
// run-scoped, sandbox-readable workspace artifact. result is success, failure,
// or unavailable (no confined artifact scope).
func RecordToolOutputArtifact(result string) {
	if result == "" {
		result = "failure"
	}
	incCounter(nameToolOutputArtifacts, "Governed full tool-output artifact staging attempts by result.",
		[]string{"result"}, []string{result}, 1)
}

// RecordToolSchemaIssue counts MCP tools found with a schema problem, by
// server and status (rewritten = older-draft constructs translated; invalid =
// withheld from the model). It is recorded once per new or changed finding,
// not per turn, so a rising count means a connector shipped a new bad schema.
// Server names are bounded by the bundle catalog plus the per-family cap.
func RecordToolSchemaIssue(server, status string) {
	if server == "" {
		server = "unknown"
	}
	if status == "" {
		status = "unknown"
	}
	incCounter(nameToolSchemaIssues, "MCP tools found with an input schema problem, by server and status (rewritten or invalid).",
		[]string{"server", "status"}, []string{server, status}, 1)
}

// RecordToolContextReduction counts payloads compacted or evicted by the
// inner-step aggregate budget. kind is a small fixed vocabulary owned by
// agentcore (result_preview, result_evict, or input_evict).
func RecordToolContextReduction(kind string, n int) {
	if n <= 0 {
		return
	}
	if kind == "" {
		kind = "unknown"
	}
	incCounter(nameToolContextReductions, "Tool payload reductions performed before an inner model step.",
		[]string{"kind"}, []string{kind}, float64(n))
}

// RecordToolContextPressure publishes the latest estimated inner-step context
// size and pressure for a model. phase is before, after, target, or reserved;
// the fixed vocabulary keeps cardinality bounded.
func RecordToolContextPressure(model, phase string, tokens int, ratio float64) {
	if model == "" {
		model = "unknown"
	}
	if phase == "" {
		phase = "before"
	}
	labels := []string{"model", "phase"}
	values := []string{model, phase}
	setGauge(nameToolContextTokens, "Latest estimated token accounting for the inner model step.", labels, values, float64(tokens))
	setGauge(nameToolContextPressure, "Latest estimated inner-step context pressure ratio against the model window.", labels, values, ratio)
}

// RecordIPBlocked counts one request dropped by the IP access-control middleware
// (#314), labeled by the matching list: "allowlist" (no allowlist match) or
// "denylist" (explicitly blocked).
func RecordIPBlocked(reason string) {
	incCounter(nameIPBlocked, "Requests blocked by the IP access-control filter, by reason.",
		[]string{"reason"}, []string{reason}, 1)
}

// RecordDeadLetterQueued counts one task routed to the dead-letter queue (#253),
// labeled by the bounded reason class: "retry_exhausted" (a retryable failure
// that ran out of retries); the failure class of a non-retryable failure
// quarantined immediately (models.Failure*: "terminal", "cost_ceiling",
// "structured_output_format", …); "lease_recovery" (the crash-loop guard: a
// lease expired past the retry budget); or "outcome_unrecorded" (a run that
// finished but whose outcome never landed, dead-lettered by lease recovery
// instead of being run again). The label is deliberately a small fixed set
// rather than a per-task name: a task-name label would grow the time-series set
// without bound (the cardinality anti-pattern the #263 sandbox gauges call
// out). Per-task attribution lives in the task row's dead_letter_reason + the
// DLQ listing, not the metrics stream.
func RecordDeadLetterQueued(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	incCounter(nameDeadLettered, "Total tasks routed to the dead-letter queue, by reason class.",
		[]string{"reason"}, []string{reason}, 1)
}

// RecordWebhookTrigger counts one inbound webhook-triggered conversation request
// (#268), labeled by result ("ok" | "duplicate" | "rejected" | "throttled" |
// "error" | "conflict") and by
// slug. The slug label is populated ONLY for a CONFIGURED trigger (a bounded,
// operator-authored set); the rejected-unknown/bad-signature path passes an
// empty slug so an attacker probing arbitrary slugs cannot inflate the
// time-series set — the cardinality anti-pattern the #263 sandbox gauges call
// out. Per-trigger attribution beyond the configured set is not a metrics concern.
func RecordWebhookTrigger(slug, result string) {
	if result == "" {
		result = "unknown"
	}
	incCounter(nameWebhookTrig, "Total inbound webhook-triggered conversation requests, by slug and result.",
		[]string{"slug", "result"}, []string{slug, result}, 1)
}

// RecordChatRateLimited counts one chat request answered 429 by the per-user
// limiter, by the limit that tripped: "rpm", "day" or "concurrent". A fixed
// label set — the user is in the log line, not the metric.
func RecordChatRateLimited(reason string) {
	incCounter(nameChatRateLimited, "Chat requests rejected by the per-user rate limiter, by the limit that tripped.",
		[]string{"reason"}, []string{reason}, 1)
}

// RecordSSEReconnect counts one /stream reattach by how it was served:
// "within_buffer" (the live turn buffer), "db_fallback" (a frozen replay of a
// still-running turn from the database), "buffer_expired" (a finished turn
// replayed from the database) or "no_content" (nothing to replay). A fixed
// label set.
func RecordSSEReconnect(outcome string) {
	incCounter(nameSSEReconnects, "Chat SSE stream reattaches, by how the reattach was served.",
		[]string{"outcome"}, []string{outcome}, 1)
}

// RecordApprovalResume counts one resume-after-approval decision
// (docs/RESUME-AFTER-APPROVAL.md) that claimed settled cards, by outcome:
// "queued" (a resume turn was enqueued), "rate_limited" or "queue_full" (it
// was skipped and the conversation got a note). Bounded label set; the
// conversation and approval ids are in the audit log line, not the metric.
func RecordApprovalResume(outcome string) {
	if outcome == "" {
		outcome = "unknown"
	}
	incCounter(nameApprovalResumes, "Resume-after-approval decisions that claimed settled approval cards, by outcome.",
		[]string{"outcome"}, []string{outcome}, 1)
}

// RecordSLAWarn counts one in-flight task that crossed its SLA warn threshold
// (#274), labeled by the bounded task-name (the prompt's first line, capped —
// see slamonitor.TaskName). The count is per-tick: a task running past its warn
// threshold for N consecutive ticks increments N times, so the counter reflects
// sustained overruns, not just the first crossing.
func RecordSLAWarn(taskName string) {
	if taskName == "" {
		taskName = "untitled"
	}
	incCounter(nameSLAWarn, "Number of SLA warn-threshold crossings by in-flight tasks, by task name.",
		[]string{"task_name"}, []string{taskName}, 1)
}

// RecordSLAFail counts one in-flight task that crossed its SLA fail threshold
// (#274), labeled by the bounded task-name. The fail crossing also latches
// sla_breached=true on the task row (the monitor's one write); this counter is
// the alerting surface operators route from. A task is counted once per fail
// crossing until it leaves the in-flight set (terminal or re-queued).
func RecordSLAFail(taskName string) {
	if taskName == "" {
		taskName = "untitled"
	}
	incCounter(nameSLAFail, "Number of SLA fail-threshold breaches by in-flight tasks, by task name.",
		[]string{"task_name"}, []string{taskName}, 1)
}

// RecordTaskSkipped counts one skipped run of a scheduled task, labeled by the
// bounded outcome class: its pre-run gate (#269) declined it ("check_failed",
// the command exited with an unexpected code, or "check_error", the check
// itself errored — timeout/crash — and on_error was "skip"), or its person's
// budget is holding new work ("budget", docs/BUDGETS.md). The label is a small fixed set
// rather than a per-task name to bound the time-series cardinality (see
// RecordDeadLetterQueued). Pair with fleet_tasks_completed_total /
// fleet_tasks_failed_total so skip rate is visible in dashboards.
func RecordTaskSkipped(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	incCounter(nameTasksSkipped, "Total scheduled task runs skipped, by reason class.",
		[]string{"reason"}, []string{reason}, 1)
}

// RecordRunsPruned counts task runs deleted by the automatic retention sweep (#252).
func RecordRunsPruned(n int) {
	if n <= 0 {
		return
	}
	incCounter(nameRunsPruned, "Total scheduled task runs deleted by the retention sweep.", nil, nil, float64(n))
}

// RecordRecurrencesReconciled counts recurring schedules repaired by the
// scheduler's reconciliation sweep (#1116): terminal recurring occurrences
// whose post-completion successor spawn failed or was lost to a crash, now
// re-spawned. Every increment is a schedule that would previously have died
// silently, so a non-zero rate is worth an operator's glance (it means spawns
// are failing at completion time) even though the sweep itself healed them.
func RecordRecurrencesReconciled(n int) {
	if n <= 0 {
		return
	}
	incCounter(nameRecurrenceRepaired, "Total recurring schedules repaired by the recurrence reconciliation sweep.", nil, nil, float64(n))
}

// RecordLogsArchived records one log-archival sweep result (#272). On result
// "ok" it adds n to the per-row archived counter and bytesSaved (uncompressed
// minus stored) to the bytes-saved counter. On result "error" it counts one
// failed pass. Both label the per-row counter by result so a dashboard can chart
// success vs. failure.
func RecordLogsArchived(result string, n int, bytesSaved int64) {
	delta := n
	if result == "error" {
		delta = 1
	}
	incCounter(nameLogsArchived, "Total task logs archived by the log-archival sweep, by result.",
		[]string{"result"}, []string{result}, float64(delta))
	if bytesSaved > 0 {
		incCounter(nameLogsArchBytes, "Total bytes saved by the log-archival sweep (uncompressed minus stored).",
			nil, nil, float64(bytesSaved))
	}
}

// RecordHTTPRequest records one served request: a count by route/method/status
// and its latency in the duration histogram.
func RecordHTTPRequest(route, method, status string, durationSeconds float64) {
	incCounter(nameHTTPRequests, "Total HTTP requests by route, method, and status.",
		[]string{"route", "method", "status"}, []string{route, method, status}, 1)
	observeHistogram(nameHTTPDuration, "HTTP request latency in seconds.",
		[]string{"route", "method"}, []string{route, method}, durationSeconds)
}

// RecordTurnUsage records an agent turn's cost + token burn, labeled by model.
func RecordTurnUsage(model string, costUSD float64, promptTokens, completionTokens, cachedTokens int) {
	if model == "" {
		model = "unknown"
	}
	incCounter(nameCostUSD, "Cumulative LLM cost in USD by model.",
		[]string{"model"}, []string{model}, costUSD)
	tokens := []string{"model", "type"}
	incCounter(nameTokenUsage, "Cumulative token counts by model and type.", tokens, []string{model, "prompt"}, float64(promptTokens))
	incCounter(nameTokenUsage, "Cumulative token counts by model and type.", tokens, []string{model, "completion"}, float64(completionTokens))
	incCounter(nameTokenUsage, "Cumulative token counts by model and type.", tokens, []string{model, "cached"}, float64(cachedTokens))
}

// RecordTurnTimeout counts a turn that ended because its wall-clock deadline
// fired. kind is "interactive" or "scheduled".
func RecordTurnTimeout(kind string) {
	incCounter(nameTurnTimeouts, "Turn timeout events by kind.", []string{"kind"}, []string{kind}, 1)
}

// RecordToolCallOutOfRoster counts a model's call to a tool name that was not
// in its tool list (#1744), by model and bounded reason: deferred (a deferred
// tool called by name: rerouted through tool_call, or explained when it could
// not be; the Observer event's rerouted_to tells the two apart), the gate that
// removed the tool (narrowed, persona, opt_in, allowlist, schema) or unknown.
// The tool name is not a label: catalog names can be user-controlled.
func RecordToolCallOutOfRoster(model, reason string) {
	incCounter("fleet_tool_call_out_of_roster_total", "Model tool calls to a name not in the run's tool list, by model and reason.",
		[]string{"model", "reason"}, []string{model, reason}, 1)
}

func RecordProviderFailover(from, to, reason string) {
	incCounter("fleet_provider_failovers_total", "Cross-provider LLM failover attempts by configured provider and reason.",
		[]string{"from", "to", "reason"}, []string{from, to, reason}, 1)
}

// RecordModelEscalation counts one step of a "switch to the advanced model"
// suggestion (docs/CHAT-ESCALATION.md). source is model | signal | classifier;
// outcome is staged | suppressed | error | dismissed | accepted_<action>.
func RecordModelEscalation(source, outcome string) {
	incCounter("fleet_model_escalations_total", "Advanced-model suggestions in chat by who asked (model, signal, classifier) and outcome.",
		[]string{"source", "outcome"}, []string{source, outcome}, 1)
}

// RecordEscalationClassifierCheck counts one decision-model struggle check by
// mode (observe | suggest) and outcome (pushback | ok | error), once per
// check whether or not it answered in time.
func RecordEscalationClassifierCheck(mode, outcome string) {
	incCounter("fleet_escalation_classifier_checks_total", "Decision-model struggle checks on chat messages by mode and outcome.",
		[]string{"mode", "outcome"}, []string{mode, outcome}, 1)
}

// RecordEscalationClassifierLate counts struggle checks still running when the
// turn's grace window ended; each is also counted once, by its eventual
// outcome, in fleet_escalation_classifier_checks_total.
func RecordEscalationClassifierLate(mode string) {
	incCounter("fleet_escalation_classifier_late_total", "Decision-model struggle checks that answered after the turn's stream closed, by mode.",
		[]string{"mode"}, []string{mode}, 1)
}

func RecordGuardrailVerdict(source, mode, outcome string) {
	incCounter("fleet_guardrail_checks_total", "Host-side content guardrail checks by source, mode, and outcome.",
		[]string{"source", "mode", "outcome"}, []string{source, mode, outcome}, 1)
}

// RegisterActiveAgents wires the pull-at-scrape gauge for in-flight turns.
// interactive/scheduled are evaluated each scrape so the value is always live.
func RegisterActiveAgents(interactive, scheduled func() int) {
	RegisterGauge(nameActiveAgents, "Currently running agent turns by kind.", []string{"kind"}, func() []GaugeSample {
		return []GaugeSample{
			{Labels: []string{"interactive"}, Value: float64(interactive())},
			{Labels: []string{"scheduled"}, Value: float64(scheduled())},
		}
	})
}

// DiskSample is one filesystem measurement for the disk gauges, supplied by the
// caller so internal/metrics stays free of syscalls and of a dependency on the
// guard that produces it.
type DiskSample struct {
	// Available is false when the filesystem could not be measured; the gauges
	// are then left unpublished rather than reporting a misleading zero.
	Available  bool
	TotalBytes uint64
	FreeBytes  uint64
	// Shedding mirrors the guard's decision to hold back scheduled work.
	Shedding bool
}

// RegisterDiskGauges wires the pull-at-scrape gauges for host disk headroom and
// the backpressure decision derived from it. sample is evaluated each scrape.
//
// fleet_disk_shedding is the one to alert on: it is the box telling you it has
// already stopped claiming scheduled work. free_ratio is the one to chart —
// a ratio survives a disk resize where an absolute byte threshold would not.
func RegisterDiskGauges(sample func() DiskSample) {
	RegisterGauge(nameDiskTotalBytes, "Capacity in bytes of the filesystem holding the fleet data directory.", nil, func() []GaugeSample {
		s := sample()
		if !s.Available {
			return nil
		}
		return []GaugeSample{{Value: float64(s.TotalBytes)}}
	})
	RegisterGauge(nameDiskFreeBytes, "Unprivileged-writable free bytes on the filesystem holding the fleet data directory.", nil, func() []GaugeSample {
		s := sample()
		if !s.Available {
			return nil
		}
		return []GaugeSample{{Value: float64(s.FreeBytes)}}
	})
	RegisterGauge(nameDiskFreeRatio, "Free space as a fraction (0-1) of the filesystem holding the fleet data directory.", nil, func() []GaugeSample {
		s := sample()
		if !s.Available || s.TotalBytes == 0 {
			return nil
		}
		return []GaugeSample{{Value: float64(s.FreeBytes) / float64(s.TotalBytes)}}
	})
	// Published even when the sample failed: "not shedding" is the honest,
	// fail-open state, and an alert on this series must not go stale silently
	// just because one statfs errored.
	RegisterGauge(nameDiskShedding, "1 when free disk has fallen below the floor and scheduled work is being held back; 0 otherwise.", nil, func() []GaugeSample {
		v := 0.0
		if sample().Shedding {
			v = 1
		}
		return []GaugeSample{{Value: v}}
	})
}

// RegisterRuntimeGauges wires the Go runtime gauges — live goroutines and heap
// / total-reserved memory. Cheap enough to evaluate per scrape: NumGoroutine is
// a load of a counter, and ReadMemStats on a modern Go runtime does not
// stop-the-world for these fields.
//
// The point is trend, not instant value: a goroutine count that climbs
// monotonically across a day is a leak, and that shape is invisible in a
// point-in-time admin panel.
func RegisterRuntimeGauges() {
	RegisterGauge(nameGoroutines, "Goroutines currently running in the fleet process.", nil, func() []GaugeSample {
		return []GaugeSample{{Value: float64(runtime.NumGoroutine())}}
	})
	RegisterGauge(nameHeapBytes, "Bytes of allocated heap objects in the fleet process.", nil, func() []GaugeSample {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return []GaugeSample{{Value: float64(ms.HeapAlloc)}}
	})
	RegisterGauge(nameSysBytes, "Total bytes of memory obtained from the OS by the fleet process.", nil, func() []GaugeSample {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return []GaugeSample{{Value: float64(ms.Sys)}}
	})
}

// RegisterSandboxPoolSize wires the pull-at-scrape gauge for warm sandbox depth.
func RegisterSandboxPoolSize(size func() int) {
	RegisterGauge(nameSandboxPool, "Warm sandbox containers currently parked in the pool.", nil, func() []GaugeSample {
		return []GaugeSample{{Value: float64(size())}}
	})
}

// RecordSandboxResourceUsage publishes one finished sandbox run's resource
// telemetry (#263): peak CPU %, peak resident memory, the configured memory
// limit, peak PID count, and cumulative block I/O. The gauges are last-write-
// wins (no task_id label — see the const block for the cardinality rationale)
// and io is split read/write via a `direction` label. netReported gates the
// network I/O series so NoNetwork runs don't publish misleading zeros.
//
// This is observability sampled read-only from `podman stats`; it never alters
// sandbox isolation or limits.
func RecordSandboxResourceUsage(cpuPeak float64, memPeakBytes, memLimitBytes, blockInBytes, blockOutBytes, pidsPeak uint64, netReported bool, netInBytes, netOutBytes uint64) {
	setGauge(nameSandboxCPUUsage, "Peak sandbox CPU percent for the most recently finished task run.", nil, nil, cpuPeak)
	setGauge(nameSandboxMemUsage, "Peak sandbox resident memory in bytes for the most recently finished task run.", nil, nil, float64(memPeakBytes))
	if memLimitBytes > 0 {
		setGauge(nameSandboxMemLimit, "Configured sandbox memory limit in bytes (from the most recently finished task run).", nil, nil, float64(memLimitBytes))
	}
	setGauge(nameSandboxPidsPeak, "Peak sandbox PID count for the most recently finished task run.", nil, nil, float64(pidsPeak))
	ioLabels := []string{"direction"}
	setGauge(nameSandboxIOBytes, "Cumulative sandbox block I/O bytes for the most recently finished task run, by direction.", ioLabels, []string{"read"}, float64(blockInBytes))
	setGauge(nameSandboxIOBytes, "Cumulative sandbox block I/O bytes for the most recently finished task run, by direction.", ioLabels, []string{"write"}, float64(blockOutBytes))
	if netReported {
		setGauge(nameSandboxIOBytes, "Cumulative sandbox block I/O bytes for the most recently finished task run, by direction.", ioLabels, []string{"net_in"}, float64(netInBytes))
		setGauge(nameSandboxIOBytes, "Cumulative sandbox block I/O bytes for the most recently finished task run, by direction.", ioLabels, []string{"net_out"}, float64(netOutBytes))
	}
	incCounter(nameSandboxRunsObserved, "Total sandbox runs for which resource telemetry was collected.", nil, nil, 1)
}
