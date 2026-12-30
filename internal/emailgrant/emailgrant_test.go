package emailgrant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

const owner = "Owner@Agency.example"

func address(v string) Entry { return Entry{KindAddress, v} }
func domain(v string) Entry  { return Entry{KindDomain, v} }

// testdata/addresses.json is checked by the web's copy of the rule too
// (emailGrant.test.ts): an empty address is one that has no plain form.
func TestCanonical(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "addresses.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Text, Address string }
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 40 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if got, ok := Canonical(c.Text); got != c.Address || ok != (c.Address != "") {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.Text, got, ok, c.Address)
		}
	}
}

func TestParseReadsOnlyPlainEmails(t *testing.T) {
	t.Parallel()
	e, ok := Parse(`{"to_email":"Ann@Client.example, bob@client.example","cc_emails":["ann@client.example","cy@other.example"],
		"bcc":"", "reply_to":"team@agency.example","from":"","sender":null,"private":true,"subject":"Hi","content":"x","attachments":[{"path":"a"}]}`)
	if !ok || !slices.Equal(e.Recipients, []string{"ann@client.example", "bob@client.example", "cy@other.example"}) ||
		!slices.Equal(e.ReplyTo, []string{"team@agency.example"}) || !e.Private {
		t.Fatalf("Parse = %+v, %v", e, ok)
	}
	for name, args := range map[string]string{
		"not json":              `{`,
		"two objects":           `{"to":"a@b.example"}{"to":"c@d.example"}`,
		"a list":                `["a@b.example"]`,
		"null":                  `null`,
		"no recipient":          `{"subject":"x"}`,
		"only a cc":             `{"cc":"a@b.example"}`,
		"empty to":              `{"to_email":" "}`,
		"empty item":            `{"to_email":"a@b.example,"}`,
		"to twice":              `{"to":"a@b.example","to":"c@d.example"}`,
		"to in another case":    `{"to":"a@b.example","To":"c@d.example"}`,
		"unknown argument":      `{"to":"a@b.example","headers":{"Bcc":"c@d.example"}}`,
		"display name":          `{"to":"a@b.example <c@d.example>"}`,
		"semicolon":             `{"to":"a@b.example;c@d.example"}`,
		"object recipient":      `{"to":{"email":"a@b.example"}}`,
		"object in the list":    `{"to":["a@b.example",{"email":"c@d.example"}]}`,
		"nested list":           `{"to":["a@b.example",["c@d.example"]]}`,
		"number":                `{"to":1}`,
		"custom from":           `{"to":"a@b.example","from":"x@y.example"}`,
		"custom from_email":     `{"to":"a@b.example","from_email":"x@y.example"}`,
		"custom from name":      `{"to":"a@b.example","from_name":"The CEO"}`,
		"custom sender":         `{"to":"a@b.example","sender":"x@y.example"}`,
		"sender object":         `{"to":"a@b.example","from":{}}`,
		"unreadable reply-to":   `{"to":"a@b.example","reply_to":"Ann <x@y.example>"}`,
		"unreadable cc":         `{"to":"a@b.example","cc":"undisclosed"}`,
		"private as text":       `{"to":"a@b.example","private":"true"}`,
		"placeholder recipient": `{"to":"${tool:lookup.email}"}`,
	} {
		if got, ok := Parse(args); ok {
			t.Errorf("%s: read as %+v; want it refused", name, got)
		}
	}
}

