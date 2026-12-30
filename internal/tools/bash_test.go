package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

func parseBashResult(t *testing.T, raw string) bashResult {
	t.Helper()
	var result bashResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("bash output is not valid JSON: %v\nraw: %s", err, raw[:min(len(raw), 500)])
	}
	return result
}

func TestBashTool(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "echo 'Hello from bash'",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if !strings.Contains(result.Stdout, "Hello from bash") {
		t.Errorf("Expected stdout to contain 'Hello from bash', got %q", result.Stdout)
	}

	if result.ExitCode != 0 {
		t.Errorf("Expected exit code 0, got %d", result.ExitCode)
	}

	if result.ExecutionTimeMs < 0 {
		t.Errorf("Expected non-negative execution time, got %d", result.ExecutionTimeMs)
	}

	if result.WorkingDir == "" {
		t.Error("Expected non-empty working directory")
	}
}

// unwritableAuditDir returns a path that os.MkdirAll cannot create: a
// subdirectory UNDER a regular file, which fails with ENOTDIR. Used to force
// auditBashInvocation's write to fail deterministically.
func unwritableAuditDir(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	return filepath.Join(blocker, "audit") // MkdirAll under a file → ENOTDIR
}

// TestAuditBashInvocation_ReportsWriteFailure pins that the audit writer now
// RETURNS its failure (issue #33) instead of silently dropping it, and that the
// happy path stays nil + actually writes the line.
func TestAuditBashInvocation_ReportsWriteFailure(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", unwritableAuditDir(t))
	if err := auditBashInvocation(context.Background(), "echo hi", "/tmp", 0, 1, ""); err == nil {
		t.Fatal("auditBashInvocation returned nil on an uncreatable audit dir; want an error")
	}

	good := t.TempDir()
	t.Setenv("FLEET_AUDIT_DIR", good)
	if err := auditBashInvocation(context.Background(), "echo hi", "/tmp", 0, 1, ""); err != nil {
		t.Fatalf("auditBashInvocation on a writable dir = %v; want nil", err)
	}
	if _, err := os.Stat(filepath.Join(good, "bash.log")); err != nil {
		t.Fatalf("expected bash.log written: %v", err)
	}
}

// TestRunBash_SurfacesAuditFailureInResult: a successful command whose audit
// write fails flags the turn — result.Error carries an audit_failed note rather
// than the failure being silent (issue #33 acceptance).
func TestRunBash_SurfacesAuditFailureInResult(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", unwritableAuditDir(t))
	raw, err := runBash(context.Background(), BashParams{Command: "echo audit-probe"})
	if err != nil {
		t.Fatalf("runBash returned a hard error: %v", err)
	}
	result := parseBashResult(t, raw)
	if result.ExitCode != 0 || !strings.Contains(result.Stdout, "audit-probe") {
		t.Fatalf("command should still run: exit=%d stdout=%q", result.ExitCode, result.Stdout)
	}
	if !strings.Contains(result.Error, "audit_failed") {
		t.Fatalf("result.Error %q should flag audit_failed when the audit write fails", result.Error)
	}
}

// TestRunBash_BlockedCommandSurfacesAuditFailure: even a hard-blocked command is
// an auditable event; when its audit write fails too, the returned error names
// both the block reason and the audit failure (issue #33).
func TestRunBash_BlockedCommandSurfacesAuditFailure(t *testing.T) {
	t.Setenv("FLEET_AUDIT_DIR", unwritableAuditDir(t))
	_, err := runBash(context.Background(), BashParams{Command: "eval ls"})
	if err == nil {
		t.Fatal("expected a hard error for a blocked command")
	}
	if !strings.Contains(err.Error(), "audit_failed") {
		t.Fatalf("blocked-command error %q should also surface audit_failed", err.Error())
	}
}

