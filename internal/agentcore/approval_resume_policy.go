package agentcore

import (
	"fmt"
	"strings"

	"github.com/ElcanoTek/fleet/internal/tools"
)

// Resume after approval (docs/RESUME-AFTER-APPROVAL.md, ADR-0083).
//
// An approval card resolves outside any turn: the outcome is written to the
// conversation's history, and the model only reads it when the user types
// again. agent_policy.critical_tool_resume lets a bundle say "for these tools,
// start one new turn when the card is settled", so an agent that promised to
// verify an approved write actually does. A member is a critical suffix, or
// the exact name of one of fleet's own tools that stage a card for some of
// their calls (gatedCardTools). This file is only the policy half:
// which tools opted in and how many automatic resumes a conversation may start
// per hour. The turn itself is started by the chat server (internal/httpapi
// approval_resume.go) through the ordinary queued-turn path, so it runs under
// the same agentcore.Run governance as any other turn.

const (
	// DefaultResumeMaxPerHour is the per-conversation cap on automatic resumes
	// in a rolling hour when the bundle does not set one. Every resume follows
	// a settled card (a person's click, or a timeout), so the cap is a
	// backstop against a loop (a short per-tool timeout re-staging forever),
	// not the expected rate.
	DefaultResumeMaxPerHour = 10
	// MaxResumeMaxPerHour bounds what a bundle may declare: one a minute.
	MaxResumeMaxPerHour = 60
)

// gatedCardTools are fleet's own tools that stage an approval card for some of
// their calls without being in critical_tools (interactive_gates.go): bash for
// a risky command, playwright_browser and connector_studio for a step that
// changes a page, and connector_studio and chat_patrol for the actions that
// change a connector or a patrol. A card for one of them can resume like a
// critical tool's. Listing one in critical_tools as well only for this would
// cost more than it buys: in chat their own gates still decide which calls get
// a card (checkCriticalToolApproval leaves them to those gates), but a
// scheduled run would hold every call of the tool until its audit passed, and
// the suffix would make every MCP tool ending in the same name critical. The
// handler-only tools (schedule_task, manage_tasks, preview_email,
// suggest_advanced_model) are not here: their cards never resume
// (approval_resume.go).
var gatedCardTools = map[string]bool{
	toolNameBash:              true,
	toolNamePlaywrightBrowser: true,
	toolNameConnectorStudio:   true,
	tools.ChatPatrolToolName:  true,
}

// buildResumeSet resolves critical_tool_resume and its hourly cap. A critical
// member matches by suffix, like critical_tools. A member naming one of
// gatedCardTools that is not critical, or is critical in notify mode (notify
// applies to the critical gate, which leaves these tools to their own gates,
// so they still stage cards), matches that tool's name exactly: a suffix
// would reach other tools, such as an MCP server's "x_bash", which the entry
// never named. Any other member that is not critical is dropped and reported
// (the entry would do nothing, and it is most likely a typo), and so is a
// critical one declared notify mode (it runs without a card). An out-of-range
// cap is reported and replaced by the default.
func buildResumeSet(p AgentPolicy, critical map[string]bool) (suffixes, exact map[string]bool, limit int, problems []string) {
	suffixes = make(map[string]bool, len(p.CriticalToolResume))
	exact = map[string]bool{}
	notify := map[string]bool{}
	for k, v := range p.CriticalToolModes {
		if strings.EqualFold(strings.TrimSpace(v), ApprovalModeNotify) {
			notify[strings.TrimSpace(k)] = true
		}
	}
	for _, s := range p.CriticalToolResume {
		s = strings.TrimSpace(s)
		if s == "" || suffixes[s] || exact[s] {
			continue
		}
		runsWithoutCard := notify[s] && !nonReversibleSuffixes[s]
		switch {
		case gatedCardTools[s] && (!critical[s] || runsWithoutCard):
			exact[s] = true
			continue
		case !critical[s]:
			problems = append(problems, fmt.Sprintf("ignoring critical_tool_resume member %q: it is neither in critical_tools nor one of fleet's own tools that stage their own cards (bash, chat_patrol, connector_studio, playwright_browser), so nothing would resume", s))
			continue
		case runsWithoutCard:
			problems = append(problems, fmt.Sprintf("ignoring critical_tool_resume member %q: its critical_tool_modes entry is notify, so it runs without a card and there is no approval to resume after", s))
			continue
		}
		suffixes[s] = true
	}
	limit = p.CriticalToolResumeMaxPerHour
	switch {
	case limit == 0:
		limit = DefaultResumeMaxPerHour
	case limit < 0 || limit > MaxResumeMaxPerHour:
		problems = append(problems, fmt.Sprintf("critical_tool_resume_max_per_hour %d is outside 1..%d; using the default %d", limit, MaxResumeMaxPerHour, DefaultResumeMaxPerHour))
		limit = DefaultResumeMaxPerHour
	}
	return suffixes, exact, limit, problems
}

// ResumeAfterApprovalProblems is the preflight face of buildResumeSet, for
// `fleet validate-config`: the members ConfigureAgentPolicy would drop and an
// out-of-range cap, checked against the same merged critical list the gate
// uses (base email suffixes included).
func ResumeAfterApprovalProblems(p AgentPolicy) []string {
	critical := make(map[string]bool, len(baseCriticalToolSuffixes)+len(p.CriticalToolSuffixes))
	for _, s := range baseCriticalToolSuffixes {
		critical[s] = true
	}
	for _, s := range p.CriticalToolSuffixes {
		if s != "" {
			critical[s] = true
		}
	}
	_, _, _, problems := buildResumeSet(p, critical)
	return problems
}

// ResumeAfterApproval reports whether a settled approval card for toolName
// starts a resume turn: the bundle lists in critical_tool_resume a critical
// suffix it matches (the tool name equals the suffix or ends with
// "_<suffix>", as for critical_tools), or its own name when it is one of
// gatedCardTools.
func ResumeAfterApproval(toolName string) bool {
	policyMu.RLock()
	defer policyMu.RUnlock()
	if activeResumeExact[toolName] {
		return true
	}
	for suffix := range activeResume {
		if suffixMatches(toolName, suffix) {
			return true
		}
	}
	return false
}

// ResumeAfterApprovalEnabled reports whether any tool opted in. When false
// the chat server does no resume bookkeeping at all, so a bundle without the
// key behaves exactly as before.
func ResumeAfterApprovalEnabled() bool {
	policyMu.RLock()
	defer policyMu.RUnlock()
	return len(activeResume) > 0 || len(activeResumeExact) > 0
}

// ResumeMaxPerHour is the installed per-conversation hourly cap.
func ResumeMaxPerHour() int {
	policyMu.RLock()
	defer policyMu.RUnlock()
	return activeResumeMaxPerHour
}
