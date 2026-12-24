package main

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/mcpbroker"
)

// leaseServerScript answers pid with the process id and the user it was
// started for, and exits on die.
const leaseServerScript = `
import json, os, sys
def send(rid, result):
    sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":rid,"result":result}) + "\n"); sys.stdout.flush()
for line in sys.stdin:
    req = json.loads(line)
    rid, method = req.get("id"), req.get("method")
    if method == "tools/list":
        send(rid, {"tools":[{"name":n,"inputSchema":{"type":"object","properties":{}}} for n in ("pid","die")]})
    elif method == "tools/call":
        if req["params"]["name"] == "die":
            os._exit(1)
        send(rid, {"content":[{"type":"text","text":"%d %s" % (os.getpid(), os.environ.get("LEASE_USER", "-"))}]})
    elif rid is not None:
        send(rid, {"protocolVersion":"2024-11-05","capabilities":{}})
`

func newLeaseBackend(t *testing.T, idle time.Duration, maxServers int) *brokerBackend {
	t.Helper()
	b := newBrokerBackendForScopeTest(t)
	b.bases = map[string]agentcore.MCPServerBase{}
	b.enabled = map[string]bool{}
	for _, name := range []string{"acct", "other"} {
		b.bases[name] = agentcore.MCPServerBase{
			Command: "python3", Args: []string{"-u", "-c", leaseServerScript},
			BaseEnv: map[string]string{"LEASE_USER": "${FLEET_USER_EMAIL}", "LEASE_KEY": "one"},
		}
		b.enabled[name] = true
	}
	b.leases = newMCPLeasePool(idle, maxServers)
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func leaseSpec(conversation, user string, servers ...string) mcpbroker.ScopeSpec {
	if len(servers) == 0 {
		servers = []string{"acct"}
	}
	spec := mcpbroker.ScopeSpec{ConversationID: conversation, User: &mcpbroker.ScopeUser{Email: user}}
	for _, s := range servers {
		spec.Selection = append(spec.Selection, mcpbroker.ScopeChoice{Server: s})
	}
	return spec
}

func openLeaseScope(t *testing.T, b *brokerBackend, spec mcpbroker.ScopeSpec) string {
	t.Helper()
	id, _, skipped, err := b.OpenScope(t.Context(), spec)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("OpenScope: skipped=%v err=%v", skipped, err)
	}
	return id
}

func leasePID(t *testing.T, b *brokerBackend, scope, server string) string {
	t.Helper()
	text, isErr, err := b.CallMCPInScope(t.Context(), scope, server, "pid", nil)
	if err != nil || isErr {
		t.Fatalf("pid = %q, %v, %v", text, isErr, err)
	}
	return strings.TrimSpace(text)
}

// turn runs one whole turn on spec and returns the process that served it.
func leaseTurn(t *testing.T, b *brokerBackend, spec mcpbroker.ScopeSpec) string {
	t.Helper()
	id := openLeaseScope(t, b, spec)
	pid := leasePID(t, b, id, spec.Selection[0].Server)
	if err := b.CloseScope(t.Context(), id); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}
	return pid
}

func (p *mcpLeasePool) counts() (idle, active int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.idle), len(p.active)
}

// TestLease_ReusedOnlyWithinItsKey: the next turn of the same conversation gets
// the warm process; another conversation, user, workspace or task never does,
// however the turns interleave.
func TestLease_ReusedOnlyWithinItsKey(t *testing.T) {
	t.Parallel()
	b := newLeaseBackend(t, time.Minute, 24)
	base := leaseSpec("conv-1", "ann@example.com")
	pid := leaseTurn(t, b, base)
	if got := leaseTurn(t, b, base); got != pid {
		t.Fatalf("second turn ran on %s, want the warm %s", got, pid)
	}

	workspace := base
	workspace.Workspace = t.TempDir()
	noConversation := base
	noConversation.ConversationID = ""
	task := mcpbroker.ScopeSpec{Selection: base.Selection, TaskID: "task-1"}
	seen := map[string]string{pid: "conv-1/ann"}
	for name, spec := range map[string]mcpbroker.ScopeSpec{
		"another conversation": leaseSpec("conv-2", "ann@example.com"),
		"another user":         leaseSpec("conv-1", "bob@example.com"),
		"another workspace":    workspace,
		"no conversation":      noConversation,
		"a task":               task,
	} {
		got := leaseTurn(t, b, spec)
		if prev := seen[got]; prev != "" {
			t.Errorf("%s shared process %s with %s", name, got, prev)
		}
		seen[got] = name
	}
	if got := leaseTurn(t, b, base); got != pid {
		t.Errorf("conv-1 lost its warm process to an unrelated scope: %s, want %s", got, pid)
	}

	// Two scopes open at once on one key: a lease is exclusive.
	one, two := openLeaseScope(t, b, base), openLeaseScope(t, b, base)
	if a, c := leasePID(t, b, one, "acct"), leasePID(t, b, two, "acct"); a == c {
		t.Error("two open scopes share one process")
	}
	_, _ = b.CloseScope(t.Context(), one), b.CloseScope(t.Context(), two)
}

