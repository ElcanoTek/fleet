// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Branding is the deployment's white-label identity, for the surfaces that
// cannot use the member-gated /client-config: the login card (pre-auth), the
// page <title> and og/twitter tags (anonymous unfurl scrapers), the
// theme-color meta and the PWA manifest. It comes from chat-server's
// token-gated, identity-less /brand/meta; every field is public by
// construction. Failure is always cosmetic: any error yields the defaults,
// which mirror clientconfig.applyBrandingDefaults.
type Branding struct {
	AppName          string                       `json:"appName"`
	LoginTitle       string                       `json:"loginTitle"`
	LoginTagline     string                       `json:"loginTagline"`
	ShareTitle       string                       `json:"shareTitle"`
	ShareDescription string                       `json:"shareDescription"`
	Localizations    map[string]map[string]string `json:"localizations,omitempty"`
	HasLocalizations bool                         `json:"hasLocalizations,omitempty"`
	// BackgroundLight/Dark are the bundle's background token per mode, or ""
	// for fleet's own.
	BackgroundLight string `json:"backgroundLight,omitempty"`
	BackgroundDark  string `json:"backgroundDark,omitempty"`
	// ShareImageURL is a same-origin path to the bundle's og:image, or "".
	ShareImageURL string `json:"shareImageUrl,omitempty"`
	// LogoURL is the revisioned path of a demo rebrand's logo, or "" for
	// /api/brand/logo.
	LogoURL string `json:"logoUrl,omitempty"`
}

// DefaultBranding mirrors clientconfig's defaults for a no-bundle deployment.
var DefaultBranding = Branding{
	AppName:          "Fleet",
	LoginTitle:       "Welcome aboard.",
	LoginTagline:     "Sign in to your workspace and pick up where you left off.",
	ShareDescription: "An AI workspace with real tool use.",
}

// fleet's own --color-bg per theme (globals.css), used when the bundle
// declares no background for a mode.
const (
	defaultBackgroundDark  = "#1a0b1e"
	defaultBackgroundLight = "#f4f6fb"
	// fleetShareCard is fleet's neutral og:image (1280×640).
	fleetShareCard = "/share.png"
)

// brandingCache memoizes /brand/meta for a minute: the bundle only changes
// across a restart, and this is on every page render's critical path. A
// response marked no-cache (demo mode, where Settings → Branding changes it
// live) is not kept.
type brandingCache struct {
	g     *Gateway
	mu    sync.Mutex
	at    time.Time
	value Branding
}

func newBrandingCache(g *Gateway) *brandingCache { return &brandingCache{g: g} }

const brandingTTL = time.Minute

func (b *brandingCache) get() Branding {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.at.IsZero() && time.Since(b.at) < brandingTTL {
		return b.value
	}
	value, cacheable := b.g.fetchBranding()
	if !cacheable {
		b.at = time.Time{}
		return value
	}
	b.value, b.at = value, time.Now()
	return b.value
}

// fetchBranding reads /brand/meta, and whether the answer may be memoized.
func (g *Gateway) fetchBranding() (Branding, bool) {
	v := DefaultBranding
	status, hdr, body, ok := g.callCapture(g.chat, call{method: http.MethodGet, target: "/brand/meta", header: http.Header{}, who: gatewayPrincipal("")})
	if !ok || status != http.StatusOK {
		return v, true
	}
	var d map[string]any
	if json.Unmarshal(body, &d) != nil || d == nil {
		return v, true
	}
	str := func(key, fallback string) string {
		if s, isString := d[key].(string); isString && strings.TrimSpace(s) != "" {
			return s
		}
		return fallback
	}
	color := func(key string) string {
		s, _ := d[key].(string)
		return strings.TrimSpace(s)
	}
	v.AppName = str("app_name", v.AppName)
	v.LoginTitle = str("login_title", v.LoginTitle)
	v.LoginTagline = str("login_tagline", v.LoginTagline)
	// The backend already defaults share_title to app_name; mirror it.
	v.ShareTitle = str("share_title", v.AppName)
	v.ShareDescription = str("share_description", v.ShareDescription)
	var localized struct {
		Localizations    map[string]map[string]string `json:"localizations"`
		HasLocalizations bool                         `json:"has_localizations"`
	}
	if json.Unmarshal(body, &localized) == nil {
		v.Localizations = localized.Localizations
		v.HasLocalizations = localized.HasLocalizations
	}
	v.BackgroundLight = color("background_light")
	v.BackgroundDark = color("background_dark")
	// Both are addresses of fleet's own routes, so they are rebuilt here from
	// what they may be, never copied: the share image lands in an og:image tag
	// and the logo in the sign-in page, where another host has no place.
	if d["share_image_url"] == shareImagePath {
		v.ShareImageURL = shareImagePath
	}
	logoURL, _ := d["logo_url"].(string)
	v.LogoURL = demoLogoURL(logoURL)
	return v, !strings.Contains(hdr.Get("Cache-Control"), "no-cache")
}

