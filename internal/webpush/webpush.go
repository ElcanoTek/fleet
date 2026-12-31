// Package webpush is fleet's host-side browser Web Push sender (#292). It
// delivers small, LOW-DETAIL notifications ("task complete", "approval
// needed", "waiting for your answer") to the browsers a user opted in from,
// even when the fleet tab is backgrounded or closed, via the Web Push
// protocol (RFC 8030/8291/8292, implemented on the standard library in
// protocol.go).
//
// Security posture (matches the project invariants):
//
//   - Payloads are deliberately low-detail BY DESIGN: a title, a short body,
//     and a deep-link URL. No raw model output, no tool arguments, no PII
//     beyond the task's truncated display name, and never a credential —
//     the payload transits a third-party push relay (encrypted end-to-end to
//     the browser under RFC 8291, but the discipline holds regardless).
//   - The VAPID private key is host-side configuration (the operator's
//     env-file). It is never logged, never shipped into the sandbox, and
//     never sent to a client; only VAPID-signed JWTs derived from it reach
//     the push relay. The PUBLIC key is non-secret and is served to browsers
//     via GET /push/vapid-public-key.
//   - Subscriptions are per-user rows in the chat store; the HTTP layer
//     scopes every subscribe/unsubscribe by the authenticated email.
//   - The endpoint fleet POSTs to is BROWSER-supplied: any signed-in member
//     can store one, so it is not trusted as an address. ValidateEndpoint
//     admits only an https URL on the push service of a major browser, on
//     subscribe and renew and again before every send, so a member cannot
//     point the host's requests at a loopback, metadata, or internal address.
//     Fixing the HOST (not just refusing internal IPs) is what keeps the
//     sender on an ordinary client: the operator's HTTPS_PROXY still applies,
//     and a hostname cannot resolve somewhere fleet did not choose.
//
// Default OFF: with any of FLEET_VAPID_PUBLIC_KEY / FLEET_VAPID_PRIVATE_KEY /
// FLEET_VAPID_CONTACT unset, New returns nil and every Service method is a
// nil-safe no-op, so a deployment that never ran `fleet generate-vapid-keys`
// behaves exactly as before.
package webpush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/notify"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Compile-time proof the concrete chat store satisfies the sender's seam, and
// that the Service is a valid notify push backend.
var (
	_ SubscriptionStore = (*store.Store)(nil)
	_ notify.PushSender = (*Service)(nil)
)

// sendTimeout bounds one HTTP round-trip to a push relay. Push delivery is
// best-effort and always fired off the hot path, so a short bound beats a
// hung goroutine.
const sendTimeout = 10 * time.Second

// pushServiceHosts and pushServiceDomains are where fleet sends: the push
// service each major browser subscribes with. A host matches a pushServiceHosts
// entry exactly, or is a subdomain of a pushServiceDomains entry.
//
//   - fcm.googleapis.com: Firebase Cloud Messaging, for Chrome Stable and the
//     Chromium-based browsers that use Google's service. Exact: other
//     googleapis.com hosts serve unrelated APIs and user content.
//   - jmt17.google.com: the same service's staging host, which Chromium hands
//     out on every channel but Stable (Chrome Beta, Dev and Canary, and a
//     Chromium build that reports no channel): see GetGcmEndpointForChannel
//     in Chromium's components/push_messaging. Exact, like FCM's. (Behind a
//     Chromium feature flag those channels use fcm.googleapis.com/preprod/wp/
//     instead, which the first entry covers.)
//   - push.services.mozilla.com: Mozilla autopush, for Firefox
//     (updates.push.services.mozilla.com).
//   - push.apple.com: Apple's service, for Safari; Apple documents
//     *.push.apple.com as the hosts to allow.
//   - notify.windows.com: the Windows Push Notification Services, for Edge on
//     the desktop (wns2-*.notify.windows.com); Microsoft documents
//     notify.windows.com as the only domain to send to.
//
// A browser on any other push service (a self-hosted autopush, say) cannot turn
// notifications on; docs/PUSH-NOTIFICATIONS.md says so.
var (
	pushServiceHosts   = []string{"fcm.googleapis.com", "jmt17.google.com"}
	pushServiceDomains = []string{"push.services.mozilla.com", "push.apple.com", "notify.windows.com"}
)

// payloadTTLSeconds is how long the relay may hold an undelivered
// notification for an offline browser (the issue's suggested 1h).
const payloadTTLSeconds = 3600

