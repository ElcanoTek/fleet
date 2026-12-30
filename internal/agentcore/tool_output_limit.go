package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The model-visible output boundary has two limits. Operators may lower the
// operational limit, but no configuration can raise or disable the hard one.
// Keeping the hard maximum explicit also bounds future AgentTool routes that do
// not have a useful tool-specific production cap of their own.
const (
	defaultMaxToolOutputBytes = tools.ViewFileDefaultLimit
	// HardMaxToolOutputBytes is the non-disableable maximum for one rendered
	// tool result, including its truncation envelope.
	HardMaxToolOutputBytes = 128 * 1024
	// MinMaxToolOutputBytes leaves enough room for a valid structured envelope.
	// Smaller legacy env values are clamped rather than producing invalid JSON.
	MinMaxToolOutputBytes = 1024
)

var maxToolOutputBytesOnce struct {
	sync.Once
	v int
}

// maxToolOutputOverride is the admin-settings live override; nil means use the
// environment/default. The resolved value is normalized on every read so even
// a stale persisted zero or an oversized override cannot bypass the hard cap.
var maxToolOutputOverride atomic.Pointer[int]

// SetMaxToolOutputBytes installs the process-wide admin override. A negative
// value clears it; zero selects the safe default (it no longer disables the
// boundary), and positive values are clamped to the documented range.
func SetMaxToolOutputBytes(n int) {
	if n < 0 {
		maxToolOutputOverride.Store(nil)
		return
	}
	maxToolOutputOverride.Store(&n)
}

// EnvMaxToolOutputBytes returns the effective, normalized env-derived ceiling
// so the admin panel reports the value Fleet actually enforces.
func EnvMaxToolOutputBytes() int { return normalizeToolOutputLimit(envMaxToolOutputBytes()) }

func maxToolOutputBytes() int {
	if p := maxToolOutputOverride.Load(); p != nil {
		return normalizeToolOutputLimit(*p)
	}
	return normalizeToolOutputLimit(envMaxToolOutputBytes())
}

func normalizeToolOutputLimit(n int) int {
	if n <= 0 {
		return defaultMaxToolOutputBytes
	}
	if n < MinMaxToolOutputBytes {
		return MinMaxToolOutputBytes
	}
	if n > HardMaxToolOutputBytes {
		return HardMaxToolOutputBytes
	}
	return n
}

func envMaxToolOutputBytes() int {
	maxToolOutputBytesOnce.Do(func() {
		maxToolOutputBytesOnce.v = defaultMaxToolOutputBytes
		if s := envreg.Get("FLEET_MAX_TOOL_OUTPUT_BYTES"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				maxToolOutputBytesOnce.v = n
			}
		}
	})
	return maxToolOutputBytesOnce.v
}

// modelOutputBoundaryTool is the final rendering boundary around an AgentTool.
// Registration normally wraps it outside the policy/redaction layers. It still
// repeats the idempotent output-governance chain itself so auxiliary calls and
// any future raw registration route cannot stage ungoverned bytes. The same
// wrapper is used for native, loader, direct/deferred MCP, disclosure-bridge,
// and media responses.
type modelOutputBoundaryTool struct {
	inner fantasy.AgentTool
	info  fantasy.ToolInfo
}

type outputGovernanceState struct{ governed atomic.Bool }
type outputGovernanceStateKey struct{}

func ensureOutputGovernanceState(ctx context.Context) context.Context {
	if state, ok := ctx.Value(outputGovernanceStateKey{}).(*outputGovernanceState); ok && state != nil {
		return ctx
	}
	return context.WithValue(ctx, outputGovernanceStateKey{}, &outputGovernanceState{})
}

func markOutputGoverned(ctx context.Context) {
	if state, ok := ctx.Value(outputGovernanceStateKey{}).(*outputGovernanceState); ok && state != nil {
		state.governed.Store(true)
	}
}

func outputAlreadyGoverned(ctx context.Context) bool {
	state, ok := ctx.Value(outputGovernanceStateKey{}).(*outputGovernanceState)
	return ok && state != nil && state.governed.Load()
}

type boundedModelToolError struct {
	cause   error
	message string
}

func (e *boundedModelToolError) Error() string { return e.message }
func (e *boundedModelToolError) Unwrap() error { return e.cause }

