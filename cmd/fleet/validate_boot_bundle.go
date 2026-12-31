package main

// `fleet validate-config --boot-bundle` answers one question: would `fleet
// serve` of THIS binary start with the client bundle in --bundle-path, on this
// box? `fleet update` asks it with the new release before a bundle commit goes
// live and before anything is installed (ADR-0140).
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
// to a private temp directory instead of the box's data directory. With
// --in-place-of it rewrites the symlinks of the copy it is given, and nothing
// else. No value of the environment is printed.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	// exitBundleUnknown is its exit code when what is wrong may be right in the
	// server's environment, which this process does not know
	// (admincli.ServiceEnvironment), or when a copy cannot stand in for its
	// folder (clientconfig.PlacedCopy).
	exitBundleUnknown = 10
)

// bootBundle is the bundle asked about.
type bootBundle struct {
	dir string
	// place is the folder dir is a private copy of, to be judged as if it were
	// there (clientconfig.PlacedCopy). Empty for the folder itself.
	place string
}

// load is the server's loader. The strings say why its answer may not be about
// this bundle.
func (b bootBundle) load() (*clientconfig.Bundle, []string, error) {
	if b.place == "" {
		bundle, err := clientconfig.Load(b.dir)
		return bundle, nil, err
	}
	placed, err := clientconfig.PlaceCopy(b.dir, b.place)
	if err != nil {
		return nil, nil, &placeError{err}
	}
	return placed.Load()
}

// placeError is a copy that could not be made to stand in for its folder: the
// check did not run.
type placeError struct{ error }

// bundleVerdict is what bootBundleProblems found.
type bundleVerdict struct {
	refused   []error  // the server would not start
	unsure    []error  // it would not with the variables known here, and there may be others
	providers error    // it would not, unless an admin-managed provider fills in
	doubts    []string // why all of this may be about other files than the bundle's
	notes     []string
}

// runBootBundle is `validate-config --boot-bundle`.
func runBootBundle(w io.Writer, bundlePath, place string) int {
	envFile := config.ResolveEnvFile("")
	dir := strings.TrimSpace(bundlePath)
	if dir == "" {
		dir = clientconfig.DirFromEnvFile(envFile)
	}
	unit, known := admincli.ServiceEnvironment()
	// The runtime probe runs podman as the service user, as validate-config's
	// sandbox check does; asked before the environment is replaced.
	svcUser, svcHome := admincli.ServiceUserAndHome()
	redactor, err := adoptServiceEnv(unit, known, envFile, svcHome)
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
	v, err := bootBundleProblems(bootBundle{dir: dir, place: strings.TrimSpace(place)}, probe, known)
	if err != nil {
		fmt.Fprintf(os.Stderr, "validate-config: %s\n", redactor.Redact(err.Error()))
		return 1
	}
	for _, n := range v.notes {
		fmt.Fprintf(w, "note: %s\n", redactor.Redact(n))
	}
	problems := slices.Concat(v.refused, v.unsure)
	if v.providers != nil {
		problems = append(problems, v.providers)
	}
	if len(v.doubts) > 0 && !slices.ContainsFunc(v.refused, inManifest) {
		fmt.Fprintf(w, "not known whether this release starts with the client bundle %s: not all of it could be checked before it is in place:\n", dir)
		for _, d := range v.doubts {
			fmt.Fprintf(w, "  - %s\n", redactor.Redact(d))
		}
		for _, p := range problems {
			fmt.Fprintf(w, "  - it may be that: %s\n", redactor.Redact(bundleErrorText(p)))
		}
		return exitBundleUnknown
	}
	if len(problems) == 0 {
		fmt.Fprintf(w, "ok: this release starts with the client bundle %s\n", dir)
		return 0
	}
	rc := exitBundleRefused
	switch {
	case len(v.refused) > 0:
		fmt.Fprintf(w, "this release does not start with the client bundle %s:\n", dir)
	case len(v.unsure) > 0:
		rc = exitBundleUnknown
		fmt.Fprintf(w, "not known whether this release starts with the client bundle %s: fleet is not started by a systemd unit that says where all its variables come from, and with the ones known here:\n", dir)
	default:
		rc = exitBundleProviders
		fmt.Fprintf(w, "this release starts with the client bundle %s only with an LLM provider configured in the admin UI:\n", dir)
	}
	for _, p := range problems {
		fmt.Fprintf(w, "  - %s\n", redactor.Redact(bundleErrorText(p)))
	}
	return rc
}

// inManifest reports whether err is in the text of the manifest, which is the
// right file whatever else the check could not reach.
func inManifest(err error) bool {
	var ye yaml.Error
	return errors.As(err, &ye)
}