// Config is the host-side Web Push configuration, sourced from the operator's
// env-file via Load (all names admitted by the config allowlist).
type Config struct {
	// VAPIDPublicKey / VAPIDPrivateKey are the base64url P-256 pair from
	// `fleet generate-vapid-keys`. The private key is a SECRET — never logged.
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	// Contact is the RFC 8292 subject (mailto: or https: URL) push relays may
	// use to reach the operator about misbehaving senders. A bare address is
	// taken as a mailto: one (see vapidSubscriber); New warns about a contact
	// that cannot be either (see contactProblem).
	Contact string
	// OnTaskComplete gates the runner-side task lifecycle pushes (terminal
	// success/failure + paused-awaiting-input/progress). Default ON when the
	// keys are configured; FLEET_PUSH_ON_TASK_COMPLETE=false turns it off.
	OnTaskComplete bool
	// OnApprovalRequest gates the chat-side "approval needed" push. Default ON
	// when the keys are configured; FLEET_PUSH_ON_APPROVAL_REQUEST=false turns
	// it off.
	OnApprovalRequest bool
	// PublicURLBase (FLEET_PUBLIC_URL, shared with notify) builds the deep
	// links the notification click opens. Empty = the service worker falls
	// back to the app origin the subscription was created on.
	PublicURLBase string
}

// Enabled reports whether the three VAPID vars are all set. Default OFF.
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.VAPIDPublicKey) != "" &&
		strings.TrimSpace(c.VAPIDPrivateKey) != "" &&
		strings.TrimSpace(c.Contact) != ""
}

// Load builds a Config from the host process environment. With none of the
// FLEET_VAPID_* vars set the returned Config is disabled and Web Push is OFF —
// the default, behavior-unchanged posture. The trigger flags default ON so
// configuring the keys is the single opt-in step.
func Load() Config {
	return Config{
		VAPIDPublicKey:    strings.TrimSpace(envreg.Get("FLEET_VAPID_PUBLIC_KEY")),
		VAPIDPrivateKey:   envreg.Get("FLEET_VAPID_PRIVATE_KEY"),
		Contact:           strings.TrimSpace(envreg.Get("FLEET_VAPID_CONTACT")),
		OnTaskComplete:    envBoolDefaultTrue("FLEET_PUSH_ON_TASK_COMPLETE"),
		OnApprovalRequest: envBoolDefaultTrue("FLEET_PUSH_ON_APPROVAL_REQUEST"),
		PublicURLBase:     strings.TrimRight(strings.TrimSpace(envreg.Get("FLEET_PUBLIC_URL")), "/"),
	}
}

// envBoolDefaultTrue parses a boolean env var that defaults to TRUE when
// unset or unparseable — the trigger flags are opt-out, not opt-in.
func envBoolDefaultTrue(key string) bool {
	v := strings.TrimSpace(envreg.Get(key))
	if v == "" {
		return true
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return true
	}
	return b
}

// SubscriptionStore is the narrow persistence seam the sender needs: the
// concrete *store.Store satisfies it, and tests inject an in-memory fake.
// (Subscribe/unsubscribe writes go through the HTTP layer's own store
// interface, not this one.)
type SubscriptionStore interface {
	ListPushSubscriptions(ctx context.Context, userEmail string) ([]store.PushSubscription, error)
	// DeletePushSubscription retires an endpoint the relay reported gone
	// (404/410) — endpoint-keyed, not user-scoped, because the relay's
	// response is authoritative for that endpoint regardless of owner.
	DeletePushSubscription(ctx context.Context, endpoint string) error
}

// Service sends Web Push notifications for one deployment. Safe for
// concurrent use (immutable config + a stdlib HTTP client); every method is
// nil-safe so callers can hold a nil *Service when the feature is off.
type Service struct {
	cfg   Config
	store SubscriptionStore
	// client is the HTTP seam every send goes through, overridable in tests so
	// no real relay is contacted. Defaults to newClient's.
	client HTTPClient
	// logger is the package logger seam, overridable in tests; nil logs
	// through the process default logger. It must never be handed an
	// endpoint or a key: only a host, a status and a reason reach it.
	logger *slog.Logger
}

// New builds a Service, or returns nil (feature off, all methods no-op) when
// cfg is not fully configured. st must be non-nil when cfg is enabled.
//
// A contact that cannot work (contactProblem) is logged once, when the
// Service is built (by New or NewWithHTTPClient), as a WARNING, and push is
// still enabled. The push services differ in what they accept: FCM took the
// "mailto:mailto:…" claim Apple's refused (see vapidSubscriber), and Mozilla's
// autopush today only counts a malformed one in its metrics. Refusing to start
// push could take notifications away from browsers that get them today.
func New(cfg Config, st SubscriptionStore) *Service {
	return NewWithHTTPClient(cfg, st, nil)
}

