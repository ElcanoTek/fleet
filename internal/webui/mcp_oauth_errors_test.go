// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package webui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// packageFiles parses every non-test .go file of this package.
func packageFiles(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	return fset, files
}

// inFuncs calls visit for every node of f with the name of the function
// declaration it sits in ("" outside any).
func inFuncs(f *ast.File, visit func(fn string, n ast.Node)) {
	for _, decl := range f.Decls {
		name := ""
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if n != nil {
				visit(name, n)
			}
			return true
		})
	}
}

// Settings → Connections words each ?error= code the callback writes
// (FLEET_ERRORS, web/src/app/settings/connections/oauthCallbackError.ts); a
// code that map lacks would reach the page with no sentence of its own. So:
//   - ?error= is written in one function, connectionsErrorRedirect, which
//     only failConnection (fleet's codes, clamped to mcpOAuthErrors) and
//     providerRefusedConnection (a provider's code, clamped to a code's
//     shape) call;
//   - every mcpOAuthError is a constant of the declared block, listed in
//     mcpOAuthErrors, not a conversion written in place;
//   - mcpOAuthErrors and the page's FLEET_ERRORS keys are the same set.
func TestMCPOAuthErrorsWorded(t *testing.T) {
	fset, files := packageFiles(t)
	writesError := regexp.MustCompile(`[?&]error=`)
	var declared []string
	for name, f := range files {
		inFuncs(f, func(fn string, n ast.Node) {
			at := func() string { return fmt.Sprintf("%s:%d", name, fset.Position(n.Pos()).Line) }
			switch n := n.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING && writesError.MatchString(n.Value) && fn != "connectionsErrorRedirect" {
					t.Errorf("%s writes ?error= itself (%s): send it through failConnection or providerRefusedConnection", at(), n.Value)
				}
			case *ast.SelectorExpr:
				if n.Sel.Name == "connectionsErrorRedirect" && fn != "failConnection" && fn != "providerRefusedConnection" {
					t.Errorf("%s calls connectionsErrorRedirect from %s: only failConnection and providerRefusedConnection may, each clamping its codes", at(), fn)
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "mcpOAuthError" {
					t.Errorf("%s converts a value to mcpOAuthError in place: declare the code in the const block and list it in mcpOAuthErrors", at())
				}
			case *ast.ValueSpec:
				if typ, ok := n.Type.(*ast.Ident); ok && typ.Name == "mcpOAuthError" {
					for _, v := range n.Values {
						if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							s, err := strconv.Unquote(lit.Value)
							if err != nil {
								t.Fatal(err)
							}
							declared = append(declared, s)
						}
					}
				}
			}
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
	matches := regexp.MustCompile(`(?m)^\s+([a-z0-9_]+): t\(`).FindAllStringSubmatch(web[start:start+end], -1)
	worded := make([]string, 0, len(matches))
	for _, m := range matches {
		worded = append(worded, m[1])
	}
	slices.Sort(worded)
	if !slices.Equal(listed, worded) {
		t.Errorf("the callback writes %v, but FLEET_ERRORS words %v: give each code a sentence there (in every catalog), and drop the ones it no longer writes", listed, worded)
	}
}

// failConnection writes only the codes mcpOAuthErrors lists: one it does not
// list (a new branch's code, not yet worded by the page) is written as
// authorization_failed, which the page words.
func TestFailConnectionClampsToListedCodes(t *testing.T) {
	e := newTestEnv(t, withOrigin(testOrigin))
	for code, want := range map[mcpOAuthError]string{
		mcpOAuthBackendUnreachable: "backend_unreachable",
		mcpOAuthDisabled:           "remote_mcp_disabled",
		"state_too_long":           "authorization_failed",
		"":                         "authorization_failed",
	} {
		rec := httptest.NewRecorder()
		e.g.failConnection(rec, req("GET", "/api/oauth/mcp/callback", ""), code)
		if got := rec.Header().Get("Location"); got != testOrigin+"/settings/connections?error="+want {
			t.Errorf("failConnection(%q): Location %q, want ?error=%s", code, got, want)
		}
		if rec.Code != http.StatusTemporaryRedirect {
			t.Errorf("failConnection(%q): status %d", code, rec.Code)
		}
	}
}

// The same holds for the sign-in page: every /login?e= code the gateway
// writes has a message in login-card.tsx's errorCodeToMessage, which
// otherwise falls back to a bare "Could not sign in.". The codes are read
// from the source: a /login?e=<code> literal in any file, and the literal
// argument of handleLogin's back(…) (auth.go) and handleOIDCCallback's
// fail(…) (oidc.go). A code reaching /login?e= through a variable cannot be
// read that way, so the check fails on one: outside the two closures that
// take the code, /login?e= is never joined to a value, and back and fail
// are only called with a literal.
func TestLoginErrorCodesWorded(t *testing.T) {
	literal := regexp.MustCompile(`/login\?e=([a-z0-9_]+)`)
	joined := regexp.MustCompile(`/login\?e="\s*\+`)
	closure := regexp.MustCompile(`^\s*(?:back|fail) := func\(code string\)`)
	callers := map[string]string{"auth.go": "back", "oidc.go": "fail"}
	var written []string
	add := func(code string) {
		if !slices.Contains(written, code) {
			written = append(written, code)
		}
	}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var call, anyCall *regexp.Regexp
		if fn, ok := callers[name]; ok {
			call = regexp.MustCompile(`\b` + fn + `\("([a-z0-9_]+)"\)`)
			anyCall = regexp.MustCompile(`\b` + fn + `\(`)
		}
		// closeAt is the line that ends the closure being read ("" outside
		// one): its indentation, then "}".
		closeAt := ""
		for i, line := range strings.Split(string(src), "\n") {
			for _, m := range literal.FindAllStringSubmatch(line, -1) {
				add(m[1])
			}
			inClosure := closeAt != ""
			if closure.MatchString(line) {
				inClosure = true
				if strings.HasSuffix(strings.TrimSpace(line), "{") {
					closeAt = line[:len(line)-len(strings.TrimLeft(line, "\t "))] + "}"
				}
			} else if line == closeAt {
				closeAt = ""
			}
			if joined.MatchString(line) && !inClosure {
				t.Errorf("%s:%d joins a value to /login?e=: write the code as a literal so this check can read it", name, i+1)
			}
			if call == nil || inClosure {
				continue
			}
			literals := call.FindAllStringSubmatch(line, -1)
			for _, m := range literals {
				add(m[1])
			}
			if len(anyCall.FindAllString(line, -1)) != len(literals) {
				t.Errorf("%s:%d calls %s with something other than a code literal: write the code as a literal so this check can read it", name, i+1, callers[name])
			}
		}
	}
	if len(written) < 5 {
		t.Fatalf("found only %v as /login?e= codes: inspect the extractor", written)
	}
	card, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "login", "login-card.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	worded := map[string]bool{}
	for _, m := range regexp.MustCompile(`code === "([a-z0-9_]+)"`).FindAllStringSubmatch(string(card), -1) {
		worded[m[1]] = true
	}
	for _, code := range written {
		if !worded[code] {
			t.Errorf("the gateway sends /login?e=%s, which login-card.tsx's errorCodeToMessage does not word", code)
		}
	}
}
