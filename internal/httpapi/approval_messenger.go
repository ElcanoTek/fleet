package httpapi

// Approval cards in a chat app (docs/SLACK-APPROVALS.md, ADR-0137).
//
// Three rules hold this together:
//
//   - The database is the to-do list. Staging a card only asks for a message
//     (announceApproval); one worker per app (RunApprovalMessengers) sends it,
//     and brings a sent message up to date by comparing it with its card. So
//     the app being slow or down never touches a turn, and a card settled by
//     any path at all (the web, a timeout, a newer card, a deleted chat) loses
//     its buttons without that path knowing about chat apps.
//   - A click decides nothing itself. It becomes the same request the web
//     sends, made as the linked account, through the same middleware and
//     decideApproval, always for this one call (scope "once").
//   - Only what is shown can be approved. The message records a fingerprint of
//     the call it showed in full, and its buttons carry the same one; an
//     Approve on anything else is refused.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/principal"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	messengerTick = 5 * time.Second
	// A card nobody announced (fleet stopped right after staging it) is picked
	// up once it is this old; by then staging has long finished writing it.
	messengerCatchUpAge = 20 * time.Second
	messengerBatch      = 20
	messengerWorkers    = 4
	messengerPruneEvery = time.Hour
	messengerKeepFor    = 30 * 24 * time.Hour
	// A click's running card appears after this, while the call still runs.
	messengerRunningKick = 700 * time.Millisecond

	messengerLinkCodeTTL = 10 * time.Minute
	messengerMaxAttempts = 12
)

type approvalMessengerStore interface {
	MessengerLinkForAccount(ctx context.Context, channel, userEmail string) (*store.MessengerLink, error)
	MessengerLinkForMember(ctx context.Context, channel, workspaceID, memberID string) (*store.MessengerLink, error)
	CreateMessengerLinkCode(ctx context.Context, channel, workspaceID, userEmail, codeHash, language string, expiresAt int64) error
	RedeemMessengerLinkCode(ctx context.Context, r store.MessengerRedemption) (*store.MessengerLink, error)
	UpdateMessengerLink(ctx context.Context, channel, userEmail string, muted *bool, language *string) (bool, error)
	DeleteMessengerLink(ctx context.Context, channel, userEmail string) (bool, error)
	DeleteMessengerLinkForMember(ctx context.Context, channel, workspaceID, memberID string) (bool, error)
	EnqueueApprovalMessages(ctx context.Context, channel, workspaceID, approvalID string, minAge time.Duration) (int64, error)
	DueApprovalMessages(ctx context.Context, channel string, limit int) ([]store.ApprovalMessage, error)
	ApprovalMessagesToRecheck(ctx context.Context, channel string, lockdownOnly bool) ([]store.ApprovalMessageAccess, error)
	RunningApprovalMessages(ctx context.Context, channel string) ([]store.ApprovalMessage, error)
	RedrawApprovalMessage(ctx context.Context, id string) error
	GetApprovalMessage(ctx context.Context, id string) (*store.ApprovalMessage, error)
	ClearApprovalMessageDirty(ctx context.Context, id string) error
	SaveApprovalMessage(ctx context.Context, m store.ApprovalMessage) error
	MarkApprovalMessageDirty(ctx context.Context, id, note string) error
	AddApprovalMessageCopy(ctx context.Context, of *store.ApprovalMessage, channel, workspaceID, memberID, place, messageRef string) error
	PruneApprovalMessages(ctx context.Context, cutoff time.Time) (int64, error)
}

var _ approvalMessengerStore = (*store.Store)(nil)

// approvalMessenger is one connected chat app. It is the messenger.Hub its
// Channel reports to.
type approvalMessenger struct {
	s    *Server
	ch   messenger.Channel
	wake chan struct{}

	// lastProblem keeps a standing failure from being logged every tick. Only
	// the worker loop touches it.
	lastProblem string
	lastPrune   time.Time
}

var _ messenger.Hub = (*approvalMessenger)(nil)

func newApprovalMessenger(s *Server, ch messenger.Channel) *approvalMessenger {
	return &approvalMessenger{s: s, ch: ch, wake: make(chan struct{}, 1)}
}

