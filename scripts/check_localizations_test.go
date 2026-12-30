// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"encoding/json"
	"flag"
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
	"unicode"
)

var updateLocalizations = flag.Bool("update-localizations", false, "regenerate the browser's known HTTP error messages")

type localizedErrorFormat struct {
	Message string   `json:"message"`
	Fields  []string `json:"fields"`
}

type localizedErrors struct {
	Exact     []string               `json:"exact"`
	Formatted []localizedErrorFormat `json:"formatted"`
}

var goMessageFormat = regexp.MustCompile(`%%|%[-+ #0]*(?:\d+)?(?:\.\d+)?[sqvdwf]`)

// The browser translates known HTTP errors at the display boundary. Keeping
// this inventory tied to the handlers avoids either missing newly-added UI
// validation messages or guessing translations for arbitrary tool output.
func TestBackendErrorCatalog(t *testing.T) {
	root := repoRoot(t)
	messages := map[string]bool{}
	packages := goPackages{root: root, parsed: map[string]*goPackage{}}
	var sentinels, types []errorRef
	for _, dir := range handlerDirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			pkg := packages.load(t, rel)
			for _, file := range pkg.sortedFiles() {
				source := pkg.files[file]
				ast.Inspect(source, func(node ast.Node) bool {
					switch typed := node.(type) {
					case *ast.CallExpr:
						addCallMessage(t, typed, pkg, messageConstructors, messages)
					case *ast.KeyValueExpr:
						addJSONErrorMessage(typed, pkg, messages)
					case *ast.CompositeLit:
						addFailureMessage(typed, pkg, messages)
					}
					return true
				})
				s, ty := answeredErrors(pkg, source)
				sentinels, types = append(sentinels, s...), append(types, ty...)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(messages) < 500 {
		t.Fatalf("only %d HTTP errors found: inspect the extractor before accepting a smaller catalog", len(messages))
	}
	// A handler that answers another package's error with err.Error() puts
	// that package's words on the screen. A branch on errors.Is(err,
	// pkg.ErrX) or errors.As(err, &v) (v a *pkg.T) that does so is followed
	// here: the sentinel's text, every %w wrap of it in its own package, and
	// the typed error's Error() formats join the inventory.
	if len(sentinels) < 20 || len(types) < 4 {
		t.Fatalf("only %d sentinel and %d typed errors answered as they are: inspect answeredErrors", len(sentinels), len(types))
	}
	for _, ref := range sentinels {
		collectSentinel(t, packages.load(t, ref.dir), ref, messages)
	}
	for _, ref := range types {
		collectErrorType(t, packages.load(t, ref.dir), ref, messages)
	}
	// Other errors handlers answer as they are come from validators named in
	// verbatimSources.
	for _, source := range verbatimSources {
		collectVerbatimSource(t, &packages, source, messages)
	}
	// Why a hosted connection needs its user again (status_detail), which
	// Settings → Connections shows translated: every connstatus.Detailf, the
	// only way to word one (check_connection_status_test.go).
	details, problems := connectionStatusDetails(t, &packages, connectionStatusRoots)
	for _, problem := range problems {
		t.Error(problem)
	}
	if len(details) < minConnectionStatusDetails {
		t.Fatalf("only %d connection status details found, want at least %d: inspect connectionStatusDetails", len(details), minConnectionStatusDetails)
	}
	for detail := range details {
		messages[detail] = true
	}
	// The chat-schedule store's refusals ("invalid chat schedule: patrol
	// cadence must be …") reach the browser as they are: writeScheduleError
	// answers ErrInvalidChatSchedule with err.Error(). So do the persona
	// store's (userPersonaError answers ErrUserPersonaInvalid the same way).
	// So they are known HTTP errors too, and the forms show them translated.
	schedule := collectWrappedErrors(t, filepath.Join(root, "internal/store/chat_schedules.go"), "ErrInvalidChatSchedule", messages)
	persona := collectWrappedErrors(t, filepath.Join(root, "internal/store/user_personas.go"), "ErrUserPersonaInvalid", messages)
	// A persona's suggested patrol is checked with validateAndComputeNextCron,
	// and its refusal goes inside the persona's, without its own prefix:
	// "invalid persona: patrol %q: " + "patrol cadence must be …". Without
	// its prefix the inner refusal is no known message the browser could
	// translate as a capture, so each composed message is a template of its
	// own.
	const patrolWrap = ": patrol %q: %s"
	wrapsPatrol := false
	for _, rests := range persona.rests {
		wrapsPatrol = wrapsPatrol || slices.Contains(rests, patrolWrap)
	}
	if !wrapsPatrol {
		t.Fatalf("user_personas.go no longer wraps a patrol's schedule refusal as %q: update the composed templates", patrolWrap)
	}
	for _, function := range []string{"validateAndComputeNextCron", "cronParseRefusal", "cleanCronExpr", "normalizeTimezone"} {
		rests := schedule.rests[function]
		if len(rests) == 0 {
			t.Fatalf("chat_schedules.go: %s wraps no ErrInvalidChatSchedule: update the composed templates", function)
		}
		for _, rest := range rests {
			messages[persona.prefix+": patrol %q: "+strings.TrimPrefix(rest, ": ")] = true
		}
	}
	// The turn.model_required card's own sentence for a model without tools,
	// which applyModelRequired shows with localizeError.
	card, ok := packages.load(t, "internal/agent").values["ToolUseUnsupportedMessage"].(*ast.BasicLit)
	if !ok {
		t.Fatal("internal/agent no longer declares ToolUseUnsupportedMessage as one literal: update the inventory")
	}
	text, err := strconv.Unquote(card.Value)
	if err != nil {
		t.Fatal(err)
	}
	messages[text] = true
	checkLocalizationInventory(t, root, "backend-messages.json", messages)
	display := map[string]bool{}
	collectServerDisplayMessages(t, root, display)
	checkLocalizationInventory(t, root, "server-display-messages.json", display)
}

// wrappedErrors is what collectWrappedErrors found: the sentinel's own text,
// and what each function puts after the %w.
type wrappedErrors struct {
	prefix string
	rests  map[string][]string
}

// collectWrappedErrors adds every fmt.Errorf("%w: …", <sentinel>, …) in the
// file's functions, with the sentinel's own errors.New text in place of the
// %w: the message exactly as err.Error() spells it.
func collectWrappedErrors(t *testing.T, path, sentinel string, messages map[string]bool) wrappedErrors {
	t.Helper()
	source, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	prefix := ""
	for _, declaration := range source.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR {
			continue
		}
		for _, spec := range group.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for index, name := range values.Names {
				if name.Name != sentinel || index >= len(values.Values) {
					continue
				}
				if call, ok := values.Values[index].(*ast.CallExpr); ok {
					if literal := errorMessageLiteral(errorMessageArgument(call)); literal != nil {
						if prefix, err = strconv.Unquote(literal.Value); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
		}
	}
	if prefix == "" {
		t.Fatalf("%s: no errors.New for %s: inspect the extractor", path, sentinel)
	}
	found := wrappedErrors{prefix: prefix, rests: map[string][]string{}}
	for _, declaration := range source.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			if wrapped, ok := call.Args[1].(*ast.Ident); !ok || wrapped.Name != sentinel {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "Errorf" {
				return true
			}
			if owner, ok := selector.X.(*ast.Ident); !ok || owner.Name != "fmt" {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			format, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			if rest, ok := strings.CutPrefix(format, "%w"); ok {
				messages[prefix+rest] = true
				found.rests[function.Name.Name] = append(found.rests[function.Name.Name], rest)
			}
			return true
		})
	}
	if len(found.rests) == 0 {
		t.Fatalf("%s: no fmt.Errorf wraps %s: inspect the extractor", path, sentinel)
	}
	return found
}

func checkLocalizationInventory(t *testing.T, root, filename string, messages map[string]bool) {
	t.Helper()
	keys := make([]string, 0, len(messages))
	for message := range messages {
		keys = append(keys, message)
	}
	slices.Sort(keys)
	want := localizedErrors{Exact: []string{}, Formatted: []localizedErrorFormat{}}
	for _, source := range keys {
		var fields []string
		message := goMessageFormat.ReplaceAllStringFunc(source, func(format string) string {
			if format == "%%" {
				return "%"
			}
			index := len(fields)
			fields = append(fields, format)
			return fmt.Sprintf("{%d}", index)
		})
		if len(fields) == 0 {
			want.Exact = append(want.Exact, message)
		} else {
			if catchAllTemplate(message, fields) {
				t.Errorf("%s: %q starts and ends with a value and has few words of its own, so the browser would read other text through it (FU-67: \"{0} is {1}\" translated \"region … is not an AWS Region name\"); write a sentence for each case", filename, source)
			}
			want.Formatted = append(want.Formatted, localizedErrorFormat{Message: message, Fields: fields})
		}
	}
	catalogPath := filepath.Join(root, "web/src/app/lib/i18n", filename)
	if *updateLocalizations {
		data, err := json.MarshalIndent(want, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(catalogPath, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	var got localizedErrors
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	actual, _ := json.Marshal(got)
	expected, _ := json.Marshal(want)
	if string(actual) != string(expected) {
		t.Fatal("HTTP error localization inventory is stale: run cd web && npm run gen:localizations, then translate new keys in every catalog (web/src/app/lib/i18n/*.json)")
	}
}

var templatePlaceholder = regexp.MustCompile(`\{\d+\}`)

// catchAllTemplate reports whether an inventory template matches almost any
// text: it starts and ends with a value any text fills (%s, %v, %w) and has
// fewer than 10 letters of its own between them. The browser matches a whole
// message against each template, so "{0} is {1}" read any sentence with "is"
// in it as a system unit's state.
func catchAllTemplate(message string, fields []string) bool {
	free := func(field string) bool {
		return strings.HasSuffix(field, "s") || strings.HasSuffix(field, "v") || strings.HasSuffix(field, "w")
	}
	if !strings.HasPrefix(message, "{0}") || !strings.HasSuffix(message, fmt.Sprintf("{%d}", len(fields)-1)) {
		return false
	}
	if !free(fields[0]) || !free(fields[len(fields)-1]) {
		return false
	}
	letters := 0
	for _, r := range templatePlaceholder.ReplaceAllString(message, "") {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters < 10
}

func TestCatchAllTemplate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		message string
		fields  []string
		want    bool
	}{
		{"{0} is {1}", []string{"%v", "%v"}, true},
		{"{0}: {1}", []string{"%s", "%w"}, true},
		{"{0} is {1}", []string{"%s", "%q"}, false},
		{"{0} is activating", []string{"%v"}, false},
		{"apply {0}: {1}", []string{"%s", "%v"}, false},
		{"{0} has a {1} range", []string{"%s", "%s"}, false},
		{"{0} not runnable because of {1}", []string{"%s", "%v"}, false},
	} {
		if got := catchAllTemplate(tc.message, tc.fields); got != tc.want {
			t.Errorf("catchAllTemplate(%q, %v) = %v, want %v", tc.message, tc.fields, got, tc.want)
		}
	}
}

// These read-only API fields are rendered as administrator diagnostics,
// forecast notes, the usage and adoption reports' notes, the host
// statistics' warnings, and the result of the providers' and the
// guardrail's connection tests. Their machine values (paths, commands, model
// IDs, a library's error) are slots.
func collectServerDisplayMessages(t *testing.T, root string, messages map[string]bool) {
	t.Helper()
	// Each file, with the fewest display messages it is known to hold: a file
	// whose messages are no longer built the way this reads them (say,
	// warnings appended by a helper) must not silently leave the inventory,
	// and with it their translations, when it is regenerated.
	files := []struct {
		path     string
		messages int
	}{
		{"internal/boxdoctor/boxdoctor.go", 1}, {"internal/boxdoctor/caddyfile.go", 1}, {"internal/agentcore/pricing.go", 1},
		{"internal/sched/handlers/usage.go", 1}, {"internal/sched/handlers/adoption.go", 1},
		{"internal/hoststats/collector.go", 6}, {"internal/httpapi/host_stats.go", 1},
		{"internal/agentcore/provider_probe.go", 10}, {"cmd/fleet/workspace_settings.go", 1},
	}
	sources := make([]*ast.File, 0, len(files))
	constants := map[string]ast.Expr{}
	for _, file := range files {
		source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, file.path), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, source)
		addFileConstants(source, constants)
	}
	unshown := map[string]bool{}
	for fileIndex, source := range sources {
		found := 0
		add := func(expr ast.Expr) {
			message := serverDisplayTemplate(expr, constants)
			if strings.TrimSpace(strings.ReplaceAll(message, "%v", "")) == "" {
				return
			}
			if _, ok := unshownDisplayMessages[message]; ok {
				unshown[message] = true
				return
			}
			// A value worded by internal/plural ("12 models") is English
			// the browser cannot translate inside a message.
			if wordedByPlural(expr) {
				t.Errorf("%s: display message %q words a count with internal/plural, which no browser translates; write it once for 1 and once for more, with the literal 1 (docs/LOCALIZATION.md)", files[fileIndex].path, message)
				return
			}
			messages[message] = true
			found++
		}
		ast.Inspect(source, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.KeyValueExpr:
				if field, ok := typed.Key.(*ast.Ident); ok && serverDisplayField(field.Name) {
					add(typed.Value)
				}
				// Warnings: []string{"…"}
				if field, ok := typed.Key.(*ast.Ident); ok && field.Name == "Warnings" {
					if list, ok := typed.Value.(*ast.CompositeLit); ok {
						for _, element := range list.Elts {
							add(element)
						}
					}
				}
			case *ast.AssignStmt:
				if len(typed.Lhs) != len(typed.Rhs) {
					return true
				}
				for index, lhs := range typed.Lhs {
					if field, ok := lhs.(*ast.SelectorExpr); ok && serverDisplayField(field.Sel.Name) {
						add(typed.Rhs[index])
					}
					// out.Warnings = append(out.Warnings, "…")
					if field, ok := lhs.(*ast.SelectorExpr); ok && field.Sel.Name == "Warnings" {
						if call, ok := typed.Rhs[index].(*ast.CallExpr); ok && len(call.Args) > 1 {
							if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "append" {
								for _, element := range call.Args[1:] {
									add(element)
								}
							}
						}
					}
					if name, ok := lhs.(*ast.Ident); ok && name.Name == "detail" {
						add(typed.Rhs[index])
					}
				}
			}
			return true
		})
		if want := files[fileIndex]; found < want.messages {
			t.Fatalf("%s: %d display messages found, want at least %d: update collectServerDisplayMessages", want.path, found, want.messages)
		}
	}
	checkUnshownDisplayMessages(t, unshown)
}

