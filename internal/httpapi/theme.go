package httpapi

// theme.go serves the deployment's brand palette as a render-blocking
// stylesheet so the web shell — including the pre-auth login page — paints in
// the client's colors with no flash. The values come from the client-config
// bundle manifest (branding.colors); an absent/sparse block emits nothing and
// the hardcoded globals.css defaults stand. Colors are non-secret,
// deployment-wide, and not user-scoped, so the route is token-gated but
// identity-less (see tokenOnlyMiddleware).

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/logging"
)

// themeTokenOrder maps each themable manifest color key to the CSS custom
// property it overrides in globals.css, in a STABLE order so the emitted
// stylesheet is deterministic (and testable). Keys outside this set are ignored
// — the manifest can list extra tokens without affecting output.
var themeTokenOrder = []struct{ key, cssVar string }{
	{"primary", "--color-primary"},
	{"primary_hover", "--color-primary-hover"},
	// on_primary is the readable foreground ON a primary fill. It cannot be
	// derived from the palette — a dark primary needs light text and a light
	// primary (yellow, lime, cyan) needs dark text — so a bundle whose primary
	// is light MUST set it or its buttons render white-on-light.
	{"on_primary", "--color-on-primary"},
	{"secondary", "--color-secondary"},
	{"accent", "--color-accent"},
	{"background", "--color-bg"},
	{"surface_1", "--color-surface-1"},
	{"surface_2", "--color-surface-2"},
	{"text_primary", "--color-text-primary"},
	{"text_secondary", "--color-text-secondary"},
	{"text_muted", "--color-text-muted"},
	{"text_disabled", "--color-text-disabled"},
	{"border", "--color-border"},
	// The structural neighbours of the tokens above. globals.css hand-tints
	// these from fleet's own primary hue rather than deriving them, so a bundle
	// that set only `border` still showed fleet-purple emphasis borders, muted
	// scrims, and rail rows next to its own palette. --rail-hover/--rail-active
	// close the follow-up globals.css records inline ("the later theming PR
	// repaints these from the per-deployment manifest").
	{"border_strong", "--color-border-strong"},
	{"border_subtle", "--color-border-subtle"},
	{"overlay_soft", "--color-overlay-soft"},
	{"overlay_strong", "--color-overlay-strong"},
	{"rail_hover", "--rail-hover"},
	{"rail_active", "--rail-active"},
	// The Tools picker's component tokens. globals.css ships them in fleet's own
	// purples (the picker design); a bundle can pin each exactly, and any it
	// leaves unset follows the bundle's palette (pickerDerivations) rather than
	// staying purple.
	{"accent_strong", "--color-accent-strong"},
	{"on_accent_strong", "--color-on-accent-strong"},
	{"switch_knob_on", "--color-switch-knob-on"},
	{"link", "--color-link"},
	{"text_subtle", "--color-text-subtle"},
	{"divider", "--color-divider"},
	{"selected_bg", "--color-selected-bg"},
	{"selected_border", "--color-selected-border"},
	{"match_bg", "--color-match-bg"},
	{"icon_tile", "--color-icon-tile"},
	{"scrim", "--color-scrim"},
}

// pickerDerivations ties each picker token to the palette keys it follows when
// the bundle sets any of them but leaves the picker token itself unset, so a
// rebranded deployment's switches, badge, selection and links wear its own
// colors. The value is a var()/color-mix() of the overridden token, never the
// raw manifest string, so it inherits the same validation. match_bg is stronger
// in light, where a 22% tint on white barely shows.
var pickerDerivations = []struct {
	key         string
	from        []string
	dark, light string
}{
	{"accent_strong", []string{"primary"}, "var(--color-primary)", "var(--color-primary)"},
	// The foregrounds follow a primary change (fleet's own on_primary then
	// applies) and an on_primary change on its own.
	{"on_accent_strong", []string{"primary", "on_primary"}, "var(--color-on-primary)", "var(--color-on-primary)"},
	{"switch_knob_on", []string{"primary", "on_primary"}, "var(--color-on-primary)", "var(--color-on-primary)"},
	{"link", []string{"accent"}, "var(--color-accent)", "var(--color-accent)"},
	{"text_subtle", []string{"text_muted"}, "var(--color-text-muted)", "var(--color-text-muted)"},
	{"divider", []string{"border_subtle"}, "var(--color-border-subtle)", "var(--color-border-subtle)"},
	{"selected_bg", []string{"rail_active"}, "var(--rail-active)", "var(--rail-active)"},
	{"selected_border", []string{"border_strong"}, "var(--color-border-strong)", "var(--color-border-strong)"},
	{"match_bg", []string{"primary"}, "color-mix(in srgb, var(--color-primary) 22%, transparent)", "color-mix(in srgb, var(--color-primary) 40%, transparent)"},
	{"icon_tile", []string{"accent"}, "color-mix(in srgb, var(--color-accent) 14%, transparent)", "color-mix(in srgb, var(--color-accent) 14%, transparent)"},
	{"scrim", []string{"overlay_strong"}, "var(--color-overlay-strong)", "var(--color-overlay-strong)"},
}

