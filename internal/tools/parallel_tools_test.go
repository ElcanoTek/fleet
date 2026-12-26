package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// parallelNativeTools are the only native tools fantasy may run at the same
// time: each only reads, makes no paid model calls, and holds no state a second
// call could disturb. Paid metadata tools (suggest_*) stay sequential so each
// call is metered against the run's cost/token ceilings before the next starts.
var parallelNativeTools = map[string]bool{
	"view_file": true, "find_files": true, "search_files": true, "web_search": true, "web_fetch": true,
}

func TestNativeTools_OnlyReadOnlyOnesAreParallel(t *testing.T) {
	t.Parallel()
	roster := append(DefaultTools(),
		NewSuggestBranchNameTool(nil, ""), NewSuggestCommitMessageTool(nil, ""), NewSuggestPRDescriptionTool(nil, ""))
	seen := map[string]bool{}
	for _, tool := range roster {
		info := tool.Info()
		seen[info.Name] = true
		if info.Parallel != parallelNativeTools[info.Name] {
			t.Errorf("%s: Parallel = %v, want %v", info.Name, info.Parallel, parallelNativeTools[info.Name])
		}
	}
	for name := range parallelNativeTools {
		if !seen[name] {
			t.Errorf("%s is not in the roster this test reads", name)
		}
	}
	for _, name := range []string{"bash", "run_python", "write_file", "edit_file", "xlsx_workbook", "download_url", "show_ui", "connector_studio"} {
		if !seen[name] {
			t.Errorf("%s is not in the default roster; the sequential half tests nothing for it", name)
		}
	}
}

// Calls that slept for the same slot wake together. Each must claim a slot of
// its own, or a burst of parallel searches trips the search engine's bot check.
func TestRateLimiter_ConcurrentWaitersStaySpaced(t *testing.T) {
	t.Parallel()
	const n, interval = 6, 30 * time.Millisecond
	rl := newRateLimiter(interval)
	start := time.Now()
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := rl.wait(context.Background(), "k"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, want := time.Since(start), (n-1)*interval; got < want {
		t.Errorf("%d calls went out in %s; %s apart they take at least %s", n, got, interval, want)
	}
}

func TestRateLimiter_PerMinuteLimitAndCancel(t *testing.T) {
	t.Parallel()
	rl := newRateLimiter(0)
	now := time.Now()
	for i := range rateLimitPerMinute {
		if d := rl.claim("k", now); d != 0 {
			t.Fatalf("request %d was told to wait %s", i+1, d)
		}
	}
	if d := rl.claim("k", now); d <= 0 {
		t.Fatal("the request over the per-minute limit went out")
	}
	if d := rl.claim("other", now); d != 0 {
		t.Errorf("another key waits %s for this one's limit", d)
	}
	if d := rl.claim("k", now.Add(time.Minute+time.Second)); d != 0 {
		t.Errorf("the next minute still waits %s", d)
	}

	full := newRateLimiter(time.Hour)
	full.claim("k", time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := full.wait(ctx, "k"); err == nil {
		t.Error("a cancelled wait returned no error")
	}
}

// One tool instance serves every parallel call of a step (run under -race).
func TestWebFetch_ConcurrentCalls(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<p>page %s</p>", r.URL.Path)
	}))
	defer srv.Close()
	tool := &webFetchTool{client: srv.Client(), rateLimiter: newRateLimiter(0)}
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			got, err := tool.run(context.Background(), fmt.Sprintf("%s/%d", srv.URL, i))
			if err != nil || !strings.Contains(got, fmt.Sprintf("page /%d", i)) {
				t.Errorf("call %d: %q, %v", i, got, err)
			}
		})
	}
	wg.Wait()
}

// The descriptions are sent with every request, so what they cost is checked:
// raise a limit only for guidance a model gets wrong without it.
func TestNativeToolDescriptions_StaySmall(t *testing.T) {
	t.Parallel()
	limits := map[string]int{"bash": 1200, "run_python": 2400, "chat_patrol": 900, "connector_studio": 3400}
	for _, tool := range DefaultTools() {
		info := tool.Info()
		if limit, ok := limits[info.Name]; ok && len(info.Description) > limit {
			t.Errorf("%s: description is %d bytes, over its limit of %d", info.Name, len(info.Description), limit)
		}
	}
}
