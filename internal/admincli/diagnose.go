package admincli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/creds"
	"github.com/ElcanoTek/fleet/internal/migrations"
	"github.com/ElcanoTek/fleet/internal/redact"
)

// cmdDiagnose is the `fleet diagnose` support-bundle collector. It gathers
// the read-only health/status report, a REDACTED config summary, the migration
// versions of both databases, and sandbox image info into a single gzipped tar
// archive an operator can attach to an issue. It NEVER uploads anything — it only
// writes a local file — and it NEVER writes a secret VALUE into the bundle: every
// section is run through the centralized scrubber (internal/redact, seeded with
// the values of secret-named env vars) before it is added to the tarball, and the
// config section lists only env-var NAMES (no values) and bundle metadata (app
// name, model hints, MCP server names — never credentials).
//
// The health section REUSES the exact `fleet status` checks (see
// captureHealth) rather than re-implementing them, so the bundle's view of health
// can never drift from `fleet doctor`.
//
// Exit codes: 0 wrote the bundle · 1 usage/IO error. A failed individual section
// is NOT fatal: its file carries an "ERROR collecting …" line and the rest of the
// bundle is still written, so a box with (say) podman missing still produces a
// useful bundle.
func cmdDiagnose(argv []string) int {
	fs := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	out := fs.String("output", "", "output tarball path (default fleet-diagnose-<UTC stamp>.tar.gz in the current dir)")
	chatURL := fs.String("chat-database-url", "", "chat Postgres DSN (default DATABASE_URL, schema chat)")
	schedURL := fs.String("sched-database-url", "", "sched Postgres DSN (default DATABASE_URL, schema sched)")
	bundleDir := fs.String("client-config", "", "client bundle dir (default FLEET_CLIENT_CONFIG_DIR / config/default)")
	service := fs.String("service", "", "systemd unit to inspect (default FLEET_SERVICE_NAME / fleet)")
	skipSandbox := fs.Bool("no-sandbox", false, "skip the podman sandbox checks (status + sandbox sections)")
	if err := fs.Parse(argv); err != nil {
		return 1
	}

	dc := &diagnoseCollector{
		chatURL:     strings.TrimSpace(*chatURL),
		schedURL:    strings.TrimSpace(*schedURL),
		bundleDir:   strings.TrimSpace(*bundleDir),
		service:     serviceName(*service),
		skipSandbox: *skipSandbox,
		redactor:    newDiagnoseRedactor(),
	}

	outPath := strings.TrimSpace(*out)
	if outPath == "" {
		outPath = fmt.Sprintf("fleet-diagnose-%s.tar.gz", time.Now().UTC().Format("20060102T150405Z"))
	}

	if err := dc.write(outPath); err != nil {
		return errf(1, "diagnose: %v", err)
	}
	fmt.Fprintf(os.Stderr, "wrote support bundle (secret values redacted) → %s\n", outPath)
	fmt.Println(outPath)
	return 0
}

// newDiagnoseRedactor seeds the scrubber with the canonical patterns PLUS
// literal redaction of the values of secret-named env vars (OPENROUTER_API_KEY,
// connector credentials, …) so a novel key format is still scrubbed by value —
// the same construction agentcore uses for tool output. The literals come from
// the process env AND the deployment env file: the unit does not export the
// file to login shells, so on a provisioned box the process env is nearly
// empty and a file-only credential that surfaced in a section (a podman error
// echoing an env var, a DSN in a ping failure) had no literal to match.
func newDiagnoseRedactor() *redact.Redactor {
	r := redact.NewRedactor(nil)
	r.RegisterEnvLiterals(os.Environ())
	r.RegisterEnvLiterals(envFileEnviron())
	return r
}