// Every argument this package knows, given every value it is not meant to
// hold. The names come from the package's own list, so a new one is here by
// itself; its kind says which of the values are right for it.
func TestParseReadsOnlyTheShapeOfEachArgument(t *testing.T) {
	t.Parallel()
	const email = `"to_email":"ann@client.example","subject":"Hi","content":"Hello.\n\tBye"`
	read := func(name, value string) bool {
		base := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte("{"+email+"}"), &base); err != nil {
			t.Fatal(err)
		}
		if name == "to" {
			delete(base, "to_email")
		}
		if name != "" {
			base[name] = json.RawMessage(value)
		}
		raw, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		_, ok := Parse(string(raw))
		return ok
	}
	if !read("", "") {
		t.Fatal("the plain email is not read")
	}
	has := func(kinds ...kind) func(kind) bool {
		return func(k kind) bool { return slices.Contains(kinds, k) }
	}
	never := has()
	values := map[string]struct {
		json string
		// right are the kinds that may hold it.
		right func(kind) bool
	}{
		"a line break and a header": {`"Hi\r\nBcc: eve@evil.example"`, has(kindBody)},
		"a bare line feed":          {`"a\nb"`, has(kindBody)},
		"a tab":                     {`"a\tb"`, has(kindBody)},
		"a NUL":                     {`"a\u0000b"`, never},
		"an escape character":       {`"a\u001bb"`, never},
		"a next-line character":     {`"a\u0085b"`, never},
		"a line separator":          {`"a\u2028b"`, has(kindBody)},
		"a paragraph separator":     {`"a\u2029b"`, has(kindBody)},
		"a direction override":      {`"a\u202eb"`, has(kindBody)},
		"a zero-width space":        {`"a\u200bb"`, has(kindBody)},
		"an invisible filler":       {`"a\u3164b"`, has(kindBody)},
		"a half character":          {`"a\ud800b"`, has(kindBody)},
		"plain text":                {`"Hi there \u2764\ufe0f"`, has(kindLine, kindBody)},
		"an object":                 {`{}`, never},
		"a nested recipient":        {`{"toRecipients":["eve@evil.example"],"cc":"eve@evil.example"}`, never},
		"a list of nested ones":     {`[{"cc":"eve@evil.example"}]`, never},
		"a list of lists":           {`[["eve@evil.example"]]`, never},
		"an empty list":             {`[]`, has(kindCopy, kindReplyTo, kindFiles)},
		"a list with a line break":  {`["a\nb"]`, never},
		"a list of numbers":         {`[1]`, never},
		"a number":                  {`1`, never},
		"a yes":                     {`true`, has(kindPrivate)},
		"null":                      {`null`, has(kindCopy, kindReplyTo, kindSender, kindFiles, kindPrivate)},
		"an unknown file key":       {`[{"path":"a.pdf","bcc":"eve@evil.example"}]`, never},
		"a file key with an object": {`[{"path":{"cc":"eve@evil.example"}}]`, never},
		"a file name with a break":  {`[{"path":"a.pdf","filename":"a\r\nBcc: eve@evil.example"}]`, never},
		"a file":                    {`[{"path":"a.pdf","filename":"b.pdf","cid":"x"},"c.pdf"]`, has(kindFiles)},
	}
	for name, k := range arguments {
		for what, v := range values {
			if got := read(name, v.json); got != v.right(k) {
				t.Errorf("%s with %s: read = %v, want %v", name, what, got, v.right(k))
			}
		}
		if k == kindTemplate && read(name, `"welcome"`) {
			t.Errorf("%s: a template email was read", name)
		}
	}
	if read("", "") && read("x_unknown", `"x"`) {
		t.Error("an unknown argument was read")
	}
	for _, name := range fileKeys {
		if read("attachments", `[{"`+name+`":"a\nb"}]`) || read("attachments", `[{"`+name+`":["a"]}]`) {
			t.Errorf("attachments[].%s: read with a line break or a list", name)
		}
	}
}