func (g *modelOutputBoundaryTool) Info() fantasy.ToolInfo { return g.info }
func (g *modelOutputBoundaryTool) ProviderOptions() fantasy.ProviderOptions {
	return g.inner.ProviderOptions()
}
func (g *modelOutputBoundaryTool) SetProviderOptions(opts fantasy.ProviderOptions) {
	g.inner.SetProviderOptions(opts)
}
func (g *modelOutputBoundaryTool) Run(ctx context.Context, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	ctx = ensureOutputGovernanceState(ctx)
	// One settle scope for the call, so the passes here and the framing's
	// inside share one afterRunSettleBudget (settleContext).
	ctx, closeSettle := withSettleScope(ctx)
	defer closeSettle()
	resp, err := g.inner.Run(ctx, params)
	name := g.info.Name
	if err != nil {
		// Fantasy stores a non-nil Go error directly as the tool result and ignores
		// ToolResponse.Content. Govern and bound Error() here as well, otherwise a
		// tool (or future adapter) could bypass the final boundary by returning its
		// oversized payload as an error. Unwrap preserves errors.Is/As for callers.
		if !outputAlreadyGoverned(ctx) || resp.Content == "" {
			resp.Type = "text"
			resp.Content = err.Error()
			resp.Data = nil
			resp.MediaType = ""
			resp.IsError = true
			resp = governFinalToolResponse(ctx, name, resp)
			markOutputGoverned(ctx)
		} else {
			// An inner policy wrapper already converted this error into the exact
			// governed bytes it recorded. Preserve those bytes at the outer history
			// boundary instead of reconstructing the raw error and drifting audit.
			resp.Type = "text"
			resp.Data = nil
			resp.MediaType = ""
			resp.IsError = true
		}
		resp = boundModelVisibleToolResponse(ctx, name, params.ID, resp)
		return resp, &boundedModelToolError{cause: err, message: resp.Content}
	}
	if !outputAlreadyGoverned(ctx) {
		resp = governFinalToolResponse(ctx, name, resp)
		markOutputGoverned(ctx)
	}
	resp = boundModelVisibleToolResponse(ctx, name, params.ID, resp)
	return resp, err
}

// governFinalToolResponse is intentionally idempotent with the inner route
// wrappers. Keeping it at the actual history boundary makes governance-before-
// retention a structural property rather than an assumption about callers.
func governFinalToolResponse(ctx context.Context, toolName string, resp fantasy.ToolResponse) fantasy.ToolResponse {
	if resp.Content == "" {
		return resp
	}
	var blocked bool
	resp.Content, blocked = governToolOutput(ctx, toolName, resp.Content)
	if blocked {
		resp.IsError = true
	}
	return resp
}

func withModelOutputBoundary(t fantasy.AgentTool) fantasy.AgentTool {
	if t == nil {
		return nil
	}
	if _, ok := t.(*modelOutputBoundaryTool); ok {
		return t
	}
	// Fantasy's typed tool computes and caches its schema lazily in Info(). Cache
	// the immutable result while registration is single-threaded; calling Info
	// for the first time from parallel Run calls races inside that upstream cache.
	return &modelOutputBoundaryTool{inner: t, info: t.Info()}
}

// BoundModelOutputTools installs the final rendering boundary used by
// agentcore.Run and by auxiliary Fantasy calls that replay its governed roster.
// It does not add an authorization path; callers remain responsible for
// supplying tools that already passed the run's registration gates.
func BoundModelOutputTools(in []fantasy.AgentTool) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, 0, len(in))
	for _, t := range in {
		if t != nil {
			out = append(out, withModelOutputBoundary(t))
		}
	}
	return out
}

// GovernAndBoundModelVisibleToolTextFull applies the same post-execution
// boundary to one-shot tool paths that intentionally run outside Fantasy's
// agent loop, notably human-approved actions. The returned bounded text is
// safe to persist/replay; blocked governance decisions are reflected in the
// returned error flag. It also returns the governed text before the size
// bound: redaction, PII
// and guardrail screening applied, a long result not yet cut to the
// model-visible ceiling. It is the text a display-only reader of the whole
// result may use (an approval's result card, docs/APPROVAL-RESULT-CARDS.md),
// the same governed-but-unbounded form a policy's result record gets
// (policyResultText). Governance runs once.
func GovernAndBoundModelVisibleToolTextFull(ctx context.Context, toolName, toolCallID, content string, isError bool) (bounded string, isErr bool, governed string) {
	resp := fantasy.NewTextResponse(content)
	resp.IsError = isError
	resp = governFinalToolResponse(ctx, toolName, resp)
	governed = resp.Content
	resp = boundModelVisibleToolResponse(ctx, toolName, toolCallID, resp)
	return resp.Content, resp.IsError, governed
}

