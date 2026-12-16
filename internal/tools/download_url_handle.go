package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
)

// Fast.io download responses contain short-lived bearer URLs. Sending those
// URLs through the normal tool-result path is unsafe (they grant direct file
// access), but redacting the token makes the documented
// mcp_fast_io_download -> download_url flow unusable. Keep the real URL in a
// process-local vault and expose only an unguessable handle to the model.
const (
	downloadURLHandlePrefix     = "fleet-download://"
	downloadURLHandleTTL        = 2 * time.Hour
	downloadURLHandleMaxEntries = 4096
)

type downloadURLHandleMeta struct {
	sourceClass string
	noRedirect  bool
}

func (m downloadURLHandleMeta) redirectProtected(protected bool) bool {
	return protected && !m.noRedirect
}

func (m downloadURLHandleMeta) fastIOSource(protected bool) bool {
	return protected && m.sourceClass == DownloadSourceFastIO
}

type downloadURLHandleEntry struct {
	url       string
	expiresAt time.Time
	meta      downloadURLHandleMeta
}

var downloadURLHandles = struct {
	sync.Mutex
	entries map[string]downloadURLHandleEntry
}{entries: make(map[string]downloadURLHandleEntry)}

var httpURLInLine = regexp.MustCompile(`https?://[^\s<>"']+`)

// urlTrailingPunctuation is the set trimmed from the end of a URL found in
// prose. Every one of these is legal INSIDE a URL, which is why the trim is
// applied only to a trailing run: "?token=abc." almost certainly ends a
// sentence, while "?a=(b)" mid-string is left alone because nothing follows it.
const urlTrailingPunctuation = `.,;:!?)]}'"`

// splitTrailingPunctuation divides a matched URL into the address and the
// sentence/markdown punctuation that follows it, so the address can be vaulted
// without the tail and the tail can stay in the surrounding text.
func splitTrailingPunctuation(raw string) (url, tail string) {
	cut := len(raw)
	for cut > 0 && strings.ContainsRune(urlTrailingPunctuation, rune(raw[cut-1])) {
		cut--
	}
	// A match that is nothing but punctuation is not a URL; leave it whole
	// rather than returning an empty address.
	if cut == 0 {
		return raw, ""
	}
	return raw[:cut], raw[cut:]
}

// downloadURLDriftOnce rate-limits the format-drift warning to once per
// process: the condition is a property of the upstream response shape, not of
// one call, and the message is the same every time.
var downloadURLDriftOnce sync.Once

