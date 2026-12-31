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
	os.Exit(runValidateConfig([]string{"--boot-bundle", "--bundle-path", os.Getenv("BOOT_BUNDLE_DIR"), "--in-place-of", os.Getenv("BOOT_BUNDLE_PLACE")}))
}

// noUnit is a systemctl for a box where systemd does not run fleet.
const noUnit = "exit 1\n"

// unitSystemctl is one for a box whose fleet unit takes its environment from the
// env file, as the shipped one does. Lines added to it come first.
const unitSystemctl = `case "$*" in
  "show -p ExecStart "*) echo "{ path=/opt/fleet/fleet ; argv[]=/opt/fleet/fleet serve ; ignore_errors=no }" ;;
  "show -p LoadState -p Environment "*) echo "LoadState=loaded"; echo "EnvironmentFiles=$BOOT_BUNDLE_ENV (ignore_errors=no)" ;;
esac
exit 0
`

// inUnit is a line for unitSystemctl: one more setting `systemctl show` lists.
func inUnit(setting string) string {
	return `[ "$1 $5" = "show Environment" ] && echo "` + setting + `"`
}

// runBootBundleProcess checks a bundle with this manifest on a box whose
// server env file holds envFile, called from a shell that also has shell.
// systemctl is that program's script.
func runBootBundleProcess(t *testing.T, manifest, envFile, systemctl string, shell ...string) (int, string, string) {
	t.Helper()
	bundle := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return runBootBundleIn(t, bundle, envFile, systemctl, shell...)
}

// runBootBundleIn is runBootBundleProcess for the bundle in a folder.
func runBootBundleIn(t *testing.T, bundle, envFile, systemctl string, shell ...string) (int, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	env := filepath.Join(t.TempDir(), "fleet.env")
	if err := os.WriteFile(env, []byte("FLEET_DATA_DIR="+dataDir+"\n"+envFile), 0o600); err != nil {
		t.Fatal(err)
	}
	stubs := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubs, "systemctl"), []byte("#!/bin/sh\n"+systemctl), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBootBundleProcess$")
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
		systemctl           string // unitSystemctl by default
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
		{name: "variable set in the unit", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: inUnit("Environment=SANDBOX_REF=localhost/x:1") + "\n" + unitSystemctl, want: 0},
		{name: "variable set in the service manager", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: `[ "$1" = show-environment ] && echo SANDBOX_REF=localhost/x:1` + "\n" + unitSystemctl, want: 0},
		{name: "variable the unit unsets", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey + "SANDBOX_REF=localhost/x:1\n", systemctl: inUnit("UnsetEnvironment=SANDBOX_REF") + "\n" + unitSystemctl, want: 8, says: "SANDBOX_REF"},
		{name: "value the unit unsets", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey + "SANDBOX_REF=localhost/x:1\n", systemctl: inUnit("UnsetEnvironment=SANDBOX_REF=localhost/x:1") + "\n" + unitSystemctl, want: 8, says: "SANDBOX_REF"},
		{name: "another value the unit unsets", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey + "SANDBOX_REF=localhost/x:1\n", systemctl: inUnit("UnsetEnvironment=SANDBOX_REF=localhost/x:2") + "\n" + unitSystemctl, want: 0},
		// Where the server's variables are not known, only what no variable can
		// repair is a refusal.
		{name: "no unit: variable set nowhere", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: noUnit, want: 10, says: "SANDBOX_REF"},
		{name: "no unit: variable set in the caller's shell", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: noUnit, shell: []string{"SANDBOX_REF=localhost/x:1"}, want: 0},
		{name: "no unit: unknown key", manifest: "brandng:\n  app_name: \"${ACME}\"\n", env: bootBundleKey, systemctl: noUnit, want: 8, says: `unknown field "brandng"`},
		{name: "no unit: not yaml", manifest: "branding: [\n", env: bootBundleKey, systemctl: noUnit, want: 8, says: "manifest"},
		{name: "no unit: provider without its key", manifest: "providers:\n  - name: main\n    type: anthropic\n    api_key_env: ACME_LLM_KEY\n", env: bootBundleKey, systemctl: noUnit, want: 9, says: `provider "main"`},
		{name: "a wrapper starts fleet: variable set nowhere", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: `[ "$3" = ExecStart ] && { echo "{ path=/usr/local/bin/start-fleet ; argv[]=start-fleet }"; exit 0; }` + "\n" + unitSystemctl, want: 10, says: "SANDBOX_REF"},
		{name: "the unit passes variables on: variable set nowhere", manifest: "sandbox:\n  image: \"${SANDBOX_REF}\"\n", env: bootBundleKey, systemctl: `[ "$3" = PassEnvironment ] && echo SANDBOX_REF` + "\n" + unitSystemctl, want: 10, says: "SANDBOX_REF"},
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
			systemctl := tc.systemctl
			if systemctl == "" {
				systemctl = unitSystemctl
			}
			rc, out, dataDir := runBootBundleProcess(t, tc.manifest, tc.env, systemctl, tc.shell...)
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
		"branding:\n  app_name: \"${ACME_WORD}\"\n  colour: \"${ACME_WORD}\"\n", bootBundleKey+"ACME_WORD="+value+"\n", unitSystemctl)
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
	v, err := bootBundleProblems(bootBundle{dir: bundle}, probe, true)
	if err != nil || len(v.refused) != 1 || asked != "kata" {
		t.Fatalf("asked %q, verdict %+v, err %v", asked, v, err)
	}
	asked = ""
	t.Setenv("FLEET_SANDBOX_RUNTIME", "crun")
	if v, err = bootBundleProblems(bootBundle{dir: bundle}, probe, true); err != nil || len(v.refused) != 0 || asked != "" {
		t.Fatalf("asked %q, verdict %+v, err %v", asked, v, err)
	}
}

