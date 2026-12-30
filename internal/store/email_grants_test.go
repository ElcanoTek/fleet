package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/emailgrant"
)

const (
	grantOwner = "alice@example.com"
	grantTool  = "mcp_ses_outbound_send_email"
)

var grantSeat = ApprovalSeat{Server: "ses_outbound"}

func grantStore(t *testing.T) (*Store, string) {
	t.Helper()
	s := newTestStore(t)
	seedAccount(t, s, grantOwner)
	conv, err := s.CreateConversation(context.Background(), grantOwner, "Client updates", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	return s, conv.ID
}

// allow approves an email card in convID and allows entries with it.
func allow(t *testing.T, s *Store, convID string, private bool, entries ...emailgrant.Entry) {
	t.Helper()
	a, err := s.CreateApproval(context.Background(), convID, grantOwner, grantTool, "call", `{}`, 0, grantSeat)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := s.ClaimApprovalWithEmailGrant(context.Background(), grantOwner, a.ID, ApprovalExecutingSentinel, "", nil,
		EmailGrantChoice{Entries: entries, Private: private})
	if err != nil || !ok {
		t.Fatalf("ClaimApprovalWithEmailGrant = %v, %v", ok, err)
	}
}

func ann() emailgrant.Entry {
	return emailgrant.Entry{Kind: emailgrant.KindAddress, Value: "ann@client.example"}
}

func grantSend(convID string, to ...string) EmailGrantSend {
	return EmailGrantSend{
		ConversationID: convID, UserEmail: grantOwner, ToolName: grantTool, ToolCallID: "call", ArgsJSON: `{}`,
		Seat: grantSeat, Email: emailgrant.Email{Recipients: to}, ResultText: NotifyRecordRunningPrefix + ": allowed.",
	}
}

func sends(t *testing.T, s *Store, in EmailGrantSend) bool {
	t.Helper()
	a, held, err := s.ClaimEmailGrantSend(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if a == nil && held != "" {
		t.Fatalf("held = %q", held)
	}
	return a != nil
}

func grantValues(t *testing.T, s *Store, user string) []string {
	t.Helper()
	list, err := s.ListEmailGrants(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(list))
	for _, g := range list {
		out = append(out, g.Value)
	}
	return out
}

// The approval and the grant are one write, and the receipt of a later email
// is a running record that names the grant.
func TestEmailGrantLetsTheNextEmailGo(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	ctx := context.Background()
	if sends(t, s, grantSend(convID, "ann@client.example")) {
		t.Fatal("an email went before anyone allowed it")
	}
	allow(t, s, convID, false, ann())
	allow(t, s, convID, false, ann()) // chosen again: still one grant
	a, _, err := s.ClaimEmailGrantSend(ctx, grantSend(convID, "ann@client.example"))
	if err != nil || a == nil {
		t.Fatalf("ClaimEmailGrantSend = %v, %v", a, err)
	}
	got, err := s.GetApproval(ctx, grantOwner, a.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	used := ParseUsedEmailGrants(got.EmailGrantJSON)
	list, _ := s.ListEmailGrants(ctx, grantOwner)
	if got.Status != "approved" || !strings.HasPrefix(got.ResultText, NotifyRecordRunningPrefix) || got.MCPServer != "ses_outbound" ||
		len(used) != 1 || used[0].Entry != ann() || len(list) != 1 || list[0].ID != used[0].ID || list[0].ConversationTitle != "Client updates" {
		t.Fatalf("receipt = %+v, grants %+v", got, list)
	}
	if _, ok, err := s.SetApprovalRecordRan(ctx, grantOwner, a.ID); err != nil || !ok {
		t.Fatalf("the receipt does not settle as a record: %v, %v", ok, err)
	}
	if sends(t, s, grantSend(convID, "ann@client.example", "bob@client.example")) {
		t.Error("a second recipient went along")
	}
}

// A grant covers one tool on one account, at the privacy it was given for.
func TestEmailGrantCoversOneToolAccountAndPrivacy(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	allow(t, s, convID, false, ann())
	for name, change := range map[string]func(*EmailGrantSend){
		"another tool":         func(in *EmailGrantSend) { in.ToolName = "mcp_ses_outbound_send_template_email" },
		"another server":       func(in *EmailGrantSend) { in.Seat.Server = "other" },
		"another account":      func(in *EmailGrantSend) { in.Seat.Account = "seat-b" },
		"no server":            func(in *EmailGrantSend) { in.Seat = ApprovalSeat{} },
		"a private email":      func(in *EmailGrantSend) { in.Email.Private = true },
		"another conversation": func(in *EmailGrantSend) { in.ConversationID = "nope" },
		"another person":       func(in *EmailGrantSend) { in.UserEmail = "bob@example.com" },
	} {
		in := grantSend(convID, "ann@client.example")
		change(&in)
		if sends(t, s, in) {
			t.Errorf("%s: sent without a card", name)
		}
	}
	allow(t, s, convID, true, ann()) // the latest Private choice counts
	in := grantSend(convID, "ann@client.example")
	if sends(t, s, in) {
		t.Error("an email the assistant did not mark private went on a private grant")
	}
	if in.Email.Private = true; !sends(t, s, in) {
		t.Error("a private email was refused on a private grant")
	}
}

// Removing a grant counts from the next email, and only its owner can.
func TestRemoveEmailGrant(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	ctx := context.Background()
	allow(t, s, convID, false, ann())
	list, _ := s.ListEmailGrants(ctx, grantOwner)
	if g, err := s.RemoveEmailGrant(ctx, "bob@example.com", list[0].ID); err != nil || g != nil {
		t.Fatalf("someone else removed it: %v, %v", g, err)
	}
	if !sends(t, s, grantSend(convID, "ann@client.example")) {
		t.Fatal("the grant does not work")
	}
	if g, err := s.RemoveEmailGrant(ctx, grantOwner, list[0].ID); err != nil || g == nil || g.ConversationID != convID {
		t.Fatalf("RemoveEmailGrant = %v, %v", g, err)
	}
	if g, err := s.RemoveEmailGrant(ctx, grantOwner, list[0].ID); err != nil || g != nil {
		t.Fatalf("second removal = %v, %v", g, err)
	}
	if sends(t, s, grantSend(convID, "ann@client.example")) {
		t.Fatal("an email went on a removed grant")
	}
}

// Twenty in any 24 hours for the chat, exactly, whoever races for the last.
func TestEmailGrantDailyLimit(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	ctx := context.Background()
	allow(t, s, convID, false, ann())
	for range EmailGrantDailyLimit - 1 {
		if !sends(t, s, grantSend(convID, "ann@client.example")) {
			t.Fatal("held before the limit")
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	went, heldBack := 0, 0
	for range 4 {
		wg.Go(func() {
			a, held, err := s.ClaimEmailGrantSend(ctx, grantSend(convID, "ann@client.example"))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				t.Error(err)
			case a != nil:
				went++
			case held == EmailGrantHeldLimit:
				heldBack++
			}
		})
	}
	wg.Wait()
	if went != 1 || heldBack != 3 {
		t.Fatalf("at the limit %d went and %d were held, want 1 and 3", went, heldBack)
	}
	// One that was refused before it ran did not go, and makes room.
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM chat.approvals WHERE email_grant_json IS NOT NULL LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetApprovalRecordRefused(ctx, grantOwner, id, "the turn ended"); err != nil || !ok {
		t.Fatalf("refuse: %v, %v", ok, err)
	}
	if !sends(t, s, grantSend(convID, "ann@client.example")) {
		t.Fatal("still held after one was refused")
	}
	if a, held, err := s.ClaimEmailGrantSend(ctx, grantSend(convID, "ann@client.example")); a != nil || held != EmailGrantHeldLimit || err != nil {
		t.Fatalf("a refused email made room for more than one: %v, %q, %v", a, held, err)
	}
	// An email the grants do not cover is not told about the limit.
	if a, held, err := s.ClaimEmailGrantSend(ctx, grantSend(convID, "bob@client.example")); a != nil || held != "" || err != nil {
		t.Fatalf("uncovered = %v, %q, %v", a, held, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat.approvals SET created_at = $1
		WHERE id = (SELECT id FROM chat.approvals WHERE email_grant_json IS NOT NULL LIMIT 1)`,
		time.Now().Add(-emailGrantWindow-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if !sends(t, s, grantSend(convID, "ann@client.example")) {
		t.Fatal("still held after one left the 24 hours")
	}
}

// Only the chat's owner can allow an email, and a refused choice leaves the
// card pending.
func TestEmailGrantOnlyTheOwnerChooses(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	ctx := context.Background()
	const mate = "mate@example.com"
	seedAccount(t, s, mate)
	if _, err := s.SetConversationMultiplayer(ctx, grantOwner, convID, true, []string{mate}, nil); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateApproval(ctx, convID, mate, grantTool, "call", `{}`, 0, grantSeat)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := s.ClaimApprovalWithEmailGrant(ctx, mate, a.ID, ApprovalExecutingSentinel, "", nil, EmailGrantChoice{Entries: []emailgrant.Entry{ann()}})
	if ok || !errors.Is(err, ErrEmailGrantNotAllowed) {
		t.Fatalf("a participant's choice = %v, %v", ok, err)
	}
	if got, _ := s.GetApproval(ctx, mate, a.ID); got.Status != "pending" {
		t.Fatalf("the refused card is %s", got.Status)
	}
	allow(t, s, convID, false, ann())
	in := grantSend(convID, "ann@client.example")
	in.UserEmail = mate
	if sends(t, s, in) {
		t.Fatal("a participant's email went on the owner's grant")
	}
	if got := grantValues(t, s, mate); len(got) != 0 {
		t.Fatalf("a participant sees %v", got)
	}
}

func rewritePatrol(ctx context.Context, s *Store, convID string) error {
	return editPatrol(ctx, s, convID, AdminChatSchedulePromptEdit{Prompt: "new"})
}

func renamePatrol(ctx context.Context, s *Store, convID string) error {
	title := "Email everyone"
	return editPatrol(ctx, s, convID, AdminChatSchedulePromptEdit{Prompt: "old", Title: &title})
}

func editPatrol(ctx context.Context, s *Store, convID string, edit AdminChatSchedulePromptEdit) error {
	sc, err := s.CreateChatSchedule(ctx, ChatScheduleInput{ConversationID: convID, UserEmail: grantOwner, Title: "t",
		Prompt: "old", CronExpr: "0 9 * * *", Timezone: "UTC"})
	if err != nil {
		return err
	}
	edit.ID, edit.ExpectSHA256 = sc.ID, PromptSHA256("old")
	_, _, err = s.AdminSetChatSchedulePrompt(ctx, edit)
	return err
}

// A grant ends with the owner, the account and the chat, and a branch starts
// without any.
func TestEmailGrantEnds(t *testing.T) {
	t.Parallel()
	access := func(allowed bool, version int64) ExternalAccessState {
		return ExternalAccessState{Issuer: "https://auth.example.com", Subject: "alice", Email: grantOwner, Version: version,
			Allowed: allowed, EventID: fmt.Sprint(version), ChatRole: RoleMember, OpsRole: "none", IssuedAt: version}
	}
	apply := func(ctx context.Context, s *Store, allowed bool, version int64) error {
		_, _, err := s.ApplyExternalAccess(ctx, access(allowed, version))
		return err
	}
	for name, end := range map[string]func(ctx context.Context, s *Store, convID string) error{
		"moved to the bin": func(ctx context.Context, s *Store, convID string) error {
			_, err := s.AdminMoveChatToBin(ctx, convID, "")
			return err
		},
		"restored from the bin": func(ctx context.Context, s *Store, convID string) error {
			if _, err := s.AdminMoveChatToBin(ctx, convID, ""); err != nil {
				return err
			}
			return s.AdminRestoreChat(ctx, convID)
		},
		"changed owner and back": func(ctx context.Context, s *Store, convID string) error {
			if _, err := s.CreateUser(ctx, "bob@example.com", "correct horse battery staple"); err != nil {
				return err
			}
			if _, err := s.TransferConversation(ctx, grantOwner, convID, "bob@example.com"); err != nil {
				return err
			}
			_, err := s.TransferConversation(ctx, "bob@example.com", convID, grantOwner)
			return err
		},
		"account disabled": func(ctx context.Context, s *Store, _ string) error { return apply(ctx, s, false, 1) },
		"account disabled and enabled": func(ctx context.Context, s *Store, _ string) error {
			return errors.Join(apply(ctx, s, false, 1), apply(ctx, s, true, 2))
		},
		"account disabled by hand": func(ctx context.Context, s *Store, _ string) error {
			_, err := s.db.ExecContext(ctx, `UPDATE core.users SET enabled = FALSE WHERE email = $1`, grantOwner)
			return err
		},
		"an administrator rewrote a patrol": rewritePatrol,
		"an administrator renamed a patrol": renamePatrol,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, convID := grantStore(t)
			allow(t, s, convID, false, ann())
			if err := end(context.Background(), s, convID); err != nil {
				t.Fatal(err)
			}
			if sends(t, s, grantSend(convID, "ann@client.example")) {
				t.Error("an email still goes without a card")
			}
			if got := grantValues(t, s, grantOwner); name != "account disabled by hand" && len(got) != 0 {
				t.Errorf("still listed: %v", got)
			}
		})
	}
	// The owner did not ask for those last two, so the chat tells them, once,
	// and only when there was something to end. Saving a patrol unchanged is no
	// edit.
	saveUnchanged := func(ctx context.Context, s *Store, convID string) error {
		return editPatrol(ctx, s, convID, AdminChatSchedulePromptEdit{Prompt: "old"})
	}
	for _, c := range []struct {
		edit func(ctx context.Context, s *Store, convID string) error
		had  bool
		want int
	}{{rewritePatrol, true, 1}, {renamePatrol, true, 1}, {rewritePatrol, false, 0}, {renamePatrol, false, 0}, {saveUnchanged, true, 0}} {
		s, convID := grantStore(t)
		if c.had {
			allow(t, s, convID, false, ann())
		}
		if err := c.edit(context.Background(), s, convID); err != nil {
			t.Fatal(err)
		}
		history, err := s.LoadHistory(context.Background(), convID)
		if err != nil {
			t.Fatal(err)
		}
		notices := 0
		for _, e := range history {
			if e.Type == agent.EntryTypeNotice && strings.Contains(string(e.Content), NoticeEmailGrantsEnded) {
				notices++
			}
		}
		if notices != c.want {
			t.Errorf("%+v: %d notices, want %d", c, notices, c.want)
		}
		if left := grantValues(t, s, grantOwner); (len(left) > 0) != (c.had && c.want == 0) {
			t.Errorf("%+v: grants left %v", c, left)
		}
	}
	s, convID := grantStore(t)
	ctx := context.Background()
	allow(t, s, convID, false, ann())
	if _, err := s.AppendHistory(ctx, convID, []agent.HistoryEntry{{Role: "user", Type: "text", Content: json.RawMessage(`{"text":"q"}`)}}); err != nil {
		t.Fatal(err)
	}
	branch, err := s.BranchConversation(ctx, grantOwner, convID, messageIDs(t, s, convID)[0], "copy")
	if err != nil {
		t.Fatal(err)
	}
	if sends(t, s, grantSend(branch.ID, "ann@client.example")) {
		t.Error("a branch inherited the grant")
	}
	if got := grantValues(t, s, grantOwner); !slices.Equal(got, []string{"ann@client.example"}) {
		t.Errorf("after branching the grants are %v", got)
	}
}

// A resume may use the grants only when every card it carries on was staged
// by a turn that could.
func TestResumeCarriesWhetherGrantsApply(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cards []bool
		admin bool
		want  bool
	}{
		"the owner's own turn":     {cards: []bool{true, true}, want: true},
		"one from another turn":    {cards: []bool{true, false}},
		"an administrator's among": {cards: []bool{true}, admin: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, convID := grantStore(t)
			ctx := context.Background()
			var ids []string
			for i, applies := range c.cards {
				a, err := s.CreateApproval(ctx, convID, grantOwner, grantTool, fmt.Sprint(i), `{}`, 0, grantSeat)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.ArmApprovalResume(ctx, grantOwner, a.ID, false, applies); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, a.ID)
			}
			if c.admin {
				a, err := s.CreateApprovalForAdmin(ctx, convID, grantOwner, "ops@example.com", grantTool, "x", `{}`, 0, grantSeat)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.ArmApprovalResume(ctx, grantOwner, a.ID, false, true); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, a.ID)
			}
			for _, id := range ids {
				if ok, err := s.ClaimApproval(ctx, grantOwner, id, "rejected", "User declined this action."); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			out, err := s.ClaimApprovalResume(ctx, ApprovalResumeRequest{ConversationID: convID})
			if err != nil || out.Input == nil {
				t.Fatalf("ClaimApprovalResume = %+v, %v", out, err)
			}
			if out.Input.GrantsApply != c.want {
				t.Errorf("GrantsApply = %v, want %v", out.Input.GrantsApply, c.want)
			}
		})
	}
}

// EndGrantsOfWaitingCards reaches a card that still waits and one already
// claimed into a queued resume, and nobody else's and no other chat's.
func TestEndGrantsOfWaitingCards(t *testing.T) {
	t.Parallel()
	s, convID := grantStore(t)
	ctx := context.Background()
	other, err := s.CreateConversation(ctx, grantOwner, "other", "victoria", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	armed := func(conv, call string) string {
		t.Helper()
		a, err := s.CreateApproval(ctx, conv, grantOwner, grantTool, call, `{}`, 0, grantSeat)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.ArmApprovalResume(ctx, grantOwner, a.ID, false, true); err != nil || !ok {
			t.Fatal(ok, err)
		}
		return a.ID
	}
	settle := func(conv, id string) *InputQueueRow {
		t.Helper()
		if ok, err := s.ClaimApproval(ctx, grantOwner, id, "rejected", "User declined this action."); err != nil || !ok {
			t.Fatal(ok, err)
		}
		out, err := s.ClaimApprovalResume(ctx, ApprovalResumeRequest{ConversationID: conv})
		if err != nil || out.Input == nil {
			t.Fatalf("ClaimApprovalResume = %+v, %v", out, err)
		}
		return out.Input
	}
	applies := func(rowID string) (v bool) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, `SELECT grants_apply FROM chat.chat_input_queue WHERE id = $1`, rowID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	elsewhere := armed(other.ID, "elsewhere")
	queued := settle(convID, armed(convID, "claimed"))
	if !applies(queued.ID) {
		t.Fatal("the resume could not use the grants to begin with")
	}
	if err := s.EndGrantsOfWaitingCards(ctx, "someone@example.com", convID); err != nil {
		t.Fatal(err)
	}
	if !applies(queued.ID) {
		t.Error("another person's message ended them")
	}
	if err := s.EndGrantsOfWaitingCards(ctx, strings.ToUpper(grantOwner), convID); err != nil {
		t.Fatal(err)
	}
	if applies(queued.ID) {
		t.Error("the resume in the queue may still use the grants")
	}
	if row := settle(other.ID, elsewhere); !row.GrantsApply {
		t.Error("a card in another chat lost them")
	}
}
