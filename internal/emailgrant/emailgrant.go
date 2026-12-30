// Package emailgrant reads an outbound email call and decides whether the
// addresses and domains a person allowed in a chat cover it
// (docs/EMAIL-GRANTS.md).
//
// A covered email is sent without a card, so everything here answers no when
// it is unsure: an argument it does not know, a name written twice, a
// recipient that is not one plain address, a custom sender. The caller then
// shows the card, which is what happens without a grant.
package emailgrant

import (
	"encoding/json"
	"slices"
	"strings"
)

// The two kinds of grant.
const (
	KindAddress = "address"
	KindDomain  = "domain"
)

// Entry is one allowed address or domain, in canonical form.
type Entry struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// Email is what an email call says about where it goes, read strictly.
type Email struct {
	// Recipients are every To, Cc and Bcc address, canonical, each once.
	Recipients []string
	// ReplyTo are the reply-to addresses, canonical.
	ReplyTo []string
	// Private is the call's own `private` argument.
	Private bool
}

// The arguments an email call may carry, by what they hold. A call with any
// other argument is not read: it could add a recipient, a header or a sender
// this package does not know about. The names differ from one another under
// case folding, and each may appear once, so a connector that matches names
// ignoring case reads the same values as this package.
var (
	toArgs      = []string{"to", "to_email"}
	copyArgs    = []string{"cc", "cc_email", "cc_emails", "bcc", "bcc_email", "bcc_emails"}
	replyToArgs = []string{"reply_to", "reply_to_email"}
	senderArgs  = []string{"from", "from_email", "from_name", "sender"}
	contentArgs = []string{
		"subject", "content", "content_file", "content_type", "html", "html_content", "text", "text_content",
		"plain_text", "body", "attachments", "inline_attachments",
		"template_id", "template", "template_data", "dynamic_template_data", "variables",
	}
)

const privateArg = "private"

// Parse reads an email call's arguments. ok is false when anything about its
// recipients, reply-to or sender is not plain: such an email is never covered.
func Parse(argsJSON string) (Email, bool) {
	args, ok := topLevel(argsJSON)
	if !ok {
		return Email{}, false
	}
	var e Email
	to := 0
	for name, v := range args {
		switch {
		case slices.Contains(toArgs, name), slices.Contains(copyArgs, name):
			list, ok := addresses(v)
			if !ok {
				return Email{}, false
			}
			if slices.Contains(toArgs, name) {
				to += len(list)
			}
			e.Recipients = append(e.Recipients, list...)
		case slices.Contains(replyToArgs, name):
			list, ok := addresses(v)
			if !ok {
				return Email{}, false
			}
			e.ReplyTo = append(e.ReplyTo, list...)
		case slices.Contains(senderArgs, name):
			if s, isText := v.(string); v != nil && (!isText || strings.TrimSpace(s) != "") {
				return Email{}, false
			}
		case name == privateArg:
			private, isBool := v.(bool)
			if v != nil && !isBool {
				return Email{}, false
			}
			e.Private = private
		case !slices.Contains(contentArgs, name):
			return Email{}, false
		}
	}
	if to == 0 {
		return Email{}, false
	}
	slices.Sort(e.Recipients)
	e.Recipients = slices.Compact(e.Recipients)
	return e, true
}

// topLevel decodes a JSON object's own keys, or ok=false when it is not one
// object or names an argument twice.
func topLevel(argsJSON string) (map[string]any, bool) {
	if !json.Valid([]byte(argsJSON)) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(argsJSON))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := map[string]any{}
	for dec.More() {
		tok, err := dec.Token()
		name, isName := tok.(string)
		if err != nil || !isName {
			return nil, false
		}
		var v any
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		if _, twice := out[name]; twice {
			return nil, false
		}
		out[name] = v
	}
	return out, true
}

// addresses reads a recipients argument: absent, one text, or a list of texts,
// each holding plain addresses separated by commas.
func addresses(v any) ([]string, bool) {
	var texts []string
	switch t := v.(type) {
	case nil:
		return nil, true
	case string:
		texts = []string{t}
	case []any:
		for _, item := range t {
			s, isText := item.(string)
			if !isText {
				return nil, false
			}
			texts = append(texts, s)
		}
	default:
		return nil, false
	}
	var out []string
	for _, s := range texts {
		if strings.Trim(s, " ") == "" {
			continue
		}
		for part := range strings.SplitSeq(s, ",") {
			a, ok := Canonical(part)
			if !ok {
				return nil, false
			}
			out = append(out, a)
		}
	}
	return out, true
}

