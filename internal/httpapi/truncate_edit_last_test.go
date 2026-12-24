package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// Edit and Retry re-send a prompt with POST /truncate?mode=edit_last&row=<id>,
// naming the stored user row of the turn to delete. Only that turn goes: the
// turn before it keeps its answer, and a prompt the server never stored has
// no row to name (the client then sends no truncate). Deleting "the latest
// user turn" by position instead removed the turn before an unstored prompt,
// and every ordinary Retry also took the previous turn's answer (F-110).
func TestConversationTruncateEditLast(t *testing.T) {
	t.Parallel()

	const owner = "alice@x.com"
	srv := serverFixture(t)
	seedUsers(t, srv, owner)
	st := srv.concreteStore(t)
	ctx := t.Context()
	conv, err := st.CreateConversation(ctx, owner, "Report", "victoria", "m", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	ids, err := st.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		textEntry("user", "first question"),
		textEntry("assistant", "first answer"),
		textEntry("user", "second question"),
		textEntry("assistant", "second answer"),
	})
	if err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	h := srv.Routes()
	history := func() []string {
		t.Helper()
		entries, err := st.LoadHistory(ctx, conv.ID)
		if err != nil {
			t.Fatalf("LoadHistory: %v", err)
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, textOf(t, e))
		}
		return out
	}
	post := func(query string, want int) {
		t.Helper()
		path := "/conversations/" + conv.ID + "/truncate?mode=edit_last" + query
		if w := do(t, h, http.MethodPost, path, nil, owner); w.Code != want {
			t.Fatalf("POST %s = %d %s, want %d", path, w.Code, w.Body.String(), want)
		}
	}

	// No row, or one that is not a positive id, is refused and deletes nothing.
	for _, q := range []string{"", "&row=", "&row=0", "&row=-1", "&row=abc", "&row=1.5", "&after=0", "&after=x",
		fmt.Sprintf("&row=%d&after=%d", ids[2], ids[2])} {
		post(q, http.StatusBadRequest)
	}
	// A row that is not a user row (the first answer) deletes nothing.
	post(fmt.Sprintf("&row=%d", ids[1]), http.StatusNoContent)
	all := []string{"first question", "first answer", "second question", "second answer"}
	if got := history(); !slices.Equal(got, all) {
		t.Fatalf("history after truncates naming no user turn = %q, want %q", got, all)
	}

	// after= keeps the named prompt and deletes the rest of its turn (a
	// steered message's re-send, which follows its turn's opening prompt).
	post(fmt.Sprintf("&after=%d", ids[2]), http.StatusNoContent)
	kept := []string{"first question", "first answer", "second question"}
	if got := history(); !slices.Equal(got, kept) {
		t.Fatalf("history after deleting the rest of the second turn = %q, want %q", got, kept)
	}

	// Naming the second prompt deletes its turn, and the first turn keeps
	// its answer.
	post(fmt.Sprintf("&row=%d", ids[2]), http.StatusNoContent)
	want := []string{"first question", "first answer"}
	if got := history(); !slices.Equal(got, want) {
		t.Fatalf("history after deleting the second turn = %q, want %q", got, want)
	}
}

// textOf is a text entry's words, as textEntry wrote them.
func textOf(t *testing.T, e agent.HistoryEntry) string {
	t.Helper()
	var c agent.TextContent
	if err := json.Unmarshal(e.Content, &c); err != nil {
		t.Fatalf("entry %d content %s: %v", e.ID, e.Content, err)
	}
	return c.Text
}

// commitThenFailEngine stores the turn's user entry, as a live turn does
// before its first provider call, and then fails.
type commitThenFailEngine struct{ *fakeEngine }

func (e *commitThenFailEngine) RunTurn(ctx context.Context, in TurnInput, _ agent.EventSink) (*TurnResult, error) {
	if err := in.CommitUser(ctx, textEntry("user", "go")); err != nil {
		return nil, err
	}
	return nil, errors.New("the provider failed")
}

// A turn that stored its prompt and then failed sends no finished turn's
// history.persisted, so the prompt's row id goes out the moment it is stored:
// without it the client could not name the turn for Edit or Retry to delete,
// and the re-send would store the prompt twice.
func TestTurnThatFailsAfterStoringItsPromptNamesItsRow(t *testing.T) {
	t.Parallel()

	st := newFakeChatStore()
	srv := newDefaultChatServer(t, &commitThenFailEngine{fakeEngine: &fakeEngine{}}, st)
	conv, err := st.CreateConversation(context.Background(), "u@x.com", "t", "generic", "", false)
	if err != nil {
		t.Fatal(err)
	}
	w := postChatRequest(t, srv, map[string]any{"message": "go", "conversation_id": conv.ID})
	body := w.Body.String()
	history, err := st.LoadHistory(context.Background(), conv.ID)
	if err != nil || len(history) != 1 {
		t.Fatalf("stored history = %v, %v; want the one prompt", history, err)
	}
	// The fake store numbers rows from 1; the prompt is its first.
	want := "event: history.persisted\ndata: {\"entries\":[{\"id\":1,\"role\":\"user\"}]}"
	if !strings.Contains(body, want) {
		t.Fatalf("no history.persisted naming the stored prompt (%q) in:\n%s", want, body)
	}
	if strings.Index(body, "event: history.persisted") > strings.Index(body, "event: turn.error") {
		t.Fatalf("history.persisted came after turn.error:\n%s", body)
	}
}
