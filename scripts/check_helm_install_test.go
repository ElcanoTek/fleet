// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// helmTemplate renders the checkout's chart with args.
func helmTemplate(t *testing.T, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH")
	}
	chart := filepath.Join(repoRoot(t), "deploy/helm/fleet")
	out, err := exec.Command("helm", append([]string{"template", "ci", chart, "--namespace", "fleet"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %q: %v\n%s", args, err, out)
	}
	return string(out)
}

var (
	docHelmInstall = regexp.MustCompile(`(?m)^helm install fleet (?:[^\n]*\\\n)*[^\n]*`)
	docHelmSet     = regexp.MustCompile(`--set (?:'([^']+)'|(\S+))`)
)

// TestDocumentedHelmInstallsBoot — every `helm install` the docs print must
// create the open-egress NetworkPolicy. The default network mode is open, and
// the boot preflight then refuses to start without that policy, so a command
// that leaves it out crash-loops (QA #2096).
func TestDocumentedHelmInstallsBoot(t *testing.T) {
	root := repoRoot(t)
	for file, want := range map[string]int{
		"docs/DEPLOYMENT-KUBERNETES.md": 1,
		"deploy/helm/fleet/README.md":   2,
	} {
		commands := docHelmInstall.FindAllString(readFile(t, root, file), -1)
		if len(commands) != want {
			t.Fatalf("%s: found %d helm install commands, want %d", file, len(commands), want)
		}
		for _, command := range commands {
			args := []string{}
			for _, m := range docHelmSet.FindAllStringSubmatch(command, -1) {
				args = append(args, "--set", m[1]+strings.Trim(m[2], `"`))
			}
			// Last, so it replaces the docs' shell variable.
			args = append(args, "--set", "image.tag=v2026.11.07.3")
			if out := helmTemplate(t, args...); !strings.Contains(out, "\n  name: fleet-sandbox-open-egress\n") {
				t.Errorf("%s: this install does not create the open-egress policy, so fleet refuses to boot:\n%s", file, command)
			}
		}
	}
}

// TestHelmConfigEnvReplacesChartEnv — a config.env key the chart also sets
// must appear once, with the operator's value. Helm 4 applies server-side,
// which refuses a Deployment that lists an env name twice.
func TestHelmConfigEnvReplacesChartEnv(t *testing.T) {
	out := helmTemplate(t, "--set", "image.tag=v2026.11.07.3", "--set", "postgres.enabled=true",
		"--set", "config.env.FLEET_SERVER_ADDR=:8080",
		"--set", "config.env.FLEET_SANDBOX_K8S_WORKSPACE_CLAIM=other-claim",
		"--set", "config.env.DATABASE_URL=postgres://db.invalid/fleet")
	seen := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^            - name: ([A-Z][A-Z0-9_]+)$`).FindAllStringSubmatch(out, -1) {
		seen[m[1]]++
	}
	for _, name := range []string{"FLEET_SERVER_ADDR", "FLEET_SANDBOX_K8S_WORKSPACE_CLAIM", "DATABASE_URL", "FLEET_POD_UID"} {
		if seen[name] == 0 {
			t.Errorf("%s is not rendered", name)
		}
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s is rendered %d times", name, n)
		}
	}
	if !strings.Contains(out, `value: "other-claim"`) || strings.Contains(out, `value: "fleet-workspace"`) {
		t.Error("config.env does not win over the chart's own value")
	}
}

// TestHelmKeepsPostgresPassword — the generated password must outlive an
// uninstall, because the data volume it was initialized with does.
func TestHelmKeepsPostgresPassword(t *testing.T) {
	out := helmTemplate(t, "--set", "image.tag=v2026.11.07.3", "--set", "postgres.enabled=true")
	for _, doc := range strings.Split(out, "\n---\n") {
		if strings.Contains(doc, "\nkind: Secret\n") && strings.Contains(doc, "name: ci-postgres") {
			if !strings.Contains(doc, "helm.sh/resource-policy: keep") {
				t.Errorf("the Postgres Secret is deleted on uninstall:\n%s", doc)
			}
			return
		}
	}
	t.Error("no Postgres Secret rendered")
}
