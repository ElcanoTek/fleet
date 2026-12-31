package clientconfig

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A private copy must get the answer its content gets in the place of the
// folder: each case is loaded both ways, first the copy beside the old content,
// then the new content really moved there.
func TestPlacedCopyLoadsAsInPlace(t *testing.T) {
	const logo, containerfile = "branding:\n  logo: logo.svg\n", "sandbox:\n  containerfile: "
	svg := func(name string) string { return "<svg><!-- " + name + " --></svg>" }
	plugin := func(name string) string {
		return `{"$schema":"` + PluginManifestSchema + `","name":"` + name + `","version":"1.0.0","description":"d"}`
	}
	type tree map[string]string // "->x" is a symlink; @ is the box, "" a file taken away
	for name, tc := range map[string]struct {
		old, next, box tree // the folder before, what the commit changes, files elsewhere
		starts         bool
		plugin         string // the plugin the load must find
		doubt          bool
	}{
		"absolute link":                          {next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/a/x.svg", "a/x.svg": svg("x")}, starts: true},
		"absolute link, target gone":             {old: tree{"a/x.svg": svg("old")}, next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/a/x.svg", "a/x.svg": ""}},
		"absolute link, target now a directory":  {old: tree{"a": svg("old")}, next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/a", "a": "", "a/x": "x"}},
		"through the configured path":            {next: tree{"manifest.yaml": logo, "logo.svg": "->@/alias/live/a.svg", "a.svg": svg("x")}, starts: true},
		"through a link to a directory":          {next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/d/x.svg", "d": "->@/live/a/b", "a/b/x.svg": svg("x")}, starts: true},
		"up from a linked directory":             {old: tree{"x.svg": svg("old")}, next: tree{"manifest.yaml": logo, "logo.svg": "->d/../x.svg", "d": "->a/b", "a/b/k": "k", "a/x.svg": svg("x"), "x.svg": ""}, starts: true},
		"up from a file":                         {next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/f/../x.svg", "f": "f", "x.svg": svg("x")}},
		"through a file elsewhere":               {next: tree{"manifest.yaml": logo, "logo.svg": "->@/etc/l", "x.svg": svg("x")}, box: tree{"etc/l": "->@/live/x.svg"}, starts: true},
		"out and back in":                        {next: tree{"manifest.yaml": logo, "logo.svg": "->../live/x.svg", "x.svg": svg("x")}, starts: true},
		"to a file outside":                      {next: tree{"manifest.yaml": logo, "logo.svg": "->../shared/x.svg"}, box: tree{"shared/x.svg": svg("x")}},
		"a loop, no link before":                 {old: tree{"logo.svg": svg("old")}, next: tree{"manifest.yaml": logo, "logo.svg": "->@/live/logo.svg"}},
		"manifest, absolute link":                {old: tree{"m.yaml": "brandng: {}\n"}, next: tree{"manifest.yaml": "->@/live/m.yaml", "m.yaml": "branding: {}\n"}, starts: true},
		"manifest, absolute link, bad":           {old: tree{"m.yaml": "branding: {}\n"}, next: tree{"manifest.yaml": "->@/live/m.yaml", "m.yaml": "brandng: {}\n"}},
		"to a directory outside":                 {next: tree{"manifest.yaml": containerfile + "sandbox/C\n", "sandbox": "->../shared"}, box: tree{"shared/C": "FROM x\n"}, starts: true},
		"containerfile outside":                  {next: tree{"manifest.yaml": containerfile + "../shared/C\n"}, box: tree{"shared/C": "FROM x\n"}, starts: true},
		"containerfile outside, missing":         {next: tree{"manifest.yaml": containerfile + "../shared/C\n"}},
		"containerfile out and back in":          {next: tree{"manifest.yaml": containerfile + "../live/C\n", "C": "FROM x\n"}, starts: true},
		"plugin root, absolute":                  {old: tree{"p/n/plugin.json": plugin("old")}, next: tree{"manifest.yaml": "plugin_roots: ['@/live/p']\n", "p/n/plugin.json": plugin("new")}, starts: true, plugin: "new"},
		"plugin root, a variable":                {old: tree{"p/n/plugin.json": plugin("old")}, next: tree{"manifest.yaml": "plugin_roots: ['${FLEET_CLIENT_CONFIG_DIR}/p']\n", "p/n/plugin.json": plugin("new")}, starts: true, plugin: "new"},
		"plugin root, outside":                   {next: tree{"manifest.yaml": "plugin_roots: ['../shared']\n"}, box: tree{"shared/n/plugin.json": plugin("site")}, starts: true, plugin: "site"},
		"plugin root outside that leads back in": {next: tree{"manifest.yaml": "plugin_roots: ['@/shared']\n", "p/plugin.json": plugin("new")}, box: tree{"shared/n": "->@/live/p"}, starts: true, plugin: "-", doubt: true},
		"directory outside that leads back in":   {next: tree{"manifest.yaml": containerfile + "s/d/C\n", "s": "->@/shared", "C": "FROM x\n"}, box: tree{"shared/d": "->../other", "other/C": "->@/live/C"}, starts: false, plugin: "-", doubt: true},
		"directory that holds the folder":        {next: tree{"manifest.yaml": "branding: {}\n", "up": "->.."}, starts: true, doubt: true},
	} {
		t.Run(name, func(t *testing.T) {
			box, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			live, tmp := filepath.Join(box, "live"), filepath.Join(box, "tmp", "copy")
			put := func(dir string, files tree) {
				t.Helper()
				for file, body := range files { // first what goes
					if body == "" {
						_ = os.RemoveAll(filepath.Join(dir, file))
					}
				}
				for file, body := range files {
					path := filepath.Join(dir, file)
					body = strings.ReplaceAll(body, "@/", box+"/")
					if body == "" {
						continue
					}
					_ = os.Remove(path)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if to, link := strings.CutPrefix(body, "->"); link {
						err = os.Symlink(to, path)
					} else {
						err = os.WriteFile(path, []byte(body), 0o600)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			put(live, tree{"manifest.yaml": "branding: {}\n"})
			put(live, tc.old)
			put(box, tree{"alias": "->@/"})
			put(box, tc.box)
			configured := filepath.Join(box, "alias", "live")
			t.Setenv("FLEET_CLIENT_CONFIG_DIR", configured)
			t.Setenv("FLEET_DATA_DIR", t.TempDir())
			t.Setenv("FLEET_ENV_FILE", "")
			if err := os.MkdirAll(filepath.Dir(tmp), 0o700); err != nil {
				t.Fatal(err)
			}
			cp := func(from, to string) string {
				t.Helper()
				if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				return to
			}
			put(cp(live, tmp), tc.next)
			next := cp(tmp, filepath.Join(box, "tmp", "next"))
			plugins := func(b *Bundle) string {
				if b == nil || len(b.Plugins) == 0 {
					return ""
				}
				return b.Plugins[0].Name
			}

			before, err := exec.Command("sh", "-c", `find "$1" -printf '%p %l\n' | sort`, "sh", live).Output()
			if err != nil {
				t.Fatal(err)
			}
			placed, err := PlaceCopy(tmp, configured)
			if err != nil {
				t.Fatal(err)
			}
			got, doubts, gotErr := placed.Load()
			if after, _ := exec.Command("sh", "-c", `find "$1" -printf '%p %l\n' | sort`, "sh", live).Output(); string(after) != string(before) {
				t.Errorf("the folder changed:\n%s\n%s", before, after)
			}
			if (len(doubts) > 0) != tc.doubt {
				t.Errorf("doubts %q, want some: %v", doubts, tc.doubt)
			}
			if err := os.RemoveAll(live); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, live); err != nil {
				t.Fatal(err)
			}
			want, wantErr := Load(configured)
			if tc.doubt {
				return
			}
			if (wantErr == nil) != tc.starts || plugins(want) != tc.plugin {
				t.Fatalf("fixture: in place it starts: %v (plugin %q), want %v (%q)", wantErr, plugins(want), tc.starts, tc.plugin)
			}
			if (gotErr == nil) != tc.starts || plugins(got) != tc.plugin {
				t.Errorf("the copy: %v (plugin %q), in place: %v (%q)", gotErr, plugins(got), wantErr, plugins(want))
			}
		})
	}
}

// PlaceCopy rewrites links, so it must not take a checkout for a copy.
func TestPlaceCopyRefusesACheckout(t *testing.T) {
	t.Parallel()
	live, clone := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(live, "sub")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{live, clone, inside, filepath.Dir(live)} {
		if _, err := PlaceCopy(dir, live); err == nil {
			t.Errorf("%s was taken for a copy of %s", dir, live)
		}
	}
}