// ProtectFastIODownloadURLs replaces bearer URLs in the download_url/zip_url
// sections of a successful Fast.io MCP response with process-local opaque
// handles. Call this before secret redaction and before the response is logged,
// streamed, or returned to the model.
//
// The function keys off the response section rather than a host allowlist:
// Fast.io may return its own API host, a CDN, or object storage. The caller
// already establishes provenance by invoking this only for the trusted
// mcp_fast_io_download tool.
//
// The section headings are an UPSTREAM contract fleet does not control, so
// this must not fail open when they drift (a renamed heading, a dropped "# ",
// a URL folded into prose): a URL carrying a credential-looking query parameter
// (see hasCredentialQuery) is vaulted wherever it appears, and the drift is
// logged once so the heading list gets fixed. The cost of a false positive is a
// handle the model has to pass to download_url instead of a clickable link; the
// cost of a false negative is a bearer in the model context, the SSE stream and
// the turn log — so the fallback errs toward vaulting.
func ProtectFastIODownloadURLs(ctx context.Context, text string) string {
	if text == "" {
		return text
	}

	lines := strings.Split(text, "\n")
	protectSection := false
	protected := make(map[string]string)
	changed := false
	drift := false

	vault := func(raw string) string {
		if handle, ok := protected[raw]; ok {
			return handle
		}
		handle := registerDownloadURLHandle(raw)
		protected[raw] = handle
		changed = true
		return handle
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			section := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "# ")))
			protectSection = section == "download_url" || section == "zip_url"
			continue
		}
		if protectSection {
			lines[i] = httpURLInLine.ReplaceAllStringFunc(line, vault)
			continue
		}
		// Outside a protected section: vault anyway when the URL itself says it
		// is a bearer (fail loud, not open). Here the URL is embedded in PROSE,
		// so unlike the section case it routinely ends a sentence or sits in a
		// markdown link — and httpURLInLine, which stops only at whitespace and
		// angle/quote characters, swallows that punctuation. Vaulting the
		// swallowed form would key the handle to a URL with a trailing "." or
		// ")", so resolving it later would fetch a different, invalid address.
		// Split the tail off, vault the URL, and put the tail back in the text.
		lines[i] = httpURLInLine.ReplaceAllStringFunc(line, func(raw string) string {
			url, tail := splitTrailingPunctuation(raw)
			if !hasCredentialQuery(url) {
				return raw
			}
			drift = true
			return vault(url) + tail
		})
	}

	if drift {
		downloadURLDriftOnce.Do(func() {
			// No URL, no handle: the message is about the shape, and the bearer
			// is exactly what must not reach a log line.
			logging.From(ctx).Warn("download_url: a Fast.io response carried a credential-bearing URL outside a download_url/zip_url section; vaulted it anyway — the upstream response format may have changed, check the section headings ProtectFastIODownloadURLs expects")
		})
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

// credentialQueryParams are the query-parameter names (lower-cased) that mark
// a URL as a bearer in its own right: the generic token/signature spellings,
// plus the SigV4 (X-Amz-*) and GCS (X-Goog-*) presigned-URL families, matched
// by prefix. A URL that carries one is a credential wherever it appears.
var credentialQueryParams = map[string]bool{
	"token":        true,
	"access_token": true,
	"signature":    true,
	"sig":          true,
}

var credentialQueryPrefixes = []string{"x-amz-", "x-goog-"}

// hasCredentialQuery reports whether raw is an http(s) URL whose query string
// names a credential-looking parameter. Unparseable URLs are not credentials
// (they would not fetch either).
func hasCredentialQuery(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return false
	}
	for key := range u.Query() {
		k := strings.ToLower(key)
		if credentialQueryParams[k] {
			return true
		}
		for _, prefix := range credentialQueryPrefixes {
			if strings.HasPrefix(k, prefix) {
				return true
			}
		}
	}
	return false
}

// ProtectConnectorDownloadURLs vaults short-lived bearer download URLs returned
// by bundled connectors before output redaction and before the response enters
// model context, SSE streams, or turn logs, so download_url can fetch them
// under any network posture (including sealed scheduled runs and Lockdown
// chats) without exposing raw tickets or bypassing egress rules on arbitrary
// URLs.
//
// Covered bundled connector tools:
//   - fast_io.download: Fast.io download_url / zip_url bearer URLs (redirects
//     allowed to Fast.io's CDN/storage; ledger class DownloadSourceFastIO).
//   - explorer.get_download_link: signed /api/v1/download?ticket=... links when
//     source is "attachment" or "cached" (never "live", which is an uncached
//     outside link from an inbound email). Single-hop only (noRedirect).
//   - pages.get_page_data: signed /export/<token>/{schema,data,envelope}.json
//     links in exports.{schema_url,data_url,envelope_url}. Single-hop only.
//   - lens.get_download_link: signed /api/v1/downloads/<ticket> link in url.
//     Single-hop only.
func ProtectConnectorDownloadURLs(ctx context.Context, serverName, toolName, text string) string {
	if text == "" {
		return text
	}
	switch {
	case serverName == "fast_io" && toolName == "download":
		return ProtectFastIODownloadURLs(ctx, text)
	case serverName == "explorer" && toolName == "get_download_link":
		return protectExplorerDownloadURL(text)
	case serverName == "pages" && toolName == "get_page_data":
		return protectPagesExportURLs(text)
	case serverName == "lens" && toolName == "get_download_link":
		return protectLensDownloadURL(text)
	default:
		return text
	}
}

