// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// The model picker's catalog endpoints. The OpenRouter listing is the SAME
// process-wide cache the run loop keeps for context windows
// (agentcore.SharedModelsCache: one fetch, honoring OPENROUTER_BASE_URL in
// tests, degrading to last-known on an outage). There is deliberately no price
// ceiling on what the picker offers: spend is governed by the per-run cost
// ceilings, not by model selection.

// modelsPageURL is where the picker sends a user who wants to browse.
const modelsPageURL = "https://openrouter.ai/models"

// errValidateModel is shown to the browser verbatim, exactly as the Next.js
// route worded it, so the picker's message did not change across ADR-0091.
var errValidateModel = errors.New("Failed to validate model.") //nolint:revive,staticcheck // user-facing copy, not a wrapped error

// majorLabs is the curated cross-lab picker: one row per lab, in this order.
// Meta and Cohere are intentionally omitted.
var majorLabs = []string{"z-ai", "anthropic", "openai", "google", "x-ai", "deepseek", "moonshotai", "qwen", "mistralai", "nvidia"}

// modelCatalogs holds the catwalk cache and the OpenRouter catalog seam.
type modelCatalogs struct {
	http       *http.Client
	catwalkURL string
	// openrouter is the catalog seam (tests substitute a fixed one).
	openrouter agentcore.ModelCatalog

	// mu guards the catwalk cache below; it is never held across the
	// network fetch (#2041), only while reading or swapping the fields.
	mu        sync.Mutex
	catwalk   []catwalkProvider
	catwalkAt time.Time
	// catwalkErr is the last fetch failure, served until
	// catwalkErrAt+catwalkFailureTTL.
	catwalkErr   error
	catwalkErrAt time.Time
	// fetchTimeout bounds the shared fetch; zero means catwalkFetchTimeout
	// (a test that holds the fetch open sets it longer).
	fetchTimeout time.Duration
	// catwalkCall is the in-flight fetch every concurrent caller waits on.
	catwalkCall *catwalkCall
}

// catwalkCall is one shared catwalk fetch: done closes once providers/err are
// set, and every caller that arrived while it ran reads the same outcome.
type catwalkCall struct {
	done      chan struct{}
	providers []catwalkProvider
	err       error
}

func newModelCatalogs(c *http.Client, catwalkURL string) *modelCatalogs {
	return &modelCatalogs{http: c, catwalkURL: catwalkURL, openrouter: agentcore.SharedModelsCache()}
}

// orCatalog is the picker's view of the OpenRouter listing: entries with a
// usable completion price, in listing order, plus a by-slug index that also
// resolves the dated canonical form.
type orCatalog struct {
	entries   []agentcore.ModelInfo
	bySlug    map[string]agentcore.ModelInfo
	fetchedAt time.Time
}

func (m *modelCatalogs) loadOpenRouter() (*orCatalog, error) {
	all := m.openrouter.AllEntries()
	c := &orCatalog{bySlug: map[string]agentcore.ModelInfo{}, fetchedAt: m.openrouter.LastFetchedAt()}
	for _, e := range all {
		// An entry without a numeric completion price cannot be reasoned about
		// for cost; OpenRouter's "0" (a free tier) is a real price.
		if e.ID == "" || !e.HasCompletionPrice {
			continue
		}
		c.entries = append(c.entries, e)
		c.bySlug[e.ID] = e
		// Variants (":batch", ":free") share their base model's canonical slug,
		// which names the base whatever the listing's order.
		if _, taken := c.bySlug[e.CanonicalSlug]; e.CanonicalSlug != "" && (!taken || e.HasSlug(e.CanonicalSlug)) {
			c.bySlug[e.CanonicalSlug] = e
		}
	}
	if len(c.entries) == 0 {
		return nil, errNoUsableModels
	}
	return c, nil
}

// isTextCompletion: the chat UI renders text only, so a model must emit text
// and nothing else; an unknown modality list passes (legacy listings omit it).
func isTextCompletion(e agentcore.ModelInfo) bool {
	if len(e.OutputModalities) == 0 {
		return true
	}
	for _, m := range e.OutputModalities {
		if m != "text" {
			return false
		}
	}
	return true
}

