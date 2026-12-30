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

	envFile := os.Getenv("FLEET_ENV_FILE")
	// The same database under another address: to the command, another server.
	elsewhere := d.DSN + "?application_name=elsewhere"
	if strings.Contains(d.DSN, "?") {
		elsewhere = d.DSN + "&application_name=elsewhere"
	}
	setEnv := func(body string) {
		t.Helper()
		if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unknown := func(out string) {
		t.Helper()
		wants(out, "could not be read", "applies at the ceiling", "FLEET_MAX_COST_USD")
		if strings.Contains(out, "caps every budget") || strings.Contains(out, "50.00") {
			t.Errorf("names a ceiling it did not read:\n%s", out)
		}
	}

	// Nothing of the server's here: no number, not even the built-in default.
	if err := os.Remove(envFile); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	unknown(create("--hard-usd", "500"))
	// A database elsewhere: this machine's env file is another server's.
	setEnv("FLEET_MAX_COST_USD=20\n")
	unknown(create("--hard-usd", "500", "--database-url", elsewhere))
	// This shell's variable is not the server's.
	t.Setenv("FLEET_MAX_COST_USD", "7")
	unknown(create("--hard-usd", "500"))
	if err := os.Unsetenv("FLEET_MAX_COST_USD"); err != nil {
		t.Fatal(err)
	}

	// The server's env file, which leaves both at their defaults.
	setEnv("FLEET_LOG_LEVEL=info\n")
	out := create("--hard-usd", "500")
	wants(out, "configured per-run ceiling caps every budget at 50.00 credits", "stops the person's chats, patrols and runs at 50.00 credits in each window, not at 500.00",
		"Settings → Admin → Features", "FLEET_MAX_COST_USD")
	// An update, narrowed, with tokens too.
	out = create("--hard-usd", "500", "--hard-tokens", "20000000", "--stops", "new_tasks")
	wants(out, "refuses new tasks at 50.00 credits", "refuses new tasks at 10000000 tokens in each window, not at 20000000", "FLEET_MAX_TOTAL_TOKENS")
	if out = create("--hard-usd", "50"); out != "" {
		t.Errorf("a limit at the ceiling warned: %s", out)
	}

	// The server's env file, then the admin setting above it.
	setEnv("FLEET_MAX_COST_USD=20\n")
	wants(create("--hard-usd", "50"), "caps every budget at 20.00 credits")
	if _, err := chat.SetWorkspaceSetting(ctx, "max_cost_usd", "30", "admin@budget.test"); err != nil {
		t.Fatal(err)
	}
	wants(create("--hard-usd", "50"), "caps every budget at 30.00 credits")
	// The saved setting is in the database, so it is known from anywhere.
	wants(create("--hard-usd", "50", "--database-url", elsewhere), "caps every budget at 30.00 credits")
	if _, err := chat.SetWorkspaceSetting(ctx, "max_cost_usd", "0", "admin@budget.test"); err != nil {
		t.Fatal(err)
	}
	if out = create("--hard-usd", "500"); out != "" {
		t.Errorf("warned with the ceiling switched off: %s", out)
	}

	// A ceiling that cannot be read is said, and the budget is still saved.
	setEnv("FLEET_MAX_TOTAL_TOKENS=lots\n")
	wants(create("--hard-usd", "501", "--hard-tokens", "5"), "could not be read", "applies at the ceiling")
	if got, err := sched.ListBudgets(ctx); err != nil || len(got) != 1 || got[0].HardUSD == nil || *got[0].HardUSD != 501 {
		t.Errorf("saved = %+v, %v", got, err)
	}
}
