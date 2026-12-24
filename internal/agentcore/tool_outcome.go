package agentcore

import (
	"regexp"
	"strings"
)

// ToolOutcome says what a tool call's result means. The run loop has one error
// flag, and it answers a gated call through the blocked path, so a card shown
// to the user and a crashed tool both come back flagged. Readers that count
// failures (the chat's tool_call_log) classify the result instead.
type ToolOutcome string

const (
	OutcomeSucceeded          ToolOutcome = "succeeded"
	OutcomeAwaitingApproval   ToolOutcome = "awaiting_approval"   // a persisted card waits on the user
	OutcomePreviewDisplayed   ToolOutcome = "preview_displayed"   // an email draft is on screen
	OutcomeProposalStaged     ToolOutcome = "proposal_staged"     // a memory, note, skill or model-switch card
	OutcomeValidationFailed   ToolOutcome = "validation_failed"   // the arguments or content were refused
	OutcomeCredentialRejected ToolOutcome = "credential_rejected" //nolint:gosec // G101: an outcome name (the service refused the credential), not a credential.
	OutcomePolicyDenied       ToolOutcome = "policy_denied"       // a gate, guard or the user's own setting said no
	OutcomeCancelled          ToolOutcome = "cancelled"           // the run ended before it ran or finished
	OutcomeExecutionFailed    ToolOutcome = "execution_failed"
	OutcomeUnknown            ToolOutcome = "unknown_outcome" // it failed, and may have taken effect
)

// IsError reports whether the call did not do what it is for.
func (o ToolOutcome) IsError() bool {
	switch o {
	case OutcomeSucceeded, OutcomeAwaitingApproval, OutcomePreviewDisplayed, OutcomeProposalStaged:
		return false
	default:
		return true
	}
}

// ToolResultFacts is what a finished call left behind.
type ToolResultFacts struct {
	Tool   string
	Text   string
	IsErr  bool
	NotRun bool
	// CardStaged reports whether this approval, preview or suggestion id names
	// a card that was persisted and announced in the same turn. The text alone
	// is not proof: any failing tool can print "APPROVAL_REQUIRED". Nil means
	// no such evidence, so no card is credited.
	CardStaged func(id string) bool
}

// proposalGates are the tools whose every result is a proposal gate's own text,
// with the prefix that says a card was staged. Bound to the tool, so the same
// words from another tool prove nothing.
var proposalGates = map[string]string{
	"propose_memory": MemoryProposedPrefix,
	"propose_note":   NoteProposedPrefix,
	"propose_skill":  SkillProposedPrefix,
}

var (
	// stagedApprovalRe is the gates' success wording. The failure wording says
	// "could not stage", and APPROVAL_BLOCKED names ANOTHER call's card.
	stagedApprovalRe = regexp.MustCompile(`staged for (?:explicit )?user approval \(approval_id=([^\s()]+)\)`)
	previewIDRe      = regexp.MustCompile(`\(preview_id=([^\s()]+)\)`)
	suggestionIDRe   = regexp.MustCompile(`\(suggestion_id=([^\s()]+)\)`)

	policyDeniedRe = regexp.MustCompile(`^(?:APPROVAL_DENIED:|APPROVAL_BLOCKED:|BLOCKED:|LOOP_GUARD\b|(?i:safety (?:limit|guard)):|SUGGESTION_SUPPRESSED:|` +
		`(?:PREVIEW|SUGGESTION|SCHEDULE_TASK|MANAGE_TASKS|(?:MEMORY|NOTE|SKILL)_PROPOSAL)_UNAVAILABLE:)`)
	// validationFailedRe: fleet's own refusals at the start of the text, then
	// the bundles' email lint codes (EI003, EM002, …) and argument errors.
	validationFailedRe = regexp.MustCompile(`^(?:[A-Z_]+_REFUSED|UI_INVALID):|\bE[A-Z]\d{3}\b|_args_invalid\b|(?i:\binvalid (?:arguments|parameters|input)\b|unresolved \$\{tool:)`)

	credentialRejectedRe = regexp.MustCompile(`^[A-Z_]+_KEY_REJECTED:|(?i:\b(?:invalid_grant|invalid_api_key|invalid_token|token_expired|unauthorized)\b|\bhttp[ /]*401\b)`)
)

// ClassifyToolOutcome classifies one finished call. A card counts as shown only
// on positive evidence; anything unrecognized that was flagged as an error
// stays a failure.
func ClassifyToolOutcome(r ToolResultFacts) ToolOutcome {
	text := strings.TrimSpace(r.Text)
	if r.NotRun || (r.IsErr && text == NotRunRefusal) {
		return OutcomeCancelled
	}
	if !r.IsErr {
		return OutcomeSucceeded
	}
	if o, ok := stagedOutcome(r, text); ok {
		return o
	}
	switch {
	case policyDeniedRe.MatchString(text):
		return OutcomePolicyDenied
	// Before the word matches below: "may have acted" is the reading that
	// must not be lost.
	case callOutcomeUnknown(r.Tool, text):
		return OutcomeUnknown
	case validationFailedRe.MatchString(text):
		return OutcomeValidationFailed
	case credentialRejectedRe.MatchString(text):
		return OutcomeCredentialRejected
	case strings.Contains(text, "context canceled"):
		return OutcomeCancelled
	}
	if code, ok := resultStatusCode(text); ok && code == 401 {
		return OutcomeCredentialRejected
	}
	return OutcomeExecutionFailed
}

// stagedOutcome recognizes a flagged result that is a gate's success.
func stagedOutcome(r ToolResultFacts, text string) (ToolOutcome, bool) {
	carded := func(re *regexp.Regexp) bool {
		m := re.FindStringSubmatchIndex(text)
		if m == nil || r.CardStaged == nil || !r.CardStaged(text[m[2]:m[3]]) {
			return false
		}
		// An error quoted by a "could not stage (…)" text is not the gate
		// saying it staged.
		return !strings.Contains(strings.ToLower(text[:m[0]]), "could not stage")
	}
	switch {
	case strings.HasPrefix(text, "APPROVAL_REQUIRED:"):
		return OutcomeAwaitingApproval, carded(stagedApprovalRe)
	case r.Tool == toolNamePreviewEmail && strings.HasPrefix(text, PreviewDisplayedPrefix):
		return OutcomePreviewDisplayed, carded(previewIDRe)
	case r.Tool == "suggest_advanced_model" && strings.HasPrefix(text, "SUGGESTION_DISPLAYED:"):
		return OutcomeProposalStaged, carded(suggestionIDRe)
	case r.Tool == "propose_memory" && strings.HasPrefix(text, MemoryNotNeededPrefix):
		return OutcomeSucceeded, true // no card was due
	}
	prefix := proposalGates[r.Tool]
	return OutcomeProposalStaged, prefix != "" && strings.HasPrefix(text, prefix)
}
