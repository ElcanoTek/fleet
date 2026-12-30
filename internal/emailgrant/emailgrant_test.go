package emailgrant

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const owner = "Owner@Agency.example"

func address(v string) Entry { return Entry{KindAddress, v} }
func domain(v string) Entry  { return Entry{KindDomain, v} }

func TestCanonical(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"ann@client.example":                        "ann@client.example",
		" Ann.B+x@CLIENT.example ":                  "ann.b+x@client.example",
		"o'neil@mail.client.co.uk":                  "o'neil@mail.client.co.uk",
		"a@b-c.example":                             "a@b-c.example",
		"ann@client.example.":                       "",
		"Ann <ann@client.example>":                  "",
		"<ann@client.example>":                      "",
		`"ann"@client.example`:                      "",
		"ann@client.example(x)":                     "",
		"ann@@client.example":                       "",
		"ann@evil.example@client.x":                 "",
		"ann client@x.example":                      "",
		"ann@client":                                "",
		"ann@.example":                              "",
		"ann@client..example":                       "",
		"ann@-client.example":                       "",
		"ann@[192.0.2.1]":                           "",
		"ann@192.0.2.1":                             "",
		"ann@xn--clent-l1a.example":                 "",
		"ann@cliеnt.example":                        "", // Cyrillic е
		"änn@client.example":                        "",
		"ann@client.example\n":                      "",
		"ann@client.example\u200b":                  "",
		"\tann@client.example":                      "",
		".ann@client.example":                       "",
		"a..b@client.example":                       "",
		"mailto:ann@client.example":                 "",
		"@client.example":                           "",
		"ann":                                       "",
		"":                                          "",
		strings.Repeat("a", 65) + "@client.example": "",
	} {
		got, ok := Canonical(in)
		if got != want || ok != (want != "") {
			t.Errorf("Canonical(%q) = %q, %v; want %q", in, got, ok, want)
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
	names := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	web := make([]string, 0, len(names))
	for _, m := range names {
		web = append(web, m[1])
	}
	if !slices.Equal(web, PublicDomains) {
		t.Error("web/src/app/chat/ui/publicMailDomains.ts differs from PublicDomains: copy the list over")
	}
}
