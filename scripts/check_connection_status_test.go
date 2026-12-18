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
// other statement that writes the column.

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

// detailVerb is a verb a detail's format may hold: a number (an HTTP status),
// or %% for a percent sign. A name or another message (a vendor's error
// text) would show untranslated inside the translated sentence.
var detailVerb = map[string]bool{"%d": true, "%%": true}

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
	if verbs := slices.DeleteFunc(goMessageFormat.FindAllString(format, -1), func(verb string) bool { return detailVerb[verb] }); len(verbs) > 0 {
		return fmt.Sprintf("status detail %q has a %s; a detail names its cause in its own words, and its only values are numbers (%%d)", format, verbs[0])
	}
	if !addCallMessage(t, call, pkg, map[string]int{constructor: 0}, messages) {
		return fmt.Sprintf("status detail %q has no words of its own", format)
	}
	return ""
}

// detailfMisuses lists where file names Detailf other than to call it (a
// function value, whose calls the walk cannot follow) and, in connstatus
// itself (own), builds a Detail with words other than in Detailf. name is
// what file imports connstatus as.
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
// remote_mcp_servers.status_detail: it binds the text of the
// connstatus.Detail it takes.
const statusDetailWriter = "setRemoteMCPStatus"

// statusDetailWriterDir is the package statusDetailWriter is in.
var statusDetailWriterDir = filepath.Join("internal", "store")

// legacyMigrations are frozen (ADR-0107): no file there changes, so none
// starts writing the column.
var legacyMigrations = filepath.Join("internal", "migrations", "sql", "legacy")

// TestConnectionStatusDetailWrites fails on any statement that writes
// remote_mcp_servers.status_detail other than statusDetailWriter's: in a
// non-test Go string, or in a .sql file (a migration that writes a reason
// into existing rows writes English the same way). Any other statement reads
// the column or sets it to the empty string, and a new row takes its
// default (the empty string). A reason written any other way would reach
// Settings → Connections in English whatever the interface language.
func TestConnectionStatusDetailWrites(t *testing.T) {
	root := repoRoot(t)
	packages := goPackages{root: root, parsed: map[string]*goPackage{}}
	problems, writes := connectionStatusDetailWriteProblems(t, &packages, connectionStatusRoots)
	for _, problem := range problems {
		t.Error(problem)
	}
	if writes != 1 {
		t.Fatalf("%d statements in %s write a reason into status_detail, want 1: inspect connectionStatusDetailWriteProblems", writes, statusDetailWriter)
	}
}

