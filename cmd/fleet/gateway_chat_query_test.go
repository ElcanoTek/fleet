package main

// The browser gateway's chat routes (internal/webui: the table in routes.go
// and the routes in streams.go, files.go and models.go) against the query
// parameters the chat server's handlers read. Each route builds the upstream
// request itself and decides which query parameters reach the chat server
// (none, the ones it names, or the browser's query unchanged), so a
// parameter a handler reads that its route leaves out never reaches the
// handler from the browser: the request is answered as if the parameter were
// not there, and nothing fails. The bulk delete lost ?label= that way (DELETE
// /api/conversations with all_matching removed every chat the unfiltered mode
// matches, not the labelled ones), and so did the chat list. The web tests
// mock the API and the handler tests call the handlers directly, so only a
// test that sees the gateway in between notices.
//
// The chat server is a ServeMux of prefix patterns whose handlers dispatch
// sub-paths themselves, so the handler a route reaches cannot be read off a
// router the way the orchestrator's can (gateway_query_policy_test.go). The
// link is written down instead: chatQueryReads names, for every query
// parameter a function in internal/httpapi reads from a request, the browser
// routes that reach it and the chat-server route each one calls, or why none
// forwards it. The test reads the reads from the source and fails on one the
// table does not name, so a handler that starts reading a parameter cannot
// merge without that decision; it sends every named parameter through the
// real public tree to the routes the table names and checks the upstream
// path and the parameter, so a route that stops forwarding one fails too;
// and a chat-server route the table says no browser route reaches fails once
// a gateway table row reaches it.
//
// The scan takes every *http.Request parameter in the package for a request
// the chat server received. What it does not see: a new browser route to a
// function whose parameters the table already lists under other routes (add
// the route to their rows); a new route outside the gateway's table that
// reaches a chat-server route listed as unreached; the request or its URL
// handed whole to another function (r.URL to a URL checker, the request to
// another package); and a read in another package (none today).

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/websession"
	"github.com/ElcanoTek/fleet/internal/webui"
)

// chatQueryRead is how the browser reaches one query parameter a chat-server
// function reads.
type chatQueryRead struct {
	// routes maps each browser route ("METHOD /api/pattern") that reaches the
	// function, and must forward the parameter to it, to the chat-server
	// route it calls ("METHOD /pattern").
	routes map[string]string
	// value is the value sent (default "v1"). A route that forwards only
	// certain values (scope=team or scope=shared, archived=true, deep=1) is
	// tried with one it forwards.
	value string
	// notForwarded is why no browser route forwards the parameter. Exactly
	// one of routes and notForwarded is set.
	notForwarded string
	// unreached, with notForwarded, is the chat-server route ("METHOD
	// /pattern") no gateway table row calls, when that is the reason.
	unreached string
}

