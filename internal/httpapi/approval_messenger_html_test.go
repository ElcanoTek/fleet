package httpapi

import (
	"strings"
	"testing"
)

func TestEmailHTMLText(t *testing.T) {
	t.Parallel()
	text, complete := emailHTMLText(`<html><head><title>x</title><style>p{color:red}</style></head><body>
<h1>Q4 plan</h1><p>Hello <b>Ann</b>,<br>see <a href="https://real.example/a">https://bank.example</a>.</p>
<ul><li>One</li><li>Two</li></ul><p style="display:none">hidden words</p>
<img src="https://img.example/x.png" alt="Chart"><table><tr><td>A</td><td>B</td></tr></table>
<!-- note --><!--[if mso]><table><tr><td><![endif]--></body></html>`)
	if !complete {
		t.Fatal("an ordinary email was called incomplete")
	}
	for _, want := range []string{"Q4 plan", "Hello Ann,\nsee https://bank.example (https://real.example/a).", "- One\n- Two", "hidden words", "[Chart https://img.example/x.png]", "A  B"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "color:red") || strings.Contains(text, "note") {
		t.Errorf("markup leaked into the text:\n%s", text)
	}
}

// Anything the text cannot show makes the whole email one to read in fleet.
func TestEmailHTMLTextSaysWhenSomethingIsMissing(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`<p>a</p><script>x()</script>`, `<form action="https://x"><input></form>`, `<iframe src="https://x"></iframe>`,
		`<svg><text>Pay here</text></svg>`, `<!--[if mso]><p>Only Outlook sees this</p><![endif]-->`,
		`<style>p::after{content:"more"}</style><p>a</p>`, `<noscript>b</noscript>`, `<object data="x">c</object>`,
		`<meta http-equiv="refresh" content="0;url=https://x">`, `<link rel="stylesheet" href="https://x">`,
	} {
		if _, complete := emailHTMLText(body); complete {
			t.Errorf("complete: %s", body)
		}
	}
}