func TestBashToolStdoutStderrSeparation(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "echo stdout_msg; echo stderr_msg >&2",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if !strings.Contains(result.Stdout, "stdout_msg") {
		t.Errorf("Expected stdout to contain 'stdout_msg', got %q", result.Stdout)
	}

	if !strings.Contains(result.Stderr, "stderr_msg") {
		t.Errorf("Expected stderr to contain 'stderr_msg', got %q", result.Stderr)
	}

	// Verify stdout does NOT contain stderr
	if strings.Contains(result.Stdout, "stderr_msg") {
		t.Error("stdout should not contain stderr content")
	}
}

func TestBashToolWithWorkingDir(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command:    "pwd",
		WorkingDir: "/tmp",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if !strings.Contains(result.Stdout, "/tmp") {
		t.Errorf("Expected stdout to contain '/tmp', got %q", result.Stdout)
	}

	if result.WorkingDir != "/tmp" {
		t.Errorf("Expected working_directory to be '/tmp', got %q", result.WorkingDir)
	}
}

// A command its time limit cut off may have done part of its work; one that
// ended by itself, with any exit code, has said what it did.
func TestRunBashForApprovalSaysWhenCutOff(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())
	for command, want := range map[string]bool{"exit 3": false, "true": false, "sleep 30": true} {
		_, cutOff, err := RunBashForApproval(context.Background(), sandbox.NewHost(nil), "conv-a", BashParams{Command: command, TimeoutSeconds: 1})
		if err != nil || cutOff != want {
			t.Errorf("%q: cut off = %v, %v; want %v", command, cutOff, err, want)
		}
	}
}

// An approved call runs outside the turn that staged it, so it must be told
// its conversation: one staged with no working_dir runs in that conversation's
// workspace, and one with no conversation is refused before anything runs
// rather than falling back to the server process's working directory.
func TestRunBashForApprovalRunsInStagingConversation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLEET_WORKSPACE_ROOT", root)
	t.Setenv("FLEET_AUDIT_DIR", t.TempDir())

	raw, _, err := RunBashForApproval(context.Background(), sandbox.NewHost(nil), "conv-a", BashParams{Command: "pwd"})
	if err != nil {
		t.Fatalf("RunBashForApproval: %v", err)
	}
	want, err := filepath.Abs(filepath.Join(root, "conv-a"))
	if err != nil {
		t.Fatal(err)
	}
	if result := parseBashResult(t, raw); result.WorkingDir != want || result.Stdout != want+"\n" {
		t.Fatalf("ran in %q (stdout %q), want the conversation workspace %q", result.WorkingDir, result.Stdout, want)
	}

	marker := filepath.Join(t.TempDir(), "ran")
	if _, _, err := RunBashForApproval(context.Background(), sandbox.NewHost(nil), "", BashParams{Command: "touch " + marker}); err == nil {
		t.Fatal("an approval with no conversation ran; want it refused")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the refused approval's command ran anyway (stat: %v)", err)
	}
}

func TestBashToolWithPipes(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "echo 'line1\nline2\nline3' | grep line2",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if !strings.Contains(result.Stdout, "line2") {
		t.Errorf("Expected stdout to contain 'line2', got %q", result.Stdout)
	}
}

func TestBashToolError(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "nonexistentcommand",
	})

	if err != nil {
		t.Fatalf("Expected no error (errors are in output), got %v", err)
	}

	result := parseBashResult(t, raw)

	if result.ExitCode == 0 {
		t.Error("Expected non-zero exit code for missing command")
	}

	if result.Error == "" {
		t.Error("Expected non-empty error field")
	}

	// Stderr should contain the "not found" message
	if !strings.Contains(result.Stderr, "not found") {
		t.Errorf("Expected stderr to contain 'not found', got %q", result.Stderr)
	}
}

func TestBashToolTimeout(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command:        "sleep 60",
		TimeoutSeconds: 1,
	})

	if err != nil {
		t.Fatalf("Expected no error (timeout is in output), got %v", err)
	}

	result := parseBashResult(t, raw)

	if !strings.Contains(result.Error, "timed out") {
		t.Errorf("Expected error to mention timeout, got %q", result.Error)
	}
}

