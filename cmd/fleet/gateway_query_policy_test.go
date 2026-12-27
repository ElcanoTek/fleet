package main

// The browser alias's query policy (internal/webui orchQueryPolicy) against
// the orchestrator's contract. A route the policy lists forwards only the
// query parameters it names, so a parameter it leaves out never reaches the
// handler from the browser: the page gets the answer to another question and
// nothing fails. Analytics → Models & Cost's model mix lost split=model that
// way (the server answered a plain day report, and the chart said no tokens
// were recorded), and the Operations Center's Upcoming tab lost until= (the
// server projected five runs per recurring task instead of the two weeks the
// tab shows). The web tests mock the API and the handler tests call the
// handlers directly, so only these tests see the gateway in between.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/ElcanoTek/fleet/internal/apispec/orchestrator"
	"github.com/ElcanoTek/fleet/internal/sched/handlers"
	"github.com/ElcanoTek/fleet/internal/websession"
	"github.com/ElcanoTek/fleet/internal/webui"
)

// queryParamsNotForwarded names the declared query parameters of a route in
// the browser alias's query policy that the alias drops on purpose, as
// "METHOD /pattern param", each with the reason the browser must not reach
// it. Empty: the browser reaches every parameter its routes declare.
var queryParamsNotForwarded = map[string]string{}