// listAllowed: every text-completion model a chat can run on
// (agentcore.ModelInfo.UsableInChat: takes tools, not a ":batch" variant), most
// expensive first (a proxy for quality), slug as the tiebreak. An operator's
// pin stays listed whatever the catalog says about its tools.
func listAllowed(c *orCatalog, pinned []string) []agentcore.ModelInfo {
	var out []agentcore.ModelInfo
	for _, e := range c.entries {
		if isTextCompletion(e) && (e.UsableInChat() || isPinned(e, pinned)) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CompletionPerToken != out[j].CompletionPerToken {
			return out[i].CompletionPerToken > out[j].CompletionPerToken
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// isPinned reports whether an operator pinned exactly this entry, by its id or
// its dated canonical slug.
func isPinned(e agentcore.ModelInfo, pinned []string) bool {
	return slices.ContainsFunc(pinned, e.HasSlug)
}

// baseSlug strips an OpenRouter ":variant" suffix.
func baseSlug(slug string) string {
	if i := strings.IndexByte(slug, ':'); i >= 0 {
		return slug[:i]
	}
	return slug
}

// listLatestPerLab: per lab, the newest text-only model a chat can run on
// (UsableInChat) that is not a pinned tier slug and not a ":free" variant; ties on created go to the higher
// completion price. The tier slugs are excluded because they already have a
// row of their own.
//
// A lab whose newest model an operator pinned under another name
// (relabelled) gets a second row: its next-newest model that is not
// relabelled either. The newest stays in the list rather than being replaced,
// because only the browser knows whether the workspace's routing offers the
// pin at all: where it does, the newest row takes the operator's name and
// the second row keeps the lab's; where it does not, the lab's newest model
// is still offered. Slugs are compared variant-insensitively, and against an
// entry's dated canonical slug as well as its id, since a pin may use either.
func listLatestPerLab(c *orCatalog, tiers, relabelled []string) []agentcore.ModelInfo {
	slugSet := func(slugs []string) map[string]bool {
		set := map[string]bool{}
		for _, s := range slugs {
			set[baseSlug(s)] = true
		}
		return set
	}
	in := func(set map[string]bool, e agentcore.ModelInfo) bool {
		return set[baseSlug(e.ID)] || (e.CanonicalSlug != "" && set[baseSlug(e.CanonicalSlug)])
	}
	skip, renamed := slugSet(tiers), slugSet(relabelled)
	newest := func(lab string, alsoSkip map[string]bool) *agentcore.ModelInfo {
		prefix := lab + "/"
		var best *agentcore.ModelInfo
		for i := range c.entries {
			e := c.entries[i]
			if !strings.HasPrefix(e.ID, prefix) || in(skip, e) || in(alsoSkip, e) || strings.HasSuffix(e.ID, ":free") || !isTextCompletion(e) || !e.UsableInChat() {
				continue
			}
			if best == nil || e.Created > best.Created || (e.Created == best.Created && e.CompletionPerToken > best.CompletionPerToken) {
				best = &c.entries[i]
			}
		}
		return best
	}
	var out []agentcore.ModelInfo
	for _, lab := range majorLabs {
		best := newest(lab, nil)
		if best == nil {
			continue
		}
		out = append(out, *best)
		if in(renamed, *best) {
			if next := newest(lab, renamed); next != nil {
				out = append(out, *next)
			}
		}
	}
	return out
}

// The model catalog's fixed refusals.
var (
	errNoUsableModels          = errors.New("openrouter models response contained no usable entries")
	errNoPerLabModels          = errors.New("no per-lab models were found")
	errModelCatalogUnavailable = errors.New("the model catalog could not be loaded")
)

// badGateway answers 502 for a model catalog that could not be read.
func badGateway(w http.ResponseWriter, r *http.Request, err error) {
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": catalogErrorText(r, err)})
}

// catalogErrorText keeps the text of one of the package's fixed catalog
// refusals; anything else (the catwalk fetch failing) is logged and answered
// with errModelCatalogUnavailable.
func catalogErrorText(r *http.Request, err error) string {
	for _, fixed := range []error{errValidateModel, errNoUsableModels, errNoPerLabModels} {
		if errors.Is(err, fixed) {
			return fixed.Error()
		}
	}
	logging.From(r.Context()).Error("model catalog: internal error answered with a fixed message", "err", safe.LogSafe(err.Error()))
	return errModelCatalogUnavailable.Error()
}

type catalogModel struct {
	Slug            string  `json:"slug"`
	Name            string  `json:"name"`
	ContextLength   int     `json:"context_length,omitempty"`
	Created         int64   `json:"created,omitempty"`
	PriceCompletion float64 `json:"price_completion"`
	PricePrompt     float64 `json:"price_prompt"`
}

type rankedModel struct {
	Slug            string  `json:"slug"`
	Name            string  `json:"name"`
	Created         int64   `json:"created,omitempty"`
	PricePrompt     float64 `json:"price_prompt"`
	PriceCompletion float64 `json:"price_completion"`
}

func displayName(e agentcore.ModelInfo) string {
	if e.Name != "" {
		return e.Name
	}
	return e.ID
}

func (g *Gateway) registerModels(mux *http.ServeMux) {
	// GET /api/model-catalog — every text-capable model the picker offers.
	mux.HandleFunc("GET /api/model-catalog", func(w http.ResponseWriter, r *http.Request) {
		if g.session(r) == nil {
			unauthorized(w)
			return
		}
		c, err := g.models.loadOpenRouter()
		if err != nil {
			badGateway(w, r, err)
			return
		}
		models := []catalogModel{}
		for _, e := range listAllowed(c, g.cfg.PinnedSlugs) {
			models = append(models, catalogModel{e.ID, displayName(e), e.ContextLength, e.Created, e.CompletionPerToken, e.PromptPerToken})
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models, "cached_at": c.fetchedAt.UnixMilli()})
	})

	// GET /api/model-rankings — one model per major lab (the newest), for the
	// picker before a search query. The pinned tier slugs are excluded so a
	// lab's newest row does not duplicate a pinned one. A lab whose newest
	// model is a relabelled pin (FLEET_PINNED_MODELS with a label) also gets
	// its next-newest model, so the lab keeps a row under its own name.
	mux.HandleFunc("GET /api/model-rankings", func(w http.ResponseWriter, r *http.Request) {
		if g.session(r) == nil {
			unauthorized(w)
			return
		}
		c, err := g.models.loadOpenRouter()
		if err != nil {
			badGateway(w, r, err)
			return
		}
		entries := listLatestPerLab(c, []string{agentcore.DefaultCoreModel, agentcore.DefaultMaxModel}, g.cfg.RelabelledPinSlugs)
		if len(entries) == 0 {
			badGateway(w, r, errNoPerLabModels)
			return
		}
		models := []rankedModel{}
		for _, e := range entries {
			models = append(models, rankedModel{e.ID, displayName(e), e.Created, e.PromptPerToken, e.CompletionPerToken})
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models, "cached_at": c.fetchedAt.UnixMilli()})
	})

	// GET /api/model-check?slug= — the custom-slug input's verdict. Routing is
	// chat-server's (an admin-configured provider may own the slug); only an
	// OpenRouter-routed slug is looked up in the catalog. Catalog trouble is a
	// 502 so the UI fails open rather than blocking send.
	mux.HandleFunc("GET /api/model-check", g.handleModelCheck)

	// GET /api/catwalk-models — the catwalk model database, trimmed, so the
	// pickers can expand an admin's catch-all provider by type. Advisory.
	mux.HandleFunc("GET /api/catwalk-models", func(w http.ResponseWriter, r *http.Request) {
		if g.session(r) == nil {
			unauthorized(w)
			return
		}
		providers, err := g.models.loadCatwalk(r.Context())
		if err != nil {
			badGateway(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
	})
}

// modelRefusal is why the slug check turns a model down. The composer shows
// Message translated, so the localization inventory
// (scripts/check_localizations_test.go) reads it from these literals.
type modelRefusal struct{ Reason, Message string }

func (g *Gateway) handleModelCheck(w http.ResponseWriter, r *http.Request) {
	s := g.session(r)
	if s == nil {
		unauthorized(w)
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("slug"))
	if slug == "" {
		writeJSON(w, http.StatusOK, struct {
			Allowed   bool   `json:"allowed"`
			Slug      string `json:"slug"`
			Reason    string `json:"reason"`
			Message   string `json:"message"`
			ModelsURL string `json:"models_url"`
		}{false, slug, "empty", "Model slug is required.", modelsPageURL})
		return
	}
	status, hdr, body, ok := g.callCapture(g.chat, call{
		method: http.MethodGet,
		target: "/llm-provider-models?slug=" + encodeURIComponent(slug),
		header: http.Header{}, who: sessionPrincipal(s),
	})
	if !ok {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errChatServerNoBackend.Error()})
		return
	}
	if status == http.StatusUnauthorized && hdr.Get("X-Session-Revoked") == "1" {
		g.clearSessionCookie(w, r)
	}
	if status < 200 || status > 299 {
		w.Header().Set("Content-Type", "text/plain;charset=UTF-8")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	var route map[string]any
	if err := json.Unmarshal(body, &route); err != nil {
		badGateway(w, r, errValidateModel)
		return
	}
	if allowed, isBool := route["allowed"].(bool); isBool && !allowed {
		route["models_url"] = "/settings/admin/providers"
		writeJSON(w, http.StatusOK, route)
		return
	}
	if allowed, isBool := route["allowed"].(bool); isBool && allowed && route["provider_type"] != "openrouter" {
		// Native/gateway slugs are not OpenRouter catalog ids; routing is all
		// that can be checked locally.
		writeJSON(w, http.StatusOK, map[string]any{"allowed": true, "slug": slug})
		return
	}
	c, err := g.models.loadOpenRouter()
	if err != nil {
		badGateway(w, r, err)
		return
	}
	// An unknown slug is allowed: a newly released model keeps working while
	// the cache is stale. A ":batch" slug says what it is without the catalog.
	entry, known := c.bySlug[slug]
	batch := agentcore.IsBatchVariant(slug) || (known && agentcore.IsBatchVariant(entry.ID))
	pinned := slices.Contains(g.cfg.PinnedSlugs, slug) || (known && isPinned(entry, g.cfg.PinnedSlugs))
	if (batch || (known && !entry.SupportsTools())) && !pinned {
		// Known not to work: say so now, before a message is sent into it.
		refusal := modelRefusal{Reason: "no_tool_support", Message: "This model can't use tools, and every chat here needs them. Pick a different model."}
		if batch {
			refusal = modelRefusal{Reason: "batch_only", Message: "This is a batch-only variant of the model and can't answer in chat. Pick a different model."}
		}
		writeJSON(w, http.StatusOK, map[string]any{"allowed": false, "slug": slug, "reason": refusal.Reason, "message": refusal.Message, "models_url": modelsPageURL})
		return
	}
	var perMillion any
	if known {
		perMillion = entry.CompletionPerToken * 1_000_000
	}
	writeJSON(w, http.StatusOK, struct {
		Allowed                 bool   `json:"allowed"`
		Slug                    string `json:"slug"`
		Known                   bool   `json:"known"`
		CompletionUSDPerMillion any    `json:"completion_usd_per_million"`
	}{true, slug, known, perMillion})
}

// ── catwalk ────────────────────────────────────────────────────────────────

type catwalkModel struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	ContextWindow float64 `json:"context_window,omitempty"`
	CostPer1MOut  float64 `json:"cost_per_1m_out,omitempty"`
}

type catwalkProvider struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Models []catwalkModel `json:"models"`
}

