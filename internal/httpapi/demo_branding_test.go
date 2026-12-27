package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/store"
)

// demoFixture is a routed server in demo mode with a member and a viewer.
func demoFixture(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	srv := serverFixture(t)
	srv.demoBranding = newDemoBrandingStore(filepath.Join(t.TempDir(), demoBrandingDirName))
	srv.isMember = nil
	seedUser(t, srv.concreteStore(t), "member@x")
	seedUser(t, srv.concreteStore(t), "viewer@x")
	setRole(t, srv, "viewer@x", store.RoleViewer, "")
	return srv, srv.Routes()
}

func demoPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func uploadDemoLogo(t *testing.T, h http.Handler, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = mw.Close()
	req := httptest.NewRequestWithContext(asUser(context.Background(), "member@x"), http.MethodPost, "/demo-branding/logo", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func decodeDemo(t *testing.T, w *httptest.ResponseRecorder) demoBrandingResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got demoBrandingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func serve(h http.HandlerFunc) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x", nil))
	return w
}

// With FLEET_DEMO_MODE off the feature is not there: the routes answer 404 to
// anyone, and what /theme.css, /client-config and /brand/meta say is the
// bundle's, cached as ever.
func TestDemoBranding_OffIsAbsent(t *testing.T) {
	t.Parallel()
	srv := serverFixture(t)
	h := srv.Routes()
	for _, rt := range [][2]string{
		{http.MethodGet, "/demo-branding"}, {http.MethodPut, "/demo-branding"}, {http.MethodDelete, "/demo-branding"},
		{http.MethodPost, "/demo-branding/logo"}, {http.MethodDelete, "/demo-branding/logo"},
	} {
		if w := do(t, h, rt[0], rt[1], map[string]string{"app_name": "X"}, "a@x"); w.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", rt[0], rt[1], w.Code)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), rt[0], rt[1], nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("signed out: %s %s = %d, want 404", rt[0], rt[1], w.Code)
		}
	}

	bundle := &clientconfig.Bundle{Branding: clientconfig.Branding{AppName: "Acme", Colors: clientconfig.BrandColors{Dark: map[string]string{"primary": "#e6007e"}}}}
	s := &Server{cfg: &config.Config{}, clientConfig: bundle}
	theme := serve(s.themeCSS)
	if theme.Body.String() != renderThemeCSS(bundle.Branding.Colors) || theme.Header().Get("Cache-Control") != "public, max-age=300" {
		t.Errorf("theme.css changed: %v %s", theme.Header(), theme.Body)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{"client-config": serve(s.clientConfigHandler), "brand/meta": serve(s.brandMeta)} {
		for _, key := range []string{"demo_mode", "spinner_style", "theme_revision", "theme_url", "logo_url"} {
			if strings.Contains(w.Body.String(), key) {
				t.Errorf("%s has %s with demo mode off: %s", name, key, w.Body)
			}
		}
	}
}

func TestDemoBranding_NewFollowsConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if s := New(&config.Config{DataDir: dir}, nil, nil); s.demoBranding != nil {
		t.Error("demo store built with demo mode off")
	}
	if _, err := os.Stat(filepath.Join(dir, demoBrandingDirName)); !os.IsNotExist(err) {
		t.Errorf("demo-branding dir touched: %v", err)
	}
	if s := New(&config.Config{DataDir: dir, DemoMode: true}, nil, nil); s.demoBranding == nil || s.demoBranding.dir != filepath.Join(dir, demoBrandingDirName) {
		t.Errorf("store = %+v", s.demoBranding)
	}
	// No data dir: in memory, never relative to the working directory.
	s := New(&config.Config{DemoMode: true}, nil, nil)
	if _, err := s.demoBranding.update(func(st *demoBrandingState) error { st.AppName = "X"; return nil }); err != nil || s.demoBranding.get().AppName != "X" {
		t.Errorf("in-memory store: %v", err)
	}
	if _, err := os.Stat(demoBrandingFileName); !os.IsNotExist(err) {
		t.Errorf("wrote into the working directory: %v", err)
	}
}

