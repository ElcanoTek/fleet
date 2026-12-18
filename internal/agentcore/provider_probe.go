package agentcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy/providers/vercel"

	"github.com/ElcanoTek/fleet/internal/plural"
)

// Test-connection probe for admin-managed LLM providers. ProbeProvider makes
// ONE cheap, host-side HTTP call against the provider's real endpoint to
// answer "does this key/endpoint actually work?" before the first chat turn
// has to find out:
//
//   - openrouter: GET {base}/api/v1/key — the key-metadata endpoint; the only
//     OpenRouter read that authenticates (the models catalog is public). Honors
//     the OPENROUTER_BASE_URL fake-LLM seam like every other OpenRouter call.
//   - anthropic:  GET {base}/v1/models with x-api-key.
//   - openai:     GET {base}/models with a Bearer key (base defaults to the
//     OpenAI API; a custom base_url probes the OpenAI-compatible endpoint).
//   - ollama:     GET {base}/models — no key required.
//   - openaicompat: GET {base}/models, with a Bearer key only when one is set.
//   - vercel:     GET {base}/models with a Bearer key (base defaults to the AI
//     Gateway). The catalog is public without a key, but the gateway rejects
//     a wrong one with 401, so the probe does test the key.
//   - azure:      GET {v1 root}/models with the Api-Key header, at the same
//     API root turns use (azureBaseURL). That list names models, not the
//     resource's deployments, which are what a row lists, so it is not
//     compared against the row: the probe tests the endpoint and the key.
//   - google:     GET {base}/v1beta/models with the x-goog-api-key header (base
//     defaults to the Gemini API). Gemini answers a wrong key with 400 and
//     reason API_KEY_INVALID, which is reported as an authentication failure.
//   - bedrock:    GET {runtime}/async-invoke?maxResults=1 with a Bearer key, at
//     the Bedrock Runtime endpoint turns use (bedrockRuntimeURL). That is
//     ListAsyncInvokes: a read, and a Runtime action, which Bedrock API keys
//     are for (bedrock:List*, in the policy a long-term key gets by default).
//     It lists no models, so it tests the endpoint and the key.
//
// For types whose probe returns a model catalog, the row's listed models are
// checked against it: absences are reported as a WARNING (MissingModels), not
// a failure — gateways and Ollama tags legitimately under-enumerate.
//
// SECURITY: the API key goes into the request's auth header and NOWHERE else
// — never into ProbeResult fields, errors, or logs. Response bodies are
// size-capped and only parsed for model ids, never echoed. The call follows a
// redirect only within the endpoint's origin (probeClient), so the key never
// reaches a host the row does not name.

// ProbeResult is the wire-shaped outcome of one connection test.
type ProbeResult struct {
	OK bool `json:"ok"`
	// Status is the upstream HTTP status (0 when the request never completed).
	Status int `json:"status,omitempty"`
	// Detail is a one-line, key-free human summary.
	Detail string `json:"detail"`
	// ServedModelCount is how many models the endpoint enumerated (when the
	// probe endpoint returns a catalog; 0 otherwise).
	ServedModelCount int `json:"served_model_count,omitempty"`
	// MissingModels are listed on the provider row but absent from the
	// endpoint's catalog — a warning, not a failure.
	MissingModels []string `json:"missing_models,omitempty"`
	// LatencyMS is the round-trip time of the probe call.
	LatencyMS int64 `json:"latency_ms"`
}

const probeTimeout = 8 * time.Second

// probeBodyCap bounds how much of the upstream response is read — enough for
// any real models catalog, small enough that a misconfigured base_url pointing
// at something huge can't balloon memory.
const probeBodyCap = 4 << 20

// probeClient follows a redirect only within the endpoint's origin, as turns
// do. Go drops Authorization on a redirect to another host but copies every
// other header, so a key sent as Api-Key, x-api-key or x-goog-api-key would
// otherwise reach whatever host the endpoint redirects to.
var probeClient = &http.Client{CheckRedirect: sameOriginRedirect}

