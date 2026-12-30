package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/store"
)

const pngSignature = "\x89PNG\r\n\x1a\n"

func writeEmailLogo(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "email-logo.png")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pngDataURL(content string) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(content))
}

func emailArgs(t *testing.T, content string, inline ...any) string {
	t.Helper()
	args := map[string]any{"to_email": "a@b.example", "subject": "s", "content": content}
	if inline != nil {
		args["inline_attachments"] = inline
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func emailContent(t *testing.T, raw, convID, logo string) string {
	t.Helper()
	content, ok := summarizeSendEmailInput("preview_email", raw, convID, true, logo)["content"].(string)
	if !ok {
		t.Fatal("summary has no content")
	}
	return content
}

// TestEmailPreview_BrandLogoFallsBackToBundle pins the rewrite in either case,
// with and without a conversation, and that no other reference is touched.
func TestEmailPreview_BrandLogoFallsBackToBundle(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	logo := writeEmailLogo(t, pngSignature+"bundle")
	raw := emailArgs(t, `<img src="cid:brand-logo"><img src='CID:Brand-Logo'><img src="cid:brand-logo-dark"><img src="cid:chart">`)
	url := pngDataURL(pngSignature + "bundle")
	want := `<img src="` + url + `"><img src='` + url + `'><img src="cid:brand-logo-dark"><img src="cid:chart">`
	for _, convID := range []string{"", "conv-without-a-directory"} {
		if got := emailContent(t, raw, convID, logo); got != want {
			t.Errorf("conversation %q: content = %q, want %q", convID, got, want)
		}
	}
}

// TestEmailPreview_BrandLogoAttachmentWins pins that the file the email would
// carry is the one shown, and that the bundle's never stands in for one that
// cannot be shown.
func TestEmailPreview_BrandLogoAttachmentWins(t *testing.T) {
	const convID = "conv-logo"
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, convID), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"own.png": "own", "chart.png": "chart"} {
		if err := os.WriteFile(filepath.Join(root, convID, name), []byte(pngSignature+content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logo := writeEmailLogo(t, pngSignature+"bundle")
	const html = `<img src="cid:brand-logo"><img src="cid:chart">`
	chart := map[string]any{"cid": "chart", "path": "chart.png"}
	for name, tc := range map[string]struct {
		inline []any
		want   string // what cid:brand-logo becomes
	}{
		"own logo":        {[]any{chart, map[string]any{"cid": "Brand-Logo", "path": "own.png"}}, pngDataURL(pngSignature + "own")},
		"content_id key":  {[]any{chart, map[string]any{"content_id": "brand-logo", "file": "own.png"}}, pngDataURL(pngSignature + "own")},
		"unreadable logo": {[]any{chart, map[string]any{"cid": "brand-logo", "path": "gone.png"}}, "cid:brand-logo"},
		"only a chart":    {[]any{chart}, pngDataURL(pngSignature + "bundle")},
	} {
		want := `<img src="` + tc.want + `"><img src="` + pngDataURL(pngSignature+"chart") + `">`
		if got := emailContent(t, emailArgs(t, html, tc.inline...), convID, logo); got != want {
			t.Errorf("%s: content = %q, want %q", name, got, want)
		}
	}
}

// TestEmailPreview_UnusableBrandLogoIsNoOp pins that a missing, oversized or
// non-PNG bundle logo leaves the reference as it was.
func TestEmailPreview_UnusableBrandLogoIsNoOp(t *testing.T) {
	t.Parallel()
	const html = `<img src="cid:brand-logo">`
	for name, logo := range map[string]string{
		"none":      "",
		"gone":      filepath.Join(t.TempDir(), "gone.png"),
		"directory": t.TempDir(),
		"not a png": writeEmailLogo(t, "<html><script>x</script></html>"),
		"too large": writeEmailLogo(t, pngSignature+strings.Repeat("x", emailLogoMaxBytes)),
	} {
		if got := emailContent(t, emailArgs(t, html), "", logo); got != html {
			t.Errorf("%s: content = %.120q, want it unchanged", name, got)
		}
	}
}

// TestEmailCards_ShowBundleBrandLogo pins the wiring: the server's pending and
// settled cards show the loaded bundle's logo, and the stored arguments, which
// are what is sent, keep the reference.
func TestEmailCards_ShowBundleBrandLogo(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	s := &Server{clientConfig: &clientconfig.Bundle{EmailLogoPath: writeEmailLogo(t, pngSignature+"bundle")}}
	raw := emailArgs(t, `<img src="cid:brand-logo">`)
	rows := []store.Approval{{ID: "a", ToolName: "mcp_ses_outbound_send_email", ArgsJSON: raw, Status: "approved"}}
	want := `<img src="` + pngDataURL(pngSignature+"bundle") + `">`
	for name, cards := range map[string][]map[string]any{
		"pending": s.formatPendingApprovalCards(context.Background(), rows, "c1", "", false, false, true),
		"settled": s.formatResolvedApprovalCards(rows, "c1", false, true),
	} {
		summary, _ := cards[0]["summary"].(map[string]any)
		if summary["content"] != want {
			t.Errorf("%s card content = %v, want %q", name, summary["content"], want)
		}
	}
	if rows[0].ArgsJSON != raw {
		t.Errorf("stored arguments changed: %s", rows[0].ArgsJSON)
	}
	if got := (&Server{}).emailLogoPath(); got != "" {
		t.Errorf("no bundle: emailLogoPath = %q", got)
	}
}