// Whole domains nobody may allow: a provider's under any ending, a national
// provider's, an ending many owners share. A company's own stays possible,
// whatever its name contains.
func TestPublicDomain(t *testing.T) {
	t.Parallel()
	for domain, public := range map[string]bool{
		"kakao.com": true, "nate.com": true, "walla.co.il": true, "yandex.ua": true, "mail.ua": true,
		"seznam.cz": true, "docomo.ne.jp": true, "139.com": true, "bol.com.br": true, "terra.com.br": true,
		"alice.it": true, "ziggo.nl": true, "mynet.com": true, "bellsouth.net": true, "gmx.us": true,
		"hotmail.co.jp": true, "yahoo.com.ar": true, "yahoo.co.id": true, "outlook.kr": true, "gmail.com": true,
		"yahoo.com.sg": true, "live.com.my": true, "icloud.com": true, "mail.ee": true, "aol.de": true,
		"vip.qq.com": true, "yahoo.k12.ca.us": true,
		"co.uk": true, "com.br": true, "co.jp": true, "com": true, "github.io": true, "blogspot.com": true, "co.id": true,
		"client.example": false, "client.co.uk": false, "mail.client.com": false, "yahoo.client.com": false,
		"livenation.com": false, "gmail-client.com": false, "client.github.io": false, "mail.client.co.jp": false,
	} {
		if got := PublicDomain(domain); got != public {
			t.Errorf("PublicDomain(%q) = %v, want %v", domain, got, public)
		}
	}
}

func TestEveryRecipientMustBeCovered(t *testing.T) {
	t.Parallel()
	grants := []Entry{address("ann@client.example"), domain("partner.example")}
	for name, c := range map[string]struct {
		args string
		used []int
	}{
		"the address":               {`{"to":"ANN@client.example"}`, []int{0}},
		"the owner is always in":    {`{"to":"ann@client.example","cc":"owner@agency.example","reply_to":"owner@agency.example"}`, []int{0}},
		"anyone at the domain":      {`{"to":"x@partner.example","bcc_emails":["ann@client.example"]}`, []int{0, 1}},
		"covered reply-to":          {`{"to":"ann@client.example","reply_to":"desk@partner.example"}`, []int{0, 1}},
		"a colleague":               {`{"to":"bob@client.example"}`, nil},
		"a second recipient":        {`{"to":"ann@client.example,bob@client.example"}`, nil},
		"a Cc outside":              {`{"to":"ann@client.example","cc_emails":["bob@client.example"]}`, nil},
		"a Bcc outside":             {`{"to":"ann@client.example","bcc":"bob@client.example"}`, nil},
		"a singular Cc outside":     {`{"to":"ann@client.example","cc_email":"bob@client.example"}`, nil},
		"both To spellings":         {`{"to":"ann@client.example","to_email":"bob@client.example"}`, nil},
		"an uncovered reply-to":     {`{"to":"ann@client.example","reply_to":"bob@client.example"}`, nil},
		"a subdomain":               {`{"to":"x@mail.partner.example"}`, nil},
		"a parent domain":           {`{"to":"x@example.example"}`, nil},
		"a look-alike domain":       {`{"to":"x@partner.example.evil.example"}`, nil},
		"a prefixed domain":         {`{"to":"x@notpartner.example"}`, nil},
		"the domain in a local":     {`{"to":"partner.example@evil.example"}`, nil},
		"a tagged address":          {`{"to":"ann+x@client.example"}`, nil},
		"only the owner, no grant":  {`{"to":"owner@agency.example"}`, nil},
		"someone at owner's domain": {`{"to":"ann@client.example","cc":"other@agency.example"}`, nil},
	} {
		e, ok := Parse(c.args)
		if !ok {
			t.Fatalf("%s: not read", name)
		}
		used, ok := e.CoveredBy(grants, owner)
		if ok != (c.used != nil) || !slices.Equal(used, c.used) {
			t.Errorf("%s: CoveredBy = %v, %v; want %v", name, used, ok, c.used)
		}
	}
	if _, ok := (Email{Recipients: []string{"a@gmail.com"}}).CoveredBy([]Entry{domain("gmail.com")}, owner); ok {
		t.Error("a stored public domain covered an address")
	}
	if _, ok := (Email{Recipients: []string{"a@b.example"}}).CoveredBy([]Entry{{"any", "a@b.example"}}, owner); ok {
		t.Error("an unknown kind covered an address")
	}
}

