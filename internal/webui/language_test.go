package webui

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/websession"
)

func TestRequestLanguage(t *testing.T) {
	for _, tc := range []struct{ query, cookie, want string }{
		{"es-MX", "pt", "es"}, {"", "pt-BR", "pt"}, {"sv", "es", "es"},
		{"de-DE", "", "de"}, {"fr-CA", "en", "fr"}, {"", "it-IT", "it"},
		{"hi-IN", "", "hi"}, {"bn_BD", "", "bn"}, {"uk-UA", "en", "uk"},
		{"zh-CN", "", "zh"}, {"ja-JP", "en", "ja"}, {"", "ko-KR", "ko"},
		{"ru-RU", "", "ru"}, {"ar-SA", "en", "ar"}, {"he-IL", "", "he"}, {"iw-IL", "", "he"}, {"", "iw", "he"},
		{"pl-PL", "", "pl"}, {"nl-BE", "en", "nl"}, {"", "tr-TR", "tr"},
		{"", "", ""}, {"-", "_", ""}, {" ", "", ""}, {"en", "es", "en"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/?lang="+url.QueryEscape(tc.query), nil)
		if tc.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "elcano_language", Value: tc.cookie})
		}
		if got := requestLanguage(r); got != tc.want {
			t.Errorf("query=%q cookie=%q: got %q, want %q", tc.query, tc.cookie, got, tc.want)
		}
	}
}

func TestOIDCStartPassesLanguageWithoutChangingRedirect(t *testing.T) {
	idp := newFakeIDP(t)
	e := oidcEnv(t, idp)
	res := e.do(req("GET", "/api/auth/oidc/start?lang=pt-BR", ""))
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Query().Get("ui_locales") != "pt" || loc.Query().Get("redirect_uri") != testOrigin+"/api/auth/oidc/callback" {
		t.Fatalf("unexpected authorization parameters: %v", loc.Query())
	}
	if loc.Query().Get("state") == "" || loc.Query().Get("nonce") == "" || loc.Query().Get("code_challenge") == "" {
		t.Fatal("OIDC protections missing")
	}
}

func TestPageLanguageMatchesBrowserAndExplicitPreference(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/help", nil)
	r.Header.Set("Accept-Language", "pt-BR,pt;q=0.9,en;q=0.8")
	if got := pageLanguage(r); got != "pt" {
		t.Fatalf("browser language = %q", got)
	}
	r.AddCookie(&http.Cookie{Name: "elcano_language", Value: "es"})
	if got := pageLanguage(r); got != "es" {
		t.Fatalf("saved language = %q", got)
	}
	r.URL.RawQuery = "lang=en"
	if got := pageLanguage(r); got != "en" {
		t.Fatalf("explicit language = %q", got)
	}
}

func TestAcceptLanguagePreferenceListAndQualityOrder(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   string
	}{
		{"cs-CZ,uk-UA;q=0.9,en-US;q=0.8", "uk"},
		{"sv-SE,pl-PL;q=0.8,nl-NL;q=0.9", "nl"},
		{"sv-SE,tr-TR;q=0.7", "tr"},
		{"sv-SE,ru-RU;q=0.8,ar-EG;q=0.9", "ar"},
		{"sv-SE,iw-IL;q=0.7", "he"},
		{"de-DE;q=0,he-IL;q=0.5", "he"},
		{"fr-FR;q=invalid,ru;q=0.6", "ru"},
		{"sv-SE,no-NO;q=0.9", "en"},
		{"", "en"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/help", nil)
		if tc.header != "" {
			r.Header.Set("Accept-Language", tc.header)
		}
		if got := pageLanguage(r); got != tc.want {
			t.Errorf("Accept-Language=%q: got %q, want %q", tc.header, got, tc.want)
		}
	}
}