// addFileConstants records the file's package constants by name, so a
// display message set from one (Detail: someConst) is read as its text.
func addFileConstants(source *ast.File, constants map[string]ast.Expr) {
	for _, declaration := range source.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok || len(values.Names) != len(values.Values) {
				continue
			}
			for index, name := range values.Names {
				constants[name.Name] = values.Values[index]
			}
		}
	}
}

// checkUnshownDisplayMessages fails on an unshownDisplayMessages entry with
// no reason, or one no display message is built as any more (seen holds
// those that were).
func checkUnshownDisplayMessages(t *testing.T, seen map[string]bool) {
	t.Helper()
	for message, reason := range unshownDisplayMessages {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("unshownDisplayMessages[%q] has no reason", message)
		}
		if !seen[message] {
			t.Errorf("unshownDisplayMessages[%q]: no display message is built that way any more; remove the entry", message)
		}
	}
}

// unshownDisplayMessages are display messages this reads that the browser
// never shows as they are sent, each with the reason. A display message
// worded with internal/plural must be one of them.
var unshownDisplayMessages = map[string]string{
	"connected":             "ProbeProvider's starting value: each result it returns sets another",
	"connected — %s served": "Settings → Admin → Providers words a probe that served a catalog from served_model_count and missing_models",
	"connected — %s served, but %s not reported by the endpoint": "Settings → Admin → Providers words a probe that served a catalog from served_model_count and missing_models",
}

