package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// Security model (read this before editing):
//
// In production, every bash invocation is dispatched to a per-turn
// rootless Podman container via the [sandbox] package. The container
// is --read-only / dropped caps; the workspace bind is the only writable
// surface. Network egress is per-turn: lockdown chats run with
// --network=none (egress structurally impossible), non-lockdown chats
// keep the rootless slirp4netns default so curl + pip install work.
//
// For tests and dev environments without Podman, the same code path
// runs through a host-mode sandbox that exec()s bash directly; that
// preserves legacy behavior and inherits the chat-server systemd
// profile (ProtectSystem=strict, ProtectHome=true, dropped caps,
// User=chat) — see deploy/chat-server.service.
//
// The application-level denylist below is THIRD-LAYER defense (clean
// error messages, audit-log signal on intent). It is not the primary
// control. Don't let it drift to primary control.
//
// What we block at this layer:
//  1. Privilege-escalation and host-management commands. Even though
//     the `chat` user can't use them, blocking them surfaces intent in
//     the audit log and prevents noisy failures.
//  2. Lateral-movement tools (ssh/scp/nc/telnet).
//  3. Reads/writes of well-known secret paths (~/.ssh, ~/.aws, .env,
//     etc.) — systemd already blocks most of this via ProtectHome, but
//     the workspace is writable, and nothing stops the agent from
//     leaking secrets it happens to read from env vars into a file.
//  4. Catastrophically destructive patterns (rm -rf /, fork bombs).
//  5. Shell obfuscation that would bypass (1)–(4).
var bannedCommands = []string{
	// Lateral movement
	"nc", "ncat", "scp", "ssh", "sftp", "telnet",
	// Privilege escalation / identity
	"sudo", "su", "doas", "pkexec",
	// User / auth management
	"passwd", "chpasswd", "useradd", "userdel", "usermod",
	"groupadd", "groupdel", "groupmod", "visudo",
	// Host / kernel management
	"mount", "umount", "mkfs", "mkswap", "swapon", "swapoff",
	"fdisk", "parted", "dd",
	"shutdown", "reboot", "halt", "poweroff", "kexec",
	"insmod", "rmmod", "modprobe",
	// Networking / firewall reconfiguration
	"iptables", "ip6tables", "nft", "ufw", "firewall-cmd",
	// Scheduling persistence
	"crontab", "at", "batch",
	// Service management (systemd already blocks via caps, but intent signal)
	"systemctl", "service", "journalctl", "loginctl",
}

// sensitivePathFragments are substrings in a bash command that indicate
// the agent is trying to touch secrets/config it has no legitimate
// reason to read or write. Matching is substring-based (case-sensitive
// on purpose for paths), applied after quote stripping. Defense in
// depth — systemd ProtectHome already hides most of these.
var sensitivePathFragments = []string{
	"/etc/shadow",
	"/etc/gshadow",
	"/etc/sudoers",
	"/root/.ssh",
	"/root/.aws",
	"/root/.gnupg",
	"/root/.claude", // this agent's own config/memory
	"/root/.config/gcloud",
	"~/.ssh",
	"~/.aws",
	"~/.gnupg",
	"~/.config/gcloud",
	".env.local",
	".env.production",
	// fleet's own service environment: every connector credential the host
	// holds, in one file. The systemd unit reads it; nothing in a sandbox
	// should ever name it.
	"/etc/fleet/",
	"fleet.env",
	"id_rsa",
	"id_ed25519",
	"id_ecdsa",
	"credentials.json",
}

// sensitivePathPatterns are the secret-path shapes a plain substring cannot
// express without over-matching, applied to the same quote-stripped command as
// sensitivePathFragments:
//
//   - /proc/<pid>/environ (self, a number, thread-self) is the live environment
//     of a process — in a sandbox that shares one, the host's connector
//     credentials. A bare "/environ" fragment would also catch
//     "src/environment/", so the pid component is spelled out.
//   - a bare ".env" as a whole path component: preceded by the start, a space,
//     a "/" or an "=" and followed by the end or a shell delimiter. The
//     component check is what keeps ".env.example", ".envrc" and
//     ".environment" allowed while "cat .env", "source ./.env" and
//     "cat /srv/app/.env" are blocked — the description has promised ".env
//     files" are blocked since the tool shipped, and only the .local /
//     .production suffixes were actually in the list.
var sensitivePathPatterns = []*regexp.Regexp{
	regexp.MustCompile(`/proc/(?:self|thread-self|\d+)/environ`),
	regexp.MustCompile(`(?:^|[\s/=])\.env(?:$|[\s;|&<>)])`),
}