func (m *approvalMessenger) store() approvalMessengerStore {
	st, _ := m.s.store.(approvalMessengerStore)
	return st
}

func (m *approvalMessenger) kick() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (s *Server) kickMessengers() {
	for _, m := range s.messengers {
		m.kick()
	}
}

// announceApproval asks for a message about a card that was just staged. It
// returns at once; without a connected app it does nothing.
func (s *Server) announceApproval(a *store.Approval) {
	if a == nil {
		return
	}
	for _, m := range s.messengers {
		id := a.ID
		s.background.Go("httpapi.approval_messenger_announce", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ws, err := m.ch.Workspace(ctx)
			if err != nil {
				return // the worker reports it, and picks the card up later
			}
			if _, err := m.store().EnqueueApprovalMessages(ctx, m.ch.Name(), ws.ID, id, 0); err != nil {
				logging.From(ctx).Warn("approval messenger: queue failed", "channel", m.ch.Name(), "err", err)
			}
			m.kick()
		})
	}
}

func (s *Server) mountMessengerRoutes(mux *http.ServeMux) {
	for _, m := range s.messengers {
		for _, r := range m.ch.Routes(m) {
			mux.Handle("/webhooks/"+m.ch.Name()+"/"+r.Path, r.Handler)
		}
	}
}

// RunApprovalMessengers sends and updates messages until ctx ends. It returns
// at once when no chat app is connected.
func (s *Server) RunApprovalMessengers(ctx context.Context) {
	var wg sync.WaitGroup
	for _, m := range s.messengers {
		if m.store() == nil {
			continue
		}
		wg.Go(func() {
			ticker := time.NewTicker(messengerTick)
			defer ticker.Stop()
			for {
				func() {
					defer safe.RecoverContext(ctx, "httpapi.approval_messenger", nil)
					m.round(ctx)
				}()
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-m.wake:
				}
			}
		})
	}
	wg.Wait()
}

// round does everything that is due now.
func (m *approvalMessenger) round(ctx context.Context) {
	log := logging.From(ctx)
	ws, err := m.ch.Workspace(ctx)
	if err != nil {
		if ctx.Err() == nil {
			m.problem(ctx, messenger.AsError(err))
		}
		return
	}
	if m.lastProblem != "" {
		log.Info("approval messenger: working again", "channel", m.ch.Name())
		m.lastProblem = ""
	}
	st := m.store()
	if _, err := st.EnqueueApprovalMessages(ctx, m.ch.Name(), ws.ID, "", messengerCatchUpAge); err != nil && ctx.Err() == nil {
		log.Warn("approval messenger: queue failed", "channel", m.ch.Name(), "err", err)
	}
	if err := m.recheckAccess(ctx); err != nil && ctx.Err() == nil {
		log.Warn("approval messenger: access check failed", "channel", m.ch.Name(), "err", err)
	}
	if err := m.recheckRunning(ctx); err != nil && ctx.Err() == nil {
		log.Warn("approval messenger: outcome check failed", "channel", m.ch.Name(), "err", err)
	}
	// Bounded: what is still due after this waits for the next tick.
	for range 5 {
		due, err := st.DueApprovalMessages(ctx, m.ch.Name(), messengerBatch)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("approval messenger: read failed", "channel", m.ch.Name(), "err", err)
			}
			return
		}
		// Each message is in the batch once and the next batch waits for this
		// one, so no two workers ever write the same message.
		var wg sync.WaitGroup
		slots := make(chan struct{}, messengerWorkers)
		for _, msg := range due {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				defer safe.RecoverContext(ctx, "httpapi.approval_messenger", nil)
				m.sync(ctx, msg)
			})
		}
		wg.Wait()
		if len(due) < messengerBatch || ctx.Err() != nil {
			break
		}
	}
	if time.Since(m.lastPrune) > messengerPruneEvery {
		m.lastPrune = time.Now()
		if _, err := st.PruneApprovalMessages(ctx, time.Now().Add(-messengerKeepFor)); err != nil && ctx.Err() == nil {
			log.Warn("approval messenger: prune failed", "channel", m.ch.Name(), "err", err)
		}
	}
}

