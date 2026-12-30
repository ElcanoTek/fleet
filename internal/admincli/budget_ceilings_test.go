package admincli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// noFleetUnit keeps the test off this machine's own fleet unit.
func noFleetUnit(t *testing.T) {
	t.Helper()
	orig, origCtl := systemdUnitDirs, systemctlShow
	systemdUnitDirs = []string{t.TempDir()}
	systemctlShow = func(string) (string, bool) { return "", false }
	t.Cleanup(func() { systemdUnitDirs, systemctlShow = orig, origCtl })
}

// `fleet sched budget create` warns, on create and on update, when the server's
// per-run ceiling is below the hard limit, with the number that applies and
// where to raise it: from the admin setting when one is saved, else from the
// server's environment. A budget at or below the ceiling says nothing.
func TestSchedBudgetCreateWarnsAboveTheCeiling(t *testing.T) {
	d := fleetEnv(t)
	noFleetUnit(t)
	for _, k := range []string{"FLEET_MAX_COST_USD", "FLEET_MAX_TOTAL_TOKENS"} {
		t.Setenv(k, "") // restores it afterwards
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	sched := storage.New()
	sched.SetDatabase(d.SchedDB(t))
	if _, err := sched.Identity().CreateAccount(ctx, identity.NewAccount{
		ID: uuid.New(), Email: "alice@budget.test", Role: identity.RoleViewer, OpsScope: identity.OpsNone,
	}); err != nil {
		t.Fatal(err)
	}
	chat := d.Chat(t)
	create := func(args ...string) string {
		t.Helper()
		var code int
		out := captureStderr(t, func() {
			code = schedBudgetCreate(append([]string{"--scope", "user", "--principal", "alice@budget.test", "--window", "month"}, args...))
		})
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, out)
		}
		return out
	}
	wants := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Errorf("stderr misses %q:\n%s", p, out)
			}
		}
	}

	// The default ceiling of 50 credits.
	out := create("--hard-usd", "500")
	wants(out, "caps every budget at 50.00 credits", "stops the person's chats, patrols and runs at 50.00 credits in each window, not at 500.00",
		"Settings → Admin → Features", "FLEET_MAX_COST_USD")
	// An update, narrowed, with tokens too.
	out = create("--hard-usd", "500", "--hard-tokens", "20000000", "--stops", "new_tasks")
	wants(out, "refuses new tasks at 50.00 credits", "refuses new tasks at 10000000 tokens in each window, not at 20000000", "FLEET_MAX_TOTAL_TOKENS")
	if out = create("--hard-usd", "50"); out != "" {
		t.Errorf("a limit at the ceiling warned: %s", out)
	}

	// The server's env file, then the admin setting above it.
	if err := os.WriteFile(os.Getenv("FLEET_ENV_FILE"), []byte("FLEET_MAX_COST_USD=20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wants(create("--hard-usd", "50"), "caps every budget at 20.00 credits")
	if _, err := chat.SetWorkspaceSetting(ctx, "max_cost_usd", "30", "admin@budget.test"); err != nil {
		t.Fatal(err)
	}
	wants(create("--hard-usd", "50"), "caps every budget at 30.00 credits")
	if _, err := chat.SetWorkspaceSetting(ctx, "max_cost_usd", "0", "admin@budget.test"); err != nil {
		t.Fatal(err)
	}
	if out = create("--hard-usd", "500"); out != "" {
		t.Errorf("warned with the ceiling switched off: %s", out)
	}

	// A ceiling that cannot be read is said, and the budget is still saved.
	if err := os.WriteFile(os.Getenv("FLEET_ENV_FILE"), []byte("FLEET_MAX_TOTAL_TOKENS=lots\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wants(create("--hard-usd", "501"), "could not be read", "applies at the ceiling")
	if got, err := sched.ListBudgets(ctx); err != nil || len(got) != 1 || got[0].HardUSD == nil || *got[0].HardUSD != 501 {
		t.Errorf("saved = %+v, %v", got, err)
	}
}
