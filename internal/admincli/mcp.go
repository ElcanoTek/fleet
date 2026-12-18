package admincli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/creds"
	"github.com/ElcanoTek/fleet/internal/plural"
)

// cmdMCP dispatches `fleet mcp account set|list|del` — the MCP credential
// account store over the 0600 env file. Values are read from stdin (never argv);
// list never prints values.
//
// The file is the SERVER env file (serverEnvFile: --env-file, FLEET_ENV_FILE,
// /etc/fleet/fleet.env on a provisioned box, else .env.local) — the same one
// every other credential writer (`fleet config set-*`, `fleet env edit`)
// targets and the unit reads. These verbs used to default to a CWD-relative
// .env.local unconditionally, so `sudo fleet mcp account set` on a provisioned
// box wrote /root/.env.local: the command reported success and the broker
// never saw the seat.
//
// Account secrets are stored as suffixed env keys: <VAR>_<UPPER(account)>. The
// account name is canonicalized first (creds.CanonicalAccount: hyphen/space
// folded to underscore), so `client-a` and `client_a` write the SAME key and
// never fork two seats. This is the same convention creds.ApplyClientSuffix
// overlays at run time.
const mcpUsage = "usage: fleet mcp account set|list|del  |  fleet mcp reload  |  fleet mcp schema-issues"

func cmdMCP(argv []string) int {
	if len(argv) < 1 {
		return errf(1, mcpUsage)
	}
	switch argv[0] {
	case "account":
		return cmdMCPAccount(argv[1:])
	case "reload":
		return mcpReload(argv[1:])
	case "schema-issues":
		return mcpSchemaIssues(argv[1:])
	default:
		return errf(1, mcpUsage)
	}
}

func cmdMCPAccount(argv []string) int {
	sub := ""
	rest := argv
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "set":
		return mcpAccountSet(rest)
	case "list", "ls":
		return mcpAccountList(rest)
	case "del", "delete", "rm":
		return mcpAccountDel(rest)
	default:
		return errf(1, "usage: fleet mcp account set|list|del")
	}
}