const (
	brandLogoPath  = "/api/brand/logo"
	shareImagePath = "/api/brand/share-image"
)

// demoLogoURL is brandLogoPath at the revision s names, or "" when s is not
// exactly that address.
func demoLogoURL(s string) string {
	rev, ok := strings.CutPrefix(s, brandLogoPath+"?v=")
	if !ok {
		return ""
	}
	n, err := strconv.ParseInt(rev, 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return brandLogoPath + "?v=" + strconv.FormatInt(n, 10)
}

// maxThemeCSSBytes bounds the buffered theme stylesheet (a palette is a few
// KiB; the bound only stops a pathological bundle from pinning memory).
const maxThemeCSSBytes = 4 << 20

// maxLoadingLogoBytes is clientconfig.BrandLoadingLogoMaxBytes, the cap the
// bundle loader and /brand/loading-logo both apply
// (TestLoadingLogoCapMatchesBundle).
const maxLoadingLogoBytes = 256 << 10

var (
	logoTypes       = map[string]bool{"image/svg+xml": true, "image/png": true, "image/webp": true, "image/jpeg": true, "image/x-icon": true}
	shareImageTypes = map[string]bool{"image/png": true, "image/webp": true, "image/jpeg": true}
)

// brandSVGPolicy lets a brand SVG style and animate itself and nothing else: no
// script, no request, and an opaque origin when its URL is opened directly.
const brandSVGPolicy = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

func (g *Gateway) registerBrand(mux *http.ServeMux) {
	// GET /api/theme — PUBLIC: the bundle palette as a stylesheet, linked
	// render-blocking by every page (login included). It ALWAYS answers 200
	// valid CSS — empty on any backend trouble — so it can never break first
	// paint.
	mux.HandleFunc("GET /api/theme", func(w http.ResponseWriter, r *http.Request) {
		css := []byte{}
		if status, _, body, ok := g.callCaptureLimit(g.chat, call{method: http.MethodGet, target: "/theme.css", header: http.Header{}, who: gatewayPrincipal("")}, maxThemeCSSBytes); ok && status >= 200 && status < 300 {
			css = body
		}
		// A stable URL whose content follows the bundle: revalidated on every
		// use (no-cache + ETag), never cached blind — see AGENTS.md "Caching".
		sum := sha256.Sum256(css)
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(css)
	})
	// GET /api/brand/logo — PUBLIC: the bundle's mark (the favicon points
	// here), or a redirect to fleet's own mark so the URL is never dead.
	mux.HandleFunc("GET /api/brand/logo", func(w http.ResponseWriter, r *http.Request) {
		g.brandAsset(w, r, "/brand/logo", logoTypes, "/logos/fleet-mark.svg", brandSVGPolicy)
	})
	mux.HandleFunc("GET /api/brand/loading-logo", g.loadingLogo)
	// GET /api/brand/share-image — PUBLIC (unfurl scrapers are anonymous): the
	// bundle's og:image, or fleet's neutral card. SVG is not accepted: no
	// scraper renders an SVG og:image.
	mux.HandleFunc("GET /api/brand/share-image", func(w http.ResponseWriter, r *http.Request) {
		g.brandAsset(w, r, "/brand/share-image", shareImageTypes, fleetShareCard, "default-src 'none'; sandbox")
	})
}

// loadingLogo serves the bundle's animated loading logo (branding.loading_logo).
// It is not in publicAPIPaths: only the signed-in chat renders it. The file is
// small and capped, so it is buffered to compute an ETag, and a revalidation of
// an animation shown on every turn costs a 304. With nothing to serve it falls
// back to the bundle's own mark, never straight to fleet's.
func (g *Gateway) loadingLogo(w http.ResponseWriter, r *http.Request) {
	status, hdr, svg, ok := g.callCaptureLimit(g.chat, call{method: http.MethodGet, target: "/brand/loading-logo", header: http.Header{}, who: gatewayPrincipal("")}, maxLoadingLogoBytes)
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(hdr.Get("Content-Type"), ";", 2)[0]))
	if !ok || status != http.StatusOK || ct != "image/svg+xml" {
		temporaryRedirect(w, g.redirectURL(r, "/api/brand/logo"))
		return
	}
	sum := sha256.Sum256(svg)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", brandSVGPolicy)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(svg)
}