// demoBundleFixture is demoFixture on a branded bundle with its own logo and
// animated mark.
func demoBundleFixture(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	srv, h := demoFixture(t)
	bundleLogo := filepath.Join(t.TempDir(), "mark.svg")
	if err := os.WriteFile(bundleLogo, []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.clientConfig = &clientconfig.Bundle{
		Branding:             clientconfig.Branding{AppName: "Elcano", LoginTitle: "Hi", ShareTitle: "Elcano share", Colors: clientconfig.BrandColors{Light: map[string]string{"accent": "rgb(1, 2, 3)"}}},
		BrandLogoPath:        bundleLogo,
		BrandLoadingLogoPath: bundleLogo,
	}
	return srv, h
}

func readClientConfig(t *testing.T, srv *Server) clientConfigResponse {
	t.Helper()
	var cc clientConfigResponse
	if err := json.Unmarshal(serve(srv.clientConfigHandler).Body.Bytes(), &cc); err != nil {
		t.Fatal(err)
	}
	return cc
}

// saveGlobex applies a rebrand and a logo: revision 2.
func saveGlobex(t *testing.T, h http.Handler) (logo []byte) {
	t.Helper()
	got := decodeDemo(t, do(t, h, http.MethodPut, "/demo-branding", map[string]string{
		"app_name": "  Globex\n ", "primary_color": "#FACC15", "light_bg": "#fefce8", "spinner_style": "ring",
	}, "member@x"))
	if got.Overrides.AppName != "Globex" || got.Overrides.PrimaryColor != "#facc15" || got.Revision != 1 {
		t.Fatalf("saved = %+v", got)
	}
	logo = demoPNG(t)
	got = decodeDemo(t, uploadDemoLogo(t, h, "whatever.txt", logo))
	if !got.HasLogo || got.LogoURL != "/api/brand/logo?v=2" {
		t.Fatalf("logo = %+v", got)
	}
	return logo
}

// checkGlobex asserts every surface shows what saveGlobex saved.
func checkGlobex(t *testing.T, srv *Server, logo []byte) {
	t.Helper()
	b := readClientConfig(t, srv).Branding
	want := clientConfigBranding{
		AppName: "Globex", ShareTitle: "Globex", LoginTitle: "Hi",
		LogoURL: "/api/brand/logo?v=2", SpinnerStyle: "ring", ThemeRevision: 2,
	}
	if b != want {
		t.Errorf("client-config = %+v, want %+v", b, want)
	}
	w, meta := getBrandMeta(t, srv)
	if meta.AppName != "Globex" || meta.ShareTitle != "Globex" || meta.LogoURL != want.LogoURL || meta.ThemeURL != "/api/theme?v=2" || meta.BackgroundLight != "#fefce8" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("brand/meta = %+v %v", meta, w.Header())
	}
	theme := serve(srv.themeCSS)
	if !strings.Contains(theme.Body.String(), "--color-primary:#facc15;") || theme.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("theme = %v %s", theme.Header(), theme.Body)
	}
	img := serve(srv.brandLogo)
	if img.Code != http.StatusOK || !bytes.Equal(img.Body.Bytes(), logo) {
		t.Errorf("logo = %d, %d bytes", img.Code, img.Body.Len())
	}
	for k, v := range map[string]string{
		"Content-Type": "image/png", "Cache-Control": "no-cache",
		"X-Content-Type-Options": "nosniff", "Content-Security-Policy": brandImageCSP,
	} {
		if img.Header().Get(k) != v {
			t.Errorf("logo %s = %q, want %q", k, img.Header().Get(k), v)
		}
	}
}

func TestDemoBranding_UntouchedIsTheBundle(t *testing.T) {
	t.Parallel()
	srv, h := demoBundleFixture(t)
	got := decodeDemo(t, do(t, h, http.MethodGet, "/demo-branding", nil, "member@x"))
	if !got.Enabled || got.HasLogo || got.Revision != 0 || got.LogoURL != "/api/brand/logo" || got.Defaults.AppName != "Elcano" || got.Defaults.AccentColor != "#010203" {
		t.Errorf("initial = %+v", got)
	}
	cc := readClientConfig(t, srv)
	if !cc.DemoMode || cc.Branding.AppName != "Elcano" || cc.Branding.LoadingLogoURL == "" || cc.Branding.ThemeRevision != 0 {
		t.Errorf("client-config = %+v", cc.Branding)
	}
	// A viewer is read-only here as everywhere.
	if w := do(t, h, http.MethodPut, "/demo-branding", map[string]string{"app_name": "X"}, "viewer@x"); w.Code != http.StatusForbidden {
		t.Errorf("viewer PUT = %d", w.Code)
	}
}

