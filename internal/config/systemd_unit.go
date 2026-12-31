package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ElcanoTek/fleet/internal/creds"
)

// The fleet systemd unit's own environment: what the SERVICE process starts
// with on a systemd box. `fleet config explain` merges it in as a source that
// outranks the operator's shell (the shell is not the service), and `fleet
// doctor` reads it for removed CHAT_/CUTLASS_ spellings (ADR-0106). The operator CLI asks `systemctl show` first
// (UnitEnvFromSystemctl) and falls back to parsing the unit files the way
// systemd resolves them (UnitEnvFromFiles) when systemctl is unavailable.

// SourceUnit names the systemd unit as a value's source.
const SourceUnit = "systemd unit"

// SystemdUnitDirs is systemd's system unit search path, highest priority
// first (systemd.unit(5)).
var SystemdUnitDirs = []string{
	"/etc/systemd/system",
	"/run/systemd/system",
	"/usr/local/lib/systemd/system",
	"/usr/lib/systemd/system",
	"/lib/systemd/system",
}

// UnitEnv is a unit's environment as systemd builds it: Environment=
// assignments, then each EnvironmentFile= in order (later files, and files
// over Environment=, win), then UnsetEnvironment= removals.
type UnitEnv struct {
	// Unit is the unit name (fleet.service).
	Unit string `json:"unit"`
	// Env is the resulting variable → value map.
	Env map[string]string `json:"-"`
	// Origin says where each Env value was set: "Environment=" or
	// "EnvironmentFile=<path>".
	Origin map[string]string `json:"-"`
	// Unset lists the names UnsetEnvironment= removes whatever their value.
	Unset map[string]bool `json:"-"`
	// Files are the EnvironmentFile= paths, in order.
	Files []string `json:"environment_files"`
	// Unreadable lists EnvironmentFile= paths the CLI could not read (run as
	// root to include them).
	Unreadable []string `json:"unreadable_environment_files,omitempty"`

	unset   []string        // UnsetEnvironment= as written: NAME or NAME=VALUE
	removed map[string]bool // what the unit set and unset again
}

// SourceManager is the Origin of a variable the service manager gives every
// unit (Inherit).
const SourceManager = "service manager"

// Inherit adds the service manager's own environment, as `systemctl
// show-environment` prints it: what the unit sets wins, and what it unsets goes
// here too.
func (u *UnitEnv) Inherit(managerEnv string) {
	for _, ln := range strings.Split(managerEnv, "\n") {
		for _, a := range splitShownWords(ln) {
			k, v, ok := strings.Cut(a, "=")
			if _, set := u.Env[k]; ok && k != "" && !set && !u.removed[k] {
				u.Env[k], u.Origin[k] = v, SourceManager
			}
		}
	}
	u.applyUnset()
}

// applyUnset removes what UnsetEnvironment= names: NAME, or NAME=VALUE where
// that is the value.
func (u *UnitEnv) applyUnset() {
	for _, n := range u.unset {
		k, v, pair := strings.Cut(n, "=")
		if !pair {
			u.Unset[k] = true
		} else if have, set := u.Env[k]; !set || have != v {
			continue
		}
		if _, set := u.Env[k]; set {
			u.removed[k] = true
		}
		delete(u.Env, k)
		delete(u.Origin, k)
	}
}

// unitDirectives is the raw [Service] list state before files are read.
type unitDirectives struct {
	environment []string // KEY=VALUE assignments
	files       []string
	unset       []string
}

// buildUnitEnv reads the EnvironmentFile= files and applies the lists.
func buildUnitEnv(unit string, d unitDirectives, readFile func(string) ([]byte, error)) *UnitEnv {
	u := &UnitEnv{Unit: unit, Env: map[string]string{}, Origin: map[string]string{}, Unset: map[string]bool{}, Files: d.files, unset: d.unset, removed: map[string]bool{}}
	for _, a := range d.environment {
		if k, v, ok := strings.Cut(a, "="); ok && k != "" {
			u.Env[k], u.Origin[k] = v, "Environment="
		}
	}
	for _, f := range d.files {
		b, err := readFile(f)
		if err != nil {
			if !os.IsNotExist(err) {
				u.Unreadable = append(u.Unreadable, f)
			}
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if k, v, ok := creds.ParseEnvLine(ln); ok {
				u.Env[k], u.Origin[k] = v, "EnvironmentFile="+f
			}
		}
	}
	u.applyUnset()
	return u
}

// UnitEnvFromSystemctl builds the unit's environment from `systemctl show
// -p LoadState -p Environment -p EnvironmentFiles -p UnsetEnvironment <unit>`
// output. It returns nil when the unit is not loaded (LoadState=not-found).
func UnitEnvFromSystemctl(unit, show string, readFile func(string) ([]byte, error)) *UnitEnv {
	var d unitDirectives
	for _, ln := range strings.Split(show, "\n") {
		key, val, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		switch key {
		case "LoadState":
			if strings.TrimSpace(val) == "not-found" {
				return nil
			}
		case "Environment":
			d.environment = append(d.environment, splitShownWords(val)...)
		case "EnvironmentFiles":
			// systemd prints one line per file ("<path> (ignore_errors=yes)"),
			// but accept several members on one line too, so no file is lost
			// whichever way a systemd version serializes the array.
			d.files = append(d.files, environmentFilesMembers(val)...)
		case "UnsetEnvironment":
			d.unset = append(d.unset, splitShownWords(val)...)
		}
	}
	return buildUnitEnv(unit, d, readFile)
}