// wordedByPlural reports whether expr is a fmt.Sprintf with a value from
// internal/plural (plural.Count, plural.Word).
func wordedByPlural(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || callName(call) != "fmt.Sprintf" {
		return false
	}
	for _, arg := range call.Args[1:] {
		if inner, ok := arg.(*ast.CallExpr); ok && strings.HasPrefix(callName(inner), "plural.") {
			return true
		}
	}
	return false
}

func serverDisplayField(name string) bool {
	return name == "Name" || name == "Detail" || name == "Fix" || name == "Note"
}

func serverDisplayTemplate(expr ast.Expr, constants map[string]ast.Expr) string {
	if name, ok := expr.(*ast.Ident); ok {
		if value, found := constants[name.Name]; found {
			return serverDisplayTemplate(value, constants)
		}
	}
	if literal := errorMessageLiteral(expr); literal != nil {
		value, err := strconv.Unquote(literal.Value)
		if err == nil {
			return value
		}
	}
	if binary, ok := expr.(*ast.BinaryExpr); ok && binary.Op == token.ADD {
		return serverDisplayTemplate(binary.X, constants) + serverDisplayTemplate(binary.Y, constants)
	}
	return "%v"
}

func errorMessageArgument(call *ast.CallExpr) ast.Expr {
	if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "writeError" && len(call.Args) > 2 {
		return call.Args[2]
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	owner, ok := selector.X.(*ast.Ident)
	if !ok {
		return nil
	}
	switch {
	case owner.Name == "http" && selector.Sel.Name == "Error" && len(call.Args) > 1:
		return call.Args[1]
	case owner.Name == "errors" && selector.Sel.Name == "New" && len(call.Args) > 0,
		owner.Name == "fmt" && selector.Sel.Name == "Errorf" && len(call.Args) > 0:
		return call.Args[0]
	default:
		return nil
	}
}

func errorMessageLiteral(expr ast.Expr) *ast.BasicLit {
	if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		return literal
	}
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) > 0 {
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Sprintf" {
			return errorMessageLiteral(call.Args[0])
		}
	}
	if name, ok := expr.(*ast.Ident); ok && name.Obj != nil {
		if declaration, ok := name.Obj.Decl.(*ast.ValueSpec); ok {
			for index, candidate := range declaration.Names {
				if candidate.Name == name.Name && index < len(declaration.Values) {
					return errorMessageLiteral(declaration.Values[index])
				}
			}
		}
	}
	return nil
}

