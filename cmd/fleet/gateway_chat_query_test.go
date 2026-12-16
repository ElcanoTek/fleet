package main

// The browser gateway's chat routes (internal/webui routes.go and its
// neighbours) against the query parameters the chat server's handlers read.
// Each route builds the upstream request itself and forwards only the
// parameters it names, so a parameter a handler reads that its route leaves
// out never reaches the handler from the browser: the request is answered as
// if the parameter were not there, and nothing fails. The bulk delete lost
// ?label= that way (DELETE /api/conversations with all_matching removed every
// chat the unfiltered mode matches, not the labelled ones), and so did the
// chat list. The web tests mock the API and the handler tests call the
// handlers directly, so only a test that sees the gateway in between notices.
//
// The chat server is a ServeMux of prefix patterns whose handlers dispatch
// sub-paths themselves, so the handler a route reaches cannot be read off a
// router the way the orchestrator's can (gateway_query_policy_test.go). The
// link is written down instead: chatQueryReads names, for every query
// parameter a function in internal/httpapi reads, the browser routes that
// reach it, or why none forwards it. The test reads the reads from the source
// and fails on one the table does not name, so a handler that starts reading
// a parameter cannot merge without that decision; and it sends every named
// parameter through the real public tree to the routes the table names, so a
// route that stops forwarding one fails too.
//
// What it does not see: a new browser route to a function whose parameters
// the table already lists under other routes (add the route to their rows),
// and a read in another package that a handler hands the request to (none
// does today).

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/websession"
)

// chatQueryRead is how the browser reaches one query parameter a chat-server
// function reads.
type chatQueryRead struct {
	// routes are the browser routes ("METHOD /api/pattern") that reach the
	// function and forward the parameter to it.
	routes []string
	// value is the value sent (default "v1"). A route that forwards only the
	// values its handler acts on (scope=team, deep=1) is tried with one.
	value string
	// notForwarded is why no browser route forwards the parameter. Exactly
	// one of routes and notForwarded is set.
	notForwarded string
}