// connectionStatusDetailWriteProblems lists each statement under roots
// (non-test Go strings, and .sql files outside legacyMigrations) that writes
// status_detail other than statusDetailWriter's, and counts that one's
// writes. A Go string is read as it builds the statement: a concatenation
// with its constants spelled out, and a constant where it is used, so a
// column name kept in a constant is read in the statement it ends up in.
func connectionStatusDetailWriteProblems(t *testing.T, packages *goPackages, roots []string) ([]string, int) {
	t.Helper()
	var problems []string
	writes := 0
	var dirs []string
	for _, needle := range []string{"status_detail", "remote_mcp_servers"} {
		for _, path := range goSourceFiles(t, packages.root, roots, needle) {
			dirs = append(dirs, filepath.Dir(path))
		}
	}
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
		// Every file of the package: a constant one file declares, another
		// can use.
		pkg := packages.load(t, dir)
		for _, path := range pkg.sortedFiles() {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, filepath.Join(packages.root, path), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			problems = append(problems, statementProblems(file, fset, path, pkg, &writes)...)
		}
	}
	for _, dir := range roots {
		err := filepath.WalkDir(filepath.Join(packages.root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(packages.root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() && (entry.Name() == "testdata" || entry.Name() == "node_modules" || rel == legacyMigrations) {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".sql") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(data)
			for _, use := range statusDetailUses(text) {
				if use.kind != detailRead && use.kind != detailCleared {
					problems = append(problems, fmt.Sprintf("%s:%d: %s", rel, 1+strings.Count(text[:use.offset], "\n"), use.problem()))
				}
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

// statementProblems lists the statements file's strings build that write
// status_detail other than statusDetailWriter's, and counts that one's
// writes in writes.
func statementProblems(file *ast.File, fset *token.FileSet, path string, pkg *goPackage, writes *int) []string {
	var problems []string
	// Strings that are not statements, and the parts of a concatenation
	// read with it.
	skip := map[ast.Node]bool{}
	var cover func(expr ast.Expr)
	cover = func(expr ast.Expr) {
		skip[expr] = true
		switch typed := expr.(type) {
		case *ast.BinaryExpr:
			cover(typed.X)
			cover(typed.Y)
		case *ast.ParenExpr:
			cover(typed.X)
		}
	}
	// declared is each constant or variable's value, by whether its name is
	// exported.
	declared := map[ast.Expr]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.ImportSpec:
			skip[typed.Path] = true
		case *ast.Field:
			if typed.Tag != nil {
				skip[typed.Tag] = true
			}
		case *ast.SelectorExpr:
			skip[typed.Sel] = true
		case *ast.ValueSpec:
			for index, name := range typed.Names {
				skip[name] = true
				if index < len(typed.Values) {
					declared[typed.Values[index]] = name.IsExported()
				}
			}
		}
		return true
	})
	for _, declaration := range file.Decls {
		function, _ := declaration.(*ast.FuncDecl)
		writer := function != nil && function.Name.Name == statusDetailWriter && filepath.Dir(path) == statusDetailWriterDir
		ast.Inspect(declaration, func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok || skip[expr] {
				return true
			}
			switch typed := expr.(type) {
			case *ast.BasicLit, *ast.Ident, *ast.ParenExpr:
			case *ast.BinaryExpr:
				if typed.Op != token.ADD {
					return true
				}
			default:
				return true
			}
			text, ok := pkg.messageTemplate(expr)
			if !ok {
				return true
			}
			cover(expr)
			line := fset.Position(expr.Pos()).Line
			exported, isDeclared := declared[expr]
			for _, use := range statusDetailUses(text) {
				at := line
				if literal, ok := expr.(*ast.BasicLit); ok && strings.HasPrefix(literal.Value, "`") {
					at += strings.Count(text[:use.offset], "\n")
				}
				where := fmt.Sprintf("%s:%d", path, at)
				switch {
				case use.kind == detailRead, use.kind == detailCleared:
				case use.kind == detailNamed && isDeclared && !exported:
					// A piece of a statement (a column list): read where
					// it is used.
				case use.kind == detailWritten && writer:
					if use.placeholder == 0 || !detailText(boundTo(function, expr, use.placeholder), function, file) {
						problems = append(problems, where+": "+statusDetailWriter+" writes status_detail from something other than the text of the connstatus.Detail it takes; bind that (detail.String()) to one placeholder")
						continue
					}
					*writes++
				default:
					problems = append(problems, where+": "+use.problem())
				}
			}
			return true
		})
	}
	return problems
}

// boundTo is the value a call in function binds to placeholder $n of the
// statement expr: the nth argument after it. nil when no call takes expr
// as an argument.
func boundTo(function *ast.FuncDecl, expr ast.Expr, n int) ast.Expr {
	var bound ast.Expr
	ast.Inspect(function, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if index := slices.Index(call.Args, expr); index >= 0 && index+n < len(call.Args) {
				bound = call.Args[index+n]
			}
		}
		return bound == nil
	})
	return bound
}

// detailText reports whether expr is p.String() for a parameter p of function
// whose type is connstatus.Detail.
func detailText(expr ast.Expr, function *ast.FuncDecl, file *ast.File) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "String" {
		return false
	}
	receiver, ok := method.X.(*ast.Ident)
	if !ok {
		return false
	}
	local := connstatusName(file)
	for _, param := range function.Type.Params.List {
		selector, ok := param.Type.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Detail" {
			continue
		}
		if owner, ok := selector.X.(*ast.Ident); !ok || local == "" || owner.Name != local {
			continue
		}
		for _, name := range param.Names {
			if name.Name == receiver.Name {
				return true
			}
		}
	}
	return false
}

