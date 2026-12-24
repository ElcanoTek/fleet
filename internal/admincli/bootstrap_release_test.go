// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBootstrapVerifiesBeforeRunningTheRelease — with no --tag, bootstrap asks
// for the newest PUBLISHED release and verifies it before anything it carries
// runs. The fixture serves no assets, so it must stop there, with no operator
// files or state written and no git command run.
func TestBootstrapVerifiesBeforeRunningTheRelease(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("a bootstrap run as root would change this host")
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v2026.11.01.1"}`))
	}))
	defer api.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	base := t.TempDir()
	shim, log := filepath.Join(base, "shim"), filepath.Join(base, "git.log")
	_ = os.MkdirAll(shim, 0o755)
	_ = os.WriteFile(filepath.Join(shim, "git"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"), 0o755)
	deploy, state := filepath.Join(base, "deploy"), filepath.Join(base, "state")
	out, err := runScript(t, []string{"PATH=" + shim + ":" + os.Getenv("PATH"), "FLEET_RELEASE_LATEST_URL=" + api.URL,
		"FLEET_RELEASE_BASE_URL=" + dead.URL, "FLEET_COSIGN_URL=" + dead.URL, "FLEET_RELEASE_CACHE_DIR=" + filepath.Join(base, "cache"),
		"FLEET_STATE_DIR=" + state, "FLEET_DEPLOY_DIR=" + deploy, "FLEET_ENV_FILE=" + filepath.Join(base, "fleet.env")},
		"bootstrap.sh", "--postgres=external")
	if err == nil || !strings.Contains(out, "release v2026.11.01.1 could not be downloaded and verified") || !strings.Contains(out, "nothing was installed") {
		t.Fatalf("want a refusal of the unverified release, got err=%v\n%s", err, out)
	}
	for _, p := range []string{deploy, state, log} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s exists after a refused release\n%s", p, out)
		}
	}
}

// TestBootstrapStagedMarkerNeedsAStagedRelease — the internal hand-over marker
// is not a way around verification.
func TestBootstrapStagedMarkerNeedsAStagedRelease(t *testing.T) {
	t.Parallel()

	out, err := runScript(t, []string{"FLEET_BOOTSTRAP_STAGED=1", "FLEET_RELEASE_TAG=v2026.11.01.1", "FLEET_RELEASE_CACHE_DIR=" + t.TempDir(),
		"FLEET_ENV_FILE=" + filepath.Join(t.TempDir(), "fleet.env")}, "bootstrap.sh", "--postgres=external")
	if err == nil || !strings.Contains(out, "no verified release is staged") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, _ := d.Info()
		return os.WriteFile(target, b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}
