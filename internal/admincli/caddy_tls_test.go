// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCaddyfileACMEEmailValidation — a stray value on the `email` line ("email
// 8080") is refused by Let's Encrypt (invalidContact), which stops every
// renewal. The read-back must drop it instead of copying it into each
// re-render, and the renderer must refuse one handed to it directly
// (bootstrap passes FLEET_ACME_EMAIL straight through).
func TestCaddyfileACMEEmailValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		line  string // what follows `email ` in the Caddyfile
		email string // what the renderer is handed
		want  string
	}{
		{"ops@example.org", "ops@example.org", "ops@example.org"},
		{"first.last+acme@mail.example.co.uk", "first.last+acme@mail.example.co.uk", "first.last+acme@mail.example.co.uk"},
		{"ops@example.org # contact", "ops@example.org", "ops@example.org"},
		{"8080", "8080", ""},
		{"ops", "ops", ""},
		{"@example.org", "@example.org", ""},
		{"ops@", "ops@", ""},
		{"ops@localhost", "ops@localhost", ""},
		{"ops@.org", "ops@.org", ""},
		{"ops@example.", "ops@example.", ""},
		{"ops@@example.org", "ops@@example.org", ""},
		{"ops @example.org", "ops @example.org", ""},
	} {
		f := writeTemp(t, "{\n\temail "+tc.line+"\n}\n\nfleet.example.com {\n}\n")
		if got := strings.TrimSpace(renderCaddyfile(t, "caddyfile_acme_email", f)); got != tc.want {
			t.Errorf("caddyfile_acme_email(%q) = %q, want %q", tc.line, got, tc.want)
		}
		out := renderCaddyfile(t, "render_fleet_caddyfile", "fleet.example.com", tc.email)
		if has := strings.Contains(out, "\temail "); has != (tc.want != "") {
			t.Errorf("render with email %q: email line present = %v\n%s", tc.email, has, out)
		}
		if warned := strings.Contains(out, "ignoring ACME email"); warned != (tc.want == "") {
			t.Errorf("render with email %q: warned = %v", tc.email, warned)
		}
	}
	// No email configured is normal: nothing printed, no warning.
	if got := renderCaddyfile(t, "caddyfile_acme_email", writeTemp(t, "fleet.example.com {\n}\n")); got != "" {
		t.Errorf("caddyfile_acme_email without an email line = %q", got)
	}
}

// TestCaddyfilePublicSite — only a site Caddy gets a public certificate for has
// an expiry to watch.
func TestCaddyfilePublicSite(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]string{
		"fleet.example.com {\n}\n":                                    "fleet.example.com 443",
		"https://Fleet.example.com:8443 {\n}\n":                       "fleet.example.com 8443",
		"fleet.example.com {\n\t# tls internal\n}\n":                  "fleet.example.com 443",
		"fleet.example.com {\n\ttls internal\n}\n":                    "",
		"fleet.example.com {\n\ttls {\n\t\tissuer internal\n\t}\n}\n": "",
		"{\n\tlocal_certs\n}\nfleet.example.com {\n}\n":               "",
		"http://fleet.example.com {\n}\n":                             "",
		"fleet.example.com:80 {\n}\n":                                 "",
		":443 {\n}\n":                                                 "",
		"localhost {\n}\n":                                            "",
		"fleet.local {\n}\n":                                          "",
		"192.0.2.7 {\n}\n":                                            "",
		"*.example.com {\n}\n":                                        "",
		"":                                                            "",
	} {
		if got := strings.TrimSpace(renderCaddyfile(t, "caddyfile_public_site", writeTemp(t, body))); got != want {
			t.Errorf("caddyfile_public_site(%q) = %q, want %q", body, got, want)
		}
	}
}

// testCert makes a self-signed certificate for host that expires after ttl
// (negative = already expired).
func testCert(t *testing.T, host string, ttl time.Duration) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-100 * 24 * time.Hour),
		NotAfter:     time.Now().Add(ttl),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// serveTLS completes handshakes with cert on a loopback port and returns it.
