package main

// `fleet validate-config --boot-bundle` answers one question: would `fleet
// serve` of THIS binary start with the client bundle in --bundle-path, on this
// box? `fleet update` asks it with the new release before a bundle commit goes
// live and before anything is installed (ADR-0139).
//
// It covers every step between process start and serving that a bundle can make
// fail: the loader (the MCP broker child runs the same one), the sandbox block,
// the connector/parent environment separation, the providers table and the A2A
// card. It is narrower than plain validate-config on purpose: that verb's
// blocking list also holds the database, the sandbox image and the API key,
// none of which a different bundle commit would repair.
//
// Read-only: no network, no database, nothing from the bundle is executed, and
// what the loader writes (the merged skills tree, plugin data directories) goes
// to a private temp directory instead of the box's data directory. No value of
// the environment is printed.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/ElcanoTek/fleet/internal/admincli"
	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/creds"
	"github.com/ElcanoTek/fleet/internal/redact"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

const (
	// exitBundleRefused is --boot-bundle's exit code when the server would not
	// start with the bundle. Distinct from every other outcome, so `fleet
	// update` refuses on exactly this and never on a crash or a usage error.
	exitBundleRefused = 8
	// exitBundleProviders is its exit code when the only problem is that the
	// LLM providers cannot be built from the bundle and the environment. An
	// admin-managed provider in the database can supply what is missing, and
	// this check does not read the database, so the answer is "not known":
	// `fleet update` compares it with the bundle the box already runs.
	exitBundleProviders = 9
)

// bundleVerdict is what bootBundleProblems found.
type bundleVerdict struct {
	refused   []error // the server would not start
	providers error   // it would not, unless an admin-managed provider fills in
	notes     []string
}

// runBootBundle is `validate-config --boot-bundle`.
func runBootBundle(w io.Writer, bundlePath string) int {
	envFile := config.ResolveEnvFile("")
	dir := strings.TrimSpace(bundlePath)
	if dir == "" {
		dir = clientconfig.DirFromEnvFile(envFile)
	}
	env, unitFiles := admincli.ServiceEnvironment()
	// The runtime probe runs podman as the service user, as validate-config's
	// sandbox check does; asked before the environment is replaced.
	svcUser, svcHome := admincli.ServiceUserAndHome()
	redactor, err := adoptServiceEnv(env, unitFiles, envFile, svcHome)
	if err != nil {
		fmt.Fprintf(os.Stderr, "validate-config: read the server's environment: %v\n", err)
		return 1
	}
	// The loader's warnings are not this verb's subject: the server logs them.
	slog.SetDefault(slog.New(slog.DiscardHandler))

	probe := func(ctx context.Context, runtime string) error {
		podman, _ := sandbox.ServiceStorePodmanExec(svcUser, svcHome, os.Geteuid() == 0)
		podman.Binary = "podman"
		return bundleRuntimeProblem(ctx, podman, runtime)
	}
	v, err := bootBundleProblems(dir, probe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "validate-config: %s\n", redactor.Redact(err.Error()))
		return 1
	}
	for _, n := range v.notes {
		fmt.Fprintf(w, "note: %s\n", redactor.Redact(n))
	}
	problems := v.refused
	if v.providers != nil {
		problems = append(problems, v.providers)
	}
	if len(problems) == 0 {
		fmt.Fprintf(w, "ok: this release starts with the client bundle %s\n", dir)
		return 0
	}
	fmt.Fprintf(w, "this release does not start with the client bundle %s:\n", dir)
	for _, p := range problems {
		fmt.Fprintf(w, "  - %s\n", redactor.Redact(bundleErrorText(p)))
	}
	if len(v.refused) == 0 {
		return exitBundleProviders
	}
	return exitBundleRefused
}

// adoptServiceEnv replaces this process's environment with the one the server
// gets: the unit's Environment= and EnvironmentFile=s, then envFile for what
// they leave unset (a development box without a unit has only that). A manifest
// reads ${VAR}s, so an operator's shell must neither add one nor hide one. The
// returned redactor knows every value taken from an env file, except plain
// paths: a problem report names variables, never what they hold.
func adoptServiceEnv(unitEnv map[string]string, unitFiles []string, envFile, home string) (*redact.Redactor, error) {
	next := map[string]string{"PATH": envreg.Get("PATH"), "HOME": envreg.Get("HOME")}
	if home != "" {
		next["HOME"] = home
	}
	red := redact.NewRedactor(nil)
	secret := func(values map[string]string) {
		for _, v := range values {
			if len(v) >= 8 && !redact.IsPathListValue(v) {
				red.AddLiteral(v)
			}
		}
	}
	for k, v := range unitEnv {
		next[k] = v
	}
	secret(unitEnv)
	seen := map[string]bool{}
	for _, f := range unitFiles {
		values, err := creds.ReadEnvValues(f)
		if err != nil {
			return nil, err
		}
		seen[f] = true
		for k, v := range values {
			next[k] = v
		}
		secret(values)
	}
	if envFile != "" && !seen[envFile] {
		values, err := creds.ReadEnvValues(envFile)
		if err != nil {
			return nil, err
		}
		for k, v := range values {
			if _, set := next[k]; !set {
				next[k] = v
			}
		}
		secret(values)
	}
	// Everything is in the process environment already, as systemd does it, so
	// the loader has no file left to apply (and would admit fewer keys of it).
	delete(next, "FLEET_ENV_FILE")
	os.Clearenv()
	for k, v := range next {
		if err := os.Setenv(k, v); err != nil {
			return nil, fmt.Errorf("set %s: %w", k, err)
		}
	}
	return red, nil
}