// GovernAndBoundModelVisibleToolTextWithTrailer is
// GovernAndBoundModelVisibleToolTextFull for a result that carries one of
// fleet's own labelled trailers (an approval's narrowing or stop line). The
// tool's text is governed and bounded to what the output limit leaves after
// the trailer (at least approvalTrailerTextFloor); the trailer follows it
// whole.
//
// The trailer must be fleet's own text with nothing model- or tool-authored
// in it (the narrowing line names staged positions only). It is the consent
// record the model needs to read even when governance blocks the tool's
// text, so it is never blocked or truncated: it only passes the secret
// redactor, which cannot block. A blocked tool text still makes the whole
// result an error. The limit is the one live now, when the call settles, not
// the one live when the trailer was accepted: an operator may have lowered it
// while the call ran. The tool's text keeps at least approvalTrailerTextFloor
// bytes, so the whole stays within any limit the deployment can be set to
// whenever the trailer fits ApprovalTrailerRoom, which callers check before
// they accept it. governed is the governed tool text without the trailer. An
// empty trailer is GovernAndBoundModelVisibleToolTextFull.
func GovernAndBoundModelVisibleToolTextWithTrailer(ctx context.Context, toolName, toolCallID, content string, isError bool, trailer string) (bounded string, isErr bool, governed string) {
	if trailer == "" {
		return GovernAndBoundModelVisibleToolTextFull(ctx, toolName, toolCallID, content, isError)
	}
	gt := toolRedactor().Redact(trailer)
	resp := fantasy.NewTextResponse(content)
	resp.IsError = isError
	resp = governFinalToolResponse(ctx, toolName, resp)
	governed = resp.Content
	budget := max(maxToolOutputBytes()-len(gt)-2, approvalTrailerTextFloor)
	resp = boundModelVisibleToolResponseExact(ctx, toolName, toolCallID, resp, budget)
	return strings.TrimRight(resp.Content, "\n") + "\n\n" + gt, resp.IsError, governed
}

type toolOutputEnvelope struct {
	FleetEnvelope    string `json:"_fleet_envelope,omitempty"`
	Tool             string `json:"tool"`
	OriginalBytes    int    `json:"original_bytes"`
	ShownBytes       int    `json:"shown_bytes"`
	Truncated        bool   `json:"truncated"`
	Format           string `json:"format"`
	Preview          string `json:"preview,omitempty"`
	BinarySuppressed bool   `json:"binary_suppressed,omitempty"`
	MediaType        string `json:"media_type,omitempty"`
	ArtifactPath     string `json:"artifact_path,omitempty"`
	RecoveryAction   string `json:"recovery_action"`
}

const fleetToolOutputEnvelopeV1 = "tool-output/v1"

// boundModelVisibleToolResponse converts oversized or binary responses into a
// compact envelope whose TOTAL encoded size is within the effective limit. Text
// artifacts are staged only here, after the inner wrapper's redaction, PII, and
// guardrail decisions. Media bytes are never base64-encoded into model context.
func boundModelVisibleToolResponse(ctx context.Context, toolName, toolCallID string, resp fantasy.ToolResponse) fantasy.ToolResponse {
	return boundModelVisibleToolResponseWithin(ctx, toolName, toolCallID, resp, maxToolOutputBytes())
}

// passesModelVisibleBoundary reports whether boundModelVisibleToolResponseWithin
// would hand resp back unchanged under limit: a text response within the
// limit that carries no encoded binary. Pure — it stages nothing. The caller
// passes the limit it bounded with rather than rereading the live one, which
// an operator can lower (admin settings) between the two reads.
func passesModelVisibleBoundary(resp fantasy.ToolResponse, limit int) bool {
	if len(resp.Data) > 0 || resp.Type == "image" || resp.Type == "media" {
		return false
	}
	limit = min(max(normalizeToolOutputLimit(limit), approvalTrailerTextFloor), HardMaxToolOutputBytes)
	return len(resp.Content) <= limit && !containsEncodedBinary(resp.Content)
}

// boundModelVisibleToolResponseWithin is boundModelVisibleToolResponse for an
// explicit limit (normalized to the documented range).
func boundModelVisibleToolResponseWithin(ctx context.Context, toolName, toolCallID string, resp fantasy.ToolResponse, limit int) fantasy.ToolResponse {
	return boundModelVisibleToolResponseExact(ctx, toolName, toolCallID, resp, normalizeToolOutputLimit(limit))
}

// approvalTrailerTextFloor is the least room a tool's own text keeps beside
// fleet's approval trailer: enough for the truncation envelope that says
// where the full output went. Below MinMaxToolOutputBytes on purpose, so the
// tool text plus the trailer can stay within an operator limit near the
// minimum.
const approvalTrailerTextFloor = 256