// NewWithHTTPClient is New with the HTTP client supplied by the caller. It is a
// test seam: a fake push service, so a package outside this one can run a real
// send (VAPID signing, payload encryption) with no network. ValidateEndpoint
// still gates every send, but the redirect policy is the caller's client's, so
// production code uses New. A nil client gets New's.
func NewWithHTTPClient(cfg Config, st SubscriptionStore, client HTTPClient) *Service {
	return newService(cfg, st, client, nil)
}

// newService is NewWithHTTPClient with the logger injected too, so the startup
// warning goes through the same seam the sends log through and is testable
// there.
func newService(cfg Config, st SubscriptionStore, client HTTPClient, logger *slog.Logger) *Service {
	if !cfg.Enabled() {
		return nil
	}
	if client == nil {
		client = newClient()
	}
	s := &Service{
		cfg:    cfg,
		store:  st,
		client: client,
		logger: logger,
	}
	if problem := contactProblem(cfg.Contact); problem != "" {
		// Only the problem is logged, never the value: an env-file whose lines
		// slipped can put the private key here.
		s.log(context.Background()).Warn(`webpush: WARNING FLEET_VAPID_CONTACT is not a usable contact. Every push is signed with it (the VAPID "sub" claim), and a push service may refuse every notification over it: Apple's, which delivers to Safari, answers 403 with reason BadJwtToken. Set it to a mailto: address such as mailto:you@example.com, or an https: URL with a host such as https://example.com/contact, and restart fleet`, "problem", problem)
	}
	return s
}

// newClient is the sender's HTTP client. Its transport is the default one, so
// the operator's HTTPS_PROXY applies: ValidateEndpoint fixes the host to a
// push service, so there is no internal address for a dial-time guard to
// refuse. A push service answers a send itself (201) and has no reason to
// redirect one, so a redirect is never followed: every request stays on the
// host ValidateEndpoint checked, whatever some path on that host answers.
func newClient() *http.Client {
	return &http.Client{
		Timeout: sendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ValidateEndpoint reports whether fleet may store and send to a
// browser-supplied push endpoint: an https URL with no port and no user info,
// whose host is a push service in pushServiceHosts or pushServiceDomains. The
// error names the host and the rule that failed, for the operator's log; the
// browser is told only that its push service is not supported.
//
// The host must be a plain ASCII DNS name (see isPlainHostname) before it is
// matched. net/http maps a non-ASCII host through IDNA to a punycode name,
// while strings.ToLower folds some letters to ASCII ("İ" to "i"), so a Unicode
// lookalike of a listed host would match here and dial a domain anyone can
// register. A push service never issues one. A port is refused too: browsers
// never send one, and the VAPID audience is signed from the host as
// written, so an explicit ":443" would make a row the push service refuses.
func ValidateEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return errors.New("the endpoint is not a valid URL")
	}
	var why string
	switch {
	case u.Scheme != "https":
		why = "is not an https URL"
	case u.User != nil:
		why = "carries user info"
	case u.Host == "":
		why = "has no host"
	case u.Port() != "" || strings.HasSuffix(u.Host, ":"):
		why = "names a port"
	case !isPlainHostname(u.Host):
		why = "has a host that is not a plain ASCII DNS name"
	case !isPushServiceHost(strings.ToLower(u.Host)):
		why = "is not on a push service fleet sends to"
	default:
		return nil
	}
	host := u.Host
	if len(host) > maxHostLen {
		// The host is the member's to choose and goes into the operator's log.
		host = host[:maxHostLen] + "…"
	}
	return fmt.Errorf("the endpoint on %q %s", host, why)
}

// maxHostLen is the longest DNS name (RFC 1035), and maxLabelLen its longest
// label.
const (
	maxHostLen  = 253
	maxLabelLen = 63
)

