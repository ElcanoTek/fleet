package ms365mcp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	maxAttachmentTickets = 4096
	ticketRandomBytes    = 32
)

// AttachmentTicket holds the single-use Graph download target and bearer token
// for an attachment download URL.
type AttachmentTicket struct {
	id          string
	Token       string
	Target      string
	Filename    string
	ContentType string
	ExpiresAt   time.Time
}

// AttachmentTicketStore manages short-lived, single-use attachment download
// tickets in memory.
type AttachmentTicketStore struct {
	mu      sync.Mutex
	tickets []AttachmentTicket
	nowFn   func() time.Time
}

// NewAttachmentTicketStore creates an in-memory single-use ticket store.
func NewAttachmentTicketStore() *AttachmentTicketStore {
	return &AttachmentTicketStore{
		nowFn: time.Now,
	}
}

func (s *AttachmentTicketStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *AttachmentTicketStore) sweepLocked(now time.Time) {
	kept := s.tickets[:0]
	for _, t := range s.tickets {
		if now.Before(t.ExpiresAt) {
			kept = append(kept, t)
		}
	}
	s.tickets = kept
}

// Issue mints a single-use ticket for a relative Microsoft Graph path (such as
// /me/messages/{id}/attachments/{id}/$value).
func (s *AttachmentTicketStore) Issue(token, target string, ttlSeconds int, filename, contentType string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", fmt.Errorf("issue requires a non-empty access token")
	}
	if !isAllowedTicketTargetPath(target) {
		return "", fmt.Errorf("issue requires a valid relative Graph attachment $value or driveItem content path")
	}
	if ttlSeconds <= 0 {
		ttlSeconds = defaultAttachmentURLTTLSeconds
	}
	ttlSeconds = min(max(ttlSeconds, minAttachmentURLTTLSeconds), maxAttachmentURLTTLSeconds)

	raw := make([]byte, ticketRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate ticket id: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(raw)

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sweepLocked(now)
	if len(s.tickets) >= maxAttachmentTickets {
		return "", fmt.Errorf("too many active attachment download tickets; please retry shortly")
	}
	s.tickets = append(s.tickets, AttachmentTicket{
		id:          id,
		Token:       token,
		Target:      target,
		Filename:    strings.TrimSpace(filename),
		ContentType: strings.TrimSpace(contentType),
		ExpiresAt:   now.Add(time.Duration(ttlSeconds) * time.Second),
	})
	return id, nil
}

// Redeem atomically looks up and consumes a single-use attachment ticket.
func (s *AttachmentTicketStore) Redeem(id string) (AttachmentTicket, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return AttachmentTicket{}, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sweepLocked(now)
	for i, t := range s.tickets {
		if t.id == id {
			s.tickets = append(s.tickets[:i], s.tickets[i+1:]...)
			return t, true
		}
	}
	return AttachmentTicket{}, false
}

var encodedTraversalOrSlashRe = regexp.MustCompile(`(?i)%2e|%2f|%5c`)

func isValidGraphTargetPath(target string) bool {
	if target == "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return false
	}
	if strings.Contains(target, "://") || strings.Contains(target, `\`) {
		return false
	}
	if strings.ContainsAny(target, "\r\n\x00") {
		return false
	}
	if encodedTraversalOrSlashRe.MatchString(target) {
		return false
	}
	pathPart := target
	if q := strings.IndexByte(pathPart, '?'); q >= 0 {
		pathPart = pathPart[:q]
	}
	for _, seg := range strings.Split(pathPart, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func isAllowedTicketTargetPath(target string) bool {
	if !isValidGraphTargetPath(target) {
		return false
	}
	pathPart := target
	if q := strings.IndexByte(pathPart, '?'); q >= 0 {
		pathPart = pathPart[:q]
	}
	return mailAttachmentValueTargetRe.MatchString(pathPart) ||
		eventAttachmentValueTargetRe.MatchString(pathPart) ||
		driveItemContentTargetRe.MatchString(pathPart)
}

func buildContentDisposition(filename string) string {
	var cleanBuilder strings.Builder
	for _, r := range filename {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			cleanBuilder.WriteByte('_')
		} else {
			cleanBuilder.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(cleanBuilder.String())
	if clean == "" {
		return "attachment"
	}
	var asciiBuilder strings.Builder
	allASCII := true
	for _, r := range clean {
		if r > 0x7e {
			allASCII = false
			asciiBuilder.WriteByte('_')
		} else {
			asciiBuilder.WriteRune(r)
		}
	}
	asciiFallback := asciiBuilder.String()
	if allASCII {
		return fmt.Sprintf(`attachment; filename="%s"`, asciiFallback)
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, encodeRFC5987(clean))
}

// encodeRFC5987 percent-encodes s as an RFC 5987 / RFC 8187 ext-value: every
// byte outside attr-char is escaped. url.PathEscape is not that encoding: it
// leaves ':' '@' '=' '&' '+' '$' bare, which are tspecials in a header token,
// so a name such as "RE: Café.eml" produced a header no parser accepts.
func encodeRFC5987(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC5987AttrChar(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func isRFC5987AttrChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("!#$&+-.^_`|~", c) >= 0
}