func TestBashToolLargeOutput(t *testing.T) {
	// Tool-local execution retains the governed response. The universal
	// model-output boundary is solely responsible for staging and truncation,
	// after governance has run.
	raw, err := runBash(context.Background(), BashParams{
		Command: "python3 -c \"print('x' * 50000)\"",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if result.ExitCode != 0 {
		t.Errorf("Expected exit code 0, got %d", result.ExitCode)
	}

	if len(result.Stdout) < 50000 {
		t.Fatalf("tool-local output was unexpectedly truncated: got %d bytes", len(result.Stdout))
	}
}

func TestBashToolExecutionTimeTracking(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "sleep 0.1",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if result.ExecutionTimeMs < 50 {
		t.Errorf("Expected execution time >= 50ms for sleep 0.1, got %d ms", result.ExecutionTimeMs)
	}
}

func TestBashToolJSONParseable(t *testing.T) {
	// Verify that all bash results are valid JSON that can be parsed
	// by the agent's ParseToolResult (which looks for stdout/stderr/vars fields)
	raw, err := runBash(context.Background(), BashParams{
		Command: "echo hello",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("bash output should be valid JSON, got: %v", err)
	}

	// Verify critical fields exist
	requiredFields := []string{"exit_code", "stdout", "stderr", "command", "working_directory", "execution_time_ms"}
	for _, field := range requiredFields {
		if _, ok := parsed[field]; !ok {
			t.Errorf("missing required field %q in bash output", field)
		}
	}
}

func TestBashToolBlockedCommands(t *testing.T) {
	blockedTests := []struct {
		name    string
		command string
	}{
		// Lateral movement
		{"ssh", "ssh user@host"},
		{"scp", "scp file.txt user@host:/path"},
		{"nc", "nc -l 8080"},
		{"telnet", "telnet host 23"},
		// Privilege escalation
		{"sudo", "sudo ls"},
		{"su", "su - root"},
		{"doas", "doas ls"},
		// Host management
		{"mount", "mount /dev/sda1 /mnt"},
		{"systemctl", "systemctl restart nginx"},
		{"reboot", "reboot"},
		{"dd", "dd if=/dev/zero of=/dev/sda"},
		{"iptables", "iptables -F"},
		// User management
		{"useradd", "useradd evil"},
		{"passwd", "passwd"},
	}

	for _, tt := range blockedTests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runBash(context.Background(), BashParams{
				Command: tt.command,
			})

			if err == nil {
				t.Errorf("Expected error for blocked command '%s', got nil", tt.command)
			}

			if !strings.Contains(err.Error(), "blocked") {
				t.Errorf("Expected error message to contain 'blocked', got %v", err)
			}
		})
	}
}

func TestBashToolBlockedSensitivePaths(t *testing.T) {
	blocked := []string{
		"cat /etc/shadow",
		"cat ~/.ssh/id_rsa",
		"cat /root/.aws/credentials",
		`cat "~/.ssh/id_ed25519"`,
		"ls /root/.claude",
		"cat /root/.gnupg/pubring.kbx",
		"cat .env.production",
		// fleet's own service env and the live process environment: the two
		// places every host-held connector credential actually sits.
		"cat /etc/fleet/fleet.env",
		"grep KEY fleet.env",
		"cat /proc/self/environ",
		"tr '\\0' '\\n' < /proc/1/environ",
		"cat /proc/thread-self/environ",
		// A bare .env file, in the forms an agent actually types.
		"cat .env",
		"source ./.env",
		"cat /srv/app/.env",
		"set -a; . .env; set +a",
		"FILE=.env cat $FILE",
		"cat .env | grep TOKEN",
		"cat .env;echo done",
	}
	for _, cmd := range blocked {
		t.Run(cmd, func(t *testing.T) {
			_, err := runBash(context.Background(), BashParams{Command: cmd})
			if err == nil || !strings.Contains(err.Error(), "blocked") {
				t.Errorf("expected %q to be blocked, got err=%v", cmd, err)
			}
		})
	}
}

