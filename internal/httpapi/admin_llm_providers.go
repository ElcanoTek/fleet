// Admin-managed LLM providers (#289 follow-on): CRUD over the llm_providers
// table plus the resolver rebuild that makes an edit take effect immediately.
//
// Security invariants (mirroring the MCP credential accounts):
//   - API-key VALUES are write-only. Every response carries has_api_key, never
//     the key. There is no read endpoint for a stored key.
//   - All mutation is admin-gated (adminMiddleware). The names+models read used
//     by the model picker (GET /llm-provider-models) is member-level and
//     carries no secret material.
//   - A row is validated (eager client construction, no network) BEFORE it is
//     persisted, and the resolver swap is all-or-nothing — a bad edit leaves
//     the current routing table serving.

package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/secretbox"
	"github.com/ElcanoTek/fleet/internal/store"
)

// llmProviderBody is the create/update payload. APIKey nil = leave unchanged
// (or absent on create); "" = clear the stored key. ContextWindowTokens works
// the same way: nil keeps the stored value (0 on create), so a client that
// predates the field, such as a browser tab still running the pre-082 page,
// cannot reset a declared window by omitting it. Region (a bedrock row's AWS
// Region) is kept the same way when omitted.
type llmProviderBody struct {
	Name                string   `json:"name"`
	Type                string   `json:"type"`
	BaseURL             string   `json:"base_url"`
	Models              []string `json:"models"`
	Enabled             bool     `json:"enabled"`
	APIKey              *string  `json:"api_key"`
	ContextWindowTokens *int     `json:"context_window_tokens"`
	Region              *string  `json:"region"`
}

// handleAdminLLMProviders serves /admin/llm-providers: GET lists every row
// (no key values), POST creates one.
func (s *Server) handleAdminLLMProviders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		providers, err := s.store.ListLLMProviders(r.Context())
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, map[string]any{"providers": providers})
	case http.MethodPost:
		var body llmProviderBody
		if !decodeJSONBody(w, r, &body) {
			return
		}
		in := store.LLMProviderInput{
			Name: body.Name, Type: body.Type, BaseURL: body.BaseURL,
			Models: body.Models, Enabled: body.Enabled, APIKey: body.APIKey,
		}
		if body.ContextWindowTokens != nil {
			in.ContextWindowTokens = *body.ContextWindowTokens
		}
		if body.Region != nil {
			in.Region = *body.Region
		}
		key := ""
		if body.APIKey != nil {
			key = *body.APIKey
		}
		if err := validateLLMProviderRow(in, key); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p, err := s.store.CreateLLMProvider(r.Context(), in)
		if err != nil {
			httpErrorForLLMProvider(w, r, err)
			return
		}
		s.applyLLMProviderChange(w, r, p)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAdminLLMProviderItem serves /admin/llm-providers/{id}: PUT updates,
