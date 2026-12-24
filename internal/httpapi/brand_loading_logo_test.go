package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
)

func loadingLogoFixture(t *testing.T, content string) *Server {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loading.svg")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return &Server{clientConfig: &clientconfig.Bundle{BrandLoadingLogoPath: path}}
}

func getLoadingLogo(s *Server, method string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, "/brand/loading-logo", nil)
	w := httptest.NewRecorder()
	s.brandLoadingLogo(w, req)
	return w
}

func TestBrandLoadingLogo(t *testing.T) {
	t.Parallel()

	const svg = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	s := loadingLogoFixture(t, svg)
	w := getLoadingLogo(s, http.MethodGet)
	if w.Code != http.StatusOK || w.Body.String() != svg || w.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
	}
	if csp := w.Header().Get("Content-Security-Policy"); w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
		t.Errorf("headers = %v, want nosniff and a locked-down policy", w.Header())
	}
	if w := getLoadingLogo(s, http.MethodPost); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	for name, s := range map[string]*Server{
		"no bundle":       {},
		"no loading_logo": {clientConfig: &clientconfig.Bundle{}},
		"over the cap":    loadingLogoFixture(t, strings.Repeat(" ", clientconfig.BrandLoadingLogoMaxBytes+1)),
	} {
		if w := getLoadingLogo(s, http.MethodGet); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, w.Code)
		}
	}

	// Without the gateway's principal the route answers nobody.
	rec := httptest.NewRecorder()
	s.tokenOnlyMiddleware(http.HandlerFunc(s.brandLoadingLogo)).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/brand/loading-logo", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no principal: %d, want 401", rec.Code)
	}
}

func TestClientConfig_AdvertisesLoadingLogoOnlyWhenResolved(t *testing.T) {
	t.Parallel()

	body := func(s *Server) string {
		w := httptest.NewRecorder()
		s.clientConfigHandler(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/client-config", nil))
		return w.Body.String()
	}
	if got := body(loadingLogoFixture(t, "<svg/>")); !strings.Contains(got, `"loading_logo_url":"/api/brand/loading-logo"`) {
		t.Errorf("body %s must advertise the loading logo", got)
	}
	if got := body(&Server{clientConfig: &clientconfig.Bundle{}}); strings.Contains(got, "loading_logo_url") {
		t.Errorf("body %s must omit loading_logo_url", got)
	}
}
