package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ElcanoTek/fleet/internal/mcpoauth"
	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Text a provider or a failed request can put in an error: the authorization
// code a refusal echoes, a description, a URL with the code in its query.
// None of it belongs in the log.
const (
	echoedCode        = "code-SPLx81-echo"
	refusalDetail     = "AADSTS54005: OAuth2 Authorization code was already redeemed " + echoedCode
	transportFailure  = "Post \"https://login.example.com/token?code=" + echoedCode + "\": dial tcp: connection refused"
	vendorCodeInField = "vendor_" + echoedCode
)

// refusedLines is every "oauth callback refused" record logged.
func refusedLines(t *testing.T, out *lockedLogBuf) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, m := range out.records(t) {
		if m["msg"] == "remote-mcp: oauth callback refused" {
			lines = append(lines, m)
		}
	}
	return lines
}

// A refused sign-in reaches the person as "The sign-in couldn't be
// completed", whatever the reason; the log line says which reason, with
// fleet's own words and the provider's code only when it is a known one.
func TestOAuthCallbackRefusalIsLogged(t *testing.T) {
	exchange := func(err error) error {
		return &remotemcp.CodeExchangeError{ServerID: "srv-acme", EndpointHost: "login.example.com", Err: err}
	}
	for _, tc := range []struct {
		name string
		err  error
		want map[string]any // nil: no line
	}{
		{"flow expired or used", store.ErrOAuthFlowNotFound, map[string]any{"reason": "flow_expired_or_used"}},
		{"another account", remotemcp.ErrCallbackUserMismatch, map[string]any{"reason": "user_mismatch"}},
		{"connection removed", store.ErrRemoteMCPNotFound, map[string]any{"reason": "server_gone"}},
		{"account removed", fmt.Errorf("load user: %w", store.ErrUserNotFound), map[string]any{"reason": "account_gone"}},
		{"code refused", exchange(&mcpoauth.OAuthError{Code: "invalid_grant", Description: refusalDetail, HTTPStatus: 400}),
			map[string]any{"reason": "exchange_refused", "oauth_error": "invalid_grant", "http_status": float64(400), "server_id": "srv-acme", "endpoint_host": "login.example.com"}},
		{"GitHub's spelling", exchange(&mcpoauth.OAuthError{Code: "bad_verification_code", HTTPStatus: 200}),
			map[string]any{"reason": "exchange_refused", "oauth_error": "bad_verification_code", "http_status": float64(200)}},
		{"no code in the body", exchange(&mcpoauth.OAuthError{Code: "http_502", HTTPStatus: 502}),
			map[string]any{"reason": "exchange_refused", "oauth_error": "http_502", "http_status": float64(502)}},
		{"a vendor's own code", exchange(&mcpoauth.OAuthError{Code: vendorCodeInField, Description: refusalDetail, HTTPStatus: 400}),
			map[string]any{"reason": "exchange_refused", "oauth_error": "other", "http_status": float64(400)}},
		{"endpoint unreachable", exchange(errors.New(transportFailure)),
			map[string]any{"reason": "exchange_transport", "server_id": "srv-acme", "endpoint_host": "login.example.com"}},
		{"host with a direction control", &remotemcp.CodeExchangeError{ServerID: "srv-acme", EndpointHost: "login.example.com\u202egnp.exe", Err: errors.New(transportFailure)},
			map[string]any{"reason": "exchange_transport", "endpoint_host": "invalid"}},
		{"overlong host", &remotemcp.CodeExchangeError{ServerID: "srv-acme", EndpointHost: strings.Repeat("a", 254), Err: errors.New(transportFailure)},
			map[string]any{"reason": "exchange_transport", "endpoint_host": "invalid"}},
		{"longest host", &remotemcp.CodeExchangeError{ServerID: "srv-acme", EndpointHost: strings.Repeat("a", 253), Err: errors.New(transportFailure)},
			map[string]any{"reason": "exchange_transport", "endpoint_host": strings.Repeat("a", 253)}},
		{"anything else", errors.New("unseal client secret: " + transportFailure), map[string]any{"reason": "other"}},
		{"not configured", remotemcp.ErrDisabled, nil},
		{"database", fmt.Errorf("consume flow: %w", &pgconn.PgError{Code: "57P01", Message: "terminating connection"}), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureLogs(t)
			logOAuthCallbackRefused(context.Background(), "u@x.com", tc.err)
			lines := refusedLines(t, out)
			if tc.want == nil {
				if len(lines) != 0 {
					t.Fatalf("logged %v, want no refusal line", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("logged %d refusal lines, want 1: %v", len(lines), out.records(t))
			}
			line := lines[0]
			if line["level"] != "WARN" || line["user"] != "u@x.com" {
				t.Errorf("line %v: want level WARN, user u@x.com", line)
			}
			for key, want := range tc.want {
				if line[key] != want {
					t.Errorf("%s = %v, want %v (line %v)", key, line[key], want, line)
				}
			}
			if _, ok := line["oauth_error"]; ok != (tc.want["oauth_error"] != nil) {
				t.Errorf("oauth_error present = %v, want %v", ok, !ok)
			}
			raw := out.buf.String()
			for _, text := range []string{echoedCode, "AADSTS54005", "dial tcp", "unseal", "\u202e", "gnp.exe"} {
				if strings.Contains(raw, text) {
					t.Errorf("the log carries %q: %s", text, raw)
				}
			}
		})
	}
}

// refusingFlowStore answers ConsumeOAuthFlow with one flow (or an error), for
// a Complete that stops before any request to a provider.
type refusingFlowStore struct {
	*memRemoteMCPStore
	flow *store.OAuthFlowState
	err  error
}

func (s refusingFlowStore) ConsumeOAuthFlow(context.Context, string) (*store.OAuthFlowState, error) {
	return s.flow, s.err
}

// Through the handler: a refusal is logged once, and answered as before.
func TestOAuthCallbackHandlerLogsTheRefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		st     refusingFlowStore
		reason string
		status int
	}{
		{"flow gone", refusingFlowStore{err: store.ErrOAuthFlowNotFound}, "flow_expired_or_used", http.StatusConflict},
		{"another account's flow", refusingFlowStore{flow: &store.OAuthFlowState{ServerID: "srv-acme", UserEmail: "other@x.com"}}, "user_mismatch", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureLogs(t)
			tc.st.memRemoteMCPStore = newMemRemoteMCPStore()
			s := &Server{remoteMCP: remotemcp.NewService(tc.st, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})}
			req := httptest.NewRequest(http.MethodPost, "/oauth/mcp/callback", strings.NewReader(`{"state":"st-1","code":"`+echoedCode+`"}`))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(asUser(req.Context(), "u@x.com"))
			rec := httptest.NewRecorder()
			s.remoteMCPOAuthCallback(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			lines := refusedLines(t, out)
			if len(lines) != 1 || lines[0]["reason"] != tc.reason {
				t.Fatalf("refusal lines %v, want one with reason %s", lines, tc.reason)
			}
			if strings.Contains(out.buf.String(), echoedCode) {
				t.Errorf("the log carries the authorization code: %s", out.buf.String())
			}
		})
	}
}