// chatQueryReads is every query parameter a function in internal/httpapi
// reads, keyed "Function param": a method as "Type.Method", a helper that
// reads a url.Values (or the request) under its own name.
var chatQueryReads = map[string]chatQueryRead{
	// The chat list: scope=team and scope=shared are lists of their own;
	// the caller's own chats take archived=true and label= (#258).
	"Server.handleListConversations scope":    {routes: []string{"GET /api/conversations"}, value: "team"},
	"Server.handleListConversations archived": {routes: []string{"GET /api/conversations"}, value: "true"},
	"Server.handleListConversations label":    {routes: []string{"GET /api/conversations"}},
	// The all_matching bulk delete's filter (#279).
	"Server.listOrCreateConversations label": {routes: []string{"DELETE /api/conversations"}},

	// One chat: the history window (docs/CHAT-HISTORY-WINDOW.md), and an
	// approval card's read, whose id the browser names in the path.
	"Server.handleConversationGet omit_history": {routes: []string{"GET /api/conversations/{id}"}},
	"parseHistoryWindow limit":                  {routes: []string{"GET /api/conversations/{id}"}},
	"parseHistoryWindow before":                 {routes: []string{"GET /api/conversations/{id}"}},
	"parseHistoryWindow from":                   {routes: []string{"GET /api/conversations/{id}"}},
	"Server.handleConversationGet approval_id":  {routes: []string{"GET /api/conversations/{id}/approvals/{approvalId}"}},
	"Server.handleConversationGet approval_index": {notForwarded: "the terminal client's review read (internal/chattui), on the chat listener; " +
		"the browser's chat read has never forwarded it (TestQueryForwardingIsPerRoute)"},
	"Server.handleConversationGet settlement_only": {notForwarded: "the terminal client's review read (internal/chattui), on the chat listener; " +
		"the browser's chat read has never forwarded it (TestQueryForwardingIsPerRoute)"},
	"Server.handleConversationTruncate mode":  {routes: []string{"POST /api/conversations/{id}/truncate"}},
	"Server.handleConversationExport format":  {routes: []string{"GET /api/conversations/{id}/export"}},
	"Server.handleConversationExport include": {routes: []string{"GET /api/conversations/{id}/export"}},
	"Server.handleScheduleList all":           {routes: []string{"GET /api/conversations/{id}/schedules"}},
	"Server.handleStream turn_id":             {routes: []string{"GET /api/conversations/{id}/stream"}},
	"parseLastEventID last_event_id":          {routes: []string{"GET /api/conversations/{id}/stream"}},
	"Server.handleConversationAudit tool":     {notForwarded: "GET /conversations/{id}/audit is an API read on the chat listener; no browser route reaches it"},
	"Server.handleConversationAudit from":     {notForwarded: "GET /conversations/{id}/audit is an API read on the chat listener; no browser route reaches it"},
	"Server.handleConversationAudit limit":    {notForwarded: "GET /conversations/{id}/audit is an API read on the chat listener; no browser route reaches it"},
	"Server.handleTurnEventsPage cursor":      {notForwarded: "GET /conversations/{id}/events is an API read on the chat listener; no browser route reaches it"},
	"Server.handleTurnEventsPage direction":   {notForwarded: "GET /conversations/{id}/events is an API read on the chat listener; no browser route reaches it"},
	"Server.handleTurnEventsPage limit":       {notForwarded: "GET /conversations/{id}/events is an API read on the chat listener; no browser route reaches it"},
	"Server.handleBrowserSessions token":      {routes: browserSessionRoutes},
	"Server.search q":                         {routes: []string{"GET /api/search"}},
	"Server.search type":                      {routes: []string{"GET /api/search"}},
	"Server.search limit":                     {routes: []string{"GET /api/search"}},
	"Server.search offset":                    {routes: []string{"GET /api/search"}},
	"Server.projectFiles focus":               {routes: []string{"GET /api/projects/{pid}/files"}},
	"Server.connectorPrefs kind":              {routes: []string{"DELETE /api/connector-prefs"}},
	"Server.connectorPrefs id":                {routes: []string{"DELETE /api/connector-prefs"}},
	// GET /api/llm-provider-models is the list and forwards no query; the
	// model check is a route of its own.
	"Server.handleLLMProviderModels slug": {routes: []string{"GET /api/model-check"}},
	// FormValue reads the form too: these are fields of the multipart body,
	// which the upload route streams through unread.
	"Server.postSharedFiles folder":      {notForwarded: "a field of the multipart upload body (POST /api/shared-files streams the body; the web client never puts it in the query)"},
	"Server.postSharedFiles description": {notForwarded: "a field of the multipart upload body (POST /api/shared-files streams the body; the web client never puts it in the query)"},

	// Administration.
	"Server.handleDoctor deep":                   {routes: []string{"GET /api/admin/doctor"}, value: "1"},
	"Server.handleAdminSettingItem rollout":      {routes: []string{"DELETE /api/admin/settings/{key}"}, value: "true"},
	"Server.handleAdminSettingItem notify_chats": {routes: []string{"DELETE /api/admin/settings/{key}"}, value: "true"},
	"adminChatFilterFromQuery owner":             {routes: []string{"GET /api/admin/chats", "GET /api/admin/chat-overview"}},
	"adminChatFilterFromQuery q":                 {routes: []string{"GET /api/admin/chats", "GET /api/admin/chat-overview"}},
	"adminChatFilterFromQuery active_days":       {routes: []string{"GET /api/admin/chats", "GET /api/admin/chat-overview"}},
	"adminChatFilterFromQuery archived":          {routes: []string{"GET /api/admin/chats", "GET /api/admin/chat-overview"}},
	// The overview reads the same filter but counts every state and has no
	// limit: store.AdminChatOverview ignores these three.
	"adminChatFilterFromQuery deleted":          {routes: []string{"GET /api/admin/chats"}},
	"adminChatFilterFromQuery state":            {routes: []string{"GET /api/admin/chats"}},
	"adminChatFilterFromQuery limit":            {routes: []string{"GET /api/admin/chats"}},
	"Server.handleAdminChatActions limit":       {routes: []string{"GET /api/admin/chat-actions"}},
	"Server.handleAdminChatItem tail":           {routes: []string{"GET /api/admin/chats/{id}/history"}},
	"Server.handleAdminChatItem before":         {routes: []string{"GET /api/admin/chats/{id}/history"}},
	"Server.handleAdminChatItem max_chars":      {routes: []string{"GET /api/admin/chats/{id}/history"}},
	"Server.handleAdminChatItem tools":          {routes: []string{"GET /api/admin/chats/{id}/history"}},
	"Server.handleAdminChatItem expect_version": {routes: []string{"DELETE /api/admin/chats/{id}/note"}},
	"Server.handleAdminSweep days":              {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep kind":              {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep owner":             {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep include_healthy":   {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep min_bad_runs":      {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep high_spend_usd":    {routes: []string{"GET /api/admin/sweep"}},
	"Server.handleAdminSweep idle_human_days":   {routes: []string{"GET /api/admin/sweep"}},
}

// browserSessionRoutes are the co-piloted browser session's routes: every
// one reaches handleBrowserSessions, which reads the view token first.
var browserSessionRoutes = []string{
	"GET /api/browser-sessions/{id}/view",
	"GET /api/browser-sessions/{id}/copilot.js",
	"POST /api/browser-sessions/{id}/input",
	"POST /api/browser-sessions/{id}/close",
	"GET /api/browser-sessions/{id}/stream",
}

// TestChatGatewayForwardsTheQueryItsHandlersRead: every query parameter a
// function in internal/httpapi reads is named in chatQueryReads, every name
// there is still read, and every route named there receives the parameter
// when the browser sends it through the real public tree with a session.
func TestChatGatewayForwardsTheQueryItsHandlersRead(t *testing.T) {
	reads := chatServerQueryReads(t)
	// Negative control: the scan must find what handlers are known to read,
	// through a helper and a closure too, or every check below is vacuous.
	for _, k := range []string{"Server.listOrCreateConversations label", "Server.handleListConversations label", "parseHistoryWindow limit", "adminChatFilterFromQuery deleted"} {
		if len(reads[k]) == 0 {
			t.Fatalf("the scan of internal/httpapi did not find %q; it cannot see the reads it exists to find", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(reads)) {
		if _, ok := chatQueryReads[k]; !ok {
			fn, param, _ := strings.Cut(k, " ")
			t.Errorf("%s reads ?%s (%s), which chatQueryReads does not name: list the browser routes that reach it, which must forward it, or say why none does", fn, param, strings.Join(reads[k], ", "))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(chatQueryReads)) {
		c := chatQueryReads[k]
		if len(reads[k]) == 0 {
			t.Errorf("chatQueryReads names %q, which nothing in internal/httpapi reads any more", k)
		}
		if (len(c.routes) == 0) == (strings.TrimSpace(c.notForwarded) == "") {
			t.Errorf("chatQueryReads[%q] must name the routes that forward it or why none does, and not both", k)
		}
	}

	// GET /api/model-check reads the OpenRouter catalog after the chat
	// server answers; with the catalog off it answers without a fetch.
	t.Setenv("FLEET_DISABLE_OPENROUTER_MODELS", "1")
	s := newParitySurface(t)
	tok, err := websession.NewHMAC(paritySecret).Mint("alice@example.com", "e1")
	if err != nil {
		t.Fatal(err)
	}
	// The probe must see a route that drops a parameter: the model list
	// forwards no query (the model check is its own route).
	if got, reached := sendToChat(t, s, tok, http.MethodGet, "/api/llm-provider-models?slug=v1"); !reached || got.Has("slug") {
		t.Fatalf("GET /api/llm-provider-models?slug=v1 reached the chat server = %v with ?%s; the probe cannot tell a dropped parameter", reached, got.Encode())
	}
	sent := 0
	for _, k := range slices.Sorted(maps.Keys(chatQueryReads)) {
		c := chatQueryReads[k]
		fn, param, _ := strings.Cut(k, " ")
		value := cmp.Or(c.value, "v1")
		for _, route := range c.routes {
			method, pattern, _ := strings.Cut(route, " ")
			got, reached := sendToChat(t, s, tok, method, samplePath(pattern)+"?"+url.Values{param: {value}}.Encode())
			switch {
			case !reached:
				t.Errorf("%s?%s=%s did not reach the chat server; chatQueryReads[%q] names a route the gateway does not forward", route, param, value, k)
			case !got.Has(param):
				t.Errorf("%s drops ?%s=%s, which %s reads: forward it in the gateway's route (internal/webui), or say in chatQueryReads why the browser must not reach it", route, param, value, fn)
			}
			sent++
		}
	}
	// A table that silently empties would make this test vacuous.
	if sent < 40 {
		t.Fatalf("sent %d parameters; chatQueryReads looks truncated", sent)
	}
}

// sendToChat sends method path through the public tree with a session and
// returns the query the chat server received, and whether it was called.
func sendToChat(t *testing.T, s paritySurface, tok, method, path string) (url.Values, bool) {
	t.Helper()
	s.chat.reset()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(&http.Cookie{Name: websession.CookieName, Value: tok})
	s.root.ServeHTTP(httptest.NewRecorder(), req)
	s.chat.mu.Lock()
	defer s.chat.mu.Unlock()
	if !s.chat.called {
		return url.Values{}, false
	}
	u, err := url.Parse(strings.Fields(s.chat.uri)[1])
	if err != nil {
		t.Fatal(err)
	}
	return u.Query(), true
}

// chatServerQueryReads maps "Function param" to where in internal/httpapi
// it is read. It fails the test on a read it cannot name.
func chatServerQueryReads(t *testing.T) map[string][]string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(thisFile), "..", "..", "internal", "httpapi")
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	p := &chatSource{fset: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, consts: map[string]string{}, out: map[string][]string{}}
	var parsed []*ast.File
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					p.funcs[d.Name.Name] = d
				}
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								p.consts[n.Name], _ = strconv.Unquote(lit.Value)
							}
						}
					}
				}
			}
		}
	}
	if len(parsed) < 50 {
		t.Fatalf("parsed %d files from %s; the package looks missing", len(parsed), dir)
	}
	for _, f := range parsed {
		for _, d := range f.Decls {
			for _, problem := range p.scan(d) {
				t.Error(problem)
			}
		}
	}
	return p.out
}

