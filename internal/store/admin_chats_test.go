package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/migrations"
)

func entry(t *testing.T, role, typ string, content any) agent.HistoryEntry {
	t.Helper()
	b, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	return agent.HistoryEntry{Role: role, Type: typ, Content: b}
}

var cliAdmin = AdminActor{Email: "robbie@ops.example", Via: AdminViaCLI}

func TestAdminChats_ListGetAndFilters(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "a@client.example", "b@client.example")
	ctx := context.Background()

	a, err := s.CreateConversation(ctx, "a@client.example", "Opti Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateConversation(ctx, "b@client.example", "Pacing 50% check", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.CreateConversation(ctx, "a@client.example", "Deleted chat", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "a@client.example", gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: a.ID, UserEmail: "a@client.example", Prompt: "sweep", CronExpr: "30 6 * * 1-5"}); err != nil {
		t.Fatal(err)
	}

	all, err := s.AdminListChats(ctx, AdminChatFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("list = %d, %v (deleted chats must not list)", len(all), err)
	}
	byOwner, _ := s.AdminListChats(ctx, AdminChatFilter{OwnerEmail: "A@client.example"})
	if len(byOwner) != 1 || byOwner[0].ID != a.ID || byOwner[0].ActivePatrols != 1 {
		t.Fatalf("by owner = %+v", byOwner)
	}
	// LIKE metacharacters in a search match literally.
	pct, _ := s.AdminListChats(ctx, AdminChatFilter{Search: "50%"})
	if len(pct) != 1 || pct[0].ID != b.ID {
		t.Fatalf("search 50%% = %+v", pct)
	}
	under, _ := s.AdminListChats(ctx, AdminChatFilter{Search: "_"})
	if len(under) != 0 {
		t.Fatalf("search _ matched %d chats", len(under))
	}

	got, err := s.AdminGetChat(ctx, a.ID[:MinChatScheduleIDPrefix])
	if err != nil || got.ID != a.ID || got.OwnerEmail != "a@client.example" || got.ApprovalMode != ConversationApprovalManual {
		t.Fatalf("get by prefix = %+v, %v", got, err)
	}
	if _, err := s.AdminGetChat(ctx, gone.ID); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("deleted chat err = %v", err)
	}
	if _, err := s.AdminGetChat(ctx, "short"); err == nil {
		t.Fatal("a short prefix must be refused")
	}
}

func TestAdminUpdateChat(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "Old title", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	title, model, manual := "New title", "provider/m2", ConversationApprovalManual
	if err := s.SetApprovalMode(ctx, owner, c.ID, ConversationApprovalAuto); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{Title: &title}, " "); !errors.Is(err, ErrAdminReasonRequired) {
		t.Fatalf("no reason err = %v", err)
	}
	after, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{Title: &title, Model: &model, ApprovalMode: &manual}, "client asked")
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != title || after.Model != model || after.ApprovalMode != ConversationApprovalManual {
		t.Fatalf("after = %+v", after)
	}
	// An administrator can turn approvals down, never up.
	for _, up := range []string{ConversationApprovalAuto, ConversationApprovalAutonomous} {
		if _, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{ApprovalMode: &up}, "r"); !errors.Is(err, ErrAdminChatNotAllowed) {
			t.Fatalf("raising approvals to %s err = %v", up, err)
		}
	}
	bad := "has space"
	if _, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{Model: &bad}, "r"); err == nil {
		t.Fatal("a model with a space must be refused")
	}
	_, notices := chatNotices(t, s, c.ID)
	if len(notices) != 1 || notices[0].Kind != NoticeAdminUpdated || !strings.Contains(notices[0].Text, `renamed the chat to "New title"`) || !strings.Contains(notices[0].Text, "Reason: client asked") {
		t.Fatalf("notices = %+v", notices)
	}
	actions, err := s.ListAdminActions(ctx, c.ID, 10)
	if err != nil || len(actions) != 1 || actions[0].Actor != "robbie@ops.example" || actions[0].Via != AdminViaCLI || actions[0].Reason != "client asked" {
		t.Fatalf("actions = %+v, %v", actions, err)
	}

	lock, err := s.CreateConversation(ctx, owner, "Locked", "victoria", "m1", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminUpdateChat(ctx, cliAdmin, lock.ID, AdminChatChange{Model: &model}, "r"); !errors.Is(err, ErrAdminChatNotAllowed) {
		t.Fatalf("lockdown model err = %v", err)
	}
}

