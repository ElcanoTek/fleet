package agentcore

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openrouter"
	openaisdk "github.com/charmbracelet/openai-go"
	"github.com/charmbracelet/openai-go/packages/param"
)

const (
	openRouterReasoningStartedKey = "reasoning_started"
	// maxOpenRouterReasoningBlocks bounds sparse reasoning_details index growth
	// so a malformed or adversarial upstream index cannot trigger unbounded
	// slice allocation while still accommodating multi-block reasoning turns.
	maxOpenRouterReasoningBlocks = 64
)

func openRouterLanguageModelOptions() []openai.LanguageModelOption {
	return []openai.LanguageModelOption{
		openai.WithLanguageModelPrepareCallFunc(openRouterPrepareModelCall),
		openai.WithLanguageModelUsageFunc(openRouterUsage),
		openai.WithLanguageModelStreamUsageFunc(openRouterStreamUsage),
		openai.WithLanguageModelStreamExtraFunc(openRouterStreamExtra),
		openai.WithLanguageModelExtraContentFunc(openRouterExtraContent),
		openai.WithLanguageModelToPromptFunc(openRouterToPrompt),
	}
}

func openRouterStructToMapJSON(s any) (map[string]any, error) {
	jsonBytes, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(jsonBytes, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func openRouterPrepareModelCall(_ fantasy.LanguageModel, params *openaisdk.ChatCompletionNewParams, call fantasy.Call) ([]fantasy.CallWarning, error) {
	providerOptions := &openrouter.ProviderOptions{}
	if v, ok := call.ProviderOptions[openrouter.Name]; ok {
		providerOptions, ok = v.(*openrouter.ProviderOptions)
		if !ok {
			return nil, &fantasy.Error{
				Title:   "invalid argument",
				Message: "openrouter provider options should be *openrouter.ProviderOptions",
			}
		}
	}

	extraFields := make(map[string]any)
	if providerOptions.Provider != nil {
		data, err := openRouterStructToMapJSON(providerOptions.Provider)
		if err != nil {
			return nil, err
		}
		extraFields["provider"] = data
	}
	if providerOptions.Reasoning != nil {
		data, err := openRouterStructToMapJSON(providerOptions.Reasoning)
		if err != nil {
			return nil, err
		}
		extraFields["reasoning"] = data
	}

	includeUsage := true
	if providerOptions.IncludeUsage != nil {
		includeUsage = *providerOptions.IncludeUsage
	}
	extraFields["usage"] = map[string]any{"include": includeUsage}

	if providerOptions.LogitBias != nil {
		params.LogitBias = providerOptions.LogitBias
	}
	if providerOptions.LogProbs != nil {
		params.Logprobs = param.NewOpt(*providerOptions.LogProbs)
	}
	if providerOptions.User != nil {
		params.User = param.NewOpt(*providerOptions.User)
	}
	if providerOptions.ParallelToolCalls != nil {
		params.ParallelToolCalls = param.NewOpt(*providerOptions.ParallelToolCalls)
	}

	maps.Copy(extraFields, providerOptions.ExtraBody)
	params.SetExtraFields(extraFields)
	return nil, nil
}

func isResponsesReasoningFormat(format string) bool {
	return strings.HasPrefix(format, "openai-responses") || strings.HasPrefix(format, "xai-responses")
}

func normalizeReasoningIndex(idx int) int {
	if idx < 0 {
		return 0
	}
	if idx >= maxOpenRouterReasoningBlocks {
		return maxOpenRouterReasoningBlocks - 1
	}
	return idx
}

func growSliceToIndex[T any](s []T, idx int, initFn func() T) []T {
	for len(s) <= idx {
		s = append(s, initFn())
	}
	return s
}

type openRouterAnthropicBlock struct {
	text     string
	metadata *anthropic.ReasoningOptionMetadata
}

type openRouterGoogleBlock struct {
	text     string
	metadata *google.ReasoningMetadata
}

func applyResponsesReasoningDetail(blocks []openai.ResponsesReasoningMetadata, detail openrouter.ReasoningDetail) []openai.ResponsesReasoningMetadata {
	idx := normalizeReasoningIndex(detail.Index)
	blocks = growSliceToIndex(blocks, idx, func() openai.ResponsesReasoningMetadata {
		return openai.ResponsesReasoningMetadata{}
	})
	block := blocks[idx]
	switch detail.Type {
	case "reasoning.summary":
		block.Summary = append(block.Summary, detail.Summary)
	case "reasoning.text":
		if detail.Text != "" {
			block.Summary = append(block.Summary, detail.Text)
		}
	case "reasoning.encrypted":
		data := detail.Data
		block.EncryptedContent = &data
	}
	if detail.ID != "" {
		block.ItemID = detail.ID
	}
	blocks[idx] = block
	return blocks
}

func applyGoogleReasoningDetail(blocks []openRouterGoogleBlock, detail openrouter.ReasoningDetail) []openRouterGoogleBlock {
	idx := normalizeReasoningIndex(detail.Index)
	blocks = growSliceToIndex(blocks, idx, func() openRouterGoogleBlock {
		return openRouterGoogleBlock{metadata: &google.ReasoningMetadata{}}
	})
	block := blocks[idx]
	switch detail.Type {
	case "reasoning.text":
		block.text += detail.Text
	case "reasoning.encrypted":
		block.metadata.Signature = detail.Data
		block.metadata.ToolID = detail.ID
	}
	blocks[idx] = block
	return blocks
}

func openRouterExtraContent(choice openaisdk.ChatCompletionChoice) []fantasy.Content {
	content := make([]fantasy.Content, 0)
	reasoningData := openrouter.ReasoningData{}
	if err := json.Unmarshal([]byte(choice.Message.RawJSON()), &reasoningData); err != nil {
		return content
	}

	var (
		responsesBlocks []openai.ResponsesReasoningMetadata
		anthropicBlocks []openRouterAnthropicBlock
		googleBlocks    []openRouterGoogleBlock
		otherReasoning  []string
	)

	for _, detail := range reasoningData.ReasoningDetails {
		switch {
		case isResponsesReasoningFormat(detail.Format):
			responsesBlocks = applyResponsesReasoningDetail(responsesBlocks, detail)
		case strings.HasPrefix(detail.Format, "google-gemini"):
			googleBlocks = applyGoogleReasoningDetail(googleBlocks, detail)
		case strings.HasPrefix(detail.Format, "anthropic-claude"):
			anthropicBlocks = append(anthropicBlocks, openRouterAnthropicBlock{
				text:     detail.Text,
				metadata: &anthropic.ReasoningOptionMetadata{Signature: detail.Signature},
			})
		default:
			if text := cmp.Or(detail.Text, detail.Summary); text != "" {
				otherReasoning = append(otherReasoning, text)
			}
		}
	}

	for _, block := range responsesBlocks {
		if len(block.Summary) == 0 && block.EncryptedContent == nil && block.ItemID == "" {
			continue
		}
		b := block
		if len(b.Summary) == 0 {
			b.Summary = []string{""}
		}
		content = append(content, fantasy.ReasoningContent{
			Text:             strings.Join(b.Summary, "\n"),
			ProviderMetadata: fantasy.ProviderMetadata{openai.Name: &b},
		})
	}
	for _, block := range anthropicBlocks {
		content = append(content, fantasy.ReasoningContent{
			Text:             block.text,
			ProviderMetadata: fantasy.ProviderMetadata{anthropic.Name: block.metadata},
		})
	}
	for _, block := range googleBlocks {
		if block.text == "" && block.metadata.Signature == "" && block.metadata.ToolID == "" {
			continue
		}
		content = append(content, fantasy.ReasoningContent{
			Text:             block.text,
			ProviderMetadata: fantasy.ProviderMetadata{google.Name: block.metadata},
		})
	}
	for _, reasoning := range otherReasoning {
		content = append(content, fantasy.ReasoningContent{Text: reasoning})
	}
	return content
}

type openRouterReasoningState struct {
	metadata       *openai.ResponsesReasoningMetadata
	googleMetadata *google.ReasoningMetadata
	genericText    string
	format         string
}

func (s *openRouterReasoningState) ensureResponsesMetadata() *openai.ResponsesReasoningMetadata {
	if s.metadata == nil {
		s.metadata = &openai.ResponsesReasoningMetadata{}
		if s.genericText != "" {
			s.metadata.Summary = []string{s.genericText}
			s.genericText = ""
		}
	}
	return s.metadata
}

func (s *openRouterReasoningState) ensureGoogleMetadata() *google.ReasoningMetadata {
	if s.googleMetadata == nil {
		s.googleMetadata = &google.ReasoningMetadata{}
	}
	return s.googleMetadata
}

func (s *openRouterReasoningState) providerMetadata() fantasy.ProviderMetadata {
	if s == nil {
		return nil
	}
	if s.metadata != nil {
		return fantasy.ProviderMetadata{openai.Name: s.metadata}
	}
	if s.googleMetadata != nil {
		return fantasy.ProviderMetadata{google.Name: s.googleMetadata}
	}
	return nil
}

func extractOpenRouterReasoningState(ctx map[string]any) *openRouterReasoningState {
	if ctx == nil {
		return nil
	}
	v, ok := ctx[openRouterReasoningStartedKey]
	if !ok {
		return nil
	}
	state, ok := v.(*openRouterReasoningState)
	if !ok {
		return nil
	}
	return state
}

func appendResponsesReasoningPiece(meta *openai.ResponsesReasoningMetadata, rawIndex int, piece string) string {
	idx := normalizeReasoningIndex(rawIndex)
	if idx < len(meta.Summary) {
		meta.Summary[idx] += piece
		return piece
	}
	hadPrior := len(meta.Summary) > 0
	meta.Summary = growSliceToIndex(meta.Summary, idx, func() string { return "" })
	meta.Summary[idx] = piece
	if hadPrior {
		return "\n" + piece
	}
	return piece
}

func startOpenRouterReasoningDetail(
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	state := &openRouterReasoningState{format: detail.Format}

	if isResponsesReasoningFormat(detail.Format) {
		return startResponsesReasoningDetail(state, detail, partID, yield, ctx)
	}
	if strings.HasPrefix(detail.Format, "google-gemini") {
		return startGoogleReasoningDetail(state, detail, partID, yield, ctx)
	}

	ctx[openRouterReasoningStartedKey] = state
	if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: partID}) {
		return nil, false
	}
	if delta := cmp.Or(detail.Text, detail.Summary); delta != "" {
		state.genericText = delta
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: delta}) {
			return nil, false
		}
	}
	return state, true
}

func startResponsesReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	piece := cmp.Or(detail.Summary, detail.Text)
	meta := state.ensureResponsesMetadata()
	if detail.ID != "" {
		meta.ItemID = detail.ID
	}
	if detail.Data != "" {
		if piece != "" {
			_ = appendResponsesReasoningPiece(meta, detail.Index, piece)
		} else if len(meta.Summary) == 0 {
			meta.Summary = []string{""}
		}
		data := detail.Data
		meta.EncryptedContent = &data
		pm := fantasy.ProviderMetadata{openai.Name: meta}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: partID, Delta: piece, ProviderMetadata: pm}) {
			return nil, false
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: partID, ProviderMetadata: pm}) {
			return nil, false
		}
		ctx[openRouterReasoningStartedKey] = nil
		return nil, true
	}

	var textDelta string
	if piece != "" {
		textDelta = appendResponsesReasoningPiece(meta, detail.Index, piece)
	} else {
		meta.Summary = []string{""}
	}
	ctx[openRouterReasoningStartedKey] = state
	pm := fantasy.ProviderMetadata{openai.Name: meta}
	if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: partID, ProviderMetadata: pm}) {
		return nil, false
	}
	if textDelta != "" {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: textDelta, ProviderMetadata: pm}) {
			return nil, false
		}
	}
	return state, true
}

func startGoogleReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	if detail.Type == "reasoning.encrypted" {
		gmeta := &google.ReasoningMetadata{Signature: detail.Data, ToolID: detail.ID}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: partID}) {
			return nil, false
		}
		if !yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningEnd,
			ID:               partID,
			ProviderMetadata: fantasy.ProviderMetadata{google.Name: gmeta},
		}) {
			return nil, false
		}
		ctx[openRouterReasoningStartedKey] = nil
		return nil, true
	}
	gmeta := state.ensureGoogleMetadata()
	ctx[openRouterReasoningStartedKey] = state
	if !yield(fantasy.StreamPart{
		Type:             fantasy.StreamPartTypeReasoningStart,
		ID:               partID,
		ProviderMetadata: fantasy.ProviderMetadata{google.Name: gmeta},
	}) {
		return nil, false
	}
	if detail.Text != "" {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: detail.Text}) {
			return nil, false
		}
	}
	return state, true
}

func continueOpenRouterReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	if detail.Format != "" && !isResponsesReasoningFormat(state.format) && isResponsesReasoningFormat(detail.Format) {
		state.format = detail.Format
	} else if detail.Format != "" && !strings.HasPrefix(state.format, "google-gemini") && strings.HasPrefix(detail.Format, "google-gemini") {
		state.format = detail.Format
	}

	effectiveFormat := cmp.Or(detail.Format, state.format)
	switch {
	case isResponsesReasoningFormat(effectiveFormat):
		return continueResponsesReasoningDetail(state, detail, partID, yield, ctx)
	case strings.HasPrefix(effectiveFormat, "anthropic-claude"):
		return continueAnthropicReasoningDetail(state, detail, partID, yield, ctx)
	case strings.HasPrefix(effectiveFormat, "google-gemini"):
		return continueGoogleReasoningDetail(state, detail, partID, yield, ctx)
	default:
		if piece := cmp.Or(detail.Text, detail.Summary); piece != "" {
			if state.metadata != nil {
				_ = appendResponsesReasoningPiece(state.metadata, detail.Index, piece)
			} else if state.googleMetadata == nil {
				state.genericText += piece
			}
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: piece}) {
				return nil, false
			}
		}
		return state, true
	}
}

func continueResponsesReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	meta := state.ensureResponsesMetadata()
	if detail.ID != "" {
		meta.ItemID = detail.ID
	}
	if detail.Data != "" {
		data := detail.Data
		meta.EncryptedContent = &data
		if len(meta.Summary) == 0 {
			meta.Summary = []string{""}
		}
		ctx[openRouterReasoningStartedKey] = nil
		ok := yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningEnd,
			ID:               partID,
			ProviderMetadata: fantasy.ProviderMetadata{openai.Name: meta},
		})
		return nil, ok
	}
	if piece := cmp.Or(detail.Summary, detail.Text); piece != "" {
		textDelta := appendResponsesReasoningPiece(meta, detail.Index, piece)
		ctx[openRouterReasoningStartedKey] = state
		if !yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningDelta,
			ID:               partID,
			Delta:            textDelta,
			ProviderMetadata: fantasy.ProviderMetadata{openai.Name: meta},
		}) {
			return nil, false
		}
	}
	return state, true
}

func continueAnthropicReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	if detail.Signature != "" {
		metadata := fantasy.ProviderMetadata{
			anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: detail.Signature},
		}
		if detail.Text != "" {
			if !yield(fantasy.StreamPart{
				Type:             fantasy.StreamPartTypeReasoningDelta,
				ID:               partID,
				Delta:            detail.Text,
				ProviderMetadata: metadata,
			}) {
				return nil, false
			}
		}
		ctx[openRouterReasoningStartedKey] = nil
		ok := yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningEnd,
			ID:               partID,
			ProviderMetadata: metadata,
		})
		return nil, ok
	}
	if detail.Text != "" {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: detail.Text}) {
			return nil, false
		}
	}
	return state, true
}

func continueGoogleReasoningDetail(
	state *openRouterReasoningState,
	detail openrouter.ReasoningDetail,
	partID string,
	yield func(fantasy.StreamPart) bool,
	ctx map[string]any,
) (*openRouterReasoningState, bool) {
	gmeta := state.ensureGoogleMetadata()
	switch detail.Type {
	case "reasoning.text":
		ctx[openRouterReasoningStartedKey] = state
		if detail.Text != "" {
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: detail.Text}) {
				return nil, false
			}
		}
		return state, true
	case "reasoning.encrypted":
		gmeta.Signature = detail.Data
		gmeta.ToolID = detail.ID
		ctx[openRouterReasoningStartedKey] = nil
		ok := yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningEnd,
			ID:               partID,
			ProviderMetadata: fantasy.ProviderMetadata{google.Name: gmeta},
		})
		return nil, ok
	default:
		if piece := cmp.Or(detail.Text, detail.Summary); piece != "" {
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: partID, Delta: piece}) {
				return nil, false
			}
		}
		return state, true
	}
}

func openRouterStreamExtra(chunk openaisdk.ChatCompletionChunk, yield func(fantasy.StreamPart) bool, ctx map[string]any) (map[string]any, bool) {
	if len(chunk.Choices) == 0 {
		return ctx, true
	}
	if ctx == nil {
		ctx = make(map[string]any)
	}

	currentState := extractOpenRouterReasoningState(ctx)

	const inx = 0
	partID := fmt.Sprintf("%d", inx)
	choice := chunk.Choices[inx]
	reasoningData := openrouter.ReasoningData{}
	if err := json.Unmarshal([]byte(choice.Delta.RawJSON()), &reasoningData); err != nil {
		yield(fantasy.StreamPart{
			Type:  fantasy.StreamPartTypeError,
			Error: &fantasy.Error{Title: "stream error", Message: "error unmarshalling delta", Cause: err},
		})
		return ctx, false
	}

	closeOnFinish := func(shouldContinue bool) (map[string]any, bool) {
		if !shouldContinue {
			return ctx, false
		}
		st := extractOpenRouterReasoningState(ctx)
		if choice.FinishReason == "" || st == nil {
			return ctx, true
		}
		ctx[openRouterReasoningStartedKey] = nil
		return ctx, yield(fantasy.StreamPart{
			Type:             fantasy.StreamPartTypeReasoningEnd,
			ID:               partID,
			ProviderMetadata: st.providerMetadata(),
		})
	}

	if len(reasoningData.ReasoningDetails) == 0 {
		if currentState == nil {
			return ctx, true
		}
		if strings.HasPrefix(currentState.format, "anthropic-claude") {
			return closeOnFinish(true)
		}
		if choice.Delta.Content != "" || len(choice.Delta.ToolCalls) > 0 || choice.FinishReason != "" {
			pm := currentState.providerMetadata()
			ctx[openRouterReasoningStartedKey] = nil
			return ctx, yield(fantasy.StreamPart{
				Type:             fantasy.StreamPartTypeReasoningEnd,
				ID:               partID,
				ProviderMetadata: pm,
			})
		}
		return ctx, true
	}

	for i := range reasoningData.ReasoningDetails {
		detail := reasoningData.ReasoningDetails[i]
		var ok bool
		if currentState == nil {
			currentState, ok = startOpenRouterReasoningDetail(detail, partID, yield, ctx)
		} else {
			currentState, ok = continueOpenRouterReasoningDetail(currentState, detail, partID, yield, ctx)
		}
		if !ok {
			return ctx, false
		}
	}

	return closeOnFinish(true)
}