// declaredQuery is the query parameters the contract declares for route.
func declaredQuery(route string) map[string]bool {
	out := map[string]bool{}
	for _, p := range orchestrator.Operations[route].Parameters {
		if p.In == "query" {
			out[p.Name] = true
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestOrchestratorQueryPolicyMatchesTheContract: for every route the policy
// lists,
//
//   - every query parameter its handler reads (handlerQueryReads) is declared
//     in internal/apispec/orchestrator, so the contract is the full list;
//   - every parameter the policy forwards is declared there;
//   - every declared parameter is forwarded, or named in
//     queryParamsNotForwarded with its reason, and never both.
func TestOrchestratorQueryPolicyMatchesTheContract(t *testing.T) {
	t.Parallel()
	policy := webui.OrchestratorQueryPolicy()
	routes := slices.Sorted(maps.Keys(policy))
	reads := handlerQueryReads(t, routes)
	for _, route := range routes {
		forwarded := policy[route]
		if _, ok := orchestrator.Operations[route]; !ok {
			t.Errorf("the query policy lists %q, which the contract does not describe", route)
			continue
		}
		declared := declaredQuery(route)
		for _, p := range sortedKeys(reads[route]) {
			if !declared[p] {
				t.Errorf("the handler of %s reads ?%s, which the contract does not declare: declare it in internal/apispec/orchestrator/operations.go and run make api-contracts", route, p)
			}
		}
		for _, p := range forwarded {
			if !declared[p] {
				t.Errorf("the browser alias forwards ?%s on %s, which the contract does not declare", p, route)
			}
		}
		for _, p := range sortedKeys(declared) {
			reason, withheld := queryParamsNotForwarded[route+" "+p]
			switch fwd := slices.Contains(forwarded, p); {
			case fwd && withheld:
				t.Errorf("?%s on %s is both forwarded and listed as not forwarded (%s)", p, route, reason)
			case !fwd && !withheld:
				t.Errorf("the browser alias drops ?%s on %s, so the browser never reaches it: add it to orchQueryPolicy (internal/webui/orchestrator_mount.go), or name it in queryParamsNotForwarded with the reason", p, route)
			}
		}
	}
	for key, reason := range queryParamsNotForwarded {
		i := strings.LastIndex(key, " ")
		route, p := key[:max(i, 0)], key[i+1:]
		if _, listed := policy[route]; !listed || !declaredQuery(route)[p] || strings.TrimSpace(reason) == "" {
			t.Errorf("queryParamsNotForwarded[%q] must name a declared parameter of a route the policy lists, with a reason", key)
		}
	}
}

// TestBrowserAliasForwardsTheDeclaredQuery sends every route the policy lists,
// through the real public tree with a signed-in session, every query
// parameter its contract declares, and requires the route to receive exactly
// the ones not named in queryParamsNotForwarded.
func TestBrowserAliasForwardsTheDeclaredQuery(t *testing.T) {
	s := newParitySurface(t)
	tok, err := websession.NewHMAC(paritySecret).Mint("alice@example.com", "e1")
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for route := range webui.OrchestratorQueryPolicy() {
		declared := sortedKeys(declaredQuery(route))
		if len(declared) == 0 {
			continue
		}
		method, pattern, _ := strings.Cut(route, " ")
		q := url.Values{}
		for _, p := range declared {
			q.Set(p, "v1") // passThroughQuery drops an empty value
		}
		got := sendThroughAlias(t, s, tok, method, samplePath(pattern)+"?"+q.Encode(), pattern)
		for _, p := range declared {
			_, withheld := queryParamsNotForwarded[route+" "+p]
			if reached := got.Has(p); reached == withheld {
				t.Errorf("%s: ?%s reached the route = %v, want %v", route, p, reached, !withheld)
			}
		}
		sent++
	}
	// The usage report, the task list, upcoming runs, the adoption and SLA
	// reports at least: a contract that loses its parameters makes this vacuous.
	if sent < 5 {
		t.Fatalf("sent the declared query of %d routes; the contract or the policy looks truncated", sent)
	}
}

// TestBrowserAliasKeepsTheQueryItsPagesSend: the requests two pages make, as
// they make them, reach their routes with every parameter. The model mix
// (Analytics → Models & Cost) asks for the day report split by model; the
// Upcoming tab asks for every run up to two weeks ahead.
func TestBrowserAliasKeepsTheQueryItsPagesSend(t *testing.T) {
	s := newParitySurface(t)
	tok, err := websession.NewHMAC(paritySecret).Mint("alice@example.com", "e1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, pattern string }{
		{"/admin/usage?group_by=day&from=2026-11-15&split=model", "/admin/usage"},
		{"/tasks/upcoming?limit=500&until=2026-12-29T10%3A00%3A00.000Z", "/tasks/upcoming"},
	} {
		got := sendThroughAlias(t, s, tok, http.MethodGet, tc.path, tc.pattern)
		u, _ := url.Parse(tc.path)
		if want := u.Query(); !reflect.DeepEqual(got, want) {
			t.Errorf("GET %s%s reached %s with ?%s, want ?%s", webui.OrchestratorPrefix, tc.path, tc.pattern, got.Encode(), want.Encode())
		}
	}
}

// sendThroughAlias sends method path under the browser alias with a session
// and returns the query the orchestrator route pattern received.
func sendThroughAlias(t *testing.T, s paritySurface, tok, method, path, pattern string) url.Values {
	t.Helper()
	s.orch.reset()
	req := httptest.NewRequest(method, webui.OrchestratorPrefix+path, nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(&http.Cookie{Name: websession.CookieName, Value: tok})
	w := httptest.NewRecorder()
	s.root.ServeHTTP(w, req)
	s.orch.mu.Lock()
	defer s.orch.mu.Unlock()
	if !s.orch.called || s.orch.pattern != pattern {
		t.Fatalf("%s %s%s answered %d and reached %q, want the route %s", method, webui.OrchestratorPrefix, path, w.Code, s.orch.pattern, pattern)
	}
	fields := strings.Fields(s.orch.uri)
	u, err := url.Parse(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// handlerQueryReads maps each of routes to the query parameters its handler
// reads. The handler is the function the real orchestrator router serves the
// route with, a *handlers.Handlers method, read from internal/sched/handlers'
// source along every call that passes the request on to one of the package's
// own functions or to a method of the caller's own receiver.
//
// It fails closed: every use of the request must be one it knows. A read is
// r.URL.Query().Get/Has("x"), r.URL.Query()["x"], the same on a url.Values
// variable holding r.URL.Query(), or r.FormValue("x"), the name a string
// constant or a helper's parameter its caller passed one and the helper never
// reassigns (parseBoundedInt(w, r, "days", ...)). The uses that carry no
// query are listed (requestUses, urlUses, externalRequestUses: r.Context(),
// r.Header, r.URL.Path, chi.URLParam(r, ...), ...). The request or its query
// handed to a local variable is followed under the variable's name, and a
// request a declared helper returns as a *http.Request is followed in its
// caller. Anything else fails the test: r.URL.RawQuery, r.Form,
// r.RequestURI, r.URL or the url.Values used whole or stored, the request
// passed to another package, to a function value, to a method of anything
// but the receiver or as a parameter of another type, the request returned
// from a function literal, a name that is not a constant, and a route
// served by anything but a Handlers method. Teach this function the new form
// rather than skip it. A handler serving two methods is read once for both.
// Middleware is not read; none of the package's reads the query.
func handlerQueryReads(t *testing.T, routes []string) map[string]map[string]bool {
	t.Helper()
	src := loadHandlerSource(t)

	h := handlers.New(handlers.Config{}, nil, nil)
	orch, ok := buildOrchestratorMux(h, reloadConfigHandler(nil), mcpReloadHandler(nil), newDemoBrandingRoutes(nil), nil).(chi.Routes)
	if !ok {
		t.Fatal("orchestrator router is not chi.Routes")
	}
	served := map[string]string{}
	err := chi.Walk(orch, func(method, route string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
		name := ""
		if v := reflect.ValueOf(handler); v.Kind() == reflect.Func {
			name = runtime.FuncForPC(v.Pointer()).Name()
		}
		served[strings.ToUpper(method)+" "+route] = name
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	prefix := reflect.TypeFor[handlers.Handlers]().PkgPath() + ".(*Handlers)."
	out := map[string]map[string]bool{}
	for _, route := range routes {
		fn := served[route]
		method, ok := strings.CutPrefix(fn, prefix)
		method, isMethodValue := strings.CutSuffix(method, "-fm")
		if !ok || !isMethodValue {
			t.Errorf("%s is served by %q, not a *handlers.Handlers method; handlerQueryReads cannot read its query", route, fn)
			continue
		}
		decl := src.method("Handlers", method)
		if decl == nil {
			t.Errorf("%s: no Handlers.%s in internal/sched/handlers", route, method)
			continue
		}
		reads := &queryReads{params: map[string]bool{}}
		src.scan(decl, nil, reads, map[string]bool{})
		for _, p := range reads.problems {
			t.Errorf("%s (Handlers.%s): %s", route, method, p)
		}
		out[route] = reads.params
	}
	// Negative control: the scan must find what a handler is known to read,
	// or every check built on it passes vacuously.
	if r := out["GET /admin/usage"]; !r["split"] || !r["group_by"] {
		t.Fatalf("handlerQueryReads found %v for GET /admin/usage; it cannot see the reads it exists to find", sortedKeys(r))
	}
	return out
}

// requestUses are the *http.Request fields and methods a handler may use
// without reading the query. URL and FormValue are checked on their own;
// WithContext and Clone make a request whose own use is checked. Form,
// RequestURI and GetBody are not here: they carry the query.
var requestUses = map[string]bool{
	"Context": true, "Method": true, "Header": true, "Body": true, "ContentLength": true,
	"Host": true, "RemoteAddr": true, "TLS": true, "Proto": true, "ProtoMajor": true,
	"ProtoMinor": true, "ProtoAtLeast": true, "Cookie": true, "Cookies": true,
	"UserAgent": true, "Referer": true, "PathValue": true, "Pattern": true,
	"BasicAuth": true, "ParseForm": true, "ParseMultipartForm": true,
	"MultipartForm": true, "MultipartReader": true, "PostForm": true,
	"PostFormValue": true, "FormFile": true, "Trailer": true,
	"TransferEncoding": true, "Close": true, "WithContext": true, "Clone": true,
}

// urlUses are the parts of r.URL that carry no query. r.URL.Query() is a
// read, recognised before its parts are looked at.
var urlUses = map[string]bool{"Path": true, "RawPath": true, "EscapedPath": true}

// externalRequestUses are other packages' functions the handlers pass the
// request to that do not read its query, as "import/path.Func".
var externalRequestUses = map[string]bool{
	"github.com/go-chi/chi/v5.URLParam": true,
}

// importName is the name an unaliased import is used by: the last element
// of its path, the one before it for a major-version suffix (chi/v5), without
// a gopkg.in-style .vN.
func importName(path string) string {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = parts[len(parts)-2]
	}
	if i := strings.Index(name, ".v"); i > 0 {
		name = name[:i]
	}
	return name
}

// handlerSource is internal/sched/handlers parsed: its functions, its
// methods, its string constants and each declaration's file imports (by the
// name the file uses, to the import path).
type handlerSource struct {
	fset    *token.FileSet
	funcs   map[string]*ast.FuncDecl
	methods map[string][]*ast.FuncDecl
	consts  map[string]string
	imports map[*ast.FuncDecl]map[string]string
}

type queryReads struct {
	params   map[string]bool
	problems []string
}

func loadHandlerSource(t *testing.T) *handlerSource {
	t.Helper()
	fset, files := parseGoPackage(t, "internal/sched/handlers")
	s := &handlerSource{
		fset:    fset,
		funcs:   map[string]*ast.FuncDecl{},
		methods: map[string][]*ast.FuncDecl{},
		consts:  map[string]string{},
		imports: map[*ast.FuncDecl]map[string]string{},
	}
	for _, f := range files {
		imports := map[string]string{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			name := importName(p)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imports[name] = p
		}
		addStringConsts(f, s.consts)
		for _, d := range f.Decls {
			if d, ok := d.(*ast.FuncDecl); ok {
				s.imports[d] = imports
				if d.Recv == nil {
					s.funcs[d.Name.Name] = d
				} else {
					s.methods[d.Name.Name] = append(s.methods[d.Name.Name], d)
				}
			}
		}
	}
	if len(s.methods) < 50 {
		t.Fatalf("parsed %d methods from internal/sched/handlers; the package looks missing", len(s.methods))
	}
	return s
}

// parseGoPackage parses the Go files of the package at rel (from the
// repository root), its tests left out.
func parseGoPackage(t *testing.T, rel string) (*token.FileSet, []*ast.File) {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(thisFile), "..", "..", filepath.FromSlash(rel))
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return fset, files
}

// addStringConsts records f's top-level string constants in consts.
func addStringConsts(f *ast.File, consts map[string]string) {
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						consts[n.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
}

// method is the method name of the receiver type recv (T or *T).
func (s *handlerSource) method(recv, name string) *ast.FuncDecl {
	for _, d := range s.methods[name] {
		typ := d.Recv.List[0].Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		if id, ok := typ.(*ast.Ident); ok && id.Name == recv {
			return d
		}
	}
	return nil
}

// isRequestType reports whether e is *http.Request.
func isRequestType(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "http" && sel.Sel.Name == "Request"
}

// scan adds the query parameters fn reads to out. bound maps fn's string
// parameters to the literal its caller passed.
func (s *handlerSource) scan(fn *ast.FuncDecl, bound map[string]string, out *queryReads, seen map[string]bool) {
	key := fmt.Sprintf("%p %v", fn, bound)
	if seen[key] || fn.Body == nil {
		return
	}
	seen[key] = true
	f := &funcScan{
		src: s, fn: fn, bound: maps.Clone(bound), out: out, seen: seen,
		reqs: map[string]bool{}, queryVars: map[string]bool{}, locals: map[string]bool{},
		results: map[string]ast.Expr{},
	}
	if bound == nil {
		f.bound = map[string]string{}
	}
	f.addParams(fn.Type, true)
	ast.Inspect(fn.Body, f.collectNames)
	// Walk with the ancestors of each node, to tell a read of the query or a
	// known use of the request from anything else.
	var stack []ast.Node
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if !f.visit(n, stack) {
			return false
		}
		stack = append(stack, n)
		return true
	})
}

// funcScan is the scan of one function: the names its request and its
// query go by, its own names, and where the reads it finds go.
type funcScan struct {
	src       *handlerSource
	fn        *ast.FuncDecl
	bound     map[string]string // string parameters bound to a caller's constant, until reassigned
	out       *queryReads
	seen      map[string]bool
	reqs      map[string]bool     // the request: *http.Request parameters and variables
	queryVars map[string]bool     // url.Values holding r.URL.Query()
	locals    map[string]bool     // parameters and variables declared in fn
	results   map[string]ast.Expr // named results: fn's by type, its function literals' as nil
}

type param struct {
	name string
	typ  ast.Expr
}

// fields flattens a parameter or result list, one entry per value.
func fields(fl *ast.FieldList) []param {
	var out []param
	if fl == nil {
		return out
	}
	for _, field := range fl.List {
		if len(field.Names) == 0 {
			out = append(out, param{typ: field.Type})
		}
		for _, n := range field.Names {
			out = append(out, param{name: n.Name, typ: field.Type})
		}
	}
	return out
}

// addParams registers ft's parameters and named results. Only fn's own
// results (own) are typed: a request a function literal hands back is not
// followed in its caller, so handing one to it is a problem.
func (f *funcScan) addParams(ft *ast.FuncType, own bool) {
	for _, p := range fields(ft.Params) {
		f.locals[p.name] = true
		if isRequestType(p.typ) {
			f.reqs[p.name] = true
		}
	}
	for _, p := range fields(ft.Results) {
		if p.name != "" {
			f.locals[p.name] = true
			f.results[p.name] = nil
			if own {
				f.results[p.name] = p.typ
			}
		}
	}
}

// collectNames finds the names declared in fn, and those the request and
// its query go by: function literals' request parameters, and the variables
// assigned a request or a query. A bound parameter assigned or redeclared
// is no longer bound.
func (f *funcScan) collectNames(n ast.Node) bool {
	declare := func(id *ast.Ident) {
		f.locals[id.Name] = true
		delete(f.bound, id.Name)
	}
	switch n := n.(type) {
	case *ast.FuncLit:
		f.addParams(n.Type, false)
	case *ast.AssignStmt:
		for i, lhs := range n.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			delete(f.bound, id.Name)
			if n.Tok == token.DEFINE {
				declare(id)
			}
			switch {
			case len(n.Lhs) == len(n.Rhs):
				f.reqs[id.Name] = f.reqs[id.Name] || f.isReq(n.Rhs[i])
				f.queryVars[id.Name] = f.queryVars[id.Name] || f.isQuery(n.Rhs[i])
			case len(n.Rhs) == 1:
				f.reqs[id.Name] = f.reqs[id.Name] || f.returnsRequest(n.Rhs[0], i)
			}
		}
	case *ast.ValueSpec:
		for i, id := range n.Names {
			declare(id)
			if n.Type != nil && isRequestType(n.Type) {
				f.reqs[id.Name] = true
			}
			if i < len(n.Values) {
				f.reqs[id.Name] = f.reqs[id.Name] || f.isReq(n.Values[i])
				f.queryVars[id.Name] = f.queryVars[id.Name] || f.isQuery(n.Values[i])
			}
		}
	case *ast.RangeStmt:
		for _, e := range []ast.Expr{n.Key, n.Value} {
			if id, ok := e.(*ast.Ident); ok {
				declare(id)
			}
		}
	}
	return true
}

// callees resolves call to the package's own declarations it runs: a
// function, or a method of fn's own receiver. A call into another package
// returns its "import/path.Func" instead. Anything else (a method of a field,
// a variable or a call result, a function value) resolves to nothing: its
// type is not known here.
func (f *funcScan) callees(call *ast.CallExpr) (decls []*ast.FuncDecl, external string) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if d := f.src.funcs[fun.Name]; d != nil && !f.locals[fun.Name] {
			return []*ast.FuncDecl{d}, ""
		}
	case *ast.SelectorExpr:
		id, ok := fun.X.(*ast.Ident)
		if !ok {
			return nil, ""
		}
		if !f.locals[id.Name] {
			if path, ok := f.src.imports[f.fn][id.Name]; ok {
				return nil, path + "." + fun.Sel.Name
			}
		}
		if recv := f.fn.Recv; recv != nil && len(recv.List[0].Names) == 1 && recv.List[0].Names[0].Name == id.Name && !f.locals[id.Name] {
			typ := recv.List[0].Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			if t, ok := typ.(*ast.Ident); ok {
				if d := f.src.method(t.Name, fun.Sel.Name); d != nil {
					return []*ast.FuncDecl{d}, ""
				}
			}
		}
	}
	return nil, ""
}

// returnsRequest reports whether e calls one of the package's own functions
// or methods whose result i is a *http.Request: a request it handed back
// (userPrincipal, withAuthIdentity), followed as the request.
func (f *funcScan) returnsRequest(e ast.Expr, i int) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	decls, _ := f.callees(call)
	for _, d := range decls {
		if results := fields(d.Type.Results); i < len(results) && isRequestType(results[i].typ) {
			return true
		}
	}
	return false
}

// isReq: the request itself, r.WithContext(...) / r.Clone(...), or a call
// of the package's own that hands one back (withAuthIdentity(r, id)).
func (f *funcScan) isReq(e ast.Expr) bool {
	if id, ok := e.(*ast.Ident); ok {
		return f.reqs[id.Name]
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "WithContext" || sel.Sel.Name == "Clone") {
		return f.isReq(sel.X)
	}
	return f.returnsRequest(call, 0)
}

// isQueryCall: <request>.URL.Query().
func (f *funcScan) isQueryCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Query" {
		return false
	}
	u, ok := sel.X.(*ast.SelectorExpr)
	return ok && u.Sel.Name == "URL" && f.isReq(u.X)
}

