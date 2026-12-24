// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestInstallShPinsMatch — install.sh runs with nothing of fleet on the box, so
// it carries the signer identity and the cosign pin itself. A copy that drifts
// verifies releases against the wrong trust, or refuses every one.
func TestInstallShPinsMatch(t *testing.T) {
	root := repoRoot(t)
	inst := readFile(t, root, "install.sh")
	lock := readFile(t, root, "internal/release/cosign.lock")
	lib := readFile(t, root, "scripts/lib/release.sh")
	pin := func(body, pattern string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)` + pattern).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no match for %s", pattern)
		}
		return m[1]
	}
	for _, c := range [][2]string{
		{pin(inst, `^COSIGN_VERSION="(.*)"$`), pin(lock, `^version (\S+)$`)},
		{pin(inst, `^COSIGN_SHA256_AMD64="(.*)"$`), pin(lock, `^linux/amd64 (\S+)$`)},
		{pin(inst, `^COSIGN_SHA256_ARM64="(.*)"$`), pin(lock, `^linux/arm64 (\S+)$`)},
		{pin(inst, `^RELEASE_REPO="(.*)"$`), pin(lib, `^FLEET_RELEASE_REPO="(.*)"$`)},
		{pin(inst, `^RELEASE_IDENTITY="(.*)"$`), pin(lib, `^FLEET_RELEASE_IDENTITY="(.*)"$`)},
		{pin(inst, `^RELEASE_ISSUER="(.*)"$`), pin(lib, `^FLEET_RELEASE_ISSUER="(.*)"$`)},
	} {
		if c[0] != c[1] {
			t.Errorf("install.sh has %q, the pin is %q", c[0], c[1])
		}
	}
	for _, gone := range []string{"git clone", "git -C", "/opt/fleet/src}"} {
		if strings.Contains(inst, gone) {
			t.Errorf("install.sh still contains %q: a box keeps no source checkout (ADR-0132)", gone)
		}
	}
}

// installSh runs body with install.sh's functions defined and main not called.
func installSh(t *testing.T, env []string, body string) (string, error) {
	t.Helper()
	inst := readFile(t, repoRoot(t), "install.sh")
	const call = `{ main "$@"; }`
	if !strings.HasSuffix(strings.TrimSpace(inst), call) {
		t.Fatalf("install.sh must end with %s, so a truncated download is a syntax error", call)
	}
	file := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(file, []byte(strings.TrimSuffix(strings.TrimSpace(inst), call)+"\n"+body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", file)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestInstallShFetchRelease — every check that stands between a download and
// running it, with cosign replaced by a stub that accepts only files whose
// "signature" is the word good.
func TestInstallShFetchRelease(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("no release for this architecture")
	}
	const tag = "v2026.11.02.1"
	bin := "fleet-linux-" + runtime.GOARCH
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	for name, c := range map[string]struct {
		edit func(files map[string]string)
		want string // "" = accepted
	}{
		"good":             {func(map[string]string) {}, ""},
		"unsigned sums":    {func(f map[string]string) { f["SHA256SUMS.sigstore.json"] = "bad" }, "signature verification FAILED for SHA256SUMS"},
		"unsigned binary":  {func(f map[string]string) { f[bin+".sigstore.json"] = "bad" }, "signature verification FAILED for " + bin},
		"tampered binary":  {func(f map[string]string) { f[bin] = "evil" }, bin + " does not match"},
		"missing manifest": {func(f map[string]string) { delete(f, "release.json") }, "could not download"},
		"another release": {func(f map[string]string) {
			f["release.json"] = `{"tag": "v2026.11.01.1"}`
			f["SHA256SUMS"] = sum(f[bin]) + "  " + bin + "\n" + sum(f["release.json"]) + "  release.json\n"
		}, "does not name " + tag},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{bin: "binary", "release.json": `{"tag": "` + tag + `"}`,
				"SHA256SUMS.sigstore.json": "good", bin + ".sigstore.json": "good"}
			files["SHA256SUMS"] = sum(files[bin]) + "  " + bin + "\n" + sum(files["release.json"]) + "  release.json\n"
			c.edit(files)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, ok := files[strings.TrimPrefix(r.URL.Path, "/"+tag+"/")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			dir := t.TempDir()
			stub := filepath.Join(dir, "cosign")
			if err := os.WriteFile(stub, []byte("#!/bin/sh\ngrep -qx good \"$3\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			out, err := installSh(t, []string{"FLEET_RELEASE_BASE_URL=" + srv.URL},
				"pinned_cosign() { printf '%s' '"+stub+"'; }\nfetch_release "+tag+" '"+dir+"/cache'")
			if c.want == "" {
				if err != nil || !strings.HasSuffix(out, "/release/"+tag+"/"+bin) {
					t.Fatalf("a good release was refused: %v\n%s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(out, c.want) {
				t.Fatalf("want a refusal containing %q, got err=%v\n%s", c.want, err, out)
			}
		})
	}
}

// TestInstallShRefusesAnotherCosign — the verifier itself is pinned by digest.
func TestInstallShRefusesAnotherCosign(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("#!/bin/sh\n")) }))
	defer srv.Close()
	dir := t.TempDir()
	out, err := installSh(t, []string{"FLEET_COSIGN_URL=" + srv.URL}, "pinned_cosign '"+dir+"' amd64")
	if err == nil || !strings.Contains(out, "does not match its pinned digest") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("the refused cosign was left in the cache: %v", left)
	}
}

// TestReleaseLookupSendsTheTokenOnlyToGitHub — both shell copies: no token
// needed, one honoured for api.github.com, none for a mirror.
func TestReleaseLookupSendsTheTokenOnlyToGitHub(t *testing.T) {
	root := repoRoot(t)
	for name, run := range map[string]func(env []string, url string) (string, error){
		"install.sh": func(env []string, url string) (string, error) { return installSh(t, env, "api_auth '"+url+"'") },
		"release.sh": func(env []string, url string) (string, error) {
			cmd := exec.Command("bash", "-c", ". '"+filepath.Join(root, "scripts/lib/release.sh")+"'; fleet_release_api_auth '"+url+"'")
			cmd.Env = append(os.Environ(), env...)
			out, err := cmd.CombinedOutput()
			return string(out), err
		},
	} {
		const gh, header = "https://api.github.com/repos/x/y/releases/latest", "header = \"Authorization: Bearer "
		for _, c := range []struct {
			env       []string
			url, want string
		}{
			{[]string{"GITHUB_TOKEN=", "GH_TOKEN="}, gh, ""},
			{[]string{"GITHUB_TOKEN=aaa", "GH_TOKEN=bbb"}, gh, header + "aaa\"\n"},
			{[]string{"GITHUB_TOKEN=", "GH_TOKEN=bbb"}, gh, header + "bbb\"\n"},
			{[]string{"GITHUB_TOKEN=aaa"}, "https://mirror.example/latest", ""},
			{[]string{"GITHUB_TOKEN=aaa"}, "https://api.github.com.evil.example/", ""},
			{[]string{"GITHUB_TOKEN=a\"\nurl = \"http://evil"}, gh, ""},
		} {
			if out, err := run(c.env, c.url); err != nil || out != c.want {
				t.Errorf("%s %v %s: got %q, %v; want %q", name, c.env, c.url, out, err, c.want)
			}
		}
	}
}
