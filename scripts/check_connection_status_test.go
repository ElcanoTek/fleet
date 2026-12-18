// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/mcpoauth"
)

// A hosted connection that needs its user again records why in
// remote_mcp_servers.status_detail ("signed out — reconnect to use"), in
// English, and Settings → Connections shows it under the connection. The
// page translates it from the browser's message inventory, so every reason a
// row can record must be in that inventory (QA #2102, FU-75: the details
// read in English on Spanish and Portuguese pages). internal/connstatus is
// how that holds: the store writes a reason in one statement, which takes a
// connstatus.Detail, only connstatus.Detailf makes one with words, and the
// checks here read every Detailf call into the inventory and refuse any
// other mention of the column but a clear or a reviewed read.

// connstatusImport is the import path of internal/connstatus.
const connstatusImport = fleetModule + "internal/connstatus"

// connstatusDir is internal/connstatus, relative to the repository root.
var connstatusDir = filepath.FromSlash(strings.TrimPrefix(connstatusImport, fleetModule))

// connectionStatusRoots hold the Go code (and its .sql files) that can word
// or write a status detail.
var connectionStatusRoots = []string{"internal", "cmd"}

// minConnectionStatusDetails is the fewest reasons the repository words, so
// a walk that stops finding them (connstatus moved, Detailf renamed) cannot
// silently empty the inventory and its translations with it.
const minConnectionStatusDetails = 6

// connectionStatusDetails reads the format of every Detailf call in the
// non-test Go files under roots, connstatus's own included, as the browser's
// inventory spells it (addCallMessage), and lists the calls it cannot read:
// a format that is not a literal or a constant, a verb other than %d, a
// Detailf used other than as a direct call (a function value the walk cannot
// follow), connstatus imported under a name the walk does not see, and a
// Detail connstatus builds other than in Detailf.
func connectionStatusDetails(t *testing.T, packages *goPackages, roots []string) (map[string]bool, []string) {
	t.Helper()
	messages := map[string]bool{}
	var problems []string
	paths := goSourceFiles(t, packages.root, roots, connstatusImport)
	if _, err := os.Stat(filepath.Join(packages.root, connstatusDir)); err == nil && slices.ContainsFunc(roots, func(root string) bool {
		return strings.HasPrefix(connstatusDir, filepath.FromSlash(root)+string(filepath.Separator))
	}) {
		paths = append(paths, goSourceFiles(t, packages.root, []string{connstatusDir}, "")...)
	}
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(packages.root, path), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		own := filepath.Dir(path) == connstatusDir
		name := connstatusName(file)
		switch {
		case own:
		case name == "":
			continue
		case name == "_" || name == ".":
			problems = append(problems, fmt.Sprintf("%s: imports internal/connstatus as %s; import it by a name, so its Detailf calls are read into the browser's message inventory", path, name))
			continue
		}
		// The package resolves a constant declared in another of its files.
		pkg := packages.load(t, filepath.Dir(path))
		constructor := name + ".Detailf"
		if own {
			constructor = "Detailf"
		}
		problems = append(problems, detailfMisuses(file, fset, path, own, name)...)
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || callName(call) != constructor {
				return true
			}
			if problem := readDetail(t, call, pkg, constructor, messages); problem != "" {
				problems = append(problems, fmt.Sprintf("%s:%d: %s", path, fset.Position(call.Pos()).Line, problem))
			}
			return true
		})
	}
	return messages, problems
}

// readDetail adds the detail a Detailf call words to messages, or says why
// it cannot.
func readDetail(t *testing.T, call *ast.CallExpr, pkg *goPackage, constructor string, messages map[string]bool) string {
	t.Helper()
	if len(call.Args) == 0 {
		return "connstatus.Detailf with no format"
	}
	format, ok := pkg.messageTemplate(call.Args[0])
	if !ok {
		return "connstatus.Detailf's format is not a literal or a constant, so the browser's message inventory cannot read it and Settings → Connections would show it in English"
	}
	if strings.Contains(strings.NewReplacer("%%", "", "%d", "").Replace(format), "%") {
		return fmt.Sprintf("status detail %q has a verb other than %%d; a detail names its cause in its own words, and its only values are numbers", format)
	}
	if !addCallMessage(t, call, pkg, map[string]int{constructor: 0}, messages) {
		return fmt.Sprintf("status detail %q has no words of its own", format)
	}
	return ""
}