func (f *funcScan) isQuery(e ast.Expr) bool {
	if id, ok := e.(*ast.Ident); ok {
		return f.queryVars[id.Name]
	}
	return f.isQueryCall(e)
}

func (f *funcScan) problem(n ast.Node, what string) {
	p := f.src.fset.Position(n.Pos())
	f.out.problems = append(f.out.problems, fmt.Sprintf("%s:%d %s", filepath.Base(p.Filename), p.Line, what))
}

// constant is the string e names: a literal, a parameter its caller bound
// to one (and fn never reassigns), or a package constant no name declared in
// fn shadows.
func (f *funcScan) constant(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if v, err := strconv.Unquote(e.Value); err == nil && e.Kind == token.STRING {
			return v, true
		}
	case *ast.Ident:
		if v, ok := f.bound[e.Name]; ok {
			return v, true
		}
		if v, ok := f.src.consts[e.Name]; ok && !f.locals[e.Name] {
			return v, true
		}
	}
	return "", false
}

// read records the query parameter arg names.
func (f *funcScan) read(n ast.Node, arg ast.Expr) {
	if v, ok := f.constant(arg); ok {
		f.out.params[v] = true
		return
	}
	f.problem(n, "reads a query parameter whose name is not a constant")
}

// visit handles one node under its ancestors (stack, innermost last), and
// reports whether to walk its children.
func (f *funcScan) visit(n ast.Node, stack []ast.Node) bool {
	var parent, grand ast.Node
	if k := len(stack); k > 0 {
		parent = stack[k-1]
		if k > 1 {
			grand = stack[k-2]
		}
	}
	if call, ok := n.(*ast.CallExpr); ok && slices.ContainsFunc(call.Args, f.isReq) {
		f.follow(call)
	}
	e, ok := n.(ast.Expr)
	if !ok {
		return true
	}
	if f.isQuery(e) {
		f.queryUse(e, parent, grand)
		// Its r.URL.Query selector is part of the read, not a use of its own.
		return !f.isQueryCall(e)
	}
	if f.isReq(e) {
		f.requestUse(e, stack)
	}
	return true
}

