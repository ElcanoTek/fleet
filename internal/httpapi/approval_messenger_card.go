package httpapi

// What a chat app shows of an approval card (docs/SLACK-APPROVALS.md). One
// rule decides everything here: Approve is offered only on a message that
// shows the whole call. A card whose call does not fit, or that needs a choice
// a message has no control for, is sent without it and points to fleet.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mailtext"
	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

const (
	// A shortened card shows this many characters of each value, and this many
	// fields: enough to recognise it, never enough to approve it.
	messengerPreviewValue  = 280
	messengerPreviewFields = 12
)

// approvalRequestSHA fingerprints everything an Approve covers. The message
// records it when it is sent; a click counts only while the card still has it.
func approvalRequestSHA(a *store.Approval) string {
	h := sha256.New()
	for _, part := range []string{a.ID, a.ToolName, a.ArgsJSON, a.CardJSON, a.MCPServer, a.MCPAccount, a.NarrowableArg, a.GroupID} {
		sum := sha256.Sum256([]byte(part))
		h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// messengerCanApprove reports whether a plain "approve this once" is the whole
// decision the card asks for. It names what qualifies, so a new kind of card
// is link-only until someone decides otherwise: a shell command, an email
// whose body is in the call, and a connector call. A card with a list to
// narrow, one of a group, and fleet's own cards with forms or schedules are
// decided in fleet.
func messengerCanApprove(a *store.Approval) bool {
	if a.NarrowableArg != "" || a.GroupID != "" || handlerOnlyApproval(a.ToolName) {
		return false
	}
	switch {
	case a.ToolName == "bash":
		return true
	case agentcore.IsOutboundEmailTool(a.ToolName):
		// A template email's body is not in the call, so nobody could read it.
		return tools.IsEmailToolName(a.ToolName)
	default:
		return strings.HasPrefix(a.ToolName, "mcp_")
	}
}

// messengerView is one rendering of a card.
type messengerView struct {
	msg        messenger.Message
	canApprove bool
	canReject  bool
	// showsContent: something of the request, or of its chat, is in msg.
	showsContent bool
	// noAccess: the person can no longer open the chat.
	noAccess bool
}

// messengerCardInput is what a rendering depends on besides the card itself.
type messengerCardInput struct {
	id        string // the message record's id, which a click brings back
	lang      string
	chatTitle string
	lockdown  bool
	linkOnly  bool   // the app refused the content before
	openURL   string // "" when fleet has no public address
	outcome   string // "" while the card waits
	asAsked   bool   // decided in fleet, where the call can be changed first
	noteKey   string // why the last click decided nothing
}

// messengerCard renders a card for ch.
func (s *Server) messengerCard(ch messenger.Channel, a *store.Approval, in messengerCardInput) messengerView {
	app := s.approvalAlertAppName()
	say := func(key string, more ...string) string {
		return messenger.Text(in.lang, key, append([]string{"app", app, "channel", ch.Label()}, more...)...)
	}
	waiting := in.outcome == ""
	base := messenger.Message{ID: in.id, Language: in.lang, Title: say("title_hidden"), Notice: say("notice"), Outcome: in.outcome}
	finish := func(m messenger.Message, canApprove bool, notes ...string) messengerView {
		v := messengerView{canApprove: waiting && canApprove, canReject: waiting, showsContent: len(m.Fields) > 0}
		m.Notes = append(m.Notes, notes...)
		if in.asAsked && len(m.Fields) > 0 {
			m.Notes = append(m.Notes, say("as_asked"))
		}
		if waiting && in.noteKey != "" {
			m.Notes = append(m.Notes, say(in.noteKey))
		}
		if v.canApprove {
			m.Buttons = append(m.Buttons, messenger.Button{Action: messenger.Approve, Label: say("approve")})
		}
		if v.canReject {
			m.Buttons = append(m.Buttons, messenger.Button{Action: messenger.Reject, Label: say("reject")})
		}
		if in.openURL != "" {
			m.Buttons = append(m.Buttons, messenger.Button{Action: messenger.Open, Label: say("open"), URL: in.openURL})
		}
		v.msg = m
		return v
	}

	if in.lockdown {
		v := finish(base, false, say("lockdown"))
		if waiting {
			// A link and nothing else: a decision about a chat whose content may
			// not leave is made where the content is.
			v.canReject = false
			v.msg.Buttons = openOnly(v.msg.Buttons)
		}
		return v
	}
	if in.linkOnly {
		if !waiting {
			return finish(base, false)
		}
		return finish(base, false, say("partial"))
	}
	var notes []string
	if !waiting && a.EmailEditJSON != "" {
		// Approved in fleet with the person's own changes: the staged email
		// never went out, so the message shows the one that was approved.
		in.asAsked = false
		approved, err := emailAsApproved(a)
		if err != nil {
			return finish(base, false, say("edited_unshown"))
		}
		a = approved
		notes = append(notes, say("edited"))
	}

	full := base
	var size func(string) string
	if waiting {
		// Later the files may be others, or gone.
		size = func(rel string) string { return workspaceFileSize(a.ConversationID, rel) }
	}
	content := cardContent(a, say, size)
	full.Title, full.Fields = content.title, content.fields
	if in.chatTitle != "" {
		full.Fields = append(full.Fields, messenger.Field{Label: say("chat"), Value: in.chatTitle})
	}
	if content.htmlBody {
		notes = append(notes, say("html"))
	}
	if !waiting && !content.complete {
		notes = append(notes, say("shortened"))
	}
	can := content.complete && messengerCanApprove(a)
	if can || !waiting {
		// Measured with every button and note it will carry.
		if v := finish(full, can, notes...); ch.Fits(v.msg) {
			return v
		}
	}
	switch {
	case waiting && !messengerCanApprove(a):
		notes = append(notes, say("needs_fleet"))
		if v := finish(full, false, notes...); content.complete && ch.Fits(v.msg) {
			return v
		}
	case waiting:
		notes = append(notes, say("partial"))
	case content.complete:
		notes = append(notes, say("shortened"))
	}
	short := full
	short.Title = clipRunes(full.Title, 100)
	short.Fields = nil
	for i, f := range full.Fields {
		if i == messengerPreviewFields {
			break
		}
		short.Fields = append(short.Fields, messenger.Field{Label: clipRunes(f.Label, 60), Value: clipRunes(f.Value, messengerPreviewValue)})
	}
	if v := finish(short, false, notes...); ch.Fits(v.msg) {
		return v
	}
	return finish(base, false, notes...)
}

// emailAsApproved is a card whose email the person edited (docs/
// APPROVAL-EMAIL-EDIT.md), with the arguments it ran with in place of the
// staged ones. It reads the edit the way the run does, so it fails where the
// run would have refused.
func emailAsApproved(a *store.Approval) (*store.Approval, error) {
	args, err := applyEmailEdit(a)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	approved := *a
	approved.ArgsJSON = string(raw)
	return &approved, nil
}

func openOnly(in []messenger.Button) []messenger.Button {
	var out []messenger.Button
	for _, b := range in {
		if b.Action == messenger.Open {
			out = append(out, b)
		}
	}
	return out
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

type messengerContent struct {
	title  string
	fields []messenger.Field
	shown  map[string]bool // the call's arguments that are in fields
	// complete: every argument of the call is in fields.
	complete bool
	htmlBody bool
	// size says how large a file of the chat's workspace is, "" when it is not
	// there. nil: sizes are not shown.
	size func(rel string) string
}

// cardContent lists what the call will do. Every argument of the call has to
// appear, those fleet has words for under its own label and the rest under
// their own name: c.arg is the only way to mark one as shown, and one that is
// not marked makes the content incomplete, which takes Approve away.
func cardContent(a *store.Approval, say func(string, ...string) string, size func(string) string) messengerContent {
	c := messengerContent{size: size}
	frozen := frozenApprovalArgs(a.ArgsJSON)
	args, _ := frozen["args"].(map[string]any)
	c.complete = frozen["complete"] == true
	if a.PrivateChoice != nil && privateOptionTool(a.ToolName) && args != nil {
		// The person's box decided over the call's own argument
		// (approvalPrivateRequestMeta).
		args["private"] = *a.PrivateChoice
	}
	label := formatApprovalAlertToolLabel(a.ToolName, a.MCPServer)
	c.title = say("title_action", "tool", label)

	c.shown = map[string]bool{}
	switch {
	case a.ToolName == "bash":
		c.title = say("title_command")
		if cmd, ok := args["command"].(string); ok {
			c.arg("command", say("command"), cmd)
		}
	case tools.IsEmailToolName(a.ToolName):
		c.title = say("title_email")
		c.email(a.ConversationID, args, say)
	default:
		if a.CardJSON != "" {
			c.describerCard(a.CardJSON)
		}
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		if !c.shown[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		c.arg(k, k, argText(args[k]))
	}
	folded := map[string]bool{}
	for k := range args {
		// Two spellings of one name: which of them the tool reads is not ours
		// to say.
		if f := strings.ToLower(k); folded[f] {
			c.complete = false
		} else {
			folded[f] = true
		}
		if !c.shown[k] {
			c.complete = false
		}
	}
	if a.MCPAccount != "" {
		c.field(say("runs_as"), a.MCPAccount)
	}
	return c
}

func (c *messengerContent) field(label, value string) {
	c.fields = append(c.fields, messenger.Field{Label: label, Value: value})
}

// arg shows the call's argument key. An empty one is shown too, as a dash.
func (c *messengerContent) arg(key, label, value string) {
	c.field(label, value)
	c.shown[key] = true
}

var (
	// tagLike is what some senders take for a tag, and send as HTML, in a body
	// that says it is plain text. "<ann@client.example>" and "<https://…>" are
	// not.
	tagLike = regexp.MustCompile(`<(?:[!/?]|[A-Za-z][A-Za-z0-9-]*[\s/>])`)
	// readsOtherwise is what HTML would drop or join: whatever begins like a
	// tag, and two numbers with only a line break between them.
	readsOtherwise = regexp.MustCompile(`<[A-Za-z/!?]|[0-9][ \t]*[\r\n]\s*[0-9]`)
)

func (c *messengerContent) email(convID string, args map[string]any, say func(string, ...string) string) {
	take := func(key, label string, format func(any) string) {
		if v, ok := args[key]; ok {
			c.arg(key, say(label), format(v))
		}
	}
	files := func(v any) string { return c.files(convID, v) }
	take("to_email", "to", listText)
	take("cc_emails", "cc", listText)
	take("bcc_emails", "bcc", listText)
	take("from_email", "from", listText)
	take("subject", "subject", argText)
	body, isText := args["content"].(string)
	if !isText || strings.TrimSpace(body) == "" {
		c.complete = false // staging refuses such an email; say so if one appears
		return
	}
	kind := strings.ToLower(strings.ReplaceAll(argText(args["content_type"]), " ", ""))
	if args["content_type"] == nil {
		kind = ""
	}
	format, _ := emailBodyFormat(kind, body)
	c.htmlBody = format == emailBodyHTML
	whole := true
	if c.htmlBody {
		// One that has tags and says it is plain text may go out as either.
		body, whole = mailtext.FromHTML(body)
	}
	switch strings.TrimSuffix(kind, ";charset=utf-8") {
	case "text/html", "html":
	case "text/plain", "plain":
		whole = whole && !c.htmlBody && !tagLike.MatchString(body)
	case "":
		// How it will be sent is not known: sent as HTML it has to have the same
		// words and numbers.
		whole = whole && (c.htmlBody || (!readsOtherwise.MatchString(body) && html.UnescapeString(body) == body))
	default:
		whole = false // the recipient may read something else than this
	}
	if !whole || mailtext.Stretched(body) {
		c.complete = false
	}
	c.arg("content", say("body"), body)
	take("attachments", "attachments", files)
	take("inline_attachments", "inline_images", files)
}

// workspacePath matches the front of a path in the sandbox's own workspace.
var workspacePath = regexp.MustCompile(`^/workspace/+`)

// attachmentPath is an attachment's path as the message may show it, like the
// card's (displayAttachmentPath in the web's ApprovalCards.tsx): relative to
// the chat's workspace. Any other absolute path is where the server keeps its
// files: only the name is shown, and whole is false.
func attachmentPath(convID, p string) (shown string, whole bool) {
	abs := p
	for _, scheme := range []string{"file:", "sandbox:"} {
		if len(abs) >= len(scheme) && strings.EqualFold(abs[:len(scheme)], scheme) {
			abs = "/" + strings.TrimLeft(abs[len(scheme):], "/")
			break
		}
	}
	if !strings.HasPrefix(abs, "/") {
		return p, true
	}
	rel, ok := "", false
	if convID != "" {
		_, rel, ok = strings.Cut(abs, "/"+convID+"/")
	}
	if !ok {
		rel = workspacePath.ReplaceAllString(abs, "")
	}
	if rel != "" && !strings.HasPrefix(rel, "/") {
		return rel, true
	}
	return abs[strings.LastIndex(strings.TrimRight(abs, "/"), "/")+1:], false
}

// file is one attachment in a line: the name the recipient sees, the file it
// is when that is not the same, and whatever else the entry says.
func (c *messengerContent) file(convID string, item any) string {
	entry, ok := item.(map[string]any)
	if s, isText := item.(string); isText {
		entry, ok = map[string]any{"path": s}, true
	}
	taken := map[string]bool{}
	take := func(keys ...string) string {
		for _, k := range keys {
			if s, _ := entry[k].(string); strings.TrimSpace(s) != "" {
				taken[k] = true
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	file, name := take("path", "file"), take("filename", "name")
	if !ok || (file == "" && name == "") {
		c.complete = false
		return argText(item)
	}
	var more []string
	if file != "" {
		shown, whole := attachmentPath(convID, file)
		if !whole {
			c.complete = false
		}
		if name == "" || name == shown[strings.LastIndex(shown, "/")+1:] {
			name = shown
		} else {
			more = append(more, shown)
		}
		if whole && c.size != nil {
			if size := c.size(shown); size != "" {
				more = append(more, size)
			}
		}
	}
	keys := make([]string, 0, len(entry))
	for k := range entry {
		if !taken[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		more = append(more, k+": "+argText(entry[k]))
	}
	if len(more) > 0 {
		name += " (" + strings.Join(more, ", ") + ")"
	}
	return name
}

// messengerFileWait bounds a look at a file on a filesystem that is stuck: the
// message goes out without the size.
const messengerFileWait = 2 * time.Second

// workspaceFileSize is the size of a file in the chat's workspace, for a
// person to recognise it by; "" when it is not there. What is in the file is
// not looked at.
func workspaceFileSize(convID, rel string) string {
	if convID == "" {
		return ""
	}
	release, ok := acquireFSWorker()
	if !ok {
		return ""
	}
	size := make(chan string, 1)
	go func() {
		defer release()
		f, info, err := openWorkspaceFileNoFollow(context.Background(), filepath.Join(agentcore.WorkspaceRootDir(), convID), rel)
		if err != nil {
			size <- ""
			return
		}
		_ = f.Close()
		size <- humanSize(info.Size())
	}()
	select {
	case s := <-size:
		return s
	case <-time.After(messengerFileWait):
		return ""
	}
}

// files lists attachments one to a line.
func (c *messengerContent) files(convID string, v any) string {
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return ""
		}
		list = []any{v}
	}
	lines := make([]string, 0, len(list))
	for _, item := range list {
		// A line break in a name would look like one more file.
		lines = append(lines, strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(c.file(convID, item)))
	}
	return strings.Join(lines, "\n")
}

// describerCard adds the readable card the bundle's describer made of the call
// (docs/APPROVAL-CARD-DESCRIBERS.md), ahead of the arguments themselves.
func (c *messengerContent) describerCard(raw string) {
	card, _, err := parseApprovalCard([]byte(raw))
	if err != nil {
		return // the arguments below are the call
	}
	add := c.field
	// The title of the message stays fleet's own and names the tool.
	add(card.Title, strings.TrimSpace(card.Subtitle+"\n"+card.Footer))
	for _, it := range card.Items {
		add(it.Label, strings.TrimSpace(it.ID+" "+it.Link))
		for _, ch := range it.Changes {
			value := ""
			if ch.After != nil {
				value = *ch.After
			}
			if ch.Before != nil {
				value = *ch.Before + " → " + value
			}
			add(ch.Label, value)
		}
		for _, st := range it.Settings {
			add(st.Label, st.Value)
		}
		for _, f := range it.Flags {
			add("⚠ "+f.Label, f.Code)
		}
	}
}

// argText is a value as text: a string as it is, anything else as JSON.
func argText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return ""
	}
	return strings.TrimSpace(b.String())
}

// listText is argText with a plain list of strings joined by commas.
func listText(v any) string {
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return ""
		}
		return argText(v)
	}
	parts := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return argText(v)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}
