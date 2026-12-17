// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/tools"
)

// removedToolTextRoots are the trees whose files the model reads as
// instructions: the built-in skills (shipped in the binary) and the generic
// default bundle's system prompts, personas, protocols and skills.
var removedToolTextRoots = []string{
	"internal/clientconfig/builtin_skills",
	"config/default/system_prompts",
	"config/default/personas",
	"config/default/protocols",
	"config/default/skills",
}

// TestSkillsAndPromptsNameNoRemovedTool — the browserbase skill went on
// telling scheduled runs to hand a live-view link over with `ask` or `notify`
// after ADR-0111 removed both tools. So no file the model reads as
// instructions (removedToolTextRoots) may name a tool in
// tools.RemovedToolNames in backticks. (`notify` as an approval mode — "the
// `notify` mode" — is a different thing and is allowed.)
func TestSkillsAndPromptsNameNoRemovedTool(t *testing.T) {
	root := repoRoot(t)
	removed := regexp.MustCompile("`(" + strings.Join(tools.RemovedToolNames(), "|") + ")`")
	notifyMode := regexp.MustCompile("`notify` (mode|entry|critical)")
	for _, dir := range removedToolTextRoots {
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			switch filepath.Ext(path) {
			case ".md", ".yaml", ".yml", ".txt":
			default:
				return nil
			}
			if d.IsDir() {
				return nil
			}
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			rel, _ := filepath.Rel(root, path)
			for i, line := range strings.Split(notifyMode.ReplaceAllString(string(b), ""), "\n") {
				if m := removed.FindString(line); m != "" {
					t.Errorf("%s:%d names %s, a tool ADR-0111 removed", rel, i+1, m)
				}
			}
			return nil
		})
		if err != nil {
			t.Errorf("walk %s: %v", dir, err)
		}
	}
}