// handedTo reports whether e is assigned, by itself, to a variable that is
// not a named result: the only place the request or query may go whole,
// where it is then followed under the variable's name.
func (f *funcScan) handedTo(e ast.Expr, parent ast.Node) (*ast.Ident, bool) {
	switch p := parent.(type) {
	case *ast.AssignStmt:
		if len(p.Lhs) != len(p.Rhs) {
			return nil, false
		}
		for i, rhs := range p.Rhs {
			if id, ok := p.Lhs[i].(*ast.Ident); ok && rhs == e {
				return id, true
			}
		}
	case *ast.ValueSpec:
		for i, v := range p.Values {
			if i < len(p.Names) && v == e {
				return p.Names[i], true
			}
		}
	}
	return nil, false
}

// declaredBy reports whether e is a variable on the left of an assignment or
// declaration (q = ... reassigns the query's variable).
func declaredBy(e ast.Expr, parent ast.Node) bool {
	switch p := parent.(type) {
	case *ast.AssignStmt:
		return slices.Contains(p.Lhs, e)
	case *ast.ValueSpec:
		return slices.ContainsFunc(p.Names, func(id *ast.Ident) bool { return ast.Expr(id) == e })
	}
	return false
}

// queryUse handles the query (r.URL.Query() or a variable holding it) as
// the child of parent: a read of one parameter, a variable it is handed to,
// or a use of the whole.
func (f *funcScan) queryUse(e ast.Expr, parent, grand ast.Node) {
	switch p := parent.(type) {
	case *ast.SelectorExpr:
		if p.X != e {
			return // a field or method that shares the variable's name
		}
		if call, ok := grand.(*ast.CallExpr); ok && call.Fun == p && (p.Sel.Name == "Get" || p.Sel.Name == "Has") && len(call.Args) == 1 {
			f.read(call, call.Args[0])
			return
		}
	case *ast.IndexExpr:
		if p.X == e {
			f.read(p, p.Index)
			return
		}
	}
	if declaredBy(e, parent) {
		return
	}
	if id, ok := f.handedTo(e, parent); ok {
		if _, named := f.results[id.Name]; !named {
			return // q := r.URL.Query(): its reads are found where q is used
		}
	}
	f.problem(e, "uses the query as a whole")
}