func TestDemoBranding_SavesAndSurvivesARestart(t *testing.T) {
	t.Parallel()
	srv, h := demoBundleFixture(t)
	logo := saveGlobex(t, h)
	checkGlobex(t, srv, logo)
	dir := srv.demoBranding.dir
	for _, name := range []string{demoBrandingFileName, "logo.png"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
	srv.demoBranding = newDemoBrandingStore(dir)
	checkGlobex(t, srv, logo)
}

func TestDemoBranding_RefusedChangeKeepsTheState(t *testing.T) {
	t.Parallel()
	srv, h := demoBundleFixture(t)
	logo := saveGlobex(t, h)
	for name, body := range map[string]map[string]string{
		"color":   {"primary_color": "red;}"},
		"spinner": {"spinner_style": "wobble"},
		"name":    {"app_name": strings.Repeat("é", 81)},
		"title":   {"login_title": strings.Repeat("a", 121)},
		"tagline": {"login_tagline": strings.Repeat("a", 241)},
	} {
		if w := do(t, h, http.MethodPut, "/demo-branding", body, "member@x"); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	checkGlobex(t, srv, logo)
}

func TestDemoBranding_ClearAndReset(t *testing.T) {
	t.Parallel()
	srv, h := demoBundleFixture(t)
	saveGlobex(t, h)

	// A field the body leaves out is kept; an empty one is cleared.
	got := decodeDemo(t, do(t, h, http.MethodPut, "/demo-branding", map[string]string{"light_bg": ""}, "member@x"))
	if got.Overrides.AppName != "Globex" || got.Overrides.LightBG != "" || got.Revision != 3 {
		t.Errorf("partial = %+v", got)
	}
	got = decodeDemo(t, do(t, h, http.MethodDelete, "/demo-branding/logo", nil, "member@x"))
	if got.HasLogo || got.LogoURL != "/api/brand/logo" || got.Overrides.AppName != "Globex" || got.Revision != 4 {
		t.Errorf("logo removed = %+v", got)
	}
	// The chosen spinner still wins over the bundle's animated mark.
	if readClientConfig(t, srv).Branding.LoadingLogoURL != "" {
		t.Error("the bundle's loading logo hides the chosen spinner")
	}
	if img := serve(srv.brandLogo); img.Body.String() != "<svg/>" || img.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("bundle logo not back: %v %s", img.Header(), img.Body)
	}

	got = decodeDemo(t, do(t, h, http.MethodDelete, "/demo-branding", nil, "member@x"))
	if got.Overrides != (demoOverrides{}) || got.Revision != 5 {
		t.Errorf("reset = %+v", got)
	}
	b := readClientConfig(t, srv).Branding
	if b.AppName != "Elcano" || b.LoadingLogoURL == "" || b.SpinnerStyle != "" {
		t.Errorf("after reset: %+v", b)
	}
	// The revision goes on counting, or a browser could reuse an old "?v=1".
	if st := newDemoBrandingStore(srv.demoBranding.dir).get(); st.Revision != 5 || st.demoOverrides != (demoOverrides{}) {
		t.Errorf("reloaded after reset = %+v", st)
	}
}

// The admin handlers `fleet demo-branding` reaches share the store with the
// browser's, and are as absent when demo mode is off.
func TestAdminDemoBranding(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: &config.Config{}}
	put := func() *httptest.ResponseRecorder {
		state, _ := s.AdminDemoBranding()
		w := httptest.NewRecorder()
		state(w, httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/admin/demo-branding", strings.NewReader(`{"app_name":"Globex"}`)))
		return w
	}
	if w := put(); w.Code != http.StatusNotFound {
		t.Errorf("demo mode off: %d", w.Code)
	}
	s.demoBranding = newDemoBrandingStore(filepath.Join(t.TempDir(), "d"))
	if got := decodeDemo(t, put()); got.Overrides.AppName != "Globex" {
		t.Errorf("%+v", got)
	}
	if !strings.Contains(serve(s.clientConfigHandler).Body.String(), "Globex") {
		t.Error("the change is not live")
	}
}

func TestDemoBranding_DamagedFilesFallBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(demoBrandingFileName, `{"app_name":`)
	if st := newDemoBrandingStore(dir).get(); st.AppName != "" {
		t.Errorf("%+v", st)
	}
	write(demoBrandingFileName, `{"app_name":"A","primary_color":"red;}"}`)
	if st := newDemoBrandingStore(dir).get(); st.PrimaryColor != "" {
		t.Errorf("unchecked color loaded: %+v", st)
	}
	write(demoBrandingFileName, `{"app_name":"A","logo_ext":"svg","revision":4}`)
	write("logo.svg", `<svg onload="x()"/>`)
	if st := newDemoBrandingStore(dir).get(); st.hasLogo() || st.AppName != "A" || st.Revision != 4 {
		t.Errorf("%+v", st)
	}
	write(demoBrandingFileName, `{"app_name":"A","logo_ext":"/../../etc/passwd"}`)
	if st := newDemoBrandingStore(dir).get(); st.hasLogo() || st.LogoExt != "" {
		t.Errorf("%+v", st)
	}
}