// isPlainHostname reports whether host is a DNS name in plain ASCII: labels of
// 1 to 63 letters, digits and hyphens, joined by dots, at most 253 bytes in
// all. So no port, no IP-literal brackets, no zone, no empty label, nothing
// that net/http would rewrite before it dials.
func isPlainHostname(host string) bool {
	if host == "" || len(host) > maxHostLen {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > maxLabelLen {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

// isPushServiceHost reports whether a lowercased host is a push service (see
// pushServiceHosts; isPlainHostname has already held it to ASCII). A domain
// entry matches only a whole-label subdomain, so neither "xpush.apple.com"
// nor "push.apple.com.example" passes.
func isPushServiceHost(host string) bool {
	for _, h := range pushServiceHosts {
		if host == h {
			return true
		}
	}
	for _, d := range pushServiceDomains {
		if len(host) > len(d)+1 && strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// Enabled reports whether the service is configured and usable.
func (s *Service) Enabled() bool { return s != nil && s.cfg.Enabled() }

// PublicKey returns the non-secret VAPID public key browsers subscribe with
// ("" when disabled). Served by GET /push/vapid-public-key so the client
// never needs it baked in at build time.
func (s *Service) PublicKey() string {
	if s == nil {
		return ""
	}
	return s.cfg.VAPIDPublicKey
}

// pushPayload is the encrypted notification body the service worker
// (web/public/sw.js) decodes: title + short body + the URL a click opens.
// Deliberately nothing else — see the package comment.
type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url,omitempty"`
}

// sendToUser delivers a low-detail notification to EVERY subscription the
// user holds (each browser they opted in from). Per-subscription failures are
// logged and do not stop the fan-out; an endpoint the relay reports expired
// (404/410) is deleted so dead browsers age out. Returns the first hard error
// (store read, or a marshal failure) — send failures are best-effort.
// nil-safe no-op when the service is disabled.
func (s *Service) sendToUser(ctx context.Context, userEmail, title, body, deepLink string, urgency Urgency) error {
	if !s.Enabled() || strings.TrimSpace(userEmail) == "" {
		return nil
	}
	subs, err := s.store.ListPushSubscriptions(ctx, userEmail)
	if err != nil {
		return fmt.Errorf("list push subscriptions: %w", err)
	}
	if len(subs) == 0 {
		return nil
	}
	payload, err := json.Marshal(pushPayload{Title: title, Body: body, URL: deepLink})
	if err != nil {
		return fmt.Errorf("marshal push payload: %w", err)
	}
	for _, sub := range subs {
		s.sendOne(ctx, payload, sub, urgency)
	}
	return nil
}

// sendOne pushes one payload to one subscription, retiring the row when the
// relay says the endpoint is gone. Errors are logged, never returned — one
// dead browser must not mask delivery to the user's other browsers.
func (s *Service) sendOne(ctx context.Context, payload []byte, sub store.PushSubscription, urgency Urgency) {
	// A row stored before endpoints were checked, or written straight to the
	// database, is never sent to: the subscribe-time check is not the only
	// gate. It can never be delivered, so it is retired like an endpoint the
	// relay reported gone rather than refused again on every send.
	if err := ValidateEndpoint(sub.Endpoint); err != nil {
		s.log(ctx).Warn("webpush: retiring a subscription", "user", sub.UserEmail, "err", err)
		if err := s.store.DeletePushSubscription(ctx, sub.Endpoint); err != nil {
			s.log(ctx).Error("webpush: delete refused subscription failed", "err", err)
		}
		return
	}
	resp, err := send(ctx, s.client, pushMessage{
		Endpoint:        sub.Endpoint,
		Auth:            sub.KeysAuth,
		P256dh:          sub.KeysP256dh,
		Payload:         payload,
		TTL:             payloadTTLSeconds,
		Urgency:         urgency,
		VAPIDPublicKey:  s.cfg.VAPIDPublicKey,
		VAPIDPrivateKey: s.cfg.VAPIDPrivateKey,
		Subscriber:      vapidSubscriber(s.cfg.Contact),
	})
	if err != nil {
		// A transport error is a *url.Error whose text quotes the whole
		// endpoint, a capability URL. Log only its cause, next to the host.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		s.log(ctx).Warn("webpush: send failed", "relay", endpointHost(sub.Endpoint), "err", err)
		return
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// The browser unsubscribed or the endpoint expired — the relay's answer
		// is authoritative, so retire the row. Best-effort: on failure the next
		// send retries the delete.
		if err := s.store.DeletePushSubscription(ctx, sub.Endpoint); err != nil {
			s.log(ctx).Error("webpush: delete expired subscription failed", "err", err)
		}
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		// The relay refused this server's VAPID authentication (RFC 8292 §4.2
		// leaves which of the two codes to the push service). After the
		// operator rotates FLEET_VAPID_* that is almost always a subscription
		// made with an earlier key — FCM answers 403 for it, other services
		// may answer 401 — so the row is kept, not deleted: the browser renews
		// it (POST /push/renew) the next time it loads fleet. Every send still
		// refused after browsers have reopened fleet points at the
		// configuration instead, so the line names both.
		s.log(ctx).Warn("webpush: relay refused this server's VAPID authentication. A subscription made with an earlier key is the usual cause after a key rotation, and the browser renews it the next time it opens fleet; if this persists, check that FLEET_VAPID_PUBLIC_KEY and FLEET_VAPID_PRIVATE_KEY are one pair, FLEET_VAPID_CONTACT is a mailto: or https: address, and the host clock is right", relayAttrs(sub.Endpoint, resp)...)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		s.log(ctx).Warn("webpush: relay refused the send", relayAttrs(sub.Endpoint, resp)...)
	}
}

// vapidSubscriber is the contact in the form the VAPID signer expects. The
// signer (vapidAuthorization, kept from webpush-go) writes the token's "sub"
// claim itself: it keeps a contact that starts with "https:" (lower case only)
// and puts "mailto:" in front of anything else.
// FLEET_VAPID_CONTACT is documented (and printed by `fleet generate-vapid-keys`)
// as a whole "mailto:" URI, so passing it through made the claim
// "mailto:mailto:…". FCM accepts that; Apple's push service refuses every such
// send (403, "BadJwtToken"), so Safari never got a notification. So a leading
// "mailto:" is dropped and an "https:" scheme is lowercased, in any case: the
// claim then carries exactly one scheme for a mailto: address, a bare address
// or an https: URL.
func vapidSubscriber(contact string) string {
	c := strings.TrimSpace(contact)
	switch {
	case hasPrefixFold(c, schemeMailto):
		return strings.TrimSpace(c[len(schemeMailto):])
	case hasPrefixFold(c, schemeHTTPS):
		return schemeHTTPS + c[len(schemeHTTPS):]
	}
	return c
}

// The two contact schemes RFC 8292 names for the VAPID "sub" claim.
const schemeMailto, schemeHTTPS = "mailto:", "https:"

// hasPrefixFold reports whether s starts with prefix in any case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// contactProblem says what makes FLEET_VAPID_CONTACT unusable, worded to
// follow "it" in New's startup warning, or "" when it is usable. It reads the
// contact as vapidSubscriber does (trimmed, either scheme in any case, a bare
// value taken as an address), so it judges what is sent. RFC 8292 asks for a
// mailto: or an https: URI, and Apple's push service refuses a token whose
// contact it does not accept (403 BadJwtToken).
//
// Only what cannot be a mailto: address or an https: URL counts: no address,
// no "@" or nothing on one side of it, another scheme (http:, say), a space or
// angle brackets (a URI cannot hold them unencoded, and Apple's has refused
// "mailto: <address>"), or an https: URL with no host. Everything else passes —
// plus-addressing, subdomains, internationalized domains, a ?subject= on the
// mailto: — because a warning on a contact that works teaches operators to
// ignore it. Whether a push service accepts the domain is not checked.
func contactProblem(contact string) string {
	c := strings.TrimSpace(contact)
	switch {
	case c == "":
		return "is empty"
	case hasPrefixFold(c, schemeHTTPS):
		rest := c[len(schemeHTTPS):]
		if hasSpaceOrAngle(rest) {
			return "contains a space or angle brackets"
		}
		u, err := url.Parse(schemeHTTPS + rest)
		if err != nil {
			return "is not a valid https: URL"
		}
		if u.Hostname() == "" {
			return "is an https: URL with no host"
		}
		return ""
	case hasPrefixFold(c, schemeMailto):
		addr := strings.TrimSpace(c[len(schemeMailto):])
		if addr == "" {
			return `has no address after "mailto:"`
		}
		if scheme, ok := uriScheme(addr); ok {
			return fmt.Sprintf(`has %s after "mailto:" where the address belongs`, schemeName(scheme))
		}
		return addressProblem(addr)
	}
	if scheme, ok := uriScheme(c); ok {
		return fmt.Sprintf(`starts with %s rather than "mailto:" or "https:"`, schemeName(scheme))
	}
	return addressProblem(c)
}

// addressProblem is contactProblem for the e-mail address of a mailto: or
// bare contact. Deliberately shallow; see contactProblem.
func addressProblem(addr string) string {
	if hasSpaceOrAngle(addr) {
		return "contains a space or angle brackets"
	}
	at := strings.LastIndexByte(addr, '@')
	switch {
	case at < 0:
		return `has no "@", so it is not an e-mail address`
	case at == 0:
		return `has nothing before the "@"`
	case at == len(addr)-1:
		return `has nothing after the "@"`
	}
	return ""
}

func hasSpaceOrAngle(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '<' || r == '>' })
}

// uriScheme returns the "scheme:" s starts with, lowercased, if it starts with
// one (RFC 3986: a letter, then letters, digits, "+", "-" or "."). A valid
// e-mail address never does: a ":" in one comes after its "@" or inside a
// quoted local part, and neither "@" nor a quote is a scheme character. What it
// returns is still the value's own text, so it is logged only through
// schemeName.
func uriScheme(s string) (string, bool) {
	i := strings.IndexByte(s, ':')
	if i < 1 {
		return "", false
	}
	for j, r := range s[:i] {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		other := r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'
		if !letter && (j == 0 || !other) {
			return "", false
		}
	}
	return strings.ToLower(s[:i+1]), true
}

// namedSchemes are the schemes the startup warning names. Anything before a
// ":" looks like a scheme to uriScheme, including a token or key pasted in by
// mistake ("AKIA…:secret"), so only these well-known ones are quoted.
var namedSchemes = map[string]bool{
	"http:": true, "https:": true, "mailto:": true, "ftp:": true, "ftps:": true,
	"tel:": true, "sms:": true, "file:": true, "ws:": true, "wss:": true, "urn:": true,
}

// schemeName is how contactProblem names a scheme uriScheme found: quoted when
// it is a well-known one, otherwise without its text.
func schemeName(scheme string) string {
	if namedSchemes[scheme] {
		return fmt.Sprintf("%q", scheme)
	}
	return "a scheme"
}

// maxReasonBytes bounds how much of a refusal's body relayReason reads, and
// maxReasonLen how much of the reason reaches the log line.
const (
	maxReasonBytes = 4096
	maxReasonLen   = 100
)

// relayReason is the push service's stated reason for a refusal, bounded for
// the log line (` (reason "BadJwtToken")`), or "" when it gives none. Apple's
// push service answers a refusal with a JSON object whose "reason" names the
// cause; only that field is read, never the rest of the body, which is the
// push service's to word and could quote the request.
func relayReason(body io.Reader) string {
	var parsed struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxReasonBytes)).Decode(&parsed); err != nil {
		return ""
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		return ""
	}
	if len(reason) > maxReasonLen {
		// Cut on a character boundary: ToValidUTF8 drops a rune split by
		// the cut instead of leaving a stray byte for %q to print as \xNN.
		reason = strings.ToValidUTF8(reason[:maxReasonLen], "")
	}
	return reason
}

