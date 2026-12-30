package admincli

import "strings"

// ServiceEnvironment is what the fleet unit adds to the server's environment:
// its Environment= assignments (drop-ins included) and the paths of its
// EnvironmentFile=s, in the order systemd applies them (a file overrides
// Environment=, a later file an earlier one). Both are empty when the unit or
// systemd is not there.
func ServiceEnvironment() (env map[string]string, files []string) {
	service := serviceName("")
	return parseUnitEnvironment(unitProperty(service, "Environment")),
		parseUnitEnvironmentFiles(unitProperty(service, "EnvironmentFiles"))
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