// chatQueryReads is every query parameter a function in internal/httpapi
// reads from a request, keyed "Function param": a method as "Type.Method",
// a helper handed a request's query under its own name.
var chatQueryReads = map[string]chatQueryRead{
	// The chat list: scope=team and scope=shared are lists of their own;
	// the caller's own chats take archived=true and label= (#258), which the
	// all_matching bulk delete takes too (#279).
	"Server.handleListConversations scope":    {routes: chatList, value: "team"},
	"Server.handleListConversations archived": {routes: chatList, value: "true"},
	"labelFilter label": {routes: map[string]string{
		"GET /api/conversations":    "GET /conversations",
		"DELETE /api/conversations": "DELETE /conversations",
	}},

	// The memory manager names the chat it was opened from (ADR-0129).
	"Server.memories conversation_id": {routes: map[string]string{
		"GET /api/memories": "GET /memories",
	}},

	// One chat: the history window (docs/CHAT-HISTORY-WINDOW.md), and an
	// approval card's read, whose id the browser names in the path.
	"Server.handleConversationGet omit_history": {routes: chatRead},
	"Server.handleConversationGet sent":         {routes: chatRead},
	"parseHistoryWindow limit":                  {routes: chatRead},
	"parseHistoryWindow before":                 {routes: chatRead},
	"parseHistoryWindow from":                   {routes: chatRead},
	"Server.handleConversationGet approval_id": {routes: map[string]string{
		"GET /api/conversations/{id}/approvals/{approvalId}": "GET /conversations/{id}",
	}},
	"Server.handleConversationGet approval_index":  terminalReviewFlag,
	"Server.handleConversationGet settlement_only": terminalReviewFlag,
	"Server.handleConversationTruncate mode":       {routes: chatTruncate},
	"Server.handleConversationTruncate row":        {routes: chatTruncate},
	"Server.handleConversationTruncate after":      {routes: chatTruncate},
	"Server.handleConversationExport format":       {routes: chatExport},
	"Server.handleConversationExport include":      {routes: chatExport},
	"Server.handleScheduleList all": {routes: map[string]string{
		"GET /api/conversations/{id}/schedules": "GET /conversations/{id}/schedules",
	}},
	"Server.handleStream turn_id":           {routes: chatStream},
	"parseLastEventID last_event_id":        {routes: chatStream},
	"Server.handleConversationAudit tool":   auditRead,
	"Server.handleConversationAudit from":   auditRead,
	"Server.handleConversationAudit limit":  auditRead,
	"Server.handleTurnEventsPage cursor":    eventsRead,
	"Server.handleTurnEventsPage direction": eventsRead,
	"Server.handleTurnEventsPage limit":     eventsRead,
	"Server.handleBrowserSessions token": {routes: map[string]string{
		"GET /api/browser-sessions/{id}/view":       "GET /browser-sessions/{id}/view",
		"GET /api/browser-sessions/{id}/copilot.js": "GET /browser-sessions/{id}/copilot.js",
		"POST /api/browser-sessions/{id}/input":     "POST /browser-sessions/{id}/input",
		"POST /api/browser-sessions/{id}/close":     "POST /browser-sessions/{id}/close",
		"GET /api/browser-sessions/{id}/stream":     "GET /browser-sessions/{id}/stream",
	}},
	"Server.search q":            {routes: search},
	"Server.search type":         {routes: search},
	"Server.search limit":        {routes: search},
	"Server.search offset":       {routes: search},
	"Server.projectFiles focus":  {routes: map[string]string{"GET /api/projects/{pid}/files": "GET /projects/{pid}/files"}},
	"Server.connectorPrefs kind": {routes: connectorPrefs},
	"Server.connectorPrefs id":   {routes: connectorPrefs},
	// GET /api/llm-provider-models is the list and forwards no query; the
	// model check is a route of its own.
	"Server.handleLLMProviderModels slug": {routes: map[string]string{"GET /api/model-check": "GET /llm-provider-models"}},
	// FormValue reads the form too: these are fields of the multipart body,
	// which the upload route streams through unread.
	"Server.postSharedFiles folder":      sharedFileUploadField,
	"Server.postSharedFiles description": sharedFileUploadField,

	// Administration. The doctor route forwards deep=1 only; the handler
	// also takes true, yes and on, which the browser never sends.
	"Server.handleDoctor deep":                   {routes: map[string]string{"GET /api/admin/doctor": "GET /admin/doctor"}, value: "1"},
	"Server.handleAdminSettingItem rollout":      {routes: adminSettingReset, value: "true"},
	"Server.handleAdminSettingItem notify_chats": {routes: adminSettingReset, value: "true"},
	"adminChatFilterFromQuery owner":             {routes: adminChatListAndOverview},
	"adminChatFilterFromQuery q":                 {routes: adminChatListAndOverview},
	"adminChatFilterFromQuery active_days":       {routes: adminChatListAndOverview},
	"adminChatFilterFromQuery archived":          {routes: adminChatListAndOverview},
	// The overview reads the same filter but counts every state and has no
	// limit: store.AdminChatOverview ignores these three.
	"adminChatFilterFromQuery deleted":          {routes: adminChatList},
	"adminChatFilterFromQuery state":            {routes: adminChatList},
	"adminChatFilterFromQuery limit":            {routes: adminChatList},
	"Server.handleAdminChatActions limit":       {routes: map[string]string{"GET /api/admin/chat-actions": "GET /admin/chat-actions"}},
	"Server.handleAdminChatItem tail":           {routes: adminChatHistory},
	"Server.handleAdminChatItem before":         {routes: adminChatHistory},
	"Server.handleAdminChatItem max_chars":      {routes: adminChatHistory},
	"Server.handleAdminChatItem tools":          {routes: adminChatHistory},
	"Server.handleAdminChatItem expect_version": {routes: map[string]string{"DELETE /api/admin/chats/{id}/note": "DELETE /admin/chats/{id}/note"}},
	"Server.handleAdminSweep days":              {routes: adminSweep},
	"Server.handleAdminSweep kind":              {routes: adminSweep},
	"Server.handleAdminSweep owner":             {routes: adminSweep},
	"Server.handleAdminSweep include_healthy":   {routes: adminSweep},
	"Server.handleAdminSweep min_bad_runs":      {routes: adminSweep},
	"Server.handleAdminSweep high_spend_usd":    {routes: adminSweep},
	"Server.handleAdminSweep idle_human_days":   {routes: adminSweep},
}