// DELETE removes, POST {id}/test probes the live endpoint.
func (s *Server) handleAdminLLMProviderItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/admin/llm-providers/")
	if rest, ok := strings.CutSuffix(id, "/test"); ok {
		s.handleAdminLLMProviderTest(w, r, rest)
		return
	}
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "provider id required", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var body llmProviderBody
		if !decodeJSONBody(w, r, &body) {
			return
		}
		in := store.LLMProviderInput{
			Name: body.Name, Type: body.Type, BaseURL: body.BaseURL,
			Models: body.Models, Enabled: body.Enabled, APIKey: body.APIKey,
		}
		if body.ContextWindowTokens != nil {
			in.ContextWindowTokens = *body.ContextWindowTokens
		}
		if body.Region != nil {
			in.Region = *body.Region
		}
		// Effective-key check: an update that leaves the key untouched (nil)
		// counts the stored key; one that sets/clears it counts the new value.
		// An omitted context window or region likewise keeps the stored one.
		effectiveKey := ""
		if body.APIKey != nil {
			effectiveKey = *body.APIKey
		}
		if body.APIKey == nil || body.ContextWindowTokens == nil || body.Region == nil {
			existing, err := s.store.ListLLMProviders(r.Context())
			if err != nil {
				writeInternalError(w, r, err)
				return
			}
			for _, p := range existing {
				if p.ID != id {
					continue
				}
				if body.APIKey == nil && p.HasAPIKey {
					// Placeholder — validateLLMProviderRow only checks presence,
					// never the value, so the real key needn't be decrypted here.
					effectiveKey = "stored"
				}
				if body.ContextWindowTokens == nil {
					in.ContextWindowTokens = p.ContextWindowTokens
				}
				// A kept region goes only to a type that takes one, so a
				// client that changes a bedrock row's type without sending
				// region is not refused for the region it never set.
				if spec, ok := agentcore.LookupProviderType(strings.ToLower(strings.TrimSpace(in.Type))); body.Region == nil && ok && spec.Region {
					in.Region = p.Region
				}
				break
			}
		}
		if err := validateLLMProviderRow(in, effectiveKey); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p, err := s.store.UpdateLLMProvider(r.Context(), id, in)
		if err != nil {
			httpErrorForLLMProvider(w, r, err)
			return
		}
		s.applyLLMProviderChange(w, r, p)
	case http.MethodDelete:
		if err := s.store.DeleteLLMProvider(r.Context(), id); err != nil {
			httpErrorForLLMProvider(w, r, err)
			return
		}
		s.applyLLMProviderChange(w, r, map[string]any{"deleted": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAdminLLMProviderTest serves POST /admin/llm-providers/{id}/test — the
// test-connection probe: one cheap host-side call against the provider's real
// endpoint (key check + model-catalog cross-check where the type supports it).
// Works on disabled rows so an admin can verify before enabling. The response
// carries a key-free summary only; the decrypted key lives in the request
// header of the outbound probe and nowhere else.
func (s *Server) handleAdminLLMProviderTest(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "provider id required", http.StatusBadRequest)
		return
	}
	cfg, err := s.store.GetLLMProviderConfig(r.Context(), id)
	if err != nil {
		httpErrorForLLMProvider(w, r, err)
		return
	}
	result := agentcore.ProbeProvider(r.Context(), agentcore.ProviderConfig{
		Name:    cfg.Name,
		Type:    agentcore.ProviderType(cfg.Type),
		APIKey:  cfg.APIKey,
		BaseURL: cfg.BaseURL,
		Models:  cfg.Models,
		Region:  cfg.Region,
	})
	writeJSON(w, r, result)
}

// applyLLMProviderChange rebuilds the resolver routing table after a persisted
// change, then responds with the row. A rebuild failure is reported (500) but
// the row stays persisted and the PREVIOUS routing table keeps serving — the
// admin sees the error and can fix or delete the row; chat never goes down.
func (s *Server) applyLLMProviderChange(w http.ResponseWriter, r *http.Request, result any) {
	if s.llmProvidersChanged != nil {
		if err := s.llmProvidersChanged(r.Context()); err != nil {
			logInternalError(r.Context(), r, err, 0)
			http.Error(w, "saved, but applying the provider table failed; the previous table is still in use", http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, r, result)
}

// validateLLMProviderRow enforces what the store's shape checks can't: an
// enabled row must be constructible as a provider client, which for the keyed
// types means an API key must be in effect. Uses a placeholder key value —
// only presence is validated host-side; the provider itself validates the
// value on first use.
//
// An enabled non-OpenRouter row must also declare its context window. Those
// endpoints advertise no limit, and the resolver's fallback for an undeclared
// one (32,000 tokens, 4,096 for Ollama) is below what a turn reserves before
// any history with the default tool set, so the row would fail its turns
// without sending a request. OpenRouter rows are exempt: its per-model catalog
// is authoritative and the resolver ignores a declaration for them. The check
// runs after the constructor's, so an unknown type or a missing key is
// reported first.
func validateLLMProviderRow(in store.LLMProviderInput, effectiveKey string) error {
	if !in.Enabled {
		return nil // disabled rows are excluded from the routing table
	}
	typ := agentcore.ProviderType(strings.ToLower(strings.TrimSpace(in.Type)))
	if err := agentcore.ValidateProvider(agentcore.ProviderConfig{
		Name:    strings.ToLower(strings.TrimSpace(in.Name)),
		Type:    typ,
		APIKey:  effectiveKey,
		BaseURL: in.BaseURL,
		Models:  in.Models,
		Region:  in.Region,
	}); err != nil {
		return err
	}
	// == 0, not <= 0: a negative value is the store's range error.
	if typ != agentcore.ProviderTypeOpenRouter && in.ContextWindowTokens == 0 {
		return fmt.Errorf("type %s requires context_window_tokens before the row can be enabled: set the endpoint's real context limit in tokens", typ)
	}
	return nil
}

func httpErrorForLLMProvider(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrLLMProviderNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, secretbox.ErrWrongKey):
		// The row is fine, the box's key is not (a restore without the old
		// key): say what to do instead of a bare 500.
		http.Error(w, secretbox.ErrWrongKey.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrLLMProviderExists), store.IsInputError(err):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeInternalErrorFromHelper(w, r, err)
	}
}

