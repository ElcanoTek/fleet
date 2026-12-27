package httpapi

// demo_branding.go is demo mode's live rebrand (FLEET_DEMO_MODE, docs/BRANDING.md
// "Demo mode"): a presenter puts a prospect's name, logo, colors and spinner on
// a dedicated demo box from Settings → Branding, and takes them off again.
//
// The overrides sit on top of the client bundle and never change it. They are
// applied where the bundle's branding is read (/client-config, /brand/meta,
// /theme.css, /brand/logo), each through a helper here that does nothing when
// Server.demoBranding is nil — which it is whenever demo mode is off.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
)

const (
	demoBrandingDirName  = "demo-branding"
	demoBrandingFileName = "branding.json"

	demoAppNameMaxRunes      = 80
	demoLoginTitleMaxRunes   = 120
	demoLoginTaglineMaxRunes = 240

	// demoLogoMaxBytes caps the image; the request may be larger by the
	// multipart framing around it.
	demoLogoMaxBytes      = 1 << 20
	demoLogoBodyOverhead  = 64 << 10
	demoLogoFormField     = "file"
	demoOnPrimaryLight    = "#ffffff"
	demoOnPrimaryDark     = "#111827"
	demoOnPrimaryMaxLight = 0.35 // luminance under which white text is used
)

// Refusals of a branding change. They are errors.New values so the browser's
// message catalog holds them (docs/LOCALIZATION.md).
var (
	errDemoAppNameLong      = errors.New("the app name is too long (80 characters at most)")
	errDemoLoginTitleLong   = errors.New("the sign-in title is too long (120 characters at most)")
	errDemoLoginTaglineLong = errors.New("the sign-in tagline is too long (240 characters at most)")
	errDemoSpinner          = errors.New("unknown spinner style")
	errDemoColor            = errors.New("a color must look like #1a2b3c")
	errDemoLogoMissing      = errors.New("no logo file was sent")
	errDemoLogoTooLarge     = errors.New("the logo is larger than 1 MB")
	errDemoLogoType         = errors.New("the logo must be a PNG, JPEG, WebP or SVG image")
	errDemoLogoUnsafe       = errors.New("this SVG has scripts, embedded pages or links to other sites; export it as a plain SVG or use a PNG")
)

// demoOverrides is what a presenter changed; an empty field means the bundle's
// own value stands.
type demoOverrides struct {
	AppName      string `json:"app_name"`
	LoginTitle   string `json:"login_title"`
	LoginTagline string `json:"login_tagline"`
	SpinnerStyle string `json:"spinner_style"`
	PrimaryColor string `json:"primary_color"`
	AccentColor  string `json:"accent_color"`
	LightBG      string `json:"light_bg"`
	DarkBG       string `json:"dark_bg"`
}

