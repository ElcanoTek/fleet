package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"text/template"

	"database/sql"

	"github.com/go-chi/chi/v5"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/apikeys"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/webhooks"
)

// maxWebhookBody caps the inbound webhook payload at 1 MiB to prevent memory
// exhaustion from oversized requests.
const maxWebhookBody = 1 << 20

// triggerSlugShape bounds an inbound slug to the same URL-safe shape the create
// CLI enforces. An out-of-shape slug can never match a stored trigger, so the
// handler treats it exactly like an unknown slug (no DB probe, same 401) — this
// caps the per-request index lookup and narrows the timing surface.
var triggerSlugShape = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)

// dummyTriggerSecret is a per-process random HMAC key used to equalize work on
// the slug-miss path: an unknown (or malformed) slug still computes one
// HMAC-SHA256 before returning 401, so response timing cannot distinguish a
// valid slug with a bad signature from a slug that does not exist. The shared
// webhooks package owns the generation (single source of truth for the inbound
// verification primitives, reused by the chat webhook endpoint in #268).
var dummyTriggerSecret = webhooks.NewDummySecret()

// triggerTemplateData is the data passed to a trigger's prompt_template. The
// template is a Go text/template (NOT html/template — the output is a plain-text
// prompt, not HTML).
type triggerTemplateData struct {
	// Payload is the full raw JSON request body as a string.
	Payload string
	// Body is the decoded JSON object, for dot-path / index access:
	//   {{ index .Body "action" }}
	Body map[string]interface{}
	// Headers carries selected forwarded request headers.
	Headers triggerHeaders
}

type triggerHeaders struct {
	ContentType string
	UserAgent   string
}