// environmentFilesMembers splits one EnvironmentFiles= property value into
// its paths: each member is "<path> (ignore_errors=yes|no)"; a bare path with
// no annotation is accepted as one member.
func environmentFilesMembers(val string) []string {
	var out []string
	rest := strings.TrimSpace(val)
	for rest != "" {
		i := strings.Index(rest, " (ignore_errors=")
		if i < 0 {
			out = append(out, strings.TrimPrefix(rest, "-"))
			break
		}
		out = append(out, strings.TrimPrefix(strings.TrimSpace(rest[:i]), "-"))
		j := strings.Index(rest[i:], ")")
		if j < 0 {
			break
		}
		rest = strings.TrimSpace(rest[i+j+1:])
	}
	return out
}

// UnitEnvFromFiles builds the unit's environment from unit files the way
// systemd resolves them, for a box without a working systemctl:
//
//   - the base unit is the FIRST existing <dir>/<unit> in dirs (search order);
//   - drop-ins are <dir>/<unit>.d/*.conf from every dir; a drop-in in a
//     higher-priority dir masks one of the same file name in a lower one, and
//     the survivors apply in file-name order after the base unit;
//   - in [Service], Environment=, EnvironmentFile= and UnsetEnvironment=
//     append to their lists (EnvironmentFile's leading `-` dropped), and an
//     EMPTY assignment resets that list.
//
// It returns nil when no base unit exists.
func UnitEnvFromFiles(dirs []string, unit string, readFile func(string) ([]byte, error)) *UnitEnv {
	d, found := unitDirectivesFromFiles(dirs, unit)
	if !found {
		return nil
	}
	return buildUnitEnv(unit, d, readFile)
}

// UnitEnvironmentFiles is UnitEnvFromFiles' EnvironmentFile= list alone.
func UnitEnvironmentFiles(dirs []string, unit string) (files []string, found bool) {
	d, found := unitDirectivesFromFiles(dirs, unit)
	return d.files, found
}

func unitDirectivesFromFiles(dirs []string, unit string) (unitDirectives, bool) {
	var base string
	for _, dir := range dirs {
		p := filepath.Join(dir, unit)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			base = p
			break
		}
	}
	if base == "" {
		return unitDirectives{}, false
	}
	dropins := map[string]string{} // file name → path (highest priority wins)
	for _, dir := range dirs {
		matches, _ := filepath.Glob(filepath.Join(dir, unit+".d", "*.conf"))
		for _, m := range matches {
			if _, seen := dropins[filepath.Base(m)]; !seen {
				dropins[filepath.Base(m)] = m
			}
		}
	}
	names := make([]string, 0, len(dropins))
	for n := range dropins {
		names = append(names, n)
	}
	sort.Strings(names)
	var d unitDirectives
	applyUnitFile(&d, base)
	for _, n := range names {
		applyUnitFile(&d, dropins[n])
	}
	return d, true
}

// applyUnitFile folds one unit file's [Service] environment directives into d.
func applyUnitFile(d *unitDirectives, path string) {
	b, err := os.ReadFile(path) // #nosec G304 — a systemd unit path under the search dirs
	if err != nil {
		return
	}
	section := ""
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		switch {
		case ln == "" || strings.HasPrefix(ln, "#") || strings.HasPrefix(ln, ";"):
			continue
		case strings.HasPrefix(ln, "[") && strings.HasSuffix(ln, "]"):
			section = ln
			continue
		}
		if section != "[Service]" {
			continue
		}
		key, val, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		words := splitUnitWords(val)
		switch strings.TrimSpace(key) {
		case "Environment":
			if val == "" {
				d.environment = nil
				continue
			}
			d.environment = append(d.environment, words...)
		case "EnvironmentFile":
			if val == "" {
				d.files = nil
				continue
			}
			for _, f := range words {
				d.files = append(d.files, strings.TrimPrefix(f, "-"))
			}
		case "UnsetEnvironment":
			if val == "" {
				d.unset = nil
				continue
			}
			d.unset = append(d.unset, words...)
		}
	}
}

// splitUnitWords splits a systemd value into words the way systemd does for
// Environment=: whitespace-separated, with "double" or 'single' quotes
// grouping a word and backslash escaping the next character.
func splitUnitWords(s string) []string { return splitWords(s, false) }

// splitShownWords is splitUnitWords for what systemctl prints: it writes a word,
// or a value, that holds a control character as $'A=x\ty'.
func splitShownWords(s string) []string { return splitWords(s, true) }

var ansiEscapes = map[rune]rune{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}

func splitWords(s string, shown bool) []string {
	var (
		out   []string
		cur   strings.Builder
		quote rune
		esc   bool
		in    bool
		ansi  bool // inside $'…'
	)
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case esc:
			if c, ok := ansiEscapes[r]; ok && ansi {
				r = c
			}
			cur.WriteRune(r)
			esc, in = false, true
		case shown && quote == 0 && r == '$' && i+1 < len(runes) && runes[i+1] == '\'':
			ansi = true // the quote is next
		case r == '\\':
			esc, in = true, true
		case quote != 0:
			if r == quote {
				quote, ansi = 0, false
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

// ParseSystemctlEnvironmentFiles parses `systemctl show -p EnvironmentFiles
// --value <unit>`: one entry per line, "<path> (ignore_errors=yes|no)".
func ParseSystemctlEnvironmentFiles(out string) []string {
	var files []string
	for _, ln := range strings.Split(out, "\n") {
		if f := strings.Fields(ln); len(f) > 0 {
			files = append(files, strings.TrimPrefix(f[0], "-"))
		}
	}
	return files
}