// brandAsset proxies one brand image, re-checking the content type against
// the allowlist so a future upstream change cannot turn it into a markup
// passthrough, and falling back (307) to fleet's own asset on anything else.
// The image streams through; nothing is buffered.
func (g *Gateway) brandAsset(w http.ResponseWriter, r *http.Request, target string, allowed map[string]bool, fallback, csp string) {
	fallbackURL := g.redirectURL(r, fallback)
	if g.chat == nil {
		temporaryRedirect(w, fallbackURL)
		return
	}
	req, err := http.NewRequestWithContext(backendContext(r.Context(), gatewayPrincipal("")), http.MethodGet, "http://127.0.0.1"+target, http.NoBody)
	if err != nil {
		temporaryRedirect(w, fallbackURL)
		return
	}
	req.RequestURI = target
	req.RemoteAddr = backendRemoteAddr
	req.Header = http.Header{}
	bw := &brandWriter{w: w, hdr: http.Header{}, allowed: allowed, fallback: fallbackURL, csp: csp}
	g.chat.ServeHTTP(bw, req)
	if !bw.wrote {
		bw.WriteHeader(http.StatusOK)
	}
}

type brandWriter struct {
	w        http.ResponseWriter
	hdr      http.Header
	allowed  map[string]bool
	fallback string
	csp      string
	wrote    bool
	discard  bool
}

func (b *brandWriter) Header() http.Header { return b.hdr }

func (b *brandWriter) WriteHeader(code int) {
	if b.wrote || code < 200 {
		return
	}
	b.wrote = true
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(b.hdr.Get("Content-Type"), ";", 2)[0]))
	if code > 299 || !b.allowed[ct] {
		b.discard = true
		temporaryRedirect(b.w, b.fallback)
		return
	}
	h := b.w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", b.csp)
	// Stable URL, bundle-driven content: revalidate on every use (AGENTS.md
	// "Caching"); the upstream's own validators, if any, are not forwarded.
	h.Set("Cache-Control", "no-cache")
	b.w.WriteHeader(http.StatusOK)
}

func (b *brandWriter) Write(p []byte) (int, error) {
	if !b.wrote {
		b.WriteHeader(http.StatusOK)
	}
	if b.discard {
		return len(p), nil
	}
	return b.w.Write(p)
}

// serveManifest is the PWA manifest, resolved per request from the bundle so
// an installed app wears the deployment's name and colors (#895). One color
// pair: the dark background, the mode fleet defaults to.
func (g *Gateway) serveManifest(w http.ResponseWriter, _ *http.Request) {
	b := g.branding.get()
	splash := firstNonEmpty(b.BackgroundDark, defaultBackgroundDark)
	manifest := map[string]any{
		"name":             b.AppName,
		"short_name":       b.AppName,
		"start_url":        "/",
		"display":          "standalone",
		"background_color": splash,
		"theme_color":      splash,
		"icons": []map[string]string{
			// The bundle's mark; "any" because fleet does not decode it to claim
			// a size. The route falls back to fleet's mark, so never dead.
			{"src": "/api/brand/logo", "sizes": "any", "purpose": "any"},
			// Maskable stays fleet's correctly padded asset: an arbitrary
			// full-bleed bundle mark would be cropped by Android.
			{"src": "/app-icons/maskable-icon-512.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
		},
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(manifest)
}