const fleetModule = "github.com/ElcanoTek/fleet/"

// handlerDirs answer HTTP requests: every message their writers and error
// constructors build is a known HTTP error.
var handlerDirs = []string{"internal/httpapi", "internal/sched/handlers", "internal/webui"}

// messageConstructors maps each call that builds a message an HTTP answer can
// carry to the index of its message argument: the handlers' writers, and the
// error constructors whose text a handler answers as it is. Qualified names
// are package.Func.
var messageConstructors = map[string]int{
	"http.Error": 1, "writeError": 2, "writeKeyStoreError": 3,
	"errors.New": 0, "fmt.Errorf": 0,
	// internal/store's InputError (the caller's own mistake: a 400 with its text).
	"errInput": 0, "errInputf": 0,
	// The result line of an administrator's request, which Settings → Admin
	// → Chats shows translated (httpapi's adminResult; the store's has a
	// verbatimSources entry).
	"adminResult": 0,
}

// verbatimSource names functions outside handlerDirs whose error text a
// handler answers with err.Error(), where no errors.Is or errors.As branch
// says so (answeredErrors follows those). A function listed here is a
// validator: what it returns is the caller's mistake, said in words the
// screen shows.
type verbatimSource struct {
	// path is a file, or a directory for the whole package.
	path string
	// funcs limits the walk to these functions ("Func" or "Type.Method");
	// empty walks the whole path.
	funcs []string
	// calls overrides messageConstructors for this source.
	calls map[string]int
	// wraps limits the walk to the errors built inside a composite literal
	// of this type (&TurnRefusalError{Err: …}): the type marks the errors
	// written for the person who will read them.
	wraps string
	// min is the fewest messages the source is known to hold, so a validator
	// that moves or changes shape cannot silently leave the inventory, and
	// its translations with it.
	min int
}