// destructivePatterns are literal substrings that match commands so
// dangerous they're always a bug. We match after normalization (quote
// + backslash stripping, lowercase).
var destructivePatterns = []string{
	"rm -rf /",
	"rm -rf /*",
	"rm -rf ~",
	"rm -rf /root",
	"rm -rf /home",
	"rm -rf /opt",
	"rm -rf /etc",
	"rm -rf /var",
	"rm -rf /usr",
	":(){:|:&};:", // classic fork bomb (post-normalize)
	"chmod -r 777 /",
	"chown -r",
}

// Blocked argument patterns (command + args to block)
type blockedPattern struct {
	command string
	args    []string
}

var blockedPatterns = []blockedPattern{
	// git push --force to shared remotes — agent should use --force-with-lease
	// and only after explicit user approval. Blocking here means the approval
	// gate (E) is the only path.
	{command: "git", args: []string{"push", "--force"}},
	{command: "git", args: []string{"push", "-f"}},
}

// BashParams are the typed parameters for the bash tool.
type BashParams struct {
	Command        string `json:"command" description:"The bash command to execute. Can include pipes, redirects, and command chaining (&&, ||, ;)."`
	WorkingDir     string `json:"working_dir,omitempty" description:"The working directory to execute the command in. Defaults to current directory."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" description:"Maximum time in seconds to wait for command completion. Defaults to 300 (5 minutes)."`
}

// NewBashTool creates a fantasy.AgentTool bound to a per-turn sandbox.
// The caller MUST pass a non-nil sandbox from the per-turn pool;
// production turns flow through agent/session.go which Take()s a
// container before constructing the tool. A nil sandbox here is a
// programmer error and surfaces as a tool-call failure at runtime.
func NewBashTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	description := `Executes bash commands inside the per-turn sandbox container. Use for local git, file operations, document conversion (pandoc), image manipulation (ImageMagick), shell pipelines, and one-liners.

CLI TOOLS available inside the sandbox:
- Shell + coreutils: bash, ls, cat, cp, mv, rm, mkdir, head, tail, wc, sort, uniq, tr, cut, tee, xargs.
- Search/parse: grep, ripgrep (` + "`rg`" + `), sed, awk, find, jq, less.
- Version control: git (local only — see NETWORK).
- Documents: pandoc (markdown ↔ html ↔ docx ↔ pdf etc.).
- Images: ImageMagick (` + "`convert`" + `, ` + "`identify`" + `, ` + "`montage`" + `, ` + "`mogrify`" + `).
- Python: ` + "`python3`" + ` for one-liners (full data stack pre-imported via the run_python tool — prefer that for non-trivial work).

STATE — each bash call is INDEPENDENT: cwd, env vars, and shell variables do NOT carry across calls. Chain multi-step work with ` + "`&&`" + ` or ` + "`;`" + ` in a single command. Files written in a previous call ARE still on disk in your workspace; only in-memory shell state is reset.

FILESYSTEM — your cwd is a private per-conversation scratch directory inside the sandbox. Bare writes (` + "`touch foo`" + `, ` + "`echo > file`" + `) land in THIS chat's scratch and are invisible to other chats. The same workspace is visible to run_python and to the file tools, so you can write a CSV in bash and read it from Python in the next call. Supporting docs — protocols/, personas/, system_prompts/, skills/ — are exposed as symlinks inside your scratch so relative reads still work (e.g. read skills/<name>/SKILL.md and run a bundled skill script).

NETWORK — outbound HTTP works in normal chats: ` + "`curl`" + `, ` + "`wget`" + `, ` + "`git clone`" + `, and ` + "`pip install`" + ` reach the public internet via rootless slirp4netns. Lockdown chats run with the network namespace sealed (no DNS, no routes); those calls will fail there. The webfetch MCP also works in both modes and stages downloads into your workspace, so prefer it when you need a one-off file and aren't sure which mode you're in.

SECURITY:
- Privilege escalation (sudo/su/doas), host management (mount/systemctl/iptables/reboot), and lateral-movement tools (ssh/scp/nc/telnet) are blocked.
- Reads/writes of secret paths (~/.ssh, ~/.aws, .env files, id_rsa, etc.) are blocked.
- Catastrophic patterns (rm -rf /, fork bombs, git push --force) are blocked.
- Shell obfuscation (eval, $(...), backticks, complex ${...}) is blocked.
- Every invocation is audit-logged.

For long-running commands (servers, watch tasks), set timeout_seconds.`

	return fantasy.NewAgentTool("bash", description,
		func(ctx context.Context, params BashParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			result, err := runBashWithSandbox(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(result), nil
		})
}

