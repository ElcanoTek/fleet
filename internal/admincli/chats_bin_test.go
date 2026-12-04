package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/store"
)

// An administrator reads a chat in the recycle bin before restoring or
// purging it, and audits a purged chat by its surviving record of admin
// changes (ADR-0116). The read verbs find both, by id or prefix, against the
// real store; the verbs that change a chat still refuse a binned one.
func TestChatsReadVerbs_RecycleBinAndPurgedChat(t *testing.T) {
	d := fleetEnv(t)
	st := d.Chat(t)
	ctx := context.Background()
	owner := "owner@bin.test"
	if _, err := st.CreateUser(ctx, owner, "bin-password-1"); err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateConversation(ctx, owner, "Kartik's fork", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	text, err := json.Marshal(agent.TextContent{Text: "pace the Acme line items"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendHistory(ctx, c.ID, []agent.HistoryEntry{{Role: "user", Type: "text", Content: text}}); err != nil {
		t.Fatal(err)
	}
	admin := store.AdminActor{Email: "robbie@ops.test", Via: store.AdminViaCLI}
	if _, err := st.AdminSetNote(ctx, admin, c.ID, "Your patrol is paused while we look."); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdminMoveChatToBin(ctx, c.ID, "moved to the bin"); err != nil {
		t.Fatal(err)
	}
	prefix := c.ID[:store.MinChatScheduleIDPrefix]

	run := func(fn func(out *bytes.Buffer) int) (int, string) {
		t.Helper()
		var out bytes.Buffer
		var code int
		stderr := captureStderr(t, func() { code = fn(&out) })
		return code, out.String() + stderr
	}
	read := []struct {
		name string
		fn   func(out *bytes.Buffer) int
		want string
	}{
		{"show", func(out *bytes.Buffer) int { return chatsShow([]string{prefix}, out) }, "in the recycle bin"},
		{"history", func(out *bytes.Buffer) int { return chatsHistory([]string{prefix}, out) }, "pace the Acme line items"},
		{"note", func(out *bytes.Buffer) int { return chatsNote([]string{prefix}, strings.NewReader(""), out) }, "Your patrol is paused while we look."},
		{"actions", func(out *bytes.Buffer) int { return chatsActions([]string{prefix}, out) }, "note_set"},
	}
	for _, r := range read {
		code, out := run(r.fn)
		if code != 0 || !strings.Contains(out, r.want) {
			t.Fatalf("%s of a binned chat: exit %d, want %q in:\n%s", r.name, code, r.want, out)
		}
	}

	// Changing a binned chat stays refused: restore it first.
	if code, out := run(func(out *bytes.Buffer) int {
		return chatsNote([]string{prefix, "--text", "replaced"}, strings.NewReader(""), out)
	}); code == 0 || !strings.Contains(out, "restore it first") {
		t.Fatalf("note --text on a binned chat: exit %d:\n%s", code, out)
	}
	if n, err := st.GetAdminNote(ctx, c.ID); err != nil || n == nil || n.Text != "Your patrol is paused while we look." {
		t.Fatalf("note after a refused replace = %+v, %v", n, err)
	}

	if err := st.AdminPurgeChat(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	// The chat is gone; its record of admin changes is not, by full id or
	// by the short id the listings print.
	for _, id := range []string{c.ID, prefix} {
		code, out := run(func(out *bytes.Buffer) int { return chatsActions([]string{id}, out) })
		if code != 0 || !strings.Contains(out, "note_set") {
			t.Fatalf("actions %s of a purged chat: exit %d:\n%s", id, code, out)
		}
	}
	if code, out := run(func(out *bytes.Buffer) int { return chatsShow([]string{c.ID}, out) }); code == 0 || !strings.Contains(out, store.ErrConversationNotFound.Error()) {
		t.Fatalf("show of a purged chat: exit %d:\n%s", code, out)
	}
	if code, out := run(func(out *bytes.Buffer) int { return chatsActions([]string{"00000000-no-such-chat"}, out) }); code == 0 || !strings.Contains(out, store.ErrConversationNotFound.Error()) {
		t.Fatalf("actions of an unknown chat: exit %d:\n%s", code, out)
	}
}