func TestAdminRequests_MessageQueuesAsOwnerWithSender(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID, Payload: "hi"}); !errors.Is(err, ErrAdminReasonRequired) {
		t.Fatalf("no reason err = %v", err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID, Payload: " ", Reason: "r"}); err == nil {
		t.Fatal("an empty message must be refused")
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: "explode", ConversationID: c.ID, Reason: "r"}); err == nil {
		t.Fatal("an unknown kind must be refused")
	}

	req, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID[:8], Payload: "Publish the team log now.", Reason: "set up the shared log"})
	if err != nil {
		t.Fatal(err)
	}
	if req.ConversationID != c.ID || req.State != AdminRequestPending {
		t.Fatalf("request = %+v", req)
	}
	pending, _ := s.ListPendingAdminRequests(ctx, 10)
	if len(pending) != 1 {
		t.Fatalf("pending = %d", len(pending))
	}

	row, ok, err := s.QueueAdminMessage(ctx, req.ID)
	if err != nil || !ok {
		t.Fatalf("queue = %v, %v", ok, err)
	}
	if row.Mode != InputModeAdmin || row.UserEmail != owner || row.SenderEmail != "robbie@ops.example" || row.State != InputStateQueued {
		t.Fatalf("row = %+v", row)
	}
	if !strings.HasPrefix(row.Message, "[Message from an administrator: robbie@ops.example]\nPublish the team log now.") || !strings.Contains(row.Message, "not by owner@client.example") {
		t.Fatalf("message = %q", row.Message)
	}
	// Delivered once: a second delivery is a no-op.
	if _, ok, err := s.QueueAdminMessage(ctx, req.ID); err != nil || ok {
		t.Fatalf("second delivery = %v, %v", ok, err)
	}
	got, err := s.GetAdminRequest(ctx, req.ID)
	if err != nil || got.State != AdminRequestDone || got.InputID != row.ID || got.InputState != InputStateQueued {
		t.Fatalf("request after = %+v, %v", got, err)
	}
	// The row round-trips with its sender, and the patrol sweep sees it.
	listed, _ := s.ListQueuedInputs(ctx, "", c.ID)
	if len(listed) != 1 || listed[0].SenderEmail != "robbie@ops.example" {
		t.Fatalf("listed = %+v", listed)
	}
	convs, _ := s.ListQueuedPatrolConversations(ctx)
	if len(convs) != 1 || convs[0] != c.ID {
		t.Fatalf("sweep = %v", convs)
	}
	actions, _ := s.ListAdminActions(ctx, c.ID, 10)
	if len(actions) != 1 || actions[0].Action != "request_message" {
		t.Fatalf("actions = %+v", actions)
	}
	// The request outlives its queue row: a permanently deleted chat takes
	// the row with it, and the request reads back done, naming the row, with
	// no input state. `fleet chats send --wait` reads that as the end.
	if err := s.AdminPurgeChat(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetAdminRequest(ctx, req.ID)
	if err != nil || got.State != AdminRequestDone || got.InputID != row.ID || got.InputState != "" || got.TurnID != "" {
		t.Fatalf("request after the chat was purged = %+v, %v", got, err)
	}
}