// verbatimSources is where the line between a server message the browser
// shows and one it does not is drawn for errors from other packages: each
// entry is reachable from a form or button, and anything not listed (log
// lines, CLI output, API-only validation such as task loop or worktree
// settings no form sends) stays English. docs/LOCALIZATION.md says so.
var verbatimSources = []verbatimSource{
	// Every store.InputError: handlers answer store.IsInputError with its text.
	{path: "internal/store", calls: map[string]int{"errInput": 0, "errInputf": 0}, min: 40},
	// Settings → Admin → Features and the Analytics monthly spend limit.
	{path: "internal/settings/settings.go", funcs: []string{"Validate", "outOfRange"}, min: 9},
	{path: "internal/settings/settings.go", funcs: []string{"Service.Set", "Service.Reset"}, calls: map[string]int{"compensationFailed": 1}, min: 2},
	// A setting's apply hook refusing it (settings.ApplyError wraps this): a
	// guardrail mode other than off needs a usable detector URL.
	{path: "cmd/fleet/workspace_settings.go", funcs: []string{"guardrailState.rebuildLocked"}, min: 1},
	{path: "internal/guardrail/guardrail.go", funcs: []string{"NewHTTPDetector", "validateDetectorURL"}, min: 4},
	// The guardrail test's detail (Settings → Admin → Features) when the
	// detector fails it, which the page reads with localizeProbeDetail.
	{path: "internal/guardrail/guardrail.go", funcs: []string{"UnavailableDetector.Check", "HTTPDetector.Check"}, min: 3},
	// Analytics → Budgets.
	{path: "internal/sched/models/budgets.go", funcs: []string{"BudgetCreate.Validate"}, min: 9},
	// Why a scheduled task's last run was skipped (last_skip_reason), when its
	// budget held it: the Operations Center shows it with localizeError.
	{path: "internal/sched/budget/budget.go", funcs: []string{"ExceededError.SkipReason", "ExceededError.EndReason"}, calls: map[string]int{"fmt.Sprintf": 0}, min: 2},
	// The Operations Center task form: prompt, tags, run-if gate and SLA.
	{path: "internal/sched/models/prompt_length.go", funcs: []string{"ValidateTaskPromptLength"}, min: 2},
	// A prompt's EXECUTION REQUIREMENTS line: why a recurring task's schedule
	// stopped quotes its error ("%v. Every occurrence would dead-letter…"),
	// which the Operations Center shows translated (parkReason).
	{path: "internal/sched/models/execution_requirements.go", funcs: []string{"ParseExecutionRequirements", "decodeExecutionRequirements", "validateBlockedWhen"}, min: 15},
	{path: "internal/sched/models/models.go", funcs: []string{"RunIf.Validate", "NormalizeAndValidateTags", "ValidateSLA"}, min: 9},
	// Stopping a task that already finished.
	{path: "internal/sched/storage/storage.go", funcs: []string{"Storage.CancelTaskAtomic"}, min: 2},
	// Why a recurring task's schedule stopped (recurrence_parked_reason),
	// which the Operations Center shows with localizeError.
	{path: "internal/sched/storage/storage.go", funcs: []string{"deadLetterParkReason"}, calls: map[string]int{"parkReason": 0}, min: 4},
	// A task's cron recurrence refused: the task form's create and edit, and
	// the chat schedule_task approval card's cron edit.
	{path: "internal/sched/storage/recurrence_refusal.go", min: 16},
	// API keys: rotate, revoke, delete.
	{path: "internal/sched/apikeys/apikeys.go", funcs: []string{"Manager.RotateKey", "Manager.RevokeKey", "Manager.DeleteKey"}, min: 1},
	// Settings → Admin → Users: Operations Center access.
	{path: "internal/identity/store.go", calls: map[string]int{"inputErr": 0}, min: 3},
	// Chat: a turn refused before it starts (turn.error, and the summary's
	// refusal), and the composer's check of the chosen model's route.
	{path: "internal/agent", wraps: "TurnRefusalError", min: 3},
	{path: "internal/agentcore/model_routing.go", funcs: []string{"ModelResolver.CheckModelRoute"}, min: 2},
	{path: "internal/agentcore/multiprovider.go", funcs: []string{"selectProvider"}, min: 1},
	// The results the store records for an administrator's request (Settings
	// → Admin → Chats): one it settles itself, or a message the chat refused.
	{path: "internal/store/admin_chats.go", calls: map[string]int{"adminResult": 0}, min: 5},
	// The Operations Center task form: a connector selection the task's runs
	// would refuse (the create-time check answers with the run's own words).
	{path: "internal/scheduledrun/scheduledrun.go", funcs: []string{"unknownMCPSelectionError"}, min: 2},
	{path: "internal/agentcore/mcp_selection.go", funcs: []string{"UnknownMCPServerError"}, min: 1},
	// Settings → Admin → Providers: a region or base_url the row's type does
	// not take, inside the store's "invalid provider %q: %w".
	{path: "internal/agentcore/multiprovider.go", funcs: []string{"CheckProviderFields"}, min: 4},
	// Settings → Admin → Sidebar and the shared file library.
	{path: "internal/sidebar/sidebar.go", calls: map[string]int{"invalid": 0, "fmt.Errorf": 0}, min: 10},
	{path: "internal/sharedfiles/sharedfiles.go", funcs: []string{"SanitizeName", "SanitizeFolder"}, min: 5},
}

// errorRef names an error a handler answers as it is: a sentinel variable or
// an error type, by package directory.
type errorRef struct{ dir, name string }

type goPackage struct {
	dir   string
	files map[string]*ast.File
	// values maps each package-level constant and variable to the
	// expression it is declared with. go/parser resolves a name only within
	// its own file, so a message constant declared in another file of the
	// package is found here.
	values map[string]ast.Expr
	// sentinels maps each package-level error variable built from one
	// literal (errors.New("…")) to its text.
	sentinels map[string]string
	// predicates maps each package-level function that reports a bool
	// (isAdminChatRefusal(err)) to its declaration and its file.
	predicates map[string]predicate
}

type predicate struct {
	declaration *ast.FuncDecl
	file        *ast.File
}

func (p *goPackage) sortedFiles() []string {
	names := make([]string, 0, len(p.files))
	for name := range p.files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

type goPackages struct {
	root   string
	parsed map[string]*goPackage
}

// load parses the non-test Go files of dir (relative to the repo root).
func (g *goPackages) load(t *testing.T, dir string) *goPackage {
	t.Helper()
	if pkg, ok := g.parsed[dir]; ok {
		return pkg
	}
	pkg := &goPackage{dir: dir, files: map[string]*ast.File{}, values: map[string]ast.Expr{}, sentinels: map[string]string{}, predicates: map[string]predicate{}}
	entries, err := os.ReadDir(filepath.Join(g.root, dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(g.root, dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg.files[filepath.Join(dir, name)] = source
		for _, declaration := range source.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Body != nil && returnsBool(function) {
				pkg.predicates[function.Name.Name] = predicate{declaration: function, file: source}
			}
			group, ok := declaration.(*ast.GenDecl)
			if !ok || (group.Tok != token.VAR && group.Tok != token.CONST) {
				continue
			}
			for _, spec := range group.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok || len(values.Names) != len(values.Values) {
					continue
				}
				for index, value := range values.Values {
					pkg.values[values.Names[index].Name] = value
				}
			}
		}
	}
	for name, value := range pkg.values {
		call, ok := value.(*ast.CallExpr)
		if !ok || callName(call) != "errors.New" || len(call.Args) != 1 {
			continue
		}
		if text, ok := pkg.messageTemplate(call.Args[0]); ok {
			pkg.sentinels[name] = text
		}
	}
	g.parsed[dir] = pkg
	return pkg
}

// callName is "pkg.Func" for a qualified call, "Func" for a plain one.
func callName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if owner, ok := fun.X.(*ast.Ident); ok {
			return owner.Name + "." + fun.Sel.Name
		}
	}
	return ""
}

