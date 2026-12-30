package httpapi

// What a chat app shows of an approval card (docs/SLACK-APPROVALS.md). One
// rule decides everything here: Approve is offered only on a message that
// shows the whole call. A card whose call does not fit, or that needs a choice
// a message has no control for, is sent without it and points to fleet.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/agentcore"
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
	base := messenger.Message{ID: in.id, Title: say("title_hidden"), Notice: say("notice"), Outcome: in.outcome}
	finish := func(m messenger.Message, canApprove bool, notes ...string) messengerView {
		v := messengerView{canApprove: waiting && canApprove, canReject: waiting}
		m.Notes = append(m.Notes, notes...)
		if in.asAsked {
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
		return finish(base, false, say("partial"))
	}

	full := base
	content := cardContent(a, say)
	full.Title, full.Fields = content.title, content.fields
	if in.chatTitle != "" {
		full.Fields = append(full.Fields, messenger.Field{Label: say("chat"), Value: in.chatTitle})
	}
	var notes []string
	if content.htmlBody {
		notes = append(notes, say("html"))
	}
	can := content.complete && messengerCanApprove(a)
	if can || !waiting {
		// Measured with every button and note it will carry.
		if v := finish(full, can, notes...); ch.Fits(v.msg) {
			return v
		}
	}
	if waiting && !messengerCanApprove(a) {
		notes = append(notes, say("needs_fleet"))
		if v := finish(full, false, notes...); content.complete && ch.Fits(v.msg) {
			return v
		}
	} else if waiting {
		notes = append(notes, say("partial"))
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
	// complete: every argument of the call is in fields.
	complete bool
	htmlBody bool
}

// cardContent lists what the call will do. Every argument appears: those fleet
// has words for under its own label, the rest under their own name, so nothing
// is approved that is not on the message.
func cardContent(a *store.Approval, say func(string, ...string) string) messengerContent {
	var c messengerContent
	frozen := frozenApprovalArgs(a.ArgsJSON)
	args, _ := frozen["args"].(map[string]any)
	c.complete = frozen["complete"] == true
	label := formatApprovalAlertToolLabel(a.ToolName, a.MCPServer)
	c.title = say("title_action", "tool", label)

	used := map[string]bool{}
	add := func(name, value string) { c.fields = append(c.fields, messenger.Field{Label: name, Value: value}) }
	switch {
	case a.ToolName == "bash":
		c.title = say("title_command")
		if cmd, ok := args["command"].(string); ok {
			add(say("command"), cmd)
			used["command"] = true
		}
	case tools.IsEmailToolName(a.ToolName):
		c.title = say("title_email")
		c.email(args, used, say, add)
	default:
		if a.CardJSON != "" {
			c.describerCard(a.CardJSON)
		}
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		if !used[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(k, argText(args[k]))
	}
	if a.MCPAccount != "" {
		add(say("runs_as"), a.MCPAccount)
	}
	return c
}

func (c *messengerContent) email(args map[string]any, used map[string]bool, say func(string, ...string) string, add func(string, string)) {
	take := func(key, label string, format func(any) string) {
		v, ok := args[key]
		if !ok {
			return
		}
		used[key] = true
		if text := format(v); strings.TrimSpace(text) != "" {
			add(say(label), text)
		}
	}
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
	used["content"] = true
	kind, _ := args["content_type"].(string)
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "text/html" || kind == "html" || (kind == "" && sniffContentType(body) == "text/html") {
		used["content_type"] = true
		c.htmlBody = true
		text, whole := emailHTMLText(body)
		if !whole || text == "" {
			c.complete = false
		}
		body = text
	} else if kind == "" || kind == "text/plain" {
		used["content_type"] = true
	}
	add(say("body"), body)
	take("attachments", "attachments", c.fileNames)
	take("inline_attachments", "inline_images", c.fileNames)
}

// fileNames lists attachments by the name the recipient will see. An entry it
// cannot name makes the message incomplete.
func (c *messengerContent) fileNames(v any) string {
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return ""
		}
		list = []any{v}
	}
	names := make([]string, 0, len(list))
	for _, item := range list {
		name := ""
		switch t := item.(type) {
		case string:
			name = t
		case map[string]any:
			name = firstString(t, "filename", "name", "file_path", "path")
		}
		if name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")); name == "" || name == "." || name == "/" {
			c.complete = false
			name = argText(item)
		}
		names = append(names, name)
	}
	return strings.Join(names, "\n")
}

// describerCard adds the readable card the bundle's describer made of the call
// (docs/APPROVAL-CARD-DESCRIBERS.md), ahead of the arguments themselves.
func (c *messengerContent) describerCard(raw string) {
	card, _, err := parseApprovalCard([]byte(raw))
	if err != nil {
		return // the arguments below are the call
	}
	add := func(name, value string) { c.fields = append(c.fields, messenger.Field{Label: name, Value: value}) }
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