// envFileEnviron returns the deployment env file's pairs in os.Environ() form
// ("NAME=value"). Unreadable/missing file → nil (the caller degrades to the
// process env). Values leave this function only into the redactor's literal
// set; nothing here prints them.
func envFileEnviron() []string {
	vals, err := creds.ReadEnvValues(serverEnvFile(""))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(vals))
	for k, v := range vals {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// diagnoseCollector holds the resolved inputs and the shared scrubber. One method
// per bundle section; each returns the section body as a string (the writer loop
// redacts and adds it).
type diagnoseCollector struct {
	chatURL     string
	schedURL    string
	bundleDir   string
	service     string
	skipSandbox bool
	redactor    *redact.Redactor
}

// section is one file in the bundle: a name and the function that produces its
// (pre-redaction) body.
type section struct {
	name string
	fn   func(ctx context.Context) string
}

func (dc *diagnoseCollector) sections() []section {
	return []section{
		{"status.txt", dc.collectStatus},
		{"config.txt", dc.collectConfig},
		{"db.txt", dc.collectDB},
		{"sandbox.txt", dc.collectSandbox},
	}
}

// write runs every section, scrubs each body, and writes them into a gzipped tar
// at outPath. A failing section is captured as an "ERROR collecting …" line (via
// each collector returning that text) so the bundle is always complete.
func (dc *diagnoseCollector) write(outPath string) error {
	f, err := os.Create(outPath) //nolint:gosec // G304: operator-supplied output path for a support bundle, not request/LLM input.
	if err != nil {
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	// Close errors matter for an archive (a truncated tar is a corrupt bundle), so
	// surface them rather than deferring a bare Close.
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	now := time.Now().UTC()
	for _, sec := range dc.sections() {
		body := dc.redactor.Redact(sec.fn(ctx))
		if err := writeTarFile(tw, sec.name, body, now); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			_ = f.Close()
			return fmt.Errorf("write %s: %w", sec.name, err)
		}
	}

	if err := tw.Close(); err != nil {
		_ = gw.Close()
		_ = f.Close()
		return fmt.Errorf("close tar: %w", err)
	}
	if err := gw.Close(); err != nil {
		_ = f.Close()
		return fmt.Errorf("close gzip: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", outPath, err)
	}
	return nil
}

// writeTarFile adds a single text member to the tar. 0600 because a support
// bundle can still contain non-secret-but-sensitive operational detail (hostnames,
// DSN hosts) the operator should choose to share, not the world.
func writeTarFile(tw *tar.Writer, name, body string, modTime time.Time) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0o600,
		Size:    int64(len(body)),
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write([]byte(body))
	return err
}

// ── section collectors ───────────────────────────────────────────────────────

// collectStatus reuses the EXACT `fleet status` health checks (captureHealth)
// so the bundle's health view can never drift from `fleet doctor`.
func (dc *diagnoseCollector) collectStatus(ctx context.Context) string {
	return captureHealth(ctx, dc.chatURL, dc.schedURL, dc.bundleDir, dc.service, dc.skipSandbox)
}

// collectConfig summarizes the deployment config WITHOUT any secret value: it
// lists the NAMES of the set FLEET_*/CHAT_* env vars (names only, never values)
// and the loaded bundle's non-credential metadata (app name, model hints, MCP
// server names). Even so the whole body is run through the scrubber by write().
func (dc *diagnoseCollector) collectConfig(_ context.Context) string {
	var sb strings.Builder
	sb.WriteString("# fleet config summary (names + non-credential metadata only — no secret values)\n\n")

	sb.WriteString("## environment variable names set (values intentionally omitted)\n")
	names := configEnvNames(os.Environ(), envFileEnviron())
	if len(names) == 0 {
		sb.WriteString("(none of FLEET_*/CHAT_*/DATABASE_URL/OPENROUTER_API_KEY are set in the process env or " + serverEnvFile("") + ")\n")
	}
	for _, n := range names {
		sb.WriteString(n + "\n")
	}

	sb.WriteString("\n## client bundle\n")
	b, err := clientconfig.Load(dc.bundleDir)
	if err != nil {
		fmt.Fprintf(&sb, "ERROR collecting bundle: %v\n", err)
		return sb.String()
	}
	fmt.Fprintf(&sb, "dir:         %s\n", b.Dir)
	fmt.Fprintf(&sb, "app_name:    %s\n", b.Branding.AppName)
	fmt.Fprintf(&sb, "model_core:  %s\n", b.Models.DefaultCore)
	fmt.Fprintf(&sb, "model_max:   %s\n", b.Models.DefaultMax)
	fmt.Fprintf(&sb, "mcp_servers: %d\n", len(b.MCPCatalog))
	for _, s := range b.MCPCatalog {
		// Name + type only — never the command/url/headers, which can carry tokens.
		fmt.Fprintf(&sb, "  - %s (%s)\n", s.Name, s.Type)
	}
	return sb.String()
}