// Canonical is an address in the one form grants are stored and compared in:
// ASCII, lower case, local@domain, with spaces around it removed. ok is false
// for anything else: a display name, a quoted local part, an address literal,
// a non-ASCII letter, or a domain written in punycode, whose real letters the
// person choosing it would not see.
func Canonical(s string) (string, bool) {
	s = strings.Trim(s, " ")
	local, domain, found := strings.Cut(s, "@")
	if !found || local == "" || len(local) > 64 || len(s) > 254 ||
		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", false
	}
	for i := range len(local) {
		if c := local[i]; !isAlnum(c) && !strings.ContainsRune("!#$%&'*+-/=?^_`{|}~.", rune(c)) {
			return "", false
		}
	}
	domain, ok := canonicalDomain(domain)
	if !ok {
		return "", false
	}
	return lowerASCII(local) + "@" + domain, true
}

// canonicalDomain is Canonical's rule for the part after the @.
func canonicalDomain(d string) (string, bool) {
	d = lowerASCII(d)
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") ||
			(len(l) >= 4 && l[2:4] == "--") {
			return "", false
		}
		for i := range len(l) {
			if !isAlnum(l[i]) && l[i] != '-' {
				return "", false
			}
		}
	}
	// A last label of digits only is an IP address, not a domain.
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", false
	}
	return d, true
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Domain is a canonical address's domain.
func Domain(address string) string {
	return address[strings.LastIndexByte(address, '@')+1:]
}

// ParseEntry reads an entry a client sent. ok is false for a value that is not
// already canonical (what the person saw is what is stored), and for a public
// mail domain, which can only be allowed one address at a time.
func ParseEntry(kind, value string) (Entry, bool) {
	var canonical string
	var ok bool
	switch kind {
	case KindAddress:
		canonical, ok = Canonical(value)
	case KindDomain:
		canonical, ok = canonicalDomain(value)
		ok = ok && !PublicDomain(canonical)
	}
	if !ok || canonical != value {
		return Entry{}, false
	}
	return Entry{Kind: kind, Value: value}, true
}

// Covers reports whether e allows a canonical address: the same address, or
// exactly its domain. A subdomain is another domain.
func (e Entry) Covers(address string) bool {
	switch e.Kind {
	case KindAddress:
		return e.Value == address
	case KindDomain:
		// Re-checked here, so a domain added to the public list later stops
		// matching at once.
		return e.Value == Domain(address) && !PublicDomain(e.Value)
	}
	return false
}

// CoveredBy decides whether entries let the email go to everyone it names.
// The owner's own address needs no entry. used are the indexes of the entries
// it relied on; an email that needs none is not covered, because no grant
// allowed it.
func (m Email) CoveredBy(entries []Entry, owner string) (used []int, ok bool) {
	self, ownerOK := Canonical(owner)
	for _, address := range slices.Concat(m.Recipients, m.ReplyTo) {
		if ownerOK && address == self {
			continue
		}
		i := slices.IndexFunc(entries, func(e Entry) bool { return e.Covers(address) })
		if i < 0 {
			return nil, false
		}
		if !slices.Contains(used, i) {
			used = append(used, i)
		}
	}
	slices.Sort(used)
	return used, len(used) > 0
}

// Others are the recipients other than the owner: who a grant made on this
// email has to name.
func (m Email) Others(owner string) []string {
	self, ownerOK := Canonical(owner)
	out := []string{}
	for _, address := range m.Recipients {
		if !ownerOK || address != self {
			out = append(out, address)
		}
	}
	return out
}

// CheckChoice validates the entries a person chose on this email: each names
// one of its recipients, or a recipient's domain, and together they cover the
// whole email. So a request can never allow someone the card did not show.
func (m Email) CheckChoice(entries []Entry, owner string) bool {
	others := m.Others(owner)
	for i, e := range entries {
		if slices.Contains(entries[:i], e) || !slices.ContainsFunc(others, e.Covers) {
			return false
		}
	}
	_, ok := m.CoveredBy(entries, owner)
	return ok
}
