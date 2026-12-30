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
	"unicode"
	"unicode/utf8"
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

// kind is what an argument holds, and so the only shape it is read in.
type kind uint8

const (
	kindTo       kind = iota + 1 // one text of addresses, or a list of them
	kindCopy                     // the same, for Cc and Bcc
	kindReplyTo                  // the same
	kindSender                   // must be empty: a custom sender always asks
	kindLine                     // one line of text
	kindBody                     // text that may have line breaks
	kindFiles                    // attachments (fileKeys)
	kindPrivate                  // true or false
	kindTemplate                 // never covered: the person approved a written email
)

// arguments are the names an email call may carry. A call with any other is
// not read, and neither is one whose value is not exactly what its kind says:
// it could add a recipient, a header or a sender this package does not know
// about. The names differ from one another under case folding, and each may
// appear once, so a connector that matches names ignoring case reads the same
// values as this package.
var arguments = map[string]kind{
	"to": kindTo, "to_email": kindTo,
	"cc": kindCopy, "cc_email": kindCopy, "cc_emails": kindCopy,
	"bcc": kindCopy, "bcc_email": kindCopy, "bcc_emails": kindCopy,
	"reply_to": kindReplyTo, "reply_to_email": kindReplyTo,
	"from": kindSender, "from_email": kindSender, "from_name": kindSender, "sender": kindSender,
	"subject": kindLine, "content_type": kindLine, "content_file": kindLine,
	"content": kindBody, "html": kindBody, "html_content": kindBody, "text": kindBody,
	"text_content": kindBody, "plain_text": kindBody, "body": kindBody,
	"attachments": kindFiles, "inline_attachments": kindFiles,
	"private":     kindPrivate,
	"template_id": kindTemplate, "template": kindTemplate, "template_data": kindTemplate,
	"dynamic_template_data": kindTemplate, "variables": kindTemplate,
}

// fileKeys are what one attachment may say about itself, each one line of text.
var fileKeys = []string{"path", "file", "filename", "name", "cid", "content_id", "content_type"}

// Parse reads an email call's arguments. ok is false when anything about them
// is not plain: such an email is never covered.
func Parse(argsJSON string) (Email, bool) {
	args, ok := topLevel(argsJSON)
	if !ok {
		return Email{}, false
	}
	var e Email
	to := 0
	for name, v := range args {
		switch k := arguments[name]; k {
		case kindTo, kindCopy, kindReplyTo:
			list, ok := addresses(v)
			if !ok {
				return Email{}, false
			}
			if k == kindReplyTo {
				e.ReplyTo = append(e.ReplyTo, list...)
				continue
			}
			if k == kindTo {
				to += len(list)
			}
			e.Recipients = append(e.Recipients, list...)
		case kindPrivate:
			private, isBool := v.(bool)
			if v != nil && !isBool {
				return Email{}, false
			}
			e.Private = private
		default:
			if !plainValue(k, v) {
				return Email{}, false
			}
		}
	}
	if to == 0 {
		return Email{}, false
	}
	slices.Sort(e.Recipients)
	e.Recipients = slices.Compact(e.Recipients)
	return e, true
}

// plainValue reports a value of exactly the shape its kind has. null is an
// optional argument the model left out; text has none.
func plainValue(k kind, v any) bool {
	text, isText := v.(string)
	switch k {
	case kindSender:
		return v == nil || isText && strings.Trim(text, " ") == ""
	case kindLine:
		return isText && oneLine(text)
	case kindBody:
		return isText && !strings.ContainsFunc(text, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
		})
	case kindFiles:
		list, isList := v.([]any)
		return v == nil || isList && !slices.ContainsFunc(list, func(item any) bool { return !plainFile(item) })
	case kindTo, kindCopy, kindReplyTo, kindPrivate, kindTemplate: // Parse reads all but the last itself
	}
	return false // a template, or a name this package does not know
}

// plainFile reads one attachment: its path, or an object of fileKeys.
func plainFile(item any) bool {
	if path, isText := item.(string); isText {
		return oneLine(path)
	}
	file, isObject := item.(map[string]any)
	for name, v := range file {
		if text, isText := v.(string); !slices.Contains(fileKeys, name) || !isText || !oneLine(text) {
			return false
		}
	}
	return isObject
}

// oneLine reports text without a line break or a character the person could
// not see: a control, a direction mark, a zero-width letter. The variation
// selectors many emoji are written with are the exception.
func oneLine(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		if r == '\ufe0e' || r == '\ufe0f' {
			return false
		}
		return r == utf8.RuneError || unicode.IsControl(r) ||
			unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	})
}

// topLevel decodes a JSON object's own keys, or ok=false when it is not one
// object or names an argument twice.
func topLevel(argsJSON string) (map[string]any, bool) {
	if !utf8.ValidString(argsJSON) || !json.Valid([]byte(argsJSON)) {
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
// person choosing it would not see. The local part has letters, digits and
// . _ + - ' only: with others (% ! = ?) a mail server may read a second
// address or an encoded text in it. testdata/addresses.json has the cases, for
// the web's copy of this rule too (plainAddress in emailGrant.ts).
func Canonical(s string) (string, bool) {
	s = strings.Trim(s, " ")
	local, domain, found := strings.Cut(s, "@")
	if !found || local == "" || len(local) > 64 || len(s) > 254 ||
		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", false
	}
	for i := range len(local) {
		if c := local[i]; !isAlnum(c) && !strings.ContainsRune("._+-'", rune(c)) {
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
// mail provider's domain or a shared ending such as co.uk, which can only be
// allowed one address at a time.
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

// OwnDomains are the domains of addresses that may be allowed whole.
func OwnDomains(addresses []string) []string {
	out := []string{}
	for _, address := range addresses {
		if d := Domain(address); !slices.Contains(out, d) && !PublicDomain(d) {
			out = append(out, d)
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