// relayAttrs are a refusal's log attributes: the relay host, the status and,
// when the push service states one, its bounded reason.
func relayAttrs(endpoint string, resp *http.Response) []any {
	attrs := []any{"relay", endpointHost(endpoint), "status", resp.StatusCode}
	if reason := relayReason(resp.Body); reason != "" {
		attrs = append(attrs, "reason", reason)
	}
	return attrs
}

// log is the service's logger: the test seam when set, else the context
// logger, so a push sent for a task run or a turn carries its task, run and
// turn correlation.
func (s *Service) log(ctx context.Context) *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return logging.From(ctx)
}

// endpointHost reduces a subscription endpoint to its host for log lines: the
// full endpoint is a capability URL (anyone holding it can send to that
// browser), so it never goes to the log whole.
func endpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host // host[:port]; never the user info, path or query
	}
	return "(unparseable endpoint)"
}

// SendEvent adapts a notify.Event into a task-lifecycle push, making the
// Service a notify.PushSender backend (Brad's #292 routing: Web Push is one
// notify channel, not a parallel path). The Event is already secret-free by
// construction; the push renders even LESS of it — title + deep link only,
// so the free-text Message (which may carry model output) stays out of the
// payload. Skipped when FLEET_PUSH_ON_TASK_COMPLETE is off or the event has
// no Audience (no owner email to route to).
func (s *Service) SendEvent(ctx context.Context, ev notify.Event) error {
	if !s.Enabled() || !s.cfg.OnTaskComplete {
		return nil
	}
	title, ok := eventTitle(ev)
	if !ok {
		return nil
	}
	return s.sendToUser(ctx, ev.Audience, title, "", ev.LogURL, UrgencyNormal)
}

