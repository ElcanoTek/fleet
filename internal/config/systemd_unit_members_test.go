// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package config

import (
	"reflect"
	"testing"
)

// What systemctl prints is quoted for a shell, and UnsetEnvironment= comes last:
// after the files, and over the service manager's own environment.
func TestUnitEnvUnsetAndInherited(t *testing.T) {
	show := `LoadState=loaded
Environment=HOME=/var/lib/fleet "GREETING=hello there \"you\"" $'TABBED=a\tb' EMPTY= KEPT=1
EnvironmentFiles=/etc/fleet/extra env (ignore_errors=yes)
UnsetEnvironment=PLAIN PAIR=gone KEPT=2 LANG "SPACED=a b"
`
	u := UnitEnvFromSystemctl("fleet.service", show, func(p string) ([]byte, error) {
		return map[string][]byte{"/etc/fleet/extra env": []byte("PLAIN=x\nPAIR=gone\nSPACED=a b\nFILE=y\n")}[p], nil
	})
	u.Inherit("LANG=C.UTF-8\nPAIR=other\nEMPTY=no\nMANAGER=$'c\\td'\nQUOTED=\"e f\"\n")
	want := map[string]string{"HOME": "/var/lib/fleet", "GREETING": `hello there "you"`, "TABBED": "a\tb", "EMPTY": "", "KEPT": "1", "FILE": "y",
		"MANAGER": "c\td", "QUOTED": "e f"}
	if !reflect.DeepEqual(u.Env, want) {
		t.Fatalf("got %q, want %q", u.Env, want)
	}
	if !u.Unset["PLAIN"] || u.Unset["PAIR"] || u.Origin["MANAGER"] != SourceManager {
		t.Fatalf("unset %v, origin %v", u.Unset, u.Origin)
	}
}

// TestEnvironmentFilesMembers — every EnvironmentFiles member is kept, whether
// systemctl prints one line per file or several members on one line.
func TestEnvironmentFilesMembers(t *testing.T) {
	cases := map[string][]string{
		"/etc/fleet/fleet.env (ignore_errors=no)":                                          {"/etc/fleet/fleet.env"},
		"/etc/fleet/fleet.env (ignore_errors=no) /etc/fleet/extra.env (ignore_errors=yes)": {"/etc/fleet/fleet.env", "/etc/fleet/extra.env"},
		"-/etc/fleet/opt.env": {"/etc/fleet/opt.env"},
		"":                    nil,
	}
	for in, want := range cases {
		if got := environmentFilesMembers(in); !reflect.DeepEqual(got, want) {
			t.Errorf("environmentFilesMembers(%q) = %q, want %q", in, got, want)
		}
	}

	show := "LoadState=loaded\nEnvironmentFiles=/a.env (ignore_errors=no) /b.env (ignore_errors=yes)\n"
	files := map[string]string{"/a.env": "FLEET_A=1\n", "/b.env": "FLEET_B=2\n"}
	u := UnitEnvFromSystemctl("fleet.service", show, func(p string) ([]byte, error) { return []byte(files[p]), nil })
	if u == nil || u.Env["FLEET_A"] != "1" || u.Env["FLEET_B"] != "2" {
		t.Fatalf("both env files must be read, got %+v", u)
	}
}