func TestLanguageDirAndRenderedHTMLDir(t *testing.T) {
	for _, tc := range []struct {
		lang string
		dir  string
	}{
		{"en", "ltr"},
		{"ru", "ltr"},
		{"ar", "rtl"},
		{"he", "rtl"},
		{"iw", "rtl"},
	} {
		if got := languageDir(tc.lang); got != tc.dir {
			t.Errorf("languageDir(%q) = %q, want %q", tc.lang, got, tc.dir)
		}
	}
	e := newTestEnv(t)
	if err := e.g.spa.setIndex(strings.Replace(testIndexHTML, "<html>", `<html lang="en">`, 1)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"lang=ar", `<html lang="ar" dir="rtl">`},
		{"lang=he", `<html lang="he" dir="rtl">`},
		{"lang=iw", `<html lang="he" dir="rtl">`},
		{"lang=ru", `<html lang="ru" dir="ltr">`},
	} {
		page := e.do(req("GET", "/login?"+tc.query, ""))
		body := readBody(t, page)
		if !strings.Contains(body, tc.want) {
			t.Errorf("%s: rendered HTML missing %q (got status %d)", tc.query, tc.want, page.StatusCode)
		}
	}
}

func TestPublicMetadataLocalizationDoesNotMutateCachedBranding(t *testing.T) {
	b := Branding{AppName: "Example", ShareTitle: "Welcome", ShareDescription: "About", Localizations: map[string]map[string]string{
		"es": {"Welcome": "Bienvenido", "About": "Información"},
		"pt": {"Welcome": "Boas-vindas", "About": "Informações"},
	}}
	es := localizedBranding(b, "es")
	pt := localizedBranding(b, "pt")
	if es.ShareTitle != "Bienvenido" || pt.ShareDescription != "Informações" || b.ShareTitle != "Welcome" {
		t.Fatal("public metadata language crossed requests")
	}
	if localizedPageTitle("Chat guide", "es") != "Guía del chat" || localizedPageTitle("Customer title", "pt") != "Customer title" {
		t.Fatal("owned titles must translate without changing arbitrary titles")
	}
	for _, lang := range []string{"de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"} {
		if localizedPageTitle("Chat guide", lang) == "Chat guide" {
			t.Fatalf("expected localized Chat guide title for %s", lang)
		}
		fb := localizedBranding(Branding{LoginTitle: "Welcome aboard."}, lang)
		if fb.LoginTitle == "Welcome aboard." {
			t.Fatalf("expected localized fallback branding for %s", lang)
		}
	}
}

func TestSilentLoginRetainsExplicitLanguage(t *testing.T) {
	e := newTestEnv(t, withOIDC(&OIDCConfig{Issuer: "https://idp.example", ClientID: "fleet", ClientSecret: "s", AutoStart: true}))
	res := e.do(req("GET", "/login?lang=pt", ""))
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/api/auth/oidc/start" || loc.Query().Get("silent") != "1" || loc.Query().Get("lang") != "pt" {
		t.Fatalf("language lost during silent sign-in: %s", loc)
	}
}