func protectExplorerDownloadURL(text string) string {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return text
	}
	var source string
	if rawSource, ok := doc["source"]; !ok || json.Unmarshal(rawSource, &source) != nil {
		return text
	}
	// Only Explorer's own S3-backed attachment and link-archive downloads are
	// brokered by the connector; source=="live" is an uncached outside URL from
	// an email body and must stay subject to the run's HostEgress policy.
	if source != "attachment" && source != "cached" {
		return text
	}
	var dlURL string
	if rawURL, ok := doc["download_url"]; !ok || json.Unmarshal(rawURL, &dlURL) != nil {
		return text
	}
	if !isExplorerSignedDownloadURL(dlURL) {
		return text
	}
	handle := registerConnectorDownloadURLHandle(dlURL)
	doc["download_url"] = mustJSONString(handle)
	return replaceOrMarshalJSONObject(text, map[string]string{dlURL: handle}, doc)
}

func isExplorerSignedDownloadURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Path == "/api/v1/download" && u.Query().Get("ticket") != ""
}

func protectPagesExportURLs(text string) string {
	if !strings.Contains(text, `"exports"`) {
		return text
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return text
	}
	rawExports, ok := doc["exports"]
	if !ok {
		return text
	}
	var exports map[string]json.RawMessage
	if err := json.Unmarshal(rawExports, &exports); err != nil {
		return text
	}
	replacements := make(map[string]string, 3)
	for _, spec := range []struct {
		field  string
		suffix string
	}{
		{"schema_url", "/schema.json"},
		{"data_url", "/data.json"},
		{"envelope_url", "/envelope.json"},
	} {
		rawVal, ok := exports[spec.field]
		if !ok {
			continue
		}
		var uStr string
		if json.Unmarshal(rawVal, &uStr) != nil || !isPagesExportURL(uStr, spec.suffix) {
			continue
		}
		handle := registerConnectorDownloadURLHandle(uStr)
		exports[spec.field] = mustJSONString(handle)
		replacements[uStr] = handle
	}
	if len(replacements) == 0 {
		return text
	}
	doc["exports"] = marshalJSONNoEscapeHTML(exports)
	return replaceOrMarshalJSONObject(text, replacements, doc)
}

func isPagesExportURL(raw, wantSuffix string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	const prefix = "/export/"
	if !strings.HasPrefix(u.Path, prefix) || !strings.HasSuffix(u.Path, wantSuffix) {
		return false
	}
	token := strings.TrimSuffix(strings.TrimPrefix(u.Path, prefix), wantSuffix)
	return token != "" && !strings.Contains(token, "/")
}

func protectLensDownloadURL(text string) string {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return text
	}
	var jobID, dlURL string
	if rawJob, ok := doc["job_id"]; !ok || json.Unmarshal(rawJob, &jobID) != nil || strings.TrimSpace(jobID) == "" {
		return text
	}
	if rawURL, ok := doc["url"]; !ok || json.Unmarshal(rawURL, &dlURL) != nil {
		return text
	}
	if !isLensSignedDownloadURL(dlURL) {
		return text
	}
	handle := registerConnectorDownloadURLHandle(dlURL)
	doc["url"] = mustJSONString(handle)
	return replaceOrMarshalJSONObject(text, map[string]string{dlURL: handle}, doc)
}

func isLensSignedDownloadURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	const prefix = "/api/v1/downloads/"
	if !strings.HasPrefix(u.Path, prefix) {
		return false
	}
	ticket := strings.TrimPrefix(u.Path, prefix)
	return ticket != "" && !strings.Contains(ticket, "/")
}

func mustJSONString(s string) json.RawMessage {
	return marshalJSONNoEscapeHTML(s)
}