// eventTitle renders the notification title for a task-lifecycle event, or
// ok=false for a status the push channel doesn't cover. Pure, so the exact
// text contract is unit-testable.
func eventTitle(ev notify.Event) (title string, ok bool) {
	switch ev.Status {
	case notify.StatusSuccess:
		return fmt.Sprintf("✓ Task complete: %s (%s)", ev.Name, formatDuration(ev.DurationSeconds)), true
	case notify.StatusFailure:
		return fmt.Sprintf("✗ Task failed: %s (%s)", ev.Name, formatDuration(ev.DurationSeconds)), true
	case notify.StatusBlocked:
		// The run finished but recorded a blocked outcome: what it maintains
		// did not change. The recorded reason is a Message, so it stays off
		// the lock screen like every other Message; the click opens the task,
		// whose summary shows it.
		return fmt.Sprintf("⚠ Blocked: %s (%s)", ev.Name, formatDuration(ev.DurationSeconds)), true
	case notify.StatusProgress:
		switch ev.Kind {
		case notify.KindBudgetAlert:
			// A soft budget threshold crossed: a heads-up, nothing waits on an
			// answer. Name already reads "Budget alert: <scope> <principal>
			// (<window> window)".
			return "⚠ " + ev.Name, true
		case notify.KindBudgetLimit:
			// Name reads "Budget limit reached: <scope> <principal> (<window>
			// window)". The leading sign is the one every pause carries.
			return "⏸ " + ev.Name, true
		case notify.KindProgressNote:
			// The agent's mid-run notify tool, which ADR-0111 removed, so this
			// branch is unreachable: the run carried on. The note itself
			// stayed off the lock screen, like every Message. "✎" sits
			// beside ✓ and ✗ in Dingbats and stays a symbol in text fonts,
			// where "ℹ" falls back to a plain "i".
			return "✎ Progress note: " + ev.Name, true
		}
		// #510 ask-pause: the task wants the human. Unreachable since
		// ADR-0111 removed `ask` (nothing parks a task for a question).
		return "⏸ Waiting for your answer: " + ev.Name, true
	default:
		return "", false
	}
}