func openRouterUsage(response openaisdk.ChatCompletion) (fantasy.Usage, fantasy.ProviderOptionsData) {
	if len(response.Choices) == 0 {
		return fantasy.Usage{}, nil
	}
	openrouterUsage := openrouter.UsageAccounting{}
	usage := response.Usage
	_ = json.Unmarshal([]byte(usage.RawJSON()), &openrouterUsage)

	completionTokenDetails := usage.CompletionTokensDetails
	promptTokenDetails := usage.PromptTokensDetails

	var provider string
	if p, ok := response.JSON.ExtraFields["provider"]; ok {
		provider = p.Raw()
	}

	providerMetadata := &openrouter.ProviderMetadata{
		Provider: provider,
		Usage:    openrouterUsage,
	}

	inputTokens := max(usage.PromptTokens-promptTokenDetails.CachedTokens, 0)
	outputTokens, totalTokens := openai.FoldDisjointReasoning(
		usage.CompletionTokens,
		completionTokenDetails.ReasoningTokens,
		inputTokens+usage.CompletionTokens+promptTokenDetails.CachedTokens,
	)

	return fantasy.Usage{
		InputTokens:     inputTokens,
		OutputTokens:    outputTokens,
		TotalTokens:     totalTokens,
		ReasoningTokens: completionTokenDetails.ReasoningTokens,
		CacheReadTokens: promptTokenDetails.CachedTokens,
	}, providerMetadata
}

func openRouterStreamUsage(chunk openaisdk.ChatCompletionChunk, _ map[string]any, metadata fantasy.ProviderMetadata) (fantasy.Usage, fantasy.ProviderMetadata) {
	usage := chunk.Usage
	if usage.TotalTokens == 0 {
		return fantasy.Usage{}, nil
	}

	streamProviderMetadata := &openrouter.ProviderMetadata{}
	if metadata != nil {
		if providerMetadata, ok := metadata[openrouter.Name]; ok {
			if converted, ok := providerMetadata.(*openrouter.ProviderMetadata); ok {
				streamProviderMetadata = converted
			}
		}
	}
	openrouterUsage := openrouter.UsageAccounting{}
	_ = json.Unmarshal([]byte(usage.RawJSON()), &openrouterUsage)
	streamProviderMetadata.Usage = openrouterUsage

	if p, ok := chunk.JSON.ExtraFields["provider"]; ok {
		streamProviderMetadata.Provider = p.Raw()
	}

	completionTokenDetails := usage.CompletionTokensDetails
	promptTokenDetails := usage.PromptTokensDetails

	inputTokens := max(usage.PromptTokens-promptTokenDetails.CachedTokens, 0)
	outputTokens, totalTokens := openai.FoldDisjointReasoning(
		usage.CompletionTokens,
		completionTokenDetails.ReasoningTokens,
		inputTokens+usage.CompletionTokens+promptTokenDetails.CachedTokens,
	)

	aiUsage := fantasy.Usage{
		InputTokens:     inputTokens,
		OutputTokens:    outputTokens,
		TotalTokens:     totalTokens,
		ReasoningTokens: completionTokenDetails.ReasoningTokens,
		CacheReadTokens: promptTokenDetails.CachedTokens,
	}

	return aiUsage, fantasy.ProviderMetadata{
		openrouter.Name: streamProviderMetadata,
	}
}

func openRouterSystemMessage(msg fantasy.Message) (*openaisdk.ChatCompletionMessageParamUnion, []fantasy.CallWarning) {
	var warnings []fantasy.CallWarning
	var systemPromptParts []string
	for _, c := range msg.Content {
		if c.GetType() != fantasy.ContentTypeText {
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeOther,
				Message: "system prompt can only have text content",
			})
			continue
		}
		textPart, ok := fantasy.AsContentType[fantasy.TextPart](c)
		if !ok {
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeOther,
				Message: "system prompt text part does not have the right type",
			})
			continue
		}
		if strings.TrimSpace(textPart.Text) != "" {
			systemPromptParts = append(systemPromptParts, textPart.Text)
		}
	}
	if len(systemPromptParts) == 0 {
		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: "system prompt has no text parts",
		})
		return nil, warnings
	}
	systemMsg := openaisdk.SystemMessage(strings.Join(systemPromptParts, "\n"))
	if anthropicCache := anthropic.GetCacheControl(msg.ProviderOptions); anthropicCache != nil {
		systemMsg.OfSystem.SetExtraFields(map[string]any{
			"cache_control": map[string]string{"type": anthropicCache.Type},
		})
	}
	return &systemMsg, warnings
}