// requestUse checks the request (e) under its ancestors: a known field or
// method, an argument of a call (visit follows it), a variable it is handed
// to (followed as the request), a *http.Request result handed back to the
// caller (which follows it), or a nil check.
func (f *funcScan) requestUse(e ast.Expr, stack []ast.Node) {
	var parent, grand ast.Node
	if k := len(stack); k > 0 {
		parent = stack[k-1]
		if k > 1 {
			grand = stack[k-2]
		}
	}
	switch p := parent.(type) {
	case *ast.Field, *ast.CallExpr, *ast.BinaryExpr:
		return // a parameter's declaration; an argument; r == nil
	case *ast.ReturnStmt:
		if f.returnsRequestAt(stack, slices.Index(p.Results, e)) {
			return
		}
	case *ast.SelectorExpr:
		switch {
		case p.X != e:
			return // a field that shares the name (x.r)
		case p.Sel.Name == "URL":
			if sel, ok := grand.(*ast.SelectorExpr); ok && sel.X == p && urlUses[sel.Sel.Name] {
				return
			}
			f.problem(p, "uses r.URL as a whole or a part of it that carries the query")
			return
		case p.Sel.Name == "FormValue":
			if call, ok := grand.(*ast.CallExpr); ok && call.Fun == p && len(call.Args) == 1 {
				f.read(call, call.Args[0])
				return
			}
		case requestUses[p.Sel.Name]:
			return
		}
		f.problem(p, "uses r."+p.Sel.Name)
		return
	case *ast.KeyValueExpr:
		if p.Key == e {
			return // a struct field that shares the name
		}
	}
	if declaredBy(e, parent) {
		return
	}
	if id, ok := f.handedTo(e, parent); ok {
		if typ, named := f.results[id.Name]; !named || isRequestType(typ) {
			return
		}
	}
	f.problem(e, "uses the request in a way this test cannot follow")
}