// messageTemplate is the Go format a message expression builds: a literal, a
// Sprintf, a constant or variable bound to one (in any file of p), or a
// concatenation, where a part that is not text is a %v when it is an error's
// text (err.Error(), which the browser may translate in turn) and a %s
// otherwise (a name, an ID, which it leaves as they are).
func (p *goPackage) messageTemplate(expr ast.Expr) (string, bool) {
	switch typed := expr.(type) {
	case *ast.BasicLit:
		if typed.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(typed.Value)
		return value, err == nil
	case *ast.CallExpr:
		if selector, ok := typed.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Sprintf" && len(typed.Args) > 0 {
			return p.messageTemplate(typed.Args[0])
		}
	case *ast.Ident:
		if typed.Obj == nil {
			// Unresolved in its own file: a package-level name declared in
			// another one (a local name always resolves).
			if value, ok := p.values[typed.Name]; ok {
				return p.messageTemplate(value)
			}
			return "", false
		}
		if declaration, ok := typed.Obj.Decl.(*ast.ValueSpec); ok {
			for index, candidate := range declaration.Names {
				if candidate.Name == typed.Name && index < len(declaration.Values) {
					return p.messageTemplate(declaration.Values[index])
				}
			}
		}
	case *ast.ParenExpr:
		return p.messageTemplate(typed.X)
	case *ast.BinaryExpr:
		if typed.Op != token.ADD {
			return "", false
		}
		left, leftOK := p.messageTemplate(typed.X)
		right, rightOK := p.messageTemplate(typed.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = concatenatedValue(typed.X)
		}
		if !rightOK {
			right = concatenatedValue(typed.Y)
		}
		return left + right, true
	}
	return "", false
}

// concatenatedValue is the verb for a part of a concatenated message that is
// not text.
func concatenatedValue(expr ast.Expr) string {
	if isMessageValue(expr) {
		return "%v"
	}
	return "%s"
}

// constantText is the text of a package-level string constant (or variable
// bound to one literal) or of an errors.New sentinel that expr names.
func constantText(pkg *goPackage, expr ast.Expr) (string, bool) {
	name, ok := expr.(*ast.Ident)
	if !ok {
		return "", false
	}
	if text, found := pkg.sentinels[name.Name]; found {
		return text, true
	}
	text, ok := pkg.messageTemplate(name)
	if !ok || goMessageFormat.ReplaceAllString(strings.ReplaceAll(text, "%%", ""), "") != strings.ReplaceAll(text, "%%", "") {
		return "", false
	}
	return text, true
}

// isMessageValue is whether expr is the text of another message: an error's
// (err.Error()) or a formatted one (fmt.Sprintf(…)).
func isMessageValue(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	if callName(call) == "fmt.Sprintf" {
		return true
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Error" && len(call.Args) == 0
}

// addCallMessage adds the message call builds, when call is one of
// constructors, with each %w whose error is a sentinel of pkg spelled out as
// the sentinel's text: fmt.Errorf("%w: %s", ErrInvalid, …) reaches the wire
// as "invalid …: …".
func addCallMessage(t *testing.T, call *ast.CallExpr, pkg *goPackage, constructors map[string]int, messages map[string]bool) bool {
	t.Helper()
	index, ok := constructors[callName(call)]
	if !ok || index >= len(call.Args) {
		return false
	}
	format, ok := pkg.messageTemplate(call.Args[index])
	if !ok {
		return false
	}
	args := call.Args[index+1:]
	// A concatenated format has verbs of its own making (concatenatedValue)
	// that no argument stands for, so its verbs are not paired with args.
	_, concatenated := ast.Unparen(call.Args[index]).(*ast.BinaryExpr)
	verb := 0
	format = goMessageFormat.ReplaceAllStringFunc(format, func(match string) string {
		if match == "%%" {
			return match
		}
		defer func() { verb++ }()
		if concatenated || verb >= len(args) {
			return match
		}
		// A constant's or a sentinel's text is part of the message:
		// errInputf("participant %q: %s", e, errListEntry) reaches the wire
		// with errListEntry's words, which the browser must know.
		if match == "%s" || match == "%v" {
			if text, ok := constantText(pkg, args[verb]); ok {
				return strings.ReplaceAll(text, "%", "%%")
			}
		}
		// A %s whose value is another message (fmt.Sprintf(…), err.Error())
		// prints the same as %v, and the browser translates a %v capture in
		// turn; a %s of a name or an ID it leaves as it is.
		if match == "%s" && isMessageValue(args[verb]) {
			return "%v"
		}
		if match != "%w" {
			return match
		}
		if name, ok := args[verb].(*ast.Ident); ok {
			if text, found := pkg.sentinels[name.Name]; found {
				return strings.ReplaceAll(text, "%", "%%")
			}
		}
		return match
	})
	if strings.TrimSpace(goMessageFormat.ReplaceAllString(format, "")) == "" {
		return false
	}
	messages[format] = true
	return true
}

// jsonErrorCode is a machine-readable error code ("key_store_busy"): the
// browser branches on it and says something of its own.
var jsonErrorCode = regexp.MustCompile(`^[a-z0-9]+(?:_[a-z0-9]+)+$`)

// addJSONErrorMessage adds the message of a JSON error body a handler writes
// as a map literal ({"error": "this account still owns …"}), which no writer
// call carries as an argument of its own.
func addJSONErrorMessage(pair *ast.KeyValueExpr, pkg *goPackage, messages map[string]bool) {
	key, ok := pair.Key.(*ast.BasicLit)
	if !ok || key.Kind != token.STRING || key.Value != `"error"` {
		return
	}
	addJSONMessage(pair.Value, pkg, messages)
}

// failureMessages names the structs whose Message field a handler fills with
// an error for the screen: agent.TurnFailure{Message: "Turn failed."} is
// what a teammate sees of someone else's failed turn.
var failureMessages = map[string]string{"TurnFailure": "Message", "modelRefusal": "Message"}

// addFailureMessage adds the message field of a failureMessages literal.
func addFailureMessage(literal *ast.CompositeLit, pkg *goPackage, messages map[string]bool) {
	var name string
	switch typed := literal.Type.(type) {
	case *ast.Ident:
		name = typed.Name
	case *ast.SelectorExpr:
		name = typed.Sel.Name
	}
	field, ok := failureMessages[name]
	if !ok {
		return
	}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == field {
				addJSONMessage(pair.Value, pkg, messages)
			}
		}
	}
}

