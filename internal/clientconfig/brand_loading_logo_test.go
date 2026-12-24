package clientconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const animatedSVG = `<?xml version="1.0" encoding="UTF-8"?>
<!-- a mark -->
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">
  <style>.on{animation:spin 2s linear infinite}@keyframes spin{to{transform:rotate(360deg)}}
  @media (prefers-reduced-motion: reduce){.on{animation:none}}</style>
  <g class="on"><circle cx="5" cy="5" r="4"/></g>
</svg>`

// loadingBundle writes content at rel in a temp bundle and points
// branding.loading_logo at it.
func loadingBundle(t *testing.T, rel, content string) *Bundle {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return &Bundle{Dir: dir, Branding: Branding{LoadingLogo: rel}}
}

func TestResolveBrandLoadingLogo_Accepts(t *testing.T) {
	t.Parallel()
	atCap := `<svg xmlns="http://www.w3.org/2000/svg">` + strings.Repeat(" ", BrandLoadingLogoMaxBytes-len(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)) + `</svg>`
	for name, content := range map[string]string{"animated": animatedSVG, "exactly at the cap": atCap} {
		b := loadingBundle(t, "assets/loading.svg", content)
		if err := b.resolveBranding(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasSuffix(b.BrandLoadingLogoPath, filepath.Join("assets", "loading.svg")) {
			t.Errorf("%s: BrandLoadingLogoPath = %q", name, b.BrandLoadingLogoPath)
		}
		if b.BrandLogoPath != "" || b.BrandShareImagePath != "" {
			t.Errorf("%s: another brand path was set: %q %q", name, b.BrandLogoPath, b.BrandShareImagePath)
		}
	}
}

func TestResolveBrandLoadingLogo_EmptyIsValid(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"", "   "} {
		b := &Bundle{Dir: t.TempDir(), Branding: Branding{LoadingLogo: rel}}
		if err := b.resolveBrandLoadingLogo(); err != nil || b.BrandLoadingLogoPath != "" || b.Branding.LoadingLogo != "" {
			t.Errorf("%q: err=%v path=%q field=%q", rel, err, b.BrandLoadingLogoPath, b.Branding.LoadingLogo)
		}
	}
}

func wantLoadingLogoError(t *testing.T, b *Bundle, want string) {
	t.Helper()
	err := b.resolveBrandLoadingLogo()
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "branding.loading_logo") {
		t.Errorf("err = %v, want it to name branding.loading_logo and say %q", err, want)
	}
	if b.BrandLoadingLogoPath != "" {
		t.Errorf("BrandLoadingLogoPath = %q, want it unset on failure", b.BrandLoadingLogoPath)
	}
}

func TestResolveBrandLoadingLogo_RejectsPaths(t *testing.T) {
	t.Parallel()
	for rel, want := range map[string]string{
		"/etc/passwd.svg":              "bundle-relative",
		"../outside.svg":               "bundle-relative",
		"assets/../../outside.svg":     "bundle-relative",
		"assets/missing.svg":           "no such file",
		"assets/loading.html":          "unsupported extension",
		"assets/loading":               "unsupported extension",
		"https://cdn.example/logo.svg": "no such file",
	} {
		b := loadingBundle(t, "assets/loading.svg", animatedSVG)
		b.Branding.LoadingLogo = rel
		t.Run(rel, func(t *testing.T) { wantLoadingLogoError(t, b, want) })
	}
	// Types branding.logo allows, which cannot be animated with CSS.
	for _, ext := range []string{".png", ".webp", ".jpg", ".jpeg", ".ico"} {
		t.Run(ext, func(t *testing.T) {
			wantLoadingLogoError(t, loadingBundle(t, "loading"+ext, animatedSVG), "must be an .svg")
		})
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "loading.svg"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantLoadingLogoError(t, &Bundle{Dir: dir, Branding: Branding{LoadingLogo: "loading.svg"}}, "not a regular file")
}

func TestResolveBrandLoadingLogo_Symlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privilege on Windows")
	}
	t.Parallel()
	link := func(target string) *Bundle {
		b := loadingBundle(t, "real.png", animatedSVG)
		if target == "" {
			target = filepath.Join(b.Dir, "real.png")
		}
		if err := os.Symlink(target, filepath.Join(b.Dir, "loading.svg")); err != nil {
			t.Fatal(err)
		}
		b.Branding.LoadingLogo = "loading.svg"
		return b
	}
	outside := loadingBundle(t, "secret.svg", animatedSVG)
	wantLoadingLogoError(t, link(filepath.Join(outside.Dir, "secret.svg")), "outside the bundle")
	// Inside the bundle, but served as the type of the file it points at.
	wantLoadingLogoError(t, link(""), "must be an .svg")
}

func TestResolveBrandLoadingLogo_RejectsContent(t *testing.T) {
	t.Parallel()
	svg := func(inner string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:s="http://www.w3.org/2000/svg">` + inner + `</svg>`
	}
	for name, c := range map[string]struct{ content, want string }{
		"script":              {svg(`<script>alert(1)</script>`), "<script>"},
		"upper-case script":   {svg(`<SCRIPT href="x.js"/>`), "<script>"},
		"namespaced script":   {svg(`<s:script>alert(1)</s:script>`), "<script>"},
		"script in a comment": {svg(`<!-- <script>x</script> -->`), "<script>"},
		"onload on the root":  {`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "event handlers"},
		"handler, newline":    {svg("<g\nonClick\n=\n'alert(1)'/>"), "event handlers"},
		"malformed":           {svg(`<g>`), "well-formed"},
		"not an SVG":          {`<html><body/></html>`, "root element is <html>"},
		"empty":               {"", "no <svg> element"},
		"over the cap":        {svg(strings.Repeat(" ", BrandLoadingLogoMaxBytes)), "larger than 256 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			wantLoadingLogoError(t, loadingBundle(t, "loading.svg", c.content), c.want)
		})
	}
}
