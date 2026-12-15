// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pgArgvBox is a scratch PATH whose psql records what it was given: its argv
// (NUL-separated), its PGPASSWORD (or that it had none) and its stdin. It
// prints "OUT" on stdout and, on stderr, an error quoting its argv and its
// PGPASSWORD (the worst a real client's error could do), then exits with the
// status the test asks for. stdout, when given, replaces the "OUT" line.
type pgArgvBox struct {
	path, argv, pgpass, stdin string
}

func newPgArgvBox(t *testing.T, exit, stdout string) *pgArgvBox {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	rec := t.TempDir()
	b := &pgArgvBox{
		path:   toolsOnlyPath(t, "awk", "cat"),
		argv:   filepath.Join(rec, "argv"),
		pgpass: filepath.Join(rec, "pgpassword"),
		stdin:  filepath.Join(rec, "stdin"),
	}
	if stdout == "" {
		stdout = "OUT"
	}
	psql := "#!" + bash + "\n" +
		"printf '%s\\0' \"$@\" > '" + b.argv + "'\n" +
		"if [[ -v PGPASSWORD ]]; then printf 'set:%s' \"$PGPASSWORD\"; else printf unset; fi > '" + b.pgpass + "'\n" +
		"cat > '" + b.stdin + "'\n" +
		"printf '%s\\n' '" + stdout + "'\n" +
		"printf 'psql: error: argv=[%s] PGPASSWORD=[%s]\\n' \"$*\" \"${PGPASSWORD:-}\" >&2\n" +
		"exit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(b.path, "psql"), []byte(psql), 0o755); err != nil {
		t.Fatal(err)
	}
	return b
}