// ApprovalTrailerRoom is the most bytes fleet's approval trailer may take so
// that the bounded tool text (at least approvalTrailerTextFloor) and the
// trailer together stay within the output limit. It is the room at the
// LOWEST limit the deployment can be set to (MinMaxToolOutputBytes), not at
// the limit live now: a trailer is accepted when the person decides, but the
// result is bounded when the call settles, and an operator can lower the live
// limit (admin settings) in between. A trailer that fits this room fits
// beside the floor under every limit, so no later change can push a settled
// result past its ceiling. A trailer that is never shortened (the narrowing
// line) and is longer is refused before the call runs.
func ApprovalTrailerRoom() int {
	return MinMaxToolOutputBytes - approvalTrailerTextFloor - 2
}

// ApprovalTrailerSpare is how many more bytes fleet's trailer may take under a
// tool text of textLen bytes, beside the trailerLen it has, before the text
// would be cut to the output limit live now. It is for an optional last line,
// written when the call settles; the lines a decision depends on fit
// ApprovalTrailerRoom.
func ApprovalTrailerSpare(textLen, trailerLen int) int {
	const separators = 4 // "\n\n" before the trailer and before the new line
	return maxToolOutputBytes() - max(textLen, approvalTrailerTextFloor) - trailerLen - separators
}

// boundModelVisibleToolResponseExact is boundModelVisibleToolResponseWithin
// for a limit taken as given (at least approvalTrailerTextFloor, at most the
// hard maximum) rather than raised to MinMaxToolOutputBytes: the room a
// trailer leaves.
func boundModelVisibleToolResponseExact(ctx context.Context, toolName, toolCallID string, resp fantasy.ToolResponse, limit int) fantasy.ToolResponse {
	limit = min(max(limit, approvalTrailerTextFloor), HardMaxToolOutputBytes)
	if len(resp.Data) > 0 || resp.Type == "image" || resp.Type == "media" {
		// Both fields are discarded at this boundary. Count both so a custom
		// media tool carrying a caption alongside binary data cannot underreport
		// how many model-visible bytes were suppressed.
		original := len(resp.Data) + len(resp.Content)
		env := toolOutputEnvelope{
			Tool:             boundedToolName(toolName),
			OriginalBytes:    original,
			Truncated:        true,
			Format:           "media",
			BinarySuppressed: true,
			MediaType:        resp.MediaType,
			RecoveryAction:   "Re-run the tool so it saves the media in the conversation workspace and returns a workspace-relative path.",
		}
		resp.Type = "text"
		resp.Content = renderJSONEnvelope(env, "", limit)
		resp.Data = nil
		resp.MediaType = ""
		metrics.RecordToolOutputTruncation(toolName, "media")
		return resp
	}

	content := resp.Content
	mcp := strings.HasPrefix(toolName, "mcp_")
	if mcp {
		limit = min(limit, defaultMaxToolOutputBytes)
	}
	encodedBinary := containsEncodedBinary(content)
	if len(content) <= limit && !encodedBinary && (!mcp || estimatedOutputTokens(content) <= mcpTokenLimit) {
		return resp
	}

	format := "text"
	if looksLikeJSONDocument(content) {
		format = "json"
	}
	artifactPath := ""
	if !encodedBinary {
		var artifactErr error
		artifactPath, artifactErr = stageModelOutputArtifact(ctx, toolName, toolCallID, format, content)
		switch {
		case artifactErr == nil:
			metrics.RecordToolOutputArtifact("success")
		case errors.Is(artifactErr, tools.ErrModelOutputArtifactScope):
			metrics.RecordToolOutputArtifact("unavailable")
		case errors.Is(artifactErr, tools.ErrModelOutputArtifactCapacity), errors.Is(artifactErr, tools.ErrModelOutputArtifactTooLarge):
			metrics.RecordToolOutputArtifact("capacity")
		default:
			metrics.RecordToolOutputArtifact("failure")
			logging.From(ctx).Error("agentcore: failed to stage governed output artifact", "tool", boundedToolName(toolName), "err", artifactErr)
		}
	}

	recovery := fmt.Sprintf("Re-run %s with narrower filters, pagination, or a workspace-file output.", boundedToolName(toolName))
	if encodedBinary {
		recovery = fmt.Sprintf("Re-run %s so it writes the encoded/binary value directly to a conversation workspace file and returns only the workspace-relative path; binary previews are intentionally unavailable.", boundedToolName(toolName))
	}
	if artifactPath != "" {
		recovery = fmt.Sprintf("Use view_file with path %q and offset/limit chunks no larger than %d bytes to inspect the governed full output.", artifactPath, artifactRecoveryChunkBytes(limit))
	}
	env := toolOutputEnvelope{
		Tool:             boundedToolName(toolName),
		OriginalBytes:    len(content),
		Truncated:        true,
		Format:           format,
		BinarySuppressed: encodedBinary,
		ArtifactPath:     artifactPath,
		RecoveryAction:   recovery,
	}
	fullGoverned := content
	if mcp && !encodedBinary {
		if preview := tablePreview(content, format); preview != "" {
			content = preview
		}
	}
	if format == "json" {
		resp.Content = renderJSONEnvelope(env, content, limit)
	} else {
		resp.Content = renderTextEnvelope(env, content, limit)
	}
	if !resp.IsError && !encodedBinary {
		recordGovernedToolOutput(ctx, toolCallID, resp.Content, fullGoverned)
	}
	resp.Type = "text"
	resp.Data = nil
	resp.MediaType = ""
	metrics.RecordToolOutputTruncation(toolName, format)
	logging.From(ctx).Info("agentcore: bounded tool output", "tool", env.Tool, "from_bytes", len(content), "to_bytes", len(resp.Content), "limit", limit, "format", format, "binary_suppressed", encodedBinary)
	return resp
}

