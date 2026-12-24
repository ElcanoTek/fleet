package agentcore

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"
)

// fantasy reads Info().Parallel off the outermost wrapper, so a wrapper that
// dropped it would quietly run every read one at a time.
func TestToolWrappers_PreserveParallel(t *testing.T) {
	type in struct{}
	run := func(context.Context, in, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("ok"), nil
	}
	for _, want := range []bool{true, false} {
		inner := fantasy.NewAgentTool("reader", "reads", run)
		if want {
			inner = fantasy.NewParallelAgentTool("reader", "reads", run)
		}
		policy := NewInteractivePolicy(0, 0, nil, nil)
		guarded := &policyGuardedTool{inner: inner, policy: policy}
		contained := &panicContainedTool{inner: guarded, name: "reader", policy: policy}
		bounded := BoundModelOutputTools([]fantasy.AgentTool{contained})[0]
		for name, tool := range map[string]fantasy.AgentTool{
			"policyGuardedTool": guarded, "panicContainedTool": contained, "modelOutputBoundaryTool": bounded,
		} {
			if got := tool.Info().Parallel; got != want {
				t.Errorf("%s: Parallel = %v, want %v", name, got, want)
			}
		}
		if _, ok := bounded.(*modelOutputBoundaryTool); !ok {
			t.Errorf("BoundModelOutputTools returned %T, so the boundary wrapper went untested", bounded)
		}
	}
}

// The governed wrappers are shared by every call of a tool, so parallel calls
// go through one policy at once (run under -race).
func TestToolWrappers_ConcurrentCalls(t *testing.T) {
	var ran atomic.Int64
	inner := fantasy.NewParallelAgentTool("view_file", "reads", func(_ context.Context, p struct {
		Path string `json:"path"`
	}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		ran.Add(1)
		return fantasy.NewTextResponse(p.Path), nil
	})
	policy := NewInteractivePolicy(0, 0, nil, nil)
	tool := BoundModelOutputTools([]fantasy.AgentTool{&panicContainedTool{
		inner: &policyGuardedTool{inner: inner, policy: policy}, name: "view_file", policy: policy,
	}})[0]
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			want := fmt.Sprintf("file-%d", i)
			resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: fmt.Sprint(i), Name: "view_file", Input: fmt.Sprintf(`{"path":%q}`, want)})
			if err != nil || resp.IsError || resp.Content != want {
				t.Errorf("call %d = %+v, %v", i, resp, err)
			}
		})
	}
	wg.Wait()
	if ran.Load() != n {
		t.Errorf("ran %d of %d calls", ran.Load(), n)
	}
}