// Requests made in the same second (a script running `fleet chats send`
// twice) are carried out in the order they were made: created_at holds whole
// seconds and the id is a random UUID, so neither can order them.
func TestAdminRequests_PendingInCreationOrder(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	inputs := make([]AdminRequestInput, 0, 12)
	for i := range 10 {
		inputs = append(inputs, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID, Payload: fmt.Sprintf("step %d", i), Reason: "r"})
	}
	// Archive, then restore: carried out the other way round, the chat would
	// end up archived.
	for _, p := range []string{"archive", "unarchive"} {
		inputs = append(inputs, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestArchive, ConversationID: c.ID, Payload: p, Reason: "r"})
	}
	made := make([]string, 0, len(inputs))
	for _, in := range inputs {
		r, err := s.CreateAdminRequest(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, r.ID)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat.admin_requests SET created_at = $1`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	// The chat's requests are offered one at a time, each once the one
	// before it has settled, in the order they were made.
	for i, id := range made {
		pending, err := s.ListPendingAdminRequests(ctx, len(made))
		if err != nil || len(pending) != 1 || pending[0].ID != id {
			t.Fatalf("pending with %d settled = %+v, %v; want only %s (creation order %v)", i, pending, err, id, made)
		}
		if ok, err := s.FinishAdminRequest(ctx, id, AdminRequestDone, "done"); err != nil || !ok {
			t.Fatalf("settle %s = %v, %v", id, ok, err)
		}
	}
}

// Requests still pending when a server upgrades to the release that orders
// them by seq keep the order the previous release carried them out in
// (created_at, then id), whatever order their rows sit in on disk, and a
// request made after the upgrade comes after all of them.
func TestAdminRequests_UpgradeKeepsTheOrderOfPendingRequests(t *testing.T) {
	t.Parallel()
	dsn := emptyTestDSN(t)
	ctx := context.Background()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if err := migrations.UpTo(ctx, raw, versionBeforeAdminRequestOrder(t)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := raw.Exec(`INSERT INTO core.users (email, password_hash, created_at, updated_at) VALUES ('owner@client.example', 'x', $1, $1)`, now); err != nil {
		t.Fatal(err)
	}
	const chatID = "0c4a7d2e-5b1f-4e8a-9c3d-2f6b8a1e7d40"
	if _, err := raw.Exec(`INSERT INTO chat.conversations (id, user_email, title, created_at, updated_at) VALUES ($2, 'owner@client.example', 't', $1, $1)`, now, chatID); err != nil {
		t.Fatal(err)
	}
	// An archive, then (in one later second) an unarchive and a message,
	// inserted last to first so the rows' order on disk is the reverse.
	older := []struct{ id, kind, payload string }{
		{"req-c", "archive", "archive"},
		{"req-a", "archive", "unarchive"},
		{"req-b", "message", "after the restore"},
	}
	for i := len(older) - 1; i >= 0; i-- {
		r, at := older[i], now-1
		if i == 0 {
			at = now - 3
		}
		if _, err := raw.Exec(`INSERT INTO chat.admin_requests (id, created_at, updated_at, actor, via, kind, conversation_id, payload, reason)
			VALUES ($1, $2, $2, $3, 'cli', $4, $5, $6, 'r')`, r.id, at, cliAdmin.Email, r.kind, chatID, r.payload); err != nil {
			t.Fatal(err)
		}
	}

	s, err := Open(dsn, testPool()) // runs the migration that adds seq
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	later, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestStop, ConversationID: chatID, Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"req-c", "req-a", "req-b", later.ID} {
		pending, err := s.ListPendingAdminRequests(ctx, 10)
		if err != nil || len(pending) != 1 || pending[0].ID != id {
			t.Fatalf("pending = %+v, %v; want only %s", pending, err, id)
		}
		if ok, err := s.FinishAdminRequest(ctx, id, AdminRequestDone, "done"); err != nil || !ok {
			t.Fatalf("settle %s = %v, %v", id, ok, err)
		}
	}
}

// Two requests for one chat written at the same moment: the second waits for
// the first to commit, so it is never listed (and carried out) while the
// first is still being written, and the two run in order.
func TestAdminRequests_CreatorsOfOneChatTakeTurns(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	// A creator part way through: its row is written, and numbered, but not
	// committed yet.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, adminRequestCreateLockSQL, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat.admin_requests (id, created_at, updated_at, actor, via, kind, conversation_id, payload, reason)
		VALUES ('req-first', $1, $1, $2, 'cli', 'archive', $3, 'archive', 'r')`, time.Now().Unix(), cliAdmin.Email, c.ID); err != nil {
		t.Fatal(err)
	}

	type created struct {
		r   AdminRequest
		err error
	}
	second := make(chan created, 1)
	go func() {
		r, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestArchive, ConversationID: c.ID, Payload: "unarchive", Reason: "r"})
		second <- created{r, err}
	}()
	// Until the second creator has either finished or is waiting for the lock.
	for deadline := time.Now().Add(10 * time.Second); ; {
		var waiting bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting || len(second) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second creator neither finished nor waited for the first")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending, err := s.ListPendingAdminRequests(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending while the first request is still being written = %+v, %v; want none", pending, err)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-second
	if got.err != nil {
		t.Fatal(got.err)
	}
	for _, id := range []string{"req-first", got.r.ID} {
		pending, err := s.ListPendingAdminRequests(ctx, 10)
		if err != nil || len(pending) != 1 || pending[0].ID != id {
			t.Fatalf("pending = %+v, %v; want only %s", pending, err, id)
		}
		if ok, err := s.FinishAdminRequest(ctx, id, AdminRequestDone, "done"); err != nil || !ok {
			t.Fatalf("settle %s = %v, %v", id, ok, err)
		}
	}
}

// versionBeforeAdminRequestOrder is the migration just before the one that
// adds chat.admin_requests.seq, found by name so a renumbering at rebase needs
// no edit.
func versionBeforeAdminRequestOrder(t *testing.T) int {
	t.Helper()
	set, err := migrations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	prev := 0
	for _, m := range set.All() {
		if strings.HasSuffix(m.Name, "_admin_request_order") {
			if prev == 0 {
				t.Fatal("the admin_request_order migration has no predecessor")
			}
			return prev
		}
		prev = m.Version
	}
	t.Fatal("no admin_request_order migration in the embedded set")
	return 0
}