func addJSONMessage(value ast.Expr, pkg *goPackage, messages map[string]bool) {
	format, ok := pkg.messageTemplate(value)
	if !ok || jsonErrorCode.MatchString(format) || strings.TrimSpace(goMessageFormat.ReplaceAllString(format, "")) == "" {
		return
	}
	messages[format] = true
}

// answeredErrors finds, in one handler file, the errors answered with their
// own text: a branch on errors.Is(err, pkg.ErrX) or errors.As(err, &v), v a
// *pkg.T, whose body writes something.Error() as the message. A branch on a
// predicate of the handler's package (case isAdminChatRefusal(err):) counts
// with the errors.Is checks the predicate makes. Errors of the handler's own
// package are its literals, collected already.
func answeredErrors(pkg *goPackage, file *ast.File) (sentinels, types []errorRef) {
	imports := fleetImports(file)
	ast.Inspect(file, func(node ast.Node) bool {
		var conditions []ast.Expr
		var body []ast.Stmt
		switch typed := node.(type) {
		case *ast.IfStmt:
			conditions, body = []ast.Expr{typed.Cond}, typed.Body.List
		case *ast.CaseClause:
			conditions, body = typed.List, typed.Body
		default:
			// pkg.ErrX.Error() written as the message, whatever the branch.
			if call, ok := node.(*ast.CallExpr); ok {
				if message := writerMessage(call); message != nil {
					if outer, ok := message.(*ast.CallExpr); ok && callName(outer) == "" {
						if selector, ok := outer.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Error" {
							if ref, ok := qualifiedRef(selector.X, imports); ok {
								sentinels = append(sentinels, ref)
							}
						}
					}
				}
			}
			return true
		}
		s, ty := errorChecks(pkg, conditions, imports)
		if len(s)+len(ty) > 0 && answersErrorText(pkg, body, imports) {
			sentinels, types = append(sentinels, s...), append(types, ty...)
		}
		return true
	})
	return sentinels, types
}

// fleetImports maps the name a file imports each fleet package as to its
// directory.
func fleetImports(file *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !strings.HasPrefix(path, fleetModule) {
			continue
		}
		name := filepath.Base(path)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = strings.TrimPrefix(path, fleetModule)
	}
	return imports
}

func returnsBool(function *ast.FuncDecl) bool {
	results := function.Type.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return false
	}
	name, ok := results.List[0].Type.(*ast.Ident)
	return ok && name.Name == "bool"
}

// predicateSentinels is the sentinels a predicate of pkg tests its error
// for: each errors.Is(err, pkg.ErrX) in its body, and each sentinel of a
// list it ranges over (for _, refusal := range []error{store.ErrA, …} { if
// errors.Is(err, refusal) … }).
func (p *goPackage) predicateSentinels(name string) []errorRef {
	function, ok := p.predicates[name]
	if !ok {
		return nil
	}
	imports := fleetImports(function.file)
	ranged := map[string][]ast.Expr{}
	var refs []errorRef
	ast.Inspect(function.declaration.Body, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.RangeStmt:
			value, ok := typed.Value.(*ast.Ident)
			if !ok {
				return true
			}
			if list, ok := typed.X.(*ast.CompositeLit); ok {
				ranged[value.Name] = list.Elts
			}
		case *ast.CallExpr:
			if callName(typed) != "errors.Is" || len(typed.Args) != 2 {
				return true
			}
			targets := []ast.Expr{typed.Args[1]}
			if name, ok := typed.Args[1].(*ast.Ident); ok {
				targets = ranged[name.Name]
			}
			for _, target := range targets {
				if ref, ok := qualifiedRef(target, imports); ok {
					refs = append(refs, ref)
				}
			}
		}
		return true
	})
	return refs
}

func qualifiedRef(expr ast.Expr, imports map[string]string) (errorRef, bool) {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return errorRef{}, false
	}
	owner, ok := selector.X.(*ast.Ident)
	if !ok {
		return errorRef{}, false
	}
	dir, ok := imports[owner.Name]
	return errorRef{dir: dir, name: selector.Sel.Name}, ok
}

// errorChecks reads the errors.Is and errors.As calls of a branch condition,
// and those of a predicate of pkg it calls.
func errorChecks(pkg *goPackage, conditions []ast.Expr, imports map[string]string) (sentinels, types []errorRef) {
	for _, condition := range conditions {
		ast.Inspect(condition, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := call.Fun.(*ast.Ident); ok {
				sentinels = append(sentinels, pkg.predicateSentinels(name.Name)...)
				return true
			}
			if len(call.Args) != 2 {
				return true
			}
			switch callName(call) {
			case "errors.Is":
				if ref, ok := qualifiedRef(call.Args[1], imports); ok {
					sentinels = append(sentinels, ref)
				}
			case "errors.As":
				target, ok := call.Args[1].(*ast.UnaryExpr)
				if !ok || target.Op != token.AND {
					return true
				}
				name, ok := target.X.(*ast.Ident)
				if !ok || name.Obj == nil {
					return true
				}
				declaration, ok := name.Obj.Decl.(*ast.ValueSpec)
				if !ok {
					return true
				}
				if pointer, ok := declaration.Type.(*ast.StarExpr); ok {
					if ref, ok := qualifiedRef(pointer.X, imports); ok {
						types = append(types, ref)
					}
				}
			}
			return true
		})
	}
	return sentinels, types
}

