package admincli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/settings"
)

// A budget's hard limit never applies above the server's per-run ceilings
// (docs/BUDGETS.md). The budget form warns about that before saving; these
// helpers let `fleet sched budget create` say the same.

const (
	costCeilingPlace  = "\"Per-run cost ceiling\" in Settings → Admin → Features, or FLEET_MAX_COST_USD"
	tokenCeilingPlace = "\"Per-run token ceiling\" in Settings → Admin → Features, or FLEET_MAX_TOTAL_TOKENS"
)

// configuredBudgetCeilings reads the ceilings as the server gets them: the
// admin setting when one is saved, else the environment of the server's unit
// or env file, else the default.
func configuredBudgetCeilings(ctx context.Context, dbURL string) (models.BudgetCeilings, error) {
	var none models.BudgetCeilings
	unit := loadUnitEnv()
	if unit != nil && len(unit.Unreadable) > 0 {
		return none, fmt.Errorf("could not read %s", strings.Join(unit.Unreadable, ", "))
	}
	rep, err := config.Explain(config.ExplainOptions{
		EnvFile: serverEnvFile(""), Unit: unit,
		Keys: []string{"FLEET_MAX_COST_USD", "FLEET_MAX_TOTAL_TOKENS"},
	})
	if err != nil {
		return none, err
	}
	values := map[string]string{}
	for _, x := range rep.Settings {
		values[x.Key] = x.Value
	}
	dsn, err := chatDSN(dbURL)
	if err != nil {
		return none, err
	}
	st, err := openChatStoreDSN(dsn)
	if err != nil {
		return none, err
	}
	defer st.Close()
	saved, err := st.WorkspaceSettings(ctx)
	if err != nil {
		return none, err
	}
	for _, spec := range settings.Registry() {
		if _, ceiling := values[spec.EnvVar]; !ceiling {
			continue
		}
		// A saved value that is no longer valid does not serve, as at boot.
		if row, ok := saved[spec.Key]; ok {
			if v, err := settings.Validate(spec, row.Value); err == nil {
				values[spec.EnvVar] = v
			}
		}
	}
	cost, err := strconv.ParseFloat(strings.TrimSpace(values["FLEET_MAX_COST_USD"]), 64)
	if err != nil {
		return none, fmt.Errorf("FLEET_MAX_COST_USD is not a number")
	}
	tokens, err := strconv.Atoi(strings.TrimSpace(values["FLEET_MAX_TOTAL_TOKENS"]))
	if err != nil {
		return none, fmt.Errorf("FLEET_MAX_TOTAL_TOKENS is not a whole number")
	}
	return models.NewBudgetCeilings(cost, tokens), nil
}

// warnBudgetCeilings says when a budget just saved applies at a ceiling and
// not at the limit it was given.
func warnBudgetCeilings(w io.Writer, b models.Budget, c models.BudgetCeilings) {
	stops := "refuses new tasks"
	switch {
	case b.Stops == models.BudgetStopsEverything && b.Scope == models.BudgetScopeUser:
		stops = "stops the person's chats, patrols and runs"
	case b.Stops == models.BudgetStopsEverything:
		stops = "stops the key's new tasks and runs"
	}
	warn := func(at, saved, place string) {
		fmt.Fprintf(w, "warning: this server caps every budget at %s, so this one %s at %s in each window, not at %s. To raise the cap: %s.\n",
			at, stops, at, saved, place)
	}
	usd, tokens := c.EffectiveHard(b)
	if b.HardUSD != nil && *usd < *b.HardUSD {
		warn(fmt.Sprintf("%.2f credits", *usd), fmt.Sprintf("%.2f", *b.HardUSD), costCeilingPlace)
	}
	if b.HardTokens != nil && *tokens < *b.HardTokens {
		warn(fmt.Sprintf("%d tokens", *tokens), strconv.FormatInt(*b.HardTokens, 10), tokenCeilingPlace)
	}
}