func openRouterUserFilePart(
	filePart fantasy.FilePart,
	cacheControl *anthropic.CacheControl,
	partIndex int,
) (*openaisdk.ChatCompletionContentPartUnionParam, *fantasy.CallWarning) {
	setCache := func(setter interface{ SetExtraFields(map[string]any) }) {
		if cacheControl != nil {
			setter.SetExtraFields(map[string]any{
				"cache_control": map[string]string{"type": cacheControl.Type},
			})
		}
	}

	switch {
	case strings.HasPrefix(filePart.MediaType, "image/"):
		data := "data:" + filePart.MediaType + ";base64," + base64.StdEncoding.EncodeToString(filePart.Data)
		imageURL := openaisdk.ChatCompletionContentPartImageImageURLParam{URL: data}
		if providerOptions, ok := filePart.ProviderOptions[openrouter.Name]; ok {
			if detail, ok := providerOptions.(*openai.ProviderFileOptions); ok {
				imageURL.Detail = detail.ImageDetail
			}
		}
		imageBlock := openaisdk.ChatCompletionContentPartImageParam{ImageURL: imageURL}
		setCache(&imageBlock)
		return &openaisdk.ChatCompletionContentPartUnionParam{OfImageURL: &imageBlock}, nil

	case filePart.MediaType == "audio/wav" || filePart.MediaType == "audio/mpeg" || filePart.MediaType == "audio/mp3":
		format := "mp3"
		if filePart.MediaType == "audio/wav" {
			format = "wav"
		}
		audioBlock := openaisdk.ChatCompletionContentPartInputAudioParam{
			InputAudio: openaisdk.ChatCompletionContentPartInputAudioInputAudioParam{
				Data:   base64.StdEncoding.EncodeToString(filePart.Data),
				Format: format,
			},
		}
		setCache(&audioBlock)
		return &openaisdk.ChatCompletionContentPartUnionParam{OfInputAudio: &audioBlock}, nil

	case filePart.MediaType == "application/pdf":
		dataStr := string(filePart.Data)
		var fileBlock openaisdk.ChatCompletionContentPartFileParam
		if strings.HasPrefix(dataStr, "file-") {
			fileBlock = openaisdk.ChatCompletionContentPartFileParam{
				File: openaisdk.ChatCompletionContentPartFileFileParam{FileID: param.NewOpt(dataStr)},
			}
		} else {
			filename := filePart.Filename
			if filename == "" {
				filename = fmt.Sprintf("part-%d.pdf", partIndex)
			}
			fileBlock = openaisdk.ChatCompletionContentPartFileParam{
				File: openaisdk.ChatCompletionContentPartFileFileParam{
					Filename: param.NewOpt(filename),
					FileData: param.NewOpt("data:application/pdf;base64," + base64.StdEncoding.EncodeToString(filePart.Data)),
				},
			}
		}
		setCache(&fileBlock)
		return &openaisdk.ChatCompletionContentPartUnionParam{OfFile: &fileBlock}, nil

	default:
		return nil, &fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: fmt.Sprintf("file part media type %s not supported", filePart.MediaType),
		}
	}
}

func openRouterUserMessage(msg fantasy.Message) (*openaisdk.ChatCompletionMessageParamUnion, []fantasy.CallWarning) {
	var warnings []fantasy.CallWarning
	if len(msg.Content) == 1 && msg.Content[0].GetType() == fantasy.ContentTypeText {
		textPart, ok := fantasy.AsContentType[fantasy.TextPart](msg.Content[0])
		if !ok {
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeOther,
				Message: "user message text part does not have the right type",
			})
			return nil, warnings
		}
		userMsg := openaisdk.UserMessage(textPart.Text)
		if anthropicCache := anthropic.GetCacheControl(msg.ProviderOptions); anthropicCache != nil {
			userMsg.OfUser.SetExtraFields(map[string]any{
				"cache_control": map[string]string{"type": anthropicCache.Type},
			})
		}
		return &userMsg, warnings
	}

	var content []openaisdk.ChatCompletionContentPartUnionParam
	for i, c := range msg.Content {
		isLastPart := i == len(msg.Content)-1
		cacheControl := anthropic.GetCacheControl(c.Options())
		if cacheControl == nil && isLastPart {
			cacheControl = anthropic.GetCacheControl(msg.ProviderOptions)
		}
		switch c.GetType() {
		case fantasy.ContentTypeText:
			textPart, ok := fantasy.AsContentType[fantasy.TextPart](c)
			if !ok {
				warnings = append(warnings, fantasy.CallWarning{
					Type:    fantasy.CallWarningTypeOther,
					Message: "user message text part does not have the right type",
				})
				continue
			}
			part := openaisdk.ChatCompletionContentPartUnionParam{
				OfText: &openaisdk.ChatCompletionContentPartTextParam{Text: textPart.Text},
			}
			if cacheControl != nil {
				part.OfText.SetExtraFields(map[string]any{
					"cache_control": map[string]string{"type": cacheControl.Type},
				})
			}
			content = append(content, part)

		case fantasy.ContentTypeFile:
			filePart, ok := fantasy.AsContentType[fantasy.FilePart](c)
			if !ok {
				warnings = append(warnings, fantasy.CallWarning{
					Type:    fantasy.CallWarningTypeOther,
					Message: "user message file part does not have the right type",
				})
				continue
			}
			part, warn := openRouterUserFilePart(filePart, cacheControl, len(content))
			if warn != nil {
				warnings = append(warnings, *warn)
				continue
			}
			content = append(content, *part)

		default:
			// Other content part kinds are not valid inside user messages.
		}
	}

	if !openai.HasVisibleUserContent(content) {
		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: "dropping empty user message (contains neither user-facing content nor tool results)",
		})
		return nil, warnings
	}
	userMsg := openaisdk.UserMessage(content)
	return &userMsg, warnings
}

