package netguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A failed request "never connected" only when no hop of it ever had a
// connection, whatever the error looks like, over HTTP/1 and HTTP/2.
func TestDoSaysWhetherARequestEverConnected(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	drop := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // the connection, or the stream, ends unanswered
	})
	h1 := httptest.NewServer(drop)
	t.Cleanup(h1.Close)
	h2 := httptest.NewUnstartedServer(drop)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, closed.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	guarded := &http.Client{Transport: &http.Transport{DialContext: DialContext(&net.Dialer{}, IsBlockedIP, errors.New("blocked"))}}
	expired, cancel := context.WithCancel(context.Background())
	cancel()

	for name, tc := range map[string]struct {
		client *http.Client
		url    string
		ctx    context.Context
		never  bool
	}{
		"refused port":                  {url: closed.URL, never: true},
		"unresolvable name":             {url: "http://nothing.invalid", never: true},
		"unresolvable name, guarded":    {client: guarded, url: "http://nothing.invalid", never: true},
		"address the guard refuses":     {client: guarded, url: h1.URL, never: true},
		"certificate not trusted":       {url: h2.URL, never: true},
		"over before it began":          {url: h1.URL, ctx: expired, never: true},
		"dropped after the request":     {url: h1.URL},
		"dropped after it, HTTP/2":      {client: h2.Client(), url: h2.URL},
		"redirect to a refused port":    {url: redirect.URL},
		"no connection events to go by": {client: &http.Client{Transport: silentTransport{}}, url: h1.URL},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, ctx := tc.client, tc.ctx
			if client == nil {
				client = &http.Client{Transport: &http.Transport{}}
			}
			if ctx == nil {
				ctx = context.Background()
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, tc.url, strings.NewReader("x"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := Do(client, req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("no error")
			}
			if got := NeverConnected(err); got != tc.never {
				t.Errorf("never connected = %v, want %v: %v", got, tc.never, err)
			}
		})
	}
}

// silentTransport fails without saying how far it got.
type silentTransport struct{}

func (silentTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("lost")
}
