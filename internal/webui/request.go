// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// requestProto is the scheme the browser used: X-Forwarded-Proto when a
// proxy we trust set it (forwardedByTrustedProxy), else the connection's own.
func (g *Gateway) requestProto(r *http.Request) string {
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" && g.forwardedByTrustedProxy(r) {
		return p
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// requestHost is X-Forwarded-Host when a proxy we trust set it
// (forwardedByTrustedProxy), else Host.
func (g *Gateway) requestHost(r *http.Request) string {
	if h := r.Header.Get("X-Forwarded-Host"); h != "" && g.forwardedByTrustedProxy(r) {
		return h
	}
	return r.Host
}

// forwardedByTrustedProxy reports whether r's X-Forwarded-* headers can be
// believed: the TCP peer is loopback (Caddy on the box, the Vite dev server,
// an SSH tunnel) or one of FLEET_TRUSTED_PROXIES, the same proxies whose
// X-Forwarded-For names the client. A client that reaches the listener
// directly sets those headers to whatever it likes, so from any other peer
// they are ignored and the connection's own Host and scheme are used.
//
// Only the no-PublicOrigin paths consult this (local dev, or a deployment
// that left FLEET_PUBLIC_BASE_URL unset): a configured origin always wins.
func (g *Gateway) forwardedByTrustedProxy(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	peer = peer.Unmap()
	return peer.IsLoopback() || g.cfg.TrustedProxies.Trusts(peer)
}

// redirectURL resolves pathAndQuery against the configured canonical origin,
// falling back to the forwarded headers only when none is configured (local
// dev). X-Forwarded-* is client-supplied unless a proxy overwrites it, so it
// must never pick the redirect host on a deployment that knows its origin,
// and is read at all only from a trusted proxy (forwardedByTrustedProxy).
func (g *Gateway) redirectURL(r *http.Request, pathAndQuery string) string {
	base := g.cfg.PublicOrigin
	if base == nil {
		base = &url.URL{Scheme: g.requestProto(r), Host: g.requestHost(r)}
	}
	ref, err := url.Parse(pathAndQuery)
	if err != nil {
		return pathAndQuery
	}
	return base.ResolveReference(ref).String()
}

// secureRequest decides the Secure cookie attribute: the configured origin's
// scheme when there is one, else the forwarded/connection scheme.
func (g *Gateway) secureRequest(r *http.Request) bool {
	if g.cfg.PublicOrigin != nil {
		return g.cfg.PublicOrigin.Scheme == "https"
	}
	return g.requestProto(r) == "https"
}

// writeJSON writes v with status. JSON-only responses from the gateway itself
// (401s, 502s, the CSRF 403) all go through here.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func unauthorized(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
}

// seeOther is NextResponse.redirect(url, {status: 303}).
func seeOther(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusSeeOther)
}

// temporaryRedirect is the request gate's NextResponse.redirect default (307).
func temporaryRedirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusTemporaryRedirect)
}

// encodeURIComponent matches JavaScript's encodeURIComponent, which the route
// handlers used to build every upstream path segment and query value: it
// leaves A–Z a–z 0–9 - _ . ! ~ * ' ( ) unescaped and percent-encodes the rest
// as UTF-8.
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// setCookie appends a Set-Cookie header in the attribute order the Next tier
// emitted (Path, Max-Age, HttpOnly, SameSite, Secure).
func setCookie(w http.ResponseWriter, name, value string, maxAge int64, secure bool, domain string) {
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('=')
	b.WriteString(value)
	if domain != "" {
		b.WriteString("; Domain=")
		b.WriteString(domain)
	}
	b.WriteString("; Path=/; Max-Age=")
	b.WriteString(strconv.FormatInt(maxAge, 10))
	b.WriteString("; HttpOnly; SameSite=Lax")
	if secure {
		b.WriteString("; Secure")
	}
	w.Header().Add("Set-Cookie", b.String())
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
