package admincli

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/systemd"
)

// ServiceEnvironment is the environment systemd gives the fleet server on this
// box, nil without a unit. known says that this is all of it, so a variable it
// lacks is one the server lacks: false without a unit (another supervisor or a
// shell starts fleet), and when the unit takes variables from somewhere else.
func ServiceEnvironment() (unit *config.UnitEnv, known bool) {
	service := serviceName("")
	start := unitProperty(service, "ExecStart")
	if start == "" {
		return nil, false
	}
	if unit = loadUnitEnv(); unit == nil {
		return nil, false
	}
	unit.Inherit(systemd.ManagerEnvironment(context.Background()))
	// A wrapper as ExecStart=, PassEnvironment= or a file pattern can add more.
	_, program, _ := strings.Cut(start, "path=")
	program, _, _ = strings.Cut(program, " ;")
	return unit, filepath.Base(strings.TrimSpace(program)) == "fleet" && unitProperty(service, "PassEnvironment") == "" &&
		!strings.ContainsAny(strings.Join(unit.Files, ""), "*?[")
}