// A chat whose requests wait behind one that is still running (a long
// transfer, or a claim a stopped server left) does not fill the batch: the
// requests other chats can carry out now are listed first.
func TestAdminRequests_WaitingRequestsLeaveTheBatchToOtherChats(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	busy, err := s.CreateConversation(ctx, "owner@client.example", "Busy", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := s.CreateConversation(ctx, "owner@client.example", "Quiet", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	stop := func(conv string) AdminRequest {
		t.Helper()
		r, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestStop, ConversationID: conv, Reason: "r"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	running := stop(busy.ID)
	if ok, err := s.ClaimAdminRequest(ctx, running.ID); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	for range 25 {
		stop(busy.ID)
	}
	ready := stop(quiet.ID)
	pending, err := s.ListPendingAdminRequests(ctx, 20)
	if err != nil || len(pending) != 1 || pending[0].ID != ready.ID {
		ids := make([]string, 0, len(pending))
		for _, r := range pending {
			ids = append(ids, r.ConversationID)
		}
		t.Fatalf("batch = %d requests for chats %v, %v; want only the quiet chat's %s", len(pending), ids, err, ready.ID)
	}
}

// Two server processes (or the browser path and the scheduler sweep) can
// drain the same batch at once. One that finds an earlier request claimed by
// the other must not go on to carry out a later one for the same chat while
// the earlier one is still running.
func TestAdminRequests_NoneOvertakesAnEarlierOneForItsChat(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateConversation(ctx, "owner@client.example", "Other", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(conv, kind, payload string) AdminRequest {
		t.Helper()
		r, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: kind, ConversationID: conv, Payload: payload, Reason: "r"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	archive := mk(c.ID, AdminRequestArchive, "archive")
	unarchive := mk(c.ID, AdminRequestArchive, "unarchive")
	msg := mk(c.ID, AdminRequestMessage, "after the restore")
	elsewhere := mk(other.ID, AdminRequestStop, "")

	// Process A claims the archive and is still carrying it out.
	if ok, err := s.ClaimAdminRequest(ctx, archive.ID); err != nil || !ok {
		t.Fatalf("claim archive = %v, %v", ok, err)
	}
	// Process B loses that claim and moves on down the batch: nothing later
	// for this chat may start, and nothing is settled by trying.
	if ok, err := s.ClaimAdminRequest(ctx, unarchive.ID); err != nil || ok {
		t.Fatalf("claim unarchive while the archive runs = %v, %v; want it to wait", ok, err)
	}
	if _, ok, err := s.QueueAdminMessage(ctx, msg.ID); err != nil || ok {
		t.Fatalf("queue message while the archive runs = %v, %v; want it to wait", ok, err)
	}
	for _, id := range []string{unarchive.ID, msg.ID} {
		if r, err := s.GetAdminRequest(ctx, id); err != nil || r.State != AdminRequestPending {
			t.Fatalf("request %s = %+v, %v; want it still pending", id, r, err)
		}
	}
	// Another chat's request does not wait.
	if ok, err := s.ClaimAdminRequest(ctx, elsewhere.ID); err != nil || !ok {
		t.Fatalf("claim on another chat = %v, %v", ok, err)
	}

	// Once the archive settles, the unarchive is next; the message still
	// waits for it, and a failed request releases the queue like a done one.
	if ok, err := s.FinishAdminRequest(ctx, archive.ID, AdminRequestDone, "archived the chat"); err != nil || !ok {
		t.Fatalf("finish archive = %v, %v", ok, err)
	}
	if ok, err := s.ClaimAdminRequest(ctx, unarchive.ID); err != nil || !ok {
		t.Fatalf("claim unarchive after the archive = %v, %v", ok, err)
	}
	if _, ok, err := s.QueueAdminMessage(ctx, msg.ID); err != nil || ok {
		t.Fatalf("queue message while the unarchive runs = %v, %v; want it to wait", ok, err)
	}
	if ok, err := s.FinishAdminRequest(ctx, unarchive.ID, AdminRequestFailed, "archive failed"); err != nil || !ok {
		t.Fatalf("finish unarchive = %v, %v", ok, err)
	}
	if row, ok, err := s.QueueAdminMessage(ctx, msg.ID); err != nil || !ok || row.ID == "" {
		t.Fatalf("queue message after both = %+v, %v, %v", row, ok, err)
	}
}

func TestAdminRequests_ArchivedChatAndSettling(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "Workbench", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	// An archived chat takes no admin message, and one archived after the
	// request was made fails at delivery.
	late, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID, Payload: "x", Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetArchived(ctx, owner, c.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestMessage, ConversationID: c.ID, Payload: "x", Reason: "r"}); !errors.Is(err, ErrAdminChatNotAllowed) {
		t.Fatalf("archived err = %v", err)
	}
	if _, ok, err := s.QueueAdminMessage(ctx, late.ID); err != nil || !ok {
		t.Fatalf("late delivery = %v, %v", ok, err)
	}
	if lr, _ := s.GetAdminRequest(ctx, late.ID); lr.State != AdminRequestFailed || lr.InputID != "" {
		t.Fatalf("late request = %+v", lr)
	}

	// Stop and transfer are settled by the server with FinishAdminRequest.
	stop, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestStop, ConversationID: c.ID, Reason: "runaway"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.FinishAdminRequest(ctx, stop.ID, AdminRequestDone, "stopped"); err != nil || !ok {
		t.Fatalf("finish = %v, %v", ok, err)
	}
	if ok, _ := s.FinishAdminRequest(ctx, stop.ID, AdminRequestFailed, "again"); ok {
		t.Fatal("a settled request settled twice")
	}
}

func TestAdminChatTranscriptAndNotice(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "T", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendHistory(ctx, c.ID, []agent.HistoryEntry{
		entry(t, "user", "text", agent.TextContent{Text: "what did we do on Acme?"}),
		entry(t, "assistant", "reasoning", map[string]string{"text": "thinking"}),
		entry(t, "assistant", "tool_call", agent.ToolCallContent{ID: "1", Name: "run_python", Input: `{"code":"1"}`}),
		entry(t, "tool", "tool_result", agent.ToolResultContent{ID: "1", Name: "run_python", Text: "ok"}),
		entry(t, "assistant", "text", agent.TextContent{Text: strings.Repeat("x", 50)}),
		entry(t, "user", "text", agent.TextContent{Text: "[Message from an administrator: r@x]\nhello", Kind: agent.InputKindAdminMessage, AdminEmail: "r@x"}),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AdminAppendNotice(ctx, cliAdmin, c.ID, "Heads up: the patrol changed."); err != nil {
		t.Fatal(err)
	}
	plain, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{MaxTextRunes: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) != 4 {
		t.Fatalf("plain transcript = %+v", plain)
	}
	if plain[1].Role != "assistant" || !plain[1].Truncated || plain[2].Kind != agent.InputKindAdminMessage || plain[2].Sender != "r@x" || plain[3].Type != agent.EntryTypeNotice {
		t.Fatalf("plain = %+v", plain)
	}
	tools, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{IncludeTools: true})
	if len(tools) != 6 || tools[1].Tool != "run_python" || tools[2].Text != "ok" {
		t.Fatalf("with tools = %+v", tools)
	}
	tail, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{Tail: 2})
	if len(tail) != 2 || tail[1].Type != agent.EntryTypeNotice {
		t.Fatalf("tail = %+v", tail)
	}
	if actions, _ := s.ListAdminActions(ctx, "", 10); len(actions) != 1 || actions[0].Action != "notice" {
		t.Fatalf("actions = %+v", actions)
	}
}

// Two admin messages sent to one chat in the same second run one after the
// other. Reading by TurnID returns each turn's own entries, so the first
// message's reply is found even after the second turn has finished.
func TestAdminChatTranscript_OneTurn(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "T", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendHistory(ctx, c.ID, []agent.HistoryEntry{
		entry(t, "user", "text", agent.TextContent{Text: "hi"}),
		entry(t, "assistant", "text", agent.TextContent{Text: "hello"}),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	runTurn := func(turnID, admin, reply string) {
		t.Helper()
		if err := s.CreateTurn(ctx, turnID, c.ID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitUserMessage(ctx, c.ID, turnID, entry(t, "user", "text", agent.TextContent{
			Text: "[Message from an administrator: " + admin + "]\ngo", Kind: agent.InputKindAdminMessage, AdminEmail: admin,
		})); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitTurnHistory(ctx, c.ID, turnID, []agent.HistoryEntry{
			entry(t, "assistant", "tool_call", agent.ToolCallContent{ID: turnID, Name: "run_python", Input: `{"code":"1"}`}),
			entry(t, "tool", "tool_result", agent.ToolResultContent{ID: turnID, Name: "run_python", Text: "ok"}),
			entry(t, "assistant", "text", agent.TextContent{Text: reply}),
		}); err != nil {
			t.Fatal(err)
		}
	}
	runTurn("turn-a", "robbie@ops", "Published 23 rows.")
	runTurn("turn-b", "dana@ops", "Deleted the draft.")

	for _, tc := range []struct{ turn, admin, reply string }{
		{"turn-a", "robbie@ops", "Published 23 rows."},
		{"turn-b", "dana@ops", "Deleted the draft."},
	} {
		got, err := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{TurnID: tc.turn})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Kind != agent.InputKindAdminMessage || got[0].Sender != tc.admin ||
			got[1].Role != "assistant" || got[1].Text != tc.reply {
			t.Fatalf("%s transcript = %+v", tc.turn, got)
		}
		withTools, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{TurnID: tc.turn, IncludeTools: true})
		if len(withTools) != 4 {
			t.Fatalf("%s transcript with tools = %+v", tc.turn, withTools)
		}
	}
	if none, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{TurnID: "no-such-turn"}); len(none) != 0 {
		t.Fatalf("an unknown turn returned %+v", none)
	}
	if all, _ := s.AdminChatTranscript(ctx, c.ID, AdminTranscriptOptions{}); len(all) != 6 {
		t.Fatalf("without TurnID the whole chat is read: %+v", all)
	}
}

func TestAdminSetChatScheduleStatus(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: c.ID, UserEmail: owner, Title: "Sweep", Prompt: "p", CronExpr: "30 6 * * 1-5"})
	if err != nil {
		t.Fatal(err)
	}
	paused, err := s.AdminSetChatScheduleStatus(ctx, cliAdmin, sc.ID, ChatScheduleStatusPaused, "holiday")
	if err != nil || paused.Status != ChatScheduleStatusPaused {
		t.Fatalf("pause = %+v, %v", paused, err)
	}
	resumed, err := s.AdminSetChatScheduleStatus(ctx, cliAdmin, sc.ID[:8], ChatScheduleStatusActive, "back")
	if err != nil || resumed.Status != ChatScheduleStatusActive {
		t.Fatalf("resume = %+v, %v", resumed, err)
	}
	if _, err := s.AdminSetChatScheduleStatus(ctx, cliAdmin, sc.ID, "cancelled", "x"); err == nil {
		t.Fatal("only active/paused may be set")
	}
	actions, _ := s.ListAdminActions(ctx, c.ID, 10)
	if len(actions) != 2 || actions[0].Action != "patrol_resume" || actions[1].Action != "patrol_pause" || actions[1].ScheduleID != sc.ID {
		t.Fatalf("actions = %+v", actions)
	}
	if _, notices := chatNotices(t, s, c.ID); len(notices) != 2 || !strings.Contains(notices[0].Text, `paused the patrol "Sweep"`) {
		t.Fatalf("notices = %+v", notices)
	}

	// The operator prompt edit records its actor too.
	cur, _ := s.AdminGetChatSchedule(ctx, sc.ID)
	if _, _, err := s.AdminSetChatSchedulePrompt(ctx, AdminChatSchedulePromptEdit{ID: sc.ID, ExpectSHA256: cur.PromptSHA256, Prompt: "p2", Actor: &cliAdmin, Reason: "log moved"}); err != nil {
		t.Fatal(err)
	}
	actions, _ = s.ListAdminActions(ctx, c.ID, 1)
	if len(actions) != 1 || actions[0].Action != "patrol_prompt" || actions[0].Reason != "log moved" || !strings.Contains(actions[0].Detail, "->") {
		t.Fatalf("prompt action = %+v", actions)
	}
}

// One bad field changes nothing; an owner-locked title can still be renamed,
// and the administrator's title is locked against the auto-titler.
func TestAdminUpdateChat_ValidatesFirstAndRenamesLockedTitles(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "Auto title", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RenameTitle(ctx, owner, c.ID, "Owner's title"); err != nil {
		t.Fatal(err)
	}
	title, bad := "Admin title", "has space"
	if _, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{Title: &title, Model: &bad}, "r"); err == nil {
		t.Fatal("a bad model must refuse the whole change")
	}
	if got, _ := s.AdminGetChat(ctx, c.ID); got.Title != "Owner's title" {
		t.Fatalf("title changed by a refused request: %q", got.Title)
	}
	if acts, _ := s.ListAdminActions(ctx, c.ID, 10); len(acts) != 0 {
		t.Fatalf("a refused request was recorded: %+v", acts)
	}
	got, err := s.AdminUpdateChat(ctx, cliAdmin, c.ID, AdminChatChange{Title: &title}, "tidy")
	if err != nil || got.Title != title {
		t.Fatalf("rename of a locked title = %+v, %v", got, err)
	}
	if err := s.UpdateTitle(ctx, owner, c.ID, "auto-titler"); !errors.Is(err, ErrTitleLocked) {
		t.Fatalf("auto-titler after an admin rename err = %v, want ErrTitleLocked", err)
	}
}

// A stop, transfer or archive is claimed before it is carried out, so two
// executors never both act; a claim left running is settled as interrupted.
func TestAdminRequests_ClaimAndStale(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestArchive, ConversationID: c.ID, Payload: "delete", Reason: "r"}); err == nil {
		t.Fatal("an archive payload other than archive/unarchive must be refused")
	}
	req, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestTransfer, ConversationID: c.ID, Payload: "New@Client.example", Reason: "r"})
	if err != nil || req.Payload != "new@client.example" {
		t.Fatalf("transfer request = %+v, %v", req, err)
	}
	if ok, err := s.ClaimAdminRequest(ctx, req.ID); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if ok, _ := s.ClaimAdminRequest(ctx, req.ID); ok {
		t.Fatal("a request was claimed twice")
	}
	if pending, _ := s.ListPendingAdminRequests(ctx, 10); len(pending) != 0 {
		t.Fatalf("a claimed request is still pending: %+v", pending)
	}
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), time.Hour, nil); err != nil || n != 0 {
		t.Fatalf("fresh claim settled as stale: %d, %v", n, err)
	}
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), -time.Second, nil); err != nil || n != 1 {
		t.Fatalf("stale sweep = %d, %v", n, err)
	}
	// A request nobody picks up expires instead of acting hours later.
	late, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestStop, ConversationID: c.ID, Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat.admin_requests SET created_at = created_at - 3600 WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), time.Hour, nil); err != nil || n != 1 {
		t.Fatalf("expiry sweep = %d, %v", n, err)
	}
	if got, _ := s.GetAdminRequest(ctx, late.ID); got.State != AdminRequestFailed || !strings.Contains(got.Result, "expired") {
		t.Fatalf("expired request = %+v", got)
	}
	if got, _ := s.GetAdminRequest(ctx, req.ID); got.State != AdminRequestFailed || !strings.Contains(got.Result, "interrupted") {
		t.Fatalf("stale request = %+v", got)
	}
}

