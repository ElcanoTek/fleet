package admincli

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/ElcanoTek/fleet/internal/systemd"
)

// ServiceEnv is where the server's environment comes from on this box.
type ServiceEnv struct {
	// Env is the service manager's environment with the fleet unit's
	// Environment= assignments (drop-ins included) over it.
	Env map[string]string
	// Files are the unit's EnvironmentFile=s, in the order systemd applies them:
	// a file overrides Env, a later file an earlier one.
	Files []string
	// Known: Env and Files are all of it, so a variable they lack is one the
	// server lacks. False without a systemd unit (another supervisor or a shell
	// starts fleet), and when the unit takes variables from somewhere else.
	Known bool
}

// ServiceEnvironment reads the fleet unit's environment.
func ServiceEnvironment() ServiceEnv {
	service := serviceName("")
	start := unitProperty(service, "ExecStart")
	if start == "" {
		return ServiceEnv{}
	}
	e := ServiceEnv{
		Env:   parseUnitEnvironment(systemd.ManagerEnvironment(context.Background())),
		Files: parseUnitEnvironmentFiles(unitProperty(service, "EnvironmentFiles")),
	}
	for k, v := range parseUnitEnvironment(unitProperty(service, "Environment")) {
		e.Env[k] = v
	}
	// A wrapper as ExecStart=, PassEnvironment= or a file pattern can add more.
	_, program, _ := strings.Cut(start, "path=")
	program, _, _ = strings.Cut(program, " ;")
	e.Known = filepath.Base(strings.TrimSpace(program)) == "fleet" && unitProperty(service, "PassEnvironment") == "" &&
		!strings.ContainsAny(strings.Join(e.Files, ""), "*?[")
	return e
}

// parseUnitEnvironmentFiles reads `systemctl show -p EnvironmentFiles --value`:
// one "PATH (ignore_errors=yes|no)" per line.
func parseUnitEnvironmentFiles(show string) []string {
	var files []string
	for _, line := range strings.Split(show, "\n") {
		path, _, _ := strings.Cut(strings.TrimSpace(line), " (ignore_errors=")
		if strings.HasPrefix(path, "/") {
			files = append(files, path)
		}
	}
	return files
}

// parseUnitEnvironment reads `systemctl show -p Environment --value`:
// assignments separated by spaces, each quoted as a POSIX shell word where it
// needs it ("A=x y", $'A=x\ty').
func parseUnitEnvironment(show string) map[string]string {
	env := map[string]string{}
	var word strings.Builder
	quote := byte(0)
	flush := func() {
		if k, v, ok := strings.Cut(word.String(), "="); ok && k != "" {
			env[k] = v
		}
		word.Reset()
	}
	for i := 0; i < len(show); i++ {
		c := show[i]
		switch {
		case c == '\\' && quote != '\'' && i+1 < len(show):
			i++
			word.WriteByte(show[i])
		case c == '\\' && i+1 < len(show): // inside $'…'
			i++
			switch show[i] {
			case 'n':
				word.WriteByte('\n')
			case 't':
				word.WriteByte('\t')
			default:
				word.WriteByte(show[i])
			}
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			word.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '$' && i+1 < len(show) && show[i+1] == '\'':
			quote = '\''
			i++
		case c == ' ' || c == '\n':
			flush()
		default:
			word.WriteByte(c)
		}
	}
	flush()
	return env
}
