package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
)

// Edit and Retry re-send the conversation's last prompt with
// POST /truncate?mode=edit_last&keep=<id>, where keep is the newest row the
// client still shows above that prompt. The server deletes the latest stored
// user turn and everything after it, and only when that turn is newer than
// keep: a prompt the server never stored (a refused send, or a turn that
// failed before it committed its input) leaves the latest stored user turn at
// or below keep, so nothing is deleted. The client cannot reliably tell a
// stored prompt from an unstored one (F-110); the row ids can.
func TestConversationTruncateEditLast(t *testing.T) {
	t.Parallel()

	const owner = "alice@x.com"
	two := []agent.HistoryEntry{
		textEntry("user", "first question"),
		textEntry("assistant", "first answer"),
		textEntry("user", "second question"),
		textEntry("assistant", "second answer"),
	}
	one := two[:2]

	cases := []struct {
		name string
		seed []agent.HistoryEntry
		// keep picks the keep parameter from the seeded row ids; "" sends none.
		keep func(ids []int64) string
		want []string
	}{
		{
			// The ordinary Edit or Retry of a stored second turn: that turn
			// goes, and the first turn keeps its answer.
			name: "a stored prompt and its reply are deleted",
			seed: two,
			keep: func(ids []int64) string { return fmt.Sprint(ids[1]) },
			want: []string{"first question", "first answer"},
		},
		{
			// The prompt being re-sent was never stored: the latest stored
			// user turn is one the client still shows.
			name: "an unstored prompt deletes nothing",
			seed: one,
			keep: func(ids []int64) string { return fmt.Sprint(ids[1]) },
			want: []string{"first question", "first answer"},
		},
		{
			// Without keep the latest user turn still goes, and only it: the
			// turn before keeps its answer.
			name: "without keep only the latest user turn goes",
			seed: two,
			keep: func([]int64) string { return "" },
			want: []string{"first question", "first answer"},
		},
		{
			name: "the first turn of a chat is deleted whole",
			seed: one,
			keep: func([]int64) string { return "0" },
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := serverFixture(t)
			seedUsers(t, srv, owner)
			st := srv.concreteStore(t)
			ctx := t.Context()
			conv, err := st.CreateConversation(ctx, owner, "Report", "victoria", "m", false)
			if err != nil {
				t.Fatalf("CreateConversation: %v", err)
			}
			ids, err := st.AppendHistory(ctx, conv.ID, tc.seed)
			if err != nil {
				t.Fatalf("AppendHistory: %v", err)
			}
			path := "/conversations/" + conv.ID + "/truncate?mode=edit_last"
			if k := tc.keep(ids); k != "" {
				path += "&keep=" + k
			}
			if w := do(t, srv.Routes(), http.MethodPost, path, nil, owner); w.Code != http.StatusNoContent {
				t.Fatalf("POST %s = %d %s, want 204", path, w.Code, w.Body.String())
			}
			history, err := st.LoadHistory(ctx, conv.ID)
			if err != nil {
				t.Fatalf("LoadHistory: %v", err)
			}
			got := make([]string, 0, len(history))
			for _, e := range history {
				got = append(got, textOf(t, e))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("history after the truncate = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConversationTruncateEditLastRejectsABadKeep(t *testing.T) {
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
	if _, err := st.AppendHistory(ctx, conv.ID, []agent.HistoryEntry{
		textEntry("user", "first question"),
		textEntry("assistant", "first answer"),
	}); err != nil {
		t.Fatalf("AppendHistory: %v", err)
	}
	for _, keep := range []string{"-1", "abc", "1.5"} {
		path := "/conversations/" + conv.ID + "/truncate?mode=edit_last&keep=" + keep
		if w := do(t, srv.Routes(), http.MethodPost, path, nil, owner); w.Code != http.StatusBadRequest {
			t.Fatalf("POST %s = %d %s, want 400", path, w.Code, w.Body.String())
		}
	}
	history, err := st.LoadHistory(ctx, conv.ID)
	if err != nil {
		t.Fatalf("LoadHistory: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("messages after the refused truncates = %d, want both", len(history))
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