// TestLease_AuthorizerIsPerTurn: a warm process carries no permission from the
// turn that started it. Each scope is held to its own turn's policy.
func TestLease_AuthorizerIsPerTurn(t *testing.T) {
	t.Parallel()
	b := newLeaseBackend(t, time.Minute, 24)
	open := leaseSpec("conv-1", "ann@example.com")
	pid := leaseTurn(t, b, open)

	narrowed := open
	narrowed.Policy = &mcpbroker.ScopePolicy{Tools: map[string][]string{"acct": {"die"}}}
	id := openLeaseScope(t, b, narrowed)
	if text, isErr, err := b.CallMCPInScope(t.Context(), id, "acct", "pid", nil); err != nil || !isErr || text != denyPolicy("acct", "pid") {
		t.Fatalf("denied tool on a warm process = %q, %v, %v", text, isErr, err)
	}
	if _, isErr, _ := b.CallMCPInScope(t.Context(), id, "other", "pid", nil); !isErr {
		t.Error("a server outside the scope's selection was reachable")
	}
	_ = b.CloseScope(t.Context(), id)

	restricted := open
	restricted.Policy = &mcpbroker.ScopePolicy{RestrictCredentials: true}
	id = openLeaseScope(t, b, restricted)
	if text, isErr, err := b.CallMCPInScope(t.Context(), id, "acct", "pid", nil); err == nil && !isErr {
		t.Errorf("a run with no permitted credentials called a warm process: %q", text)
	}
	_ = b.CloseScope(t.Context(), id)
	if got := leaseTurn(t, b, open); got != pid {
		t.Errorf("the process was not the same one throughout: %s, want %s", got, pid)
	}
}

// TestLease_ReloadAndCredentialChange: neither a new bundle generation nor a
// changed credential ever meets a process started before it, including one
// that was in use across the reload.
func TestLease_ReloadAndCredentialChange(t *testing.T) {
	t.Parallel()
	b := newLeaseBackend(t, time.Minute, 24)
	b.reloadConfig = func() (*config.Config, error) {
		server := config.MCPServerConfig{Type: "stdio", Command: "python3", Args: []string{"-u", "-c", leaseServerScript},
			Env: map[string]string{"LEASE_USER": "${FLEET_USER_EMAIL}", "LEASE_KEY": "one"}, Enabled: true}
		return &config.Config{MCPServers: map[string]config.MCPServerConfig{"acct": server}}, nil
	}
	spec, held := leaseSpec("conv-1", "ann@example.com"), leaseSpec("conv-2", "ann@example.com")
	pid := leaseTurn(t, b, spec)
	inUse := openLeaseScope(t, b, held)
	heldPID := leasePID(t, b, inUse, "acct")

	if _, err := b.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if idle, _ := b.leases.counts(); idle != 0 {
		t.Errorf("reload left %d warm processes", idle)
	}
	if got := leasePID(t, b, inUse, "acct"); got != heldPID {
		t.Error("reload replaced a process under an open scope")
	}
	_ = b.CloseScope(t.Context(), inUse)
	if got := leaseTurn(t, b, held); got == heldPID {
		t.Error("a process from before the reload served a later turn")
	}
	fresh := leaseTurn(t, b, spec)
	if fresh == pid {
		t.Error("a process from before the reload served a later turn")
	}

	b.reloadMu.Lock()
	acct := b.bases["acct"]
	acct.BaseEnv = maps.Clone(acct.BaseEnv)
	acct.BaseEnv["LEASE_KEY"] = "two"
	b.bases["acct"] = acct
	b.reloadMu.Unlock()
	if got := leaseTurn(t, b, spec); got == fresh {
		t.Error("a process holding the old credential served a later turn")
	}
	if idle, _ := b.leases.counts(); idle != 2 { // conv-2's, and conv-1's new one
		t.Errorf("%d warm processes, want 2: the superseded credential's must be ended", idle)
	}
}

