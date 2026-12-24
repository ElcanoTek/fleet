package mcp

import (
	"context"
	"time"
)

type queueWaitKey struct{}

// WithQueueWait attaches a sink that Server.callTool hands the time a call
// spent waiting its turn on the server (its concurrency slot and its lock)
// before the request was sent, so the tool-call ledger can tell a slow tool
// from a queued one (docs/TOOL-TIMING.md). Like WithProgress, the value does
// not cross a process boundary: the out-of-process broker reports the child's
// wait on its own wire and calls the sink with it.
func WithQueueWait(ctx context.Context, fn func(time.Duration)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, queueWaitKey{}, fn)
}

// NoteQueueWait hands d to ctx's WithQueueWait sink, if there is one.
func NoteQueueWait(ctx context.Context, d time.Duration) {
	if fn, _ := ctx.Value(queueWaitKey{}).(func(time.Duration)); fn != nil && d > 0 {
		fn(d)
	}
}
