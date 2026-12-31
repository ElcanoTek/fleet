package webui

// The one route that shows a workspace document inside the app
// (docs/adr/0139): an HTML file or a PDF in the chat's side panel. Every other
// route that serves workspace bytes forces such a file to download (files.go).

import (
	"net/http"
	"path"
	"strings"
)

// htmlPreviewPolicy is what a previewed HTML file may do. The file was written
// by a model, perhaps from a web page or an email someone else wrote, so it is
// treated as hostile. Its scripts run (a deck or a chart is nothing without
// them) in an origin of its own, without the reader's session, and it can load
// nothing: everything it shows is inside the file.
//
// The page around it adds the last part: its frame-src 'self'
// (contentSecurityPolicy) stops the file from sending its own frame elsewhere.
var htmlPreviewPolicy = strings.Join([]string{
	"sandbox allow-scripts",
	"default-src 'none'",
	"script-src 'unsafe-inline' data: blob:",
	"style-src 'unsafe-inline' data: blob:",
	"img-src data: blob:",
	"font-src data: blob:",
	"media-src data: blob:",
	"base-uri 'none'",
	"form-action 'none'",
	"frame-ancestors 'self'",
}, "; ")

// pdfPreviewPolicy: the browser's own viewer draws a PDF, apart from this
// origin. No sandbox: browsers differ in whether their viewer runs in one.
const pdfPreviewPolicy = "default-src 'none'; style-src 'unsafe-inline'; object-src 'self'; frame-ancestors 'self'"

// previewKind is how a file name may be shown: its forced Content-Type and its
// policy. The type comes from the name, never from the bytes or upstream, so a
// document renamed to .pdf is only ever a broken PDF.
func previewKind(name string) (contentType, policy string, ok bool) {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8", htmlPreviewPolicy, true
	case ".pdf":
		return "application/pdf", pdfPreviewPolicy, true
	}
	return "", "", false
}

// GET /api/conversations/{id}/preview/{path...} — who may read the file is
// decided by the workspace file handler, which this asks for it.
func (g *Gateway) handlePreview(w http.ResponseWriter, r *http.Request) {
	s := g.session(r)
	if s == nil {
		unauthorized(w)
		return
	}
	tail, name := catchAll(r, 4)
	contentType, policy, ok := previewKind(name)
	if !ok {
		http.Error(w, "this file has no preview", http.StatusUnsupportedMediaType)
		return
	}
	// Only as a frame: opened as a page of its own, an HTML file would be
	// outside the frame-src that keeps it from leaving. Browsers that do not
	// send the header still get the policy.
	if d := r.Header.Get("Sec-Fetch-Dest"); policy == htmlPreviewPolicy && d != "" && d != "iframe" {
		http.Error(w, "this file opens in the chat's side panel", http.StatusForbidden)
		return
	}
	g.dispatch(w, r, g.chat, "chat-server", call{
		method: http.MethodGet,
		target: "/conversations/" + p(r, "id") + "/workspace/" + tail,
		header: http.Header{}, who: sessionPrincipal(s),
	}, out{
		headers:     []string{"Content-Length", "Cache-Control", "Last-Modified", "ETag"},
		ctForce:     contentType,
		plainErrors: true,
		status200:   true,
		onSuccess: func(dst, _ http.Header) {
			dst.Set("Content-Security-Policy", policy)
			// It would refuse the app's own frame; frame-ancestors replaces it.
			dst.Del("X-Frame-Options")
			dst.Set("Referrer-Policy", "no-referrer")
			dst.Set("X-DNS-Prefetch-Control", "off")
			dst.Set("Cross-Origin-Resource-Policy", "same-origin")
		},
	})
}
