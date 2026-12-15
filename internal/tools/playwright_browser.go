package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	neturl "net/url"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/redact"
)

// PlaywrightBrowserToolName is the canonical name of the built-in local
// Playwright + headless Chromium browser automation tool (with Co-Pilot Live View).
const PlaywrightBrowserToolName = "playwright_browser"

// PlaywrightBrowserParams defines the schema-generating input parameters for playwright_browser.
type PlaywrightBrowserParams struct {
	Action         string                  `json:"action,omitempty" description:"'run' (default: headless Chromium run with optional steps, DOM inspection, and network capture), 'start_session' (start an interactive Co-Piloted Live Browser Session and return a live_view_url for the user to solve logins/CAPTCHAs/2FA), 'steps' (run steps in an existing session_id), 'snapshot' (inspect current page of session_id after the user interacts), or 'close_session' (close session_id)."`
	URL            string                  `json:"url,omitempty" description:"Target https:// URL to open (required for 'run' and 'start_session')."`
	SessionID      string                  `json:"session_id,omitempty" description:"Co-Pilot browser session_id from 'start_session' (required for 'steps', 'snapshot', and 'close_session')."`
	Steps          []playwrightrunner.Step `json:"steps,omitempty" description:"Ordered declarative Playwright actions: each step has action ('goto'|'fill'|'click'|'wait_for'|'press'|'select'|'extract'|'sleep'), selector (CSS or Playwright text selector), value (use '{{USERNAME}}' / '{{PASSWORD}}' / '{{SECRET}}' for credentials), mode ('text'|'html'|'table_json'|'attribute' for extract), attribute, timeout_ms, optional."`
	UsernameRef    string                  `json:"username_ref,omitempty" description:"Optional username or '$secret:<field_id>' reference from a show_ui submission."`
	PasswordRef    string                  `json:"password_ref,omitempty" description:"Optional '$secret:<field_id>' reference from a show_ui password field submission (resolved host-side, never exposed in plaintext)."`
	InspectDOM     bool                    `json:"inspect_dom,omitempty" description:"When true, returns interactive DOM elements (inputs, buttons, forms, tables) and their selectors."`
	CaptureNetwork bool                    `json:"capture_network,omitempty" description:"When true, captures XHR/fetch/JSON/GraphQL API calls made by the page so you can discover hidden JSON APIs."`
}

// PlaywrightBrowserContext carries per-turn user and secret resolution callbacks
// for playwright_browser.
type PlaywrightBrowserContext struct {
	UserEmail     string
	PublicBaseURL string
	ResolveSecret func(ctx context.Context, ref, targetURL string) (string, error)
}

type playwrightBrowserCtxKey struct{}

// WithPlaywrightBrowserContext attaches per-turn user and secret-resolution
// metadata to ctx for playwright_browser.
func WithPlaywrightBrowserContext(ctx context.Context, pctx PlaywrightBrowserContext) context.Context {
	return context.WithValue(ctx, playwrightBrowserCtxKey{}, pctx)
}

func playwrightBrowserContextFrom(ctx context.Context) PlaywrightBrowserContext {
	if ctx == nil {
		return PlaywrightBrowserContext{}
	}
	v, _ := ctx.Value(playwrightBrowserCtxKey{}).(PlaywrightBrowserContext)
	return v
}