// handleLLMProviderModels serves GET /llm-provider-models — the member-level
// read the model picker unions into its list: enabled providers' names, types,
// and model slugs. Slugs are prefixed "<provider>/<model>" (explicit routing)
// so a picked entry resolves through its provider regardless of list overlap.
// Catch-all providers (empty models list) contribute no model rows of their
// own — they serve any slug — but they ARE listed in `providers` with
// catch_all=true so the web tier can offer a catalog for them (it expands
// known types from the public catwalk model database). No secret material in
// this response: names, types, and model slugs only.
func (s *Server) handleLLMProviderModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Production reads the active resolver, not the database's desired state.
	// The fallback below preserves the store-only seam used by mock engines.
	if engine, ok := s.agent.(interface {
		ModelProviders() []agentcore.ModelProviderInfo
		CheckModelRoute(string) (agentcore.ProviderType, error)
	}); ok {
		if r.URL.Query().Has("slug") {
			slug := strings.TrimSpace(r.URL.Query().Get("slug"))
			kind, err := engine.CheckModelRoute(slug)
			if err != nil {
				writeJSON(w, r, map[string]any{"allowed": false, "slug": slug, "reason": "provider_unavailable", "message": err.Error()})
				return
			}
			writeJSON(w, r, map[string]any{"allowed": true, "slug": slug, "provider_type": kind})
			return
		}
		providers := engine.ModelProviders()
		models := []map[string]string{}
		for _, p := range providers {
			for _, model := range p.Models {
				models = append(models, map[string]string{
					"id": p.Name + "/" + model, "name": p.Name + ": " + model,
					"provider": p.Name, "type": string(p.Type),
				})
			}
		}
		writeJSON(w, r, map[string]any{"models": models, "providers": providers, "routing_known": true})
		return
	}
	providers, err := s.store.ListLLMProviders(r.Context())
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	type entry struct {
		ID       string `json:"id"`   // the slug to send as the turn's model
		Name     string `json:"name"` // display label
		Provider string `json:"provider"`
		Type     string `json:"type"`
	}
	type providerInfo struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		CatchAll bool   `json:"catch_all"` // true when the models list is empty (serves any slug)
	}
	out := []entry{}
	provs := []providerInfo{}
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		provs = append(provs, providerInfo{Name: p.Name, Type: p.Type, CatchAll: len(p.Models) == 0})
		for _, m := range p.Models {
			out = append(out, entry{
				ID:       p.Name + "/" + m,
				Name:     p.Name + ": " + m,
				Provider: p.Name,
				Type:     p.Type,
			})
		}
	}
	writeJSON(w, r, map[string]any{"models": out, "providers": provs})
}