// TestLease_CrashConversationDeleteAndIdle covers the other ways a process
// stops being reusable.
func TestLease_CrashConversationDeleteAndIdle(t *testing.T) {
	t.Parallel()
	b := newLeaseBackend(t, time.Minute, 24)
	spec := leaseSpec("conv-1", "ann@example.com")

	// Killed while warm: the next turn notices before it uses it.
	pid := leaseTurn(t, b, spec)
	b.leases.mu.Lock()
	for _, l := range b.leases.idle {
		if err := l.server.Close(); err != nil {
			t.Log("close:", err)
		}
	}
	b.leases.mu.Unlock()
	second := leaseTurn(t, b, spec)
	if second == pid {
		t.Error("a dead process served a turn")
	}

	// Deleted while warm, and while in use.
	if err := b.ReleaseConversation(t.Context(), "conv-1"); err != nil {
		t.Fatal(err)
	}
	if idle, _ := b.leases.counts(); idle != 0 {
		t.Errorf("a deleted conversation kept %d warm processes", idle)
	}
	id := openLeaseScope(t, b, spec)
	_ = b.ReleaseConversation(t.Context(), "conv-1")
	leasePID(t, b, id, "acct") // the open turn is not cut off
	_ = b.CloseScope(t.Context(), id)
	if idle, active := b.leases.counts(); idle != 0 || active != 0 {
		t.Errorf("after the deleted conversation's scope closed: %d warm, %d in use", idle, active)
	}

	short := newLeaseBackend(t, 100*time.Millisecond, 24)
	leaseTurn(t, short, spec)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if idle, _ := short.leases.counts(); idle == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an idle process was never ended")
		}
	}
}

// TestLease_CapEvictsLeastRecentlyUsed: warm processes give way to new ones,
// oldest first; processes in use never do, even past the cap.
func TestLease_CapEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	b := newLeaseBackend(t, time.Minute, 2)
	first, second, third := leaseSpec("conv-1", "a@example.com"), leaseSpec("conv-2", "a@example.com"), leaseSpec("conv-3", "a@example.com")
	firstPID, secondPID := leaseTurn(t, b, first), leaseTurn(t, b, second)
	leaseTurn(t, b, third)
	if idle, _ := b.leases.counts(); idle != 2 {
		t.Fatalf("%d warm processes, cap is 2", idle)
	}
	if got := leaseTurn(t, b, second); got != secondPID {
		t.Error("the more recently used process was evicted")
	}
	if got := leaseTurn(t, b, first); got == firstPID {
		t.Error("the least recently used process survived the cap")
	}

	over := openLeaseScope(t, b, leaseSpec("conv-4", "a@example.com", "acct", "other"))
	extra := openLeaseScope(t, b, leaseSpec("conv-5", "a@example.com"))
	if idle, active := b.leases.counts(); idle != 0 || active != 3 {
		t.Errorf("warm=%d in use=%d, want 0 and 3", idle, active)
	}
	leasePID(t, b, over, "acct")
	leasePID(t, b, over, "other")
	_, _ = b.CloseScope(t.Context(), extra), b.CloseScope(t.Context(), over)
	if idle, active := b.leases.counts(); idle > 2 || active != 0 {
		t.Errorf("after closing: warm=%d in use=%d", idle, active)
	}
}

func TestMCPLeasePoolFromEnv(t *testing.T) {
	p, err := mcpLeasePoolFromEnv()
	if err != nil || p == nil || p.idleFor != 5*time.Minute || p.max != defaultMCPLeaseMaxServers {
		t.Fatalf("default pool = %+v, %v", p, err)
	}
	t.Setenv("FLEET_MCP_LEASE_IDLE_SECONDS", "0")
	if p, err := mcpLeasePoolFromEnv(); err != nil || p != nil {
		t.Fatalf("idle 0 = %+v, %v; want leasing off", p, err)
	}
	t.Setenv("FLEET_MCP_LEASE_IDLE_SECONDS", "-1")
	if _, err := mcpLeasePoolFromEnv(); err == nil {
		t.Fatal("a negative idle time was accepted")
	}
	// Every pool operation is safe with leasing off.
	var off *mcpLeasePool
	off.setGeneration(1)
	off.releaseConversation("c")
	off.close()
}

// TestMCPCredentialFingerprint_MaxConcurrentCalls pins that an omitted
// max_concurrent_calls and the default spelled out share a warm process, and
// that the serial opt-out does not.
func TestMCPCredentialFingerprint_MaxConcurrentCalls(t *testing.T) {
	t.Parallel()
	digest := func(n int) [32]byte {
		d, err := mcpCredentialFingerprint(mcp.ServerDef{Command: "x", MaxConcurrentCalls: n})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if digest(0) != digest(mcp.DefaultMaxConcurrentCalls) {
		t.Error("omitted and the default are different leases")
	}
	if digest(0) == digest(1) {
		t.Error("the serial opt-out shares the default's lease")
	}
}