// RunBashForApproval executes a bash invocation that was previously
// staged in the approvals table. Exposed for the httpapi approval
// handler — same safety checks and audit logging apply as the agent-side
// path.
//
// The caller (httpapi/approval_execute.go) MUST Take() a sandbox from the
// manager's warm pool and pass it here, then Close it after the call.
// nil is a programmer error and returns an error rather than silently
// running on the host.
//
// conversationID is the conversation that staged the call. It is a parameter,
// not left to ctx, because the approval runs outside the turn that set it: a
// call staged with no working_dir must run in that conversation's workspace,
// as the turn's own call would have (resolveBashWorkingDir), never in the
// server process's working directory, which is outside the conversation and
// need not exist inside a container sandbox. An empty id is refused for the
// same reason.
func RunBashForApproval(ctx context.Context, sb *sandbox.Sandbox, conversationID string, params BashParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("bash approval requires a sandbox; pool.Take returned nil or was bypassed")
	}
	if conversationID == "" {
		return "", errors.New("bash approval requires the conversation that staged it")
	}
	return runBashWithSandbox(WithConversationID(ctx, conversationID), sb, params)
}

// extractCommands extracts all potential command names from a bash command string.
// This handles pipes, command chaining, subshells, and command substitution.
func extractCommands(command string) []string {
	var commands []string

	// Normalize: remove quotes content to avoid false negatives from quoted commands
	// but track if banned commands appear even in quotes (defense in depth)
	normalized := command

	// Split on command separators: |, &&, ||, ;, newline
	// Also handle $(...) and `...` command substitution
	separators := []string{"|", "&&", "||", ";", "\n", "$(", "`", "(", ")"}

	// Replace separators with spaces for splitting
	for _, sep := range separators {
		normalized = strings.ReplaceAll(normalized, sep, " ")
	}

	// Split into tokens
	tokens := strings.Fields(normalized)

	// Track if next token could be a command (after separator or at start)
	isCommandPosition := true

	for _, token := range tokens {
		// Skip common bash operators and redirects
		if token == "<" || token == ">" || token == ">>" || token == "2>" ||
			token == "2>>" || token == "&>" || token == "<<<" || token == "<<" ||
			token == "<&" || token == ">&" {
			isCommandPosition = false
			continue
		}

		// Skip if it looks like a flag
		if strings.HasPrefix(token, "-") && len(token) > 1 {
			isCommandPosition = false
			continue
		}

		// Skip if it looks like a variable assignment (VAR=value)
		if strings.Contains(token, "=") && !strings.HasPrefix(token, "=") {
			// Check if this is env VAR=value cmd pattern
			isCommandPosition = true
			continue
		}

		// Skip redirection targets (numbers followed by nothing)
		if len(token) == 1 && token >= "0" && token <= "9" {
			continue
		}

		if isCommandPosition {
			// Extract base command name (remove path)
			baseCmd := token
			if strings.Contains(baseCmd, "/") {
				parts := strings.Split(baseCmd, "/")
				baseCmd = parts[len(parts)-1]
			}

			// Remove any trailing/leading quotes
			baseCmd = strings.Trim(baseCmd, `"'`)

			if baseCmd != "" {
				commands = append(commands, baseCmd)
			}
		}

		isCommandPosition = false
	}

	return commands
}