func TestDemoLogoUploadCap(t *testing.T) {
	t.Parallel()
	_, h := demoFixture(t)
	svg := func(size int) []byte {
		const head, tail = `<svg xmlns="http://www.w3.org/2000/svg"><!--`, `--></svg>`
		return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
	}
	if w := uploadDemoLogo(t, h, "a.svg", svg(demoLogoMaxBytes)); w.Code != http.StatusOK {
		t.Errorf("exactly 1 MiB: %d %s", w.Code, w.Body)
	}
	for _, size := range []int{demoLogoMaxBytes + 1, 3 * demoLogoMaxBytes} {
		if w := uploadDemoLogo(t, h, "a.svg", svg(size)); w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%d bytes: %d", size, w.Code)
		}
	}
	if w := uploadDemoLogo(t, h, "a.png", []byte("<!doctype html><p>hi")); w.Code != http.StatusBadRequest {
		t.Errorf("html as png: %d", w.Code)
	}
	if w := do(t, h, http.MethodPost, "/demo-branding/logo", map[string]string{"a": "b"}, "member@x"); w.Code != http.StatusBadRequest {
		t.Errorf("not multipart: %d", w.Code)
	}
}

func TestCheckDemoLogo(t *testing.T) {
	t.Parallel()
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	const ns = `xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	for name, c := range map[string]struct{ data, want string }{
		"png":  {string(demoPNG(t)), "png"},
		"jpeg": {jpg.String(), "jpg"},
		"webp": {"RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00", "webp"},
		"svg":  {`<svg ` + ns + `><path d="M0 0" fill="url(#g)"/><use xlink:href="#p"/></svg>`, "svg"},
		"exported svg": {"\xef\xbb\xbf" + `<?xml version="1.0" encoding="utf-8"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` +
			`<svg ` + ns + `><style>.a{fill:#fff}</style><image href="data:image/png;base64,AAAA"/><title>Conversion = on time</title></svg>`, "svg"},
	} {
		if ext, err := checkDemoLogo([]byte(c.data)); err != nil || ext != c.want {
			t.Errorf("%s: %q %v", name, ext, err)
		}
	}
	for name, body := range map[string]string{
		"script":             `<script>alert(1)</script>`,
		"prefixed script":    `<x:script xmlns:x="http://www.w3.org/2000/svg">alert(1)</x:script>`,
		"foreignObject":      `<foreignObject><p>hi</p></foreignObject>`,
		"iframe":             `<iframe/>`,
		"object":             `<object/>`,
		"embed":              `<embed/>`,
		"handler":            `<path onload="x()"/>`,
		"spaced handler":     "<path onClick\n = \"x()\"/>",
		"javascript href":    `<a href="javascript:x()"/>`,
		"entity javascript":  `<a href="java&#115;cript:x()"/>`,
		"newline javascript": `<a href="java&#10;script:x()"/>`,
		"vbscript":           `<a xlink:href="VBScript:x"/>`,
		"data html":          `<a href="data:text/html,x"/>`,
		"nested svg data":    `<image href="data:image/svg+xml,x"/>`,
		"external href":      `<image href="https://evil.example/x.png"/>`,
		"external xlink":     `<use xlink:href="http://evil.example/x#y"/>`,
		"protocol-relative":  `<image href="//evil.example/x.png"/>`,
		"animated href":      `<a><set attributeName="href" to="x"/></a>`,
		"style import":       `<style>@import "https://evil.example/x.css";</style>`,
		"style url":          `<style>a{fill:url( 'https://evil.example/x')}</style>`,
		"style attribute":    `<path style="background:url(https://evil.example/x)"/>`,
		"stylesheet pi":      `<?xml-stylesheet href="https://evil.example/x.css"?>`,
	} {
		if _, err := checkDemoLogo([]byte(`<svg ` + ns + `>` + body + `</svg>`)); err == nil || err.Error() != errDemoLogoUnsafe.Error() {
			t.Errorf("%s: %v, want it refused as unsafe", name, err)
		}
	}
	for name, data := range map[string]string{
		"empty": "", "text": "hello", "html": "<html/>", "broken svg": "<svg><g></svg>", "gif": "GIF89a\x01\x00\x01\x00\x00\x00\x00",
		"entities": `<!DOCTYPE svg [<!ENTITY a "x">]><svg/>`,
	} {
		if _, err := checkDemoLogo([]byte(data)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Whatever color a presenter picks, button labels stay readable (WCAG AA) in
// both themes, and the bundle's pinned variants of its old primary go.
func TestDemoPalette(t *testing.T) {
	t.Parallel()
	declared := func(css, name string) string {
		m := regexp.MustCompile(regexp.QuoteMeta(name) + `:([^;]+);`).FindStringSubmatch(css)
		if m == nil {
			return ""
		}
		return m[1]
	}
	base := clientconfig.BrandColors{
		Light: map[string]string{"primary": "#e6007e", "primary_hover": "#a4005a", "switch_knob_on": "#a4005a", "background": "#fafafa"},
		Dark:  map[string]string{"primary": "#e6007e", "link": "#e6007e", "secondary": "#123456"},
	}
	for primary, onPrimary := range map[string]string{
		"#facc15": "#111827", "#22d3ee": "#111827", "#a3e635": "#111827", "#ffffff": "#111827",
		"#1d4ed8": "#ffffff", "#000000": "#ffffff", "#7272ab": "#ffffff", "#dc2626": "#ffffff",
	} {
		got := demoOverrides{PrimaryColor: primary, AccentColor: "#0ea5e9", DarkBG: "#020617"}.overlayColors(base)
		css := renderThemeCSS(got)
		light, dark, ok := strings.Cut(css, `html:root[data-theme="dark"]`)
		if !ok || !strings.Contains(light, `data-theme="light"`) {
			t.Fatalf("%s: a mode is missing: %s", primary, css)
		}
		for mode, block := range map[string]string{"light": light, "dark": dark} {
			if got := declared(block, "--color-on-primary"); got != onPrimary {
				t.Errorf("%s %s: on-primary %s, want %s", primary, mode, got, onPrimary)
			}
			label, ok := parseCSSColor(declared(block, "--color-on-primary-fill"))
			if !ok {
				t.Fatalf("%s %s: no label color in %s", primary, mode, block)
			}
			for _, name := range []string{"--color-primary-fill", "--color-primary-fill-hover", "--color-secondary-fill", "--color-secondary-fill-hover"} {
				fill, ok := parseCSSColor(declared(block, name))
				if !ok || contrast(label, fill) < primaryFillMinContrast {
					t.Errorf("%s %s: %s is %.2f:1", primary, mode, name, contrast(label, fill))
				}
			}
			if strings.Contains(block, "#e6007e") || strings.Contains(block, "#a4005a") {
				t.Errorf("%s %s: the bundle's old primary is left: %s", primary, mode, block)
			}
			if declared(block, "--color-accent") != "#0ea5e9" || declared(block, "--color-link") != "var(--color-accent)" {
				t.Errorf("%s %s: accent missing: %s", primary, mode, block)
			}
		}
		if got.Light["secondary"] != "#0ea5e9" || got.Dark["secondary"] != "#123456" {
			t.Errorf("secondary = %q / %q", got.Light["secondary"], got.Dark["secondary"])
		}
		if got.Light["background"] != "#fafafa" || got.Dark["background"] != "#020617" {
			t.Errorf("backgrounds = %q / %q", got.Light["background"], got.Dark["background"])
		}
	}
	if base.Light["primary"] != "#e6007e" || base.Light["primary_hover"] != "#a4005a" || base.Dark["accent"] != "" {
		t.Error("the bundle's own palette was written to")
	}
	if css := renderThemeCSS(demoOverrides{}.overlayColors(base)); css != renderThemeCSS(base) {
		t.Errorf("no overrides must render the bundle's palette: %s", css)
	}
}