// How a statement uses status_detail.
const (
	// detailRead compares it (WHERE status_detail = …) or reads it (SELECT,
	// RETURNING).
	detailRead = iota
	// detailCleared sets it to the empty string (or compares it with one).
	detailCleared
	// detailNamed names it with no statement around it: a column list, or a
	// column name kept in a constant.
	detailNamed
	// detailWritten is any other use: a SET, an INSERT's column list, an
	// ALTER, a trigger's assignment.
	detailWritten
	// detailInserted is an INSERT into remote_mcp_servers without a column
	// list, which writes every column, status_detail among them.
	detailInserted
)

// detailUse is one use of status_detail in a statement: its kind, where in
// the text it is, and for a write "status_detail = $N", N.
type detailUse struct {
	kind, offset, placeholder int
}

func (u detailUse) problem() string {
	switch u.kind {
	case detailNamed:
		return "names status_detail outside a statement, so this check cannot tell whether it is written; spell the column in the statement, or keep the name in an unexported constant the statement is built from"
	case detailInserted:
		return "an INSERT into remote_mcp_servers without a column list writes status_detail; name the columns, and leave status_detail to its default (the empty string)"
	}
	return "writes status_detail; only " + statusDetailWriter + " (internal/store), which takes a connstatus.Detail, writes a reason there, so Settings → Connections can show it in the interface language: any other statement reads the column or sets it to ''"
}

