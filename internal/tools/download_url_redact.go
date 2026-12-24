package tools

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// What download_url tells the model about the URLs it touched. A redirect
// chain, an interstitial's target or a transport error usually carries a
// freshly signed URL, which is a bearer the model has no use for: it sees the
// scheme, host, path and parameter names, and the secret values are replaced.
// (A fleet-download:// handle's URLs never get here at all.)

const redactedURLValue = "REDACTED"

// secretURLParams are exact query-parameter names (lower-cased) whose value is
// a credential; secretURLParamParts mark any name that contains one.
var (
	secretURLParams = map[string]bool{
		"sig": true, "sign": true, "auth": true, "key": true, "code": true, "sid": true,
		"pwd": true, "pass": true, "policy": true, "otp": true, "authorization": true,
	}
	secretURLParamParts = []string{
		"token", "signature", "secret", "passw", "credential", "session", "ticket", "jwt", "hmac",
		"apikey", "accesskey", "api_key", "api-key", "_key", "-key", "_sig", "-sig", "_auth", "-auth", "oauth", "assertion",
	}
)

func isSecretURLParam(name string) bool {
	if dec, err := url.QueryUnescape(name); err == nil {
		name = dec
	}
	// "&amp;sig=" in an HTML page's text splits into "amp;sig".
	name = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "amp;")
	if secretURLParams[name] {
		return true
	}
	for _, part := range secretURLParamParts {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}

// redactURLForModel replaces the secret values in a URL, absolute or relative,
// and keeps every other byte, so the result still reads as the same address.
func redactURLForModel(raw string) string {
	if strings.HasPrefix(raw, downloadURLHandlePrefix) {
		return raw
	}
	rest, fragment, hasFragment := strings.Cut(raw, "#")
	address, query, hasQuery := strings.Cut(rest, "?")
	if scheme, after, ok := strings.Cut(address, "//"); ok {
		authority, path, hasPath := strings.Cut(after, "/")
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			address = scheme + "//" + redactedURLValue + authority[at:]
			if hasPath {
				address += "/" + path
			}
		}
	}
	if hasQuery {
		address += "?" + redactURLParams(query)
	}
	if hasFragment {
		address += "#" + redactURLParams(fragment)
	}
	return address
}

func redactURLParams(query string) string {
	pairs := strings.Split(query, "&")
	for i, pair := range pairs {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || value == "" {
			continue
		}
		if isSecretURLParam(name) {
			pairs[i] = name + "=" + redactedURLValue
			continue
		}
		// A link wrapped in a tracker's parameter carries its own secrets.
		if inner, err := url.QueryUnescape(value); err == nil && strings.ContainsAny(inner, "?#@") {
			if clean := redactURLForModel(inner); clean != inner {
				pairs[i] = name + "=" + url.QueryEscape(clean)
			}
		}
	}
	return strings.Join(pairs, "&")
}

var (
	urlInTextRE = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)
	// A parameter outside an absolute URL: a relative Location, a request line.
	paramInTextRE = regexp.MustCompile(`([?&#])([^\s=&?#"'<>]+)=([^\s&#"'<>]+)`)
)

// redactURLsInText applies redactURLForModel to the URLs inside a message: a
// transport error quotes the request URL, an error page the link it refused.
func redactURLsInText(s string) string {
	s = urlInTextRE.ReplaceAllStringFunc(s, redactURLForModel)
	return paramInTextRE.ReplaceAllStringFunc(s, func(m string) string {
		name, _, _ := strings.Cut(m[1:], "=")
		if !isSecretURLParam(name) {
			return m
		}
		return m[:1] + name + "=" + redactedURLValue
	})
}

// redactForModel is applied to every download_url result, whichever way the
// call ended.
func (r downloadURLResult) redactForModel() downloadURLResult {
	redactAll := func(urls []string) []string {
		out := make([]string, 0, len(urls))
		for _, u := range urls {
			out = append(out, redactURLForModel(u))
		}
		return out
	}
	r.URL = redactURLForModel(r.URL)
	r.FinalURL = redactURLForModel(r.FinalURL)
	r.RedirectChain = redactAll(r.RedirectChain)
	r.HTMLChase = redactAll(r.HTMLChase)
	r.Error = redactURLsInText(r.Error)
	return r
}

// absoluteDownloadURL resolves a relative link against the address it was
// found at. The host only ever comes from the caller: without a base the call
// is refused with what to pass, never guessed. Handles, absolute URLs and
// unparseable text are returned as they are, for the checks that follow; the
// result goes through the same per-hop egress and SSRF checks as any URL.
func absoluteDownloadURL(raw, base string) (string, error) {
	if raw == "" || strings.HasPrefix(raw, downloadURLHandlePrefix) {
		return raw, nil
	}
	ref, err := url.Parse(raw)
	if err != nil || ref.IsAbs() {
		return raw, nil //nolint:nilerr // the caller reports an unusable URL
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return "", fmt.Errorf("url %q is relative: it names no host. Call download_url again with base_url set to the full http(s) address of the page, email link or API response it came from (or with the full URL, if you have it). Do not guess the host: if you do not know where the link came from, ask", raw)
	}
	from, err := url.Parse(base)
	if err != nil || (from.Scheme != "http" && from.Scheme != "https") || from.Hostname() == "" {
		return "", fmt.Errorf("base_url %q cannot be used: it must be the full http(s) address the relative url came from", base)
	}
	// The page's own sign-in is not the link's.
	from.User = nil
	return from.ResolveReference(ref).String(), nil
}

// downloadRefusedHint says what an HTTP refusal usually means for a download
// link, so the model asks for a new link instead of repeating the call.
func downloadRefusedHint(status int, relative bool) string {
	hint := ""
	switch status {
	case 401, 403, 407:
		hint = "The link needs a sign-in this tool does not have, or it has expired or was already used. Get a fresh link from where it came from; repeating this call will not help."
	case 404, 410:
		hint = "The file is gone or the link has expired. Get a fresh link from where it came from; repeating this call will not help."
	}
	if hint != "" && relative {
		hint += " Also check that base_url is the page the relative url came from."
	}
	return hint
}