// A running request is settled as interrupted by its lease, not its age: one
// whose server keeps renewing the lease stays running however long it runs,
// one the sweeping process is carrying out itself stays running whatever its
// lease, and one whose server stopped renewing is settled once the lease
// lapses. A renewal never brings a settled request back.
func TestAdminRequests_Lease(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, "owner@client.example", "W", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	req, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestTransfer, ConversationID: c.ID, Payload: "new@client.example", Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if held, err := s.RenewAdminRequestLease(ctx, req.ID); err != nil || held {
		t.Fatalf("renewing a request nobody claimed = %v, %v; want no lease", held, err)
	}
	if ok, err := s.ClaimAdminRequest(ctx, req.ID); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	// age moves the request's times back, as d passing would: its lease
	// (updated_at) and its creation alike, so neither alone decides.
	age := func(d time.Duration) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `UPDATE chat.admin_requests SET updated_at = updated_at - $2, created_at = created_at - $2 WHERE id = $1`, req.ID, int64(d.Seconds())); err != nil {
			t.Fatal(err)
		}
	}
	const lease = 5 * time.Minute

	// Two hours in, its server renews the lease: it is not settled.
	age(2 * time.Hour)
	if held, err := s.RenewAdminRequestLease(ctx, req.ID); err != nil || !held {
		t.Fatalf("renew = %v, %v", held, err)
	}
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), lease, nil); err != nil || n != 0 {
		t.Fatalf("sweep over a request whose lease was just renewed = %d, %v; want nothing settled", n, err)
	}
	if got, _ := s.GetAdminRequest(ctx, req.ID); got.State != AdminRequestRunning {
		t.Fatalf("request with a live lease = %+v", got)
	}

	// Its lease lapses: the process carrying it out still leaves it alone,
	// while any other process's sweep settles it.
	age(lease + time.Minute)
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), lease, []string{"another-request", req.ID}); err != nil || n != 0 {
		t.Fatalf("sweep by the process carrying the request out = %d, %v; want nothing settled", n, err)
	}
	if got, _ := s.GetAdminRequest(ctx, req.ID); got.State != AdminRequestRunning {
		t.Fatalf("request its sweeping process holds = %+v", got)
	}
	if n, err := s.FailStaleAdminRequests(ctx, time.Now(), lease, []string{"another-request"}); err != nil || n != 1 {
		t.Fatalf("sweep over a lapsed lease = %d, %v; want it settled", n, err)
	}
	settled, _ := s.GetAdminRequest(ctx, req.ID)
	if settled.State != AdminRequestFailed || !strings.Contains(settled.Result, "interrupted") {
		t.Fatalf("request whose lease lapsed = %+v", settled)
	}
	// Moved back first, so a renewal that wrote anything would show.
	age(time.Hour)
	settled, _ = s.GetAdminRequest(ctx, req.ID)
	if held, err := s.RenewAdminRequestLease(ctx, req.ID); err != nil || held {
		t.Fatalf("renewing a settled request = %v, %v; want no lease", held, err)
	}
	if got, _ := s.GetAdminRequest(ctx, req.ID); got.State != settled.State || got.UpdatedAt != settled.UpdatedAt {
		t.Fatalf("a renewal changed a settled request: %+v, was %+v", got, settled)
	}
}

