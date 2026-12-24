package chattui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Automatic memory saves in the terminal (ADR-0128). The server saves some of
// what a person says about themself without a card, but only for a client that
// shows the notice and an Undo; this file is that notice and that Undo.

// savedMemory is one memory.auto_saved frame.
type savedMemory struct {
	id, content string
	teamChats   bool
}

// parseSavedMemory reads the frame, its text as one line safe to print. ok is
// false for a frame that names no memory.
func parseSavedMemory(ev Event) (m savedMemory, ok bool) {
	m = savedMemory{id: strings.TrimSpace(ev.Str("id"))}
	m.content = sanitizeTerminalText(strings.Join(strings.Fields(ev.Str("content")), " "))
	m.teamChats, _ = ev.Data["team_chats"].(bool)
	return m, m.id != ""
}

// label is the memory with where else it is used, when that is not only the
// person's own chats.
func (m savedMemory) label() string {
	if m.teamChats {
		return m.content + " · also used in team chats"
	}
	return m.content
}

// oneShotNotice is the stderr line of a non-interactive turn, which has no
// prompt to undo from.
func (m savedMemory) oneShotNotice() string {
	return "✦ saved to memory: " + m.label() +
		" (undo in Settings → Memories, or POST /memories/" + sanitizeTerminal(url.PathEscape(m.id)) + "/undo)"
}

// UndoMemory takes back a memory the server saved by itself: it is deleted and
// recorded as declined, so it is not suggested again. The chat server's own
// path, like every call here; /api/memories is the browser's, behind a session.
func (c *Client) UndoMemory(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.ServerURL+"/memories/"+url.PathEscape(id)+"/undo", nil)
	if err != nil {
		return err
	}
	c.setAuthHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect %s: %w", c.cfg.ServerURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return c.refusal(resp)
	}
	return nil
}

// memoryUndoneMsg reports the outcome of a /undo-memory POST.
type memoryUndoneMsg struct {
	memory savedMemory
	err    error
}

// noteSavedMemory shows the save under this turn's output and makes it the
// next one /undo-memory takes back.
func (m *model) noteSavedMemory(ev Event) {
	saved, ok := parseSavedMemory(ev)
	if !ok {
		return
	}
	m.savedMemories = append(m.savedMemories, saved)
	m.memoryLines = append(m.memoryLines,
		styleToolOK.Render("✦ Saved to memory: ")+saved.label()+styleDim.Render("  (/undo-memory · Settings → Memories)"))
}

// undoMemory takes back the most recent automatic save not undone yet, so
// repeating the command walks back through them. A memory is the person's, not
// a conversation's: /new and /resume keep the list.
func (m *model) undoMemory() tea.Cmd {
	n := len(m.savedMemories)
	if n == 0 {
		return m.reviewNote("— no memory saved in this session to undo —")
	}
	last := m.savedMemories[n-1]
	m.savedMemories = m.savedMemories[:n-1]
	client := m.client
	return func() tea.Msg {
		return memoryUndoneMsg{memory: last, err: client.UndoMemory(context.Background(), last.id)}
	}
}

func (m *model) finishUndoMemory(msg memoryUndoneMsg) {
	var refused *StatusError
	switch {
	case msg.err == nil:
		m.reviewNote("— removed from memory: " + msg.memory.content + " —")
	case errors.As(msg.err, &refused) && refused.Code == http.StatusNotFound:
		m.reviewNote("— already removed from memory: " + msg.memory.content + " —")
	default:
		// Still saved, so still the one to undo.
		m.savedMemories = append(m.savedMemories, msg.memory)
		m.statusErr = "memory not undone: " + sanitizeTerminalText(msg.err.Error())
		m.history = append(m.history, styleErr.Render("error: ")+m.statusErr+styleDim.Render("  (/undo-memory to retry)"))
	}
}

// memoryResultLine is the tool line of a propose_memory call the server
// answered through its blocked path, which nothing failed on: a suggestion was
// put up (the web chat draws it), or none was due. "" for any other result.
func memoryResultLine(tool, text string) string {
	switch {
	case tool != "propose_memory":
		return ""
	case strings.HasPrefix(text, "MEMORY_PROPOSED:"):
		return styleToolOK.Render("✦ "+tool) + styleDim.Render(" suggested · Save or Skip it on the web")
	case strings.HasPrefix(text, "MEMORY_NOT_NEEDED:"):
		return styleDim.Render("○ " + tool + " nothing new to save")
	}
	return ""
}