// HandleWebhookTrigger handles POST /triggers/{slug} (#177). It authenticates
// SOLELY via the per-trigger HMAC-SHA256 secret — never the admin API key — so
// external services (GitHub, Slack, CI) can call it without admin credentials.
//
// It fires webhook-kind triggers only. An unknown slug, the slug of a trigger
// of another kind (an email trigger, which only POST /triggers/email/{slug}
// fires, under the email rules), and a bad signature all return an identical
// 401 AND perform the same HMAC work (a dummy compare on the miss path), so
// neither the response nor its timing reveals which slugs exist, or of what
// kind.
func (h *Handlers) HandleWebhookTrigger(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")

	// A fleet_webhook_ key scoped to this slug (#190) authorizes the trigger as an
	// ALTERNATIVE to the per-trigger HMAC secret, letting an operator mint a
	// caller-specific, slug-scoped credential instead of sharing the HMAC secret.
	// A valid webhook key that does NOT list this slug is a definitive 403. When
	// no valid webhook key is presented, authorizedByKey stays false and the
	// existing HMAC path below runs unchanged — including its timing-equalized
	// unknown-slug handling, since an anonymous (no-key) caller hits exactly the
	// same code as before.
	authorizedByKey := false
	if rawKey := webhookKeyFromRequest(r); rawKey != "" {
		// Only the key types SurfaceTrigger admits (webhook) are recognised;
		// any other key falls through to the signature path, as before.
		if valid, key, _ := h.apiKeys.ValidateKeyOn(r.Context(), apikeys.SurfaceTrigger, rawKey, nil, nil, nil); valid && key != nil {
			if !key.AllowsTriggerSlug(slug) {
				writeError(w, http.StatusForbidden, "trigger slug not permitted for this key")
				return
			}
			authorizedByKey = true
			r = withAuthIdentity(r, apiKeyIdentity(key.KeyID))
		}
	}

	// Read the (capped) body first, before the DB lookup, so the work done is the
	// same shape whether or not the slug exists.
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read request body")
		return
	}

	sigHeader := r.Header.Get("X-Hub-Signature-256")
	if sigHeader == "" {
		sigHeader = r.Header.Get("X-Fleet-Signature-256")
	}

	// Look up the trigger only for well-formed slugs; a malformed slug can't match
	// a stored row, so skip the DB probe (DoS guard) and fall through to the
	// equalized dummy-HMAC miss path below. The lookup names the one kind this
	// route fires: a trigger of another kind comes back as no row, so it takes
	// the same miss path as an unknown slug — whichever credential was sent.
	var trig *models.TaskTrigger
	if triggerSlugShape.MatchString(slug) {
		t, lookupErr := h.storage.GetTriggerBySlug(r.Context(), models.TriggerKindWebhook, slug)
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			logging.From(r.Context()).Error("webhook trigger lookup error", "slug", safe.LogSafe(slug), "err", lookupErr)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		trig = t // nil on ErrNoRows
	}

	// Always compute one HMAC — against the real secret when the slug exists, else
	// a per-process dummy — so the unknown-slug and bad-signature paths are
	// timing-indistinguishable. Then fail closed (identical 401) if the slug was
	// unknown OR the signature did not verify.
	secret := dummyTriggerSecret
	if trig != nil {
		secret = trig.Secret
	}
	sigOK := webhooks.VerifyHMACSHA256(body, secret, sigHeader)
	// Fail closed unless the slug exists AND the caller is authorized — either by
	// a slug-scoped webhook key (checked above) or by a valid HMAC signature. The
	// dummy-HMAC compute above keeps the no-key miss path timing-equalized.
	if trig == nil || (!authorizedByKey && !sigOK) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	prompt, err := renderTriggerTemplate(trig.PromptTemplate, body, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "template render error")
		return
	}

	// Replay deduplication (webhooks.ReplayWindow). A signature-authorized
	// request is keyed on the bytes its HMAC covers, the body, so a captured
	// request replayed with any unsigned part changed (a delivery-id header,
	// the signature's "sha256=" prefix or hex case) is still the delivery that
	// already ran, and spawns nothing. A caller authorized by a slug-scoped
	// webhook key presents a credential, not a captured signature: it can send
	// any body it likes, so a body key would not bound it and would only refuse
	// its deliberate repeats; it is not deduplicated, as before.
	replayKey := ""
	if !authorizedByKey {
		replayKey = webhooks.HMACReplayKey(body)
	}
	// A repeat of a delivery that already ran is answered as one, whatever the
	// budget says by now: refused, its sender would go on sending it until the
	// replay window is over and the event ran a second time.
	switch replayed, err := h.storage.WebhookReplayed(r.Context(), trig.ID, replayKey); {
	case err != nil:
		logging.From(r.Context()).Error("webhook trigger dedup lookup error", "slug", safe.LogSafe(slug), "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	case replayed:
		writeJSON(w, r, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}
	if h.triggerBudgetRefused(w, r, trig) {
		return
	}
	runID, duplicate, err := h.storage.SpawnWebhookRun(r.Context(), trig, prompt, replayKey)
	if err != nil {
		logging.From(r.Context()).Error("webhook trigger enqueue error", "slug", safe.LogSafe(slug), "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if duplicate {
		writeJSON(w, r, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}

	writeJSON(w, r, http.StatusAccepted, map[string]string{"run_id": runID.String()})
}

// webhookKeyFromRequest extracts a presented API key from either the X-API-Key
// header or an Authorization: Bearer header (in that order). Empty when neither
// is present.
func webhookKeyFromRequest(r *http.Request) string {
	if k := r.Header.Get("X-API-Key"); k != "" {
		return k
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// renderTriggerTemplate renders a trigger's prompt_template against the inbound
// payload. An empty template yields an empty string (the spawn path then falls
// back to the template task's own prompt). The body is best-effort JSON-decoded
// for {{ index .Body ... }} access; a non-JSON body leaves .Body nil but still
// exposes the raw .Payload.
func renderTriggerTemplate(tmpl string, body []byte, r *http.Request) (string, error) {
	if strings.TrimSpace(tmpl) == "" {
		return "", nil
	}
	var decoded map[string]interface{}
	_ = json.Unmarshal(body, &decoded) // best-effort; nil on non-object payloads

	data := triggerTemplateData{
		Payload: string(body),
		Body:    decoded,
		Headers: triggerHeaders{
			ContentType: r.Header.Get("Content-Type"),
			UserAgent:   r.Header.Get("User-Agent"),
		},
	}

	// G708: the template is operator-configured (set via `fleet sched
	// trigger create --template`, an admin-only path), NEVER attacker-supplied.
	// The inbound webhook payload is exposed only as DATA (.Payload/.Body), not as
	// the template text. The rendered output is a plain-text LLM prompt, not
	// executed code — hence text/template (not html/template) is the right choice.
	//nolint:gosec // G708: prompt_template is operator-authored, not request input.
	t, err := template.New("trigger").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	if err := t.Execute(&sb, data); err != nil {
		return "", err
	}
	return sb.String(), nil
}