func TestAdminRecycleBin(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedAccount(t, s, "owner@client.example")
	ctx := context.Background()
	owner := "owner@client.example"
	c, err := s.CreateConversation(ctx, owner, "Kartik's fork", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: c.ID, UserEmail: owner, Prompt: "p", CronExpr: "0 9 * * *"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestRestore, ConversationID: c.ID, Reason: "r"}); !errors.Is(err, ErrAdminChatNotAllowed) {
		t.Fatalf("restore of a live chat err = %v", err)
	}
	if err := s.SetPinned(ctx, owner, c.ID, true); err != nil {
		t.Fatal(err)
	}
	paused, err := s.AdminMoveChatToBin(ctx, c.ID, "moved to the bin")
	if err != nil || paused != 1 {
		t.Fatalf("to bin = %d, %v", paused, err)
	}
	// The owner cannot hard-delete a binned chat out from under a restore.
	if err := s.Delete(ctx, owner, c.ID); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("owner delete of a binned chat err = %v", err)
	}
	if _, err := s.AdminGetChat(ctx, c.ID); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("a binned chat is still live: %v", err)
	}
	binned, err := s.AdminGetChatAny(ctx, c.ID[:8])
	if err != nil || binned.DeletedAt == nil || binned.PurgesAt == nil || *binned.PurgesAt-*binned.DeletedAt != int64(AdminRecycleBinDays*24*3600) {
		t.Fatalf("binned = %+v, %v", binned, err)
	}
	if live, _ := s.AdminListChats(ctx, AdminChatFilter{}); len(live) != 0 {
		t.Fatalf("live list shows the binned chat: %+v", live)
	}
	if bin, _ := s.AdminListChats(ctx, AdminChatFilter{Deleted: true}); len(bin) != 1 || bin[0].ID != c.ID {
		t.Fatalf("bin = %+v", bin)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestDelete, ConversationID: c.ID, Reason: "r"}); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("delete of a binned chat err = %v", err)
	}
	if _, err := s.CreateAdminRequest(ctx, AdminRequestInput{Actor: cliAdmin, Kind: AdminRequestRestore, ConversationID: c.ID, Reason: "r"}); err != nil {
		t.Fatalf("restore request: %v", err)
	}
	if err := s.AdminRestoreChat(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	back, err := s.AdminGetChat(ctx, c.ID)
	if err != nil || back.ActivePatrols != 0 {
		t.Fatalf("restored = %+v, %v (patrols stay paused)", back, err)
	}
	// Restored whole: still pinned, its patrol paused (not cancelled) and resumable.
	if conv, _ := s.Get(ctx, owner, c.ID); conv == nil || !conv.Pinned {
		t.Fatalf("restore lost the pin: %+v", conv)
	}
	scheds, _ := s.ListChatSchedules(ctx, owner, c.ID, false)
	active := ChatScheduleStatusActive
	if len(scheds) != 1 || scheds[0].Status != ChatScheduleStatusPaused {
		t.Fatalf("schedules after restore = %+v", scheds)
	}
	if _, err := s.UpdateChatSchedule(ctx, owner, c.ID, scheds[0].ID, ChatSchedulePatch{Status: &active}); err != nil {
		t.Fatalf("resume after restore: %v", err)
	}
	if err := s.AdminRestoreChat(ctx, c.ID); !errors.Is(err, ErrAdminChatNotAllowed) {
		t.Fatalf("second restore err = %v", err)
	}
	if err := s.AdminAppendNotice(ctx, cliAdmin, c.ID, "kept for the record"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdminPurgeChat(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminGetChatAny(ctx, c.ID); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("purged chat still found: %v", err)
	}
	if acts, _ := s.ListAdminActions(ctx, c.ID, 10); len(acts) == 0 {
		t.Fatal("the record of admin actions must outlive a purged chat")
	}
}

// A chat's record of admin changes is found by the chat's id or prefix
// whether the chat is live, in the recycle bin or purged (ADR-0116: the
// record outlives the chat).
func TestResolveAdminActionsChatID(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	owner := "owner@client.example"
	seedAccount(t, s, owner)
	ctx := context.Background()
	live, err := s.CreateConversation(ctx, owner, "live", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	binned, err := s.CreateConversation(ctx, owner, "binned", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	purged, err := s.CreateConversation(ctx, owner, "purged", "victoria", "m1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AdminAppendNotice(ctx, cliAdmin, purged.ID, "kept for the record"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminMoveChatToBin(ctx, binned.ID, "moved to the bin"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdminPurgeChat(ctx, purged.ID); err != nil {
		t.Fatal(err)
	}
	// The live chat has no record yet; it still resolves by its own row.
	for _, c := range []*Conversation{live, binned, purged} {
		for _, p := range []string{c.ID, c.ID[:MinChatScheduleIDPrefix]} {
			if id, err := s.ResolveAdminActionsChatID(ctx, p); err != nil || id != c.ID {
				t.Fatalf("%s chat by %q = %q, %v", c.Title, p, id, err)
			}
		}
	}
	if _, err := s.ResolveAdminActionsChatID(ctx, "00000000-no-such-chat"); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("unknown chat err = %v", err)
	}
	if _, err := s.ResolveAdminActionsChatID(ctx, "short"); err == nil {
		t.Fatal("a short prefix must be refused")
	}
}