func serializeResponsesReasoningDetails(metadata *openai.ResponsesReasoningMetadata, format string) []openrouter.ReasoningDetail {
	var details []openrouter.ReasoningDetail
	for inx, summary := range metadata.Summary {
		if summary == "" {
			continue
		}
		details = append(details, openrouter.ReasoningDetail{
			Type:    "reasoning.summary",
			Format:  format,
			Summary: summary,
			Index:   inx,
		})
	}
	if metadata.EncryptedContent != nil {
		details = append(details, openrouter.ReasoningDetail{
			Type:   "reasoning.encrypted",
			Format: format,
			Data:   *metadata.EncryptedContent,
			ID:     metadata.ItemID,
		})
	}
	return details
}

type openRouterReasoningExtra struct {
	details       []openrouter.ReasoningDetail
	reasoningText []string
}

func (a *openRouterReasoningExtra) add(details []openrouter.ReasoningDetail, text string, includeText bool) {
	a.details = append(a.details, details...)
	if includeText && text != "" {
		a.reasoningText = append(a.reasoningText, text)
	}
}

func (a *openRouterReasoningExtra) apply(assistantMsg *openaisdk.ChatCompletionAssistantMessageParam) {
	if len(a.details) == 0 {
		return
	}
	data, _ := json.Marshal(a.details)
	reasoningDetailsMap := []map[string]any{}
	_ = json.Unmarshal(data, &reasoningDetailsMap)
	extra := map[string]any{"reasoning_details": reasoningDetailsMap}
	if len(a.reasoningText) > 0 {
		extra["reasoning"] = strings.Join(a.reasoningText, "\n")
	}
	assistantMsg.SetExtraFields(extra)
}

func applyOpenRouterAssistantReasoning(
	assistantMsg *openaisdk.ChatCompletionAssistantMessageParam,
	acc *openRouterReasoningExtra,
	reasoningPart fantasy.ReasoningPart,
	normalizedModel string,
	cacheControl *anthropic.CacheControl,
) {
	setInlineThoughtFallback := func(withCache bool) {
		text := fmt.Sprintf("<thoughts>%s</thoughts>", reasoningPart.Text)
		if assistantMsg.Content.OfString.Valid() {
			text = assistantMsg.Content.OfString.Value + "\n" + text
		}
		assistantMsg.Content = openaisdk.ChatCompletionAssistantMessageParamContentUnion{
			OfString: param.NewOpt(text),
		}
		if withCache && cacheControl != nil {
			assistantMsg.Content.SetExtraFields(map[string]any{
				"cache_control": map[string]string{"type": cacheControl.Type},
			})
		}
	}
	addReasoningDetails := func(details []openrouter.ReasoningDetail, includeText bool) {
		acc.add(details, reasoningPart.Text, includeText)
	}

	switch {
	case strings.HasPrefix(normalizedModel, "anthropic/") && reasoningPart.Text != "":
		metadata := anthropic.GetReasoningMetadata(reasoningPart.Options())
		if metadata == nil {
			setInlineThoughtFallback(true)
			return
		}
		addReasoningDetails([]openrouter.ReasoningDetail{{
			Format:    "anthropic-claude-v1",
			Type:      "reasoning.text",
			Text:      reasoningPart.Text,
			Signature: metadata.Signature,
		}}, true)

	case strings.HasPrefix(normalizedModel, "openai/"):
		metadata := openai.GetReasoningMetadata(reasoningPart.Options())
		if metadata == nil {
			setInlineThoughtFallback(false)
			return
		}
		addReasoningDetails(serializeResponsesReasoningDetails(metadata, "openai-responses-v1"), false)

	case strings.HasPrefix(normalizedModel, "x-ai/") || strings.HasPrefix(normalizedModel, "xai/"):
		metadata := openai.GetReasoningMetadata(reasoningPart.Options())
		if metadata == nil {
			setInlineThoughtFallback(false)
			return
		}
		addReasoningDetails(serializeResponsesReasoningDetails(metadata, "xai-responses-v1"), false)

	case strings.HasPrefix(normalizedModel, "google/"):
		metadata := google.GetReasoningMetadata(reasoningPart.Options())
		if metadata == nil {
			setInlineThoughtFallback(false)
			return
		}
		var details []openrouter.ReasoningDetail
		if reasoningPart.Text != "" {
			details = append(details, openrouter.ReasoningDetail{
				Type:   "reasoning.text",
				Format: "google-gemini-v1",
				Text:   reasoningPart.Text,
			})
		}
		details = append(details, openrouter.ReasoningDetail{
			Type:   "reasoning.encrypted",
			Format: "google-gemini-v1",
			Data:   metadata.Signature,
			ID:     metadata.ToolID,
		})
		addReasoningDetails(details, false)

	default:
		addReasoningDetails([]openrouter.ReasoningDetail{{
			Type:   "reasoning.text",
			Text:   reasoningPart.Text,
			Format: "unknown",
		}}, false)
	}
}

