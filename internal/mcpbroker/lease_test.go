package mcpbroker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

type fakeLeaseBroker struct {
	*fakeScopedBroker
	released string
	err      error
}

func (b *fakeLeaseBroker) ReleaseConversation(_ context.Context, id string) error {
	b.released = id
	return b.err
}

// queuedBroker answers a call after noting a wait for its server.
type queuedBroker struct{ *fakeBroker }

func (b queuedBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	mcp.NoteQueueWait(ctx, 40*time.Millisecond)
	mcp.NoteQueueWait(ctx, 2*time.Millisecond)
	return b.fakeBroker.CallMCP(ctx, server, tool, args)
}

func TestClientServer_ConversationID(t *testing.T) {
	fake := &fakeLeaseBroker{fakeScopedBroker: &fakeScopedBroker{fakeBroker: &fakeBroker{}, scopeID: "s"}}
	client := loopback(t, fake)
	ctx := context.Background()
	if _, err := client.OpenScope(ctx, ScopeSpec{ConversationID: "conv-1"}); err != nil {
		t.Fatal(err)
	}
	if fake.openSpec.ConversationID != "conv-1" {
		t.Fatalf("conversation id lost on the wire: %+v", fake.openSpec)
	}
	for name, spec := range map[string]ScopeSpec{
		"task":   {ConversationID: "conv-2", TaskID: "task-1"},
		"remote": {ConversationID: "conv-2", Remote: &RemoteScopeSpec{UserEmail: "a@example.com"}},
	} {
		if _, err := client.OpenScope(ctx, spec); err == nil || !strings.Contains(err.Error(), "conversation ID") {
			t.Errorf("%s scope with a conversation id = %v, want refused", name, err)
		}
	}
	if fake.openSpec.ConversationID != "conv-1" {
		t.Error("a refused scope reached the backend")
	}
}

func TestClientServer_ReleaseConversation(t *testing.T) {
	fake := &fakeLeaseBroker{fakeScopedBroker: &fakeScopedBroker{fakeBroker: &fakeBroker{}}}
	client := loopback(t, fake)
	if err := client.ReleaseConversation(context.Background(), "conv-1"); err != nil || fake.released != "conv-1" {
		t.Fatalf("released %q, err %v", fake.released, err)
	}
	fake.err = errors.New("secret detail")
	if err := client.ReleaseConversation(context.Background(), "conv-1"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v, want a value-free failure", err)
	}
	// A backend with no leases has nothing to release.
	if err := loopback(t, &fakeBroker{}).ReleaseConversation(context.Background(), "conv-1"); err != nil {
		t.Fatalf("no lease support: %v", err)
	}
}

func TestClientServer_QueueWaitCrossesTheWire(t *testing.T) {
	client := loopback(t, queuedBroker{&fakeBroker{text: "ok"}})
	var waited atomic.Int64
	ctx := mcp.WithQueueWait(context.Background(), func(d time.Duration) { waited.Add(int64(d)) })
	if _, _, err := client.CallMCP(ctx, "s", "t", nil); err != nil {
		t.Fatal(err)
	}
	if got := time.Duration(waited.Load()); got != 42*time.Millisecond {
		t.Fatalf("queue wait = %v, want 42ms", got)
	}
}
