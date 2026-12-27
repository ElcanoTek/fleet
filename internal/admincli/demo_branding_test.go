package admincli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type demoCall struct{ method, path, body, file string }

// demoServer stands in for /admin/demo-branding; status, when not 200, answers
// the named method.
func demoServer(t *testing.T, calls *[]demoCall, failMethod string, status int, text string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "k" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		c := demoCall{method: r.Method, path: r.URL.Path}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			raw, _ := io.ReadAll(f)
			c.file = string(raw)
		} else {
			raw, _ := io.ReadAll(r.Body)
			c.body = string(raw)
		}
		*calls = append(*calls, c)
		if r.Method == failMethod {
			http.Error(w, text, status)
			return
		}
		_, _ = io.WriteString(w, `{"enabled":true,"overrides":{"app_name":"Globex","primary_color":""},"defaults":{"app_name":"Fleet","primary_color":"#112233"},"has_logo":true,"logo_url":"/x","revision":7}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDemoBrandingShowSetReset(t *testing.T) {
	var calls []demoCall
	srv := demoServer(t, &calls, "", 0, "")
	run := func(args ...string) (string, int) {
		calls = nil
		var code int
		out := captureStdout(t, func() { code = cmdDemoBranding(append(args, "--server", srv.URL, "--admin-key", "k")) })
		return out, code
	}

	out, code := run("show")
	if code != 0 || len(calls) != 1 || calls[0].method != http.MethodGet || calls[0].path != "/admin/demo-branding" {
		t.Fatalf("show: %d %+v", code, calls)
	}
	for _, want := range []string{"Globex", "#112233  (default)", "uploaded", "7"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}
	if out, _ := run("show", "--json"); !json.Valid([]byte(out)) {
		t.Errorf("--json output is not JSON: %s", out)
	}

	logo := filepath.Join(t.TempDir(), "l.svg")
	if err := os.WriteFile(logo, []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only what was passed is sent, an empty value included; the logo goes first.
	_, code = run("set", "--app-name", "Globex Inc", "--login-title", "", "--spinner=ring", "--logo", logo)
	if code != 0 || len(calls) != 2 || calls[0].path != "/admin/demo-branding/logo" || calls[0].file != "<svg/>" || calls[1].method != http.MethodPut {
		t.Fatalf("set: %d %+v", code, calls)
	}
	if calls[1].body != `{"app_name":"Globex Inc","login_title":"","spinner_style":"ring"}` {
		t.Errorf("PUT body = %s", calls[1].body)
	}
	if _, code = run("set", "--clear-logo"); code != 0 || len(calls) != 1 || calls[0].method != http.MethodDelete || calls[0].path != "/admin/demo-branding/logo" {
		t.Errorf("clear-logo: %d %+v", code, calls)
	}
	if _, code = run("reset"); code != 0 || len(calls) != 1 || calls[0].method != http.MethodDelete || calls[0].path != "/admin/demo-branding" {
		t.Errorf("reset: %d %+v", code, calls)
	}
}

func TestDemoBrandingRefusals(t *testing.T) {
	var calls []demoCall
	srv := demoServer(t, &calls, "", 0, "")
	big := filepath.Join(t.TempDir(), "big.png")
	if err := os.WriteFile(big, make([]byte, demoLogoMaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := []string{"--server", srv.URL, "--admin-key", "k"}
	for name, args := range map[string][]string{
		"no verb":       nil,
		"unknown verb":  {"paint"},
		"nothing to do": append([]string{"set"}, conn...),
		"both logos":    append([]string{"set", "--logo", big, "--clear-logo"}, conn...),
		"stray word":    append(append([]string{"set"}, conn...), "--app-name", "Globex", "Inc"),
		"unknown flag":  {"show", "--colour", "x"},
		"big logo":      append([]string{"set", "--logo", big}, conn...),
		"no such logo":  append([]string{"set", "--logo", big + "x"}, conn...),
	} {
		if code := cmdDemoBranding(args); code != 1 {
			t.Errorf("%s: exit %d, want 1", name, code)
		}
	}
	if len(calls) != 0 {
		t.Errorf("a refused command reached the server: %+v", calls)
	}
}

func TestDemoBrandingServerAnswers(t *testing.T) {
	for _, tc := range []struct {
		status, want int
		text, says   string
	}{
		{http.StatusNotFound, 4, "404 page not found", "FLEET_DEMO_MODE=true"},
		{http.StatusBadRequest, 1, "a color must look like #1a2b3c", "a color must look like #1a2b3c"},
		{http.StatusUnauthorized, 5, "unauthorized", "unauthorized"},
	} {
		var calls []demoCall
		srv := demoServer(t, &calls, http.MethodPut, tc.status, tc.text)
		var code int
		out := captureStderr(t, func() {
			code = cmdDemoBranding([]string{"set", "--primary", "red", "--server", srv.URL, "--admin-key", "k"})
		})
		if code != tc.want || !strings.Contains(out, tc.says) {
			t.Errorf("%d: exit %d, stderr %q", tc.status, code, out)
		}
	}
	if code := cmdDemoBranding([]string{"show", "--server", "127.0.0.1:1", "--admin-key", "k"}); code != 5 {
		t.Errorf("server down: exit %d, want 5", code)
	}
}