// run sources pgprovision.sh and runs script with $2.. as its arguments, its
// stdin given; it returns stdout, stderr and the exit status.
func (b *pgArgvBox) run(t *testing.T, script, stdin string, args ...string) (string, string, int) {
	t.Helper()
	lib := filepath.Join(repoRootFromTest(t), "scripts", "lib", "pgprovision.sh")
	cmd := exec.Command("bash", append([]string{"-c", `set -euo pipefail; . "$1"; shift; ` + script, "_", lib}, args...)...)
	cmd.Env = []string{"PATH=" + b.path}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func (b *pgArgvBox) argvOf(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(b.argv)
	if err != nil {
		t.Fatalf("psql never ran: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func (b *pgArgvBox) pgpasswordOf(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(b.pgpass)
	if err != nil {
		t.Fatalf("psql never ran: %v", err)
	}
	return string(raw)
}

// TestPgDSNKeepsPasswordOffArgv: fleet_pg_dsn hands the client the DSN with
// its password stripped and the password, decoded as libpq would, only in
// the client's PGPASSWORD; stdin and stdout pass through, the client's status
// comes back, and its stderr is shown with the password redacted.
func TestPgDSNKeepsPasswordOffArgv(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, dsn, wantDSN, wantPW string
		secrets                    []string // forms of the password that must not reach argv or the terminal
	}{
		{
			name:    "url userinfo, percent-encoded",
			dsn:     "postgres://fleet:pl%40ce%3Aho%2Fld@db.example:5432/fleet?sslmode=require",
			wantDSN: "postgres://fleet@db.example:5432/fleet?sslmode=require",
			wantPW:  "pl@ce:ho/ld",
			secrets: []string{"pl@ce:ho/ld", "pl%40ce%3Aho%2Fld"},
		},
		{
			name:    "url password parameter",
			dsn:     "postgres://fleet@h/fleet?sslmode=disable&password=plac%26holder",
			wantDSN: "postgres://fleet@h/fleet?sslmode=disable",
			wantPW:  "plac&holder",
			secrets: []string{"plac&holder", "plac%26holder"},
		},
		{
			name:    "password parameter overrides userinfo",
			dsn:     "postgres://fleet:first-placeholder@h/fleet?password=last-placeholder",
			wantDSN: "postgres://fleet@h/fleet",
			wantPW:  "last-placeholder",
			secrets: []string{"first-placeholder", "last-placeholder"},
		},
		{
			name:    "key=value",
			dsn:     `host=h user=fleet password='kv plac\'eholder' dbname=fleet`,
			wantDSN: "host=h user=fleet dbname=fleet",
			wantPW:  "kv plac'eholder",
			secrets: []string{"kv plac'eholder", "plac"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newPgArgvBox(t, "3", "")
			stdout, stderr, code := b.run(t, `fleet_pg_dsn psql "$1" -v ON_ERROR_STOP=1 -c "SELECT 1"`, "SELECT 2;\n", tc.dsn)
			if code != 3 {
				t.Errorf("status %d, want psql's 3", code)
			}
			argv := b.argvOf(t)
			if want := []string{"-d", tc.wantDSN, "-v", "ON_ERROR_STOP=1", "-c", "SELECT 1"}; strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
				t.Errorf("psql argv = %q, want %q", argv, want)
			}
			for _, s := range tc.secrets {
				for _, a := range argv {
					if strings.Contains(a, s) {
						t.Errorf("psql argv carries the password (%q in %q)", s, a)
					}
				}
				if strings.Contains(stdout+stderr, s) {
					t.Errorf("the password (%q) reached the terminal\nstdout: %s\nstderr: %s", s, stdout, stderr)
				}
			}
			if got := b.pgpasswordOf(t); got != "set:"+tc.wantPW {
				t.Errorf("psql's PGPASSWORD = %q, want %q", got, "set:"+tc.wantPW)
			}
			if in, _ := os.ReadFile(b.stdin); string(in) != "SELECT 2;\n" {
				t.Errorf("psql's stdin = %q, want the caller's", in)
			}
			if stdout != "OUT\n" {
				t.Errorf("stdout = %q, want psql's own", stdout)
			}
			if !strings.Contains(stderr, "PGPASSWORD=[<db password>]") {
				t.Errorf("psql's stderr was not shown redacted:\n%s", stderr)
			}
		})
	}

	t.Run("no password", func(t *testing.T) {
		t.Parallel()
		b := newPgArgvBox(t, "0", "")
		stdout, _, code := b.run(t, `fleet_pg_dsn psql "$1" -c "SELECT 1"`, "", "postgres://fleet@h/fleet")
		if code != 0 || stdout != "OUT\n" {
			t.Errorf("status %d, stdout %q", code, stdout)
		}
		if got := b.argvOf(t); len(got) < 2 || got[0] != "-d" || got[1] != "postgres://fleet@h/fleet" {
			t.Errorf("psql argv = %q", got)
		}
		if got := b.pgpasswordOf(t); got != "unset" {
			t.Errorf("a DSN without a password set psql's PGPASSWORD (%q)", got)
		}
	})
}

// TestPgDSNRefusesUnsplittableDSN: a DSN the parser cannot split from its
// password is refused and never run, rather than passed on argv whole.
func TestPgDSNRefusesUnsplittableDSN(t *testing.T) {
	t.Parallel()

	b := newPgArgvBox(t, "0", "")
	stdout, stderr, code := b.run(t, `fleet_pg_dsn psql "$1" -c "SELECT 1"`, "", "host=h sslpassword=key-placeholder password=pw-placeholder")
	if code != 2 {
		t.Errorf("status %d, want 2", code)
	}
	if _, err := os.Stat(b.argv); err == nil {
		t.Error("psql ran with a DSN that could not be split from its password")
	}
	if !strings.Contains(stderr, "refusing a connection string") || strings.Contains(stdout+stderr, "placeholder") {
		t.Errorf("refusal output:\nstdout: %s\nstderr: %s", stdout, stderr)
	}
}

// TestStoreReadinessKeepsPasswordOffArgv: the readiness check every
// unprovisioned DSN goes through (external mode, --adopt-existing-db) runs
// psql without the password on its argv.
func TestStoreReadinessKeepsPasswordOffArgv(t *testing.T) {
	t.Parallel()

	b := newPgArgvBox(t, "0", "f\x1ft\x1f")
	const pw = "readiness-placeholder"
	_, _, code := b.run(t, `fleet_db_store_readiness "$1"`, "", "postgres://fleet:"+pw+"@db.example:5432/fleet?sslmode=require")
	if code != 0 {
		t.Errorf("readiness %d, want 0 (the fake answered: no legacy store, CREATE granted)", code)
	}
	for _, a := range b.argvOf(t) {
		if strings.Contains(a, pw) {
			t.Fatalf("fleet_db_store_readiness put the password on psql's argv: %q", a)
		}
	}
	if got := b.pgpasswordOf(t); got != "set:"+pw {
		t.Errorf("psql's PGPASSWORD = %q, want the DSN's password", got)
	}
}

// TestProvisionSQLValidatesItsInputs: the SQL builders check what they quote
// themselves, refusing (status 1, no SQL) a password with a single quote or a
// name that is not a lower-case plain identifier, whoever calls them.
func TestProvisionSQLValidatesItsInputs(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	lib := filepath.Join(repoRootFromTest(t), "scripts", "lib", "pgprovision.sh")
	for _, tc := range []struct {
		name string
		args []string
		ok   bool
	}{
		{"role sql", []string{"fleet_role_db_sql", "fleet", "Q7xR2mT9kLp4Vb8N", "fleet"}, true},
		{"role sql plan", []string{"fleet_role_db_sql", "fleet", "<db password>", "fleet"}, true},
		{"quote in password", []string{"fleet_role_db_sql", "fleet", "half'rest", "fleet"}, false},
		{"bad role", []string{"fleet_role_db_sql", "fleet;drop", "pw", "fleet"}, false},
		{"upper-case role", []string{"fleet_role_db_sql", "Fleet", "pw", "fleet"}, false},
		{"bad database", []string{"fleet_role_db_sql", "fleet", "pw", "fleet db"}, false},
		{"external sql", []string{"fleet_external_db_sql", "app", "appdb"}, true},
		{"external bad role", []string{"fleet_external_db_sql", `app"x`, "appdb"}, false},
		{"external bad database", []string{"fleet_external_db_sql", "app", "app'db"}, false},
	} {
		cmd := exec.Command("bash", append([]string{"-c", `. "$1"; shift; "$@"`, "_", lib}, tc.args...)...)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if (err == nil) != tc.ok {
			t.Errorf("%s: ok=%v, want %v (stderr %q)", tc.name, err == nil, tc.ok, stderr.String())
		}
		if !tc.ok && stdout.Len() != 0 {
			t.Errorf("%s: refused, but printed SQL:\n%s", tc.name, stdout.String())
		}
		if tc.ok && !strings.Contains(stdout.String(), "\\gexec") {
			t.Errorf("%s: no SQL:\n%s", tc.name, stdout.String())
		}
	}
}

// TestDBScriptsKeepDSNsOffClientArgv pins every libpq client run in the
// scripts that handle database passwords: each is either fleet_pg_dsn's (the
// DSN's password kept off argv) or `runuser -u postgres --` against the local
// cluster (peer auth, no DSN). A bare `psql "$DB_URL"` would put the password
// in /proc/PID/cmdline for every local user to read.
func TestDBScriptsKeepDSNsOffClientArgv(t *testing.T) {
	t.Parallel()

	root := repoRootFromTest(t)
	client := regexp.MustCompile(`(^|[\s;|&(])(psql|pg_dump|pg_isready)\s`)
	// pg is upgrade-from-release.sh's wrapper, whose own run is pinned below.
	allowed := regexp.MustCompile(`(fleet_pg_dsn|runuser -u postgres --|\bpg) (psql|pg_dump|pg_isready)\s`)
	message := regexp.MustCompile(`^\s*(\*\) )?(info|warn|die|ok|step) "`)
	for _, rel := range []string{"scripts/bootstrap.sh", "scripts/lib/pgprovision.sh", "scripts/upgrade-from-release.sh"} {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") || message.MatchString(line) || !client.MatchString(line) {
				continue
			}
			if len(client.FindAllString(line, -1)) != len(allowed.FindAllString(line, -1)) {
				t.Errorf("%s:%d runs a database client outside fleet_pg_dsn: %s", rel, i+1, trimmed)
			}
		}
	}

	// upgrade-from-release.sh runs psql and pg_dump through a variable.
	body, err := os.ReadFile(filepath.Join(root, "scripts", "upgrade-from-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(body)
	if !strings.Contains(src, `fleet_pg_dsn "$tool" "$(dsn_for "$db")" "$@"`) ||
		strings.Count(src, `"$tool" "$(dsn_for`) != strings.Count(src, `fleet_pg_dsn "$tool" "$(dsn_for`) {
		t.Error("upgrade-from-release.sh's pg() must run its tool through fleet_pg_dsn")
	}
	if strings.Contains(src, `env "${envs[@]}"`) {
		t.Error("upgrade-from-release.sh passes the fleet environment (DATABASE_URL and its password) on env(1)'s argv")
	}
}
