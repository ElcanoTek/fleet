package rmtree

import (
	"fmt"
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

// plainRemoveAllUses lists every place outside internal/rmtree and tests
// that still removes a tree with a RemoveAll of its own (os.RemoveAll,
// os.Root.RemoveAll, any other RemoveAll method), with how many references
// the function (or a file's package-level declarations) holds and why a
// plain removal is enough there. A tree a sandbox may have written can hold
// a directory the sandbox made read-only or unsearchable, which a plain
// RemoveAll cannot remove: such a tree goes through rmtree.RemoveAll or
// rmtree.RemoveAllPath.
//
// TestPlainRemoveAllUsesAreReviewed fails on a reference missing from this
// list, on a further reference added to a listed function, and on an entry
// whose references are gone, so a new removal is reviewed against that rule
// instead of quietly leaving a tree behind.
//
// Not covered: a removal written without any RemoveAll (os.Remove in a walk,
// unlinkat), and a dot import of package os. That is a review matter.
var plainRemoveAllUses = map[string]reviewedRemoval{
	"cmd/fleet/mcp_broker_runtime.go:startProductionMCPRuntime":  {4, "the broker's attachment-socket directory: a temporary directory the server creates, holding only the socket"},
	"cmd/fleet/validate_boot_bundle.go:loadBundleAside":          {1, "the bundle check's private temporary directory, where the loader merges the skills: no sandbox runs in that process, and the bundle itself is not in it"},
	"internal/admincli/release_bundle.go:bundleKeeper.restage":   {2, "the previous release's operator files, extracted by root beside the install dir for the staging script to copy from: a sandbox mounts the staged copy, never this tree"},
	"internal/deployfiles/deployfiles.go:extract":                {1, "the staging directory (or swapped-out previous release tree) beside dst, written only by root"},
	"internal/deployfiles/deployfiles.go:swapIn":                 {1, "the renamed previous release tree on the non-RENAME_EXCHANGE fallback, written only by root"},
	"internal/release/fetch.go:Fetch":                            {1, "the release download's private temporary directory, written only by the server"},
	"internal/release/fetch.go:LoadVerified":                     {1, "the release download's private temporary directory, written only by the server"},
	"internal/tools/email_materialize.go:snapshotAttachments":    {1, "the outbound email's staging directory: the server creates and fills it for a connector, and no sandbox sees it"},
	"internal/httpapi/attachments.go:Server.postAttachments":     {1, "MultipartForm.RemoveAll: the request's temporary upload files"},
	"internal/httpapi/demo_branding.go:readDemoLogoUpload":       {1, "MultipartForm.RemoveAll: the request's temporary upload files"},
	"internal/httpapi/workspace_file.go:movePrivateDirIfPresent": {1, "removes a source that is not a directory (a file, a link): one entry, never a tree"},
}

// reviewedRemoval is one plainRemoveAllUses entry: the number of references
// and why a plain removal is enough for each.
type reviewedRemoval struct {
	n   int
	why string
}

const rmtreeImportPath = "github.com/ElcanoTek/fleet/internal/rmtree"

// scanRemoveAllUses counts the references to a method or function named
// RemoveAll in one parsed file, keyed "<rel>:<function>" ("<rel>:package-level"
// for package-level declarations): calls, function and method values, and
// method expressions such as (*os.Root).RemoveAll. A reference through the
// internal/rmtree import, under whatever name the file gives it, is not
// counted.
func scanRemoveAllUses(file *ast.File, rel string) map[string]int {
	rmtreeNames := map[string]bool{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != rmtreeImportPath {
			continue
		}
		if spec.Name == nil {
			rmtreeNames["rmtree"] = true
		} else {
			rmtreeNames[spec.Name.Name] = true
		}
	}
	found := map[string]int{}
	for _, decl := range file.Decls {
		scope := "package-level"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			scope = fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				scope = receiverTypeName(fn.Recv.List[0].Type) + "." + scope
			}
		}
		key := rel + ":" + scope
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "RemoveAll" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && rmtreeNames[id.Name] {
				return true
			}
			found[key]++
			return true
		})
	}
	return found
}

func receiverTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverTypeName(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return receiverTypeName(e.X)
	case *ast.IndexListExpr:
		return receiverTypeName(e.X)
	}
	return "?"
}

func TestPlainRemoveAllUsesAreReviewed(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for _, top := range []string{"cmd", "internal", "scripts"} {
		err := filepath.WalkDir(filepath.Join(repo, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repo, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "internal/rmtree" || d.Name() == "testdata" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for key, n := range scanRemoveAllUses(file, rel) {
				found[key] += n
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var problems []string
	for key, n := range found {
		want, ok := plainRemoveAllUses[key]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("unreviewed plain RemoveAll: %s (%d reference(s))", key, n))
		case n != want.n:
			problems = append(problems, fmt.Sprintf("%s holds %d plain RemoveAll reference(s), the review covers %d", key, n, want.n))
		}
	}
	for key := range plainRemoveAllUses {
		if _, ok := found[key]; !ok {
			problems = append(problems, fmt.Sprintf("plainRemoveAllUses lists %s, which no longer uses a plain RemoveAll: remove the entry", key))
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p + "\n\tA tree a sandbox may have written goes through rmtree.RemoveAll / rmtree.RemoveAllPath, which also\n" +
			"\tremoves what the sandbox made read-only. If a plain removal is enough here (a temporary directory only\n" +
			"\tthe server writes, a single entry), list it in plainRemoveAllUses with the reason.")
	}
}

// The scanner sees calls, function and method values, method expressions and
// package-level initializers, and does not count rmtree's own functions
// under any import name, or a mention in a comment.
func TestScanRemoveAllUsesShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want map[string]int
	}{
		{"calls, values, method expressions, package-level", `package x
import "os"
var removeTree = os.RemoveAll
var removeIn = (*os.Root).RemoveAll
type S struct{ root *os.Root }
func (s *S) f(p string) error {
	_ = s.root.RemoveAll(p)
	rm := s.root.RemoveAll
	_ = rm
	return os.RemoveAll(p) // os.RemoveAll(p) in a comment is not counted
}
`, map[string]int{"x.go:package-level": 2, "x.go:S.f": 3}},
		{"rmtree under any name", `package x
import (
	"os"
	rt "github.com/ElcanoTek/fleet/internal/rmtree"
)
var removeTree = rt.RemoveAllPath
func g(r *os.Root, p string) error { return rt.RemoveAll(r, p) }
`, map[string]int{}},
		{"a generic receiver", `package x
type T[K any] struct{}
func (T[K]) RemoveAll() {}
func (t T[K]) h() { t.RemoveAll() }
`, map[string]int{"x.go:T.h": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			got := scanRemoveAllUses(file, "x.go")
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("scanRemoveAllUses = %v, want %v", got, tc.want)
			}
		})
	}
}
