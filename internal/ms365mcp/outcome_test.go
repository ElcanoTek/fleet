package ms365mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A Graph request that can change something and got no verdict says
// outcome_unknown; a read, a refusal and a request that was never sent do not.
func TestGraphRequestSaysWhenAChangeMayHaveBeenMade(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	drop := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(drop.Close)
	status := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, tc := range []struct {
		name, method, url string
		open              bool
	}{
		{"a send that was dropped", http.MethodPost, drop.URL, true},
		{"a send answered 503", http.MethodPost, status(503), true},
		{"a send answered 400", http.MethodPost, status(400), false},
		{"a send never sent", http.MethodPost, gone.URL, false},
		{"a read that was dropped", http.MethodGet, drop.URL, false},
		{"a read answered 503", http.MethodGet, status(503), false},
	} {
		h := NewHandler(Config{ClientID: "c", PublicURL: "https://fleet.example.com", GraphBaseURL: tc.url, HTTPClient: &http.Client{Transport: &http.Transport{}}})
		_, _, err := h.graphRequest(context.Background(), "token", tc.method, "/me/sendMail", nil, map[string]any{}, nil)
		if err == nil || strings.Contains(err.Error(), "outcome_unknown") != tc.open {
			t.Errorf("%s: err = %v, want outcome_unknown %v", tc.name, err, tc.open)
		}
	}
}