// answersErrorText reports whether a branch body writes x.Error() as the
// message, not counting a nested branch that checks errors of its own.
func answersErrorText(pkg *goPackage, body []ast.Stmt, imports map[string]string) bool {
	found := false
	for _, statement := range body {
		ast.Inspect(statement, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.IfStmt:
				if s, ty := errorChecks(pkg, []ast.Expr{typed.Cond}, imports); len(s)+len(ty) > 0 {
					return false
				}
			case *ast.CaseClause:
				if s, ty := errorChecks(pkg, typed.List, imports); len(s)+len(ty) > 0 {
					return false
				}
			case *ast.CallExpr:
				if message := writerMessage(typed); message != nil {
					ast.Inspect(message, func(inner ast.Node) bool {
						if call, ok := inner.(*ast.CallExpr); ok && len(call.Args) == 0 {
							if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Error" {
								found = true
							}
						}
						return !found
					})
				}
			}
			return !found
		})
	}
	return found
}

// writerMessage is the message argument of a call that answers an HTTP
// request with it.
func writerMessage(call *ast.CallExpr) ast.Expr {
	name := callName(call)
	if name != "http.Error" && name != "writeError" && name != "writeKeyStoreError" {
		return nil
	}
	if index := messageConstructors[name]; index < len(call.Args) {
		return call.Args[index]
	}
	return nil
}

// collectSentinel adds a sentinel's text and every %w wrap of it in its own
// package.
func collectSentinel(t *testing.T, pkg *goPackage, ref errorRef, messages map[string]bool) {
	t.Helper()
	text, ok := pkg.sentinels[ref.name]
	if !ok {
		t.Fatalf("%s.%s is answered as it is, but is no errors.New(\"…\") of its package: update collectSentinel", ref.dir, ref.name)
	}
	messages[text] = true
	for _, file := range pkg.sortedFiles() {
		ast.Inspect(pkg.files[file], func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			index, ok := messageConstructors[callName(call)]
			if !ok || callName(call) == "errors.New" {
				return true
			}
			for _, arg := range call.Args[min(index+1, len(call.Args)):] {
				if name, ok := arg.(*ast.Ident); ok && name.Name == ref.name {
					addCallMessage(t, call, pkg, messageConstructors, messages)
					break
				}
			}
			return true
		})
	}
}

// collectErrorType adds the formats of an error type's Error method.
func collectErrorType(t *testing.T, pkg *goPackage, ref errorRef, messages map[string]bool) {
	t.Helper()
	found := 0
	for _, file := range pkg.sortedFiles() {
		for _, declaration := range pkg.files[file].Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name != "Error" || receiverType(function) != ref.name {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				var expr ast.Expr
				switch typed := node.(type) {
				case *ast.CallExpr:
					if name := callName(typed); (name == "fmt.Sprintf" || name == "fmt.Errorf") && len(typed.Args) > 0 {
						expr = typed.Args[0]
					}
				case *ast.ReturnStmt:
					if len(typed.Results) == 1 {
						if _, call := typed.Results[0].(*ast.CallExpr); !call {
							expr = typed.Results[0]
						}
					}
				}
				if expr != nil {
					if format, ok := pkg.messageTemplate(expr); ok && strings.TrimSpace(goMessageFormat.ReplaceAllString(format, "")) != "" {
						messages[format] = true
						found++
					}
				}
				return true
			})
		}
	}
	if found == 0 {
		t.Fatalf("%s.%s is answered as it is, but its Error method builds no message this reads: update collectErrorType", ref.dir, ref.name)
	}
}

func receiverType(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return ""
	}
	expr := function.Recv.List[0].Type
	if pointer, ok := expr.(*ast.StarExpr); ok {
		expr = pointer.X
	}
	if name, ok := expr.(*ast.Ident); ok {
		return name.Name
	}
	return ""
}

func collectVerbatimSource(t *testing.T, packages *goPackages, source verbatimSource, messages map[string]bool) {
	t.Helper()
	dir, only := source.path, ""
	if strings.HasSuffix(dir, ".go") {
		dir, only = filepath.Dir(dir), source.path
	}
	pkg := packages.load(t, dir)
	constructors := source.calls
	if constructors == nil {
		constructors = messageConstructors
	}
	found := map[string]bool{}
	for _, file := range pkg.sortedFiles() {
		if only != "" && file != only {
			continue
		}
		for _, declaration := range pkg.files[file].Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			name := function.Name.Name
			if receiver := receiverType(function); receiver != "" {
				name = receiver + "." + name
			}
			if len(source.funcs) > 0 && !slices.Contains(source.funcs, name) {
				continue
			}
			add := func(call *ast.CallExpr) {
				added := map[string]bool{}
				if addCallMessage(t, call, pkg, constructors, added) {
					for message := range added {
						messages[message], found[message] = true, true
					}
				}
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if source.wraps == "" {
					if call, ok := node.(*ast.CallExpr); ok {
						add(call)
					}
					return true
				}
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if name, named := literal.Type.(*ast.Ident); !named || name.Name != source.wraps {
					return true
				}
				for _, element := range literal.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						element = pair.Value
					}
					if call, ok := element.(*ast.CallExpr); ok {
						add(call)
					}
				}
				return true
			})
		}
	}
	if len(found) < source.min {
		t.Fatalf("%s %v: %d messages found, want at least %d: update verbatimSources", source.path, source.funcs, len(found), source.min)
	}
}
