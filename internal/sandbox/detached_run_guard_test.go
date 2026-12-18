package sandbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// sandboxWorkMethods are the Sandbox methods that may build a replacement
// for a poisoned backend (backend).
var sandboxWorkMethods = map[string]bool{"RunBash": true, "RunPython": true, "RunFileOp": true}

// TestNoDetachedContextReachesTheSandboxWithoutItsRun closes the "detached
// sandbox work starts a container for a run that is over" class (FU-69's
// review). Work that must outlive its caller's cancellation (settling a
// call's result, aborting a failed stream) detaches with
// context.WithoutCancel(ctx). Handed to the sandbox as it is, that context
// is live after the run ends, so a sandbox the run's end poisoned would start
// a replacement container or pod for it. It must record the run instead:
// sandbox.WithRunContext(context.WithoutCancel(ctx), ctx), which backend
// refuses once the run has ended.
//
// The check is syntactic: a call to one of sandboxWorkMethods whose context
// argument is a context.WithoutCancel(...) call. A detached context held in a
// variable first is not seen; agentcore's settle passes build theirs in
// settleContext, which records the run.
func TestNoDetachedContextReachesTheSandboxWithoutItsRun(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "node_modules":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, perr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if perr != nil {
				t.Fatalf("parse %s: %v", path, perr)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !sandboxWorkMethods[sel.Sel.Name] {
					return true
				}
				if isContextCall(call.Args[0], "WithoutCancel") {
					rel, _ := filepath.Rel(root, path)
					bad = append(bad, filepath.ToSlash(rel)+":"+strconv.Itoa(fset.Position(call.Pos()).Line)+" "+sel.Sel.Name)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: a detached context reaches the sandbox without its run; use sandbox.WithRunContext(context.WithoutCancel(ctx), ctx)", b)
	}
}

// isContextCall reports whether e is a call to context.<name>(...).
func isContextCall(e ast.Expr, name string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "context"
}
