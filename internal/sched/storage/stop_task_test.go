package storage

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// StopTask is the one way to stop a task: it cancels the row with its
// attribution, then interrupts the run this process is executing, on behalf of
// the person who asked. A refused cancel interrupts nothing, and with no run
// stopper registered the cancel still lands (the lease it clears fences the
// run at its next renewal).
func TestStopTask(t *testing.T) {
	t.Parallel()
	store, _ := newTestStore(t)

	type call struct {
		id  uuid.UUID
		who string
	}
	var calls []call
	store.SetRunStopper(func(id uuid.UUID, who string) bool {
		calls = append(calls, call{id, who})
		return true
	})

	lease := uuid.New().String()
	expires := time.Now().UTC().Add(5 * time.Minute)
	running := &models.Task{ID: uuid.New(), Prompt: "a running job", Status: models.TaskStatusRunning, Priority: models.PriorityNormal,
		CreatedAt: time.Now().UTC(), LeaseOwner: &lease, LeaseExpiresAt: &expires}
	if _, err := store.AddTask(running); err != nil {
		t.Fatalf("AddTask: %v", err)
	}

	got, interrupted, err := store.StopTask(running.ID, "alice@example.com", "chat")
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if !interrupted {
		t.Error("StopTask reported no live run, though the stopper interrupted one")
	}
	if len(calls) != 1 || calls[0].id != running.ID || calls[0].who != "alice@example.com" {
		t.Fatalf("run stopper calls = %+v, want one for %s on behalf of alice@example.com", calls, running.ID)
	}
	if got.Status != models.TaskStatusCancelled || got.Result == nil || *got.Result != "stopped from chat by alice@example.com" {
		t.Fatalf("StopTask returned %s / %v, want the cancelled row with its attribution", got.Status, got.Result)
	}
	row, err := store.GetTask(running.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if row.Status != models.TaskStatusCancelled || row.LeaseOwner != nil {
		t.Fatalf("row = %s, lease %v; want cancelled with its lease cleared", row.Status, row.LeaseOwner)
	}

	// A refused cancel (the task has already finished) interrupts nothing.
	if _, _, err := store.StopTask(running.ID, "bob@example.com", ""); err == nil || !strings.Contains(err.Error(), "cannot cancel") {
		t.Fatalf("stopping a cancelled task: err = %v, want the cannot-cancel refusal", err)
	}
	if len(calls) != 1 {
		t.Fatalf("a refused cancel reached the run stopper: %+v", calls)
	}

	// No stopper in this process: the row is still cancelled.
	store.SetRunStopper(nil)
	pending := &models.Task{ID: uuid.New(), Prompt: "a queued job", Status: models.TaskStatusPending, Priority: models.PriorityNormal, CreatedAt: time.Now().UTC()}
	if _, err := store.AddTask(pending); err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	got, interrupted, err = store.StopTask(pending.ID, "carol@example.com", "")
	if err != nil || interrupted || got.Status != models.TaskStatusCancelled || got.Result == nil || *got.Result != "stopped by carol@example.com" {
		t.Fatalf("StopTask with no stopper = %v, interrupted %v, err %v; want the row cancelled, attributed, and no run interrupted", got, interrupted, err)
	}
	if len(calls) != 1 {
		t.Fatalf("an unregistered stopper was called: %+v", calls)
	}
}

// StoppedBy reads back who a stop's record names, and nothing from a Result
// no stop wrote. The runner relies on it for a run whose stop landed before
// the pool tracked it.
func TestStoppedBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		who, via string
	}{
		{"alice@example.com", ""},
		{"alice@example.com", "chat"},
		{"api-key:nightly reports", ""},
		{"admin", ""},
	} {
		if got, ok := StoppedBy(stopAttribution(tc.who, tc.via)); !ok || got != tc.who {
			t.Errorf("StoppedBy(%q) = %q, %v; want %q", stopAttribution(tc.who, tc.via), got, ok, tc.who)
		}
	}
	for _, result := range []string{"", "Task completed successfully", "stopped", "stopped by ", "stopped from chat", "stopped from chat by "} {
		if got, ok := StoppedBy(result); ok {
			t.Errorf("StoppedBy(%q) = %q, want no stopper", result, got)
		}
	}
}

// TestEveryStopGoesThroughStopTask keeps both halves of a stop on the one
// path. Cancelling the row alone (CancelTaskAtomic) leaves a run this process
// is executing going, its tool calls, MCP calls and emails included, until its
// next lease renewal finds the lease gone; the run then ends as a lost lease,
// "failed" on a cancelled row. Chat's manage_tasks stop did exactly that while
// the orchestrator's DELETE /tasks/{id} and A2A CancelTask each paired the
// cancel with the interrupt by hand. Interrupting the run alone
// (runner.Pool.InterruptRun) ends it while the row still reads running with its
// lease held, and lease recovery runs the task again. So no production code
// but StopTask refers to CancelTaskAtomic, and none but cmd/fleet's
// registration (Storage.SetRunStopper) refers to InterruptRun; a new way to
// stop a task calls StopTask.
func TestEveryStopGoesThroughStopTask(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// thisFile = <root>/internal/sched/storage/stop_task_test.go
	pkgDir := filepath.Dir(thisFile)
	root := filepath.Clean(filepath.Join(pkgDir, "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s: %v", root, err)
	}
	// Each half of a stop: the methods that define or are its one caller
	// (package dir → method names); the one reference allowed outside them,
	// an argument of the call named by via in file; and what to do instead.
	halves := map[string]struct {
		defs  map[string][]string
		file  string
		via   string
		fixIt string
	}{
		"CancelTaskAtomic": {
			defs:  map[string][]string{pkgDir: {"CancelTaskAtomic", "StopTask"}},
			fixIt: "stop a task with Storage.StopTask, which also interrupts the run this process is executing",
		},
		"InterruptRun": {
			defs:  map[string][]string{filepath.Join(root, "internal", "runner"): {"InterruptRun"}},
			file:  filepath.Join("cmd", "fleet", "main.go"),
			via:   "SetRunStopper",
			fixIt: "stop a task with Storage.StopTask, which cancels the row first; only cmd/fleet registers InterruptRun (SetRunStopper)",
		},
	}

	var found []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "vendor" || path == filepath.Join(root, "web")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte("CancelTaskAtomic")) && !bytes.Contains(src, []byte("InterruptRun")) {
			return nil
		}
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		// The references that are an allowed call's arguments. Inspect visits
		// a call before its arguments, so they are known when reached.
		allowed := map[*ast.SelectorExpr]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				fun, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				for _, arg := range n.Args {
					if ref, ok := arg.(*ast.SelectorExpr); ok {
						if half, ok := halves[ref.Sel.Name]; ok && half.via != "" && rel == half.file && fun.Sel.Name == half.via {
							allowed[ref] = true
						}
					}
				}
			case *ast.FuncDecl:
				for _, half := range halves {
					for _, name := range half.defs[filepath.Dir(path)] {
						if n.Recv != nil && n.Name.Name == name {
							return false
						}
					}
				}
			case *ast.SelectorExpr:
				if half, ok := halves[n.Sel.Name]; ok && !allowed[n] {
					found = append(found, rel+":"+strings.TrimPrefix(fset.Position(n.Pos()).String(), path+":")+" refers to "+n.Sel.Name+": "+half.fixIt)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, f := range found {
		t.Error(f)
	}
}
