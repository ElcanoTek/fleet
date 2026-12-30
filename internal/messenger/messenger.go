// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

// Package messenger is the contract between fleet's approval cards and a chat
// app that can show one and answer it (docs/SLACK-APPROVALS.md, ADR-0137).
//
// fleet (internal/httpapi) decides what a message says, who may get it and
// what a click does. A Channel only carries: it draws a Message in the app's
// own format, proves that an inbound request really came from the app, and
// turns it into a Click or a link attempt. A Channel therefore never sees an
// approval, an account or the store, and nothing here names an app.
//
// The Channels are internal/slackapp and internal/teamsapp. They differ in how
// a request is signed (an HMAC, a bearer token), in how a person is addressed
// (an id, an id and Recipient.Address) and in how a linking code arrives (a
// slash command, a message to the bot).
package messenger

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Channel is one connected chat app.
type Channel interface {
	// Name is the app's fixed short name ("slack"): it is stored with links and
	// messages, recorded on approvals, and part of the inbound path.
	Name() string
	// Label is the app's name as people know it ("Slack").
	Label() string
	// Command is what a person types in the app to reach the bot with text
	// ("/fleet link ABCDE-FGHJK").
	Command(text string) string
	// Workspace says which workspace the configured credential belongs to. It
	// may call the app once and remembers the answer.
	Workspace(ctx context.Context) (Workspace, error)
	// Fits reports whether the app can show the whole of m. fleet offers
	// Approve only on a message that fits.
	Fits(m Message) bool
	// Send posts a private message to one person, never to a shared place.
	Send(ctx context.Context, to Recipient, m Message) (Ref, error)
	// Update replaces a sent message's content and buttons.
	Update(ctx context.Context, ref Ref, m Message) error
	// Routes are the app's inbound endpoints, mounted under
	// /webhooks/<Name>/<Route.Path>. Each handler verifies its request before
	// it calls anything on hub, and answers in the time the app allows.
	Routes(hub Hub) []Route
}

// Route is one inbound endpoint.
type Route struct {
	Path    string
	Handler http.Handler
}

// Hub is what fleet does with a verified inbound request.
type Hub interface {
	// Click takes a verified button press and returns at once; the decision is
	// made after the app has its answer. false means fleet is stopping and
	// took nothing, so the app should show the person a failure.
	Click(c Click) bool
	// Link and Unlink answer a person who wrote to the bot, with text to show
	// only to them.
	Link(ctx context.Context, a LinkAttempt) string
	Unlink(ctx context.Context, who Member) string
	// Help is the answer to anything else.
	Help() string
}

// Workspace is one installation of the app: a Slack workspace, a Teams tenant.
type Workspace struct {
	ID   string
	Name string
}

// Member is one person in one workspace, by the app's own stable ids. Name is
// for display only and never used to match anyone.
type Member struct {
	WorkspaceID string
	MemberID    string
	Name        string
	// Address is whatever else the app needs to write to this person later.
	Address string
}

// Recipient is who a message goes to.
type Recipient struct {
	WorkspaceID string
	MemberID    string
	Address     string
}

// LinkAttempt is a person presenting a linking code from inside the app.
type LinkAttempt struct {
	Member
	Code string
}

// Ref locates a sent message.
type Ref struct {
	Place     string
	MessageID string
	// AppID names the app installation that sent it, when the app says; a
	// click from another app is not an answer to it.
	AppID string
}

// Action is what a button does.
type Action string

const (
	Approve Action = "approve"
	Reject  Action = "reject"
	Open    Action = "open"
)

// Click is one verified button press.
type Click struct {
	Who Member
	Ref Ref
	// MessageID is the Message.ID the pressed button carried.
	MessageID string
	Action    Action
}

// Message is one approval card as a chat app shows it. Every string in it is
// plain text: a Channel escapes them all, so no value can become a link, a
// mention, a button or a heading.
type Message struct {
	// ID comes back, as it is, in a Click on any of the buttons.
	ID string
	// Language is the one fleet's own words in it are written in ("de").
	Language string
	// Title is one line; Notice is the same thing for a notification, without
	// any of the request's content.
	Title  string
	Notice string
	// Outcome says what became of the card, shown first and in bold. Empty
	// while it waits.
	Outcome string
	Fields  []Field
	// Notes are fleet's own remarks, shown after the fields.
	Notes   []string
	Buttons []Button
}

// Field is one named value.
type Field struct {
	Label string
	Value string
}

// Button is one action. URL is set for Open only.
type Button struct {
	Action Action
	Label  string
	URL    string
}

// ErrorKind says what a failed call means for the message.
type ErrorKind int

const (
	// Temporary: try again later (the network, the app's own trouble).
	Temporary ErrorKind = iota
	// Limited: the app asked callers to wait; Error.RetryAfter says how long.
	Limited
	// Content: the app does not accept this content; a shorter message may do.
	Content
	// Gone: this message or this person cannot be reached; trying again is
	// pointless.
	Gone
	// Setup: the credential or the app's configuration is wrong. An operator
	// has to act.
	Setup
)

// Error is a failed call to the app. Code is the app's own short error code,
// or a fixed word; it never carries content, an address or a credential, so it
// can be logged.
type Error struct {
	Kind       ErrorKind
	Code       string
	RetryAfter time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("messenger: %s", e.Code) }

// AsError returns err as an *Error; anything else is Temporary.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Kind: Temporary, Code: "unknown"}
}