var (
	// sqlQuotedOrComment is a string literal (a quote doubled inside it) or
	// a comment, which blankSQL empties so no word in it reads as SQL.
	sqlQuotedOrComment = regexp.MustCompile(`(?s)'(?:[^']|'')*'|--[^\n]*|/\*.*?\*/`)
	// statusDetailName is the column, quoted or not, qualified or not.
	statusDetailName = regexp.MustCompile(`(?i)"?\bstatus_detail\b"?`)
	// sqlClause is a keyword that starts what follows it; the last one before
	// the column says how the statement uses it. Reads: a condition or a
	// SELECT or RETURNING list. Anything else can write it (or is a clause
	// this check does not read, which it refuses the same way).
	sqlClause     = regexp.MustCompile(`(?i)\b(?:select|returning|where|and|or|not|when|by|having|set|into|values|update|insert|alter|column|table|copy|default|from|on|join|using|then|else|elsif|do|conflict|to|add|drop|rename|begin|return|merge|if|loop|create|index|check|constraint|generated|with)\b`)
	sqlReadClause = regexp.MustCompile(`(?i)^(?:select|returning|where|and|or|not|when|by|having)$`)
	// sqlValueEnd is what may follow an assigned value: nothing joins it to
	// more text.
	sqlValueEnd = `\s*(?:$|[,;)]|(?i:where|returning|from|and|or)\b)`
	sqlCleared  = regexp.MustCompile(`^\s*=\s*''` + sqlValueEnd)
	sqlBound    = regexp.MustCompile(`^\s*=\s*\$(\d+)` + sqlValueEnd)
	// sqlRowInsert is an INSERT into remote_mcp_servers that names no
	// columns.
	sqlRowInsert = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:[\w$]+\.)?"?remote_mcp_servers"?(?:\s*$|\s*[^\s(])`)
)

// blankSQL is text with each string literal's contents and each comment
// replaced by as many x's or spaces, so offsets and lines stay where they
// were.
func blankSQL(text string) string {
	return sqlQuotedOrComment.ReplaceAllStringFunc(text, func(match string) string {
		if strings.HasPrefix(match, "'") {
			return "'" + strings.Repeat("x", len(match)-2) + "'"
		}
		return strings.Map(func(r rune) rune {
			if r == '\n' {
				return r
			}
			return ' '
		}, match)
	})
}

// statusDetailUses lists each use of status_detail in a statement's text,
// and each INSERT into remote_mcp_servers that names no columns.
func statusDetailUses(text string) []detailUse {
	text = blankSQL(text)
	inserts, names := sqlRowInsert.FindAllStringIndex(text, -1), statusDetailName.FindAllStringIndex(text, -1)
	uses := make([]detailUse, 0, len(inserts)+len(names))
	for _, at := range inserts {
		uses = append(uses, detailUse{kind: detailInserted, offset: at[0]})
	}
	for _, at := range names {
		use := detailUse{kind: detailNamed, offset: at[0]}
		after := text[at[1]:]
		statement := text[strings.LastIndexByte(text[:at[0]], ';')+1 : at[0]]
		clauses := sqlClause.FindAllString(statement, -1)
		switch {
		case sqlCleared.MatchString(after):
			use.kind = detailCleared
		case len(clauses) == 0:
		case sqlReadClause.MatchString(clauses[len(clauses)-1]):
			use.kind = detailRead
		default:
			use.kind = detailWritten
			if bound := sqlBound.FindStringSubmatch(after); bound != nil {
				use.placeholder, _ = strconv.Atoi(bound[1])
			}
		}
		uses = append(uses, use)
	}
	return uses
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

var own = Detailf("the grant was revoked — reconnect required")
var word = Detailf
var built = Detail{text: "built by hand"}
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
	_ = connstatus.Detailf("the %s server refused the key", name)
	_ = connstatus.Detailf("%d", code)
	_ = connstatus.Detailf("%d%% of the grant left", code)
	word := connstatus.Detailf
	_ = word("a detail the walk cannot read")
	_ = fmt.Sprintf("not a detail")
}
`,
		"internal/a/a_test.go": "package a\n\nimport \"github.com/ElcanoTek/fleet/internal/connstatus\"\n\nvar _ = connstatus.Detailf(\"a test's own text\")\n",
		"internal/b/b.go":      "package b\n\nimport _ \"github.com/ElcanoTek/fleet/internal/connstatus\"\n",
		"internal/store/s.go": `package store

import (
	"fmt"

	"github.com/ElcanoTek/fleet/internal/connstatus"
)

type Row struct {
	Detail string ~json:"status_detail"~
}

const columns = "id, status, status_detail"
const detailColumn = "status_detail"
const DetailColumn = "status_detail"

func setRemoteMCPStatus(db DB, id, status string, detail connstatus.Detail, plain string) {
	db.Exec("UPDATE remote_mcp_servers SET status = $2, status_detail = $3 WHERE id = $1", id, status, detail.String())
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $2 WHERE id = $1", id, plain)
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $2 || '.' WHERE id = $1", id, detail.String())
}

func reads(db DB, id string) {
	db.Query("SELECT "+columns+" FROM remote_mcp_servers WHERE status_detail = $1", "")
	db.Exec("UPDATE remote_mcp_servers SET status = $2, status_detail = '' WHERE id = $1", id, "connected")
	db.Exec("UPDATE remote_mcp_servers SET status_detail = '' WHERE status_detail = 'signed out'")
	db.Exec("INSERT INTO remote_mcp_servers (id, status) VALUES ($1, $2)", id, "connected")
}

func writes(db DB, id, plain string) {
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $2 WHERE id = $1", id, plain)
	db.Exec("UPDATE remote_mcp_servers SET (status, status_detail) = ($2, $3) WHERE id = $1", id, "needs_reauth", plain)
	db.Exec("UPDATE remote_mcp_servers SET \"status_detail\" = $2 WHERE id = $1", id, plain)
	db.Exec("UPDATE remote_mcp_servers SET status_detail = '' || $2 WHERE id = $1", id, plain)
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $2 || ' — reconnect' WHERE id = $1", id, plain)
	db.Exec("UPDATE remote_mcp_servers SET (status_detail) = ROW($2) WHERE id = $1", id, plain)
	db.Exec(fmt.Sprintf("UPDATE remote_mcp_servers SET %s = $2 WHERE id = $1", detailColumn), id, plain)
	db.Exec("UPDATE remote_mcp_servers SET "+detailColumn+" = 'expired' WHERE id = $1", id)
	db.Exec("INSERT INTO remote_mcp_servers (id, status_detail) VALUES ($1, '')", id)
	db.Exec("INSERT INTO remote_mcp_servers VALUES ($1, $2)", id, plain)
	q := "UPDATE remote_mcp_servers SET status_detail = 'signed out' WHERE id = $1"
	db.Exec(q, id)
	db.Exec(~UPDATE remote_mcp_servers
		SET status = $2,
		    status_detail = 'expired'
		WHERE id = $1~, id, "needs_reauth")
	_ = map[string]string{"status_detail": plain}
}
`,
		"internal/store/other.go":  "package store\n\nfunc other(db DB) { db.Exec(\"UPDATE t SET \" + detailColumn + \" = $1\", 1) }\n",
		"internal/store/s_test.go": "package store\n\nfunc h(db DB) { db.Exec(\"UPDATE remote_mcp_servers SET status_detail = 'test'\") }\n",
		"internal/c/c.go": `package c

import "github.com/ElcanoTek/fleet/internal/connstatus"

func setRemoteMCPStatus(db DB, detail connstatus.Detail) {
	db.Exec("UPDATE remote_mcp_servers SET status_detail = $1", detail.String())
}
`,
		"internal/migrations/sql/0300_x.up.sql": `-- status_detail = 'a comment is not a write'
UPDATE chat.remote_mcp_servers SET status_detail = '' WHERE status_detail = 'signed out — reconnect to use';
SELECT id FROM chat.remote_mcp_servers WHERE status_detail <> '' ORDER BY status_detail;
UPDATE chat.remote_mcp_servers SET status_detail = 'expired' WHERE status = 'needs_reauth';
INSERT INTO chat.remote_mcp_servers (id, user_email, status_detail) VALUES ('a', 'b', 'expired');
ALTER TABLE chat.remote_mcp_servers ALTER COLUMN status_detail SET DEFAULT 'expired';
CREATE FUNCTION chat.f() RETURNS trigger AS $$ BEGIN NEW.status_detail := 'expired'; RETURN NEW; END $$ LANGUAGE plpgsql;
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
	wantProblems := []string{
		"internal/a/a.go:16: connstatus.Detailf's format is not a literal or a constant, so the browser's message inventory cannot read it and Settings → Connections would show it in English",
		`internal/a/a.go:17: status detail "refresh failed: %s" has a %s; a detail names its cause in its own words, and its only values are numbers (%d)`,
		`internal/a/a.go:18: status detail "the %s server refused the key" has a %s; a detail names its cause in its own words, and its only values are numbers (%d)`,
		`internal/a/a.go:19: status detail "%d" has no words of its own`,
		"internal/a/a.go:21" + word,
		"internal/b/b.go: imports internal/connstatus as _; import it by a name, so its Detailf calls are read into the browser's message inventory",
		"internal/connstatus/connstatus.go:10" + word,
		"internal/connstatus/connstatus.go:11: a Detail built other than in Detailf, whose format the browser's message inventory reads",
	}
	if !slices.Equal(problems, wantProblems) {
		t.Errorf("detail problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(wantProblems, "\n"))
	}

	packages = goPackages{root: root, parsed: map[string]*goPackage{}}
	problems, writes := connectionStatusDetailWriteProblems(t, &packages, []string{"internal"})
	written := detailUse{kind: detailWritten}.problem()
	named := detailUse{kind: detailNamed}.problem()
	const helper = ": setRemoteMCPStatus writes status_detail from something other than the text of the connstatus.Detail it takes; bind that (detail.String()) to one placeholder"
	wantProblems = []string{
		"internal/c/c.go:6: " + written,
		"internal/migrations/sql/0300_x.up.sql:4: " + written,
		"internal/migrations/sql/0300_x.up.sql:5: " + written,
		"internal/migrations/sql/0300_x.up.sql:6: " + written,
		"internal/migrations/sql/0300_x.up.sql:7: " + written,
		"internal/store/other.go:3: " + written,
		"internal/store/s.go:15: " + named,
		"internal/store/s.go:19" + helper,
		"internal/store/s.go:20" + helper,
		"internal/store/s.go:31: " + written,
		"internal/store/s.go:32: " + written,
		"internal/store/s.go:33: " + written,
		"internal/store/s.go:34: " + written,
		"internal/store/s.go:35: " + written,
		"internal/store/s.go:36: " + written,
		"internal/store/s.go:37: " + named,
		"internal/store/s.go:38: " + written,
		"internal/store/s.go:39: " + written,
		"internal/store/s.go:40: " + detailUse{kind: detailInserted}.problem(),
		"internal/store/s.go:41: " + written,
		"internal/store/s.go:45: " + written,
		"internal/store/s.go:47: " + named,
	}
	slices.Sort(wantProblems)
	if !slices.Equal(problems, wantProblems) {
		t.Errorf("write problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(wantProblems, "\n"))
	}
	if writes != 1 {
		t.Errorf("writes = %d, want 1 (setRemoteMCPStatus's first statement)", writes)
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