// detailfMisuses lists where file names Detailf other than to call it (a
// function value, whose calls the walk cannot follow) and, in connstatus
// itself (own), builds a Detail with words or touches its text other than in
// Detailf, String and IsZero, so no second constructor appears. name is what
// file imports connstatus as.
func detailfMisuses(file *ast.File, fset *token.FileSet, path string, own bool, name string) []string {
	isDetailf := func(expr ast.Expr) bool {
		if own {
			ident, ok := expr.(*ast.Ident)
			return ok && ident.Name == "Detailf"
		}
		selector, ok := expr.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Detailf" {
			return false
		}
		owner, ok := selector.X.(*ast.Ident)
		return ok && owner.Name == name
	}
	called := map[ast.Expr]bool{}
	var detailf *ast.FuncDecl
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.FuncDecl:
			if own && typed.Recv == nil && typed.Name.Name == "Detailf" {
				detailf = typed
				called[typed.Name] = true
			}
		case *ast.CallExpr:
			if isDetailf(typed.Fun) {
				called[typed.Fun] = true
			}
		}
		return true
	})
	var problems []string
	if own {
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && slices.Contains([]string{"Detailf", "String", "IsZero"}, function.Name.Name) {
				continue
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "text" {
					problems = append(problems, fmt.Sprintf("%s:%d: a Detail's text touched other than in Detailf, String and IsZero; Detailf is its only constructor, whose format the browser's message inventory reads", path, fset.Position(selector.Pos()).Line))
				}
				return true
			})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if expr, ok := node.(ast.Expr); ok && isDetailf(expr) && !called[expr] {
			problems = append(problems, fmt.Sprintf("%s:%d: connstatus.Detailf used other than as a direct call, so the browser's message inventory cannot read the detail it words; call it with the format", path, fset.Position(expr.Pos()).Line))
		}
		literal, ok := node.(*ast.CompositeLit)
		if !ok || !own || len(literal.Elts) == 0 {
			return true
		}
		if ident, ok := literal.Type.(*ast.Ident); ok && ident.Name == "Detail" && (detailf == nil || literal.Pos() < detailf.Pos() || literal.End() > detailf.End()) {
			problems = append(problems, fmt.Sprintf("%s:%d: a Detail built other than in Detailf, whose format the browser's message inventory reads", path, fset.Position(literal.Pos()).Line))
		}
		return true
	})
	return problems
}

// connstatusName is the name file imports internal/connstatus as, "" when it
// does not.
func connstatusName(file *ast.File) string {
	for _, spec := range file.Imports {
		if importPath, _ := strconv.Unquote(spec.Path.Value); importPath == connstatusImport {
			if spec.Name != nil {
				return spec.Name.Name
			}
			return "connstatus"
		}
	}
	return ""
}