// returnsRequestAt reports whether the return in stack is fn's own (not a
// function literal's, whose caller does not follow what it returns) and
// fn's result i is a *http.Request, which fn's caller follows.
func (f *funcScan) returnsRequestAt(stack []ast.Node, i int) bool {
	for _, n := range stack {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
	}
	results := fields(f.fn.Type.Results)
	return i >= 0 && i < len(results) && isRequestType(results[i].typ)
}

// follow scans the package's own function or method that call passes the
// request to, binding the string constants it is passed. A call it cannot
// resolve, one into another package that externalRequestUses does not name,
// and a request passed as a parameter of another type are problems.
func (f *funcScan) follow(call *ast.CallExpr) {
	if lit, ok := call.Fun.(*ast.FuncLit); ok {
		// Its body is part of fn's, and scanned with it, under its
		// parameters' names when they are requests.
		params := fields(lit.Type.Params)
		for i, arg := range call.Args {
			if f.isReq(arg) && (i >= len(params) || !isRequestType(params[i].typ)) {
				f.problem(arg, "passes the request as a parameter that is not a *http.Request")
			}
		}
		return
	}
	decls, external := f.callees(call)
	switch {
	case external != "":
		if !externalRequestUses[external] {
			f.problem(call, "passes the request to "+external+": if it does not read the query, name it in externalRequestUses")
		}
		return
	case len(decls) == 0:
		f.problem(call, "passes the request to a function this test cannot resolve (a function value, or a method of anything but the receiver)")
		return
	}
	for _, callee := range decls {
		params := fields(callee.Type.Params)
		next := map[string]string{}
		for i, arg := range call.Args {
			if i >= len(params) {
				break
			}
			if f.isReq(arg) && !isRequestType(params[i].typ) {
				f.problem(arg, "passes the request as a parameter that is not a *http.Request")
			}
			if v, ok := f.constant(arg); ok {
				next[params[i].name] = v
			}
		}
		f.src.scan(callee, next, f.out, f.seen)
	}
}