// The routes and reasons chatQueryReads shares between parameters.
var (
	chatList       = map[string]string{"GET /api/conversations": "GET /conversations"}
	chatRead       = map[string]string{"GET /api/conversations/{id}": "GET /conversations/{id}"}
	chatExport     = map[string]string{"GET /api/conversations/{id}/export": "GET /conversations/{id}/export"}
	chatTruncate   = map[string]string{"POST /api/conversations/{id}/truncate": "POST /conversations/{id}/truncate"}
	chatStream     = map[string]string{"GET /api/conversations/{id}/stream": "GET /conversations/{id}/stream"}
	search         = map[string]string{"GET /api/search": "GET /search"}
	connectorPrefs = map[string]string{"DELETE /api/connector-prefs": "DELETE /connector-prefs"}

	adminSettingReset        = map[string]string{"DELETE /api/admin/settings/{key}": "DELETE /admin/settings/{key}"}
	adminChatList            = map[string]string{"GET /api/admin/chats": "GET /admin/chats"}
	adminChatListAndOverview = map[string]string{"GET /api/admin/chats": "GET /admin/chats", "GET /api/admin/chat-overview": "GET /admin/chat-overview"}
	adminChatHistory         = map[string]string{"GET /api/admin/chats/{id}/history": "GET /admin/chats/{id}/history"}
	adminSweep               = map[string]string{"GET /api/admin/sweep": "GET /admin/sweep"}

	terminalReviewFlag = chatQueryRead{notForwarded: "the terminal client's review read (internal/chattui), on the chat listener; " +
		"the browser's chat read has never forwarded it (TestQueryForwardingIsPerRoute)"}
	sharedFileUploadField = chatQueryRead{notForwarded: "a field of the multipart upload body (POST /api/shared-files streams the body; " +
		"the web client never puts it in the query)"}
	auditRead = chatQueryRead{
		notForwarded: "an API read on the chat listener; no browser route reaches it",
		unreached:    "GET /conversations/{id}/audit",
	}
	eventsRead = chatQueryRead{
		notForwarded: "an API read on the chat listener; no browser route reaches it",
		unreached:    "GET /conversations/{id}/events",
	}
)