// A private copy is judged in the place of the folder it stands for, where the
// service's variables lead as well. Not all of it can be: then only a fault of
// the manifest's text is a certain no.
func TestBootBundleInPlaceOf(t *testing.T) {
	t.Parallel()
	const logo = "branding:\n  logo: logo.svg\n"
	for name, tc := range map[string]struct {
		manifest string
		doubt    bool
		want     int
		says     string
	}{
		"good":                             {logo, false, 0, "ok: this release starts"},
		"cannot be told":                   {logo, true, 10, "leads back into it"},
		"cannot be told, and a fault":      {"sandbox:\n  containerfile: none\n", true, 10, "it may be that: "},
		"cannot be told, but the manifest": {"brandng: {}\n", true, 8, `unknown field "brandng"`},
		"not a copy":                       {logo, false, 1, "is not a private copy of"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			live, bundle, outside := filepath.Join(box, "live"), filepath.Join(box, "copy"), filepath.Join(box, "outside")
			for _, dir := range []string{live, bundle, outside} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for file, body := range map[string]string{"manifest.yaml": tc.manifest, "a.svg": "<svg/>"} {
				if err := os.WriteFile(filepath.Join(bundle, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			links := map[string]string{filepath.Join(bundle, "logo.svg"): filepath.Join(live, "a.svg"), filepath.Join(outside, "back"): live}
			if tc.doubt {
				links[filepath.Join(bundle, "out")] = outside
			}
			if name == "not a copy" {
				links[filepath.Join(bundle, ".git")] = "elsewhere"
			}
			for at, to := range links {
				if err := os.Symlink(to, at); err != nil {
					t.Fatal(err)
				}
			}
			rc, out, _ := runBootBundleIn(t, bundle, bootBundleKey, unitSystemctl, "BOOT_BUNDLE_PLACE="+live)
			if rc != tc.want || !strings.Contains(out, tc.says) {
				t.Errorf("exit %d, want %d with %q; output:\n%s", rc, tc.want, tc.says, out)
			}
		})
	}
}
