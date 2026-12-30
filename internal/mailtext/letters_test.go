// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package mailtext

import "testing"

// Emails as an assistant writes them when nobody tells it how. refused says
// what takes Approve away from the ones that have to be approved in fleet.
var letters = []struct{ name, refused, body string }{
	{"a short answer", "", `<p>Hi Ann,</p>
<p>Thursday at 14:00 works for me. I will send the invite today.</p>
<p>Best regards,<br>Sam</p>`},
	{"meeting notes", "", `<p>Hi team,</p>
<p>Thank you for joining today. Here is what we decided:</p>
<ul>
  <li><strong>Launch date:</strong> 14 March</li>
  <li><strong>Owner:</strong> Priya</li>
  <li>Budget stays at <strong>$12,500</strong></li>
</ul>
<p>Next steps:</p>
<ol>
  <li>Sam sends the contract by Friday</li>
  <li>Ann books the room</li>
</ol>
<p>Thanks,<br>Sam</p>`},
	{"a full page", "", `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>Welcome aboard</title>
</head>
<body style="font-family: Arial, sans-serif; line-height: 1.6; color: #333333; max-width: 600px; margin: 0 auto; padding: 20px;">
  <h2 style="color: #2c3e50;">Welcome aboard, Maria!</h2>
  <p>We are glad to have you with us. Your first day is <strong>Monday, 6 January</strong>.</p>
  <p>Please read the <a href="https://intranet.example.com/handbook" style="color: #0066cc;">employee handbook</a> before you start.</p>
  <p style="margin-top: 30px;">Kind regards,<br>People team</p>
</body>
</html>`},
	{"an invoice reminder with a table", "", `<div style="font-family: Arial, sans-serif; font-size: 14px; color: #222;">
<p>Dear Mr. Novak,</p>
<p>Our records show that these invoices are still open:</p>
<table border="1" cellpadding="8" cellspacing="0" style="border-collapse: collapse;">
<thead><tr><th align="left">Invoice</th><th align="left">Due</th><th align="right">Amount</th></tr></thead>
<tbody>
<tr><td>INV-1042</td><td>1 December</td><td align="right">&euro;1,200.00</td></tr>
<tr><td>INV-1051</td><td>15 December</td><td align="right">&euro;860.50</td></tr>
</tbody>
</table>
<p>Please let us know if you have paid them already.</p>
<p>Kind regards,<br>Accounts</p>
</div>`},
	{"a report with styled cells", "", `<p>Hello,</p>
<p>Weekly numbers:</p>
<table style="border-collapse: collapse; width: 100%;">
  <tr>
    <th style="border: 1px solid #ddd; padding: 8px; text-align: left;">Channel</th>
    <th style="border: 1px solid #ddd; padding: 8px; text-align: right;">Spend</th>
    <th style="border: 1px solid #ddd; padding: 8px; text-align: right;">Clicks</th>
  </tr>
  <tr>
    <td style="border: 1px solid #ddd; padding: 8px;">Search</td>
    <td style="border: 1px solid #ddd; padding: 8px; text-align: right;">$4,310</td>
    <td style="border: 1px solid #ddd; padding: 8px; text-align: right;">9,204</td>
  </tr>
  <tr>
    <td style="border: 1px solid #ddd; padding: 8px;">Social</td>
    <td style="border: 1px solid #ddd; padding: 8px; text-align: right;">$2,050</td>
    <td style="border: 1px solid #ddd; padding: 8px; text-align: right;">3,377</td>
  </tr>
</table>
<p>Best,<br>Sam</p>`},
	{"a report with a shaded head", "a colour behind words", `<p>Weekly numbers:</p>
<table style="border-collapse: collapse;">
<tr style="background-color: #f2f2f2;"><th style="padding: 8px;">Channel</th><th style="padding: 8px;">Spend</th></tr>
<tr><td style="padding: 8px;">Search</td><td style="padding: 8px;">$4,310</td></tr>
</table>`},
	{"an apology", "", `<html>
<body>
<p>Dear Ms. Ortiz,</p>
<p>I am sorry for the delay with order <b>#88213</b>. The parcel left our warehouse this morning, and you can follow it here: <a href="https://track.example.com/88213">https://track.example.com/88213</a>.</p>
<p>We have refunded the shipping cost of <b>$14.90</b>.</p>
<p>Sincerely,<br/>
Tom Reed<br/>
Customer care</p>
</body>
</html>`},
	{"an invitation", "", `<div style="font-family: Georgia, serif; font-size: 16px;">
<h1 style="font-size: 24px; margin-bottom: 8px;">You are invited</h1>
<p>Join us for the autumn dinner.</p>
<p><strong>When:</strong> Friday, 9 October, 19:00<br>
<strong>Where:</strong> Harbour Hall, 3 Quay Street<br>
<strong>Dress:</strong> smart casual</p>
<p>Please answer by <em>1 October</em> to <a href="mailto:events@example.com">events@example.com</a>.</p>
</div>`},
	{"an invitation with a button", "a button: a colour behind words, room around a link", `<p>Join us for the autumn dinner.</p>
<p><a href="https://rsvp.example.com/42" style="display: inline-block; background: #0066cc; color: #ffffff; padding: 12px 24px; border-radius: 4px; text-decoration: none;">RSVP now</a></p>`},
	{"a project update", "", `<div style="font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; font-size: 15px; line-height: 1.5; color: #24292f;">
  <h2 style="margin: 0 0 12px;">Project update: week 12</h2>
  <h3 style="margin: 20px 0 6px;">Done</h3>
  <ul style="margin: 0; padding-left: 20px;">
    <li style="margin-bottom: 6px;">Sign-in is live for all regions</li>
    <li style="margin-bottom: 6px;">Error rate is down to 0.2%</li>
  </ul>
  <h3 style="margin: 20px 0 6px;">Next</h3>
  <ul style="margin: 0; padding-left: 20px;">
    <li style="margin-bottom: 6px;">Move billing
      <ul style="padding-left: 20px;"><li>EU first</li><li>US in April</li></ul>
    </li>
  </ul>
  <hr style="border: none; border-top: 1px solid #ddd; margin: 24px 0;">
  <p style="font-size: 13px; color: #57606a;">You get this email because you follow the project.</p>
</div>`},
	{"a quote in an answer", "", `<p>Hi Lee,</p>
<p>You wrote:</p>
<blockquote style="border-left: 3px solid #ccc; margin: 0 0 16px 0; padding-left: 12px; color: #555;">Can we move the review to next week?</blockquote>
<p>Yes, Tuesday at 10 is free. See you then.</p>
<p>Sam</p>`},
	{"a letter in cells", "", `<!DOCTYPE html>
<html>
<head><meta http-equiv="Content-Type" content="text/html; charset=UTF-8"><title>Your booking</title></head>
<body style="margin: 0; padding: 0;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
<tr><td style="padding: 24px; font-family: Helvetica, Arial, sans-serif; font-size: 16px; line-height: 1.5; color: #111;">
<h1 style="margin: 0 0 16px; font-size: 22px;">Your booking is confirmed</h1>
<p style="margin: 0 0 16px;">Check-in: 4 May, from 15:00<br>Check-out: 7 May, by 11:00</p>
<table cellpadding="6" cellspacing="0" style="width: 100%; border-collapse: collapse;">
<tr><td style="border-bottom: 1px solid #eee;">3 nights</td><td style="border-bottom: 1px solid #eee; text-align: right;">$450.00</td></tr>
<tr><td><strong>Total</strong></td><td style="text-align: right;"><strong>$450.00</strong></td></tr>
</table>
</td></tr>
</table>
</body>
</html>`},
	{"a table without room", "columns that nothing keeps apart", `<p>Prices from January:</p>
<table>
<tr><th>Plan</th><th>Price</th></tr>
<tr><td>Basic</td><td>$10</td></tr>
<tr><td>Team</td><td>$25</td></tr>
</table>`},
	{"instructions with code", "", `<p>Hi Dana,</p>
<p>To reset the test account:</p>
<ol>
<li>Open a terminal</li>
<li>Run <code>make reset</code> in the project folder</li>
<li>Sign in with the address in <code>.env.example</code></li>
</ol>
<p>Tell me if step 2 fails.</p>`},
	{"a job answer", "", `<div dir="ltr">
<div>Hi Jordan,</div>
<div><br></div>
<div>Thank you for your time on Tuesday. We would like to invite you to a second talk with Elena, our head of design.</div>
<div><br></div>
<div>Would one of these suit you?</div>
<div><ul><li>Monday, 10:00&ndash;11:00</li><li>Wednesday, 15:30&ndash;16:30</li></ul></div>
<div>Best,</div>
<div>Sam</div>
</div>`},
	{"with a signature", "", `<p>Hello Omar,</p>
<p>the signed contract is attached. The start date is now <u>1 February</u>.</p>
<div style="margin-top: 24px; padding-top: 12px; border-top: 1px solid #e0e0e0; font-size: 12px; color: #666;">
<strong>Sam Carter</strong><br>
Operations, Example Ltd<br>
<a href="tel:+15550100">+1 555 0100</a> | <a href="https://www.example.com">www.example.com</a>
</div>`},
	{"with a pale footer", "letters too light to read easily (#999)", `<p>Your export is ready: <a href="https://app.example.com/exports/7">download it</a>.</p>
<p style="font-size: 12px; color: #999;">The link works for 7 days.</p>`},
	{"in Spanish", "", `<p>Estimado Sr. Garc&iacute;a:</p>
<p>Le confirmamos la reuni&oacute;n del <strong>martes 3 de marzo</strong> a las 9:30.</p>
<p>Orden del d&iacute;a:</p>
<ol style="margin: 0 0 16px 0; padding-left: 24px;"><li>Presupuesto 2027</li><li>Contrataci&oacute;n</li></ol>
<p>Atentamente,<br>Luc&iacute;a</p>`},
	{"in Japanese", "", "<p>田中様</p>\n<p>お世話になっております。会議は3月14日（金）14時に変更になりました。</p>\n<ul>\n<li>場所：第2会議室</li>\n<li>議題：来期の予算について</li>\n</ul>\n<p>よろしくお願いいたします。<br>佐藤</p>"},
	{"with an icon in the heading", "", `<h2>🎉 We hit our goal!</h2>
<p>Thanks to all of you, the campaign raised <strong>€25,400</strong>.</p>
<p>See the <a href="https://example.org/results" target="_blank" rel="noopener">full results</a>.</p>
<p>– The fundraising team</p>`},
	{"a policy note", "", `<div style="max-width:640px;margin:0 auto;padding:24px;font-family:Verdana,Geneva,sans-serif;font-size:13px;line-height:1.7;color:#1a1a1a">
<h1 style="font-size:20px;font-weight:600;margin:0 0 12px 0">New travel policy</h1>
<p style="margin:0 0 12px 0">From <b>1 April</b>, please book trains for journeys <i>under four hours</i>.</p>
<table cellpadding="10" cellspacing="0" border="1" style="border-collapse:collapse;margin:12px 0">
<tr><th>Role</th><th>Hotel, per night</th></tr>
<tr><td>All staff</td><td>up to $180</td></tr>
<tr><td>Exceptions</td><td>ask your manager</td></tr>
</table>
<p style="margin:0">Questions? Write to <a href="mailto:travel@example.com?subject=Policy">the travel desk</a>.</p>
</div>`},
	{"a style sheet", "a style sheet", `<html><head><style>body { font-family: Arial; } .total { font-weight: bold; }</style></head><body><p class="total">Total: $90</p></body></html>`},
}

func TestLettersAsAssistantsWriteThem(t *testing.T) {
	t.Parallel()
	refused := 0
	for _, l := range letters {
		text, complete := FromHTML(l.body)
		if complete == (l.refused != "") {
			t.Errorf("%s: complete %v, refused for %q:\n%s", l.name, complete, l.refused, text)
		}
		if !complete {
			refused++
		}
	}
	if of := len(letters); refused*5 > of*2 {
		t.Errorf("%d of %d are refused", refused, of)
	}
}