// configEnvNames merges the deployment-relevant variable NAMES from the process
// env and the env file, each tagged with where it is set — "(process env)",
// "(env file)", or both — so a support bundle from a provisioned box (where the
// unit reads the file and the shell has none of it) still shows what the
// deployment is configured with. Names only: the values never enter the
// returned slice.
func configEnvNames(processEnv, fileEnv []string) []string {
	relevant := func(name string) bool {
		return strings.HasPrefix(name, "FLEET_") || strings.HasPrefix(name, "CHAT_") || name == "DATABASE_URL" || name == "OPENROUTER_API_KEY"
	}
	where := map[string][]string{}
	add := func(environ []string, source string) {
		for _, kv := range environ {
			eq := strings.IndexByte(kv, '=')
			if eq <= 0 {
				continue
			}
			if name := kv[:eq]; relevant(name) {
				where[name] = append(where[name], source)
			}
		}
	}
	add(processEnv, "process env")
	add(fileEnv, "env file")
	names := make([]string, 0, len(where))
	for name, sources := range where {
		names = append(names, name+" ("+strings.Join(sources, " + ")+")")
	}
	sort.Strings(names)
	return names
}

// collectDB reports the one migration ledger (core.schema_versions, #2049
// M6) via READ-ONLY SQL: the current version, applied and pending counts,
// whether the database has adopted the one ledger yet (and, before it has,
// what the two legacy ledgers record). It opens a bare pgx connection — it
// never runs migrations and never writes — and echoes only the host of the DSN
// (userinfo stripped by redactDSN), never the password.
func (dc *diagnoseCollector) collectDB(ctx context.Context) string {
	var sb strings.Builder
	sb.WriteString("# database migration version (read-only; no migrations run, no secrets)\n\n")
	sb.WriteString(migrationSummary(ctx, dc.chatURL))
	sb.WriteString("\n")
	return sb.String()
}

