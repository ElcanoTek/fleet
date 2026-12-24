package chattui

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func savedEvent(id, content string) Event {
	return Event{Name: "memory.auto_saved", Data: map[string]any{"id": id, "content": content, "kind": "preference"}}
}

// TestAutoSavedMemoryNoticeAndUndo: every automatic save is announced in the
// transcript, safe to print, and /undo-memory takes them back newest first.
func TestAutoSavedMemoryNoticeAndUndo(t *testing.T) {
	var calls []string
	fail := http.StatusInternalServerError
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("X-API-Key") != "sekret" || r.Header.Get("X-Fleet-Client") != "fleet-chat" {
			t.Errorf("headers = %v", r.Header)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/memories/gone/"):
			http.Error(w, "memory not found", http.StatusNotFound)
		case fail != 0:
			http.Error(w, "busy", fail)
			fail = 0
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	m := newModel(Config{ServerURL: srv.URL, APIKey: "sekret"})
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	m = updated.(*model)
	undo := func() string {
		t.Helper()
		cmd := m.runSlash("/undo-memory")
		if cmd == nil {
			t.Fatal("/undo-memory sent nothing")
		}
		m.Update(cmd())
		return visibleText(m.history[len(m.history)-1])
	}

	if cmd := m.runSlash("/undo-memory"); cmd != nil || !strings.Contains(m.history[len(m.history)-1], "no memory") {
		t.Error("nothing saved: /undo-memory should only say so")
	}

	m.streaming = true
	m.applyEvent(savedEvent("gone", "lives in Seattle"))
	m.applyEvent(savedEvent("m-2", "prefers\n short\x1b[2J bullets"))
	m.applyEvent(savedEvent("", "names no memory"))
	const notice = `✦ Saved to memory: prefers short\u001b[2J bullets  (/undo-memory · Settings → Memories)`
	if live := visibleText(m.transcriptContent()); !strings.Contains(live, notice) {
		t.Errorf("live transcript lacks the notice:\n%s", live)
	}
	m.finishTurn(turnDoneMsg{convID: "c"})
	if done := visibleText(strings.Join(m.history, "\n")); strings.Count(done, "Saved to memory") != 2 || !strings.Contains(done, notice) {
		t.Errorf("committed transcript:\n%s", done)
	}
	if len(m.memoryLines) != 0 {
		t.Error("the notice would repeat on the next turn")
	}

	m.runSlash("/new") // a memory is the person's, not the conversation's
	if got := undo(); !strings.Contains(got, "server returned 500") {
		t.Errorf("failed undo = %q", got)
	}
	if got := undo(); !strings.Contains(got, `removed from memory: prefers short\u001b[2J bullets`) {
		t.Errorf("undo after a failure = %q", got)
	}
	if got := undo(); !strings.Contains(got, "already removed from memory: lives in Seattle") {
		t.Errorf("undo of a memory deleted elsewhere = %q", got)
	}
	if m.runSlash("/undo-memory") != nil {
		t.Error("everything is undone, yet /undo-memory sent another request")
	}
	if want := []string{"POST /memories/m-2/undo", "POST /memories/m-2/undo", "POST /memories/gone/undo"}; !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
	if m.runSlash("/help"); !strings.Contains(m.history[len(m.history)-1], "/undo-memory") {
		t.Error("/help does not list /undo-memory")
	}
}

// TestRunOneShot_AutoSavedMemoryGoesToStderr: the save arrives after the
// turn's terminal frame, and stdout stays the reply alone.
func TestRunOneShot_AutoSavedMemoryGoesToStderr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: text.delta\ndata: {\"text\":\"Noted.\"}\n\nevent: turn.completed\ndata: {}\n\n"+
			"event: memory.auto_saved\ndata: {\"id\":\"m-1\",\"content\":\"likes\\u001b[2J tea\",\"team_chats\":true}\n\n")
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	if code := runOneShot(NewClient(Config{ServerURL: srv.URL}), "", "hi", strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatal(code, errOut.String())
	}
	if out.String() != "Noted.\n" {
		t.Errorf("stdout = %q", out.String())
	}
	want := `✦ saved to memory: likes\u001b[2J tea · also used in team chats (undo in Settings → Memories, or POST /memories/m-1/undo)`
	if !strings.Contains(errOut.String(), want) {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

// TestMemoryProposalResultIsNotAFailure: the memory gate answers through the
// blocked path (is_err), like an approval card; only its real errors are ✗.
func TestMemoryProposalResultIsNotAFailure(t *testing.T) {
	for text, want := range map[string]string{
		"MEMORY_PROPOSED: shown to the user":   "✦ propose_memory suggested",
		"MEMORY_NOT_NEEDED: already saved":     "○ propose_memory nothing new",
		"MEMORY_PROPOSAL_FAILED: store is off": "✗ propose_memory failed",
	} {
		m := newModel(Config{ServerURL: "http://x"})
		m.applyEvent(Event{Name: "tool.call", Data: map[string]any{"name": "propose_memory"}})
		m.applyEvent(Event{Name: "tool.result", Data: map[string]any{"name": "propose_memory", "is_err": true, "text": text}})
		if got := visibleText(m.toolLines[0]); !strings.HasPrefix(got, want) {
			t.Errorf("%s: line = %q, want %q", text, got, want)
		}
	}
}