const playwrightBrowserDescription = `Drive a built-in headless Chromium browser via Playwright, inspect rendered DOM and XHR/JSON network traffic, or open a Co-Piloted Live Browser View link so the user can solve a login, CAPTCHA, or 2FA in real time — with no Browserbase account or external API key required.

Actions:
- 'run' (default): Navigate to 'url', run optional declarative 'steps' (fill, click, wait_for, press, select, extract), and return rendered page text, extracted data, interactive DOM selectors ('inspect_dom': true), and background XHR/fetch/JSON network calls ('capture_network': true).
- 'start_session': Launch a persistent Co-Piloted Live Browser Session at 'url' and return 'session_id' + 'live_view_url'. Share 'live_view_url' as a markdown link with the user whenever a page needs human help (CAPTCHA, 2FA/MFA, SSO login, or complex consent wall), tell them what to do in the live browser tab, and END YOUR TURN so they can reply when done.
- 'snapshot': Inspect the current page of an active 'session_id' after the user finishes logging in or solving a CAPTCHA in the Co-Pilot Live View.
- 'steps': Execute additional Playwright 'steps' inside an active 'session_id' (preserving the user's logged-in cookies and session state).
- 'close_session': Close 'session_id' when the task is complete.

Credentials:
- Collect passwords/tokens via show_ui with format='password' (which vaults the value host-side as '$secret:<field_id>'), with the site's URL in the same form (a text_input with id 'portal_url', format='url', prefilled with the target): the reference is used only at a site named in that submission, and a URL in the card's text does not count. Pass that reference in 'password_ref', using '{{USERNAME}}' and '{{PASSWORD}}' inside step values.`

// NewPlaywrightBrowserTool constructs the built-in playwright_browser tool,
// held to the run's network posture (ADR-0126): its Chromium runs on the
// host, outside the sandbox, so every connection it opens goes through a
// guard proxy that applies egress. A sealed run is not offered the tool at
// all (baseTools); this instance refuses there too, so a mis-wired roster
// still fails closed.
func NewPlaywrightBrowserTool(egress HostEgress) fantasy.AgentTool {
	return fantasy.NewAgentTool(
		PlaywrightBrowserToolName,
		playwrightBrowserDescription,
		func(ctx context.Context, params PlaywrightBrowserParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			res, err := executePlaywrightBrowserTool(ctx, egress, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			out, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				return fantasy.NewTextErrorResponse("playwright_browser: failed to encode result"), nil //nolint:nilerr // Tool errors are returned in TextErrorResponse.
			}
			return fantasy.NewTextResponse(string(out)), nil
		},
	)
}

// RunPlaywrightBrowserForApproval executes an approved playwright_browser
// call under egress, the network posture the staging conversation has NOW
// (its Lockdown mode and the fleet-wide mode), so an Approve click cannot
// lift a seal or an allowlist the turn itself is held to.
func RunPlaywrightBrowserForApproval(ctx context.Context, pctx PlaywrightBrowserContext, egress HostEgress, params PlaywrightBrowserParams) (string, error) {
	ctx = WithPlaywrightBrowserContext(ctx, pctx)
	res, err := executePlaywrightBrowserTool(ctx, egress, params)
	if err != nil {
		return "", err
	}
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode playwright_browser result: %w", err)
	}
	return string(out), nil
}

// playwrightBrowserActions maps every action name playwright_browser accepts,
// aliases included, to its canonical action.
var playwrightBrowserActions = map[string]string{
	"": "run", "run": "run", "probe": "run", "navigate": "run", "browse": "run",
	"start_session": "start_session", "copilot": "start_session", "live": "start_session", "open_session": "start_session",
	"steps": "steps", "step": "steps", "run_steps": "steps", "act": "steps",
	"snapshot":      "snapshot",
	"close_session": "close_session", "close": "close_session", "end": "close_session",
}

// NormalizePlaywrightBrowserAction maps an action name or one of its aliases
// (trimmed, any case) to the canonical action ("run", "start_session",
// "steps", "snapshot", "close_session"), or "" when it is none. The
// executor applies it, so an approved call under an alias runs.
func NormalizePlaywrightBrowserAction(raw string) string {
	return playwrightBrowserActions[strings.ToLower(strings.TrimSpace(raw))]
}

// PlaywrightBrowserActions returns a copy of every action name the tool
// accepts, mapped to its canonical action, so the approval gate's tests can
// check that each one that runs browser steps is staged.
func PlaywrightBrowserActions() map[string]string {
	return maps.Clone(playwrightBrowserActions)
}

