package admincli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/settings"
)

// A budget's hard limit never applies above the server's per-run ceilings
// (docs/BUDGETS.md). The budget form warns about that before saving; these
// helpers let `fleet sched budget create` say the same.

// ceilingPlace says where a ceiling is raised.
func ceilingPlace(setting, env string) string {
	return fmt.Sprintf("%q in Settings → Admin → Features, or %s", setting, env)
}

// ceilingReading is the per-run ceilings the server is configured with, as far
// as this command could read them. Only a number that was read is ever named:
// saying 50 while the server applies 20 is worse than saying it is not known.
type ceilingReading struct {
	models.BudgetCeilings
	costRead, tokensRead bool
	// problem says why a ceiling was not read, for the note.
	problem error
}

// configuredBudgetCeilings reads the ceilings from where the server gets them:
// the admin setting when one is saved, else the environment of its unit or env
// file, where one that is not set is the built-in default. The environment
// counts only when it is this server's: with neither a unit nor an env file
// here, or with --database-url naming another deployment, what applies there
// is not known. The variables of this shell never count.
func configuredBudgetCeilings(ctx context.Context, dbURL string) ceilingReading {
	var r ceilingReading
	values, err := serverCeilingEnv(dbURL)
	if err != nil {
		r.problem = err
	}
	saved, err := savedCeilings(ctx, dbURL)
	if err != nil {
		// A saved setting would win over the environment, so without it
		// nothing is known.
		r.problem = err
		return r
	}
	for key, v := range saved {
		if values == nil {
			values = map[string]string{}
		}
		values[key] = v
	}
	cost, tokens := 0.0, 0
	if v, ok := values["FLEET_MAX_COST_USD"]; ok {
		if cost, err = strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil {
			r.problem = fmt.Errorf("FLEET_MAX_COST_USD is not a number")
		}
		r.costRead = err == nil
	}
	if v, ok := values["FLEET_MAX_TOTAL_TOKENS"]; ok {
		if tokens, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
			r.problem = fmt.Errorf("FLEET_MAX_TOTAL_TOKENS is not a whole number")
		}
		r.tokensRead = err == nil
	}
	r.BudgetCeilings = models.NewBudgetCeilings(cost, tokens)
	return r
}

// serverCeilingEnv is the ceilings in the server's own environment.
func serverCeilingEnv(dbURL string) (map[string]string, error) {
	if strings.TrimSpace(dbURL) != "" {
		here, err := chatDSN("")
		if there, terr := chatDSN(dbURL); err != nil || terr != nil || here != there {
			return nil, fmt.Errorf("--database-url names a server whose environment is not on this machine")
		}
	}
	unit := loadUnitEnv()
	if unit != nil && len(unit.Unreadable) > 0 {
		return nil, fmt.Errorf("could not read %s", strings.Join(unit.Unreadable, ", "))
	}
	file := serverEnvFile("")
	if unit == nil {
		if _, err := os.Stat(file); err != nil {
			return nil, fmt.Errorf("no fleet service and no env file on this machine")
		}
	}
	rep, err := config.Explain(config.ExplainOptions{
		EnvFile: file, Unit: unit,
		Keys: []string{"FLEET_MAX_COST_USD", "FLEET_MAX_TOTAL_TOKENS"},
	})
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, x := range rep.Settings {
		if x.Source == config.SourceProcessEnv {
			err = fmt.Errorf("%s is set in this shell, which hides the server's own value", x.Key)
			continue
		}
		values[x.Key] = x.Value
	}
	return values, err
}

// savedCeilings is the ceilings saved in Settings -> Admin -> Features, by
// environment variable.
func savedCeilings(ctx context.Context, dbURL string) (map[string]string, error) {
	dsn, err := chatDSN(dbURL)
	if err != nil {
		return nil, err
	}
	st, err := openChatStoreDSN(dsn)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	saved, err := st.WorkspaceSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, spec := range settings.Registry() {
		if spec.EnvVar != "FLEET_MAX_COST_USD" && spec.EnvVar != "FLEET_MAX_TOTAL_TOKENS" {
			continue
		}
		// A saved value that is no longer valid does not serve, as at boot.
		if row, ok := saved[spec.Key]; ok {
			if v, err := settings.Validate(spec, row.Value); err == nil {
				out[spec.EnvVar] = v
			}
		}
	}
	return out, nil
}

// warnBudgetCeilings says when a budget just saved applies at a ceiling and
// not at the limit it was given, and says so when it cannot tell. The number
// is the configured one: a running server may not have reloaded it yet.
func warnBudgetCeilings(w io.Writer, b models.Budget, c ceilingReading) {
	stops := "refuses new tasks"
	switch {
	case b.Stops == models.BudgetStopsEverything && b.Scope == models.BudgetScopeUser:
		stops = "stops the person's chats, patrols and runs"
	case b.Stops == models.BudgetStopsEverything:
		stops = "stops the key's new tasks and runs"
	}
	warn := func(at, saved, place string) {
		fmt.Fprintf(w, "warning: the configured per-run ceiling caps every budget at %s, so this one %s at %s in each window, not at %s. To raise the cap: %s.\n",
			at, stops, at, saved, place)
	}
	usd, tokens := c.EffectiveHard(b)
	var unread []string
	if b.HardUSD != nil {
		switch {
		case !c.costRead:
			unread = append(unread, ceilingPlace("Per-run cost ceiling", "FLEET_MAX_COST_USD"))
		case *usd < *b.HardUSD:
			warn(fmt.Sprintf("%.2f credits", *usd), fmt.Sprintf("%.2f", *b.HardUSD), ceilingPlace("Per-run cost ceiling", "FLEET_MAX_COST_USD"))
		}
	}
	if b.HardTokens != nil {
		switch {
		case !c.tokensRead:
			unread = append(unread, ceilingPlace("Per-run token ceiling", "FLEET_MAX_TOTAL_TOKENS"))
		case *tokens < *b.HardTokens:
			warn(fmt.Sprintf("%d tokens", *tokens), strconv.FormatInt(*b.HardTokens, 10), ceilingPlace("Per-run token ceiling", "FLEET_MAX_TOTAL_TOKENS"))
		}
	}
	if len(unread) > 0 {
		fmt.Fprintf(w, "note: the server's ceilings could not be read (%v). A hard limit above one applies at the ceiling: %s.\n",
			c.problem, strings.Join(unread, "; "))
	}
}