// migrationSummary is one line about the one migration ledger. Any failure
// (DSN unresolved, DB unreachable) becomes an "ERROR" line, never a fatal —
// a box with its database down still yields a bundle.
func migrationSummary(ctx context.Context, flagURL string) string {
	dsn, err := chatDSN(flagURL)
	if err != nil {
		return fmt.Sprintf("migrations: ERROR DSN unresolved: %v", err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Sprintf("migrations: ERROR open: %v (dsn=%s)", err, redactDSN(dsn))
	}
	defer func() { _ = db.Close() }()
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rep, err := migrations.Status(qctx, db)
	if err != nil {
		return fmt.Sprintf("migrations: ERROR %v (dsn=%s)", err, redactDSN(dsn))
	}
	return describeMigrationReport(rep) + " [" + redactDSN(dsn) + "]"
}

// describeMigrationReport renders a report on one line for diagnose and
// status.
func describeMigrationReport(rep migrations.Report) string {
	cur := "none"
	if rep.CurrentVersion != nil {
		cur = strconv.Itoa(*rep.CurrentVersion)
	}
	state := "clean"
	switch {
	case rep.Problem != "":
		state = "REFUSED: " + rep.Problem
	case len(rep.Unknown) > 0:
		if len(rep.Unknown) == 1 {
			state = fmt.Sprintf("REFUSED: version %s is not shipped by this build (a newer fleet migrated the database)", infoVersions(rep.Unknown))
		} else {
			state = fmt.Sprintf("REFUSED: versions %s are not shipped by this build (a newer fleet migrated the database)", infoVersions(rep.Unknown))
		}
	case len(rep.Mismatched) > 0:
		if len(rep.Mismatched) == 1 {
			state = fmt.Sprintf("REFUSED: version %s was recorded from a different file than this build ships (an edited migration; docs/MIGRATIONS.md)", infoVersions(rep.Mismatched))
		} else {
			state = fmt.Sprintf("REFUSED: versions %s were recorded from a different file than this build ships (an edited migration; docs/MIGRATIONS.md)", infoVersions(rep.Mismatched))
		}
	case rep.Dirty:
		state = "DIRTY (a migration was left half-applied: fleet migrate force)"
	}
	adopted := "adopted (" + rep.MigrationTable + ")"
	if !rep.Adopted {
		adopted = "NOT adopted yet — the next fleet start moves the legacy ledgers into " + rep.MigrationTable + " (" + rep.Legacy + ")"
	}
	return fmt.Sprintf("migrations: version %s, %d applied, %d pending, %s; %s", cur, len(rep.Applied), len(rep.Pending), state, adopted)
}

// collectSandbox records the resolved sandbox image ref the running process would
// consume and, when podman is present, `podman images` for that ref (digest +
// size). It does NOT run a container (that is the status section's job) — this is
// a metadata snapshot. podman absent or the image missing is reported, not fatal.
func (dc *diagnoseCollector) collectSandbox(ctx context.Context) string {
	var sb strings.Builder
	sb.WriteString("# sandbox image info\n\n")

	ref := sandboxImageEnv()
	if ref == "" {
		if b, err := clientconfig.Load(dc.bundleDir); err == nil {
			ref = strings.TrimSpace(b.Sandbox().ResolvedImageRef())
		}
	}
	if ref == "" {
		sb.WriteString("resolved image ref: (none — set FLEET_SANDBOX_IMAGE or the bundle's sandbox.tag/image)\n")
		return sb.String()
	}
	fmt.Fprintf(&sb, "resolved image ref: %s\n\n", ref)

	if dc.skipSandbox {
		sb.WriteString("(podman inspection skipped: --no-sandbox)\n")
		return sb.String()
	}
	if _, err := exec.LookPath("podman"); err != nil {
		sb.WriteString("podman not on PATH — cannot inspect the image (install podman)\n")
		return sb.String()
	}

	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	//nolint:gosec // G204: fixed "podman" binary; ref is the operator's resolved bundle image, not request/LLM input. --format is a literal template.
	cmd := exec.CommandContext(ictx, "podman", "images", "--format", "{{.Repository}}:{{.Tag}} {{.ID}} {{.Size}} (created {{.CreatedAt}})", ref)
	outBytes, err := cmd.CombinedOutput()
	out := strings.TrimSpace(string(outBytes))
	switch {
	case err != nil:
		fmt.Fprintf(&sb, "podman images %s: ERROR %v: %s\n", ref, err, firstLine(out))
	case out == "":
		fmt.Fprintf(&sb, "image %s not present locally (build it: scripts/build-sandbox-image.sh)\n", ref)
	default:
		sb.WriteString(out + "\n")
	}
	return sb.String()
}

// captureHealth runs the EXACT `fleet status` checks and returns their
// report as a string, so the diagnose bundle's status.txt is byte-for-byte the
// same set of ✓/✗ lines `fleet doctor` prints — no duplicated logic. It
// points both report writers at one buffer (the header/summary that status sends
// to stderr is captured here too, for a self-contained section). The DSN values
// echoed by the checks are already userinfo-stripped (redactDSN); the whole body
// is additionally scrubbed by write().
func captureHealth(ctx context.Context, chatURL, schedURL, bundleDir, service string, skipSandbox bool) string {
	var buf bytes.Buffer
	r := &report{out: &buf, summary: &buf}
	r.head()

	bundle := checkBundle(r, bundleDir)
	checkEnv(r)
	checkDB(r, "chat database", chatURL, chatDSN)
	checkDB(r, "sched database", schedURL, schedDSN)
	checkMigrations(r, chatURL)
	checkActiveWork(r, serviceName(service), schedURL, chatURL, true)
	if skipSandbox {
		r.skip("sandbox image", "skipped (--no-sandbox)")
	} else {
		checkSandbox(r, bundle)
	}
	checkService(r, serviceName(service))
	checkSSHPasswords(r)
	r.finish()

	_ = ctx // checks use their own short per-call timeouts; ctx reserved for parity with other collectors.
	return buf.String()
}

// infoVersions lists the versions of a report's rows ("201, 202").
func infoVersions(is []migrations.Info) string {
	parts := make([]string, len(is))
	for i, x := range is {
		parts[i] = strconv.Itoa(x.Version)
	}
	return strings.Join(parts, ", ")
}
