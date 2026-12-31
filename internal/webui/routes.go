// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// The browser API. Every /api/* path the Next.js tier served is registered
// here with the SAME method set, upstream path, query forwarding, body rule
// and response shape it had (the per-route .ts handlers this replaced are
// recorded in ADR-0091's inventory). An unregistered /api path is a JSON 404,
// never index.html; a registered path with the wrong method is a 405.
//
// The chat routes are table rows (chatRoute): each translates a browser path
// to a chat-server path with its own body rule and response shape. The
// Operations Center has no rows: /api/orchestrator/* is the orchestrator
// router itself, mounted (orchestrator_mount.go, ADR-0110). The ones with
// logic of their own (login, SSO, streams, file downloads, the model
// catalogs, the brand assets) are handlers in the neighbouring files.

// bodyRule is how a chat route forwards the browser's request body.
type bodyRule int

const (
	// noBody: the route sent no body upstream (and ignored the browser's).
	noBody bodyRule = iota
	// jsonBodyIfAny: the browser body, labelled application/json when present.
	jsonBodyIfAny
	// jsonBodyAlways: the browser body with Content-Type: application/json set
	// even when empty (routes that set the header explicitly).
	jsonBodyAlways
)

// chatRoute is one table-driven chat-server passthrough.
type chatRoute struct {
	pattern string
	target  func(r *http.Request) string
	body    bodyRule
	out     out
}

// p returns the encoded path value — the route handlers' encodeURIComponent of
// a decoded dynamic segment.
func p(r *http.Request, name string) string { return encodeURIComponent(r.PathValue(name)) }

// fixed is a target with no dynamic part.
func fixed(path string) func(*http.Request) string {
	return func(*http.Request) string { return path }
}

// approvalMessenger is one connected chat app's settings path.
func approvalMessenger(suffix string) func(*http.Request) string {
	return func(r *http.Request) string {
		return "/approval-messengers/" + p(r, "name") + suffix
	}
}

// withRawQuery appends the browser's query string verbatim (the routes that
// forwarded request.nextUrl.search).
func withRawQuery(path string, r *http.Request) string {
	if r.URL.RawQuery == "" {
		return path
	}
	return path + "?" + r.URL.RawQuery
}

// passThroughQuery forwards only the allow-listed params, every value of a
// repeated one, empty values dropped, in allow-list order — the
// orchestrator proxy's helper (api/orchestrator/_lib/proxy.ts).
func passThroughQuery(r *http.Request, allowed ...string) string {
	q := r.URL.Query()
	out := url.Values{}
	var keys []string
	for _, k := range allowed {
		for _, v := range q[k] {
			if v != "" {
				if _, seen := out[k]; !seen {
					keys = append(keys, k)
				}
				out[k] = append(out[k], v)
			}
		}
	}
	if len(keys) == 0 {
		return ""
	}
	// url.Values.Encode sorts keys; the TS helper emitted allow-list order.
	s := ""
	for _, k := range keys {
		for _, v := range out[k] {
			if s != "" {
				s += "&"
			}
			s += url.QueryEscape(k) + "=" + url.QueryEscape(v)
		}
	}
	return "?" + s
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// handleChatRoute is the session-gated chat passthrough: CSRF on a mutating
// verb, then the session, then the in-process call.
func (g *Gateway) handleChatRoute(rt chatRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isMutating(r.Method) && !g.verifyOrigin(w, r) {
			return
		}
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		c := call{method: r.Method, target: rt.target(r), header: h, who: who, detach: true}
		switch rt.body {
		case noBody:
		case jsonBodyIfAny:
			c.body, c.contentLength = jsonBody(r, h)
		case jsonBodyAlways:
			c.body, c.contentLength = bodyOrNil(r)
			h.Set("Content-Type", "application/json")
		}
		if rt.out.gzip && r.Method == http.MethodGet {
			var finish func()
			w, finish = withGzip(w, r)
			defer finish()
		}
		g.dispatch(w, r, g.chat, "chat-server", c, rt.out)
	}
}

// resolveOrchAuth is the orchestrator credential: an explicit bearer wins,
// else the cookie session.
func (g *Gateway) resolveOrchAuth(r *http.Request) (orchAuth, bool) {
	if tok := bearerToken(r); tok != "" {
		return orchAuth{bearer: tok}, true
	}
	if s := g.session(r); s != nil {
		return orchAuth{who: sessionPrincipal(s)}, true
	}
	return orchAuth{}, false
}

// notFoundAPI answers an /api path no route claimed: 405 (with Allow) when the
// path exists under another method, else a JSON 404 — never index.html. The
// catch-all outranks ServeMux's own 405, so the method probe happens here.
func (g *Gateway) notFoundAPI(w http.ResponseWriter, r *http.Request) {
	var allow []string
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if m == r.Method {
			continue
		}
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pat := g.api.Handler(probe); pat != "" && pat != "/api/" {
			allow = append(allow, m)
		}
	}
	if len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