// adoptServiceEnv replaces this process's environment with the one the server
// gets: the unit's (nil without one), then envFile for what that leaves out (a
// development box without a unit has only the file). A manifest
// reads ${VAR}s, so an operator's shell must neither add one nor hide one. The
// returned redactor knows every value taken from there, except plain paths: a
// problem report names variables, never what they hold. Where the server's
// environment is not known, whoever calls may be what starts it, so its
// variables count for what nothing else sets.
func adoptServiceEnv(unit *config.UnitEnv, known bool, envFile, home string) (*redact.Redactor, error) {
	if unit == nil {
		unit = &config.UnitEnv{}
	}
	if len(unit.Unreadable) > 0 {
		return nil, fmt.Errorf("cannot read %s", strings.Join(unit.Unreadable, ", "))
	}
	caller := processEnv()
	next := map[string]string{"PATH": caller["PATH"], "HOME": caller["HOME"]}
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
	if !known {
		secret(caller)
		maps.Copy(next, caller)
	}
	maps.Copy(next, unit.Env)
	secret(unit.Env)
	if envFile != "" && !slices.Contains(unit.Files, envFile) {
		values, err := creds.ReadEnvValues(envFile)
		if err != nil {
			return nil, err
		}
		for k, v := range values {
			if _, set := next[k]; !unit.Unset[k] && (!set || !known) {
				next[k] = v
			}
		}
		secret(values)
	}
	// Everything is in the process environment already, as systemd does it, so
	// the loader has no file left to apply (and would admit fewer keys of it) —
	// unless the unit names one: then the server's loader reads it, and may set
	// again what the unit unsets.
	if _, set := unit.Env["FLEET_ENV_FILE"]; !set {
		delete(next, "FLEET_ENV_FILE")
	}
	os.Clearenv()
	for k, v := range next {
		if err := os.Setenv(k, v); err != nil {
			return nil, fmt.Errorf("set %s: %w", k, err)
		}
	}
	return red, nil
}

// processEnv is this process's environment without the names that would point
// the loader at another box's files.
func processEnv() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "FLEET_CLIENT_CONFIG_DIR" {
			env[k] = v
		}
	}
	return env
}

// bootBundleProblems runs the parts of run() (main.go) that a bundle can make
// fail, in boot order, against the process environment. probeRuntime is asked
// about an OCI runtime the bundle names. With envKnown false, a problem that
// another variable could make go away is not a refusal. The returned error means
// the check itself could not run.
func bootBundleProblems(asked bootBundle, probeRuntime func(context.Context, string) error, envKnown bool) (bundleVerdict, error) {
	var v bundleVerdict
	problem := func(err error, certain bool) {
		if certain || envKnown {
			v.refused = append(v.refused, err)
		} else {
			v.unsure = append(v.unsure, err)
		}
	}
	bundle, doubts, loadErr, asideErr := loadBundleAside(asked)
	if asideErr != nil {
		return v, asideErr
	}
	v.doubts = doubts
	if loadErr != nil {
		certain := envKnown
		if !certain {
			certain, loadErr = certainFault(asked, loadErr)
		}
		problem(loadErr, certain)
		return v, nil // nothing further can be asked of a bundle that does not load
	}
	if err := validateConnectorParentEnvSeparation(bundle); err != nil {
		problem(err, true) // compares names
	}
	config.RegisterAllowedEnvVars(bundle.EnvVarNames()...)
	cfg, err := config.Load(envreg.Get("FLEET_ENV_FILE"))
	if err != nil {
		// The box's own settings, not the bundle: every bundle fails alike, and
		// refusing a commit for it would point the operator at the wrong file.
		v.notes = append(v.notes, "the server's own settings do not load, so the sandbox, provider and A2A parts of the bundle were not checked: "+err.Error())
		return v, nil //nolint:nilerr // said in the notes
	}
	if err := bundleSandboxProblem(cfg, bundle, probeRuntime); err != nil {
		problem(err, false)
	}
	if cfg.A2AEnabled {
		if _, err := buildA2AConfig(cfg, bundle, false); err != nil {
			problem(fmt.Errorf("a2a: %w", err), false)
		}
	}
	v.providers = bundleProvidersProblem(cfg, bundle)
	return v, nil
}

// manifestVar is a ${VAR} reference of a manifest.
var manifestVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)`)

// certainFault tells whether the bundle fails to load whatever the
// environment holds, and why: its manifest uses no variable, or has a key this
// release does not know. The loader asks for the variables first, so the unset
// ones get a value for a second look; nothing else runs in this process.
func certainFault(asked bootBundle, loadErr error) (certain bool, why error) {
	manifest, err := os.ReadFile(filepath.Join(asked.dir, "manifest.yaml"))
	if err != nil {
		return true, loadErr
	}
	vars := manifestVar.FindAllStringSubmatch(string(manifest), -1)
	for _, m := range vars {
		if strings.TrimSpace(envreg.Unregistered(m[1])) == "" {
			_ = os.Setenv(m[1], "placeholder")
		}
	}
	var unknown *yaml.UnknownFieldError
	_, _, second, err := loadBundleAside(asked)
	if err == nil && errors.As(second, &unknown) {
		return true, second
	}
	return len(vars) == 0, loadErr
}

// loadBundleAside is clientconfig.Load with its writes sent to a temp
// directory: the check runs as root, and a merged skills tree or a plugin data
// directory it left in the box's data directory would be root's, which the
// server then refuses to use.
func loadBundleAside(asked bootBundle) (bundle *clientconfig.Bundle, doubts []string, loadErr, err error) {
	tmp, err := os.MkdirTemp("", "fleet-bundle-check-")
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	const dataDir = "FLEET_DATA_DIR"
	was, had := envreg.Lookup(dataDir)
	if err := os.Setenv(dataDir, tmp); err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		if had {
			_ = os.Setenv(dataDir, was)
		} else {
			_ = os.Unsetenv(dataDir)
		}
	}()
	bundle, doubts, loadErr = asked.load()
	var notPlaced *placeError
	if errors.As(loadErr, &notPlaced) {
		return nil, nil, nil, loadErr
	}
	return bundle, doubts, loadErr, nil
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
