// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
)

// mcpOAuthError is a code handleMCPOAuthCallback puts in Settings →
// Connections' ?error= when a connection's sign-in fails on fleet's side.
// The page words each one in the interface language (FLEET_ERRORS in
// web/src/app/settings/connections/connectionCallbackError.ts); before it did, it
// showed the bare code ("La autorización ha fallado: backend_unreachable",
// QA #2102). failConnection writes only the codes mcpOAuthErrors lists, and
// TestMCPOAuthErrorsWorded fails when that list and the page's map differ,
// so a new code is added to both.
type mcpOAuthError string

const (
	// The browser came back with neither a code and state nor an error.
	mcpOAuthMissingCodeOrState mcpOAuthError = "missing_code_or_state"
	// No chat handler to finish the exchange with.
	mcpOAuthBackendUnreachable mcpOAuthError = "backend_unreachable"
	// chat-server refused to finish it: a flow that expired or was already
	// used, a code exchange the provider refused, a flow another account
	// started, a connection removed meanwhile, a server error. Also what a
	// provider's error that is not shaped like a code becomes.
	mcpOAuthFailed mcpOAuthError = "authorization_failed"
	// chat-server's remoteMCPReady (internal/httpapi): hosted connections are
	// not configured on this server.
	mcpOAuthDisabled mcpOAuthError = "remote_mcp_disabled"
)

// mcpOAuthErrors is every mcpOAuthError, and the only codes failConnection
// writes.
var mcpOAuthErrors = []mcpOAuthError{
	mcpOAuthMissingCodeOrState,
	mcpOAuthBackendUnreachable,
	mcpOAuthFailed,
	mcpOAuthDisabled,
}

// providerErrorCode is the shape of an error code a provider sends back: a
// letter, then letters, digits and underscores, up to 64 characters (RFC 6749
// §4.1.2.1: access_denied, invalid_scope, …; vendors add their own, such as
// admin_policy_enforced or OAUTH_APP_BLOCKED). The page shows a code it does
// not know inside a general message, so a value of another shape (a sentence,
// a domain, a phone number a link put in ?error=) is not passed on as if the
// provider had said it.
var providerErrorCode = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// mcpOAuthRefusal is the code for chat-server's refusal of a callback:
// remote_mcp_disabled when its JSON says so, else authorization_failed. Its
// "detail" and any plain-text body never go into the URL: the page reads a
// code, and showed a sentence there as it came, in English (the
// remote_mcp_disabled detail named two environment variables).
func mcpOAuthRefusal(body []byte) mcpOAuthError {
	var data struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &data) == nil && data.Error == string(mcpOAuthDisabled) {
		return mcpOAuthDisabled
	}
	return mcpOAuthFailed
}

// failConnection sends the browser back to Settings → Connections with one
// of fleet's codes. A code mcpOAuthErrors does not list is written as
// authorization_failed, so the page never gets one of fleet's codes it has
// no sentence for.
func (g *Gateway) failConnection(w http.ResponseWriter, r *http.Request, code mcpOAuthError) {
	if !slices.Contains(mcpOAuthErrors, code) {
		code = mcpOAuthFailed
	}
	g.connectionsErrorRedirect(w, r, string(code))
}

// providerRefusedConnection sends the browser back to Settings → Connections
// with the error code the provider sent, when it is shaped like one, and
// otherwise as authorization_failed.
func (g *Gateway) providerRefusedConnection(w http.ResponseWriter, r *http.Request, code string) {
	if !providerErrorCode.MatchString(code) {
		g.failConnection(w, r, mcpOAuthFailed)
		return
	}
	g.connectionsErrorRedirect(w, r, code)
}

// connectionsErrorRedirect is the one place the package writes Settings →
// Connections' ?error=. Only failConnection and providerRefusedConnection
// call it, each with the codes it admits; TestMCPOAuthErrorsWorded fails on
// another caller, and on a string literal holding ?error= anywhere else in
// the package (it reads literals: a URL built with url.Values is not seen).
func (g *Gateway) connectionsErrorRedirect(w http.ResponseWriter, r *http.Request, code string) {
	temporaryRedirect(w, g.redirectURL(r, "/settings/connections?error="+encodeURIComponent(code)))
}