// normalizeCommand applies normalizations to detect obfuscation attempts
func normalizeCommand(cmd string) string {
	// Convert to lowercase for case-insensitive matching
	normalized := strings.ToLower(cmd)

	// Remove common obfuscation characters that bash ignores
	// Note: This is defense in depth - bash would execute these
	normalized = strings.ReplaceAll(normalized, `\`, "")
	normalized = strings.ReplaceAll(normalized, `"`, "")
	normalized = strings.ReplaceAll(normalized, `'`, "")

	return normalized
}

// normalizeWhitespace collapses runs of ASCII whitespace into single
// spaces. Used by the destructive-pattern matcher so `rm  -rf   /` and
// `rm\t-rf\n/` both match the literal `rm -rf /`.
func normalizeWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

// containsExecCommand checks if the command contains 'exec' as a standalone command
// (not as a flag like -exec used by find, go test, etc.)
func containsExecCommand(cmdLower string) bool {
	// Check for 'exec' at the start of the command
	if strings.HasPrefix(cmdLower, "exec ") || strings.HasPrefix(cmdLower, "exec\t") {
		return true
	}

	// Check for 'exec' after command separators (|, &&, ||, ;)
	// These patterns indicate exec is being used as a command, not a flag
	dangerousPatterns := []string{
		"; exec ", "; exec\t",
		"| exec ", "| exec\t",
		"&& exec ", "&& exec\t",
		"|| exec ", "|| exec\t",
	}

	for _, pattern := range dangerousPatterns {
		if strings.Contains(cmdLower, pattern) {
			return true
		}
	}

	return false
}

// checkCommandSafety validates that the command doesn't contain blocked patterns
func checkCommandSafety(command string) error {
	// First, check for obvious obfuscation attempts in the raw command
	// These patterns are almost always malicious
	obfuscationPatterns := []string{
		`$'`,       // ANSI-C quoting
		`\x`,       // Hex escapes
		`\u`,       // Unicode escapes
		"${",       // Variable expansion that could hide commands
		"`",        // Backtick command substitution
		"$(",       // Command substitution
		"eval ",    // Eval is dangerous
		"eval\t",   // Eval with tab
		"source ",  // Source can run scripts
		"source\t", // Source with tab
		". /",      // Dot-sourcing absolute path
	}

	cmdLower := strings.ToLower(command)
	for _, pattern := range obfuscationPatterns {
		if strings.Contains(cmdLower, pattern) {
			// Allow ordinary parameter expansion; block only INDIRECT expansion.
			//
			// This used to also reject any command containing ":-", ":+", ":?",
			// "##" or "%%" — and note the test was against the WHOLE command, not
			// the inside of the ${...}, so one unrelated ":-" anywhere poisoned
			// every expansion in the line. `echo "${CUTLASS_INPUT_DIR:-not set}"`
			// was refused in production; that is the single most common bash idiom
			// there is, and the one every `set -u` script needs.
			//
			// It bought no safety. ${VAR:-default}, ${VAR:+alt}, ${VAR##pfx} and
			// ${VAR%%sfx} only substitute and trim text — they cannot execute
			// anything. The execution vectors people reach for INSIDE an expansion
			// are command substitution and backticks, and those are matched
			// independently by the `$(` and "`" patterns in this same loop: `${`
			// falls through with `continue`, so the loop keeps scanning and still
			// catches ${VAR:-$(id)}. (Pattern substitution, ${VAR/a/b}, was never
			// on the list at all — more evidence the set was arbitrary rather than
			// a threat model.)
			//
			// ${!VAR} stays blocked: indirect expansion resolves a variable whose
			// NAME comes from another variable, which is genuine name-level
			// indirection and the one form here that obscures what is being read.
			if pattern == "${" {
				if strings.Contains(command, "${!") {
					return fmt.Errorf("indirect variable expansion ${!...} is blocked for security reasons")
				}
				continue
			}
			return fmt.Errorf("potentially dangerous shell construct '%s' is blocked", pattern)
		}
	}

	// Check for dangerous 'exec' usage (but allow -exec flags used by find, go test, etc.)
	// We block 'exec' only when it appears as a standalone command (start of line or after separator)
	if containsExecCommand(cmdLower) {
		return fmt.Errorf("potentially dangerous shell construct 'exec' is blocked")
	}

	// Sensitive-path fragments: any bash command that mentions one of
	// these secret/config paths is rejected. Matching is case-sensitive
	// (paths on Linux are case-sensitive), with quotes stripped so
	// `cat "~/.ssh/id_rsa"` is caught.
	unquoted := strings.ReplaceAll(strings.ReplaceAll(command, `"`, ""), `'`, "")
	for _, frag := range sensitivePathFragments {
		if strings.Contains(unquoted, frag) {
			return fmt.Errorf("access to sensitive path %q is blocked", frag)
		}
	}
	for _, re := range sensitivePathPatterns {
		if m := re.FindString(unquoted); m != "" {
			return fmt.Errorf("access to sensitive path %q is blocked", strings.TrimSpace(m))
		}
	}

	// Destructive patterns: match against a normalized form
	// (lowercase, whitespace collapsed, quotes stripped) so
	// `  RM -rf  /  ` is caught the same as `rm -rf /`.
	normalized := normalizeWhitespace(strings.ToLower(unquoted))
	for _, pat := range destructivePatterns {
		if strings.Contains(normalized, pat) {
			return fmt.Errorf("catastrophically destructive pattern %q is blocked", pat)
		}
	}

	// Extract all commands from the input
	commands := extractCommands(command)

	// Check each extracted command against the blocklist
	for _, cmd := range commands {
		normalizedCmd := normalizeCommand(cmd)

		// Check against banned commands (case-insensitive)
		for _, banned := range bannedCommands {
			if normalizedCmd == strings.ToLower(banned) {
				return fmt.Errorf("command '%s' is blocked for security reasons", banned)
			}
		}
	}

	// Check for blocked argument patterns (more strict matching)
	for _, pattern := range blockedPatterns {
		patternLower := strings.ToLower(pattern.command)

		// Check if the command appears in the input
		for _, cmd := range commands {
			if normalizeCommand(cmd) == patternLower {
				// Found the command, now check for blocked argument patterns
				allArgsPresent := true
				for _, arg := range pattern.args {
					argLower := strings.ToLower(arg)
					if !strings.Contains(cmdLower, argLower) {
						allArgsPresent = false
						break
					}
				}
				if allArgsPresent {
					return fmt.Errorf("command pattern '%s %s' is blocked for security reasons",
						pattern.command, strings.Join(pattern.args, " "))
				}
			}
		}
	}

	return nil
}

// bashResult is the structured JSON response returned by the bash tool.
type bashResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	Command         string `json:"command"`
	WorkingDir      string `json:"working_directory"`
	ExecutionTimeMs int64  `json:"execution_time_ms"`
	Error           string `json:"error,omitempty"`
}