func marshalJSONNoEscapeHTML(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		b, _ := json.Marshal(v)
		return b
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// replaceOrMarshalJSONObject substitutes each validated URL's JSON string token
// in text so key order, whitespace, and integer precision stay untouched for
// standard JSON serializers; if an unusual \uXXXX escape prevented an exact
// token match, it falls back to re-encoding doc so the bearer URL never leaks.
func replaceOrMarshalJSONObject(text string, replacements map[string]string, fallback map[string]json.RawMessage) string {
	out := text
	allMatched := true
	for orig, handle := range replacements {
		newToken := string(mustJSONString(handle))
		plainToken := string(mustJSONString(orig))
		escapedBytes, _ := json.Marshal(orig)
		escapedToken := string(escapedBytes)
		switch {
		case strings.Count(out, plainToken) == 1:
			out = strings.Replace(out, plainToken, newToken, 1)
		case escapedToken != plainToken && strings.Count(out, escapedToken) == 1:
			out = strings.Replace(out, escapedToken, newToken, 1)
		default:
			allMatched = false
		}
	}
	if allMatched {
		return out
	}
	return string(marshalJSONNoEscapeHTML(fallback))
}

func registerDownloadURLHandle(rawURL string) string {
	return registerDownloadURLHandleWithMeta(rawURL, downloadURLHandleMeta{
		sourceClass: DownloadSourceFastIO,
	})
}

func registerConnectorDownloadURLHandle(rawURL string) string {
	return registerDownloadURLHandleWithMeta(rawURL, downloadURLHandleMeta{
		sourceClass: DownloadSourceURL,
		noRedirect:  true,
	})
}

func registerDownloadURLHandleWithMeta(rawURL string, meta downloadURLHandleMeta) string {
	idBytes := make([]byte, 24)
	if _, err := rand.Read(idBytes); err != nil {
		// crypto/rand failure is exceptionally unlikely. Hashing the already
		// high-entropy signed URL with a timestamp still avoids returning the
		// bearer credential to the model if the host entropy source fails.
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", rawURL, time.Now().UnixNano())))
		idBytes = sum[:24]
	}
	id := base64.RawURLEncoding.EncodeToString(idBytes)
	now := time.Now()

	downloadURLHandles.Lock()
	defer downloadURLHandles.Unlock()
	pruneDownloadURLHandlesLocked(now)
	downloadURLHandles.entries[id] = downloadURLHandleEntry{
		url:       rawURL,
		expiresAt: now.Add(downloadURLHandleTTL),
		meta:      meta,
	}
	return downloadURLHandlePrefix + id
}

// resolveDownloadURLHandle returns raw unchanged when it is an ordinary URL.
// A fleet-download handle is fail-closed: unknown/expired handles never reach
// the HTTP client as a malformed URL and never reveal vault contents.
func resolveDownloadURLHandle(raw string) (resolved string, protected bool, err error) {
	resolved, _, protected, err = resolveDownloadURLHandleMeta(raw)
	return resolved, protected, err
}

func resolveDownloadURLHandleMeta(raw string) (resolved string, meta downloadURLHandleMeta, protected bool, err error) {
	if !strings.HasPrefix(raw, downloadURLHandlePrefix) {
		return raw, downloadURLHandleMeta{}, false, nil
	}

	id := strings.TrimPrefix(raw, downloadURLHandlePrefix)
	if id == "" || strings.ContainsAny(id, "/?#") {
		return "", downloadURLHandleMeta{}, true, fmt.Errorf("download handle is invalid or expired; call the connector again to generate a fresh handle")
	}

	now := time.Now()
	downloadURLHandles.Lock()
	defer downloadURLHandles.Unlock()
	entry, ok := downloadURLHandles.entries[id]
	if !ok || !entry.expiresAt.After(now) {
		delete(downloadURLHandles.entries, id)
		return "", downloadURLHandleMeta{}, true, fmt.Errorf("download handle is invalid or expired; call the connector again to generate a fresh handle")
	}
	return entry.url, entry.meta, true, nil
}

func pruneDownloadURLHandlesLocked(now time.Time) {
	for id, entry := range downloadURLHandles.entries {
		if !entry.expiresAt.After(now) {
			delete(downloadURLHandles.entries, id)
		}
	}
	if len(downloadURLHandles.entries) < downloadURLHandleMaxEntries {
		return
	}

	// Bound memory even under a burst of abandoned runs. Expiry times track
	// insertion order closely, so evicting the earliest entry preserves the
	// freshest handles.
	var oldestID string
	var oldestExpiry time.Time
	for id, entry := range downloadURLHandles.entries {
		if oldestID == "" || entry.expiresAt.Before(oldestExpiry) {
			oldestID = id
			oldestExpiry = entry.expiresAt
		}
	}
	delete(downloadURLHandles.entries, oldestID)
}