// bootBundleProblems runs the parts of run() (main.go) that a bundle can make
// fail, in boot order, against the process environment. probeRuntime is asked
// about an OCI runtime the bundle names. The returned error means the check
// itself could not run.
func bootBundleProblems(dir string, probeRuntime func(context.Context, string) error) (bundleVerdict, error) {
	var v bundleVerdict
	bundle, loadErr, asideErr := loadBundleAside(dir)
	if asideErr != nil {
		return v, asideErr
	}
	if loadErr != nil {
		v.refused = append(v.refused, loadErr)
		return v, nil // nothing further can be asked of a bundle that does not load
	}
	if err := validateConnectorParentEnvSeparation(bundle); err != nil {
		v.refused = append(v.refused, err)
	}
	config.RegisterAllowedEnvVars(bundle.EnvVarNames()...)
	cfg, err := config.Load("")
	if err != nil {
		// The box's own settings, not the bundle: every bundle fails alike, and
		// refusing a commit for it would point the operator at the wrong file.
		v.notes = append(v.notes, "the server's own settings do not load, so the sandbox, provider and A2A parts of the bundle were not checked: "+err.Error())
		return v, nil //nolint:nilerr // said in the notes
	}
	if err := bundleSandboxProblem(cfg, bundle, probeRuntime); err != nil {
		v.refused = append(v.refused, err)
	}
	if cfg.A2AEnabled {
		if _, err := buildA2AConfig(cfg, bundle, false); err != nil {
			v.refused = append(v.refused, fmt.Errorf("a2a: %w", err))
		}
	}
	v.providers = bundleProvidersProblem(cfg, bundle)
	return v, nil
}

// loadBundleAside is clientconfig.Load with its writes sent to a temp
// directory: the check runs as root, and a merged skills tree or a plugin data
// directory it left in the box's data directory would be root's, which the
// server then refuses to use.
func loadBundleAside(dir string) (bundle *clientconfig.Bundle, loadErr, err error) {
	tmp, err := os.MkdirTemp("", "fleet-bundle-check-")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	const dataDir = "FLEET_DATA_DIR"
	was, had := envreg.Lookup(dataDir)
	if err := os.Setenv(dataDir, tmp); err != nil {
		return nil, nil, err
	}
	defer func() {
		if had {
			_ = os.Setenv(dataDir, was)
		} else {
			_ = os.Unsetenv(dataDir)
		}
	}()
	bundle, loadErr = clientconfig.Load(dir)
	return bundle, loadErr, nil
}

// bundleSandboxProblem resolves the bundle's sandbox block as boot does and
// reports what would stop the pool from being built. The image itself is not
// looked for: the update pulls or builds it afterwards.
func bundleSandboxProblem(cfg *config.Config, bundle *clientconfig.Bundle, probeRuntime func(context.Context, string) error) error {
	envRuntime := strings.TrimSpace(cfg.SandboxRuntime)
	resolved := *cfg
	if err := agent.ApplyBundleSandbox(&resolved, bundle); err != nil {
		return err
	}
	if !sandboxIsContainerBacked(cfg) {
		return nil
	}
	if resolved.SandboxBackend == sandbox.BackendKubernetes {
		_, err := parseKubernetesSandbox(&resolved)
		return err
	}
	// Only a runtime the BUNDLE names: one from the environment is the box's.
	if envRuntime != "" || resolved.SandboxRuntime == "" || probeRuntime == nil {
		return nil
	}
	return probeRuntime(context.Background(), resolved.SandboxRuntime)
}

// bundleRuntimeProblem is the boot path's own runtime preflight, asked only
// when podman answers at all: a podman that does not is the box's problem.
func bundleRuntimeProblem(ctx context.Context, podman sandbox.PodmanExec, runtime string) error {
	if _, err := exec.LookPath(podman.Binary); err != nil {
		return nil // no podman: not something a bundle can fix
	}
	infoCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if podman.CommandContext(infoCtx, "", "info").Run() != nil {
		return nil
	}
	return sandbox.PreflightRuntime(ctx, podman, runtime)
}

// bundleProvidersProblem builds the LLM provider table boot builds when no
// admin-managed provider exists (agent.New): the bundle's providers, or one
// OpenRouter provider when it declares none.
func bundleProvidersProblem(cfg *config.Config, bundle *clientconfig.Bundle) error {
	if providers := toAgentcoreProviders(bundle); len(providers) > 0 {
		_, err := agentcore.NewModelResolverWithProviders(providers)
		return err
	}
	if _, err := agentcore.NewModelResolver(cfg.OpenRouterAPIKey); err != nil {
		return fmt.Errorf("the bundle declares no providers: %w", err)
	}
	return nil
}

// bundleErrorText is err without the manifest excerpt a YAML error carries: it
// quotes the text AFTER ${VAR} substitution, so it can hold a value.
func bundleErrorText(err error) string {
	text := err.Error()
	var ye yaml.Error
	if errors.As(err, &ye) {
		text = strings.ReplaceAll(text, ye.Error(), ye.FormatError(false, false))
	}
	return strings.TrimSpace(text)
}
