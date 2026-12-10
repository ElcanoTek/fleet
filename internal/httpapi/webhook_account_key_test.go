package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/testdb/fleetdb"
)

// TestWebhookNotifyUserIsTheAccount: a webhook trigger whose bundle writes
// its notify_user in other capitals, with spaces around it, starts its chat
// as that account — keyed as accounts are, so the chat is in the account's
// own list and its spend is the account's one row in the usage read model
// beside the account's own chats — never as a second owner no account
// reaches (#2105 QA). Real Postgres: the list and the aggregation are SQL.
func TestWebhookNotifyUserIsTheAccount(t *testing.T) {
	// No t.Parallel: newWebhookServer sets the signing secrets with t.Setenv.
	ctx := context.Background()
	st, err := store.Open(fleetdb.New(t).ChatDSN(), fleetdb.ChatPool())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	const account = "alice@example.com"
	if _, err := st.CreateUser(ctx, account, "alice-password"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	engine := &fakeEngine{}
	srv := newWebhookServer(t, engine, st)
	t.Cleanup(func() { stopServerFixture(t, srv, st) })
	srv.clientConfig.WebhookTriggers[0].NotifyUser = "  Alice@Example.com "

	// The account's own chat, with a turn of its own.
	own, err := st.CreateConversation(ctx, account, "mine", "generic", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := st.RecordTurn(ctx, store.TurnMetric{ConversationID: own.ID, UserEmail: account, CompletedAt: time.Now().Unix(), CostUSD: 1}); err != nil {
		t.Fatalf("RecordTurn: %v", err)
	}

	body := []byte(`{"title":"Fix the widget"}`)
	w := postWebhook(t, srv, "gh", body, map[string]string{
		"X-Hub-Signature-256": hmacSig("hmac-signing-secret", body),
	})
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ConversationID == "" {
		t.Fatalf("decode response: %v (%s)", err, w.Body.String())
	}
	// The turn runs detached; its spend row is written when it ends.
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	var rows []store.UsageRow
	eventually(t, func() bool {
		rows, err = st.UsageSummary(ctx, from, to, "user")
		if err != nil {
			t.Fatalf("UsageSummary: %v", err)
		}
		turns := int64(0)
		for _, r := range rows {
			turns += r.Turns
		}
		return turns == 2
	}, "the webhook turn's spend row was never written")

	engine.mu.Lock()
	ran := engine.lastUserEmail
	engine.mu.Unlock()
	if ran != account {
		t.Errorf("the webhook turn ran as %q, want the account %q", ran, account)
	}
	convs, err := st.List(ctx, account, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	listed := false
	for _, c := range convs {
		if c.ID == resp.ConversationID {
			listed = true
			if c.UserEmail != account {
				t.Errorf("the webhook chat's owner = %q, want %q", c.UserEmail, account)
			}
		}
	}
	if !listed {
		t.Errorf("the webhook chat is not in %s's chat list (%d chats listed)", account, len(convs))
	}
	if len(rows) != 1 || rows[0].Key != account || rows[0].Turns != 2 {
		t.Errorf("usage by user = %+v, want one row for %s with both turns", rows, account)
	}
}
