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
// (FLEET_ERRORS, web/src/app/settings/connections/connectionCallbackError.ts); a
// code that map lacks would reach the page with no sentence of its own. So:
//   - a string literal holding ?error= appears in one function,
//     connectionsErrorRedirect, which only failConnection (fleet's codes,
//     clamped to mcpOAuthErrors) and providerRefusedConnection (a
//     provider's code, clamped to a code's shape) call. It reads literals: a
//     URL built with url.Values, or from a value made elsewhere, is not seen;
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

	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "settings", "connections", "connectionCallbackError.ts"))
	if err != nil {
		t.Fatal(err)
	}
	web := string(src)
	start := strings.Index(web, "const FLEET_ERRORS")
	if start < 0 {
		t.Fatal("connectionCallbackError.ts: no `const FLEET_ERRORS` map")
	}
	end := strings.Index(web[start:], "\n};")
	if end < 0 {
		t.Fatal("connectionCallbackError.ts: FLEET_ERRORS has no closing `};`")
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
// from the package's syntax, not its text (a comment does not count): a
// string literal, or a + of literals and string constants, holding
// /login?e=<code>, and the argument of handleLogin's back(…) (auth.go) and
// handleOIDCCallback's fail(…) (oidc.go), the two closures that take a code
// and join it to /login?e=. A code reaching /login? any other way cannot be
// read like that, so the check fails on one: a /login? literal joined to a
// value outside those two closures, or formatted with fmt, and a call to back
// or fail with anything but a literal or a string constant. A URL built from
// url.Values, or from a value made elsewhere, is not seen.
func TestLoginErrorCodesWorded(t *testing.T) {
	fset, files := packageFiles(t)
	consts := stringConsts(files)
	closures := map[string]string{"auth.go": "back", "oidc.go": "fail"}
	var written []string
	for name, f := range files {
		r := &loginCodeReader{t: t, fset: fset, file: name, consts: consts, written: &written}
		if r.closure = closures[name]; r.closure != "" {
			r.bodies = closureBodies(f, r.closure)
		}
		ast.Inspect(f, r.visit)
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

// loginErrorCode is a code in a /login? URL.
var loginErrorCode = regexp.MustCompile(`[?&]e=([a-z0-9_]*)`)

// loginCodeReader collects the /login?e= codes one file writes, for
// TestLoginErrorCodesWorded, and fails on a code it cannot read.
type loginCodeReader struct {
	t       *testing.T
	fset    *token.FileSet
	file    string
	consts  map[string]string
	closure string         // the file's closure that takes a code: back or fail
	bodies  []*ast.FuncLit // that closure's definitions
	written *[]string
}

func (r *loginCodeReader) at(n ast.Node) string {
	return fmt.Sprintf("%s:%d", r.file, r.fset.Position(n.Pos()).Line)
}

func (r *loginCodeReader) add(n ast.Node, code string) {
	if code == "" {
		r.t.Errorf("%s writes /login?e= with no code", r.at(n))
	} else if !slices.Contains(*r.written, code) {
		*r.written = append(*r.written, code)
	}
}

func (r *loginCodeReader) read(n ast.Node, s string) {
	if strings.Contains(s, "/login?") {
		for _, m := range loginErrorCode.FindAllStringSubmatch(s, -1) {
			r.add(n, m[1])
		}
	}
}

func (r *loginCodeReader) inClosure(n ast.Node) bool {
	for _, fn := range r.bodies {
		if n.Pos() >= fn.Pos() && n.End() <= fn.End() {
			return true
		}
	}
	return false
}

func (r *loginCodeReader) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			r.join(n)
			return false
		}
	case *ast.BasicLit:
		if s, ok := stringLiteral(n); ok {
			r.read(n, s)
		}
	case *ast.CallExpr:
		r.call(n)
	}
	return true
}

// join reads a + of strings: as one value when every part is a literal or a
// string constant, and otherwise fails on a /login? literal in it, unless it
// is in the closure whose job is joining the code.
func (r *loginCodeReader) join(n *ast.BinaryExpr) {
	parts := addOperands(n)
	if s, ok := foldStrings(parts, r.consts); ok {
		r.read(n, s)
		return
	}
	for _, part := range parts {
		s, ok := stringLiteral(part)
		if !ok {
			ast.Inspect(part, r.visit)
		} else if strings.Contains(s, "/login?") && !r.inClosure(n) {
			r.t.Errorf("%s joins a value to %q: write the code as a literal so this check can read it", r.at(n), s)
		}
	}
}

// call fails on a /login? format string given to fmt, and reads the code a
// call to the file's closure passes, which must be a literal or a constant.
func (r *loginCodeReader) call(n *ast.CallExpr) {
	if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" {
			for _, arg := range n.Args {
				if s, ok := stringLiteral(arg); ok && strings.Contains(s, "/login?") {
					r.t.Errorf("%s formats %q with fmt: write the code as a literal so this check can read it", r.at(n), s)
				}
			}
		}
	}
	id, ok := n.Fun.(*ast.Ident)
	if !ok || r.closure == "" || id.Name != r.closure {
		return
	}
	code, ok := "", len(n.Args) == 1
	if ok {
		code, ok = stringLiteral(n.Args[0])
		if arg, isIdent := n.Args[0].(*ast.Ident); !ok && isIdent {
			code, ok = r.consts[arg.Name]
		}
	}
	if !ok {
		r.t.Errorf("%s calls %s with something other than a code literal: write the code as a literal so this check can read it", r.at(n), r.closure)
		return
	}
	r.add(n, code)
}

// closureBodies is each func literal f assigns to name (name := func…).
func closureBodies(f *ast.File, name string) []*ast.FuncLit {
	var bodies []*ast.FuncLit
	ast.Inspect(f, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
			if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name == name {
				if fn, ok := as.Rhs[0].(*ast.FuncLit); ok {
					bodies = append(bodies, fn)
				}
			}
		}
		return true
	})
	return bodies
}

// stringLiteral is the value of a string literal.
func stringLiteral(n ast.Node) (string, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// stringConsts maps each string constant the files declare with a literal to
// its value.
func stringConsts(files map[string]*ast.File) map[string]string {
	consts := map[string]string{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if decl, ok := n.(*ast.GenDecl); ok && decl.Tok == token.CONST {
				for _, spec := range decl.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if s, ok := stringLiteral(vs.Values[i]); ok {
								consts[name.Name] = s
							}
						}
					}
				}
			}
			return true
		})
	}
	return consts
}

// addOperands is the operands of a chain of +, in order.
func addOperands(e ast.Expr) []ast.Expr {
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.ADD {
		return append(addOperands(b.X), addOperands(b.Y)...)
	}
	if p, ok := e.(*ast.ParenExpr); ok {
		return addOperands(p.X)
	}
	return []ast.Expr{e}
}

// foldStrings is the string parts makes when every one is a string literal
// or a string constant.
func foldStrings(parts []ast.Expr, consts map[string]string) (string, bool) {
	var b strings.Builder
	for _, part := range parts {
		if s, ok := stringLiteral(part); ok {
			b.WriteString(s)
		} else if id, ok := part.(*ast.Ident); ok && consts[id.Name] != "" {
			b.WriteString(consts[id.Name])
		} else {
			return "", false
		}
	}
	return b.String(), true
}