// chatSource is internal/httpapi parsed: its functions, its string
// constants, and the reads found so far.
type chatSource struct {
	fset   *token.FileSet
	funcs  map[string]*ast.FuncDecl
	consts map[string]string
	out    map[string][]string
}

// declName is the name a top-level declaration's reads are filed under.
func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return d.Name.Name
		}
		typ := d.Recv.List[0].Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		if id, ok := typ.(*ast.Ident); ok {
			return id.Name + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range d.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				for _, n := range vs.Names {
					names = append(names, n.Name)
				}
			}
		}
		return strings.Join(names, ",")
	}
	return "?"
}

// isURLValues reports whether e is the type url.Values.
func isURLValues(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "url" && sel.Sel.Name == "Values"
}

// isURLQueryCall: <anything>.URL.Query().
func isURLQueryCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Query" {
		return false
	}
	u, ok := sel.X.(*ast.SelectorExpr)
	return ok && u.Sel.Name == "URL"
}

// paramIndex is the position of the parameter called name in ft, or -1.
func paramIndex(ft *ast.FuncType, name string) int {
	i := 0
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			i++
		}
		for _, n := range field.Names {
			if n.Name == name {
				return i
			}
			i++
		}
	}
	return -1
}

// declScan is the scan of one top-level declaration.
type declScan struct {
	src       *chatSource
	name      string
	queryVars map[string]bool            // variables and parameters holding a query
	locals    map[string]bool            // every name the declaration binds
	closures  map[*ast.FuncLit]string    // name := func(...): the name a closure is called by
	calls     map[string][]*ast.CallExpr // the calls of each local name
	problems  []string
}

