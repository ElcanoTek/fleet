package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"testing"
	"time"
)

// recordWriter hands each log record written to it to a channel, and never
// blocks the code that logs: a record that does not fit is dropped.
type recordWriter chan []byte

func (w recordWriter) Write(p []byte) (int, error) {
	select {
	case w <- append([]byte(nil), p...):
	default:
	}
	return len(p), nil
}

// TestReleaseChatSession_LogsNoLineBreaksFromTheID: the conversation id comes
// from the request path, so a failed release must not log its line breaks
// (CodeQL go/log-injection). The credential owner still gets the exact id.
func TestReleaseChatSession_LogsNoLineBreaksFromTheID(t *testing.T) {
	records := make(recordWriter, 64)
	// SetDefault also points the log package at the handler, and setting the
	// old default back does not undo that.
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewJSONHandler(records, nil)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(out)
		log.SetFlags(flags)
	})

	const id = "conv-1\r\nlevel=ERROR forged"
	released := make(chan string, 1)
	m := &Manager{releaseMCPLeases: func(_ context.Context, got string) error {
		released <- got
		return errors.New("broker gone")
	}}
	m.ReleaseChatSession(id)
	if got := <-released; got != id {
		t.Fatalf("released %q, want the id unchanged", got)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case raw := <-records:
			var rec map[string]any
			if err := json.Unmarshal(raw, &rec); err != nil {
				t.Fatal(err)
			}
			if rec["conv_id"] == nil {
				continue // another test's background work
			}
			if rec["conv_id"] != "conv-1level=ERROR forged" {
				t.Fatalf("logged conv_id = %q, want it without line breaks", rec["conv_id"])
			}
			return
		case <-deadline:
			t.Fatal("the failed release was not logged")
		}
	}
}