// errBrowserSealed refuses the browser in a run with no outside network.
var errBrowserSealed = fmt.Errorf("playwright_browser is unavailable: %w", errEgressSealed)

// PlaywrightBrowserEgressRefusal returns the refusal playwright_browser gives
// a call under egress before any browser work, or nil: the executor applies
// it, and so does the approval stager's precheck, so a call the executor is
// certain to refuse never becomes a card. sessionHostRestricted, when not
// nil, reports for a live session the caller may use whether it started
// under a restricted posture (ok false: no such session; the executor's own
// lookup reports that).
func PlaywrightBrowserEgressRefusal(egress HostEgress, params PlaywrightBrowserParams, sessionHostRestricted func(sessionID string) (restricted, ok bool)) error {
	action := NormalizePlaywrightBrowserAction(params.Action)
	// A sealed run may only close a session; anything else would open (or
	// drive) a host-side browser with internet access.
	if egress.Sealed() && action != "close_session" {
		return errBrowserSealed
	}
	if err := checkBrowserTargets(egress, action, params); err != nil {
		return err
	}
	if egress.Restricted() && (action == "steps" || action == "snapshot") && sessionHostRestricted != nil {
		if restricted, ok := sessionHostRestricted(params.SessionID); ok && !restricted {
			return errSessionUnrestricted
		}
	}
	return nil
}

// checkBrowserTargets refuses, before any browser starts, a call whose url or
// goto step the run's network posture would refuse: a clear error up front.
// Only what the action opens is checked: url for run and start_session, goto
// steps for those and steps; snapshot and close_session open nothing. The
// guard proxy's HostPolicy is what holds every later connection (a click, a
// redirect, a subresource) to the same rule.
func checkBrowserTargets(egress HostEgress, action string, params PlaywrightBrowserParams) error {
	if !egress.Restricted() {
		return nil
	}
	var targets []string
	switch action {
	case "run", "start_session":
		targets = append(targets, params.URL)
	case "steps":
	default:
		return nil
	}
	for _, st := range params.Steps {
		if strings.EqualFold(strings.TrimSpace(st.Action), "goto") {
			targets = append(targets, st.Value, st.Selector)
		}
	}
	for _, raw := range targets {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := neturl.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue // not an absolute URL; ValidateTargetURL / the worker reject it
		}
		if err := egress.CheckURL(u); err != nil {
			return err
		}
	}
	return nil
}

// errSessionUnrestricted refuses to drive, under a restricted posture, a live
// session that started without one.
var errSessionUnrestricted = errors.New("this live browser session was started without this deployment's network allowlist (by connector studio, say), so it cannot be used here: start a new one with playwright_browser action='start_session'")

// checkSessionEgress refuses steps or a snapshot on a live session whose
// browser was not held to a network posture from its start, when this call
// is. The session's page, and the connections its browser keeps open, were
// never checked, and a rule applied now would not reach those connections.
// Sessions started under the posture are held to it from their first
// connection (fleet-wide mode cannot change while a session lives).
func checkSessionEgress(egress HostEgress, sess *playwrightrunner.LiveSession) error {
	if egress.Restricted() && !sess.HostRestricted() {
		return errSessionUnrestricted
	}
	return nil
}