// scan files the query reads in one top-level declaration under its name
// and returns what it could not follow. It is syntactic and fails closed: a
// query (X.URL.Query(), a variable holding one, or a url.Values parameter)
// may only be read by a constant name (.Get, .Has, [name]; or a parameter of
// a local closure that every call passes a constant), held in a variable, or
// handed to one of the package's own functions as its url.Values parameter
// (whose reads are filed under that function); FormValue is a read by such a
// name; and .RawQuery, .RequestURI and .Form, which carry the whole query,
// are problems.
func (src *chatSource) scan(d ast.Decl) []string {
	s := &declScan{
		src: src, name: declName(d),
		queryVars: map[string]bool{}, locals: map[string]bool{},
		closures: map[*ast.FuncLit]string{}, calls: map[string][]*ast.CallExpr{},
	}
	_, isFunc := d.(*ast.FuncDecl)
	ast.Inspect(d, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncType:
			for _, fl := range []*ast.FieldList{n.Params, n.Results} {
				if fl == nil {
					continue
				}
				for _, field := range fl.List {
					for _, id := range field.Names {
						s.locals[id.Name] = true
						if isURLValues(field.Type) {
							s.queryVars[id.Name] = true
						}
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if n.Tok == token.DEFINE {
					s.locals[id.Name] = true
				}
				if len(n.Lhs) != len(n.Rhs) {
					continue
				}
				if isURLQueryCall(n.Rhs[i]) {
					s.queryVars[id.Name] = true
				}
				if lit, ok := n.Rhs[i].(*ast.FuncLit); ok {
					s.closures[lit] = id.Name
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if isFunc {
					s.locals[id.Name] = true
				}
				if (n.Type != nil && isURLValues(n.Type)) || (i < len(n.Values) && isURLQueryCall(n.Values[i])) {
					s.queryVars[id.Name] = true
				}
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok {
				s.calls[id.Name] = append(s.calls[id.Name], n)
			}
		}
		return true
	})

	var stack []ast.Node
	ast.Inspect(d, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if !s.visit(n, stack) {
			return false
		}
		stack = append(stack, n)
		return true
	})
	return s.problems
}

func (s *declScan) problem(n ast.Node, what string) {
	p := s.src.fset.Position(n.Pos())
	s.problems = append(s.problems, filepath.Base(p.Filename)+":"+strconv.Itoa(p.Line)+" ("+s.name+") "+what)
}

func (s *declScan) isQuery(e ast.Expr) bool {
	if id, ok := e.(*ast.Ident); ok {
		return s.queryVars[id.Name]
	}
	return isURLQueryCall(e)
}

// read files the query parameter arg names, read at n under stack.
func (s *declScan) read(n ast.Node, arg ast.Expr, stack []ast.Node) {
	switch a := arg.(type) {
	case *ast.BasicLit:
		if key, err := strconv.Unquote(a.Value); err == nil && a.Kind == token.STRING {
			s.file(n, key)
			return
		}
	case *ast.Ident:
		if key, ok := s.src.consts[a.Name]; ok && !s.locals[a.Name] {
			s.file(n, key)
			return
		}
		// A parameter of the closure the read is in (on := func(k string)
		// bool { return q.Get(k) == "1" }): every call names the key.
		for i := len(stack) - 1; i >= 0; i-- {
			lit, ok := stack[i].(*ast.FuncLit)
			if !ok {
				continue
			}
			at := paramIndex(lit.Type, a.Name)
			if at < 0 {
				continue
			}
			name, bound := s.closures[lit]
			if !bound || len(s.calls[name]) == 0 {
				break
			}
			for _, call := range s.calls[name] {
				if at >= len(call.Args) {
					s.problem(call, "calls "+name+" without the parameter it reads the query by")
					continue
				}
				s.read(call, call.Args[at], nil)
			}
			return
		}
	}
	s.problem(n, "reads a query parameter whose name is not a constant")
}

func (s *declScan) file(n ast.Node, key string) {
	p := s.src.fset.Position(n.Pos())
	k := s.name + " " + key
	s.src.out[k] = append(s.src.out[k], filepath.Base(p.Filename)+":"+strconv.Itoa(p.Line))
}

// visit handles one node under its ancestors (stack, innermost last), and
// reports whether to walk its children.
func (s *declScan) visit(n ast.Node, stack []ast.Node) bool {
	var parent, grand ast.Node
	if k := len(stack); k > 0 {
		parent = stack[k-1]
		if k > 1 {
			grand = stack[k-2]
		}
	}
	switch n := n.(type) {
	case *ast.Field:
		return false // a parameter, a result or a struct field: names and types
	case *ast.SelectorExpr:
		switch n.Sel.Name {
		case "RawQuery", "RequestURI", "Form":
			s.problem(n, "uses ."+n.Sel.Name+", which carries the whole query")
		case "FormValue":
			if call, ok := parent.(*ast.CallExpr); ok && call.Fun == n && len(call.Args) == 1 {
				s.read(call, call.Args[0], stack)
			} else {
				s.problem(n, "uses FormValue other than as a call by name")
			}
		}
	}
	e, ok := n.(ast.Expr)
	if !ok || !s.isQuery(e) {
		return true
	}
	if s.queryUse(e, parent, grand, stack) {
		// Past a read, X.URL.Query()'s own parts are not uses of their own.
		return !isURLQueryCall(e)
	}
	s.problem(e, "uses the query in a way this test cannot follow: read it by a constant name, or hand it to a function of the package's own as its url.Values parameter")
	return !isURLQueryCall(e)
}

// queryUse handles the query e as the child of parent: a read of one
// parameter (filed), a variable it is bound to, or the url.Values argument
// of one of the package's own functions. It reports false for any other use.
func (s *declScan) queryUse(e ast.Expr, parent, grand ast.Node, stack []ast.Node) bool {
	switch p := parent.(type) {
	case *ast.SelectorExpr:
		if p.X != e {
			return true // a field that shares the variable's name
		}
		if call, ok := grand.(*ast.CallExpr); ok && call.Fun == p && (p.Sel.Name == "Get" || p.Sel.Name == "Has") && len(call.Args) == 1 {
			s.read(call, call.Args[0], stack)
			return true
		}
	case *ast.IndexExpr:
		if p.X == e {
			s.read(p, p.Index, stack)
			return true
		}
	case *ast.AssignStmt:
		if slices.Contains(p.Lhs, e) {
			return true // q = ...: its reads are found where it is used
		}
		if i := slices.Index(p.Rhs, e); i >= 0 && len(p.Lhs) == len(p.Rhs) {
			id, ok := p.Lhs[i].(*ast.Ident)
			return ok && s.queryVars[id.Name]
		}
	case *ast.ValueSpec:
		if slices.ContainsFunc(p.Names, func(id *ast.Ident) bool { return ast.Expr(id) == e }) {
			return true // var q url.Values: its reads are found where it is used
		}
		i := slices.Index(p.Values, e)
		return i >= 0 && i < len(p.Names) && s.queryVars[p.Names[i].Name]
	case *ast.CallExpr:
		return s.passesToOwnHelper(p, e)
	}
	return false
}

// passesToOwnHelper reports whether call hands e to one of the package's own
// functions as its url.Values parameter: that function's reads are filed
// under its own name.
func (s *declScan) passesToOwnHelper(call *ast.CallExpr, e ast.Expr) bool {
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || s.locals[fn.Name] {
		return false
	}
	callee := s.src.funcs[fn.Name]
	if callee == nil {
		return false
	}
	var params []ast.Expr
	for _, field := range callee.Type.Params.List {
		for range max(len(field.Names), 1) {
			params = append(params, field.Type)
		}
	}
	i := slices.Index(call.Args, e)
	return i >= 0 && i < len(params) && isURLValues(params[i])
}