// TestBashToolEnvLookalikesAllowed pins the component-aware side of the bare
// ".env" rule: templates and near-namesakes are not secrets and must keep
// working, or the rule would break every project that ships a .env.example.
// checkCommandSafety is called directly so the assertion is about the policy,
// not about whether the file exists.
func TestBashToolEnvLookalikesAllowed(t *testing.T) {
	for _, cmd := range []string{
		"cat .env.example",
		"cp .env.example .env.sample",
		"cat .envrc",
		"ls src/environment/",
		"echo $NODE_ENV",
		"python -m venv .venv && ls .venv",
		"cat docs/environments.md",
		"grep -r environ src/",
	} {
		t.Run(cmd, func(t *testing.T) {
			if err := checkCommandSafety(cmd); err != nil {
				t.Errorf("%q should not be blocked, got %v", cmd, err)
			}
		})
	}
}

func TestBashToolBlockedDestructivePatterns(t *testing.T) {
	blocked := []string{
		"rm -rf /",
		"rm  -rf   /",
		"RM -rf /",
		"rm -rf ~",
		"rm -rf /root",
		"rm -rf /etc",
		"git push --force origin main",
		"git push -f origin main",
	}
	for _, cmd := range blocked {
		t.Run(cmd, func(t *testing.T) {
			_, err := runBash(context.Background(), BashParams{Command: cmd})
			if err == nil || !strings.Contains(err.Error(), "blocked") {
				t.Errorf("expected %q to be blocked, got err=%v", cmd, err)
			}
		})
	}
}

func TestBashToolAllowedPackageInstalls(t *testing.T) {
	// Package installs aren't blocked at the application layer — they
	// just won't succeed as the unprivileged `chat` user under
	// ProtectSystem=strict. Verify the policy doesn't reject them.
	allowedTests := []struct {
		name    string
		command string
	}{
		{"pip install --user", "pip install --user nonexistent-pkg-12345 || true"},
		{"npm install -g", "npm install -g nonexistent-pkg-12345 || true"},
		{"dnf install", "dnf install --assumeno nonexistent-pkg-12345 || true"},
		{"go test -exec", "go test -exec echo . || true"},
	}

	for _, tt := range allowedTests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runBash(context.Background(), BashParams{
				Command: tt.command,
			})

			// These commands should NOT be blocked by security policy
			if err != nil && strings.Contains(err.Error(), "blocked") {
				t.Errorf("Command '%s' should not be blocked, got error: %v", tt.command, err)
			}
		})
	}
}

func TestBashToolAllowedCommands(t *testing.T) {
	allowedTests := []struct {
		name    string
		command string
	}{
		{"git status", "git status || true"},
		{"python", "python3 --version"},
		{"ls", "ls -la"},
		{"curl", "curl --version"},
		{"wget", "wget --version || true"},
	}

	for _, tt := range allowedTests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runBash(context.Background(), BashParams{
				Command: tt.command,
			})

			// These commands should not be blocked.
			if err != nil && strings.Contains(err.Error(), "blocked") {
				t.Errorf("Command '%s' should not be blocked, got error: %v", tt.command, err)
			}
		})
	}
}

func TestBashToolNonZeroExitPreservesOutput(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command: "echo 'partial output' && exit 42",
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if result.ExitCode != 42 {
		t.Errorf("Expected exit code 42, got %d", result.ExitCode)
	}

	if !strings.Contains(result.Stdout, "partial output") {
		t.Errorf("Expected stdout to contain 'partial output' even on non-zero exit, got %q", result.Stdout)
	}
}

