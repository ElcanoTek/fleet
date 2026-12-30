package notify

import (
	"bufio"
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP is a minimal in-process SMTP server: enough of RFC 5321 for
// deliver (net/smtp.Client) without auth or STARTTLS. It records each delivered
// message's envelope and data.
type fakeSMTP struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs []fakeSMTPMessage
}

type fakeSMTPMessage struct {
	from string
	rcpt []string
	data string
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeSMTP{ln: ln}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeSMTP) hostPort() (string, string) {
	host, port, _ := net.SplitHostPort(f.ln.Addr().String())
	return host, port
}

func (f *fakeSMTP) messages() []fakeSMTPMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSMTPMessage(nil), f.msgs...)
}

func (f *fakeSMTP) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(conn)
	}
}

func (f *fakeSMTP) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
	w("220 fake ESMTP")
	var cur fakeSMTPMessage
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			w("250 fake")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			cur = fakeSMTPMessage{from: strings.Trim(cmd[len("MAIL FROM:"):], "<> ")}
			w("250 ok")
		case strings.HasPrefix(upper, "RCPT TO:"):
			cur.rcpt = append(cur.rcpt, strings.Trim(cmd[len("RCPT TO:"):], "<> "))
			w("250 ok")
		case upper == "DATA":
			w("354 go ahead")
			var data strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				data.WriteString(l)
			}
			cur.data = data.String()
			f.mu.Lock()
			f.msgs = append(f.msgs, cur)
			f.mu.Unlock()
			w("250 queued")
		case upper == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}

// TestReplyToEmailEvent_DeliversOnlyToTheSender: an inbound-email reply goes
// over SMTP to the one sender — never the deployment-wide EmailTo list — ignores
// the On filter, and is threaded to the original message.
func TestReplyToEmailEvent_DeliversOnlyToTheSender(t *testing.T) {
	srv := newFakeSMTP(t)
	host, port := srv.hostPort()
	n := New(Config{
		SMTPHost: host, SMTPPort: port, SMTPFrom: "fleet@example.com",
		EmailTo: []string{"ops@example.com"}, On: []string{"failure"}, Retries: -1,
	})
	err := n.ReplyToEmailEvent(context.Background(), " sender@example.com ", "Weekly numbers\r\nBcc: x@evil", "All green.", "<abc@mail>")
	if err != nil {
		t.Fatalf("ReplyToEmailEvent: %v", err)
	}
	msgs := srv.messages()
	if len(msgs) != 1 {
		t.Fatalf("delivered %d messages, want 1", len(msgs))
	}
	m := msgs[0]
	if m.from != "fleet@example.com" || len(m.rcpt) != 1 || m.rcpt[0] != "sender@example.com" {
		t.Fatalf("envelope from=%q rcpt=%q, want the sender only", m.from, m.rcpt)
	}
	for _, want := range []string{
		"To: sender@example.com\r\n",
		"Subject: Re: Weekly numbers  Bcc: x@evil\r\n",
		"In-Reply-To: <abc@mail>\r\n",
		"All green.",
	} {
		if !strings.Contains(m.data, want) {
			t.Errorf("message missing %q:\n%s", want, m.data)
		}
	}
	if strings.Contains(m.data, "ops@example.com") {
		t.Error("a reply must not name the deployment-wide recipients")
	}
}

// TestSendToPerson: one plain email to one person, never the deployment-wide
// list, not marked as a reply, under a subject whose name can neither start a
// header of its own nor break it with letters outside ASCII.
func TestSendToPerson(t *testing.T) {
	srv := newFakeSMTP(t)
	host, port := srv.hostPort()
	n := New(Config{
		SMTPHost: host, SMTPPort: port, SMTPFrom: "fleet@example.com",
		EmailTo: []string{"ops@example.com"}, On: []string{"success"}, Retries: -1,
	})
	ctx := context.Background()
	if err := n.SendToPerson(ctx, " me@example.com ", "Patrol failed: Sweep\r\nBcc: x@example.com", "The run could not start."); err != nil {
		t.Fatal(err)
	}
	if err := n.SendToPerson(ctx, "me@example.com", "Patrol failed: Звіт", "b"); err != nil {
		t.Fatal(err)
	}
	msgs := srv.messages()
	if len(msgs) != 2 {
		t.Fatalf("delivered %d messages, want 2", len(msgs))
	}
	for _, m := range msgs {
		if len(m.rcpt) != 1 || m.rcpt[0] != "me@example.com" {
			t.Fatalf("envelope rcpt = %q", m.rcpt)
		}
	}
	if m := msgs[0].data; !strings.Contains(m, "Subject: Patrol failed: Sweep  Bcc: x@example.com\r\n") || !strings.Contains(m, "The run could not start.") {
		t.Errorf("message:\n%s", m)
	}
	if m := msgs[1].data; !strings.Contains(m, "Subject: =?utf-8?q?") {
		t.Errorf("subject not encoded:\n%s", m)
	}
	if err := New(Config{}).SendToPerson(ctx, "me@example.com", "s", "b"); err != nil {
		t.Errorf("with no mail server: %v", err)
	}
}