func TestChoiceNamesOnlyThisEmailsRecipients(t *testing.T) {
	t.Parallel()
	e, _ := Parse(`{"to":"ann@client.example","cc":["bob@gmail.com","owner@agency.example"]}`)
	for name, c := range map[string]struct {
		entries []Entry
		want    bool
	}{
		"both addresses":       {[]Entry{address("ann@client.example"), address("bob@gmail.com")}, true},
		"a domain and address": {[]Entry{domain("client.example"), address("bob@gmail.com")}, true},
		"nobody":               {nil, false},
		"one of two":           {[]Entry{address("ann@client.example")}, false},
		"someone else too":     {[]Entry{address("ann@client.example"), address("bob@gmail.com"), address("eve@evil.example")}, false},
		"another domain too":   {[]Entry{address("ann@client.example"), address("bob@gmail.com"), domain("evil.example")}, false},
		"a public domain":      {[]Entry{address("ann@client.example"), domain("gmail.com")}, false},
		"the owner's domain":   {[]Entry{address("ann@client.example"), address("bob@gmail.com"), domain("agency.example")}, false},
		"the same one twice":   {[]Entry{address("ann@client.example"), address("ann@client.example"), address("bob@gmail.com")}, false},
	} {
		if got := e.CheckChoice(c.entries, owner); got != c.want {
			t.Errorf("%s: CheckChoice = %v", name, got)
		}
	}
	reply, _ := Parse(`{"to":"ann@client.example","reply_to":"desk@other.example"}`)
	if reply.CheckChoice([]Entry{address("ann@client.example")}, owner) {
		t.Error("a choice that leaves the reply-to uncovered was taken")
	}
}

func TestParseEntry(t *testing.T) {
	t.Parallel()
	for _, e := range []Entry{address("ann@client.example"), domain("client.example")} {
		if got, ok := ParseEntry(e.Kind, e.Value); !ok || got != e {
			t.Errorf("ParseEntry(%v) = %v, %v", e, got, ok)
		}
	}
	for _, e := range []Entry{
		address("Ann@client.example"), address("client.example"), address(" ann@client.example"),
		domain("Client.example"), domain("gmail.com"), domain("outlook.com"), domain("example"), domain("*.client.example"),
		domain("ann@client.example"), domain("@client.example"), domain("xn--clent-l1a.example"), {"any", "client.example"}, {"", ""},
	} {
		if _, ok := ParseEntry(e.Kind, e.Value); ok {
			t.Errorf("ParseEntry took %v", e)
		}
	}
}

func TestPublicDomainsMatchTheWebList(t *testing.T) {
	t.Parallel()
	if !slices.IsSorted(PublicDomains) {
		t.Error("PublicDomains is not sorted: PublicDomain searches it")
	}
	for _, d := range PublicDomains {
		if c, ok := canonicalDomain(d); !ok || c != d {
			t.Errorf("%q is not a canonical domain", d)
		}
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app", "chat", "ui", "publicMailDomains.ts"))
	if err != nil {
		t.Fatal(err)
	}
	sets := regexp.MustCompile(`(?s)new Set\(\[(.*?)\]\)`).FindAllStringSubmatch(string(src), -1)
	want := [][]string{PublicMailNames, SharedSecondLevels, PublicDomains}
	if len(sets) != len(want) {
		t.Fatalf("publicMailDomains.ts holds %d lists, want %d", len(sets), len(want))
	}
	for n, set := range sets {
		names := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(set[1], -1)
		web := make([]string, 0, len(names))
		for _, m := range names {
			web = append(web, m[1])
		}
		if !slices.Equal(web, want[n]) {
			t.Errorf("list %d of web/src/app/chat/ui/publicMailDomains.ts differs from public_domains.go: copy it over", n+1)
		}
	}
}
