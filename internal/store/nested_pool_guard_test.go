package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nestedPoolAllowed are the findings that take no second connection, keyed
// "function: what it reaches", each with the reason.
var nestedPoolAllowed = map[string]string{
	"Store.ApplyExternalAccess: Store.newerStoredExternalAccessState": "the transaction is rolled back on the line before",
	"Database.AddTaskBatchTx: conn":                                   "the pool is used only when the caller passed no transaction",
	"Storage.AddTaskBatch: Database.AddTaskBatchTx":                   "passes its transaction, so the pool is not used (the entry above)",
}

// TestNoPoolUseWhileHoldingAConnection reads the source of the chat store and
// of the scheduler's (sched/db and sched/storage) and fails when a function
// that holds a pool connection (open rows, a transaction, a *sql.Conn it took)
// reaches the pool again: by the pool handle itself, or through a function or
// method of the same store that uses it. Alone such a call is only slow; with
// as many at once as the pool has connections, each holds one and waits for
// another.
//
// It goes by names, within one function at a time. It does not see a callback
// the function was given, rows a helper opened and returned, a connection held
// through a returned release function, or one held by a caller elsewhere.
func TestNoPoolUseWhileHoldingAConnection(t *testing.T) {
	t.Parallel()
	matched := map[string]bool{}
	fset := token.NewFileSet()
	for _, dirs := range [][]string{{"."}, {"../sched/db", "../sched/storage"}} {
		var files []*ast.File
		for _, dir := range dirs {
			paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
			if err != nil || len(paths) == 0 {
				t.Fatalf("no source in %s (%v)", dir, err)
			}
			for _, path := range paths {
				if strings.HasSuffix(path, "_test.go") {
					continue
				}
				f, err := parser.ParseFile(fset, path, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
		}
		for finding, pos := range nestedPoolUses(files) {
			matched[finding] = true
			if nestedPoolAllowed[finding] == "" {
				t.Errorf("%s: %s uses the pool while this function holds one of its connections; do it before, or on that connection", fset.Position(pos), finding)
			}
		}
	}
	for finding := range nestedPoolAllowed {
		if !matched[finding] {
			t.Errorf("nestedPoolAllowed entry %q matches nothing; remove it", finding)
		}
	}
}

// poolHandles is the field holding the *sql.DB in each store type. A Storage
// has none: its db field is a Database, reached through its methods.
var poolHandles = map[string]string{"Store": "db", "Database": "conn", "Storage": ""}

// nestedPoolUses returns "function: what it reaches" for every pool use in a
// held region of files, which are read as one store.
func nestedPoolUses(files []*ast.File) map[string]token.Pos {
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				name := fn.Name.Name
				if fn.Recv != nil {
					name = typeName(fn.Recv.List[0].Type) + "." + name
				}
				funcs[name] = fn
			}
		}
	}
	pool := map[string]bool{} // the functions that use the pool, themselves or through another
	for n := -1; n != len(pool); {
		n = len(pool)
		for name, fn := range funcs {
			if len(poolUses(fn, fn.Body, pool)) > 0 {
				pool[name] = true
			}
		}
	}
	found := map[string]token.Pos{}
	for name, fn := range funcs {
		uses := poolUses(fn, fn.Body, pool)
		for _, r := range heldRegions(fn) {
			for pos, what := range uses {
				if r.from < pos && pos < r.to && !slices.Contains(r.except, pos) {
					found[name+": "+what] = pos
				}
			}
		}
	}
	return found
}

// typeName is T for T, *T, p.T and *p.T.
func typeName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		e = sel.Sel
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// poolUses finds where body, part of fn, mentions the pool handle (called or
// passed on) or calls a function known to use the pool.
func poolUses(fn *ast.FuncDecl, body ast.Node, pool map[string]bool) map[token.Pos]string {
	stores := map[string]string{} // variable -> store type: the receiver and parameters
	fields := slices.Clone(fn.Type.Params.List)
	if fn.Recv != nil {
		fields = append(fields, fn.Recv.List...)
	}
	for _, f := range fields {
		if _, ok := poolHandles[typeName(f.Type)]; ok {
			for _, n := range f.Names {
				stores[n.Name] = typeName(f.Type)
			}
		}
	}
	storeType := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && sel.Sel.Name == "db" && stores[id.Name] == "Storage" {
				return "Database"
			}
			return ""
		}
		return stores[typeName(e)]
	}
	uses := map[token.Pos]string{}
	closures := map[string]bool{} // local functions that use the pool
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr: // s.db == nil
			return typeName(n.Y) != "nil"
		case *ast.AssignStmt:
			if lit, ok := n.Rhs[0].(*ast.FuncLit); ok && len(poolUses(fn, lit.Body, pool)) > 0 {
				closures[typeName(n.Lhs[0])] = true
			}
		case *ast.SelectorExpr:
			if h := poolHandles[storeType(n.X)]; h != "" && n.Sel.Name == h {
				uses[n.Pos()] = h
			}
		case *ast.CallExpr:
			name := typeName(n.Fun)
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				name = storeType(sel.X) + "." + name
			}
			if pool[name] || closures[name] {
				uses[n.Pos()] = name
			}
		}
		return true
	})
	return uses
}