// recheckAccess asks for a redraw of the messages whose chat was locked down,
// or closed to the person, after they were sent.
func (m *approvalMessenger) recheckAccess(ctx context.Context) error {
	list, err := m.store().ApprovalMessagesToRecheck(ctx, m.ch.Name(), m.s.lockdownApplies(false))
	if err != nil {
		return err
	}
	// One chat that cannot be read must not keep the others' content in the app.
	var failed error
	for _, msg := range list {
		conv, err := m.s.getOwnedOrMultiplayerConversation(ctx, msg.UserEmail, msg.ConversationID)
		if err == nil && (conv == nil || m.s.lockdownApplies(conv.Lockdown)) {
			err = m.store().RedrawApprovalMessage(ctx, msg.ID)
		}
		if err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// recheckRunning asks for a redraw of the messages that say "running" about a
// call that is not: one whose outcome this server could not write
// (outcomeWriteFailed) still reads as running in its row until a restart.
func (m *approvalMessenger) recheckRunning(ctx context.Context) error {
	list, err := m.store().RunningApprovalMessages(ctx, m.ch.Name())
	if err != nil {
		return err
	}
	var failed error
	for _, msg := range list {
		a, err := m.s.store.GetApproval(ctx, msg.UserEmail, msg.ApprovalID)
		if err == nil && a != nil && a.Status != "pending" {
			if _, state := messengerOutcome(a, m.s.approvalOutcomeFlags(a)); state != store.ApprovalMessageRunning {
				err = m.store().RedrawApprovalMessage(ctx, msg.ID)
			}
		}
		if err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func (m *approvalMessenger) problem(ctx context.Context, e *messenger.Error) {
	if m.lastProblem == e.Code {
		return
	}
	m.lastProblem = e.Code
	logging.From(ctx).Warn("approval messenger: cannot use the chat app; approvals wait in fleet as always", "channel", m.ch.Name(), "code", e.Code)
}

// sync takes one message to where its card is now: sends it, or redraws it.
func (m *approvalMessenger) sync(ctx context.Context, msg store.ApprovalMessage) {
	st, log := m.store(), logging.From(ctx)
	if msg.Dirty {
		// Before the card is read: a click from here on asks again.
		if err := st.ClearApprovalMessageDirty(ctx, msg.ID); err != nil {
			return
		}
		msg.Dirty = false
	}
	var a *store.Approval
	if msg.UserEmail != "" {
		var err error
		if a, err = m.s.store.GetApproval(ctx, msg.UserEmail, msg.ApprovalID); err != nil {
			m.retry(ctx, msg, &messenger.Error{Kind: messenger.Temporary, Code: "store"})
			return
		}
	}
	waiting := a != nil && a.Status == "pending"
	if msg.State == store.ApprovalMessageQueued && (!waiting || msg.Muted) {
		msg.State = store.ApprovalMessageClosed // settled, unlinked or muted before it went out
		m.save(ctx, msg)
		return
	}
	view, next, err := m.view(ctx, msg, a)
	if err != nil {
		m.retry(ctx, msg, &messenger.Error{Kind: messenger.Temporary, Code: "store"})
		return
	}
	if msg.State == store.ApprovalMessageQueued && view.noAccess {
		msg.State = store.ApprovalMessageClosed // the chat was closed to them before it went out
		m.save(ctx, msg)
		return
	}
	// What the message will show, once the app has it. Until then the record
	// keeps to what the person has in front of them.
	drawn := msg
	drawn.CanApprove, drawn.CanReject, drawn.ShowsContent = view.canApprove, view.canReject, view.showsContent
	if waiting {
		drawn.ShownSHA256 = approvalRequestSHA(a)
	}
	ref := messenger.Ref{Place: msg.Place, MessageID: msg.MessageRef, AppID: msg.AppID}
	if msg.State == store.ApprovalMessageQueued {
		// Written first: if the answer to the send is lost, a click on the
		// message that did arrive still finds what it showed.
		msg = drawn
		if !m.save(ctx, msg) {
			return
		}
		ref, err = m.ch.Send(ctx, messenger.Recipient{WorkspaceID: msg.WorkspaceID, MemberID: msg.MemberID, Address: msg.Address}, view.msg)
	} else {
		err = m.ch.Update(ctx, ref, view.msg)
	}
	if err != nil {
		if ctx.Err() == nil {
			m.retry(ctx, msg, messenger.AsError(err))
		}
		return
	}
	msg = drawn
	msg.Place, msg.MessageRef, msg.AppID = ref.Place, ref.MessageID, ref.AppID
	msg.State, msg.Attempts, msg.NextAttempt = next, 0, 0
	m.save(ctx, msg)
	log.Debug("approval messenger: message up to date", "channel", m.ch.Name(), "approval_id", safe.LogSafe(msg.ApprovalID), "state", next)
}

// save writes a message record even while fleet is stopping, so a message that
// went out is not sent again after the restart.
func (m *approvalMessenger) save(ctx context.Context, msg store.ApprovalMessage) bool {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := m.store().SaveApprovalMessage(wctx, msg); err != nil {
		logging.From(ctx).Warn("approval messenger: save failed", "channel", m.ch.Name(), "approval_id", safe.LogSafe(msg.ApprovalID), "err", err)
		return false
	}
	return true
}

// retry plans what to do after a failed call.
func (m *approvalMessenger) retry(ctx context.Context, msg store.ApprovalMessage, e *messenger.Error) {
	now := time.Now().Unix()
	// The message is still out of date, whatever made it so.
	msg.Dirty = msg.State != store.ApprovalMessageQueued
	switch {
	case e.Kind == messenger.Limited:
		// Not a failure of this message: wait as long as the app asked.
		msg.NextAttempt = now + int64(e.RetryAfter/time.Second) + 1
	case e.Kind == messenger.Content && !msg.LinkOnly:
		msg.LinkOnly, msg.NextAttempt = true, now
	case e.Kind == messenger.Gone || e.Kind == messenger.Content:
		msg.State, msg.Dirty = store.ApprovalMessageFailed, false
	default:
		msg.Attempts++
		if msg.Attempts >= messengerMaxAttempts {
			msg.State, msg.Dirty = store.ApprovalMessageFailed, false
			break
		}
		// 5s, 10s, 20s … at most 15 minutes: about two hours in all.
		msg.NextAttempt = now + min(int64(5)<<(msg.Attempts-1), 900)
	}
	logging.From(ctx).Warn("approval messenger: call failed", "channel", m.ch.Name(), "code", e.Code, "approval_id", safe.LogSafe(msg.ApprovalID),
		"attempts", msg.Attempts, "gave_up", msg.State == store.ApprovalMessageFailed)
	m.save(ctx, msg)
}

// view renders a message for its card's present state, with the message state
// that goes with it.
func (m *approvalMessenger) view(ctx context.Context, msg store.ApprovalMessage, a *store.Approval) (messengerView, string, error) {
	app := m.s.approvalAlertAppName()
	say := func(key string, more ...string) string {
		return messenger.Text(msg.Language, key, append([]string{"app", app, "channel", m.ch.Label()}, more...)...)
	}
	if a == nil {
		// The card is gone, or it is not this person's to see any more: say
		// only that, and take the content away with the buttons.
		key := "gone"
		link, err := m.store().MessengerLinkForMember(ctx, msg.Channel, msg.WorkspaceID, msg.MemberID)
		if err != nil {
			return messengerView{}, "", err
		}
		if link == nil {
			key = "unlinked"
		}
		return messengerView{msg: messenger.Message{ID: msg.ID, Language: msg.Language, Title: say("title_hidden"), Notice: say("notice"), Outcome: say(key)}}, store.ApprovalMessageClosed, nil
	}
	conv, err := m.s.getOwnedOrMultiplayerConversation(ctx, a.UserEmail, a.ConversationID)
	if err != nil {
		return messengerView{}, "", err
	}
	in := messengerCardInput{id: msg.ID, lang: msg.Language, linkOnly: msg.LinkOnly}
	if u := m.s.approvalAlertChatURL(a.ConversationID); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		in.openURL = u
	}
	next := store.ApprovalMessageOpen
	if a.Status == "pending" {
		// The buttons say which request they were drawn for.
		in.id += "." + approvalRequestSHA(a)
		in.noteKey = msg.Note
	} else {
		var key string
		key, next = messengerOutcome(a, m.s.approvalOutcomeFlags(a))
		where := app
		if a.DecidedVia != "" {
			where = m.s.messengerLabel(a.DecidedVia)
		} else {
			in.asAsked = a.Status == "approved"
		}
		in.outcome = say(key, "where", where)
	}
	if conv == nil {
		// Deleted, or no longer shared with them: no content, no buttons.
		if in.outcome == "" {
			in.outcome = say("no_access")
		}
		return messengerView{noAccess: true, msg: messenger.Message{ID: msg.ID, Language: msg.Language, Title: say("title_hidden"), Notice: say("notice"), Outcome: in.outcome}}, next, nil
	}
	in.lockdown, in.chatTitle = m.s.lockdownApplies(conv.Lockdown), conv.Title
	return m.s.messengerCard(m.ch, a, in), next, nil
}

func (s *Server) messengerLabel(name string) string {
	for _, m := range s.messengers {
		if m.ch.Name() == name {
			return m.ch.Label()
		}
	}
	return name
}

// messengerOutcome names what became of a decided card, and whether the
// message is final.
func messengerOutcome(a *store.Approval, flags map[string]any) (key, state string) {
	if a.Status == "approved" {
		switch {
		case flags["executing"] == true:
			return "running", store.ApprovalMessageRunning
		case flags["execution_unknown"] == true:
			return "unknown", store.ApprovalMessageClosed
		case flags["is_err"] == true, agentcore.IsOutboundEmailTool(a.ToolName) && emailSendRejected(a.PersonResultText()):
			// The second is a sender that answered, to say the email did not
			// go out.
			return "failed", store.ApprovalMessageClosed
		default:
			return "done", store.ApprovalMessageClosed
		}
	}
	declined, _ := rejectionMessages(a.ToolName)
	switch {
	case a.DecidedVia != "" || a.ResultText == declined:
		return "rejected", store.ApprovalMessageClosed
	case a.ResultText == timeoutResultTextFor(a.ToolName):
		return "timed_out", store.ApprovalMessageClosed
	case strings.HasPrefix(a.ResultText, "Superseded by"):
		return "superseded", store.ApprovalMessageClosed
	default:
		return "closed", store.ApprovalMessageClosed
	}
}

// Click implements messenger.Hub.
func (m *approvalMessenger) Click(c messenger.Click) bool {
	if m.s.shuttingDown.Load() {
		return false
	}
	return m.s.background.Go("httpapi.approval_messenger_click", func() {
		ctx := context.Background()
		if err := m.click(ctx, c); err != nil {
			logging.From(ctx).Error("approval messenger: click failed", "channel", m.ch.Name(), "err", err)
		}
		m.kick()
	})
}

// click answers one verified press. Every way out leaves the message to be
// redrawn from its card, so whatever happened, the person sees it.
func (m *approvalMessenger) click(ctx context.Context, c messenger.Click) error {
	st, name, log := m.store(), m.ch.Name(), logging.From(ctx)
	id, drawnFor, _ := strings.Cut(c.MessageID, ".")
	msg, err := st.GetApprovalMessage(ctx, id)
	if err != nil {
		return err
	}
	if msg == nil || msg.Channel != name {
		// Our app's message, but no record of it (pruned, or a restored
		// database): the card is unknown, so only its buttons can go.
		return st.AddApprovalMessageCopy(ctx, nil, name, c.Who.WorkspaceID, c.Who.MemberID, c.Ref.Place, c.Ref.MessageID)
	}
	if msg.WorkspaceID != c.Who.WorkspaceID || msg.MemberID != c.Who.MemberID || (msg.AppID != "" && msg.AppID != c.Ref.AppID) {
		log.Warn("approval messenger: ignored a click from someone the message was not sent to", "channel", name, "approval_id", safe.LogSafe(msg.ApprovalID))
		return nil
	}
	if msg.Place != c.Ref.Place || msg.MessageRef != c.Ref.MessageID {
		// A send whose answer was lost was sent again: this is the other copy.
		if err := st.AddApprovalMessageCopy(ctx, msg, name, msg.WorkspaceID, msg.MemberID, c.Ref.Place, c.Ref.MessageID); err != nil {
			return err
		}
	}
	link, err := st.MessengerLinkForMember(ctx, name, c.Who.WorkspaceID, c.Who.MemberID)
	if err != nil {
		return err
	}
	if link == nil {
		return st.MarkApprovalMessageDirty(ctx, msg.ID, "")
	}
	a, err := m.s.store.GetApproval(ctx, link.UserEmail, msg.ApprovalID)
	if err != nil {
		return err
	}
	if a == nil || a.Status != "pending" {
		return st.MarkApprovalMessageDirty(ctx, msg.ID, "")
	}
	// The message may be older than the lockdown, or than the person's leaving
	// the chat: then it is not an answer any more, whatever it still shows.
	conv, err := m.s.getOwnedOrMultiplayerConversation(ctx, link.UserEmail, a.ConversationID)
	if err != nil {
		return err
	}
	if conv == nil || m.s.lockdownApplies(conv.Lockdown) {
		return st.MarkApprovalMessageDirty(ctx, msg.ID, "")
	}
	allowed := msg.CanReject
	if c.Action == messenger.Approve {
		allowed = msg.CanApprove && messengerCanApprove(a)
	}
	if sha := approvalRequestSHA(a); !allowed || sha != msg.ShownSHA256 || sha != drawnFor {
		return st.MarkApprovalMessageDirty(ctx, msg.ID, "changed")
	}
	// Show "running" while a long call runs, rather than live buttons.
	m.s.background.After("httpapi.approval_messenger_running", messengerRunningKick, m.kick)
	note := m.decide(link, a, c.Action == messenger.Approve)
	log.Info("audit: approval answered from a chat app", "user", safe.LogSafe(link.UserEmail), "channel", name, "action", string(c.Action),
		"decided", note == "", "approval_id", safe.LogSafe(a.ID), "tool", safe.LogSafe(a.ToolName), "conv_id", safe.LogSafe(a.ConversationID))
	return st.MarkApprovalMessageDirty(ctx, msg.ID, note)
}

// decide makes the web's own approval request as the linked account and
// returns "" once the card is settled, or the note to show when nothing was
// decided. Going through the handler, not around it, is what keeps this from
// being a second approval path: membership (the account exists, is the one
// that was linked, is enabled, is not being deleted), the read-only role, the
// ownership of the card, its expiry and the claim are all checked there.
func (m *approvalMessenger) decide(link *store.MessengerLink, a *store.Approval, approve bool) string {
	ctx := detachedCtx(link.UserEmail, a.ConversationID, "")
	ctx = store.WithDecidedVia(ctx, m.ch.Name())
	ctx = principal.With(ctx, principal.Principal{Email: link.UserEmail, KeyAccountID: link.AccountID, AuthMethod: principal.MethodMessenger})
	body := `{"approved":false,"scope":"once"}`
	if approve {
		body = `{"approved":true,"scope":"once"}`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"/conversations/"+url.PathEscape(a.ConversationID)+"/approvals/"+url.PathEscape(a.ID), strings.NewReader(body))
	if err != nil {
		return "try_again"
	}
	rec := &discardResponse{}
	m.s.membershipMiddleware(m.s.rejectViewerWrites(http.HandlerFunc(m.s.conversationByID))).ServeHTTP(rec, req)
	switch {
	case rec.status == 0 || rec.status == http.StatusOK:
		return ""
	case strings.Contains(rec.head, `"read_only"`):
		return "read_only"
	case rec.status == http.StatusForbidden || rec.status == http.StatusNotFound:
		return "no_access"
	default:
		logging.From(ctx).Warn("approval messenger: the decision was refused", "channel", m.ch.Name(), "status", http.StatusText(rec.status), "approval_id", safe.LogSafe(a.ID))
		return "try_again"
	}
}

// discardResponse keeps an in-process response's status and the start of its
// body. The outcome itself is read from the card.
type discardResponse struct {
	header http.Header
	status int
	head   string
}

func (d *discardResponse) Header() http.Header {
	if d.header == nil {
		d.header = http.Header{}
	}
	return d.header
}

func (d *discardResponse) WriteHeader(status int) {
	if d.status == 0 {
		d.status = status
	}
}

func (d *discardResponse) Write(p []byte) (int, error) {
	if room := 256 - len(d.head); room > 0 {
		d.head += string(p[:min(room, len(p))])
	}
	return len(p), nil
}

// ── Linking ──────────────────────────────────────────────────────────────

// linkCodeAlphabet has no 0/O or 1/I/L: a code is read off one screen and
// typed into another.
const linkCodeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

// newLinkCode returns a ten-character code (about 49 bits, ten minutes, one
// use) as two groups.
func newLinkCode() (string, error) {
	var b strings.Builder
	for b.Len() < 11 {
		if b.Len() == 5 {
			b.WriteByte('-')
		}
		var r [1]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		// Bytes past the last whole multiple would favour the first letters.
		if int(r[0]) >= 256-256%len(linkCodeAlphabet) {
			continue
		}
		b.WriteByte(linkCodeAlphabet[int(r[0])%len(linkCodeAlphabet)])
	}
	return b.String(), nil
}

func linkCodeHash(channel, code string) string {
	code = strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "`", "").Replace(code))
	sum := sha256.Sum256([]byte("fleet-messenger-link\x00" + channel + "\x00" + code))
	return hex.EncodeToString(sum[:])
}

func (m *approvalMessenger) text(lang, key string, more ...string) string {
	return messenger.Text(lang, key, append([]string{"app", m.s.approvalAlertAppName(), "channel", m.ch.Label(), "unlink", m.ch.Command("unlink")}, more...)...)
}

// Link implements messenger.Hub: the second half of linking. The first half
// was a signed-in person asking for the code; this is the chat app vouching
// for who typed it.
func (m *approvalMessenger) Link(ctx context.Context, at messenger.LinkAttempt) string {
	st := m.store()
	if st == nil || strings.TrimSpace(at.Code) == "" {
		return m.Help()
	}
	ws, err := m.ch.Workspace(ctx)
	if err != nil || ws.ID != at.WorkspaceID {
		return m.text("en", "later")
	}
	link, err := st.RedeemMessengerLinkCode(ctx, store.MessengerRedemption{
		Channel: m.ch.Name(), CodeHash: linkCodeHash(m.ch.Name(), at.Code), WorkspaceID: at.WorkspaceID, WorkspaceName: clipRunes(ws.Name, 200),
		MemberID: at.MemberID, MemberName: clipRunes(at.Name, 200), Address: at.Address,
	})
	switch {
	case err == nil:
		logging.From(ctx).Info("audit: chat app linked", "user", safe.LogSafe(link.UserEmail), "channel", m.ch.Name())
		return m.text(link.Language, "linked", "account", link.UserEmail)
	case errors.Is(err, store.ErrMessengerCodeInvalid):
		return m.text("en", "code_invalid")
	case errors.Is(err, store.ErrMessengerMemberLinked):
		return m.text("en", "member_linked")
	case errors.Is(err, store.ErrMessengerAccountLinked):
		return m.text("en", "account_linked")
	default:
		logging.From(ctx).Error("approval messenger: link failed", "channel", m.ch.Name(), "err", err)
		return m.text("en", "later")
	}
}

// Unlink implements messenger.Hub.
func (m *approvalMessenger) Unlink(ctx context.Context, who messenger.Member) string {
	st := m.store()
	if st == nil {
		return m.Help()
	}
	lang := "en"
	if link, err := st.MessengerLinkForMember(ctx, m.ch.Name(), who.WorkspaceID, who.MemberID); err == nil && link != nil {
		lang = link.Language
	}
	done, err := st.DeleteMessengerLinkForMember(ctx, m.ch.Name(), who.WorkspaceID, who.MemberID)
	switch {
	case err != nil:
		logging.From(ctx).Error("approval messenger: unlink failed", "channel", m.ch.Name(), "err", err)
		return m.text(lang, "later")
	case !done:
		return m.text(lang, "unlink_none")
	}
	m.kick() // waiting messages lose their buttons
	return m.text(lang, "unlink_done")
}

// Help implements messenger.Hub.
func (m *approvalMessenger) Help() string { return m.text("en", "help") }
