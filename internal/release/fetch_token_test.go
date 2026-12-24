// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package release

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestGitHubTokenGoesToTheGitHubAPIOnly(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "fallback")
	for raw, want := range map[string]string{
		DefaultLatestURL:                       "fallback",
		"http://api.github.com/x":              "",
		"https://api.github.com.evil.example/": "",
		"https://mirror.example/latest":        "",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := githubToken(u); got != want {
			t.Errorf("githubToken(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestLatestTagRefusesDraftsAndPrereleases(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"tag_name":"v2026.11.02.1"}`:                   true,
		`{"tag_name":"v2026.11.02.1","draft":true}`:      false,
		`{"tag_name":"v2026.11.02.1","prerelease":true}`: false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		t.Setenv("FLEET_RELEASE_LATEST_URL", srv.URL)
		_, err := (&Downloader{Client: srv.Client()}).LatestTag(context.Background())
		srv.Close()
		if (err == nil) != ok {
			t.Errorf("%s: err = %v", body, err)
		}
	}
}
