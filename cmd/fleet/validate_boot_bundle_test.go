package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBootBundleProcess is not a test: runBootBundleProcess runs it as the
// `fleet validate-config --boot-bundle` process, which replaces its own
// environment.
func TestBootBundleProcess(t *testing.T) {
	if os.Getenv("BOOT_BUNDLE_DIR") == "" {
		t.Skip("helper process of the --boot-bundle tests")
	}
	_ = os.Setenv("FLEET_ENV_FILE", os.Getenv("BOOT_BUNDLE_ENV")) // TestMain cleared it
	os.Exit(runValidateConfig([]string{"--boot-bundle", "--bundle-path", os.Getenv("BOOT_BUNDLE_DIR")}))
}

// runBootBundleProcess checks a bundle with this manifest on a box whose
// server env file holds envFile, called from a shell that also has shell.
func runBootBundleProcess(t *testing.T, manifest, envFile string, shell ...string) (int, string, string) {
	t.Helper()
	bundle, dataDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(t.TempDir(), "fleet.env")
	if err := os.WriteFile(env, []byte("FLEET_DATA_DIR="+dataDir+"\n"+envFile), 0o600); err != nil {
		t.Fatal(err)
	}
	stubs := t.TempDir()                                                                                          // no systemd unit: the box is the env file alone
	if err := os.WriteFile(filepath.Join(stubs, "systemctl"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // a test stub
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBootBundleProcess$") //nolint:gosec // this test binary
	cmd.Env = append([]string{"BOOT_BUNDLE_DIR=" + bundle, "BOOT_BUNDLE_ENV=" + env, "PATH=" + stubs + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, shell...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), strings.ReplaceAll(string(out), bundle, "BUNDLE"), dataDir
}

const bootBundleKey = "OPENROUTER_API_KEY=placeholder-key-for-tests\n"

func TestBootBundleVerdicts(t *testing.T) {
	t.Parallel()
	const connector = `mcp_servers:
  - name: tracker
    command: "true"
    always: true
    env:
`
	for _, tc := range []struct {
		name, manifest, env string
		shell               []string
		want                int
		says                string
	}{
		{name: "loads", manifest: "branding:\n  app_name: Acme\n", env: bootBundleKey, want: 0, says: "ok: this release starts"},
		{name: "unknown key", manifest: "brandng:\n  app_name: Acme\n", env: bootBundleKey, want: 8, says: `unknown field "brandng"`},
		{name: "not yaml", manifest: "branding: [\n", env: bootBundleKey, want: 8, says: "manifest"},
		{name: "variable set in the env file", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey + "SANDBOX_REF=localhost/x:1\n", want: 0},
		{name: "variable set nowhere", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, want: 8, says: "SANDBOX_REF"},
		{name: "variable set only in the caller's shell", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, shell: []string{"SANDBOX_REF=localhost/x:1"}, want: 8, says: "SANDBOX_REF"},
		{name: "unknown sandbox backend", manifest: "sandbox:\n  backend: docker\n", env: bootBundleKey, want: 8, says: "docker"},
		{name: "connector takes a server variable", manifest: connector + "      KEY: \"${DATABASE_URL}\"\n", env: bootBundleKey, want: 8, says: "overlaps parent-owned configuration"},
		{name: "kubernetes with a podman runtime", manifest: "sandbox:\n  backend: kubernetes\n  image: r.example/x:1\n  runtime: kata\n", env: bootBundleKey, want: 8, says: "no effect under the kubernetes backend"},
		{name: "provider without its key", manifest: "providers:\n  - name: main\n    type: anthropic\n    api_key_env: ACME_LLM_KEY\n", env: bootBundleKey, want: 9, says: `provider "main"`},
		{name: "provider with its key", manifest: "providers:\n  - name: main\n    type: anthropic\n    api_key_env: ACME_LLM_KEY\n", env: "ACME_LLM_KEY=placeholder-llm-key\n", want: 0},
		{name: "no provider and no OpenRouter key", manifest: "branding:\n  app_name: Acme\n", want: 9, says: "declares no providers"},
		{name: "connector with an unset key", manifest: connector + "      KEY: \"${ACME_TRACKER_KEY}\"\n", env: bootBundleKey, want: 0},
		{name: "the box's own settings do not load", manifest: "branding:\n  app_name: Acme\n", env: bootBundleKey + "FLEET_DEFAULT_NETWORK_MODE=sideways\n", want: 0, says: "note: the server's own settings do not load"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rc, out, dataDir := runBootBundleProcess(t, tc.manifest, tc.env, tc.shell...)
			if rc != tc.want || !strings.Contains(out, tc.says) {
				t.Fatalf("exit %d, want %d with %q; output:\n%s", rc, tc.want, tc.says, out)
			}
			// The check runs as root on a box: it must leave nothing in the
			// server's data directory.
			_ = filepath.WalkDir(dataDir, func(p string, _ fs.DirEntry, _ error) error {
				if p != dataDir {
					t.Errorf("the check wrote %s", p)
				}
				return nil
			})
		})
	}
}

// A YAML error quotes the manifest after ${VAR} substitution; the report must
// not.
func TestBootBundlePrintsNoValue(t *testing.T) {
	t.Parallel()
	const value = "hunter2-hunter2-hunter2"
	rc, out, _ := runBootBundleProcess(t,
		"branding:\n  app_name: \"${ACME_WORD}\"\n  colour: \"${ACME_WORD}\"\n", bootBundleKey+"ACME_WORD="+value+"\n")
	if rc != exitBundleRefused || !strings.Contains(out, "colour") {
		t.Fatalf("exit %d, output:\n%s", rc, out)
	}
	if strings.Contains(out, value) {
		t.Fatalf("the report holds a value of the env file:\n%s", out)
	}
}

// The runtime a bundle names goes through the boot path's own preflight; one
// the environment sets is the box's own and is not asked about.
func TestBootBundleAsksAboutTheBundlesRuntime(t *testing.T) {
	bundle := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "manifest.yaml"), []byte("sandbox:\n  runtime: kata\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "placeholder-key-for-tests")
	t.Setenv("FLEET_ENV_FILE", "")
	t.Setenv("FLEET_MOCK_MODE", "")
	asked := ""
	probe := func(_ context.Context, runtime string) error {
		asked = runtime
		return errors.New("no /dev/kvm")
	}
	v, err := bootBundleProblems(bundle, probe)
	if err != nil || len(v.refused) != 1 || asked != "kata" {
		t.Fatalf("asked %q, verdict %+v, err %v", asked, v, err)
	}
	asked = ""
	t.Setenv("FLEET_SANDBOX_RUNTIME", "crun")
	if v, err = bootBundleProblems(bundle, probe); err != nil || len(v.refused) != 0 || asked != "" {
		t.Fatalf("asked %q, verdict %+v, err %v", asked, v, err)
	}
}