// Semantic status colors (--color-success/-danger/-warning and their borders)
// are deliberately NOT themable. They encode meaning rather than brand — a
// failed tool call must read as failure in every deployment — and several are
// derived with color-mix() from the base hue, so a partial override would
// desynchronize a swatch from its own border.

// colorValueRe whitelists CSS color syntaxes the manifest may use: hex
// (#rgb..#rrggbbaa) and the rgb()/rgba()/hsl()/hsla() functional forms over a
// safe character class. Anything else (notably `;`, `{`, `}`, `<`) is dropped
// at render time, so a malformed or hostile value can neither break the
// stylesheet nor inject markup, and the affected token falls back to its
// default. Manifest content is operator-controlled (bundle push == host code
// exec per SECURITY.md), so this is defense-in-depth, not a trust boundary.
var colorValueRe = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$|^(?:rgb|rgba|hsl|hsla)\([0-9a-zA-Z.,%/\s]+\)$`)

// writeThemeBlock appends a single `selector{...}` rule for the non-empty,
// valid tokens in colors. It writes nothing (not even an empty rule) when no
// token survives validation.
func writeThemeBlock(b *strings.Builder, selector string, colors map[string]string, light bool) {
	if len(colors) == 0 {
		return
	}
	valid := func(key string) bool {
		v := strings.TrimSpace(colors[key])
		return v != "" && colorValueRe.MatchString(v)
	}
	derived := map[string]string{}
	for _, d := range pickerDerivations {
		// Only an UNSET picker token is derived. A malformed pin is dropped like
		// any other invalid value, so that token keeps its built-in default.
		if strings.TrimSpace(colors[d.key]) != "" {
			continue
		}
		for _, from := range d.from {
			if valid(from) {
				derived[d.key] = d.dark
				if light {
					derived[d.key] = d.light
				}
				break
			}
		}
	}
	var decls strings.Builder
	for _, t := range themeTokenOrder {
		if v, ok := derived[t.key]; ok {
			fmt.Fprintf(&decls, "%s:%s;", t.cssVar, v)
			continue
		}
		if !valid(t.key) {
			continue
		}
		fmt.Fprintf(&decls, "%s:%s;", t.cssVar, strings.TrimSpace(colors[t.key]))
	}
	// Filled buttons paint --color-primary-fill under --color-on-primary text.
	// A bundle that sets either color gets a fill measured against the pair
	// (theme_contrast.go), so no palette can push a button label below WCAG
	// AA. It is derived, never pinned: a pinned fill could break the guarantee.
	// The action gradient's end (--color-secondary-fill) is measured with that
	// pair too, so it is re-derived when the secondary changes as well.
	if valid("primary") || valid("on_primary") || valid("secondary") {
		primary, onPrimary, secondary := fleetPrimaryDefaults.primary, fleetPrimaryDefaults.onPrimary, fleetSecondaryDefault
		if valid("primary") {
			primary = strings.TrimSpace(colors["primary"])
		}
		if valid("on_primary") {
			onPrimary = strings.TrimSpace(colors["on_primary"])
		}
		if valid("secondary") {
			secondary = strings.TrimSpace(colors["secondary"])
		}
		f := derivePrimaryFill(primary, onPrimary)
		if valid("primary") || valid("on_primary") {
			fmt.Fprintf(&decls, "--color-primary-fill:%s;--color-primary-fill-hover:%s;--color-on-primary-fill:%s;", f.fill, f.hover, f.text)
		}
		g := deriveSecondaryFill(f, secondary)
		fmt.Fprintf(&decls, "--color-secondary-fill:%s;--color-secondary-fill-hover:%s;", g.fill, g.hover)
	}
	if decls.Len() == 0 {
		return
	}
	fmt.Fprintf(b, "%s{%s}", selector, decls.String())
}

// renderThemeCSS builds the brand stylesheet for a palette. The selectors are
// `html:root[data-theme="..."]` so the rules out-specify globals.css's
// `:root` / `:root[data-theme="..."]` blocks and win regardless of stylesheet
// load order — no @import ordering or !important needed.
func renderThemeCSS(colors clientconfig.BrandColors) string {
	var b strings.Builder
	b.WriteString("/* fleet brand theme (client-config bundle) */")
	writeThemeBlock(&b, `html:root[data-theme="light"]`, colors.Light, true)
	writeThemeBlock(&b, `html:root[data-theme="dark"]`, colors.Dark, false)
	return b.String()
}

// themeCSS serves the brand palette as text/css. Always 200 with valid CSS
// (just the comment header when no bundle / no colors) so it can never block
// paint of the shell that links it.
func (s *Server) themeCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	// Deployment-wide, non-secret branding; cacheable. Short max-age so a bundle
	// re-theme (operator restart) propagates promptly without a hard reload.
	w.Header().Set("Cache-Control", s.brandCacheControl())
	css := "/* fleet brand theme (client-config bundle) */"
	if colors, ok := s.brandColors(); ok {
		css = renderThemeCSS(colors)
	}
	_, _ = w.Write([]byte(css))
}

// brandImageCSP is the policy every brand image is served under: an SVG may
// style itself and nothing else.
const brandImageCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// brandLogoMaxBytes caps what /brand/logo will stream. A mark is a few KB; the
// cap exists so a bundle that points the field at a huge file degrades to
// fleet's own mark instead of shipping megabytes on every page load.
const brandLogoMaxBytes = 2 << 20 // 2 MiB

// brandShareImageMaxBytes caps /brand/share-image. Larger than the logo cap
// because the asset genuinely is: a 1280x640 unfurl card is hundreds of KB
// (fleet's own is ~700 KB) where a rail mark is a few. It is still capped —
// unfurl scrapers fetch it and some give up on slow responses, so an oversized
// card would break the share preview it exists to provide.
const brandShareImageMaxBytes = 5 << 20 // 5 MiB

// brandLogo serves the bundle's branding.logo file, or 404 when the bundle
// declares none — the web then falls back to fleet's own mark. Same trust class
// as /theme.css: a deployment-wide, non-secret brand asset, so the route is
// token-gated but identity-less (the pre-auth login shell may show it).
//
// clientconfig resolved and containment-checked the path at load
// (resolveBrandLogo), so this handler does no path arithmetic on request input —
// there is no request input. It re-stats only to fail soft if the file vanished
// under a running process.
func (s *Server) brandLogo(w http.ResponseWriter, r *http.Request) {
	if s.serveDemoLogo(w, r) {
		return
	}
	path := ""
	if s.clientConfig != nil {
		path = s.clientConfig.BrandLogoPath
	}
	s.serveBrandImage(w, r, path, "branding.logo", brandLogoMaxBytes)
}

// brandShareImage serves the bundle's branding.share_image — the og:image /
// twitter:image link-unfurl scrapers render for this deployment — or 404 when
// the bundle declares none, in which case the web falls back to fleet's own
// neutral card. Same trust class and same hardening as /brand/logo; unfurl
// scrapers are anonymous, so this must be reachable without a session.
func (s *Server) brandShareImage(w http.ResponseWriter, r *http.Request) {
	path := ""
	if s.clientConfig != nil {
		path = s.clientConfig.BrandShareImagePath
	}
	s.serveBrandImage(w, r, path, "branding.share_image", brandShareImageMaxBytes)
}

// brandLoadingLogo serves the bundle's branding.loading_logo, the animated SVG
// the chat shows while the assistant works, or 404 when the bundle declares
// none. The size cap is the one the load-time validator applied.
func (s *Server) brandLoadingLogo(w http.ResponseWriter, r *http.Request) {
	path := ""
	if s.clientConfig != nil {
		path = s.clientConfig.BrandLoadingLogoPath
	}
	s.serveBrandImage(w, r, path, "branding.loading_logo", clientconfig.BrandLoadingLogoMaxBytes)
}

// serveBrandImage streams a load-validated bundle image. field names the manifest
// key for log messages. An empty path means the bundle declared none — a 404, and
// the web falls back to fleet's own asset.
func (s *Server) serveBrandImage(w http.ResponseWriter, r *http.Request, path, field string, maxBytes int64) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if path == "" {
		http.NotFound(w, r)
		return
	}
	ctype := clientconfig.BrandLogoContentType(path)
	if ctype == "" {
		// Unreachable: load-time validation rejects an unknown extension. Fail
		// soft rather than guessing a type the browser would sniff.
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if info.Size() > maxBytes {
		logging.From(r.Context()).Warn("httpapi: theme asset exceeds the size cap; serving fleet's default asset instead", "field", field, "path", path, "size_bytes", info.Size(), "max_bytes", maxBytes)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	// An SVG mark is a document the browser will parse, and this route is
	// directly reachable. Bundle content is operator-authored (a bundle push is
	// already host code execution per SECURITY.md), so this is defense in depth,
	// not a trust boundary: nosniff pins the declared type, and the CSP means an
	// SVG carrying <script> still executes nothing if someone opens the URL
	// directly instead of via the <img> the shell renders.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", brandImageCSP)
	// Same short max-age as /theme.css: a re-theme (operator restart) propagates
	// promptly without a hard reload.
	w.Header().Set("Cache-Control", s.brandCacheControl())
	// G304: path is not request-derived — there is no request input on any of
	// these routes. It is Bundle.BrandLogoPath, Bundle.BrandShareImagePath or
	// Bundle.BrandLoadingLogoPath, all of which clientconfig.resolveBrandImage already containment-checked against
	// the bundle root (lexically via filepath.IsLocal, then again after
	// EvalSymlinks) at load time.
	f, err := os.Open(path) //nolint:gosec // see comment above
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), f)
}