// auditBashInvocation appends one JSON line describing a bash invocation
// to an audit log and returns a non-nil error when the write could not be
// completed. fleet treats the bash audit trail as a core governance
// guarantee, so a dropped write must reach the turn (see the call sites,
// which fold the failure into the tool result) rather than being silenced
// after the first occurrence. We still emit a once-per-process log line as
// a server-side breadcrumb, but the returned error is the per-turn signal.
// Log dir resolution: $FLEET_AUDIT_DIR, else
// $FLEET_DATA_DIR/audit, else ./data/audit.
func auditBashInvocation(ctx context.Context, command, workingDir string, exitCode int, elapsedMs int64, blockedReason string) error {
	dir := AuditDir()
	if err := os.MkdirAll(dir, 0o750); err != nil { // audit dir built from operator-set env or default
		auditWarnOnce(ctx, "mkdir audit dir failed: "+err.Error())
		return fmt.Errorf("create audit dir: %w", err)
	}
	path := filepath.Join(dir, "bash.log")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640) //nolint:gosec // audit log readable by the chat group
	if err != nil {
		auditWarnOnce(ctx, "open audit log failed: "+err.Error())
		return fmt.Errorf("open audit log: %w", err)
	}
	defer f.Close()

	entry := map[string]any{
		"ts":         time.Now().UTC().Format(time.RFC3339Nano),
		"command":    command,
		"cwd":        workingDir,
		"exit_code":  exitCode,
		"elapsed_ms": elapsedMs,
	}
	if blockedReason != "" {
		entry["blocked"] = blockedReason
	}
	line, err := json.Marshal(entry)
	if err != nil {
		auditWarnOnce(ctx, "marshal audit entry failed: "+err.Error())
		return fmt.Errorf("marshal audit entry: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		auditWarnOnce(ctx, "write audit log failed: "+err.Error())
		return fmt.Errorf("write audit log: %w", err)
	}
	return nil
}