const (
	catwalkTTL = 24 * time.Hour
	// catwalkFailureTTL is how long a failed fetch is served from cache, so an
	// unreachable catwalk costs one outbound attempt per window rather than
	// one per picker open (#2041).
	catwalkFailureTTL = 2 * time.Minute
	// catwalkFetchTimeout bounds the shared fetch, which is detached from
	// any one caller's cancellation.
	catwalkFetchTimeout = 8 * time.Second
)

func (m *modelCatalogs) catwalkProvidersURL() string {
	base := firstNonEmpty(m.catwalkURL, "https://catwalk.charm.land")
	return strings.TrimRight(base, "/") + "/v2/providers"
}

// loadCatwalk returns the cached catwalk providers, fetching them when the
// cache is stale. Concurrent callers share one in-flight fetch; ctx bounds
// only this caller's wait, not the shared fetch. A failure is cached for
// catwalkFailureTTL.
func (m *modelCatalogs) loadCatwalk(ctx context.Context) ([]catwalkProvider, error) {
	m.mu.Lock()
	if m.catwalk != nil && time.Since(m.catwalkAt) < catwalkTTL {
		providers := m.catwalk
		m.mu.Unlock()
		return providers, nil
	}
	if m.catwalkErr != nil && time.Since(m.catwalkErrAt) < catwalkFailureTTL {
		err := m.catwalkErr
		m.mu.Unlock()
		return nil, err
	}
	call := m.catwalkCall
	if call == nil {
		call = &catwalkCall{done: make(chan struct{})}
		m.catwalkCall = call
		// Detached from this caller's cancellation (but bounded by
		// catwalkFetchTimeout) so one caller giving up does not fail the
		// others sharing the fetch.
		go m.runCatwalkFetch(context.WithoutCancel(ctx), call)
	}
	m.mu.Unlock()

	select {
	case <-call.done:
		return call.providers, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// runCatwalkFetch performs the shared fetch, records the outcome in the
// cache, and releases every waiter.
func (m *modelCatalogs) runCatwalkFetch(parent context.Context, call *catwalkCall) {
	ctx, cancel := context.WithTimeout(parent, m.catwalkFetchTimeout())
	defer cancel()
	call.providers, call.err = m.fetchCatwalk(ctx)
	m.mu.Lock()
	now := time.Now()
	if call.err != nil {
		m.catwalkErr, m.catwalkErrAt = call.err, now
	} else {
		m.catwalk, m.catwalkAt = call.providers, now
		m.catwalkErr = nil
	}
	m.catwalkCall = nil
	m.mu.Unlock()
	close(call.done)
}

func (m *modelCatalogs) catwalkFetchTimeout() time.Duration {
	if m.fetchTimeout > 0 {
		return m.fetchTimeout
	}
	return catwalkFetchTimeout
}

func (m *modelCatalogs) fetchCatwalk(ctx context.Context) ([]catwalkProvider, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.catwalkProvidersURL(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	client := *m.http
	client.Timeout = m.catwalkFetchTimeout()
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, errors.New("catwalk providers fetch failed: " + res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	return parseCatwalkProviders(raw)
}

func parseCatwalkProviders(raw []byte) ([]catwalkProvider, error) {
	var payload []map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return nil, errors.New("catwalk providers response is not an array")
	}
	trimmed := func(v any) string {
		s, _ := v.(string)
		return strings.TrimSpace(s)
	}
	positive := func(v any) float64 {
		f, _ := v.(float64)
		if f > 0 {
			return f
		}
		return 0
	}
	var out []catwalkProvider
	for _, p := range payload {
		id := trimmed(p["id"])
		if id == "" {
			continue
		}
		models := []catwalkModel{}
		rawModels, _ := p["models"].([]any)
		for _, rm := range rawModels {
			mm, _ := rm.(map[string]any)
			mid := trimmed(mm["id"])
			if mid == "" {
				continue
			}
			models = append(models, catwalkModel{
				ID:            mid,
				Name:          firstNonEmpty(trimmed(mm["name"]), mid),
				ContextWindow: positive(mm["context_window"]),
				CostPer1MOut:  positive(mm["cost_per_1m_out"]),
			})
		}
		out = append(out, catwalkProvider{ID: id, Name: firstNonEmpty(trimmed(p["name"]), id), Type: trimmed(p["type"]), Models: models})
	}
	if len(out) == 0 {
		return nil, errors.New("catwalk providers response contained no usable entries")
	}
	return out, nil
}
