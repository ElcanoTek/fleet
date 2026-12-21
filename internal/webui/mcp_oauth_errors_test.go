// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Settings → Connections words each ?error= code the callback writes
// (FLEET_ERRORS, web/src/app/settings/connections/oauthCallbackError.ts); a
// code that map lacks would reach the page with no sentence of its own. So
// every mcpOAuthError declared in this package is listed in mcpOAuthErrors,
// and that list and the map's keys are the same set.
func TestMCPOAuthErrorsWorded(t *testing.T) {
	var declared []string
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if typ, ok := spec.Type.(*ast.Ident); !ok || typ.Name != "mcpOAuthError" {
				return true
			}
			for _, v := range spec.Values {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					declared = append(declared, s)
				}
			}
			return true
		})
	}
	listed := make([]string, 0, len(mcpOAuthErrors))
	for _, code := range mcpOAuthErrors {
		listed = append(listed, string(code))
	}
	slices.Sort(declared)
	slices.Sort(listed)
	if !slices.Equal(declared, listed) {
		t.Errorf("mcpOAuthError constants %v, but mcpOAuthErrors lists %v: list every code the callback can write", declared, listed)
	}

	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "settings", "connections", "oauthCallbackError.ts"))
	if err != nil {
		t.Fatal(err)
	}
	web := string(src)
	start := strings.Index(web, "const FLEET_ERRORS")
	if start < 0 {
		t.Fatal("oauthCallbackError.ts: no `const FLEET_ERRORS` map")
	}
	end := strings.Index(web[start:], "\n};")
	if end < 0 {
		t.Fatal("oauthCallbackError.ts: FLEET_ERRORS has no closing `};`")
	}
	matches := regexp.MustCompile(`(?m)^\s+([a-z_]+): t\(`).FindAllStringSubmatch(web[start:start+end], -1)
	worded := make([]string, 0, len(matches))
	for _, m := range matches {
		worded = append(worded, m[1])
	}
	slices.Sort(worded)
	if !slices.Equal(listed, worded) {
		t.Errorf("the callback writes %v, but FLEET_ERRORS words %v: give each code a sentence there (in every catalog), and drop the ones it no longer writes", listed, worded)
	}
}

// The same holds for the sign-in page: every /login?e= code the password and
// SSO handlers write has a message in login-card.tsx's errorCodeToMessage,
// which otherwise falls back to a bare "Could not sign in.".
func TestLoginErrorCodesWorded(t *testing.T) {
	codeRe := regexp.MustCompile(`\b(?:back|fail)\("([a-z_]+)"\)|/login\?e=([a-z_]+)`)
	var written []string
	for _, name := range []string{"auth.go", "oidc.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range codeRe.FindAllStringSubmatch(string(src), -1) {
			if code := m[1] + m[2]; !slices.Contains(written, code) {
				written = append(written, code)
			}
		}
	}
	if len(written) == 0 {
		t.Fatal("found no /login?e= codes in auth.go or oidc.go")
	}
	card, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "login", "login-card.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	worded := map[string]bool{}
	for _, m := range regexp.MustCompile(`code === "([a-z_]+)"`).FindAllStringSubmatch(string(card), -1) {
		worded[m[1]] = true
	}
	for _, code := range written {
		if !worded[code] {
			t.Errorf("the gateway sends /login?e=%s, which login-card.tsx's errorCodeToMessage does not word", code)
		}
	}
}