func openRouterAssistantMessage(msg fantasy.Message, normalizedModel string) (*openaisdk.ChatCompletionMessageParamUnion, []fantasy.CallWarning) {
	var warnings []fantasy.CallWarning
	if len(msg.Content) == 1 && msg.Content[0].GetType() == fantasy.ContentTypeText {
		textPart, ok := fantasy.AsContentType[fantasy.TextPart](msg.Content[0])
		if !ok {
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeOther,
				Message: "assistant message text part does not have the right type",
			})
			return nil, warnings
		}
		assistantMsg := openaisdk.AssistantMessage(textPart.Text)
		if anthropicCache := anthropic.GetCacheControl(msg.ProviderOptions); anthropicCache != nil {
			assistantMsg.OfAssistant.SetExtraFields(map[string]any{
				"cache_control": map[string]string{"type": anthropicCache.Type},
			})
		}
		return &assistantMsg, warnings
	}

	assistantMsg := openaisdk.ChatCompletionAssistantMessageParam{Role: "assistant"}
	var reasoningAcc openRouterReasoningExtra
	for i, c := range msg.Content {
		isLastPart := i == len(msg.Content)-1
		cacheControl := anthropic.GetCacheControl(c.Options())
		if cacheControl == nil && isLastPart {
			cacheControl = anthropic.GetCacheControl(msg.ProviderOptions)
		}
		switch c.GetType() {
		case fantasy.ContentTypeText:
			textPart, ok := fantasy.AsContentType[fantasy.TextPart](c)
			if !ok {
				warnings = append(warnings, fantasy.CallWarning{
					Type:    fantasy.CallWarningTypeOther,
					Message: "assistant message text part does not have the right type",
				})
				continue
			}
			if assistantMsg.Content.OfString.Valid() {
				textPart.Text = assistantMsg.Content.OfString.Value + "\n" + textPart.Text
			}
			assistantMsg.Content = openaisdk.ChatCompletionAssistantMessageParamContentUnion{
				OfString: param.NewOpt(textPart.Text),
			}
			if cacheControl != nil {
				assistantMsg.Content.SetExtraFields(map[string]any{
					"cache_control": map[string]string{"type": cacheControl.Type},
				})
			}

		case fantasy.ContentTypeReasoning:
			reasoningPart, ok := fantasy.AsContentType[fantasy.ReasoningPart](c)
			if !ok {
				warnings = append(warnings, fantasy.CallWarning{
					Type:    fantasy.CallWarningTypeOther,
					Message: "assistant message reasoning part does not have the right type",
				})
				continue
			}
			applyOpenRouterAssistantReasoning(&assistantMsg, &reasoningAcc, reasoningPart, normalizedModel, cacheControl)

		case fantasy.ContentTypeToolCall:
			toolCallPart, ok := fantasy.AsContentType[fantasy.ToolCallPart](c)
			if !ok {
				warnings = append(warnings, fantasy.CallWarning{
					Type:    fantasy.CallWarningTypeOther,
					Message: "assistant message tool part does not have the right type",
				})
				continue
			}
			tc := openaisdk.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &openaisdk.ChatCompletionMessageFunctionToolCallParam{
					ID:   toolCallPart.ToolCallID,
					Type: "function",
					Function: openaisdk.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      toolCallPart.ToolName,
						Arguments: toolCallPart.Input,
					},
				},
			}
			if cacheControl != nil {
				tc.OfFunction.SetExtraFields(map[string]any{
					"cache_control": map[string]string{"type": cacheControl.Type},
				})
			}
			assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, tc)

		default:
			// Other content part kinds are not valid inside assistant messages.
		}
	}
	reasoningAcc.apply(&assistantMsg)

	if !openai.HasVisibleAssistantContent(&assistantMsg) {
		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: "dropping empty assistant message (contains neither user-facing content nor tool calls)",
		})
		return nil, warnings
	}
	msgUnion := openaisdk.ChatCompletionMessageParamUnion{OfAssistant: &assistantMsg}
	return &msgUnion, warnings
}

func openRouterToPrompt(prompt fantasy.Prompt, _, model string) ([]openaisdk.ChatCompletionMessageParamUnion, []fantasy.CallWarning) {
	normalizedModel := strings.TrimPrefix(strings.TrimSpace(model), "~")
	var messages []openaisdk.ChatCompletionMessageParamUnion
	var warnings []fantasy.CallWarning
	var media openai.ToolRunBuffer

	for _, msg := range prompt {
		messages = media.Role(msg.Role, messages)
		switch msg.Role {
		case fantasy.MessageRoleSystem:
			m, w := openRouterSystemMessage(msg)
			warnings = append(warnings, w...)
			if m != nil {
				messages = append(messages, *m)
			}
		case fantasy.MessageRoleUser:
			m, w := openRouterUserMessage(msg)
			warnings = append(warnings, w...)
			if m != nil {
				messages = append(messages, *m)
			}
		case fantasy.MessageRoleAssistant:
			m, w := openRouterAssistantMessage(msg, normalizedModel)
			warnings = append(warnings, w...)
			if m != nil {
				messages = append(messages, *m)
			}
		case fantasy.MessageRoleTool:
			toolMessages, deferred, toolWarnings := openai.ToolMessages(msg, anthropic.ToolResultCacheType)
			messages = append(messages, toolMessages...)
			media.Defer(deferred...)
			warnings = append(warnings, toolWarnings...)
		}
	}
	return media.Close(messages), warnings
}