var projectFocusID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// conv is a conversation's chat-server path.
func conv(r *http.Request) string { return "/conversations/" + p(r, "id") }

// chatRoutes is the chat-server passthrough table. Every target must name a
// path the chat server's mux serves; TestGatewayRowsResolveOnBackends
// (cmd/fleet) holds the table to that.
func chatRoutes() []chatRoute {
	textOK := out{headers: contentTypeOnly, ctFallback: "application/json", okOn204: true}
	jsonForced := out{headers: contentTypeOnly, ctForce: "application/json", gzip: true}
	jsonForcedOK := out{headers: contentTypeOnly, ctForce: "application/json", okOn204: true}
	textPlainFallback := out{headers: contentTypeOnly, ctFallback: "text/plain"}

	return []chatRoute{
		// ── admin ──
		{"GET /api/admin/decision-models", fixed("/admin/decision-models"), noBody, textJSON},
		{"GET /api/admin/doctor", func(r *http.Request) string {
			if r.URL.Query().Get("deep") == "1" {
				return "/admin/doctor?deep=1"
			}
			return "/admin/doctor"
		}, noBody, textJSON},
		{"POST /api/admin/guardrail/test", fixed("/admin/guardrail/test"), noBody, passthroughJSON},
		{"GET /api/admin/health-summary", fixed("/admin/health-summary"), noBody, textJSON},
		{"GET /api/admin/llm-providers", fixed("/admin/llm-providers"), noBody, textJSON},
		{"POST /api/admin/llm-providers", fixed("/admin/llm-providers"), jsonBodyIfAny, textJSON},
		{"PUT /api/admin/llm-providers/{id}", func(r *http.Request) string { return "/admin/llm-providers/" + p(r, "id") }, jsonBodyIfAny, textJSON},
		{"DELETE /api/admin/llm-providers/{id}", func(r *http.Request) string { return "/admin/llm-providers/" + p(r, "id") }, noBody, textJSON},
		{"POST /api/admin/llm-providers/{id}/test", func(r *http.Request) string { return "/admin/llm-providers/" + p(r, "id") + "/test" }, noBody, textJSON},
		{"GET /api/admin/approval-alerts", fixed("/admin/approval-alerts"), noBody, passthroughJSON},
		{"PUT /api/admin/approval-alerts", fixed("/admin/approval-alerts"), jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/admin/approval-alerts", fixed("/admin/approval-alerts"), noBody, passthroughJSON},
		{"POST /api/admin/approval-alerts/test", fixed("/admin/approval-alerts/test"), jsonBodyIfAny, passthroughJSON},
		{"GET /api/admin/notify-settings", fixed("/admin/notify-settings"), noBody, passthroughJSON},
		{"PUT /api/admin/notify-settings", fixed("/admin/notify-settings"), jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/admin/notify-settings", fixed("/admin/notify-settings"), noBody, passthroughJSON},
		{"POST /api/admin/notify-settings/test", fixed("/admin/notify-settings/test"), jsonBodyIfAny, passthroughJSON},
		{"GET /api/admin/server-stats", fixed("/admin/server-stats"), noBody, textJSON},
		{"GET /api/admin/settings", fixed("/admin/settings"), noBody, passthroughJSON},
		{"PUT /api/admin/settings/{key}", func(r *http.Request) string { return "/admin/settings/" + p(r, "key") }, jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/admin/settings/{key}", func(r *http.Request) string {
			target := "/admin/settings/" + p(r, "key")
			q := r.URL.Query()
			var params []string
			if v := q.Get("rollout"); v == "true" || v == "false" {
				params = append(params, "rollout="+v)
			}
			if v := q.Get("notify_chats"); v == "true" || v == "false" {
				params = append(params, "notify_chats="+v)
			}
			if len(params) > 0 {
				return target + "?" + strings.Join(params, "&")
			}
			return target
		}, noBody, passthroughJSON},
		{"POST /api/admin/models/rollout", fixed("/admin/models/rollout"), jsonBodyAlways, passthroughJSON},
		{"GET /api/admin/sidebar", fixed("/admin/sidebar"), noBody, passthroughJSON},
		{"PUT /api/admin/sidebar", fixed("/admin/sidebar"), jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/admin/sidebar", fixed("/admin/sidebar"), noBody, passthroughJSON},
		{"GET /api/admin/stats", fixed("/admin/stats"), noBody, textJSON},
		{"GET /api/admin/storage", fixed("/admin/storage"), noBody, passthroughJSON},
		{"POST /api/admin/storage/cleanup", fixed("/admin/storage/cleanup"), jsonBodyAlways, passthroughJSON},
		{"POST /api/admin/teams/rename", fixed("/admin/teams/rename"), jsonBodyAlways, textJSON},
		{"GET /api/admin/chats", func(r *http.Request) string {
			return "/admin/chats" + passThroughQuery(r, "owner", "q", "active_days", "archived", "deleted", "state", "limit")
		}, noBody, textJSON},
		{"GET /api/admin/chat-overview", func(r *http.Request) string {
			return "/admin/chat-overview" + passThroughQuery(r, "owner", "q", "active_days", "archived")
		}, noBody, textJSON},
		{"GET /api/admin/chat-actions", func(r *http.Request) string {
			return "/admin/chat-actions" + passThroughQuery(r, "limit")
		}, noBody, textJSON},
		{"GET /api/admin/chat-requests/{id}", func(r *http.Request) string { return "/admin/chat-requests/" + p(r, "id") }, noBody, textJSON},
		{"GET /api/admin/chats/{id}", func(r *http.Request) string { return "/admin/chats/" + p(r, "id") }, noBody, textJSON},
		{"PATCH /api/admin/chats/{id}", func(r *http.Request) string { return "/admin/chats/" + p(r, "id") }, jsonBodyAlways, textJSON},
		{"GET /api/admin/chats/{id}/history", func(r *http.Request) string {
			return "/admin/chats/" + p(r, "id") + "/history" + passThroughQuery(r, "tail", "tools", "before", "max_chars")
		}, noBody, textJSON},
		{"POST /api/admin/chats/{id}/requests", func(r *http.Request) string { return "/admin/chats/" + p(r, "id") + "/requests" }, jsonBodyAlways, textJSON},
		{"POST /api/admin/chats/{id}/notice", func(r *http.Request) string { return "/admin/chats/" + p(r, "id") + "/notice" }, jsonBodyAlways, textJSON},
		{"PUT /api/admin/chats/{id}/note", func(r *http.Request) string { return "/admin/chats/" + p(r, "id") + "/note" }, jsonBodyAlways, textJSON},
		{"DELETE /api/admin/chats/{id}/note", func(r *http.Request) string {
			return "/admin/chats/" + p(r, "id") + "/note" + passThroughQuery(r, "expect_version")
		}, noBody, textJSON},
		{"GET /api/admin/patrols/{id}", func(r *http.Request) string { return "/admin/patrols/" + p(r, "id") }, noBody, textJSON},
		{"PATCH /api/admin/patrols/{id}", func(r *http.Request) string { return "/admin/patrols/" + p(r, "id") }, jsonBodyAlways, textJSON},
		{"GET /api/admin/sweep", func(r *http.Request) string {
			return "/admin/sweep" + passThroughQuery(r, "days", "kind", "owner", "include_healthy", "min_bad_runs", "high_spend_usd", "idle_human_days")
		}, noBody, textJSON},
		{"POST /api/admin/sweep/pause", fixed("/admin/sweep/pause"), jsonBodyAlways, textJSON},
		{"GET /api/admin/users", fixed("/admin/users"), noBody, textJSON},
		{"POST /api/admin/users", fixed("/admin/users"), jsonBodyIfAny, textJSON},
		{"PATCH /api/admin/users/{email}", func(r *http.Request) string { return "/admin/users/" + p(r, "email") }, jsonBodyIfAny, textJSON},
		{"DELETE /api/admin/users/{email}", func(r *http.Request) string { return "/admin/users/" + p(r, "email") }, noBody, textJSON},
		{"PUT /api/admin/users/{email}/password", func(r *http.Request) string { return "/admin/users/" + p(r, "email") + "/password" }, jsonBodyIfAny, textJSON},

		// ── workspace-wide reads ──
		{"GET /api/client-config", fixed("/client-config"), noBody, textJSON},
		// Demo-mode rebranding (404 unless FLEET_DEMO_MODE); the multipart logo
		// upload is in files.go.
		{"GET /api/demo-branding", fixed("/demo-branding"), noBody, textJSON},
		{"PUT /api/demo-branding", fixed("/demo-branding"), jsonBodyIfAny, textJSON},
		{"DELETE /api/demo-branding", fixed("/demo-branding"), noBody, textJSON},
		{"DELETE /api/demo-branding/logo", fixed("/demo-branding/logo"), noBody, textJSON},
		{"GET /api/server-config", fixed("/server-config"), noBody, textJSON},
		{"GET /api/agent-capacity", fixed("/agent-capacity"), noBody, textJSON},
		{"GET /api/personas", fixed("/personas"), noBody, textJSON},
		{"GET /api/mcp-servers", fixed("/mcp-servers"), noBody, textJSON},
		{"GET /api/mcp-catalog", fixed("/mcp-catalog"), noBody, textJSON},
		{"GET /api/mcp/ms365-config", fixed("/mcp/ms365-config"), noBody, textJSON},
		{"PUT /api/mcp/ms365-config", fixed("/mcp/ms365-config"), jsonBodyIfAny, textJSON},
		{"DELETE /api/mcp/ms365-config", fixed("/mcp/ms365-config"), noBody, textJSON},
		{"GET /api/llm-provider-models", fixed("/llm-provider-models"), noBody, textJSON},
		{"GET /api/search", func(r *http.Request) string { return withRawQuery("/search", r) }, noBody, textJSON},
		{"GET /api/skills", fixed("/skills"), noBody, textJSON},
		{"GET /api/skills/{name}", func(r *http.Request) string { return "/skills/" + p(r, "name") }, noBody, textJSON},
		{"GET /api/user-skills", fixed("/user-skills"), noBody, textJSON},
		{"POST /api/user-skills", fixed("/user-skills"), jsonBodyAlways, textJSON},
		{"PUT /api/user-skills/{id}", func(r *http.Request) string { return "/user-skills/" + p(r, "id") }, jsonBodyAlways, textJSON},
		{"DELETE /api/user-skills/{id}", func(r *http.Request) string { return "/user-skills/" + p(r, "id") }, noBody, textJSON},
		{"GET /api/user-personas", fixed("/user-personas"), noBody, textJSON},
		{"POST /api/user-personas", fixed("/user-personas"), jsonBodyAlways, textJSON},
		{"PUT /api/user-personas/{id}", func(r *http.Request) string { return "/user-personas/" + p(r, "id") }, jsonBodyAlways, textJSON},
		{"DELETE /api/user-personas/{id}", func(r *http.Request) string { return "/user-personas/" + p(r, "id") }, noBody, textJSON},
		{"POST /api/user-personas/{id}/approve", func(r *http.Request) string { return "/user-personas/" + p(r, "id") + "/approve" }, noBody, textJSON},
		{"POST /api/patrol-draft", fixed("/patrol-draft"), jsonBodyAlways, textJSON},
		{"GET /api/patrols", fixed("/patrols"), noBody, textJSON},
		{"POST /api/patrols/seen", fixed("/patrols/seen"), jsonBodyAlways, textJSON},
		{"GET /api/ready-replies", fixed("/ready-replies"), noBody, textJSON},
		{"POST /api/ready-replies/seen", fixed("/ready-replies/seen"), jsonBodyAlways, textJSON},
		{"GET /api/patrols/{id}", func(r *http.Request) string { return "/patrols/" + p(r, "id") }, noBody, textJSON},
		{"GET /api/connector-prefs", fixed("/connector-prefs"), noBody, textJSON},
		{"PUT /api/connector-prefs", fixed("/connector-prefs"), jsonBodyAlways, textJSON},
		{"DELETE /api/connector-prefs", func(r *http.Request) string {
			q := r.URL.Query()
			return "/connector-prefs?kind=" + encodeURIComponent(q.Get("kind")) + "&id=" + encodeURIComponent(q.Get("id"))
		}, noBody, textJSON},
		{"GET /api/me", fixed("/me"), noBody, textJSON},
		{"GET /api/me/team", fixed("/me/team"), noBody, textJSON},
		{"PUT /api/me/team", fixed("/me/team"), jsonBodyIfAny, textJSON},
		{"POST /api/chat/autonomous-accept", fixed("/chat/autonomous-accept"), jsonBodyIfAny, textJSON},

		// ── conversations ──
		// The list: scope=team and scope=shared are reads of their own that
		// take nothing else; the caller's own chats take archived=true and
		// label= (repeatable: a chat must carry every label named, #258).
		{"GET /api/conversations", func(r *http.Request) string {
			q := r.URL.Query()
			switch {
			case q.Get("scope") == "team":
				return "/conversations?scope=team"
			case q.Get("scope") == "shared":
				return "/conversations?scope=shared"
			}
			var params []string
			if q.Get("archived") == "true" {
				params = append(params, "archived=true")
			}
			if labels := passThroughQuery(r, "label"); labels != "" {
				params = append(params, labels[1:])
			}
			if len(params) > 0 {
				return "/conversations?" + strings.Join(params, "&")
			}
			return "/conversations"
		}, noBody, textJSON},
		{"POST /api/conversations", fixed("/conversations"), jsonBodyIfAny, textJSON},
		// The bulk delete's all_matching mode takes its filter from label=
		// (#279); without it the delete matches every chat the unfiltered
		// mode does (each of the caller's temporary chats).
		{"DELETE /api/conversations", func(r *http.Request) string {
			return "/conversations" + passThroughQuery(r, "label")
		}, jsonBodyIfAny, textJSON},
		{"PATCH /api/conversations/bulk", fixed("/conversations/bulk"), jsonBodyIfAny, textJSON},
		{"GET /api/conversations/order", fixed("/conversations/order"), noBody, textJSON},
		// Which of the caller's chats have a turn running, for the owner's
		// delete, archive and stop-sharing confirmations.
		{"GET /api/conversations/inflight", fixed("/conversations/inflight"), noBody, textJSON},
		{"PUT /api/conversations/order", fixed("/conversations/order"), jsonBodyIfAny, textJSON},
		{"GET /api/approval-alert-prefs", fixed("/approval-alert-prefs"), noBody, passthroughJSON},
		{"PUT /api/approval-alert-prefs", fixed("/approval-alert-prefs"), jsonBodyIfAny, passthroughJSON},
		{"GET /api/patrol-alert-prefs", fixed("/patrol-alert-prefs"), noBody, passthroughJSON},
		{"PUT /api/patrol-alert-prefs", fixed("/patrol-alert-prefs"), jsonBodyIfAny, passthroughJSON},
		{"GET /api/reply-alert-prefs", fixed("/reply-alert-prefs"), noBody, passthroughJSON},
		{"PUT /api/reply-alert-prefs", fixed("/reply-alert-prefs"), jsonBodyIfAny, passthroughJSON},
		// Linking a chat app that approval cards are answered from
		// (docs/SLACK-APPROVALS.md).
		{"GET /api/approval-messengers", fixed("/approval-messengers"), noBody, passthroughJSON},
		{"PUT /api/approval-messengers/{name}", approvalMessenger(""), jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/approval-messengers/{name}", approvalMessenger(""), noBody, passthroughJSON},
		{"POST /api/approval-messengers/{name}/code", approvalMessenger("/code"), jsonBodyIfAny, passthroughJSON},
		{"GET /api/sidebar", fixed("/sidebar"), noBody, textJSON},
		{"PUT /api/sidebar", fixed("/sidebar"), jsonBodyIfAny, textJSON},
		{"GET /api/email-grants", fixed("/email-grants"), noBody, textJSON},
		{"DELETE /api/email-grants/{id}", func(r *http.Request) string { return "/email-grants/" + p(r, "id") }, noBody, textOK},
		{"DELETE /api/sidebar", fixed("/sidebar"), jsonBodyIfAny, textJSON},
		// omit_history, the history window (limit/before/from,
		// docs/CHAT-HISTORY-WINDOW.md) and the sends asked about (sent,
		// docs/CHAT-STREAM-RECOVERY.md): the only parameters of the read a
		// browser may name. approval_id and the terminal's review flags stay
		// off this route, as they always were.
		{"GET /api/conversations/{id}", func(r *http.Request) string {
			return conv(r) + passThroughQuery(r, "omit_history", "limit", "before", "from", "sent")
		}, noBody, textJSON},
		{"DELETE /api/conversations/{id}", conv, noBody, textOK},
		{"POST /api/conversations/{id}/approval-groups/{groupId}", func(r *http.Request) string {
			return conv(r) + "/approval-groups/" + p(r, "groupId")
		}, jsonBodyIfAny, textJSON},
		{"GET /api/conversations/{id}/approvals/{approvalId}", func(r *http.Request) string {
			return conv(r) + "?approval_id=" + p(r, "approvalId")
		}, noBody, textJSON},
		{"POST /api/conversations/{id}/approvals/{approvalId}", func(r *http.Request) string {
			return conv(r) + "/approvals/" + p(r, "approvalId")
		}, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/approvals/{approvalId}/stop", func(r *http.Request) string {
			return conv(r) + "/approvals/" + p(r, "approvalId") + "/stop"
		}, noBody, textJSON},
		{"GET /api/conversations/{id}/admin-note", func(r *http.Request) string { return conv(r) + "/admin-note" }, noBody, textJSON},
		{"POST /api/conversations/{id}/admin-note", func(r *http.Request) string { return conv(r) + "/admin-note" }, jsonBodyAlways, textJSON},
		{"POST /api/conversations/{id}/archive", func(r *http.Request) string { return conv(r) + "/archive" }, jsonBodyIfAny, textOK},
		{"POST /api/conversations/{id}/auto-approve", func(r *http.Request) string { return conv(r) + "/auto-approve" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/autosubmit/pause", func(r *http.Request) string { return conv(r) + "/autosubmit/pause" }, jsonBodyIfAny, textJSON},
		{"POST /api/chat/conversations/{id}/autosubmit/pause", func(r *http.Request) string { return conv(r) + "/autosubmit/pause" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/branch", func(r *http.Request) string { return conv(r) + "/branch" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/cancel", func(r *http.Request) string { return conv(r) + "/cancel" }, noBody, textOK},
		{"POST /api/conversations/{id}/finish", func(r *http.Request) string { return conv(r) + "/finish" }, jsonBodyIfAny, textJSON},
		{"GET /api/conversations/{id}/inflight", func(r *http.Request) string { return conv(r) + "/inflight" }, noBody, textJSON},
		{"GET /api/conversations/{id}/mcp-servers", func(r *http.Request) string { return conv(r) + "/mcp-servers" }, noBody, textJSON},
		{"POST /api/conversations/{id}/mcp-servers", func(r *http.Request) string { return conv(r) + "/mcp-servers" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/model", func(r *http.Request) string { return conv(r) + "/model" }, jsonBodyIfAny, textOK},
		{"GET /api/conversations/{id}/multiplayer", func(r *http.Request) string { return conv(r) + "/multiplayer" }, noBody, textJSON},
		{"POST /api/conversations/{id}/multiplayer", func(r *http.Request) string { return conv(r) + "/multiplayer" }, jsonBodyIfAny, textJSON},
		{"GET /api/conversations/{id}/outputs", func(r *http.Request) string { return conv(r) + "/outputs" }, noBody, passthroughJSON},
		{"POST /api/conversations/{id}/outputs/share", func(r *http.Request) string { return conv(r) + "/outputs/share" }, jsonBodyIfAny, passthroughJSON},
		{"POST /api/conversations/{id}/pin", func(r *http.Request) string { return conv(r) + "/pin" }, jsonBodyIfAny, textOK},
		{"POST /api/conversations/{id}/project", func(r *http.Request) string { return conv(r) + "/project" }, jsonBodyIfAny, passthroughJSON},
		{"POST /api/conversations/{id}/promote-to-task", func(r *http.Request) string { return conv(r) + "/promote-to-task" }, noBody, textJSON},
		{"GET /api/conversations/{id}/queue", func(r *http.Request) string { return conv(r) + "/queue" }, noBody, jsonForced},
		{"GET /api/conversations/{id}/queue/inputs/{inputId}", func(r *http.Request) string {
			return conv(r) + "/queue/inputs/" + p(r, "inputId")
		}, noBody, jsonForced},
		{"DELETE /api/conversations/{id}/queue/{inputId}", func(r *http.Request) string {
			return conv(r) + "/queue/" + p(r, "inputId")
		}, noBody, jsonForcedOK},
		{"POST /api/conversations/{id}/queue/{inputId}/send-now", func(r *http.Request) string {
			return conv(r) + "/queue/" + p(r, "inputId") + "/send-now"
		}, noBody, jsonForcedOK},
		{"GET /api/conversations/{id}/schedules", func(r *http.Request) string { return withRawQuery(conv(r)+"/schedules", r) }, noBody, jsonForced},
		{"POST /api/conversations/{id}/schedules", func(r *http.Request) string { return conv(r) + "/schedules" }, jsonBodyIfAny, jsonForced},
		{"PATCH /api/conversations/{id}/schedules/{scheduleId}", func(r *http.Request) string {
			return conv(r) + "/schedules/" + p(r, "scheduleId")
		}, jsonBodyIfAny, jsonForced},
		{"DELETE /api/conversations/{id}/schedules/{scheduleId}", func(r *http.Request) string {
			return conv(r) + "/schedules/" + p(r, "scheduleId")
		}, noBody, jsonForced},
		{"POST /api/conversations/{id}/schedules/{scheduleId}/run-now", func(r *http.Request) string {
			return conv(r) + "/schedules/" + p(r, "scheduleId") + "/run-now"
		}, noBody, jsonForced},
		{"POST /api/conversations/{id}/rename", func(r *http.Request) string { return conv(r) + "/rename" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/share", func(r *http.Request) string { return conv(r) + "/share" }, jsonBodyIfAny, textJSON},
		{"DELETE /api/conversations/{id}/share", func(r *http.Request) string { return conv(r) + "/share" }, noBody, textOK},
		{"POST /api/conversations/{id}/share-with-team", func(r *http.Request) string { return conv(r) + "/share-with-team" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/suggest-prompt", func(r *http.Request) string { return conv(r) + "/suggest-prompt" }, noBody, textJSON},
		{"GET /api/conversations/{id}/team-link", func(r *http.Request) string { return conv(r) + "/team-link" }, noBody, passthroughJSON},
		{"POST /api/conversations/{id}/transfer", func(r *http.Request) string { return conv(r) + "/transfer" }, jsonBodyIfAny, textJSON},
		{"POST /api/conversations/{id}/truncate", func(r *http.Request) string { return withRawQuery(conv(r)+"/truncate", r) }, noBody, textOK},
		{"GET /api/conversations/{id}/turns/{turnId}", func(r *http.Request) string {
			return conv(r) + "/turns/" + p(r, "turnId")
		}, noBody, textJSON},

		// ── memories ──
		{"GET /api/memories", func(r *http.Request) string { return "/memories" + passThroughQuery(r, "conversation_id") }, noBody, textJSON},
		{"POST /api/memories", fixed("/memories"), jsonBodyIfAny, textJSON},
		{"POST /api/attachments/reuse", fixed("/attachments/reuse"), jsonBodyAlways, textJSON},
		{"PATCH /api/memories/{memoryId}", func(r *http.Request) string { return "/memories/" + p(r, "memoryId") }, jsonBodyIfAny, textJSON},
		{"DELETE /api/memories/{memoryId}", func(r *http.Request) string { return "/memories/" + p(r, "memoryId") }, noBody, textPlainFallback},
		{"POST /api/memories/{memoryId}/accept", func(r *http.Request) string { return "/memories/" + p(r, "memoryId") + "/accept" }, jsonBodyIfAny, textJSON},
		{"POST /api/memories/{memoryId}/undo", func(r *http.Request) string { return "/memories/" + p(r, "memoryId") + "/undo" }, noBody, textPlainFallback},
		{"GET /api/memories/prefs", fixed("/memories/prefs"), noBody, textJSON},
		{"PUT /api/memories/prefs", fixed("/memories/prefs"), jsonBodyAlways, textJSON},
		{"POST /api/memories/team-chats", fixed("/memories/team-chats"), jsonBodyAlways, textJSON},
		{"POST /api/memories/proposals/dismiss", fixed("/memories/proposals/dismiss"), jsonBodyAlways, textJSON},
		{"POST /api/memories/consolidate/preview", fixed("/memories/consolidate/preview"), noBody, textJSON},
		{"POST /api/memories/consolidate/apply", fixed("/memories/consolidate/apply"), jsonBodyAlways, textJSON},

		// ── projects ──
		{"GET /api/projects", fixed("/projects"), noBody, textJSON},
		{"POST /api/projects", fixed("/projects"), jsonBodyIfAny, textJSON},
		{"GET /api/projects/{pid}", func(r *http.Request) string { return "/projects/" + p(r, "pid") }, noBody, textJSON},
		{"PATCH /api/projects/{pid}", func(r *http.Request) string { return "/projects/" + p(r, "pid") }, jsonBodyIfAny, textJSON},
		{"DELETE /api/projects/{pid}", func(r *http.Request) string { return "/projects/" + p(r, "pid") }, noBody, textJSON},
		{"GET /api/projects/{pid}/conversations", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/conversations" }, noBody, passthroughJSON},
		{"GET /api/projects/{pid}/export", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/export" }, noBody, passthroughJSON},
		{"GET /api/projects/{pid}/impact", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/impact" }, noBody, passthroughJSON},
		{"GET /api/projects/{pid}/members", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/members" }, noBody, passthroughJSON},
		{"GET /api/projects/{pid}/memories", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/memories" }, noBody, textJSON},
		{"POST /api/projects/{pid}/memories", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/memories" }, jsonBodyIfAny, textJSON},
		{"PATCH /api/projects/{pid}/memories/{memoryId}", func(r *http.Request) string {
			return "/projects/" + p(r, "pid") + "/memories/" + p(r, "memoryId")
		}, jsonBodyIfAny, textJSON},
		{"DELETE /api/projects/{pid}/memories/{memoryId}", func(r *http.Request) string {
			return "/projects/" + p(r, "pid") + "/memories/" + p(r, "memoryId")
		}, noBody, textPlainFallback},
		{"GET /api/projects/{pid}/my-state", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/my-state" }, noBody, passthroughJSON},
		{"PUT /api/projects/{pid}/my-state", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/my-state" }, jsonBodyIfAny, passthroughJSON},
		{"GET /api/projects/{pid}/team-conversations", func(r *http.Request) string {
			return "/projects/" + p(r, "pid") + "/team-conversations"
		}, noBody, passthroughJSON},
		{"POST /api/projects/{pid}/transfer", func(r *http.Request) string { return "/projects/" + p(r, "pid") + "/transfer" }, jsonBodyIfAny, textJSON},

		// ── browser push ──
		{"POST /api/push/renew", fixed("/push/renew"), jsonBodyIfAny, textJSON},
		{"POST /api/push/status", fixed("/push/status"), jsonBodyIfAny, textJSON},
		{"POST /api/push/subscribe", fixed("/push/subscribe"), jsonBodyIfAny, textJSON},
		{"DELETE /api/push/unsubscribe", fixed("/push/unsubscribe"), jsonBodyIfAny, textJSON},
		{"GET /api/push/vapid-public-key", fixed("/push/vapid-public-key"), noBody, textJSON},

		// ── per-user remote MCP servers ──
		{"GET /api/remote-mcp-servers", fixed("/remote-mcp-servers"), noBody, textJSON},
		{"POST /api/remote-mcp-servers", fixed("/remote-mcp-servers"), jsonBodyIfAny, textJSON},
		{"DELETE /api/remote-mcp-servers/{id}", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") }, noBody, textOK},
		{"PUT /api/remote-mcp-servers/{id}/account", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/account" }, jsonBodyAlways, textJSON},
		{"POST /api/remote-mcp-servers/{id}/authorize", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/authorize" }, noBody, textJSON},
		{"POST /api/remote-mcp-servers/{id}/default", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/default" }, noBody, textJSON},
		{"PUT /api/remote-mcp-servers/{id}/key", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/key" }, jsonBodyAlways, textJSON},
		{"POST /api/remote-mcp-servers/{id}/shares", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/shares" }, jsonBodyAlways, textOK},
		{"DELETE /api/remote-mcp-servers/{id}/shares/{grantee}", func(r *http.Request) string {
			return "/remote-mcp-servers/" + p(r, "id") + "/shares/" + p(r, "grantee")
		}, noBody, textOK},
		{"POST /api/remote-mcp-servers/{id}/signout", func(r *http.Request) string { return "/remote-mcp-servers/" + p(r, "id") + "/signout" }, noBody, out{statusOnly: true}},

		// ── shared file library ──
		{"GET /api/shared-files", fixed("/shared-files"), noBody, passthroughJSON},
		{"PATCH /api/shared-files/{id}", func(r *http.Request) string { return "/shared-files/" + p(r, "id") }, jsonBodyIfAny, passthroughJSON},
		{"DELETE /api/shared-files/{id}", func(r *http.Request) string { return "/shared-files/" + p(r, "id") }, noBody, passthroughJSON},

		// ── co-piloted live browser sessions ──
		{"GET /api/browser-sessions/{id}/view", func(r *http.Request) string {
			return withRawQuery("/browser-sessions/"+p(r, "id")+"/view", r)
		}, noBody, out{headers: contentTypeOnly, ctFallback: "text/html; charset=utf-8", firstPartyHTML: true}},
		{"GET /api/browser-sessions/{id}/copilot.js", func(r *http.Request) string {
			return withRawQuery("/browser-sessions/"+p(r, "id")+"/copilot.js", r)
		}, noBody, out{headers: contentTypeOnly, ctFallback: "application/javascript; charset=utf-8"}},
		{"POST /api/browser-sessions/{id}/input", func(r *http.Request) string {
			return withRawQuery("/browser-sessions/"+p(r, "id")+"/input", r)
		}, jsonBodyIfAny, textJSON},
		{"POST /api/browser-sessions/{id}/close", func(r *http.Request) string {
			return withRawQuery("/browser-sessions/"+p(r, "id")+"/close", r)
		}, noBody, textJSON},
	}
}

func (g *Gateway) registerAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/", g.notFoundAPI)

	for _, rt := range chatRoutes() {
		mux.HandleFunc(rt.pattern, g.handleChatRoute(rt))
	}

	// GET /api/projects/{id}/files validates ?focus before forwarding it: an
	// id the panel highlights, never a free-form string.
	mux.HandleFunc("GET /api/projects/{pid}/files", func(w http.ResponseWriter, r *http.Request) {
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		target := "/projects/" + p(r, "pid") + "/files"
		if r.URL.Query().Has("focus") {
			focus := r.URL.Query().Get("focus")
			if !projectFocusID.MatchString(focus) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid focus"})
				return
			}
			target += "?focus=" + encodeURIComponent(focus)
		}
		g.dispatch(w, r, g.chat, "chat-server", call{method: http.MethodGet, target: target, header: http.Header{}, who: sessionPrincipal(s), detach: true}, passthroughJSON)
	})

	// GET /api/conversations/{id}/team-view forwards If-None-Match so a
	// teammate's poll can be answered 304.
	mux.HandleFunc("GET /api/conversations/{id}/team-view", func(w http.ResponseWriter, r *http.Request) {
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		if v := r.Header.Get("If-None-Match"); v != "" {
			h.Set("If-None-Match", v)
		}
		g.dispatch(w, r, g.chat, "chat-server", call{method: http.MethodGet, target: conv(r) + "/team-view", header: h, who: who, detach: true}, passthroughJSON)
	})

	g.registerStreams(mux)
	g.registerFiles(mux)
	g.registerAuth(mux)
	g.registerBrand(mux)
	g.registerModels(mux)
	g.registerOrchestrator(mux)
}