// mcpReload triggers a hot-reload of the MCP catalog (#218) by POSTing to the
// orchestrator's admin endpoint. It re-reads the client-config bundle and applies
// server add/remove/restart to the live agent without a process restart, then
// pretty-prints the summary. Auth is the orchestrator admin key (X-API-Key).
func mcpReload(argv []string) int {
	fs := flag.NewFlagSet("mcp reload", flag.ContinueOnError)
	addr := fs.String("server", "", "orchestrator address (default FLEET_ORCHESTRATOR_ADDR or 127.0.0.1:8000)")
	adminKey := fs.String("admin-key", "", "admin API key (default ADMIN_API_KEY env)")
	asJSON := fs.Bool("json", false, "emit the raw JSON summary")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	key := resolveAdminKey(*adminKey)
	if key == "" {
		return errf(1, "admin key required: pass --admin-key or set ADMIN_API_KEY (in the shell or in %s)", serverEnvFile(""))
	}
	url := resolveOrchestratorURL(*addr) + "/admin/mcp-servers/reload"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return errf(1, "build request: %v", err)
	}
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errf(5, "POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return errf(5, "reload failed (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if *asJSON {
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	}
	var sum struct {
		Added     []string `json:"added"`
		Removed   []string `json:"removed"`
		Restarted []string `json:"restarted"`
		Unchanged []string `json:"unchanged"`
	}
	if err := json.Unmarshal(body, &sum); err != nil {
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	}
	fmt.Printf("MCP reload complete: added=%d removed=%d restarted=%d unchanged=%d\n",
		len(sum.Added), len(sum.Removed), len(sum.Restarted), len(sum.Unchanged))
	printReloadList("added", sum.Added)
	printReloadList("removed", sum.Removed)
	printReloadList("restarted", sum.Restarted)
	return 0
}

// resolveAdminKey is --admin-key, else ADMIN_API_KEY from the process env or
// the deployment env file. The unit does not export the file to login shells,
// so a bare os.Getenv here made `fleet mcp reload` demand --admin-key on a box
// whose /etc/fleet/fleet.env carried the key all along.
func resolveAdminKey(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	return strings.TrimSpace(envOrFile("ADMIN_API_KEY"))
}

// mcpSchemaIssue mirrors agentcore.ToolSchemaIssue on the wire (admincli
// stays free of the agent runtime's imports).
type mcpSchemaIssue struct {
	Server   string    `json:"server"`
	Tool     string    `json:"tool"`
	Status   string    `json:"status"`
	Detail   string    `json:"detail"`
	LastSeen time.Time `json:"last_seen"`
}

// mcpSchemaIssues prints the running server's record of MCP tools whose input
// schema needed translation (rewritten) or was withheld from the model
// (invalid), from GET /admin/mcp-servers/schema-issues. Exit 0 whenever the
// record was read, findings or not; `fleet doctor` grades them.
func mcpSchemaIssues(argv []string) int {
	fs := flag.NewFlagSet("mcp schema-issues", flag.ContinueOnError)
	addr := fs.String("server", "", "orchestrator address (default FLEET_ORCHESTRATOR_ADDR or 127.0.0.1:8000)")
	adminKey := fs.String("admin-key", "", "admin API key (default ADMIN_API_KEY env)")
	asJSON := fs.Bool("json", false, "emit the raw JSON record")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	key := resolveAdminKey(*adminKey)
	if key == "" {
		return errf(1, "admin key required: pass --admin-key or set ADMIN_API_KEY (in the shell or in %s)", serverEnvFile(""))
	}
	url := resolveOrchestratorURL(*addr) + "/admin/mcp-servers/schema-issues"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return errf(1, "build request: %v", err)
	}
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errf(5, "GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return errf(5, "schema-issues failed (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if *asJSON {
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	}
	var record struct {
		Since  time.Time        `json:"since"`
		Issues []mcpSchemaIssue `json:"issues"`
	}
	if err := json.Unmarshal(body, &record); err != nil {
		return errf(5, "decode schema-issues: %v", err)
	}
	printSchemaIssues(os.Stdout, record.Since, record.Issues)
	return 0
}

func printSchemaIssues(w io.Writer, since time.Time, issues []mcpSchemaIssue) {
	sinceText := since.UTC().Format(time.RFC3339)
	if len(issues) == 0 {
		fmt.Fprintf(w, "No MCP tool schema issues recorded since %s (the record fills as turns use each connector).\n", sinceText)
		return
	}
	fmt.Fprintf(w, "MCP tool schema issues recorded since %s:\n", sinceText)
	for _, i := range issues {
		mark, meaning := "!", "translated for the model; the connector should update its schema"
		if i.Status == "invalid" {
			mark, meaning = "✗", "WITHHELD from the model; the connector must fix its schema"
		}
		fmt.Fprintf(w, "  %s %-9s mcp_%s_%s (%s)\n      %s\n", mark, i.Status, i.Server, i.Tool, meaning, i.Detail)
	}
}

func printReloadList(label string, names []string) {
	for _, n := range names {
		fmt.Printf("  %s: %s\n", label, n)
	}
}

// resolveOrchestratorURL turns a flag/env address into a base URL. Accepts a full
// URL, a host:port, or a bare ":port" (localhost assumed). Defaults to the
// orchestrator's 127.0.0.1:8000. FLEET_ORCHESTRATOR_ADDR is read through
// envOrFile so a listener moved in the env file is found without re-exporting
// it in the shell.
func resolveOrchestratorURL(flagAddr string) string {
	addr := strings.TrimSpace(flagAddr)
	if addr == "" {
		addr = strings.TrimSpace(envOrFile("FLEET_ORCHESTRATOR_ADDR"))
	}
	if addr == "" {
		addr = "127.0.0.1:8000"
	}
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	return "http://" + addr
}

// mcpAccountEnvFileHelp is the shared --env-file help for the account verbs —
// one string so the three cannot drift from serverEnvFile's real order.
const mcpAccountEnvFileHelp = "server env file (default FLEET_ENV_FILE, /etc/fleet/fleet.env when present, else .env.local)"

// mcpAccountSet writes <VAR>_<UPPER(account)>=<stdin> into the env file, with
// the account name canonicalized (separators folded to underscore). The
// --secret flag carries KEY=- where "-" means "read the value from stdin".
func mcpAccountSet(argv []string) int {
	fs := flag.NewFlagSet("mcp account set", flag.ContinueOnError)
	envFile := fs.String("env-file", "", mcpAccountEnvFileHelp)
	secret := fs.String("secret", "", "KEY=- (value read from stdin) or KEY=value")
	pos, flagArgs := splitTwoPositional(argv)
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	if len(pos) < 2 {
		return errf(1, "usage: fleet mcp account set <server> <account> --secret KEY=-")
	}
	server, account := pos[0], pos[1]
	if strings.TrimSpace(*secret) == "" {
		return errf(1, "--secret KEY=- is required")
	}
	eq := strings.IndexByte(*secret, '=')
	if eq <= 0 {
		return errf(1, "--secret must be KEY=- or KEY=value")
	}
	key := strings.TrimSpace((*secret)[:eq])
	val := (*secret)[eq+1:]
	if val == "-" {
		v, err := readStdinValue()
		if err != nil {
			return errf(5, "%v", err)
		}
		val = v
	}
	if val == "" {
		return errf(1, "empty secret value")
	}
	suffixed := key + "_" + strings.ToUpper(creds.CanonicalAccount(account))
	path := serverEnvFile(*envFile)
	if err := creds.SetEnvKey(path, suffixed, val); err != nil {
		return errf(5, "write %s: %v", path, err)
	}
	// server is recorded only in the message; the key naming carries the seat.
	fmt.Printf("set %s for server %q account %q in %s\n", suffixed, server, account, path)
	// The broker reads connector credentials once at boot (credential env
	// changes deliberately require a restart — see clientconfig.applyBootEnvFile),
	// so say how to apply, the way the config set-* siblings do.
	printEnvApplyHint()
	return 0
}

// mcpAccountList prints the suffixed credential KEYS provisioned for a server
// (NEVER values), derived from the env-file keys. We print the full suffixed key
// names rather than guessing the account label — account names may themselves
// contain underscores (CLIENT_A), so a key name is the unambiguous, leak-free
// view of which seats are provisioned.
func mcpAccountList(argv []string) int {
	fs := flag.NewFlagSet("mcp account list", flag.ContinueOnError)
	envFile := fs.String("env-file", "", mcpAccountEnvFileHelp)
	asJSON := fs.Bool("json", false, "machine-readable output (the seat variable NAMES; never values)")
	server, flagArgs := splitPositional(argv)
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	if strings.TrimSpace(server) == "" {
		return errf(1, "usage: fleet mcp account list <server>")
	}
	path := serverEnvFile(*envFile)
	keys, err := creds.ListEnvKeys(path)
	if err != nil {
		return errf(5, "read %s: %v", path, err)
	}
	seen := map[string]struct{}{}
	var matched []string
	for _, k := range keys {
		if !serverMatchesVar(k, server) {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		matched = append(matched, k)
	}
	sort.Strings(matched)
	if *asJSON {
		if matched == nil {
			matched = []string{}
		}
		return printJSON(matched)
	}
	if len(matched) == 0 {
		fmt.Fprintf(os.Stderr, "(no account seats provisioned for server %q in %s)\n", server, path)
		return 0
	}
	for _, k := range matched {
		fmt.Println(k)
	}
	return 0
}

// mcpAccountDel removes a server account's suffixed keys (<VAR>_<UPPER(account)>)
// from the env file. The key naming does NOT encode the server, so the server
// name is matched against the VAR's underscore-delimited segments (anchored, not
// an arbitrary substring). To avoid silently destroying an unrelated connector's
// credential, it REFUSES when the server matches more than one distinct VAR;
// pass --key <VAR> to target one exactly.
func mcpAccountDel(argv []string) int {
	fs := flag.NewFlagSet("mcp account del", flag.ContinueOnError)
	envFile := fs.String("env-file", "", mcpAccountEnvFileHelp)
	keyVar := fs.String("key", "", "exact base VAR to target (skips server-name matching; use when del reports ambiguity)")
	pos, flagArgs := splitTwoPositional(argv)
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	if len(pos) < 2 {
		return errf(1, "usage: fleet mcp account del [--key VAR] <server> <account>")
	}
	server, account := pos[0], pos[1]
	path := serverEnvFile(*envFile)
	keys, err := creds.ListEnvKeys(path)
	if err != nil {
		return errf(5, "read %s: %v", path, err)
	}
	wantSuffix := "_" + strings.ToUpper(creds.CanonicalAccount(account))

	// Collect candidate keys ending in _<ACCOUNT>, keyed by their base VAR.
	type cand struct{ key, baseVar string }
	var cands []cand
	for _, k := range keys {
		if !strings.HasSuffix(strings.ToUpper(k), wantSuffix) {
			continue
		}
		baseVar := k[:len(k)-len(wantSuffix)]
		if *keyVar != "" {
			if strings.EqualFold(baseVar, *keyVar) {
				cands = append(cands, cand{k, baseVar})
			}
			continue
		}
		if serverMatchesVar(baseVar, server) {
			cands = append(cands, cand{k, baseVar})
		}
	}
	if len(cands) == 0 {
		fmt.Fprintf(os.Stderr, "(no keys matched server %q account %q in %s)\n", server, account, path)
		return 2
	}

	// Refuse ambiguous deletes: matches spanning >1 distinct VAR could destroy an
	// unrelated connector's credential. Operator must disambiguate with --key.
	distinct := map[string]struct{}{}
	for _, c := range cands {
		distinct[strings.ToUpper(c.baseVar)] = struct{}{}
	}
	if len(distinct) > 1 {
		vars := make([]string, 0, len(distinct))
		for v := range distinct {
			vars = append(vars, v)
		}
		sort.Strings(vars)
		return errf(1, "ambiguous: server %q matches %d credential vars (%s) — re-run with --key <VAR> to target one (the key naming does not encode the server)",
			server, len(vars), strings.Join(vars, ", "))
	}

	removed := 0
	for _, c := range cands {
		ok, derr := creds.DeleteEnvKey(path, c.key)
		if derr != nil {
			return errf(5, "delete %s: %v", c.key, derr)
		}
		if ok {
			removed++
		}
	}
	fmt.Printf("removed %s for server %q account %q from %s\n", plural.Count(removed, "key", "keys"), server, account, path)
	printEnvApplyHint()
	return 0
}

// serverMatchesVar reports whether a credential VAR (or a full suffixed key)
// belongs to server, by matching the server name as a CONTIGUOUS run of the
// VAR's underscore-delimited segments rather than an arbitrary substring. This
// stops a short server token from over-matching unrelated connectors (server
// "io" no longer matches RATIO_TOKEN, only e.g. FAST_IO_API_KEY).
func serverMatchesVar(varOrKey, server string) bool {
	s := strings.ToUpper(strings.NewReplacer("-", "_", " ", "_").Replace(strings.TrimSpace(server)))
	if s == "" {
		return false
	}
	want := strings.Split(s, "_")
	have := strings.Split(strings.ToUpper(varOrKey), "_")
	for i := 0; i+len(want) <= len(have); i++ {
		match := true
		for j := range want {
			if have[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