// TestNotify_EmailDeliversToTheRecipientList: the task-event email goes over
// SMTP to exactly the deployment-wide EmailTo list, as one multipart message
// carrying both the plain-text and the HTML part, under a subject whose CR/LF
// (from the task name) cannot start a header of its own.
func TestNotify_EmailDeliversToTheRecipientList(t *testing.T) {
	srv := newFakeSMTP(t)
	host, port := srv.hostPort()
	n := New(Config{
		SMTPHost: host, SMTPPort: port, SMTPFrom: "fleet@example.com",
		EmailTo: []string{"ops@example.com", "lead@example.com"}, On: []string{"failure"}, Retries: -1,
	})
	ev := sampleEvent()
	ev.Status = StatusFailure
	ev.Name = "nightly report\r\nBcc: x@evil"
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	msgs := srv.messages()
	if len(msgs) != 1 {
		t.Fatalf("delivered %d messages, want 1", len(msgs))
	}
	m := msgs[0]
	if m.from != "fleet@example.com" || strings.Join(m.rcpt, ",") != "ops@example.com,lead@example.com" {
		t.Fatalf("envelope from=%q rcpt=%q, want the EmailTo list", m.from, m.rcpt)
	}
	for _, want := range []string{
		"To: ops@example.com, lead@example.com\r\n",
		"Subject: Fleet task failure: nightly report  Bcc: x@evil\r\n",
		"Content-Type: multipart/alternative;",
		"Content-Type: text/plain; charset=\"utf-8\"",
		"Content-Type: text/html; charset=\"utf-8\"",
		"ID: " + ev.TaskID,
	} {
		if !strings.Contains(m.data, want) {
			t.Errorf("message missing %q:\n%s", want, m.data)
		}
	}
	// The body may carry the name as written; the header block may not.
	headers, _, _ := strings.Cut(m.data, "\r\n\r\n")
	if strings.Contains(headers, "\r\nBcc:") {
		t.Errorf("the task name started a header line:\n%s", headers)
	}
}

// TestReplyToEmailEvent_RefusesACRLFRecipient: a sender address carrying CR/LF
// is refused before any connection, so it can never add an envelope command.
func TestReplyToEmailEvent_RefusesACRLFRecipient(t *testing.T) {
	srv := newFakeSMTP(t)
	host, port := srv.hostPort()
	n := New(Config{SMTPHost: host, SMTPPort: port, SMTPFrom: "fleet@example.com", Retries: -1})
	err := n.ReplyToEmailEvent(context.Background(), "sender@example.com\r\nRCPT TO:<x@evil>", "s", "body", "")
	if err == nil {
		t.Fatal("a CR/LF recipient was accepted")
	}
	if got := srv.messages(); len(got) != 0 {
		t.Fatalf("the server received %d messages, want none", len(got))
	}
}

// silentSMTP listens on loopback and accepts one connection that it holds
// open without ever sending the 220 greeting.
func silentSMTP(t *testing.T) Config {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn // hold it open, say nothing
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
		}
	})
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	return Config{SMTPHost: host, SMTPPort: port, SMTPFrom: "fleet@example.com"}
}

// TestDeliver_SilentServerHonoursDeadline: a server that accepts the TCP
// connection but never sends its 220 greeting used to strand smtp.SendMail on
// a detached goroutine (#2017). deliver must return when the attempt's
// deadline passes and leave no goroutine behind.
func TestDeliver_SilentServerHonoursDeadline(t *testing.T) {
	before := runtime.NumGoroutine()
	cfg := silentSMTP(t)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := deliver(ctx, cfg, []string{"ops@example.com"}, []byte("Subject: x\r\n\r\nbody\r\n"))
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("deliver took %v against a silent server; want ~200ms", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}

	// deliver runs on the caller's goroutine; nothing it started may outlive
	// it. Only the fake server's accept goroutine (already returned once it
	// accepted) may have existed; allow the scheduler a moment to retire it.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines: %d after deliver, %d before — deliver leaked one", n, before)
	}
}

// TestDeliver_CancelUnblocks: a cancel (not just a deadline) ends a stalled
// attempt promptly.
func TestDeliver_CancelUnblocks(t *testing.T) {
	cfg := silentSMTP(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	err := deliver(ctx, cfg, []string{"ops@example.com"}, []byte("x"))
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("deliver took %v after cancel", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