// stageModelOutputArtifact stages content as the call's full-output artifact.
// The result is kept whether or not its run still runs, so staging runs on
// settleContext: a call that was running when its run ended keeps its
// artifact, and its envelope names the file instead of telling the model to
// re-run the tool. On a live run it is bounded as it always was, by the run
// (each sandbox file op has its own limit); once the run has ended, by what is
// left of afterRunSettleBudget. When the run's end poisoned the sandbox it
// fails at once, and the envelope has no artifact, as for any failed staging.
func stageModelOutputArtifact(ctx context.Context, toolName, toolCallID, format, content string) (string, error) {
	sctx, release := settleContext(ctx)
	defer release()
	return tools.StageModelOutputArtifact(sctx, toolName, toolCallID, format, content)
}

func boundedToolName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "tool"
	}
	if len(name) > 96 {
		name = name[:96]
	}
	return strings.ToValidUTF8(name, "?")
}

// maxExactJSONValidationBytes caps how much output is handed to json.Valid.
//
// json.Valid takes a []byte, so validating a string costs a full copy of it.
// That copy used to be invisible: through Go 1.26 the compiler elided the
// conversion in `json.Valid([]byte(s))` because the slice provably did not
// escape, so validating a 64MiB result allocated ~600 bytes. Go 1.27 no longer
// elides it — the same call allocates the whole 64MiB — which turned this one
// line into the single largest allocation in the bounding path and tripped
// TestBoundModelVisibleToolResponse_LargeInputHasBoundedAllocation.
//
// Relying on that elision was always the wrong shape for this file: everything
// else here is careful never to materialize an attacker-sized string (see
// renderJSONEnvelope, which starts from an already-bounded preview for exactly
// this reason). A cap restores that property against any toolchain, rather
// than depending on an optimization we do not control.
//
// 1MiB is far above any real tool result whose FORMAT LABEL matters — the
// content is about to be replaced by a preview of `limit` bytes (a few KB) no
// matter how this resolves — and far below the point where the copy is worth
// noticing.
const maxExactJSONValidationBytes = 1 << 20

// looksLikeJSONDocument reports whether content should be labelled format
// "json" in the truncation envelope.
//
// Up to maxExactJSONValidationBytes this is exactly the old json.Valid check,
// so every realistically-sized tool result classifies precisely as before.
// Above it, a full parse is deliberately traded for a structural sniff of the
// first and last significant bytes.
//
// That trade is sound because `format` is METADATA, not a boundary: it selects
// renderJSONEnvelope over renderTextEnvelope, and both emit a safe, bounded,
// self-describing envelope around a head/tail preview. Neither one re-emits
// the original content, so a multi-megabyte blob that is brace-wrapped but not
// strictly valid JSON gets the JSON-shaped envelope instead of the text one —
// a slightly different label on the same bounded output, which is the whole
// consequence. Nothing downstream parses the original as JSON on the strength
// of this field.
func looksLikeJSONDocument(content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return false
	}
	if len(trimmed) <= maxExactJSONValidationBytes {
		return json.Valid([]byte(trimmed))
	}
	// Structural sniff: a JSON document this large is an object, an array, or a
	// single enormous string literal. Numbers and the true/false/null literals
	// cannot reach this size, so they are correctly left as "text".
	switch trimmed[0] {
	case '{':
		return trimmed[len(trimmed)-1] == '}'
	case '[':
		return trimmed[len(trimmed)-1] == ']'
	case '"':
		return trimmed[len(trimmed)-1] == '"'
	default:
		return false
	}
}

