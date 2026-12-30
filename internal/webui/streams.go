// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"net/http"
	"strings"
)

// ssePassthroughHeaders are the response headers chat-server sets on an SSE
// response that the browser must receive. The stream routes REBUILD the
// header set rather than pass chat-server's through, so a header added
// server-side never arrives unless it is listed here — which had already
// happened once: the keepalive cadence was dropped and the client's liveness
// watchdog silently degraded (#1584). The conversation id rides a header
// because a brand-new chat's socket can die before its `conversation` frame
// (#1591), and the turn id so the client can show a turn whose response it did
// not expect to be one (docs/CHAT-STREAM-RECOVERY.md, "A message sent just as an
// answer ends"). scripts/check_sse_passthrough_headers_test.go pins this list
// against what the Go producer sets.
var ssePassthroughHeaders = []string{
	"X-Fleet-Heartbeat-Interval-Ms",
	"X-Fleet-Conversation-Id",
	"X-Fleet-Turn-Id",
}

// sseOut re-emits a chat SSE stream: the fixed streaming header set plus the
// pass-through list, status 200; a non-2xx is forwarded as its plain body,
// and a 2xx that is not an event stream (POST /chat's JSON queue
// acknowledgement) with its own status and Content-Type (out.streamOnly).
var sseOut = out{
	plainErrors: true,
	status200:   true,
	streamOnly:  true,
	onSuccess: func(dst, src http.Header) {
		dst.Set("Content-Type", "text/event-stream; charset=utf-8")
		dst.Set("Cache-Control", "no-cache, no-transform")
		// Tells a buffering proxy (nginx) not to hold frames back.
		dst.Set("X-Accel-Buffering", "no")
		for _, name := range ssePassthroughHeaders {
			if v := src.Get(name); v != "" {
				dst.Set(name, v)
			}
		}
	},
}

// isEventStream reports whether upstream answered with a Server-Sent Events
// body (media type text/event-stream, any parameters).
func isEventStream(h http.Header) bool {
	mt, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mt), "text/event-stream")
}

func (g *Gateway) registerStreams(mux *http.ServeMux) {
	// POST /api/chat — one chat turn, streamed back as SSE. The body is
	// chat-server's /chat contract, forwarded verbatim. An input queued behind
	// a running turn is answered as JSON (202, or 200 on a replay), not SSE.
	mux.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		if !g.verifyOrigin(w, r) {
			return
		}
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		c := call{method: http.MethodPost, target: "/chat", header: h, who: who}
		c.body, c.contentLength = jsonBody(r, h)
		g.dispatch(w, r, g.chat, "chat-server", c, sseOut)
	})

	// GET /api/conversations/{id}/stream — reattach to an in-flight turn after
	// a reload or a phone's screen lock. Forwards Last-Event-ID and the whole
	// query (turn_id). A 204 means nothing to replay.
	mux.HandleFunc("GET /api/conversations/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		if v := r.Header.Get("Last-Event-ID"); v != "" {
			h.Set("Last-Event-ID", v)
		}
		target := withRawQuery("/conversations/"+p(r, "id")+"/stream", r)
		g.dispatch(w, r, g.chat, "chat-server", call{method: http.MethodGet, target: target, header: h, who: who}, sseOut)
	})

	// POST /api/conversations/{id}/summarize — "summarize and continue",
	// streamed (summary.delta / summary.completed / summary.error). The body
	// defaults to {} (the model falls back to the conversation's own).
	mux.HandleFunc("POST /api/conversations/{id}/summarize", func(w http.ResponseWriter, r *http.Request) {
		if !g.verifyOrigin(w, r) {
			return
		}
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		h.Set("Content-Type", "application/json")
		c := call{method: http.MethodPost, target: "/conversations/" + p(r, "id") + "/summarize", header: h, who: who}
		c.body, c.contentLength = bodyOrNil(r)
		if c.body == nil {
			c.body, c.contentLength = strings.NewReader("{}"), 2
		}
		g.dispatch(w, r, g.chat, "chat-server", c, out{
			headers:    contentTypeOnly,
			ctFallback: "text/event-stream",
			onSuccess:  func(dst, _ http.Header) { dst.Set("Cache-Control", "no-cache, no-transform") },
			onError:    func(dst http.Header) { dst.Set("Cache-Control", "no-cache, no-transform") },
		})
	})

	// GET /api/orchestrator/tasks/{id}/stream — a scheduled run's live log
	// (#508), cookie session or bearer, Last-Event-ID forwarded.
	mux.HandleFunc("GET /api/orchestrator/tasks/{taskId}/stream", func(w http.ResponseWriter, r *http.Request) {
		auth, ok := g.resolveOrchAuth(r)
		if !ok {
			unauthorized(w)
			return
		}
		h, who := g.orchHeaders(auth), auth.who
		h.Set("Accept", "text/event-stream")
		if v := r.Header.Get("Last-Event-ID"); v != "" {
			h.Set("Last-Event-ID", v)
		}
		g.dispatch(w, r, g.orch, "orchestrator", call{method: http.MethodGet, target: "/tasks/" + p(r, "taskId") + "/stream", header: h, who: who}, out{
			headers:    contentTypeOnly,
			ctFallback: "application/json",
			status200:  true,
			onSuccess: func(dst, _ http.Header) {
				dst.Set("Content-Type", "text/event-stream")
				dst.Set("Cache-Control", "no-cache, no-transform")
				dst.Set("X-Accel-Buffering", "no")
			},
		})
	})

	// GET /api/browser-sessions/{id}/stream — live Co-Pilot browser JPEG screencast stream.
	mux.HandleFunc("GET /api/browser-sessions/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		s := g.session(r)
		if s == nil {
			unauthorized(w)
			return
		}
		h, who := http.Header{}, sessionPrincipal(s)
		target := withRawQuery("/browser-sessions/"+p(r, "id")+"/stream", r)
		g.dispatch(w, r, g.chat, "chat-server", call{method: http.MethodGet, target: target, header: h, who: who}, sseOut)
	})
}
