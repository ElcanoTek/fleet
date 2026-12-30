// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/deployfiles"
	"github.com/ElcanoTek/fleet/internal/procgroup"
	"github.com/ElcanoTek/fleet/internal/version"
)

const extractDeployUsage = `fleet extract-deploy — write the operator files embedded in this binary to disk

  fleet extract-deploy [--check] <dir>

Writes this release's operator scripts (update, doctor, bootstrap, sandbox
build), systemd units, login banner and generic client bundle to <dir>, which a
box keeps at ` + deployfiles.DefaultDir + `. The tree is staged beside <dir> and
swapped in with one rename. <dir> must be absent, empty, or a tree this command
wrote; a symlink, a path with "..", or a location another user can write to is
refused. fleet update and fleet bootstrap run this for you.

  --check   write nothing: compare <dir> with this binary's files. Exit 1 and
            name the first difference when they do not match
`

func cmdExtractDeploy(argv []string) int {
	flags := flag.NewFlagSet("extract-deploy", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, extractDeployUsage) }
	checkOnly := flags.Bool("check", false, "compare only")
	if err := flags.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 1 {
		fmt.Fprint(os.Stderr, extractDeployUsage)
		return 2
	}
	dir := flags.Arg(0)
	if *checkOnly {
		diff, err := deployfiles.Check(dir)
		if err != nil {
			return errf(1, "extract-deploy --check %s: %v", dir, err)
		}
		if diff != "" {
			return errf(1, "%s does not match fleet %s: %s", dir, version.Version(), diff)
		}
		fmt.Printf("%s matches fleet %s\n", dir, version.Version())
		return 0
	}
	got, err := deployfiles.Extract(dir)
	if err != nil {
		return errf(5, "extract-deploy: %v — nothing was changed", err)
	}
	fmt.Println(got)
	return 0
}

// toolRoots lists the trees that may hold scripts/ and deploy/, best first:
//
//  1. FLEET_ROOT, an explicit choice;
//  2. the directory of the running binary: `./fleet` built in a checkout runs
//     that checkout's scripts;
//  3. the box's extracted tree (/usr/local/lib/fleet);
//  4. the working directory (`go run`, tests);
//  5. <binary dir>/src, the source checkout boxes had before ADR-0132.
//
// The extracted tree comes before the working directory on purpose: `sudo
// fleet update` must not run whatever scripts/ the current directory holds.
func toolRoots() []string {
	var roots []string
	if root := strings.TrimSpace(envreg.Get("FLEET_ROOT")); root != "" {
		roots = append(roots, root)
	}
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
		roots = append(roots, exeDir)
	}
	roots = append(roots, deployfiles.Dir(), ".")
	if exeDir != "" {
		roots = append(roots, filepath.Join(exeDir, "src"))
	}
	return roots
}

// noScript is the message for a box whose operator files are gone.
func noScript(name string) string {
	return fmt.Sprintf("scripts/%s not found — put this release's operator files back with: sudo fleet extract-deploy %s", name, deployfiles.Dir())
}

// systemStateDir is where bootstrap.sh and update.sh keep their state
// (scripts/lib/deploy.sh). A var for tests.
var systemStateDir = "/etc/fleet/state"

// operatorStateDir resolves that directory as scripts/lib/deploy.sh does:
// FLEET_STATE_DIR, the system one, else the .fleet-state an older release kept
// in the tree it ran from. "" when there is none.
func operatorStateDir() string {
	if v := strings.TrimSpace(envreg.Get("FLEET_STATE_DIR")); v != "" {
		return v
	}
	candidates := []string{systemStateDir}
	for _, root := range toolRoots() {
		candidates = append(candidates, filepath.Join(root, ".fleet-state"))
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			return c
		}
	}
	return ""
}

// refreshDeployTree makes the extracted tree the LIVE binary's own after a
// manual rollback, so the restored fleet does not run the newer release's
// scripts. Best effort: the rollback itself is done. A box that keeps no
// extracted tree is left alone, and a binary from before `extract-deploy`
// cannot write one, which is said.
func refreshDeployTree(ctx context.Context, live string) {
	dir := deployfiles.Dir()
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return
	}
	// Also when ctx ended: the binary was swapped and restarted regardless.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, live, "extract-deploy", dir) //nolint:gosec // G204: the live binary the rollback just restored and started.
	procgroup.Detach(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s still holds the newer release's operator files (%s could not replace them: %v %s)\n", dir, live, err, firstLine(string(out)))
		fmt.Fprintf(os.Stderr, "  they still work; to update from here run: sudo bash %s\n", filepath.Join(dir, "scripts", "update.sh"))
		return
	}
	fmt.Fprintf(os.Stderr, "operator files in %s are the restored release's again\n", dir)
}