// goSourceFiles lists, sorted and relative to root, the non-test Go files
// under roots whose text holds needle, in any case (testdata and
// node_modules skipped).
func goSourceFiles(t *testing.T, root string, roots []string, needle string) []string {
	t.Helper()
	var out []string
	needle = strings.ToLower(needle)
	for _, dir := range roots {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" || entry.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(strings.ToLower(string(data)), needle) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			out = append(out, rel)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

// statusDetailWriter is the store's one statement that writes a reason into
// remote_mcp_servers.status_detail, as "file declaration": it binds the
// connstatus.Detail it takes.
const statusDetailWriter = "internal/store/remote_mcps.go setRemoteMCPStatus"

// statusDetailReads are the reviewed mentions of status_detail that only read
// it, as "file declaration" (a .sql file's declaration is empty).
var statusDetailReads = map[string]bool{
	"internal/store/remote_mcps.go remoteMCPColumns": true, // the SELECT list
}

// legacyMigrations are frozen (ADR-0107): no file there changes, so none
// starts writing the column.
var legacyMigrations = filepath.Join("internal", "migrations", "sql", "legacy")

var (
	statusDetailMention = regexp.MustCompile(`(?i)\bstatus_detail\b`)
	// statusDetailCleared is what follows a mention that sets the column to
	// the empty string (or compares it with one), the value ending there.
	statusDetailCleared = regexp.MustCompile(`^"?\s*=\s*''\s*(?:$|[,;)"` + "`" + `]|(?i:where|returning)\b)`)
	// rowInsert is an INSERT into remote_mcp_servers that names no columns,
	// so writes status_detail without naming it.
	rowInsert  = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:[\w$]+\.)?"?remote_mcp_servers"?\s+(?:values|select|default|table)\b`)
	sqlComment = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
)

// TestConnectionStatusDetailWrites fails on a mention of
// remote_mcp_servers.status_detail, in a non-test Go string or a .sql file
// (migrations included, the frozen sql/legacy not), that is not one of: a
// clear (the column set to the empty string), the one statement in
// statusDetailWriter, or a reviewed read in statusDetailReads. A reason
// written any other way would reach Settings → Connections in English
// whatever the interface language.
func TestConnectionStatusDetailWrites(t *testing.T) {
	problems, writes := statusDetailWriteProblems(t, repoRoot(t), connectionStatusRoots, statusDetailReads)
	for _, problem := range problems {
		t.Error(problem)
	}
	if writes != 1 {
		t.Errorf("%s mentions status_detail %d times, want 1", statusDetailWriter, writes)
	}
}

// statusDetailWriteProblems lists each mention of status_detail under roots
// that is not a clear, statusDetailWriter's or one of reads, and counts
// statusDetailWriter's.
func statusDetailWriteProblems(t *testing.T, root string, roots []string, reads map[string]bool) ([]string, int) {
	t.Helper()
	var problems []string
	writes := 0
	check := func(rel, declaration, text string, line int) {
		where := func(offset int) string {
			return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), line+strings.Count(text[:offset], "\n"))
		}
		for _, at := range rowInsert.FindAllStringIndex(text, -1) {
			problems = append(problems, where(at[0])+": an INSERT into remote_mcp_servers without a column list writes status_detail; name the columns, and leave status_detail to its default (the empty string)")
		}
		key := filepath.ToSlash(rel) + " " + declaration
		for _, at := range statusDetailMention.FindAllStringIndex(text, -1) {
			switch {
			case statusDetailCleared.MatchString(text[at[1]:]):
			case key == statusDetailWriter:
				writes++
			case reads[key]:
			default:
				problems = append(problems, fmt.Sprintf("%s: mentions status_detail. Only setRemoteMCPStatus (internal/store), which takes a connstatus.Detail, writes a reason there, so Settings → Connections can show it in the interface language; elsewhere set it to ''. If this only reads the column, add %q to statusDetailReads", where(at[0]), key))
			}
		}
	}
	for _, dir := range roots {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() && (entry.Name() == "testdata" || entry.Name() == "node_modules" || rel == legacyMigrations) {
				return filepath.SkipDir
			}
			isSQL, isGo := strings.HasSuffix(path, ".sql"), strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
			if entry.IsDir() || (!isSQL && !isGo) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lower := strings.ToLower(string(data))
			if !strings.Contains(lower, "status_detail") && !strings.Contains(lower, "remote_mcp_servers") {
				return nil
			}
			if isSQL {
				// A comment is blanked, its line breaks kept.
				check(rel, "", sqlComment.ReplaceAllStringFunc(string(data), func(comment string) string {
					return strings.Repeat("\n", strings.Count(comment, "\n"))
				}), 1)
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, data, 0) // comments dropped
			if err != nil {
				return err
			}
			for _, declaration := range file.Decls {
				name := declName(declaration)
				tags := map[ast.Node]bool{} // struct tags are not SQL
				ast.Inspect(declaration, func(node ast.Node) bool {
					if field, ok := node.(*ast.Field); ok && field.Tag != nil {
						tags[field.Tag] = true
					}
					if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING && !tags[literal] {
						check(rel, name, literal.Value, fset.Position(literal.Pos()).Line)
					}
					return true
				})
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	slices.Sort(problems)
	return problems, writes
}

// declName is a top-level declaration's name: a function's, or a const or
// var group's first.
func declName(declaration ast.Decl) string {
	switch typed := declaration.(type) {
	case *ast.FuncDecl:
		return typed.Name.Name
	case *ast.GenDecl:
		for _, spec := range typed.Specs {
			if values, ok := spec.(*ast.ValueSpec); ok {
				return values.Names[0].Name
			}
		}
	}
	return ""
}

// TestConnectionStatusChecks runs both checks on a small tree: what they
// read, what they refuse and what they let through. A ~ in a file stands for
// a backquote.
func TestConnectionStatusChecks(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"internal/connstatus/connstatus.go": `package connstatus

import "fmt"

type Detail struct{ text string }

func Detailf(format string, args ...any) Detail { return Detail{text: fmt.Sprintf(format, args...)} }
func (d Detail) String() string                  { return d.text }
func (d Detail) IsZero() bool                    { return d.text == "" }

var own = Detailf("the grant was revoked — reconnect required")
var word = Detailf
var built = Detail{text: "built by hand"}

func (d *Detail) Set(text string) { d.text = text }
`,
		"internal/connstatus/connstatus_test.go": "package connstatus\n\nvar _ = Detailf(\"a test's own text\")\n",
		"internal/a/a.go": `package a

import (
	"fmt"

	"github.com/ElcanoTek/fleet/internal/connstatus"
)

const reason = "the vendor revoked the grant — reconnect required"

var signedOut = connstatus.Detailf("signed out — reconnect to use")

func f(code int, err error, format, name string) {
	_ = connstatus.Detailf("the server rejected the stored credential (HTTP %d)", code)
	_ = connstatus.Detailf(reason)
	_ = connstatus.Detailf(format)
	_ = connstatus.Detailf("refresh failed: %s", err.Error())
	_ = connstatus.Detailf("the %[1]s server refused the key", name)
	_ = connstatus.Detailf("token %x was refused", code)
	_ = connstatus.Detailf("%d", code)
	_ = connstatus.Detailf("%d%% of the grant left", code)
	word := connstatus.Detailf
	_ = word("a detail the walk cannot read")
	_ = fmt.Sprintf("not a detail")
}
`,
		"internal/a/a_test.go": "package a\n\nimport \"github.com/ElcanoTek/fleet/internal/connstatus\"\n\nvar _ = connstatus.Detailf(\"a test's own text\")\n",
		"internal/b/b.go":      "package b\n\nimport _ \"github.com/ElcanoTek/fleet/internal/connstatus\"\n",
		"internal/store/remote_mcps.go": `package store

type Row struct {
	Detail string ~json:"status_detail"~ // status_detail = 'a comment'
}

const remoteMCPColumns = "id, status, status_detail"
const detailColumn = "status_detail"

func setRemoteMCPStatus(db DB, id, status string, detail connstatus.Detail) {
	db.Exec("UPDATE remote_mcp_servers SET status = $2, status_detail = $3 WHERE id = $1", id, status, detail.String())
}

func clears(db DB, id string) {
	db.Exec("UPDATE remote_mcp_servers SET status = $2, status_detail = '', updated_at = $3 WHERE id = $1", id, "connected", 0)
	db.Exec(~UPDATE remote_mcp_servers SET status_detail = ''~)
	db.Exec("INSERT INTO remote_mcp_servers (id, status) VALUES ($1, $2)", id, "connected")
}

func writes(db DB, id, plain string) {
	db.Exec("UPDATE remote_mcp_servers SET (status, status_detail) = ($2, $3) WHERE id = $1", id, "needs_reauth", plain)
	db.Exec("UPDATE remote_mcp_servers SET status_detail = '' || $2 WHERE id = $1", id, plain)
	db.Exec(fmt.Sprintf("UPDATE remote_mcp_servers SET %s = $2 WHERE id = $1", detailColumn), id, plain)
	db.Exec("INSERT INTO remote_mcp_servers VALUES ($1, $2)", id, plain)
	db.Query(~SELECT id FROM remote_mcp_servers
		WHERE status_detail <> ''~)
}
`,
		"internal/store/remote_mcps_test.go": "package store\n\nfunc h(db DB) { db.Exec(\"UPDATE remote_mcp_servers SET status_detail = 'test'\") }\n",
		"internal/c/c.go": `package c

func setRemoteMCPStatus(db DB, detail connstatus.Detail) {
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $1", detail.String())
}
`,
		"internal/migrations/sql/0300_x.up.sql": `/* status_detail = 'a comment',
   over two lines */
UPDATE chat.remote_mcp_servers SET status_detail = '' WHERE status = 'connected'; -- status_detail = 'x'
UPDATE chat.remote_mcp_servers SET status_detail = 'expired' WHERE status = 'needs_reauth';
`,
		"internal/migrations/sql/legacy/chat/001_frozen.sql": "UPDATE remote_mcp_servers SET status_detail = 'frozen';\n",
		"internal/migrations/testdata/fixture.sql":           "UPDATE remote_mcp_servers SET status_detail = 'a fixture';\n",
	}
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(text, "~", "`")), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	packages := goPackages{root: root, parsed: map[string]*goPackage{}}
	messages, problems := connectionStatusDetails(t, &packages, []string{"internal"})
	wantMessages := []string{
		"%d%% of the grant left",
		"signed out — reconnect to use",
		"the grant was revoked — reconnect required",
		"the server rejected the stored credential (HTTP %d)",
		"the vendor revoked the grant — reconnect required",
	}
	gotMessages := make([]string, 0, len(messages))
	for message := range messages {
		gotMessages = append(gotMessages, message)
	}
	slices.Sort(gotMessages)
	if !slices.Equal(gotMessages, wantMessages) {
		t.Errorf("details:\n%s\nwant:\n%s", strings.Join(gotMessages, "\n"), strings.Join(wantMessages, "\n"))
	}
	slices.Sort(problems)
	const word = ": connstatus.Detailf used other than as a direct call, so the browser's message inventory cannot read the detail it words; call it with the format"
	verb := func(format string) string {
		return fmt.Sprintf(": status detail %q has a verb other than %%d; a detail names its cause in its own words, and its only values are numbers", format)
	}
	wantProblems := []string{
		"internal/a/a.go:16: connstatus.Detailf's format is not a literal or a constant, so the browser's message inventory cannot read it and Settings → Connections would show it in English",
		"internal/a/a.go:17" + verb("refresh failed: %s"),
		"internal/a/a.go:18" + verb("the %[1]s server refused the key"),
		"internal/a/a.go:19" + verb("token %x was refused"),
		`internal/a/a.go:20: status detail "%d" has no words of its own`,
		"internal/a/a.go:22" + word,
		"internal/b/b.go: imports internal/connstatus as _; import it by a name, so its Detailf calls are read into the browser's message inventory",
		"internal/connstatus/connstatus.go:12" + word,
		"internal/connstatus/connstatus.go:13: a Detail built other than in Detailf, whose format the browser's message inventory reads",
		"internal/connstatus/connstatus.go:15: a Detail's text touched other than in Detailf, String and IsZero; Detailf is its only constructor, whose format the browser's message inventory reads",
	}
	if !slices.Equal(problems, wantProblems) {
		t.Errorf("detail problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(wantProblems, "\n"))
	}

	problems, writes := statusDetailWriteProblems(t, root, []string{"internal"}, map[string]bool{"internal/store/remote_mcps.go remoteMCPColumns": true})
	mentions := func(where, key string) string {
		return fmt.Sprintf("%s: mentions status_detail. Only setRemoteMCPStatus (internal/store), which takes a connstatus.Detail, writes a reason there, so Settings → Connections can show it in the interface language; elsewhere set it to ''. If this only reads the column, add %q to statusDetailReads", where, key)
	}
	wantProblems = []string{
		mentions("internal/c/c.go:4", "internal/c/c.go setRemoteMCPStatus"),
		mentions("internal/migrations/sql/0300_x.up.sql:4", "internal/migrations/sql/0300_x.up.sql "),
		mentions("internal/store/remote_mcps.go:21", "internal/store/remote_mcps.go writes"),
		mentions("internal/store/remote_mcps.go:22", "internal/store/remote_mcps.go writes"),
		mentions("internal/store/remote_mcps.go:26", "internal/store/remote_mcps.go writes"),
		mentions("internal/store/remote_mcps.go:8", "internal/store/remote_mcps.go detailColumn"),
		"internal/store/remote_mcps.go:24: an INSERT into remote_mcp_servers without a column list writes status_detail; name the columns, and leave status_detail to its default (the empty string)",
	}
	slices.Sort(wantProblems)
	if !slices.Equal(problems, wantProblems) {
		t.Errorf("write problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(wantProblems, "\n"))
	}
	if writes != 1 {
		t.Errorf("writes = %d, want 1 (setRemoteMCPStatus's statement)", writes)
	}
}

// The reasons the code words at run time, as a row records them: each is a
// known message both catalogs translate, so Settings → Connections shows it
// in Spanish and Portuguese. fmt.Sprint reads a detail as the column holds
// it.
func TestConnectionStatusDetailsAreKnownMessages(t *testing.T) {
	known := readKnownMessages(t, repoRoot(t))
	// A refresh that failed for a reason other than the vendor's answer,
	// then each refusal a token endpoint gives that ends the login.
	details := map[string]bool{fmt.Sprint(mcpoauth.ReauthDetail(errors.New("connection reset"))): true}
	for _, code := range []string{"invalid_grant", "invalid_client", "incorrect_client_credentials", "unauthorized_client", "bad_refresh_token"} {
		details[fmt.Sprint(mcpoauth.ReauthDetail(&mcpoauth.OAuthError{Code: code, Description: "the vendor's own words", HTTPStatus: 400}))] = true
	}
	for detail := range details {
		if !known.translatedWhole(detail, 1) {
			t.Errorf("status detail %q reaches Settings → Connections but is no known message both catalogs translate: run cd web && npm run gen:localizations and translate it", detail)
		}
	}
}