func TestBashToolPermissionError(t *testing.T) {
	tempDir := t.TempDir()
	blockedFile := tempDir + "/blocked.txt"
	if err := os.WriteFile(blockedFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}
	if err := os.Chmod(blockedFile, 0o000); err != nil {
		t.Fatalf("failed to chmod test file: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(blockedFile, 0o600)
	})

	raw, err := runBash(context.Background(), BashParams{
		Command: "cat " + blockedFile,
	})

	if err != nil {
		t.Fatalf("Expected no hard error, got %v", err)
	}

	result := parseBashResult(t, raw)

	if result.ExitCode == 0 {
		t.Skip("Running as root, permission test not applicable")
	}

	// stderr should contain the permission error with the exact path
	if !strings.Contains(result.Stderr, "Permission denied") && !strings.Contains(result.Stderr, "permission denied") {
		t.Errorf("Expected permission denied in stderr, got %q", result.Stderr)
	}
}

func TestBashToolMalformedInput(t *testing.T) {
	// Empty command
	_, err := runBash(context.Background(), BashParams{
		Command: "",
	})
	if err == nil {
		t.Error("Expected error for empty command")
	}
}

func TestBashToolInvalidWorkingDir(t *testing.T) {
	raw, err := runBash(context.Background(), BashParams{
		Command:    "echo test",
		WorkingDir: "/nonexistent/path/12345",
	})

	if err != nil {
		t.Fatalf("Expected no hard error, got %v", err)
	}

	result := parseBashResult(t, raw)

	// Should fail with a clear error about the directory
	if result.Error == "" {
		t.Error("Expected error for nonexistent working directory")
	}
}

func TestBashToolSpecialCharOutput(t *testing.T) {
	// Output with unicode, quotes, backslashes — characters that can break JSON
	raw, err := runBash(context.Background(), BashParams{
		Command: `echo '日本語 "quotes" back\slash	tab'`,
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// Must still be valid JSON even with special characters
	result := parseBashResult(t, raw)

	if result.ExitCode != 0 {
		t.Errorf("Expected exit code 0, got %d", result.ExitCode)
	}

	if result.Stdout == "" {
		t.Error("Expected non-empty stdout")
	}
}

func TestBashToolContextCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	raw, err := runBash(ctx, BashParams{
		Command:        "sleep 60",
		TimeoutSeconds: 300,
	})

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	result := parseBashResult(t, raw)

	// Should show timeout error since parent context expired
	if result.Error == "" {
		t.Error("Expected error field to be set on context cancellation")
	}
}

func TestBashCancellationMessageReportsRetirement(t *testing.T) {
	msg := bashCancellationMessage(sandbox.BashResult{
		TimedOut:         true,
		CleanupConfirmed: true,
		SandboxRetired:   true,
	}, 12)
	for _, want := range []string{
		"timed out after 12 seconds",
		"child processes were killed",
		"sandbox is being retired",
		"persistent kernel/container state will be reset",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
}

// TestBashToolBackgroundChildDoesNotHang pins the WaitDelay fix folded in
// from cutlass's bash path: a command that exits immediately but leaves a
// background child holding the stdout/stderr pipes must return within
// sandbox.BashWaitDelay instead of blocking cmd.Run forever on the pipe
// copy. Exercises the unified sandboxed bash path (host sandbox in tests).
func TestBashToolBackgroundChildDoesNotHang(t *testing.T) {
	start := time.Now()
	raw, err := runBash(context.Background(), BashParams{
		// bash exits at once; `sleep` inherits the output pipes and holds
		// them open well past the tool call.
		Command:        "sleep 30 & echo started",
		TimeoutSeconds: 60,
	})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	result := parseBashResult(t, raw)
	if !strings.Contains(result.Stdout, "started") {
		t.Errorf("Expected stdout to contain 'started', got %q", result.Stdout)
	}
	// sandbox.BashWaitDelay is shortened for this test binary (see
	// wait_delay_test.go); allow generous slack but require the return to be
	// far below the 30s the orphan holds the pipe.
	if elapsed > 20*time.Second {
		t.Fatalf("runBash blocked %v on a background child's pipe; WaitDelay regression", elapsed)
	}
}