// sameOriginRedirect is an http.Client CheckRedirect that follows a redirect
// only within the first request's origin (scheme and host). A redirect
// elsewhere comes back as the 3xx it is.
func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if first := via[0].URL; !strings.EqualFold(req.URL.Scheme, first.Scheme) || !strings.EqualFold(req.URL.Host, first.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

// ProbeProvider tests cfg against its live endpoint. It never returns an
// error — every failure mode is folded into a !OK result with a key-free
// Detail, because the caller's job is to display it, not branch on it.
func ProbeProvider(ctx context.Context, cfg ProviderConfig) ProbeResult {
	// A row missing a field its type requires is reported without a call. For a
	// keyed type this is not just a shortcut: the AI Gateway serves its public
	// catalog to an empty Bearer token, so probing a keyless vercel row would
	// report "connected" for a provider that cannot run a single turn.
	spec, known := LookupProviderType(string(cfg.Type))
	switch {
	case !known:
		return ProbeResult{Detail: fmt.Sprintf("unknown provider type %q", cfg.Type)}
	case spec.APIKeyRequired && strings.TrimSpace(cfg.APIKey) == "":
		return ProbeResult{Detail: fmt.Sprintf("no API key is stored — type %s requires one", cfg.Type)}
	case spec.BaseURLRequired && strings.TrimSpace(cfg.BaseURL) == "":
		return ProbeResult{Detail: fmt.Sprintf("no base_url is set — type %s requires one", cfg.Type)}
	}
	// A region is part of the endpoint's host name: one that is not a Region
	// name must not pick the host the key is sent to.
	if err := CheckProviderFields(spec, cfg.BaseURL, cfg.Region); err != nil {
		return ProbeResult{Detail: err.Error()}
	}
	endpoint, header, catalogued := probeTarget(cfg)
	if endpoint == "" {
		return ProbeResult{Detail: fmt.Sprintf("no connection test for provider type %q", cfg.Type)}
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ProbeResult{Detail: "invalid probe URL (check base_url)"}
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := probeClient.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		// err can embed the URL but never the key (it travels in a header).
		return ProbeResult{Detail: fmt.Sprintf("endpoint unreachable: %v", err), LatencyMS: latency}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, probeBodyCap))

	switch {
	case cfg.Type == ProviderTypeBedrock && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode >= 400 && resp.StatusCode <= 499 && bytes.Contains(body, []byte("scoped to a valid region"))):
		// Bedrock answers a malformed key with 403, and a key without the
		// permission this test needs with 403 AccessDeniedException. AWS
		// documents no status for an expired key, and for a key from another
		// Region only its message ("Credential should be scoped to a valid
		// region"), which is matched whatever 4xx carries it. So the detail
		// names all three causes.
		return ProbeResult{
			Status: resp.StatusCode, LatencyMS: latency,
			Detail: "authentication failed — Bedrock refused the key: check that it is current, that region is the one it was made in, and that it allows bedrock:ListAsyncInvokes, which this test calls",
		}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden,
		resp.StatusCode == http.StatusBadRequest && bytes.Contains(body, []byte("API_KEY_INVALID")):
		return ProbeResult{
			Status: resp.StatusCode, LatencyMS: latency,
			Detail: "authentication failed — the endpoint rejected the API key",
		}
	case resp.StatusCode >= 300 && resp.StatusCode <= 399 && resp.Header.Get("Location") != "":
		return ProbeResult{
			Status: resp.StatusCode, LatencyMS: latency,
			Detail: fmt.Sprintf("endpoint redirected to another host (HTTP %d), which turns do not follow either (check base_url)", resp.StatusCode),
		}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return ProbeResult{
			Status: resp.StatusCode, LatencyMS: latency,
			Detail: fmt.Sprintf("endpoint answered HTTP %d (check base_url and type)", resp.StatusCode),
		}
	}

	res := ProbeResult{OK: true, Status: resp.StatusCode, LatencyMS: latency, Detail: "connected"}
	if !catalogued {
		res.Detail = "connected — key accepted"
		return res
	}
	served := parseProbeModelIDs(body)
	res.ServedModelCount = len(served)
	for _, m := range cfg.Models {
		if !slices.Contains(served, m) {
			res.MissingModels = append(res.MissingModels, m)
		}
	}
	switch {
	case len(served) == 0:
		res.Detail = "connected — endpoint returned no model catalog"
	case len(res.MissingModels) > 0:
		res.Detail = fmt.Sprintf("connected — %s served, but %s not reported by the endpoint",
			plural.Count(len(served), "model", "models"), plural.Count(len(res.MissingModels), "listed model", "listed models"))
	default:
		res.Detail = fmt.Sprintf("connected — %s served", plural.Count(len(served), "model", "models"))
	}
	return res
}