// auditWarnedAbout is touched from concurrent bash invocations across
// turns; an unsynchronized map write here is a process-fatal crash, so
// use sync.Map.
var auditWarnedAbout sync.Map

func auditWarnOnce(ctx context.Context, msg string) {
	if _, loaded := auditWarnedAbout.LoadOrStore(msg, true); loaded {
		return
	}
	logging.From(ctx).Info("bash audit", "detail", msg) // msg comes from our own audit code, not user input
}

// runBashWithSandbox is the production dispatch path. The caller MUST
// pass a non-nil per-turn sandbox handed out by the pool — there is no
// host-mode fallback in production, because letting agent-emitted code
// execute as the chat-server process is the whole risk we're guarding
// against. A nil sandbox returns an error rather than silently running
// on the host.
func runBashWithSandbox(ctx context.Context, sb *sandbox.Sandbox, params BashParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("bash requires a sandbox; pool.Take returned nil or was bypassed")
	}

	command := params.Command
	if command == "" {
		return "", fmt.Errorf("command is required")
	}

	workingDir, err := resolveBashWorkingDir(ctx, params.WorkingDir)
	if err != nil {
		return "", err
	}

	if err := checkCommandSafety(command); err != nil {
		// A blocked command is still an auditable event. If the audit write also
		// fails, surface it on the returned error so the dropped trail is visible
		// for THIS turn rather than only as a once-per-process log line.
		if auditErr := auditBashInvocation(ctx, command, workingDir, -1, 0, err.Error()); auditErr != nil {
			return "", fmt.Errorf("%w (audit_failed: %w)", err, auditErr)
		}
		return "", err
	}

	timeoutSeconds := params.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = 900
	}

	start := time.Now()
	out, runErr := sb.RunBash(ctx, sandbox.BashRequest{
		Command:    command,
		WorkingDir: workingDir,
		Timeout:    time.Duration(timeoutSeconds) * time.Second,
	})
	elapsed := time.Since(start)

	result := bashResult{
		Command:         command,
		WorkingDir:      workingDir,
		ExecutionTimeMs: elapsed.Milliseconds(),
		Stdout:          string(out.Stdout),
		Stderr:          string(out.Stderr),
		ExitCode:        out.ExitCode,
	}
	switch {
	case out.TimedOut, out.Cancelled:
		result.Error = bashCancellationMessage(out, timeoutSeconds)
	case runErr != nil:
		result.Error = runErr.Error()
		// If the sandbox itself failed to start the process (binary
		// missing, container dead), surface a -1 exit so callers can
		// distinguish "command failed" from "command never ran".
		if result.ExitCode == 0 {
			result.ExitCode = -1
		}
	case result.ExitCode != 0:
		// Non-zero exit but the process ran. Match the legacy shape —
		// the original implementation captured exec.ExitError.Error()
		// here, which is "exit status N".
		result.Error = fmt.Sprintf("exit status %d", result.ExitCode)
	}

	// Surface the in-memory output cap (sandbox.BashOutputCaptureCap):
	// bytes beyond the cap were discarded before they could OOM the
	// process. Folded in from cutlass's direct-exec bash path.
	if out.StdoutDiscarded > 0 || out.StderrDiscarded > 0 {
		capNote := fmt.Sprintf(
			"output exceeded the %d MB capture cap (stdout dropped %d bytes, stderr dropped %d bytes); re-run with filtered/paginated output",
			sandbox.BashOutputCaptureCap/(1024*1024), out.StdoutDiscarded, out.StderrDiscarded)
		if result.Error != "" {
			result.Error += " | " + capNote
		} else {
			result.Error = capNote
		}
	}

	// Audit is a core governance guarantee, so a dropped write flags the turn.
	// Keep it non-fatal (the command already ran), but fold the failure into the
	// result's Error — the same channel as the capNote above — so the model and
	// the operator see that this invocation's audit row is missing, instead of it
	// being silently dropped after the first per-process warning.
	if auditErr := auditBashInvocation(ctx, command, workingDir, result.ExitCode, result.ExecutionTimeMs, ""); auditErr != nil {
		auditNote := "audit_failed: " + auditErr.Error()
		if result.Error != "" {
			result.Error += " | " + auditNote
		} else {
			result.Error = auditNote
		}
	}

	jsonBytes, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		// JSON marshal of a plain struct should never fail; fall back to a
		// best-effort plain-text rendering rather than poisoning the turn.
		//nolint:nilerr // intentional: marshal of a plain struct should never fail; fall back to a best-effort text rendering rather than erroring the turn.
		return fmt.Sprintf("Exit Code: %d\nStdout: %s\nStderr: %s\nError: %v",
			result.ExitCode, result.Stdout, result.Stderr, result.Error), nil
	}
	return string(jsonBytes), nil
}

