// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestPluralShellLib pins scripts/lib/plural.sh, the shell twin of
// internal/plural the scripts print their counts with (QA #2102): the noun
// agrees with the count at 0, 1 and more, an irregular plural is given, and
// plural_word picks a verb.
func TestPluralShellLib(t *testing.T) {
	lib := filepath.Join(repoRoot(t), "scripts", "lib", "plural.sh")
	for _, tc := range []struct {
		call, want string
	}{
		{`plural 0 commit`, "0 commits"},
		{`plural 1 commit`, "1 commit"},
		{`plural 2 commit`, "2 commits"},
		{`plural 1 "dead link"`, "1 dead link"},
		{`plural 3 "dead link"`, "3 dead links"},
		{`plural 1 entry entries`, "1 entry"},
		{`plural 2 entry entries`, "2 entries"},
		{`plural 10 entry entries`, "10 entries"},
		{`plural_word 1 looks look`, "looks"},
		{`plural_word 2 looks look`, "look"},
		{`plural_word 0 was were`, "were"},
		// In a sentence, as the scripts call it.
		{`echo "is $(plural 1 commit) behind"`, "is 1 commit behind\n"},
		{`n=4; echo "$(plural "$n" link) $(plural_word "$n" looks look) dead"`, "4 links look dead\n"},
	} {
		out, err := exec.Command("bash", "-c", `set -euo pipefail; . "$1"; `+tc.call, "_", lib).CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v\n%s", tc.call, err, out)
			continue
		}
		if string(out) != tc.want {
			t.Errorf("%s = %q, want %q", tc.call, out, tc.want)
		}
	}
}