// probeTarget picks the endpoint + auth headers per provider type. catalogued
// reports whether the endpoint's response is a models catalog worth parsing.
func probeTarget(cfg ProviderConfig) (endpoint string, header map[string]string, catalogued bool) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	switch cfg.Type {
	case ProviderTypeOpenRouter:
		if base == "" {
			if o := openRouterBaseURLOverride(); o != "" {
				base = strings.TrimRight(o, "/")
			} else {
				base = "https://openrouter.ai"
			}
		}
		return base + "/api/v1/key", map[string]string{"Authorization": "Bearer " + cfg.APIKey}, false
	case ProviderTypeAnthropic:
		if base == "" {
			base = "https://api.anthropic.com"
		}
		return base + "/v1/models", map[string]string{
			"x-api-key":         cfg.APIKey,
			"anthropic-version": "2023-06-01",
		}, true
	case ProviderTypeOpenAI:
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		return base + "/models", map[string]string{"Authorization": "Bearer " + cfg.APIKey}, true
	case ProviderTypeOllama:
		if base == "" {
			base = defaultOllamaBaseURL
		}
		h := map[string]string{}
		if strings.TrimSpace(cfg.APIKey) != "" {
			h["Authorization"] = "Bearer " + cfg.APIKey
		}
		return base + "/models", h, true
	case ProviderTypeOpenAICompat:
		h := map[string]string{}
		if strings.TrimSpace(cfg.APIKey) != "" {
			h["Authorization"] = "Bearer " + cfg.APIKey
		}
		return base + "/models", h, true
	case ProviderTypeVercel:
		if base == "" {
			base = vercel.DefaultURL
		}
		return base + "/models", map[string]string{"Authorization": "Bearer " + cfg.APIKey}, true
	case ProviderTypeAzure:
		return azureBaseURL(base) + "/models", map[string]string{"Api-Key": cfg.APIKey}, false
	case ProviderTypeGoogle:
		if base == "" {
			base = defaultGeminiBaseURL
		}
		// pageSize: the default page (50) can end before a listed model.
		return base + "/v1beta/models?pageSize=1000", map[string]string{"x-goog-api-key": cfg.APIKey}, true
	case ProviderTypeBedrock:
		return bedrockRuntimeURL(base, strings.TrimSpace(cfg.Region)) + "/async-invoke?maxResults=1",
			map[string]string{"Authorization": "Bearer " + cfg.APIKey}, false
	default:
		return "", nil, false
	}
}

// parseProbeModelIDs extracts model ids from the OpenAI-compatible (and
// Anthropic, same shape) catalog envelope {"data":[{"id":...}]}, or from the
// Gemini API's {"models":[{"name":"models/..."}]}.
func parseProbeModelIDs(body []byte) []string {
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	out := make([]string, 0, len(payload.Data)+len(payload.Models))
	for _, d := range payload.Data {
		if d.ID != "" {
			out = append(out, d.ID)
		}
	}
	for _, m := range payload.Models {
		if id := strings.TrimPrefix(m.Name, "models/"); id != "" {
			out = append(out, id)
		}
	}
	return out
}