func renderJSONEnvelope(env toolOutputEnvelope, content string, limit int) string {
	env.FleetEnvelope = fleetToolOutputEnvelopeV1
	if !env.BinarySuppressed {
		// Begin with an already-bounded preview. Starting with the complete tool
		// result would marshal and repeatedly copy an attacker-sized string before
		// converging on the cap.
		env.Preview = headTailPreview(content, initialPreviewBudget(limit))
	}
	for {
		env.ShownBytes = len(env.Preview)
		encoded, err := json.Marshal(env)
		if err == nil && len(encoded) <= limit && fitsTokenBudget(env.Tool, string(encoded)) {
			return string(encoded)
		}
		if env.Preview == "" {
			// normalizeToolOutputLimit guarantees enough room for this shape. Keep
			// a valid JSON last resort if a future field makes that assumption false.
			return fmt.Sprintf(`{"_fleet_envelope":%q,"truncated":true,"original_bytes":%d,"shown_bytes":0,"format":"%s","recovery_action":"re-run with narrower output"}`, fleetToolOutputEnvelopeV1, env.OriginalBytes, env.Format)
		}
		env.Preview = headTailPreview(env.Preview, len(env.Preview)*3/4)
	}
}

func renderTextEnvelope(env toolOutputEnvelope, content string, limit int) string {
	preview := ""
	if !env.BinarySuppressed {
		preview = headTailPreview(content, initialPreviewBudget(limit))
	}
	for {
		env.ShownBytes = len(preview)
		var b strings.Builder
		fmt.Fprintf(&b, "[tool output truncated]\ntool: %s\noriginal_bytes: %d\nshown_bytes: %d\nformat: %s\n",
			env.Tool, env.OriginalBytes, env.ShownBytes, env.Format)
		b.WriteString("truncated: true\n")
		if env.BinarySuppressed {
			b.WriteString("binary_suppressed: true\n")
		}
		if env.ArtifactPath != "" {
			fmt.Fprintf(&b, "artifact_path: %s\n", env.ArtifactPath)
		}
		fmt.Fprintf(&b, "recovery_action: %s", env.RecoveryAction)
		if preview != "" {
			b.WriteString("\npreview:\n")
			b.WriteString(preview)
		}
		if b.Len() <= limit && fitsTokenBudget(env.Tool, b.String()) {
			return b.String()
		}
		if preview == "" {
			return headTailPreview(b.String(), limit)
		}
		preview = headTailPreview(preview, len(preview)*3/4)
	}
}

func initialPreviewBudget(limit int) int {
	limit = normalizeToolOutputLimit(limit)
	// Half leaves deterministic room for metadata and JSON escaping. The small
	// shrink loop remains only for unusually long tool/recovery labels and never
	// starts from untrusted result size.
	return limit / 2
}

func artifactRecoveryChunkBytes(limit int) int {
	limit = normalizeToolOutputLimit(limit)
	if limit <= 2560 {
		return max(256, limit/2)
	}
	return min(32*1024, limit-2048)
}

func headTailPreview(content string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(content) <= limit {
		return content
	}
	const marker = "\n…[omitted]…\n"
	if limit <= len(marker)+8 {
		return ""
	}
	room := limit - len(marker)
	headN := backToRuneBoundary(content, room*2/3)
	tailStart := alignToRuneBoundary(content, len(content)-(room-headN))
	if tailStart <= headN {
		return content[:backToRuneBoundary(content, limit)]
	}
	return content[:headN] + marker + content[tailStart:]
}

// containsEncodedBinary detects raw binary and large standard or URL-safe
// base64/data-URI payloads with O(1) auxiliary space. In particular, it never
// unmarshals an attacker-sized JSON document or decodes a giant base64 string
// merely to decide whether an inline preview is safe.
func containsEncodedBinary(content string) bool {
	if !utf8.ValidString(content) || strings.IndexByte(content, 0) >= 0 {
		return true
	}
	return containsEscapedJSONControl(content) || containsDataURIBase64(content) || containsJSONBase64Key(content) || looksLikeBase64(content)
}

func looksLikeBase64(s string) bool {
	const (
		minimumRun   = 256
		maxCursorRun = 1024
	)
	runStart := 0
	run := 0
	for i := 0; i < len(s); i++ {
		if isBase64Byte(s[i]) {
			if run == 0 {
				runStart = i
			}
			run++
			if run == minimumRun && !isCursorPrefix(s, runStart) && base64RunHasEncodedShape(s[runStart:i+1]) {
				return true
			}
			if run == maxCursorRun+1 && base64RunHasEncodedShape(s[runStart:i+1]) {
				return true
			}
			continue
		}
		minLen := minimumRun
		if run >= minimumRun && isCursorPrefix(s, runStart) {
			minLen = maxCursorRun
		}
		if run > minLen && base64RunHasEncodedShape(s[runStart:i]) {
			return true
		}
		run = 0
		if s[i] == ':' && isURLAtColon(s, i) {
			i = skipURLSpan(s, i) - 1
		}
	}
	minLen := minimumRun
	if run >= minimumRun && isCursorPrefix(s, runStart) {
		minLen = maxCursorRun
	}
	return run > minLen && base64RunHasEncodedShape(s[runStart:])
}

