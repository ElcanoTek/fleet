package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// TestRecoverMiddleware_PanicReturns500 asserts a panic in a synchronous chat
// handler is converted into a 500 rather than crashing the single-host process.
func TestRecoverMiddleware_PanicReturns500(t *testing.T) {
	t.Parallel()

	h := recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/chat", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

// TestRecoverMiddleware_PassesThroughOK confirms the middleware is transparent
// for a normal handler.
func TestRecoverMiddleware_PassesThroughOK(t *testing.T) {
	t.Parallel()

	h := recoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/chat", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTeapot)
	}
}

// panickingEngine panics in its turn: before the turn ends, or, with
// afterCompleted, once the fake engine's turn has committed and emitted
// turn.completed (as a panic in the post-turn work does).
type panickingEngine struct {
	fakeEngine
	afterCompleted bool
}

func (e *panickingEngine) RunTurn(ctx context.Context, in TurnInput, sink agent.EventSink) (*TurnResult, error) {
	if e.afterCompleted {
		if _, err := e.fakeEngine.RunTurn(ctx, in, sink); err != nil {
			return nil, err
		}
	}
	panic("engine exploded")
}

// A chat turn that panics ends with exactly one terminal frame, and the turn
// is recorded with that frame's status: turn.error for a panic before the
// turn ended, and, for one after it, the frame the turn already emitted. A
// second turn.error used to follow turn.completed, marking a reply the user
// saw finish as failed and recording the turn as an error although its
// history committed complete.
func TestTurnPanicEndsWithOneTerminalFrame(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		afterCompleted bool
		frame          string
		status         store.TurnStatus
	}{
		{"before the turn ended", false, "turn.error", store.TurnStatusError},
		{"after the turn completed", true, "turn.completed", store.TurnStatusCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			st := newFakeChatStore()
			srv := newDefaultChatServer(t, &panickingEngine{afterCompleted: tc.afterCompleted}, st)
			conv, _ := st.CreateConversation(context.Background(), "u@x.com", "t", "generic", "", false)
			postChatRequest(t, srv, map[string]any{"message": "go", "conversation_id": conv.ID})
			entry, ok := srv.getInflight(conv.ID)
			if !ok {
				t.Fatal("no inflight turn")
			}
			eventually(t, entry.buf.Sealed, "the turn never sealed its stream")

			events := bufferEvents(entry.buf)
			var terminal []string
			for _, ev := range events {
				switch ev.Name {
				case "turn.completed", "turn.cancelled", "turn.error", "turn.model_required":
					terminal = append(terminal, ev.Name)
				}
			}
			if len(terminal) != 1 || terminal[0] != tc.frame {
				t.Fatalf("terminal frames = %v, want exactly one %s", terminal, tc.frame)
			}
			if got := inferTerminalStatus(events); got != tc.status {
				t.Errorf("the turn is recorded %s, want %s", got, tc.status)
			}
		})
	}
}