// TestChatGatewayForwardsTheQueryItsHandlersRead: every query parameter a
// function in internal/httpapi reads from a request is named in
// chatQueryReads, every name there is still read, every browser route named
// there calls the chat-server route named with it and passes the parameter
// on when the browser sends it through the real public tree with a session,
// and no gateway table row calls a chat-server route named as unreached.
func TestChatGatewayForwardsTheQueryItsHandlersRead(t *testing.T) {
	reads := chatServerQueryReads(t)
	// Negative control: the scan must find what handlers are known to read,
	// through a helper and a closure too, or every check below is vacuous.
	for _, k := range []string{"labelFilter label", "Server.handleListConversations scope", "parseHistoryWindow limit", "adminChatFilterFromQuery deleted"} {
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
	tableRows := map[string]string{} // "METHOD /upstream/sample" -> the gateway row calling it
	for _, rt := range webui.BackendRoutes() {
		tableRows[rt.Method+" "+rt.Target] = rt.Pattern
	}
	// The unreached check must be able to see a row.
	if _, ok := tableRows["GET /conversations/x1/schedules"]; !ok {
		t.Fatal("webui.BackendRoutes has no row calling GET /conversations/x1/schedules; the unreached check cannot see a row")
	}
	for _, k := range slices.Sorted(maps.Keys(chatQueryReads)) {
		c := chatQueryReads[k]
		if len(reads[k]) == 0 {
			t.Errorf("chatQueryReads names %q, which nothing in internal/httpapi reads any more", k)
		}
		if (len(c.routes) == 0) == (strings.TrimSpace(c.notForwarded) == "") || (c.unreached != "" && len(c.routes) > 0) {
			t.Errorf("chatQueryReads[%q] must name the routes that forward it or why none does (with the route no browser route reaches, if that is why), and not both", k)
		}
		if c.unreached != "" {
			method, pattern, _ := strings.Cut(c.unreached, " ")
			if row, ok := tableRows[method+" "+samplePath(pattern)]; ok {
				_, param, _ := strings.Cut(k, " ")
				t.Errorf("chatQueryReads[%q] says no browser route reaches %s, but the gateway row %q calls it: name the row in routes, or say why it must not forward ?%s", k, c.unreached, row, param)
			}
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
	if got := sendToChat(t, s, tok, http.MethodGet, "/api/llm-provider-models?slug=v1"); got.route != "GET /llm-provider-models" || got.query.Has("slug") {
		t.Fatalf("GET /api/llm-provider-models?slug=v1 reached %q with ?%s; the probe cannot tell a dropped parameter", got.route, got.query.Encode())
	}
	sent := 0
	for _, k := range slices.Sorted(maps.Keys(chatQueryReads)) {
		c := chatQueryReads[k]
		fn, param, _ := strings.Cut(k, " ")
		value := cmp.Or(c.value, "v1")
		for _, route := range slices.Sorted(maps.Keys(c.routes)) {
			method, pattern, _ := strings.Cut(route, " ")
			upMethod, upPattern, _ := strings.Cut(c.routes[route], " ")
			got := sendToChat(t, s, tok, method, samplePath(pattern)+"?"+url.Values{param: {value}}.Encode())
			switch want := upMethod + " " + samplePath(upPattern); {
			case got.route != want:
				t.Errorf("%s?%s=%s reached the chat server as %q, want %q (chatQueryReads[%q])", route, param, value, got.route, want, k)
			case !got.query.Has(param):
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

// chatCall is the request the chat server received: "METHOD /path" ("" when
// it was not called) and its query.
type chatCall struct {
	route string
	query url.Values
}

// sendToChat sends method path through the public tree with a session and
// returns what reached the chat server.
func sendToChat(t *testing.T, s paritySurface, tok, method, path string) chatCall {
	t.Helper()
	s.chat.reset()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(&http.Cookie{Name: websession.CookieName, Value: tok})
	s.root.ServeHTTP(httptest.NewRecorder(), req)
	s.chat.mu.Lock()
	defer s.chat.mu.Unlock()
	if !s.chat.called {
		return chatCall{query: url.Values{}}
	}
	fields := strings.Fields(s.chat.uri)
	u, err := url.Parse(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	return chatCall{route: fields[0] + " " + u.Path, query: u.Query()}
}

// chatScanControlSource is source written for TestChatQueryScanControls. A
// line ending in "// problem" is one the scan must report.
const chatScanControlSource = `package httpapi

import (
	"net/http"
	"net/url"
)

const keyConst = "k"

// Outbound URL code: no request involved.
func buildURL(base string, v url.Values) string {
	u, _ := url.Parse(base)
	u.RawQuery = v.Encode()
	if u.RawQuery != "" {
		return u.String()
	}
	var w url.Values
	w.Set("a", "b")
	_ = w.Get("a")
	return encodeAll(w)
}

func encodeAll(v url.Values) string { return v.Get("never") }

func (s *Server) urlVar(w http.ResponseWriter, r *http.Request) {
	u := r.URL
	_ = u.Query().Get("x")
	q := u.Query()
	_ = q["y"]
	_ = q.Has(keyConst)
}

func helperCaller(r *http.Request) { _ = parseWindow(r.URL.Query()) }

func parseWindow(q url.Values) string { return q.Get("limit") }

func closure(r *http.Request) {
	q := r.URL.Query()
	on := func(k string) bool { return q.Get(k) == "1" }
	_ = on("a") || on("b")
}

func form(r *http.Request) { _ = r.FormValue("f") }

func derived(r *http.Request) {
	r2 := r.WithContext(nil)
	_ = r2.URL.Query().Get("w")
}

func whole(r *http.Request, name string) {
	_ = r.URL.RawQuery // problem
	u := r.URL
	_ = u.RawQuery              // problem
	_ = r.RequestURI            // problem
	_ = r.Form                  // problem
	_ = r.URL.Query().Get(name) // problem
	takesAll(r.URL.Query())     // problem
}

func takesAll(q any) {}
`

// TestChatQueryScanControls holds the scan to what it must and must not
// report, on source written for it: outbound URL code is not a request's
// query; a request's URL held in a variable, a helper handed the query, a
// closure keyed by its callers, FormValue and a request from WithContext are
// reads; the whole query of a request is a problem.
func TestChatQueryScanControls(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "control.go", chatScanControlSource, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	reads, problems := scanChatFiles(fset, []*ast.File{f})
	want := []string{
		"Server.urlVar k", "Server.urlVar x", "Server.urlVar y",
		"closure a", "closure b", "derived w", "form f", "parseWindow limit",
	}
	if got := slices.Sorted(maps.Keys(reads)); !slices.Equal(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
	var wantAt []string
	for i, line := range strings.Split(chatScanControlSource, "\n") {
		if strings.HasSuffix(line, "// problem") {
			wantAt = append(wantAt, "control.go:"+strconv.Itoa(i+1))
		}
	}
	gotAt := make([]string, 0, len(problems))
	for _, p := range problems {
		gotAt = append(gotAt, strings.Fields(p)[0])
	}
	if !slices.Equal(gotAt, wantAt) {
		t.Errorf("problems at %v, want %v:\n%s", gotAt, wantAt, strings.Join(problems, "\n"))
	}
}

// chatServerQueryReads maps "Function param" to where in internal/httpapi
// it is read from a request. It fails the test on a read it cannot name.
func chatServerQueryReads(t *testing.T) map[string][]string {
	t.Helper()
	fset, files := parseGoPackage(t, "internal/httpapi")
	if len(files) < 50 {
		t.Fatalf("parsed %d files from internal/httpapi; the package looks missing", len(files))
	}
	reads, problems := scanChatFiles(fset, files)
	for _, p := range problems {
		t.Error(p)
	}
	return reads
}

// scanChatFiles scans every top-level declaration of files (one package)
// for the query parameters it reads from a request, and returns them, keyed
// "Function param" with where each is read, and the uses it could not
// follow, in source order.
func scanChatFiles(fset *token.FileSet, files []*ast.File) (map[string][]string, []string) {
	src := &chatSource{fset: fset, funcs: map[string]*ast.FuncDecl{}, consts: map[string]string{}, reads: map[string][]string{}, seen: map[string]bool{}, problems: map[token.Pos]string{}}
	for _, f := range files {
		addStringConsts(f, src.consts)
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				src.funcs[fd.Name.Name] = fd
			}
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			src.scan(d, nil)
		}
	}
	for k, at := range src.reads {
		slices.Sort(at)
		src.reads[k] = slices.Compact(at)
	}
	problems := make([]string, 0, len(src.problems))
	for _, pos := range slices.Sorted(maps.Keys(src.problems)) {
		problems = append(problems, src.problems[pos])
	}
	return src.reads, problems
}

// chatSource is a package being scanned: its functions, its string
// constants, the reads and problems found so far, and the scans done.
type chatSource struct {
	fset     *token.FileSet
	funcs    map[string]*ast.FuncDecl
	consts   map[string]string
	reads    map[string][]string
	problems map[token.Pos]string
	seen     map[string]bool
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

// paramIndex is the position of the parameter called name in ft, or -1.
func paramIndex(ft *ast.FuncType, name string) int {
	for i, p := range fields(ft.Params) {
		if p.name == name {
			return i
		}
	}
	return -1
}

// declScan is the scan of one top-level declaration.
type declScan struct {
	src       *chatSource
	name      string
	reqs      map[string]bool            // names holding a request
	urlVars   map[string]bool            // names holding a request's URL
	queryVars map[string]bool            // names holding a request's query
	locals    map[string]bool            // every name the declaration binds
	closures  map[*ast.FuncLit]string    // name := func(...): the name a closure is called by
	calls     map[string][]*ast.CallExpr // the calls of each local name
}

// scan files the query reads in the top-level declaration d under its name.
// bound names d's url.Values parameters that a caller handed a request's
// query (scan follows the call); a declaration is also scanned on its own,
// where only its *http.Request parameters are requests.
//
// It is syntactic and fails closed. A request is a *http.Request parameter
// or variable, or one made from it (r.WithContext, r.Clone, r2 := r); its
// URL is R.URL or a variable holding it; its query is URL.Query(), a
// variable holding that, or a bound parameter. The query may only be read
// by a constant name (.Get, .Has, [name]; or a parameter of a local closure
// that every call passes a constant), held in a variable, or handed to one
// of the package's own functions as its url.Values parameter (that function
// is scanned with it, its reads filed under its own name). R.FormValue(name)
// is a read. The URL's RawQuery and the request's RequestURI and Form, which
// carry the whole query, are problems.
func (src *chatSource) scan(d ast.Decl, bound map[string]bool) {
	key := fmt.Sprintf("%p %v", d, slices.Sorted(maps.Keys(bound)))
	if src.seen[key] {
		return
	}
	src.seen[key] = true
	s := &declScan{
		src: src, name: declName(d),
		reqs: map[string]bool{}, urlVars: map[string]bool{}, queryVars: map[string]bool{},
		locals: map[string]bool{}, closures: map[*ast.FuncLit]string{}, calls: map[string][]*ast.CallExpr{},
	}
	maps.Copy(s.queryVars, bound)
	_, isFunc := d.(*ast.FuncDecl)
	ast.Inspect(d, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncType:
			for _, fl := range []*ast.FieldList{n.Params, n.Results} {
				for _, p := range fields(fl) {
					s.locals[p.name] = true
					if isRequestType(p.typ) {
						s.reqs[p.name] = true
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
				if len(n.Lhs) == len(n.Rhs) {
					s.bind(id, n.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if isFunc {
					s.locals[id.Name] = true
				}
				if n.Type != nil && isRequestType(n.Type) {
					s.reqs[id.Name] = true
				}
				if i < len(n.Values) {
					s.bind(id, n.Values[i])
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
}

// bind records what the variable id is given: a request, its URL, its
// query, or a closure.
func (s *declScan) bind(id *ast.Ident, v ast.Expr) {
	switch {
	case s.isReq(v):
		s.reqs[id.Name] = true
	case s.isRequestURL(v):
		s.urlVars[id.Name] = true
	case s.isQueryCall(v):
		s.queryVars[id.Name] = true
	}
	if lit, ok := v.(*ast.FuncLit); ok {
		s.closures[lit] = id.Name
	}
}

// isReq: a request, or r.WithContext(...) / r.Clone(...) of one.
func (s *declScan) isReq(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return s.reqs[e.Name]
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "WithContext" || sel.Sel.Name == "Clone") {
			return s.isReq(sel.X)
		}
	}
	return false
}

// isRequestURL: R.URL, or a variable holding it.
func (s *declScan) isRequestURL(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return s.urlVars[e.Name]
	case *ast.SelectorExpr:
		return e.Sel.Name == "URL" && s.isReq(e.X)
	}
	return false
}

// isQueryCall: <request URL>.Query().
func (s *declScan) isQueryCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Query" && s.isRequestURL(sel.X)
}

func (s *declScan) isQuery(e ast.Expr) bool {
	if id, ok := e.(*ast.Ident); ok {
		return s.queryVars[id.Name]
	}
	return s.isQueryCall(e)
}

func (s *declScan) problem(n ast.Node, what string) {
	p := s.src.fset.Position(n.Pos())
	s.src.problems[n.Pos()] = filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line) + " (" + s.name + ") " + what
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
	s.src.reads[k] = append(s.src.reads[k], filepath.Base(p.Filename)+":"+strconv.Itoa(p.Line))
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
		switch {
		case n.Sel.Name == "RawQuery" && s.isRequestURL(n.X):
			s.problem(n, "uses the request URL's RawQuery, which carries the whole query")
		case (n.Sel.Name == "RequestURI" || n.Sel.Name == "Form") && s.isReq(n.X):
			s.problem(n, "uses the request's "+n.Sel.Name+", which carries the whole query")
		case n.Sel.Name == "FormValue" && s.isReq(n.X):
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
	if !s.queryUse(e, parent, grand, stack) {
		s.problem(e, "uses the query in a way this test cannot follow: read it by a constant name, or hand it to a function of the package's own as its url.Values parameter")
	}
	// X.URL.Query()'s own parts are not uses of their own.
	return !s.isQueryCall(e)
}

// queryUse handles the query e as the child of parent: a read of one
// parameter (filed), a variable it is held in, or the url.Values argument
// of one of the package's own functions (scanned with it). It reports false
// for any other use.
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
			return true // var q = ...: its reads are found where it is used
		}
		i := slices.Index(p.Values, e)
		return i >= 0 && i < len(p.Names) && s.queryVars[p.Names[i].Name]
	case *ast.CallExpr:
		return s.handToOwnHelper(p, e)
	}
	return false
}

// handToOwnHelper scans the package's own function that call hands the
// query e to as its url.Values parameter, with that parameter bound to the
// query, and reports whether there was one.
func (s *declScan) handToOwnHelper(call *ast.CallExpr, e ast.Expr) bool {
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || s.locals[fn.Name] {
		return false
	}
	callee := s.src.funcs[fn.Name]
	if callee == nil {
		return false
	}
	params := fields(callee.Type.Params)
	i := slices.Index(call.Args, e)
	if i < 0 || i >= len(params) || !isURLValues(params[i].typ) || params[i].name == "" {
		return false
	}
	s.src.scan(callee, map[string]bool{params[i].name: true})
	return true
}