// A chat push names the chat in its title and says in its body what is waiting
// or finished there, because a person with several chats running first needs to
// know which one to open. chatTitle is "" when the chat has no name to show
// (docs/PUSH-NOTIFICATIONS.md); the label then follows the prefix, alone. The
// title is always one of the fixed prefixes sw.js translates, then the name:
// "Approval needed: <chat>" keeps its order in every language, where
// "Approval needed in <chat>" would not.
func chatPushText(prefix, chatTitle, label string) (title, body string) {
	if chatTitle == "" {
		return prefix + label, ""
	}
	return prefix + chatTitle, label
}

// NotifyApprovalRequired sends the chat-side "approval needed" push to the
// person the card waits for — high urgency, since a staged approval blocks the
// turn until a human acts (#292). label is the action in plain words; the
// staged arguments never enter the payload. A click opens the conversation,
// where the pending card re-hydrates. Skipped when
// FLEET_PUSH_ON_APPROVAL_REQUEST is off. nil-safe no-op when disabled.
func (s *Service) NotifyApprovalRequired(ctx context.Context, userEmail, conversationID, chatTitle, label string) error {
	if !s.Enabled() || !s.cfg.OnApprovalRequest {
		return nil
	}
	title, body := chatPushText("⚠ Approval needed: ", chatTitle, label)
	return s.sendToUser(ctx, userEmail, title, body, s.ConversationLink(conversationID), UrgencyHigh)
}

// NotifyApprovalFinished tells the person that an approved call they may have
// walked away from has finished (docs/APPROVAL-PROGRESS.md). label is the
// action in plain words; the call's arguments and result never enter the
// payload. Normal urgency: nothing is blocked on the person. Shares the
// FLEET_PUSH_ON_APPROVAL_REQUEST gate with the other approval pushes.
func (s *Service) NotifyApprovalFinished(ctx context.Context, userEmail, conversationID, chatTitle, label string, failed, unknown bool) error {
	if !s.Enabled() || !s.cfg.OnApprovalRequest {
		return nil
	}
	title, body := chatPushText(approvalFinishedPrefix(failed, unknown), chatTitle, label)
	return s.sendToUser(ctx, userEmail, title, body, s.ConversationLink(conversationID), UrgencyNormal)
}

// NotifyResumeSkipped tells the conversation owner that fleet did not carry
// on by itself after their approvals (the hourly cap, or a full queue), so the
// task waits for them (docs/RESUME-AFTER-APPROVAL.md). High urgency: nothing
// happens until they reply. Same gate as the other approval pushes. Without a
// chat name the title is the whole sentence, which sw.js translates as one.
func (s *Service) NotifyResumeSkipped(ctx context.Context, userEmail, conversationID, chatTitle string) error {
	if !s.Enabled() || !s.cfg.OnApprovalRequest {
		return nil
	}
	title, body := "⏸ Waiting for you: the chat did not continue on its own", ""
	if chatTitle != "" {
		title, body = "⏸ Waiting for you: "+chatTitle, "The chat did not continue on its own."
	}
	return s.sendToUser(ctx, userEmail, title, body, s.ConversationLink(conversationID), UrgencyHigh)
}