func base64RunHasEncodedShape(run string) bool {
	var categories uint8
	var seen [4]uint64
	distinct := 0
	for i := 0; i < len(run); i++ {
		b := run[i]
		switch {
		case b >= 'A' && b <= 'Z':
			categories |= 1
		case b >= 'a' && b <= 'z':
			categories |= 2
		case b >= '0' && b <= '9':
			categories |= 4
		default:
			// Padding and standard/URL-safe punctuation are strong encoding
			// signals and cannot occur in a plain alphanumeric identifier.
			return true
		}
		word, bit := b/64, uint64(1)<<(b%64)
		if seen[word]&bit == 0 {
			seen[word] |= bit
			distinct++
		}
	}
	if (categories&(categories-1)) != 0 && distinct >= 12 {
		return true
	}
	// Repeated base64 quartets such as QUJD encode low-entropy bytes but use
	// only uppercase characters. Recognize short quartet-aligned periods while
	// rejecting pathological one-character prose/fixture runs such as "xxxxx".
	for period := 4; period <= 32 && period*2 <= len(run); period += 4 {
		if distinct < 3 {
			break
		}
		periodic := true
		for i := period; i < len(run); i++ {
			if run[i] != run[i%period] {
				periodic = false
				break
			}
		}
		if periodic {
			return true
		}
	}
	return false
}

// isURLAtColon reports whether s[colonIdx] is the ':' of an http(s):// or
// ws(s):// URL (including JSON-escaped \/\/). URLs in email bodies, link
// manifests, and API responses legitimately carry long click-tracking or
// signed query tokens (SendGrid upn=, Proofpoint/CheckPoint, presigned URLs)
// that are navigation links, not inline binary payloads.
func isURLAtColon(s string, colonIdx int) bool {
	if colonIdx+2 >= len(s) {
		return false
	}
	rest := s[colonIdx+1:]
	if !strings.HasPrefix(rest, "//") && !strings.HasPrefix(rest, `\/\/`) {
		return false
	}
	for _, scheme := range []string{"https", "http", "wss", "ws"} {
		if colonIdx >= len(scheme) && foldEqualASCII(s[colonIdx-len(scheme):colonIdx], scheme) {
			return true
		}
	}
	return false
}

func isURLDelimiter(b byte) bool {
	return b <= ' ' || b == '"' || b == '\'' || b == '`' || b == '<' || b == '>' || b == ')' || b == ']' || b == '}' || b == '|'
}

func skipURLSpan(s string, colonIdx int) int {
	j := colonIdx + 1
	for j < len(s) {
		b := s[j]
		if isURLDelimiter(b) {
			break
		}
		if b == '\\' {
			if j+1 < len(s) && s[j+1] == '/' {
				j += 2
				continue
			}
			if j+5 < len(s) && s[j+1] == 'u' {
				if v, ok := parseHex4(s[j+2 : j+6]); ok && v > ' ' && v < 0x80 && !isURLDelimiter(byte(v)) && v != '\\' {
					j += 6
					continue
				}
			}
			break
		}
		j++
	}
	return j
}

// isCursorPrefix reports whether runStart is immediately preceded by a
// pagination cursor or page-token field label (e.g. `- **next_cursor:** <tok>`
// in Fast.io markdown or `"next_cursor":"<tok>"` in JSON).
func isCursorPrefix(s string, runStart int) bool {
	k := runStart
	for k > 0 && (s[k-1] == ' ' || s[k-1] == '\t' || s[k-1] == '"' || s[k-1] == '\'' || s[k-1] == '*') {
		k--
	}
	if k == 0 || s[k-1] != ':' {
		return false
	}
	k--
	for k > 0 && (s[k-1] == ' ' || s[k-1] == '\t' || s[k-1] == '"' || s[k-1] == '\'' || s[k-1] == '*') {
		k--
	}
	end := k
	for k > 0 && end-k < 32 {
		b := s[k-1]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-' {
			k--
			continue
		}
		break
	}
	key := s[k:end]
	return foldHasSuffixASCII(key, "cursor") || foldHasSuffixASCII(key, "pagetoken") || foldHasSuffixASCII(key, "page_token") || foldHasSuffixASCII(key, "continuation_token")
}