func executePlaywrightBrowserTool(ctx context.Context, egress HostEgress, params PlaywrightBrowserParams) (any, error) {
	if ArgsCarryRedactionMarker(params) {
		return nil, ErrRedactionMarkerArgument
	}
	action := NormalizePlaywrightBrowserAction(params.Action)
	// The session check needs the session itself; the steps and snapshot
	// branches make it (checkSessionEgress) on the one they drive.
	if err := PlaywrightBrowserEgressRefusal(egress, params, nil); err != nil {
		return nil, err
	}
	hostPolicy := egress.browserHostPolicy()
	pctx := playwrightBrowserContextFrom(ctx)
	if pctx.ResolveSecret == nil && ArgsCarryVaultReference(params) {
		return nil, ErrNoVaultForSecretReference
	}
	targetURL, _ := PlaywrightCredentialTarget(params, func(sessionID string) (string, bool) {
		sess, serr := playwrightrunner.DefaultSessionManager().GetSession(sessionID, pctx.UserEmail, "")
		if serr != nil || sess == nil {
			return "", false
		}
		return sess.BaseURL(), true
	})
	resolve := func(val string) (string, error) { return resolvePlaywrightCredential(ctx, pctx, val, targetURL) }
	username, err := resolve(params.UsernameRef)
	if err != nil {
		return nil, err
	}
	password, err := resolve(params.PasswordRef)
	if err != nil {
		return nil, err
	}
	creds := playwrightrunner.Credentials{
		Username: username,
		Password: password,
		Secret:   password,
	}

	switch action {
	case "run":
		cleanURL, err := playwrightrunner.ValidateTargetURL(params.URL, false)
		if err != nil {
			return nil, err
		}
		return playwrightrunner.Run(ctx, playwrightrunner.RunRequest{
			URL:            cleanURL,
			Steps:          params.Steps,
			Credentials:    creds,
			InspectDOM:     params.InspectDOM,
			CaptureNetwork: params.CaptureNetwork,
			HostPolicy:     hostPolicy,
		})

	case "start_session":
		if strings.TrimSpace(pctx.UserEmail) == "" {
			return nil, errors.New("start_session is only available in interactive user conversations")
		}
		cleanURL, err := playwrightrunner.ValidateTargetURL(params.URL, false)
		if err != nil {
			return nil, err
		}
		info, err := playwrightrunner.DefaultSessionManager().StartSession(ctx, playwrightrunner.SessionStartRequest{
			OwnerEmail:  pctx.UserEmail,
			URL:         cleanURL,
			Steps:       params.Steps,
			Credentials: creds,
			InspectDOM:  params.InspectDOM,
			HostPolicy:  hostPolicy,
		})
		if err != nil {
			return nil, err
		}
		viewPath := fmt.Sprintf("/api/browser-sessions/%s/view", info.ID)
		liveURL := viewPath
		if base := strings.TrimRight(strings.TrimSpace(pctx.PublicBaseURL), "/"); base != "" {
			liveURL = base + viewPath
		}
		return map[string]any{
			"status":        "session_started",
			"session_id":    info.ID,
			"live_view_url": liveURL,
			"current_url":   info.CurrentURL,
			"title":         info.Title,
			"expires_at":    info.ExpiresAt,
			"result":        info.Result,
			"instructions":  "Share live_view_url with the user as a clickable markdown link so they can interact with the live browser (solve CAPTCHA, 2FA, or sign in), and END YOUR TURN. When they reply, call playwright_browser with action='snapshot' or action='steps' and this session_id, or pass this session_id to connector_studio create_custom_connector to save the authenticated session cookies!",
		}, nil

	case "snapshot":
		sess, err := playwrightrunner.DefaultSessionManager().GetSession(params.SessionID, pctx.UserEmail, "")
		if err != nil {
			return nil, err
		}
		if err := checkSessionEgress(egress, sess); err != nil {
			return nil, err
		}
		res, err := sess.Snapshot(ctx, params.InspectDOM, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"session_id": params.SessionID,
			"result":     res,
		}, nil

	case "steps":
		sess, err := playwrightrunner.DefaultSessionManager().GetSession(params.SessionID, pctx.UserEmail, "")
		if err != nil {
			return nil, err
		}
		if err := checkSessionEgress(egress, sess); err != nil {
			return nil, err
		}
		if creds.Username != "" || creds.Password != "" || creds.Secret != "" {
			sess.UpdateCredentials(creds)
		}
		res, err := sess.RunSteps(ctx, params.Steps, params.InspectDOM, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"session_id": params.SessionID,
			"result":     res,
		}, nil

	case "close_session":
		if err := playwrightrunner.DefaultSessionManager().CloseSession(params.SessionID, pctx.UserEmail, ""); err != nil {
			return nil, err
		}
		return map[string]any{
			"status":     "closed",
			"session_id": params.SessionID,
		}, nil

	default:
		return nil, fmt.Errorf("unsupported playwright_browser action %q (expected 'run', 'start_session', 'snapshot', 'steps', or 'close_session')", params.Action)
	}
}

