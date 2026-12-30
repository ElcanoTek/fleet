package admincli

import (
	"reflect"
	"testing"
)

func TestParseUnitEnvironment(t *testing.T) {
	t.Parallel()
	got := parseUnitEnvironment(`HOME=/var/lib/fleet "GREETING=hello there \"you\"" $'TABBED=a\tb' EMPTY=`)
	want := map[string]string{"HOME": "/var/lib/fleet", "GREETING": `hello there "you"`, "TABBED": "a\tb", "EMPTY": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	files := parseUnitEnvironmentFiles("/etc/fleet/fleet.env (ignore_errors=no)\n/etc/fleet/extra env (ignore_errors=yes)\n")
	if !reflect.DeepEqual(files, []string{"/etc/fleet/fleet.env", "/etc/fleet/extra env"}) {
		t.Fatalf("files %q", files)
	}
	if n := len(parseUnitEnvironment("")) + len(parseUnitEnvironmentFiles("")); n != 0 {
		t.Fatalf("an absent unit gave %d entries", n)
	}
}
