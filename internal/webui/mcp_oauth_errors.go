// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import "encoding/json"

// mcpOAuthError is a code handleMCPOAuthCallback puts in Settings →
// Connections' ?error= when a connection's sign-in fails on fleet's side.
// The page words each one in the interface language (FLEET_ERRORS in
// web/src/app/settings/connections/oauthCallbackError.ts); before it did, it
// showed the bare code ("La autorización ha fallado: backend_unreachable",
// QA #2102). TestMCPOAuthErrorsWorded fails when mcpOAuthErrors and that map
// differ, so a new code is added to both.
type mcpOAuthError string

const (
	// The browser came back with neither a code and state nor an error.
	mcpOAuthMissingCodeOrState mcpOAuthError = "missing_code_or_state"
	// No chat handler to finish the exchange with.
	mcpOAuthBackendUnreachable mcpOAuthError = "backend_unreachable"
	// chat-server refused to finish it: a flow that expired or was already
	// used, a code exchange the provider refused, a flow another account
	// started, a connection removed meanwhile, a server error.
	mcpOAuthFailed mcpOAuthError = "authorization_failed"
	// chat-server's remoteMCPReady (internal/httpapi): hosted connections are
	// not configured on this server.
	mcpOAuthDisabled mcpOAuthError = "remote_mcp_disabled"
)

// mcpOAuthErrors is every mcpOAuthError.
var mcpOAuthErrors = []mcpOAuthError{
	mcpOAuthMissingCodeOrState,
	mcpOAuthBackendUnreachable,
	mcpOAuthFailed,
	mcpOAuthDisabled,
}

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