// ErrRedactionMarkerArgument refuses a browser or connector call that carries
// the redactor's placeholder: a value the model copied out of an earlier,
// redacted call, which would be typed or sent as "[REDACTED]".
var ErrRedactionMarkerArgument = errors.New(redact.MarkerArgumentRefusal)

// ErrNoVaultForSecretReference refuses a "$secret:" reference when there is no
// interactive chat vault to resolve it (for example in a scheduled run).
var ErrNoVaultForSecretReference = errors.New("a $secret reference can only be resolved in an interactive chat, where the user submitted the credential")

// ArgsCarryRedactionMarker reports whether any string or map key in params
// (any tool's parameter struct) carries a redaction marker.
func ArgsCarryRedactionMarker(params any) bool {
	b, err := json.Marshal(params)
	if err != nil {
		return false
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	return redact.ContainsMarker(v)
}

// PlaywrightCredentialTarget is the URL playwright_browser resolves its
// username_ref and password_ref for: the call's url, else the first goto
// step's. On a live session (action "steps", or a call without a url) it is
// the origin the session started on, the only origin the worker will use
// them on, never params.URL: otherwise a secret confirmed for one site could
// be bound to a session started on another. sessionOrigin returns that
// session's start URL, or false when the session is gone; usesSession
// reports that it was asked. The executor and the approval stager both read
// the target from here.
func PlaywrightCredentialTarget(params PlaywrightBrowserParams, sessionOrigin func(sessionID string) (string, bool)) (targetURL string, usesSession bool) {
	action := NormalizePlaywrightBrowserAction(params.Action)
	targetURL = strings.TrimSpace(params.URL)
	if (targetURL == "" || action == "steps") && strings.TrimSpace(params.SessionID) != "" {
		usesSession = true
		if origin, ok := sessionOrigin(params.SessionID); ok {
			targetURL = origin
		}
	}
	for _, st := range params.Steps {
		if targetURL == "" && strings.EqualFold(strings.TrimSpace(st.Action), "goto") {
			targetURL = strings.TrimSpace(st.Value)
		}
	}
	return targetURL, usesSession
}

// ArgsCarryVaultReference reports whether any string or map key in params
// (any tool's parameter struct) carries a "$secret:" vault reference.
func ArgsCarryVaultReference(params any) bool {
	b, err := json.Marshal(params)
	if err != nil {
		return false
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	return redact.ContainsVaultReference(v)
}

// resolvePlaywrightCredential turns a username_ref/password_ref into the value
// to type: a vaulted "$secret:" reference through the chat's vault, which also
// checks the target host; a plain value as given. Without a vault (a
// scheduled run) a reference is refused rather than typed as written.
func resolvePlaywrightCredential(ctx context.Context, pctx PlaywrightBrowserContext, val, targetURL string) (string, error) {
	val = strings.TrimSpace(val)
	if val == "" {
		return "", nil
	}
	if pctx.ResolveSecret == nil {
		if strings.HasPrefix(val, "$secret:") {
			return "", ErrNoVaultForSecretReference
		}
		return val, nil
	}
	resolved, err := pctx.ResolveSecret(ctx, val, targetURL)
	if err != nil {
		return "", err
	}
	if resolved != "" {
		return resolved, nil
	}
	return val, nil
}