func foldEqualASCII(s, target string) bool {
	if len(s) != len(target) {
		return false
	}
	for i := 0; i < len(target); i++ {
		a := s[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != target[i] {
			return false
		}
	}
	return true
}

func foldHasSuffixASCII(s, suffix string) bool {
	return len(s) >= len(suffix) && foldEqualASCII(s[len(s)-len(suffix):], suffix)
}

// containsDataURIBase64 detects `;base64,` data-URI markers followed by an
// actual base64 payload (>=12 base64 bytes, such as `iVBORw0KGgo=`), while
// ignoring short documentation placeholders like `data:video/mp4;base64,AAAA…`
// in skill reference files.
func containsDataURIBase64(s string) bool {
	const (
		marker     = ";base64,"
		minPayload = 12
	)
	if len(s) < len(marker)+minPayload {
		return false
	}
	for offset := 0; offset <= len(s)-len(marker)-minPayload; {
		rel := strings.IndexByte(s[offset:], ';')
		if rel < 0 {
			return false
		}
		i := offset + rel
		if i > len(s)-len(marker)-minPayload {
			return false
		}
		if foldEqualASCII(s[i:i+len(marker)], marker) {
			payloadStart := i + len(marker)
			n := 0
			for payloadStart+n < len(s) && n < minPayload && isBase64Byte(s[payloadStart+n]) {
				n++
			}
			if n >= minPayload {
				return true
			}
		}
		offset = i + 1
	}
	return false
}

func containsJSONBase64Key(s string) bool {
	const minPayload = 12
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		start := i + 1
		j := start
		for j < len(s) && s[j] != '"' && s[j] != '\\' && j-start <= 128 {
			j++
		}
		if j >= len(s) || s[j] != '"' {
			continue
		}
		k := j + 1
		for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\r' || s[k] == '\n') {
			k++
		}
		if k < len(s) && s[k] == ':' && containsFoldASCIIKey(s[start:j], "base64") {
			v := k + 1
			for v < len(s) && (s[v] == ' ' || s[v] == '\t' || s[v] == '\r' || s[v] == '\n') {
				v++
			}
			if v < len(s) && s[v] == '"' {
				pos := v + 1
				n := 0
				for pos < len(s) && n < minPayload {
					if isBase64Byte(s[pos]) {
						pos++
						n++
						continue
					}
					if s[pos] == '\\' && pos+1 < len(s) && s[pos+1] == '/' {
						pos += 2
						n++
						continue
					}
					break
				}
				if n >= minPayload {
					return true
				}
			}
		}
		i = j
	}
	return false
}

func containsFoldASCIIKey(s, needle string) bool {
	if len(s) < len(needle) {
		return false
	}
	for i := 0; i <= len(s)-len(needle); i++ {
		matched := true
		for j := range needle {
			a := s[i+j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if a != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func isBase64Byte(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' ||
		b == '+' || b == '/' || b == '=' || b == '-' || b == '_'
}

// escControl is ESC (0x1b). A JSON encoder emits it as , and that is the
// first byte of every ANSI colour sequence — so it is the one sub-0x20 control
// that ordinary TEXT output is full of, not a sign of smuggled binary. Treating
// it as binary silently destroyed every Python error on the platform: IPython
// colours its tracebacks, python_bridge.py hands them through verbatim, the JSON
// encoding turned each ESC into , and boundModelVisibleToolResponse
// suppressed the whole result with shown_bytes 0 and no staged artifact — so the
// agent was told only that "binary previews are intentionally unavailable" and
// never saw its own exception. The same trap ate any bash output from a CLI that
// colours (git diff --color, pytest --color=yes, ls --color=always).
const escControl = 0x1b

func containsEscapedJSONControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			continue
		}
		next := s[i+1]
		if next == '\\' {
			i++ // a literal backslash; do not treat the following text as an escape
			continue
		}
		if next == 'b' || next == 'f' {
			return true
		}
		if next != 'u' || i+5 >= len(s) {
			continue
		}
		value, ok := parseHex4(s[i+2 : i+6])
		if ok && value < 0x20 && value != escControl {
			return true
		}
		i += 5
	}
	return false
}

func parseHex4(s string) (int, bool) {
	if len(s) != 4 {
		return 0, false
	}
	value := 0
	for i := range s {
		value <<= 4
		switch b := s[i]; {
		case b >= '0' && b <= '9':
			value += int(b - '0')
		case b >= 'a' && b <= 'f':
			value += int(b-'a') + 10
		case b >= 'A' && b <= 'F':
			value += int(b-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

func backToRuneBoundary(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func alignToRuneBoundary(s string, i int) int {
	if i < 0 {
		return 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