// bashCancellationMessage is the model-visible cancellation contract (#796).
// Keep the reset notice independent from CleanupConfirmed: a production
// container is deliberately retired even after SIGKILL was confirmed, while
// the test-only host backend can confirm its best-effort group kill without a
// container or persistent kernel to replace.
func bashCancellationMessage(out sandbox.BashResult, timeoutSeconds int) string {
	msg := "command cancelled before it finished"
	if out.TimedOut {
		msg = "command timed out after " + plural.Count(timeoutSeconds, "second", "seconds")
	}
	if out.CleanupConfirmed {
		msg += "; the command and its child processes were killed"
	} else {
		msg += "; the command could not be confirmed killed"
	}
	if out.SandboxRetired {
		msg += "; this sandbox is being retired (persistent kernel/container state will be reset)"
	}
	return msg
}

// resolveBashWorkingDir decides what cwd to run a bash command in.
// Existing logic, lifted out of runBash for clarity.
func resolveBashWorkingDir(ctx context.Context, requested string) (string, error) {
	if requested != "" {
		return requested, nil
	}
	// A per-run forced working dir (git worktree isolation, #180) takes
	// precedence over the per-conversation workspace and the process cwd, so a
	// scheduled run's bash calls land in its worktree. Absent for non-worktree
	// runs, so behavior there is unchanged. An explicit per-call working_dir
	// (handled above) still wins — the agent can always cd elsewhere.
	if forced := ForcedWorkingDirFromContext(ctx); forced != "" {
		return forced, nil
	}
	if convID := ConversationIDFromContext(ctx); convID != "" {
		dir, err := EnsureWorkspaceDir(convID)
		if errors.Is(err, ErrWorkspaceDirLink) {
			// The conversation directory is a symbolic link: never run in it,
			// and never fall back to another directory as if nothing happened.
			return "", fmt.Errorf("conversation workspace unavailable: %w", err)
		}
		if err != nil {
			wd, wdErr := os.Getwd()
			if wdErr != nil {
				return "", fmt.Errorf("error getting current directory: %w", wdErr)
			}
			logging.From(ctx).Warn("workspace ensure failed; using cwd", "conv_id", convID, "err", err, "cwd", wd)
			return wd, nil
		}
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			return abs, nil
		}
		return dir, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("error getting current directory: %w", err)
	}
	return wd, nil
}

// AuditDir resolves the bash audit log directory: $FLEET_AUDIT_DIR, else
// <$FLEET_DATA_DIR>/audit, else ./data/audit. Exported so the configuration
// registry's inherited default for FLEET_AUDIT_DIR is checked against it.
func AuditDir() string {
	dir := fleetEnv("AUDIT_DIR")
	if dir == "" {
		dataDir := fleetEnv("DATA_DIR")
		if dataDir == "" {
			dataDir = "./data"
		}
		dir = filepath.Join(dataDir, "audit")
	}
	return dir
}