// attachmentCSP is the Content-Security-Policy on every /attachment
// response. /attachment is mounted on the public tree, outside the web
// gateway's decorate(), so nothing else gives it a policy: "sandbox" puts the
// document in an opaque origin with scripts disabled even if a browser does
// render it, and default-src 'none' / frame-ancestors 'none' stop it loading
// anything or being framed.
const attachmentCSP = "default-src 'none'; sandbox; frame-ancestors 'none'"

// hardenAttachmentHeaders makes an /attachment response safe to serve on the
// Fleet web origin whatever the attachment contains: the bytes come from a
// mail sender or a document author, not from Fleet. On every response it
// sets the sandboxing CSP and nosniff and downgrades a Content-Type a browser
// would execute or render as a document to application/octet-stream. On a
// download (download true) it also guarantees a Content-Type, so nothing
// sniffs one, and a Content-Disposition of type "attachment": an existing
// attachment header is kept as sent, anything else (inline, missing) is
// rebuilt as attachment with whatever filename it named. Error answers keep
// their JSON type and get no disposition. Both the handler that fetches from
// Graph and the parent's broker proxy call it, so the policy holds on either
// deployment shape.
func hardenAttachmentHeaders(h http.Header, download bool) {
	h.Set("Content-Security-Policy", attachmentCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	ct := strings.TrimSpace(h.Get("Content-Type"))
	switch {
	case ct == "" && download:
		h.Set("Content-Type", "application/octet-stream")
	case ct != "" && isActiveBrowserContentType(ct):
		h.Set("Content-Type", "application/octet-stream")
	}
	cd := h.Get("Content-Disposition")
	if cd == "" && !download {
		return
	}
	if dispositionType(cd) != "attachment" {
		h.Set("Content-Disposition", buildContentDisposition(filenameFromContentDisposition(cd)))
	}
}

// dispositionType is the lower-cased disposition type of a
// Content-Disposition value ("attachment", "inline", ...), read without
// parsing the parameters, so a header whose parameters a strict parser
// rejects still reports its type.
func dispositionType(cd string) string {
	typ, _, _ := strings.Cut(cd, ";")
	return strings.ToLower(strings.TrimSpace(typ))
}

// isActiveBrowserContentType reports whether a browser could run script from
// a response of this type, or render it as a document that can: HTML, XHTML,
// SVG and every other XML type (XSLT, RSS), XSL, and every JavaScript type. A type that
// does not parse is treated as active, since a browser may still sniff it.
func isActiveBrowserContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return true
	}
	switch mediaType {
	case "text/html", "application/xhtml+xml", "image/svg+xml",
		"text/xml", "application/xml", "text/xsl":
		return true
	}
	if strings.HasSuffix(mediaType, "+xml") || strings.HasSuffix(mediaType, "/xml") {
		return true
	}
	// Every WHATWG JavaScript MIME type essence (application/x-ecmascript,
	// text/javascript1.0 to 1.5, text/livescript, text/x-javascript, ...)
	// runs from <script src> under nosniff, where neither the disposition
	// nor this response's CSP applies; match the family, not a list.
	for _, js := range []string{"javascript", "ecmascript", "jscript", "livescript"} {
		if strings.Contains(mediaType, js) {
			return true
		}
	}
	return false
}

// filenameFromContentDisposition returns the filename an upstream
// Content-Disposition names (filename* preferred, as mime decodes it), or ""
// when it names none or does not parse. The disposition type itself
// ("inline", "attachment") is deliberately discarded.
func filenameFromContentDisposition(cd string) string {
	if strings.TrimSpace(cd) == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(cd)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(params["filename"])
}

func inferFilenameFromTarget(target string) string {
	pathPart := target
	if q := strings.IndexByte(pathPart, '?'); q >= 0 {
		pathPart = pathPart[:q]
	}
	parts := strings.Split(pathPart, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" || strings.EqualFold(seg, "$value") || strings.EqualFold(seg, "content") {
			continue
		}
		if decoded, err := url.PathUnescape(seg); err == nil && decoded != "" {
			return decoded
		}
		return seg
	}
	return ""
}

