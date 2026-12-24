package clientconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEmailLogoPath pins that the bundle's email logo is found at its fixed
// path, and that a bundle without a usable one still loads.
func TestEmailLogoPath(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		place func(path string) error
		found bool
	}{
		"present":                {func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) }, true},
		"missing":                {func(string) error { return nil }, false},
		"directory":              {func(p string) error { return os.Mkdir(p, 0o700) }, false},
		"link out of the bundle": {func(p string) error { return os.Symlink(outside, p) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeManifest(t, "\n")
			if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.place(filepath.Join(dir, EmailLogoFile)); err != nil {
				t.Fatal(err)
			}
			b, err := Load(dir)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			want := ""
			if tc.found {
				root, err := filepath.EvalSymlinks(dir)
				if err != nil {
					t.Fatal(err)
				}
				want = filepath.Join(root, EmailLogoFile)
			}
			if b.EmailLogoPath != want {
				t.Errorf("EmailLogoPath = %q, want %q", b.EmailLogoPath, want)
			}
		})
	}
}