func serveTLS(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Read(make([]byte, 1))
			}()
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// doctorTLS runs check_caddy_tls straight out of doctor.sh, under doctor's own
// `set -euo pipefail` and with its reporters replaced by plain prefixes, then
// echoes "end" so a check that aborts the script is caught. path is the whole
// PATH, so a test decides which tools exist.
func doctorTLS(t *testing.T, path, caddyfile, certRoot string) string {
	t.Helper()
	root := repoRootFromTest(t)
	body, err := os.ReadFile(filepath.Join(root, "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := "set -euo pipefail\n. scripts/lib/plural.sh\n. scripts/lib/caddyfile.sh\n" +
		"for r in pass advise fail info; do eval \"$r() { printf '%s: %s\\n' $r \\\"\\$*\\\"; }\"; done\n"
	for _, name := range []string{"caddy_acme_errors", "check_caddy_tls"} {
		start := strings.Index(string(body), "\n"+name+"() {")
		if start < 0 {
			t.Fatalf("doctor.sh has no %s()", name)
		}
		end := strings.Index(string(body)[start:], "\n}\n")
		script += string(body)[start : start+end+3]
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	cmd := exec.Command(bash, "-c", script+"\ncheck_caddy_tls \"$@\"\necho end", "doctor", caddyfile, certRoot)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+path)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(string(out), "end\n") {
		t.Fatalf("check_caddy_tls aborted: %v\n%s", err, out)
	}
	return strings.TrimSuffix(string(out), "end\n")
}

// caddyStubs returns a dir with a systemctl that reports caddy active (or not)
// and a journalctl that prints journal.
func caddyStubs(t *testing.T, active bool, journal string) string {
	t.Helper()
	dir := t.TempDir()
	status := "exit 0"
	if !active {
		status = "exit 3"
	}
	if err := os.WriteFile(filepath.Join(dir, "journal"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"systemctl":  "#!/bin/sh\n" + status + "\n",
		"journalctl": "#!/bin/sh\nexec cat '" + filepath.Join(dir, "journal") + "'\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// closedPort returns a loopback port nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	return port
}

// TestDoctorCaddyTLSExpiry — the thresholds, on a live handshake and on caddy's
// stored file when nothing answers.
func TestDoctorCaddyTLSExpiry(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not available")
	}
	const host = "fleet.example.com"
	const day = 24 * time.Hour
	path := caddyStubs(t, true, "") + ":" + os.Getenv("PATH")
	for _, tc := range []struct {
		ttl  time.Duration
		want string
	}{
		{60*day + time.Hour, "pass: TLS certificate for " + host + " valid for 60 days"},
		{21*day + time.Hour, "pass: TLS certificate for " + host + " valid for 21 days"},
		{20*day + time.Hour, "advise: TLS certificate for " + host + " expires in 20 days"},
		{day + time.Hour, "advise: TLS certificate for " + host + " expires in 1 day ("},
		{-time.Hour, "fail: TLS certificate for " + host + " EXPIRED"},
	} {
		cert, certPEM := testCert(t, host, tc.ttl)
		empty := t.TempDir()
		live := doctorTLS(t, path, writeTemp(t, host+":"+serveTLS(t, cert)+" {\n}\n"), empty)
		if !strings.HasPrefix(live, tc.want) || !strings.Contains(live, "served on 127.0.0.1:") {
			t.Errorf("live, ttl %v: want %q, got:\n%s", tc.ttl, tc.want, live)
		}

		// Two issuers: the newer file is the one that counts.
		store := t.TempDir()
		_, stale := testCert(t, host, -90*day)
		for issuer, f := range map[string]struct {
			pem []byte
			age time.Duration
		}{"acme-old": {stale, 90 * day}, "zz-older": {stale, 95 * day}, "acme-v02": {certPEM, 0}} {
			dir := filepath.Join(store, issuer, host)
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			crt := filepath.Join(dir, host+".crt")
			if err := os.WriteFile(crt, f.pem, 0o600); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-f.age)
			if err := os.Chtimes(crt, at, at); err != nil {
				t.Fatal(err)
			}
		}
		stored := doctorTLS(t, path, writeTemp(t, host+":"+closedPort(t)+" {\n}\n"), store)
		if !strings.HasPrefix(stored, tc.want) || !strings.Contains(stored, "acme-v02") {
			t.Errorf("stored, ttl %v: want %q, got:\n%s", tc.ttl, tc.want, stored)
		}
	}
}

// TestDoctorCaddyTLSJournal — ACME failures are advised only while they stand:
// a later success for the host clears them, another site's trouble is not
// ours, and a rejected contact names the email line.
func TestDoctorCaddyTLSJournal(t *testing.T) {
	t.Parallel()

	const (
		host     = "fleet.example.com"
		contact  = `{"level":"error","logger":"tls.renew","msg":"could not get certificate from issuer","identifier":"fleet.example.com","error":"HTTP 400 urn:ietf:params:acme:error:invalidContact - unable to parse email address"}` + "\n"
		failed   = `{"level":"error","logger":"tls.renew","msg":"will retry","identifier":"fleet.example.com","error":"[fleet.example.com] Renew: authorization failed"}` + "\n"
		other    = `{"level":"error","logger":"tls.obtain","msg":"could not get certificate from issuer","identifier":"other.example.com","error":"timeout"}` + "\n"
		success  = `{"level":"info","logger":"tls.renew","msg":"certificate renewed successfully","identifier":"fleet.example.com"}` + "\n"
		renewing = `{"level":"info","logger":"tls.renew","msg":"renewing certificate","identifier":"fleet.example.com","remaining":2591999}` + "\n"
	)
	cert, _ := testCert(t, host, 61*24*time.Hour)
	file := writeTemp(t, host+":"+serveTLS(t, cert)+" {\n}\n")
	for name, tc := range map[string]struct{ journal, want string }{
		"quiet":           {renewing, ""},
		"invalid contact": {renewing + contact, "advise: Let's Encrypt rejected caddy's ACME contact email (invalidContact)"},
		"renewal failing": {success + failed, "advise: caddy logged ACME issuance/renewal errors for " + host},
		"recovered":       {contact + failed + success, ""},
		"another site":    {other, ""},
	} {
		out := doctorTLS(t, caddyStubs(t, true, tc.journal)+":"+os.Getenv("PATH"), file, t.TempDir())
		if tc.want == "" {
			if strings.Contains(out, "advise:") || strings.Contains(out, "fail:") {
				t.Errorf("%s: want no ACME finding, got:\n%s", name, out)
			}
		} else if !strings.Contains(out, tc.want) {
			t.Errorf("%s: want %q, got:\n%s", name, tc.want, out)
		}
	}
}

// TestDoctorCaddyTLSDegrades — no caddy, openssl, journalctl or systemd is a
// skip, never a failure or an aborted doctor run.
func TestDoctorCaddyTLSDegrades(t *testing.T) {
	t.Parallel()

	public := writeTemp(t, "fleet.example.com:"+closedPort(t)+" {\n}\n")
	bare := toolsOnlyPath(t, "grep", "head", "sed", "awk", "cat", "cut", "date", "timeout")

	out := doctorTLS(t, bare, public, t.TempDir())
	for _, want := range []string{"skipped (needs openssl)", "skipped (needs journalctl)"} {
		if !strings.Contains(out, want) {
			t.Errorf("bare container: want %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fail:") || strings.Contains(out, "advise:") {
		t.Errorf("bare container must only skip:\n%s", out)
	}
	if out := doctorTLS(t, caddyStubs(t, false, "")+":"+bare, public, t.TempDir()); !strings.HasPrefix(out, "info: ") || !strings.Contains(out, "caddy is not active") {
		t.Errorf("inactive caddy: got:\n%s", out)
	}
	for name, file := range map[string]string{
		"internal issuer": writeTemp(t, "fleet.example.com {\n\ttls internal\n}\n"),
		"no Caddyfile":    filepath.Join(t.TempDir(), "absent"),
	} {
		if out := doctorTLS(t, bare, file, t.TempDir()); out != "" {
			t.Errorf("%s: want no output, got:\n%s", name, out)
		}
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		return
	}
	// Active caddy with no certificate anywhere: worth saying, not a failure.
	out = doctorTLS(t, caddyStubs(t, true, "")+":"+os.Getenv("PATH"), public, t.TempDir())
	if !strings.Contains(out, "advise: could not read a TLS certificate for fleet.example.com") || strings.Contains(out, "fail:") {
		t.Errorf("no certificate yet: got:\n%s", out)
	}
}

// TestDoctorRunsCaddyTLSCheck — the check is wired into the real run, and the
// dry-run plan names it.
func TestDoctorRunsCaddyTLSCheck(t *testing.T) {
	t.Parallel()

	body, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "scripts", "doctor.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\ncheck_caddy_tls \"$CADDYFILE\"\n",
		`! caddy_acme_email_valid "$caddy_email_raw"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("doctor.sh must contain %q", want)
		}
	}
	if out := runScriptDryRun(t, "doctor.sh", "--dry-run"); !strings.Contains(out, "TLS certificate for a public Caddyfile hostname") {
		t.Errorf("doctor --dry-run plan does not name the TLS certificate check:\n%s", out)
	}
}