func (h *Handler) handleAttachment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	hardenAttachmentHeaders(w.Header(), false)
	ticketID := strings.TrimSpace(r.URL.Query().Get("t"))
	if ticketID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":             "invalid_ticket",
			"error_description": "Missing attachment download ticket",
		})
		return
	}
	ticket, ok := h.tickets.Redeem(ticketID)
	if !ok {
		if h.cfg.AttachmentProxy != nil {
			h.cfg.AttachmentProxy.ServeHTTP(w, r)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":             "invalid_ticket",
			"error_description": "Invalid or expired attachment download ticket",
		})
		return
	}

	upstreamURL := strings.TrimRight(h.cfg.GraphBaseURL, "/") + ticket.Target
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil) //nolint:gosec // upstreamURL is pinned to configured GraphBaseURL and validated ticket target.
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":             "upstream_fetch_failed",
			"error_description": err.Error(),
		})
		return
	}
	req.Header.Set("Authorization", "Bearer "+ticket.Token)

	resp, err := h.streamHTTPClient().Do(req) //nolint:gosec // upstreamURL is pinned to configured GraphBaseURL and validated ticket target.
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":             "upstream_fetch_failed",
			"error_description": err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errDesc := strings.TrimSpace(string(bodyBytes))
		if errDesc == "" {
			errDesc = resp.Status
		}
		writeJSON(w, resp.StatusCode, map[string]any{
			"error":             "upstream_error",
			"status":            resp.StatusCode,
			"error_description": errDesc,
		})
		return
	}

	upstreamCT := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if upstreamCT == "" {
		upstreamCT = "application/octet-stream"
	}
	baseCT := strings.ToLower(strings.TrimSpace(strings.Split(upstreamCT, ";")[0]))
	isGenericUpstream := baseCT == "" || baseCT == "application/octet-stream"
	contentType := upstreamCT
	if isGenericUpstream && ticket.ContentType != "" && !strings.EqualFold(ticket.ContentType, "application/octet-stream") {
		contentType = ticket.ContentType
	}
	w.Header().Set("Content-Type", contentType)
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}

	// The upstream disposition is used only as a filename source: Graph or
	// SharePoint may answer "inline", and an inline response on the Fleet
	// origin is exactly what hardenAttachmentHeaders exists to prevent.
	filename := ticket.Filename
	if filename == "" {
		filename = filenameFromContentDisposition(resp.Header.Get("Content-Disposition"))
	}
	if filename == "" {
		filename = inferFilenameFromTarget(ticket.Target)
	}
	w.Header().Set("Content-Disposition", buildContentDisposition(filename))
	hardenAttachmentHeaders(w.Header(), true)

	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// AttachmentOnlyHandler wraps h so only /attachment, /authorize, and /token
// requests are served on the credential-owning mcp-broker child's private Unix
// domain socket.
func AttachmentOnlyHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL == nil {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/attachment":
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
		case "/authorize":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if ip := strings.TrimSpace(r.Header.Get("X-Ms365-Client-IP")); ip != "" {
				r = r.Clone(r.Context())
				r.RemoteAddr = net.JoinHostPort(ip, "0")
			}
		case "/token":
			if r.Method != http.MethodPost {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// NewUnixSocketAttachmentProxy returns an http.Handler that forwards
// /attachment, /authorize, and /token requests over a private Unix domain
// socket to the credential-owning mcp-broker process.
func NewUnixSocketAttachmentProxy(socketPath string) http.Handler {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var targetURL string
		switch r.URL.Path {
		case "/attachment":
			ticketID := strings.TrimSpace(r.URL.Query().Get("t"))
			if ticketID == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error":             "invalid_ticket",
					"error_description": "Missing attachment download ticket",
				})
				return
			}
			targetURL = "http://unix/attachment?t=" + url.QueryEscape(ticketID)
		case "/authorize", "/token":
			targetURL = "http://unix" + r.URL.Path
			if r.URL.RawQuery != "" {
				targetURL += "?" + r.URL.RawQuery
			}
		default:
			http.NotFound(w, r)
			return
		}
		var body io.Reader
		if r.Method == http.MethodPost && r.Body != nil {
			body = io.LimitReader(r.Body, 1<<20)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, body) //nolint:gosec // targetURL dials the fixed broker Unix domain socket.
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error":             "upstream_fetch_failed",
				"error_description": err.Error(),
			})
			return
		}
		for _, hdr := range []string{"Content-Type", "X-Ms365-Client-IP"} {
			if val := r.Header.Get(hdr); val != "" {
				req.Header.Set(hdr, val)
			}
		}
		resp, err := client.Do(req) //nolint:gosec // targetURL dials the fixed broker Unix domain socket.
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error":             "upstream_fetch_failed",
				"error_description": err.Error(),
			})
			return
		}
		defer resp.Body.Close()

		for _, hdr := range []string{"Location", "Content-Type", "Content-Disposition", "Content-Length", "Cache-Control", "X-Content-Type-Options"} {
			if val := resp.Header.Get(hdr); val != "" {
				w.Header().Set(hdr, val)
			}
		}
		if r.URL.Path == "/attachment" {
			// The parent is the process that answers the browser, so it
			// enforces the attachment policy itself rather than trusting
			// whatever headers the broker child sent.
			hardenAttachmentHeaders(w.Header(), resp.StatusCode >= 200 && resp.StatusCode < 300)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}