// replyAlertsNewUntil ends the introduction: until then a "reply finished"
// notification also says where to turn it off, because people who had turned
// notifications on for something else start getting it.
var replyAlertsNewUntil = time.Date(2027, time.March, 1, 0, 0, 0, 0, time.UTC)

// NotifyReplyFinished tells someone that a long reply they went away from is
// there (docs/PUSH-NOTIFICATIONS.md): the chat's name and no word of the reply.
// Normal urgency: nothing is blocked. The person's own mute is the caller's to
// apply. Without a chat name the title is a whole sentence, which sw.js
// translates as one.
func (s *Service) NotifyReplyFinished(ctx context.Context, userEmail, conversationID, chatTitle string) error {
	if !s.Enabled() {
		return nil
	}
	title, body := replyFinishedText(chatTitle, time.Now())
	return s.sendToUser(ctx, userEmail, title, body, s.ConversationLink(conversationID), UrgencyNormal)
}

func replyFinishedText(chatTitle string, now time.Time) (title, body string) {
	title = "✓ Reply finished: " + chatTitle
	if chatTitle == "" {
		title = "✓ A reply you asked for has finished"
	}
	if now.Before(replyAlertsNewUntil) {
		body = "New: long replies now tell you when they finish. You can turn this off in Settings."
	}
	return title, body
}

// NotifyPatrolAlert tells a patrol's or timer's person that its runs are going
// wrong (docs/PATROL-ALERTS.md). label is its title; reason is one of fleet's
// own short sentences, never text from a provider or a connector. High
// urgency: nobody is watching a scheduled run. The person's own mute is the
// caller's to apply.
func (s *Service) NotifyPatrolAlert(ctx context.Context, userEmail, conversationID string, kind models.PatrolAlertKind, timer bool, label, reason string) error {
	if !s.Enabled() {
		return nil
	}
	return s.sendToUser(ctx, userEmail, PatrolAlertTitle(kind, timer, label), reason, s.ConversationLink(conversationID), UrgencyHigh)
}

// PatrolAlertTitle is that alert's title. The service worker translates the
// part before the label (web/public/sw.js).
func PatrolAlertTitle(kind models.PatrolAlertKind, timer bool, label string) string {
	switch {
	case kind == models.PatrolAlertPaused:
		return "⏸ Patrol paused after repeated failures: " + label
	case kind == models.PatrolAlertProblem && timer:
		return "⚠ Timer needs attention: " + label
	case kind == models.PatrolAlertProblem:
		return "⚠ Patrol needs attention: " + label
	case timer:
		return "✗ Timer failed: " + label
	default:
		return "✗ Patrol failed: " + label
	}
}

// approvalFinishedPrefix is the finished-call push's outcome. Pure, so the
// exact text contract (sw.js translates it) is unit-testable.
func approvalFinishedPrefix(failed, unknown bool) string {
	if unknown {
		return "⚠ May have been applied, please check: "
	}
	if failed {
		return "✗ Not applied: "
	}
	return "✓ Done: "
}

// ConversationLink is the deep link a chat notification opens: the chat page
// with ?c=<conversation id>, which opens that conversation on load. Relative
// to the app origin when FLEET_PUBLIC_URL is unset (the service worker
// resolves it against the origin the subscription was created on); the app
// root when there is no conversation.
func (s *Service) ConversationLink(conversationID string) string {
	if s == nil {
		return ""
	}
	if conversationID == "" {
		return s.cfg.PublicURLBase
	}
	return s.cfg.PublicURLBase + "/chat?c=" + url.QueryEscape(conversationID)
}

// ApprovalPushEnabled reports whether the approval trigger would fire —
// consulted before spawning the fire-and-forget goroutine so a disabled
// deployment pays nothing.
func (s *Service) ApprovalPushEnabled() bool { return s.Enabled() && s.cfg.OnApprovalRequest }

// formatDuration renders whole seconds as a compact human duration ("42s",
// "12m30s", "1h2m5s") for notification titles.
func formatDuration(seconds int) string {
	return (time.Duration(seconds) * time.Second).String()
}
