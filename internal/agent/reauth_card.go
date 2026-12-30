package agent

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/ms365mcp"
)

// ConnectorReauthEvent is the chat event behind the inline "sign in again"
// card. Fleet authors every field; nothing in it comes from the model, a tool
// result or the vendor.
const ConnectorReauthEvent = "connector.reauth_required"

// reauthNotifyBroker reports, once per server, a call that ended because the
// connection's sign-in is dead. It reads the typed error, never its text, so a
// connector cannot raise the card by wording a result like one.
type reauthNotifyBroker struct {
	inner  agentcore.MCPBroker
	notify func(server string)
}

func (b *reauthNotifyBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	text, isErr, err := b.inner.CallMCP(ctx, server, tool, args)
	var auth *mcp.CallAuthError
	if errors.As(err, &auth) && auth.Failure == mcp.CallAuthReauthRequired {
		b.notify(server)
	}
	return text, isErr, err
}

// announceReauth emits one card per connection for the rest of the turn.
func (o *RemoteMCPOverlay) announceReauth(sink EventSink, userEmail string) {
	if o == nil || sink == nil || strings.TrimSpace(userEmail) == "" {
		// Without a recipient the turn buffer would show the card to everyone
		// in a shared chat.
		return
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	o.OnReauthRequired = func(server string) {
		mu.Lock()
		first := !seen[server]
		seen[server] = true
		mu.Unlock()
		if !first {
			return
		}
		// A connection the host could not identify when the overlay opened (a
		// failed read) gets no card: there is nothing certain to say about it.
		if ref, ok := o.Conns[server]; ok {
			sink.Emit(ConnectorReauthEvent, connectorReauthPayload(ref, userEmail))
		}
	}
}

// reportSignInNeeded tells report every connector this turn goes without
// because its sign-in has expired: the ones already left out now, and any whose
// call finds out later (on top of the card announceReauth shows for that).
func (o *RemoteMCPOverlay) reportSignInNeeded(report func(names ...string)) {
	if o == nil || report == nil {
		return
	}
	for _, name := range o.Skipped {
		if o.SkipReason(name) != SkipReasonNeedsReauth {
			continue
		}
		if seat, ok := o.SkippedSeats[name]; ok && seat.Server != "" {
			name = seat.Server
		}
		report(name)
	}
	announce := o.OnReauthRequired
	o.OnReauthRequired = func(server string) {
		if announce != nil {
			announce(server)
		}
		if ref, ok := o.Conns[server]; ok {
			server = ref.displayName()
		}
		report(server)
	}
}

// displayName is what a person is told the connection is.
func (r RemoteMCPConnRef) displayName() string {
	if ms365mcp.ActiveServes(r.URL) {
		return "Microsoft 365"
	}
	return r.Name
}

// connectorReauthPayload builds the card for the user whose turn it is. Only
// the connection's owner can sign it in again, so only they get a destination:
// Settings → Connections at that connection, where the existing authenticated
// authorize route takes over. For a connection someone else shared, the card
// says so and names the product: never the owner, their account or the row.
func connectorReauthPayload(ref RemoteMCPConnRef, userEmail string) map[string]any {
	payload := map[string]any{
		"id":            uuid.NewString(),
		"connector":     ref.displayName(),
		"can_reconnect": false,
		"shared":        ref.Shared,
		// For the turn buffer, which shows the event to this user alone and
		// takes the field out.
		"user_email": userEmail,
	}
	if !ref.Shared && ref.ID != "" {
		payload["can_reconnect"] = true
		payload["reconnect_path"] = "/settings/connections?" + url.Values{"reconnect": {ref.ID}}.Encode()
	}
	return payload
}