func TestAutomaticLoginRetainsChoiceAcrossEveryCallback(t *testing.T) {
	for _, outcome := range []string{"success", "silent", "denied", "invalid-state"} {
		t.Run(outcome, func(t *testing.T) {
			idp := newFakeIDP(t)
			e := oidcEnv(t, idp)
			e.g.cfg.OIDC.AutoStart = true
			if err := e.g.spa.setIndex(strings.Replace(testIndexHTML, "<html>", `<html lang="en">`, 1)); err != nil {
				t.Fatal(err)
			}
			e.chat.respond = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"session_epoch":"ext-1"}`) }
			// The explicit URL must win over an existing English preference, even
			// though automatic SSO leaves before any client-side code can run.
			oldChoice := func(r *http.Request) *http.Request { return withCookie(r, "elcano_language", "en") }
			first := e.do(oldChoice(req("GET", "/?lang=pt-BR", "")))
			if first.Header.Get("Location") != testOrigin+"/login?lang=pt" {
				t.Fatal(first.Header.Get("Location"))
			}
			login := e.do(oldChoice(req("GET", first.Header.Get("Location"), "")))
			start := e.do(oldChoice(req("GET", login.Header.Get("Location"), "")))
			authorize, err := url.Parse(start.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			q := authorize.Query()
			if q.Get("ui_locales") != "pt" || q.Get("redirect_uri") != testOrigin+"/api/auth/oidc/callback" || q.Get("prompt") != "none" {
				t.Fatal(q)
			}
			callbackQuery := url.Values{"code": {"locale-code"}, "state": {q.Get("state")}}
			wantPath, wantCode := "/", ""
			switch outcome {
			case "silent":
				callbackQuery = url.Values{"error": {"login_required"}}
				wantPath, wantCode = "/login", "sso"
			case "denied":
				callbackQuery = url.Values{"error": {"access_denied"}}
				wantPath, wantCode = "/login", "e"
			case "invalid-state":
				callbackQuery.Set("state", "mismatched")
				wantPath, wantCode = "/login", "e"
			}
			callback := oldChoice(req("GET", "/api/auth/oidc/callback?"+callbackQuery.Encode(), ""))
			cookies := forwardLocaleTransaction(t, start, callback, q)
			idp.idClaims = map[string]any{"iss": idp.srv.URL, "aud": "client-123", "exp": float64(time.Now().Add(time.Hour).Unix()), "nonce": q.Get("nonce"), "email": "person@example.com", "sub": "account-123"}
			result := e.do(callback)
			landing, err := url.Parse(result.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if result.StatusCode != http.StatusSeeOther || landing.Path != wantPath || landing.Query().Get("lang") != "pt" || (wantCode != "" && landing.Query().Get(wantCode) == "") {
				t.Fatal(landing, result.StatusCode)
			}
			cleared := false
			session := ""
			for _, c := range result.Cookies() {
				if c.Name == oidcLanguageCookie {
					cleared = c.Value == "" && c.MaxAge < 0
				}
				if c.Name == websession.CookieName {
					session = c.Value
				}
			}
			if !cleared {
				t.Fatal("temporary language was not cleared")
			}
			if outcome != "success" {
				if session != "" {
					t.Fatal("failed authentication minted a session")
				}
				page := e.do(oldChoice(req("GET", landing.String(), "")))
				if !strings.Contains(readBody(t, page), `<html lang="pt"`) {
					t.Fatal("failed sign-in page lost the explicit language")
				}
				return
			}
			if session == "" {
				t.Fatal("successful authentication missing session")
			}
			if idp.tokenForm.Get("code_verifier") != cookies[oidcVerifierCookie] || idp.tokenForm.Get("redirect_uri") != testOrigin+"/api/auth/oidc/callback" {
				t.Fatal("PKCE/callback changed")
			}
			home := e.do(withCookie(oldChoice(req("GET", landing.String(), "")), websession.CookieName, session))
			chat, err := url.Parse(home.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if chat.Path != "/chat" || chat.Query().Get("lang") != "pt" {
				t.Fatal(chat)
			}
			page := e.do(withCookie(oldChoice(req("GET", chat.String(), "")), websession.CookieName, session))
			if !strings.Contains(readBody(t, page), `<html lang="pt"`) {
				t.Fatal("final page lost explicit language")
			}
		})
	}
}

func TestInvalidLanguageCannotChangeNavigation(t *testing.T) {
	for _, raw := range []string{"//evil.example", "javascript:alert(1)", "es?next=//evil.example", "../pt", "pt\r\nLocation: https://evil.example"} {
		if got := withLanguage("/login?e=oidc_error", raw); got != "/login?e=oidc_error" {
			t.Fatalf("%q changed path: %q", raw, got)
		}
		e := newTestEnv(t, withOrigin(testOrigin))
		response := e.do(withCookie(req("GET", "/api/auth/oidc/callback?error=access_denied", ""), oidcLanguageCookie, raw))
		target, _ := url.Parse(response.Header.Get("Location"))
		if target.Host != "fleet.example.com" || target.Path != "/login" || target.Query().Get("lang") != "" {
			t.Fatal(target)
		}
	}
}

func TestLocalizedAdminAliasesDoNotTrustRequestHosts(t *testing.T) {
	for _, origin := range []string{"", testOrigin} {
		for _, path := range []string{"/admin", "/settings/admin/notifications"} {
			for _, tc := range []struct{ language, want string }{
				{"", ""}, {"es-MX", "es"}, {"pt-BR", "pt"},
				{"//evil.example", ""}, {"es?next=//evil.example", ""},
			} {
				t.Run(origin+path+"/"+tc.language, func(t *testing.T) {
					e := newTestEnv(t, withOrigin(origin))
					r := signedIn(t, req("GET", path+"?lang="+url.QueryEscape(tc.language), "",
						"X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "https"))
					r.Host = "attacker.example"
					res := e.do(r)
					want := origin + "/settings/admin"
					if tc.want != "" {
						want += "?lang=" + tc.want
					}
					if res.StatusCode != http.StatusPermanentRedirect || res.Header.Get("Location") != want {
						t.Fatalf("redirect: %d %q, want 308 %q", res.StatusCode, res.Header.Get("Location"), want)
					}
				})
			}
		}
	}
}

func TestLogoutCarriesURLLanguageWithoutPreferenceCookie(t *testing.T) {
	for _, language := range []string{"es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"} {
		for _, central := range []bool{false, true} {
			e := newTestEnv(t, withOrigin(testOrigin))
			want := testOrigin + "/login?lang=" + language + "&manual=1"
			if central {
				e.g.cfg.OIDC = &OIDCConfig{Issuer: "https://auth.example.com", ClientID: "fleet app"}
				want = "https://auth.example.com/logout?client_id=fleet+app&lang=" + language
			}
			res := e.do(req("POST", "/api/auth/logout?lang="+language, "", "Origin", testOrigin))
			if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != want {
				t.Fatalf("central=%v language=%s: %d %q, want 303 %q", central, language, res.StatusCode, res.Header.Get("Location"), want)
			}
			if !strings.Contains(setCookies(res), "elcano_session=;") {
				t.Fatal("logout did not clear the session")
			}
		}
	}
}

func forwardLocaleTransaction(t *testing.T, start *response, callback *http.Request, q url.Values) map[string]string {
	t.Helper()

	cookies := map[string]string{}
	for _, c := range start.Cookies() {
		callback.AddCookie(c)
		cookies[c.Name] = c.Value
		if c.Name == oidcLanguageCookie && (!c.Secure || !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.MaxAge != oidcTempCookieMaxAge || c.Value != "pt") {
			t.Fatalf("language cookie %+v", c)
		}
	}
	if cookies[oidcLanguageCookie] != "pt" || cookies[oidcStateCookie] != q.Get("state") || cookies[oidcNonceCookie] != q.Get("nonce") || pkceChallenge(cookies[oidcVerifierCookie]) != q.Get("code_challenge") {
		t.Fatal("authorization transaction changed")
	}
	return cookies
}

// webCatalogs reads the SPA's message catalogs, one per language
// (web/src/app/lib/i18n/<language>.json, docs/LOCALIZATION.md). They are
// the reviewed copy, checked by web/tools/check-localizations.cjs, that the
// SPA translates with once it loads.
func webCatalogs(t *testing.T) map[string]map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "web", "src", "app", "lib", "i18n", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	catalogs := map[string]map[string]string{}
	for _, path := range paths {
		language := strings.TrimSuffix(filepath.Base(path), ".json")
		// Inventories of the server's English messages, not languages.
		if language == "backend-messages" || language == "server-display-messages" {
			continue
		}
		if normalizeLanguage(language) != language {
			t.Errorf("the web has a %s catalog, but the server does not accept %q as a page language", filepath.Base(path), language)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		catalogs[language] = catalog
	}
	if len(catalogs) == 0 {
		t.Fatal("no web catalogs found")
	}
	return catalogs
}

// fallbackBrandingSources is the English branding fleet itself ships: the
// gateway's defaults, the ones /brand/meta serves without a bundle or for a
// field a bundle leaves unset (clientconfig.DefaultBranding), and the
// generic config/default bundle's. A deployment's own bundle translates its
// own copy. The app name is a name, not text to translate.
func fallbackBrandingSources(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "default", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Branding struct {
			LoginTitle       string `yaml:"login_title"`
			LoginTagline     string `yaml:"login_tagline"`
			ShareTitle       string `yaml:"share_title"`
			ShareDescription string `yaml:"share_description"`
		} `yaml:"branding"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	engine := clientconfig.DefaultBranding()
	var sources []string
	for _, source := range []string{
		DefaultBranding.LoginTitle, DefaultBranding.LoginTagline, DefaultBranding.ShareTitle, DefaultBranding.ShareDescription,
		engine.LoginTitle, engine.LoginTagline, engine.ShareTitle, engine.ShareDescription,
		manifest.Branding.LoginTitle, manifest.Branding.LoginTagline, manifest.Branding.ShareTitle, manifest.Branding.ShareDescription,
	} {
		if source != "" && source != engine.AppName && source != DefaultBranding.AppName && !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		t.Fatal("no fallback branding found")
	}
	return sources
}

// TestServerFallbackMatchesCatalog keeps the server's own translations the
// same as the web catalog's, in every language. The server renders them
// before the bundle loads (the page titles it sets, and the fallback
// branding in the share metadata); the SPA then translates the same English
// message with its catalog. So a copy that differs shows one title before
// the bundle and another after, and the copies drift apart: the reviewed
// catalogs moved on and 69 of these 170 values had not. The catalog is the
// source: each value here must equal its translation.
func TestServerFallbackMatchesCatalog(t *testing.T) {
	t.Parallel()
	catalogs := webCatalogs(t)
	for _, set := range []struct {
		where    string
		messages map[string]map[string]string
		required []string
	}{
		{"fallback branding", defaultBrandingMessages, fallbackBrandingSources(t)},
		// TestPageTitlesMatchCatalog finds the titles from the pages.
		{"page title", pageTitleMessages, nil},
	} {
		sources := map[string]bool{}
		for _, source := range set.required {
			sources[source] = true
		}
		for language, messages := range set.messages {
			if catalogs[language] == nil {
				t.Errorf("%s has %q, which has no web catalog", set.where, language)
			}
			for source := range messages {
				if set.required != nil && !slices.Contains(set.required, source) {
					t.Errorf("%s translates %q in %s, which is not fleet's own text", set.where, source, language)
				}
				sources[source] = true
			}
		}
		for language, catalog := range catalogs {
			for source := range sources {
				got, ok := set.messages[language][source]
				switch want := catalog[source]; {
				case want == "":
					t.Errorf("%s.json has no translation of the %s %q", language, set.where, source)
				case !ok:
					t.Errorf("%s %q has no %s value; %s.json says %q", set.where, source, language, language, want)
				case got != want:
					t.Errorf("%s %q is %q in %s, but %s.json says %q", set.where, source, got, language, language, want)
				}
			}
		}
	}
}

// TestPageTitlesMatchCatalog renders every page the server titles, in every
// language, and expects the catalog's translation of the English title, then
// the app name. That is the title the SPA sets once it loads, from the same
// catalog key; App.test.ts pins those keys on the web side.
func TestPageTitlesMatchCatalog(t *testing.T) {
	catalogs := webCatalogs(t)
	e := newTestEnv(t)
	title := func(target string) string {
		t.Helper()
		body := readBody(t, e.do(signedIn(t, req("GET", target, ""))))
		_, rest, ok := strings.Cut(body, "<title>")
		value, _, closed := strings.Cut(rest, "</title>")
		if !ok || !closed {
			return ""
		}
		return html.UnescapeString(value)
	}
	paths := make([]string, 0, len(pagePaths)+len(helpGuides))
	for path := range pagePaths {
		paths = append(paths, path)
	}
	for slug := range helpGuides {
		paths = append(paths, "/help/"+slug)
	}
	sort.Strings(paths)
	titled := map[string]bool{}
	for _, path := range paths {
		source, ok := strings.CutSuffix(title(path+"?lang=en"), " — Fleet")
		if !ok {
			continue // the server leaves this page's title to the SPA
		}
		titled[source] = true
		for language, catalog := range catalogs {
			want := catalog[source] + " — Fleet"
			if got := title(path + "?lang=" + language); got != want {
				t.Errorf("%s in %s: title %q, want %q (%s.json's %q)", path, language, got, want, language, source)
			}
		}
	}
	if len(titled) == 0 {
		t.Fatal("no page carries a title of its own")
	}
	// pageTitleMessages holds those titles and nothing else.
	for language, messages := range pageTitleMessages {
		for source := range messages {
			if !titled[source] {
				t.Errorf("pageTitleMessages[%q] translates %q, which no page has as its title", language, source)
			}
		}
	}
	// The share metadata carries the fallback branding, translated the same.
	for language, catalog := range catalogs {
		body := readBody(t, e.do(req("GET", "/login?lang="+language, "")))
		want := `<meta property="og:description" content="` + html.EscapeString(catalog[DefaultBranding.ShareDescription]) + `">`
		if !strings.Contains(body, want) {
			t.Errorf("/login in %s: missing %s", language, want)
		}
	}
}