// demoBrandingState is one immutable state of the rebrand; it is also the
// shape of branding.json (the logo bytes are a file beside it).
type demoBrandingState struct {
	demoOverrides
	// LogoExt names the stored logo.<ext>, "" for none.
	LogoExt string `json:"logo_ext,omitempty"`
	// Revision grows on every change, resets included, and is never reused, so
	// "?v=<revision>" always addresses the newest image and palette.
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`

	logo []byte
}

func (st demoBrandingState) hasLogo() bool { return len(st.logo) > 0 }

func (st demoBrandingState) logoURL() string {
	return fmt.Sprintf("%s?v=%d", brandLogoWebPath, st.Revision)
}

var demoHexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// normalize trims and checks every field.
func (o demoOverrides) normalize() (demoOverrides, error) {
	line := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s))
	}
	o.AppName, o.LoginTitle, o.LoginTagline = line(o.AppName), line(o.LoginTitle), line(o.LoginTagline)
	switch {
	case utf8.RuneCountInString(o.AppName) > demoAppNameMaxRunes:
		return o, errDemoAppNameLong
	case utf8.RuneCountInString(o.LoginTitle) > demoLoginTitleMaxRunes:
		return o, errDemoLoginTitleLong
	case utf8.RuneCountInString(o.LoginTagline) > demoLoginTaglineMaxRunes:
		return o, errDemoLoginTaglineLong
	}
	switch o.SpinnerStyle {
	case "", "ring", "halo", "pulse", "orbit":
	default:
		return o, errDemoSpinner
	}
	for _, c := range []*string{&o.PrimaryColor, &o.AccentColor, &o.LightBG, &o.DarkBG} {
		*c = strings.ToLower(strings.TrimSpace(*c))
		if *c != "" && !demoHexColorRe.MatchString(*c) {
			return o, errDemoColor
		}
	}
	return o, nil
}

// demoBrandingStore owns the rebrand: in memory for reads, and in dir (when it
// has one) so it survives a restart.
type demoBrandingStore struct {
	dir string // "" keeps everything in memory (tests)

	mu    sync.RWMutex
	state demoBrandingState
}

// newDemoBrandingStore loads what dir holds. A damaged file is logged and
// ignored: a demo box that starts with its own branding beats one that does
// not start.
func newDemoBrandingStore(dir string) *demoBrandingStore {
	d := &demoBrandingStore{dir: dir}
	if dir == "" {
		return d
	}
	st, err := loadDemoBranding(dir)
	if err != nil {
		slog.Warn("demo branding: stored branding could not be read; starting from the bundle's", "dir", dir, "err", err)
		return d
	}
	d.state = st
	return d
}

func loadDemoBranding(dir string) (demoBrandingState, error) {
	var st demoBrandingState
	raw, err := os.ReadFile(filepath.Join(dir, demoBrandingFileName)) //nolint:gosec // G304: a fixed name under the operator's data dir
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return demoBrandingState{}, err
	}
	if st.demoOverrides, err = st.normalize(); err != nil {
		return demoBrandingState{}, err
	}
	if st.LogoExt == "" {
		return st, nil
	}
	// The name and the bytes are checked again: neither is trusted for having
	// been on disk.
	logo, err := readDemoLogo(dir, st.LogoExt)
	if err != nil {
		slog.Warn("demo branding: stored logo could not be read; showing the bundle's", "dir", dir, "err", err)
		st.LogoExt = ""
		return st, nil
	}
	st.logo = logo
	return st, nil
}

func readDemoLogo(dir, ext string) ([]byte, error) {
	if _, ok := demoLogoTypes[ext]; !ok {
		return nil, errDemoLogoType
	}
	f, err := os.Open(filepath.Join(dir, "logo."+ext)) //nolint:gosec // G304: ext is one of demoLogoTypes
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, demoLogoMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > demoLogoMaxBytes {
		return nil, errDemoLogoTooLarge
	}
	found, err := checkDemoLogo(data)
	if err != nil {
		return nil, err
	}
	if found != ext {
		return nil, errDemoLogoType
	}
	return data, nil
}

func (d *demoBrandingStore) get() demoBrandingState {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.state
}

// update applies change to a copy of the state, stores it under the next
// revision and returns it. Nothing changes when change or the write fails.
func (d *demoBrandingStore) update(change func(*demoBrandingState) error) (demoBrandingState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next := d.state
	if err := change(&next); err != nil {
		return d.state, err
	}
	next.Revision++
	next.UpdatedAt = time.Now().UTC()
	if err := d.persist(next); err != nil {
		return d.state, err
	}
	d.state = next
	return next, nil
}

// persist writes the logo first and branding.json, which names it, last. The
// logo files it no longer names go afterwards, best effort: nothing reads them.
func (d *demoBrandingStore) persist(st demoBrandingState) error {
	if d.dir == "" {
		return nil
	}
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	if st.hasLogo() && !bytes.Equal(st.logo, d.state.logo) {
		if err := writeFileAtomic(d.dir, "logo."+st.LogoExt, st.logo); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(d.dir, demoBrandingFileName, raw); err != nil {
		return err
	}
	for ext := range demoLogoTypes {
		if ext != st.LogoExt {
			_ = os.Remove(filepath.Join(d.dir, "logo."+ext))
		}
	}
	return nil
}

// writeFileAtomic replaces dir/name through a temporary file and a rename.
// os.CreateTemp makes the file 0600.
func writeFileAtomic(dir, name string, data []byte) (err error) {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// ── The overlay on the bundle's branding ───────────────────────────────────

// brandCacheControl is how long a brand asset may be cached: a bundle's
// changes only at a restart, a demo box's at any moment.
func (s *Server) brandCacheControl() string {
	if s.demoBranding != nil {
		return "no-cache"
	}
	return "public, max-age=300"
}

// brandColors is the palette /theme.css renders, and whether there is any
// source for one.
func (s *Server) brandColors() (clientconfig.BrandColors, bool) {
	var colors clientconfig.BrandColors
	if s.clientConfig != nil {
		colors = s.clientConfig.Branding.Colors
	}
	if s.demoBranding != nil {
		return s.demoBranding.get().overlayColors(colors), true
	}
	return colors, s.clientConfig != nil
}

// overlayColors is base with the presenter's few colors on top. base is the
// bundle's own maps and is never written to.
func (o demoOverrides) overlayColors(base clientconfig.BrandColors) clientconfig.BrandColors {
	mode := func(src map[string]string, background string) map[string]string {
		out := maps.Clone(src)
		if out == nil {
			out = map[string]string{}
		}
		if o.PrimaryColor != "" {
			onPrimary := demoOnPrimary(o.PrimaryColor)
			out["primary"] = o.PrimaryColor
			out["on_primary"] = onPrimary
			// Not derived by renderThemeCSS: left alone, it stays the old hue.
			out["primary_hover"] = derivePrimaryFill(o.PrimaryColor, onPrimary).hover
			// Tokens the bundle pinned to its own primary; unset, they are
			// derived from the new one (pickerDerivations).
			for _, key := range []string{"accent_strong", "on_accent_strong", "switch_knob_on", "match_bg"} {
				delete(out, key)
			}
		}
		if o.AccentColor != "" {
			out["accent"] = o.AccentColor
			if strings.TrimSpace(out["secondary"]) == "" {
				out["secondary"] = o.AccentColor
			}
			for _, key := range []string{"link", "icon_tile"} {
				delete(out, key)
			}
		}
		if background != "" {
			out["background"] = background
		}
		return out
	}
	return clientconfig.BrandColors{Light: mode(base.Light, o.LightBG), Dark: mode(base.Dark, o.DarkBG)}
}

// demoOnPrimary is the text color for a primary: white on a dark one, near
// black on a light one (yellow, lime, cyan).
func demoOnPrimary(primary string) string {
	if c, ok := parseCSSColor(primary); ok && luminance(c) >= demoOnPrimaryMaxLight {
		return demoOnPrimaryDark
	}
	return demoOnPrimaryLight
}

func overlayString(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

// applyDemoClientConfig puts the rebrand on /client-config.
func (s *Server) applyDemoClientConfig(resp *clientConfigResponse) {
	if s.demoBranding == nil {
		return
	}
	st := s.demoBranding.get()
	resp.DemoMode = true
	b := &resp.Branding
	overlayString(&b.AppName, st.AppName)
	overlayString(&b.ShareTitle, st.AppName)
	overlayString(&b.LoginTitle, st.LoginTitle)
	overlayString(&b.LoginTagline, st.LoginTagline)
	b.SpinnerStyle = st.SpinnerStyle
	b.ThemeRevision = st.Revision
	if st.hasLogo() {
		b.LogoURL = st.logoURL()
	}
	// The bundle's animated mark would win over both the prospect's logo and
	// the chosen spinner.
	if st.hasLogo() || st.SpinnerStyle != "" {
		b.LoadingLogoURL = ""
	}
}

// applyDemoBrandMeta puts it on /brand/meta, which the sign-in page, the tab
// title and link previews are rendered from.
func (s *Server) applyDemoBrandMeta(resp *brandMetaResponse) {
	if s.demoBranding == nil {
		return
	}
	st := s.demoBranding.get()
	overlayString(&resp.AppName, st.AppName)
	// As a bundle's does by default, the share title follows the app name; the
	// bundle's own would put another company's name in the prospect's preview.
	overlayString(&resp.ShareTitle, st.AppName)
	overlayString(&resp.LoginTitle, st.LoginTitle)
	overlayString(&resp.LoginTagline, st.LoginTagline)
	overlayString(&resp.BackgroundLight, st.LightBG)
	overlayString(&resp.BackgroundDark, st.DarkBG)
	if st.hasLogo() {
		resp.LogoURL = st.logoURL()
	}
	if st.Revision > 0 {
		resp.ThemeURL = fmt.Sprintf("/api/theme?v=%d", st.Revision)
	}
}

// serveDemoLogo answers /brand/logo with the uploaded logo, or reports false
// when there is none.
func (s *Server) serveDemoLogo(w http.ResponseWriter, r *http.Request) bool {
	if s.demoBranding == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	st := s.demoBranding.get()
	if !st.hasLogo() {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", demoLogoTypes[st.LogoExt])
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", brandImageCSP)
	h.Set("Cache-Control", s.brandCacheControl())
	h.Set("ETag", fmt.Sprintf(`"demo-%d"`, st.Revision))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(st.logo))
	return true
}

// ── Endpoints ──────────────────────────────────────────────────────────────

type demoBrandingResponse struct {
	Enabled   bool          `json:"enabled"`
	Overrides demoOverrides `json:"overrides"`
	// Defaults is what each field falls back to: the bundle's value, and "" for
	// a color the bundle leaves to fleet's own palette.
	Defaults demoOverrides `json:"defaults"`
	HasLogo  bool          `json:"has_logo"`
	// LogoURL is the mark in use: the uploaded one, else the bundle's, else ""
	// (fleet's own).
	LogoURL  string `json:"logo_url"`
	Revision int64  `json:"revision"`
}

func (s *Server) demoBrandingBody(st demoBrandingState) demoBrandingResponse {
	b := clientconfig.DefaultBranding()
	logoURL := ""
	if s.clientConfig != nil {
		b = s.clientConfig.Branding
		if s.clientConfig.BrandLogoPath != "" {
			logoURL = brandLogoWebPath
		}
	}
	if st.hasLogo() {
		logoURL = st.logoURL()
	}
	// The page's color inputs take #rrggbb only, so any other bundle color is
	// reported in that form.
	hex := func(v string) string {
		c, ok := parseCSSColor(v)
		if !ok {
			return ""
		}
		return hexOf(c)
	}
	either := func(key string) string {
		if v := hex(b.Colors.Light[key]); v != "" {
			return v
		}
		return hex(b.Colors.Dark[key])
	}
	return demoBrandingResponse{
		Enabled:   true,
		Overrides: st.demoOverrides,
		Defaults: demoOverrides{
			AppName: b.AppName, LoginTitle: b.LoginTitle, LoginTagline: b.LoginTagline,
			PrimaryColor: either("primary"), AccentColor: either("accent"),
			LightBG: hex(b.Colors.Light["background"]), DarkBG: hex(b.Colors.Dark["background"]),
		},
		HasLogo:  st.hasLogo(),
		LogoURL:  logoURL,
		Revision: st.Revision,
	}
}

// demoModeOnly answers 404 when demo mode is off, before anything else looks
// at the request.
func (s *Server) demoModeOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.demoBranding == nil {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// AdminDemoBranding returns the /demo-branding and /demo-branding/logo handlers
// for the orchestrator's admin routes, which `fleet demo-branding` calls. The
// caller authenticates; demo mode is still checked here.
func (s *Server) AdminDemoBranding() (state, logo http.HandlerFunc) {
	return s.demoModeOnly(http.HandlerFunc(s.handleDemoBranding)).ServeHTTP,
		s.demoModeOnly(http.HandlerFunc(s.handleDemoBrandingLogo)).ServeHTTP
}

// finishDemoBranding answers a change: the new state, a 400 for a refusal, or
// an internal error.
func (s *Server) finishDemoBranding(w http.ResponseWriter, r *http.Request, st demoBrandingState, err error) {
	for _, refusal := range []error{errDemoAppNameLong, errDemoLoginTitleLong, errDemoLoginTaglineLong, errDemoSpinner, errDemoColor} {
		if errors.Is(err, refusal) {
			http.Error(w, refusal.Error(), http.StatusBadRequest)
			return
		}
	}
	if err != nil {
		writeInternalErrorFromHelper(w, r, err)
		return
	}
	writeJSON(w, r, s.demoBrandingBody(st))
}

// demoOverridesPatch is the PUT body: a field left out keeps its value, and an
// empty one goes back to the bundle's.
type demoOverridesPatch struct {
	AppName      *string `json:"app_name"`
	LoginTitle   *string `json:"login_title"`
	LoginTagline *string `json:"login_tagline"`
	SpinnerStyle *string `json:"spinner_style"`
	PrimaryColor *string `json:"primary_color"`
	AccentColor  *string `json:"accent_color"`
	LightBG      *string `json:"light_bg"`
	DarkBG       *string `json:"dark_bg"`
}

func (p demoOverridesPatch) apply(o demoOverrides) demoOverrides {
	set := func(dst, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&o.AppName, p.AppName)
	set(&o.LoginTitle, p.LoginTitle)
	set(&o.LoginTagline, p.LoginTagline)
	set(&o.SpinnerStyle, p.SpinnerStyle)
	set(&o.PrimaryColor, p.PrimaryColor)
	set(&o.AccentColor, p.AccentColor)
	set(&o.LightBG, p.LightBG)
	set(&o.DarkBG, p.DarkBG)
	return o
}

// handleDemoBranding is /demo-branding: GET the state, PUT fields, DELETE to
// go back to the bundle's branding (logo included).
func (s *Server) handleDemoBranding(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, r, s.demoBrandingBody(s.demoBranding.get()))
	case http.MethodPut:
		var patch demoOverridesPatch
		if !decodeJSONBody(w, r, &patch) {
			return
		}
		st, err := s.demoBranding.update(func(st *demoBrandingState) (err error) {
			st.demoOverrides, err = patch.apply(st.demoOverrides).normalize()
			return err
		})
		s.finishDemoBranding(w, r, st, err)
	case http.MethodDelete:
		st, err := s.demoBranding.update(func(st *demoBrandingState) error {
			*st = demoBrandingState{Revision: st.Revision}
			return nil
		})
		s.finishDemoBranding(w, r, st, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleDemoBrandingLogo is /demo-branding/logo: POST a multipart "file",
// DELETE to go back to the bundle's logo.
func (s *Server) handleDemoBrandingLogo(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		data, ext, err := readDemoLogoUpload(w, r)
		if err != nil {
			if errors.Is(err, errDemoLogoTooLarge) {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		st, err := s.demoBranding.update(func(st *demoBrandingState) error {
			st.logo, st.LogoExt = data, ext
			return nil
		})
		s.finishDemoBranding(w, r, st, err)
	case http.MethodDelete:
		st, err := s.demoBranding.update(func(st *demoBrandingState) error {
			st.logo, st.LogoExt = nil, ""
			return nil
		})
		s.finishDemoBranding(w, r, st, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// readDemoLogoUpload returns the checked image and its type. Every error it
// returns is one of the errDemoLogo refusals.
func readDemoLogoUpload(w http.ResponseWriter, r *http.Request) ([]byte, string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, demoLogoMaxBytes+demoLogoBodyOverhead)
	if err := r.ParseMultipartForm(demoLogoMaxBytes + demoLogoBodyOverhead); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, "", errDemoLogoTooLarge
		}
		return nil, "", errDemoLogoMissing
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	f, _, err := r.FormFile(demoLogoFormField)
	if err != nil {
		return nil, "", errDemoLogoMissing
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, demoLogoMaxBytes+1))
	if err != nil || len(data) == 0 {
		return nil, "", errDemoLogoMissing
	}
	if len(data) > demoLogoMaxBytes {
		return nil, "", errDemoLogoTooLarge
	}
	ext, err := checkDemoLogo(data)
	return data, ext, err
}