// heldRegion is source between taking a connection and letting it go. except
// are the queries that assign the same rows variable again: another branch.
type heldRegion struct {
	from, to token.Pos
	except   []token.Pos
}

// heldRegions finds where fn holds a connection: from taking one to its
// release, and in a function (or a literal) that is given rows or a
// transaction, from its start. A *sql.Conn that is given is a lock session
// (Store.lockConn), which is not the pool's.
func heldRegions(fn *ast.FuncDecl) (out []heldRegion) {
	given := func(typ *ast.FuncType, body *ast.BlockStmt) {
		for _, f := range typ.Params.List {
			if slices.Contains([]string{"Tx", "Rows"}, typeName(f.Type)) && len(f.Names) > 0 {
				out = append(out, heldRegion{from: body.Pos(), to: releasePos(body, f.Names[0].Name, body.Pos())})
			}
		}
	}
	given(fn.Type, fn.Body)
	again := map[string][]token.Pos{}
	taken := map[int]string{} // index in out -> variable
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			given(lit.Type, lit.Body)
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 2 {
			return true
		}
		call, ok := as.Rhs[0].(*ast.CallExpr)
		if !ok || !slices.Contains([]string{"Query", "QueryContext", "Begin", "BeginTx", "Conn"}, typeName(call.Fun)) {
			return true
		}
		name := typeName(as.Lhs[0])
		if as.Tok == token.ASSIGN {
			again[name] = append(again[name], call.Pos())
		}
		taken[len(out)] = name
		out = append(out, heldRegion{from: as.End(), to: releasePos(fn.Body, name, as.End())})
		return true
	})
	for i, name := range taken {
		out[i].except = again[name]
	}
	return out
}

// releasePos is where the connection behind variable name, held from from, is
// let go: rows at the end of their Next loop, or of the call that is given
// them to read; anything else at its last Commit or Close that is not
// deferred; failing those, at the end of body.
func releasePos(body *ast.BlockStmt, name string, from token.Pos) token.Pos {
	on := func(e ast.Expr, methods ...string) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		return ok && typeName(sel.X) == name && slices.Contains(methods, sel.Sel.Name)
	}
	isRows := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name && strings.HasSuffix(strings.ToLower(name), "rows")
	}
	var loop, reader, last token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || n.End() < from {
			return true
		}
		switch n := n.(type) {
		case *ast.DeferStmt:
			return false
		case *ast.ForStmt:
			if loop == 0 && on(n.Cond, "Next") {
				loop = n.End()
			}
		case *ast.CallExpr:
			if on(n, "Commit", "Close") {
				last = n.Pos()
			}
			if reader == 0 && slices.ContainsFunc(n.Args, isRows) {
				reader = n.End()
			}
		}
		return true
	})
	for _, p := range []token.Pos{loop, reader, last} {
		if p != 0 {
			return p
		}
	}
	return body.End()
}

// The guard finds each shape of the mistake, and leaves the usual shapes of
// the same code alone.
func TestNestedPoolUsesFindsTheMistake(t *testing.T) {
	t.Parallel()
	const helpers = `package store
func (s *Store) lookup(ctx C) bool { return s.db.QueryRowContext(ctx, "") == 1 }
func (s *Store) through(ctx C) bool { return s.lookup(ctx) }
func with(ctx C, q Q) bool { return q.QueryRowContext(ctx, "") == 1 }
func read(rows *sql.Rows) { for rows.Next() {} }
`
	const open = "rows, err := s.db.QueryContext(ctx, q); defer rows.Close();"
	for body, want := range map[string]string{
		open + `for rows.Next() { s.db.QueryRowContext(ctx, q) }`:                                  "db",
		open + `for rows.Next() { with(ctx, s.db) }`:                                               "db",
		open + `for rows.Next() { s.through(ctx) }`:                                                "Store.through",
		open + `s.lookup(ctx); for rows.Next() {}`:                                                 "Store.lookup",
		`f := func() { s.lookup(ctx) };` + open + `for rows.Next() { f() }`:                        "f",
		`tx, err := s.db.BeginTx(ctx, nil); defer tx.Rollback(); s.lookup(ctx); tx.Commit()`:       "Store.lookup",
		`s.withRow(ctx, func(tx *sql.Tx) error { return s.lookup(ctx) })`:                          "Store.lookup",
		`conn, err := s.db.Conn(ctx); defer conn.Close(); s.lookup(ctx)`:                           "Store.lookup",
		open + `for rows.Next() {}; s.lookup(ctx)`:                                                 "",
		open + `read(rows); s.lookup(ctx)`:                                                         "",
		`tx, err := s.db.BeginTx(ctx, nil); with(ctx, tx); tx.Commit(); s.lookup(ctx)`:             "",
		`if a { rows, err = s.db.Query(q) } else { rows, err = s.db.Query(p) }; for rows.Next(){}`: "",
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "", helpers+"func (s *Store) list(ctx C) {"+body+"}", 0)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		got := nestedPoolUses([]*ast.File{f})
		if _, ok := got["Store.list: "+want]; ok != (want != "") || (want == "" && len(got) > 0) {
			t.Errorf("%s\n\tfound %v, want %q", body, got, want)
		}
	}
}
