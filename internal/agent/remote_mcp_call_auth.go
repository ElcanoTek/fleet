package agent

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/connstatus"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/ms365mcp"
)

// Call-time sign-in recovery for the built-in Microsoft 365 connector
// (docs/MS365-MCP.md). That connector answers initialize and tools/list
// itself, so a token Microsoft Graph no longer accepts mounts cleanly and is
// first refused by a tools/call: the mount-time handling (recordRefusedMount)
// never sees it, and the model used to repeat the dead call for the rest of
// the turn.
//
// This runs wherever the credentialed client lives (the mcp-broker child in
// production), so no token crosses to the parent: the parent sees only a typed
// mcp.CallAuthError.

// RemoteMCPCredentialRenewer is the optional resolver seam that replaces a
// bearer the server refused at call time. remotemcp.Service implements it.
type RemoteMCPCredentialRenewer interface {
	// RenewRejectedCredential returns a bearer to use instead of rejected:
	// one another caller already renewed, or the result of one refresh. An
	// error with NeedsReauth() true means the grant is dead and the
	// connection has been marked needs_reauth.
	RenewRejectedCredential(ctx context.Context, email, serverID, rejected string) (string, error)
	// RetireRejectedCredential marks the connection needs_reauth because an
	// already renewed bearer was refused too, unless its owner has signed in
	// again meanwhile: then it returns the new bearer and marks nothing.
	RetireRejectedCredential(ctx context.Context, email, serverID, rejected string, detail connstatus.Detail) (string, error)
}

// retireTimeout bounds recording a dead sign-in. The write is detached from
// the call's cancellation: a user who presses Stop on the failing call must
// not leave the row reading "connected".
const retireTimeout = 10 * time.Second

// rejectedCredentialDetail is the status_detail of a connection whose server
// refused the stored credential, at mount or at call time.
func rejectedCredentialDetail(status int) connstatus.Detail {
	return connstatus.Detailf("the server rejected the stored credential (HTTP %d) — reconnect, or update the key, to use", status)
}

// liveCredential is one mounted connection's bearer for the life of the
// overlay. The transport reads it per request, so a renewal takes effect
// without remounting, and once it is dead nothing more is sent (the breaker).
type liveCredential struct {
	regName  string
	email    string
	serverID string
	renewer  RemoteMCPCredentialRenewer

	// renewing admits one renewal at a time. A channel, not a mutex, so a
	// waiting call still honours its own cancellation.
	renewing chan struct{}

	mu         sync.Mutex
	bearer     string
	generation int
	// renewed marks a bearer obtained because its predecessor was refused and
	// not accepted by any call since: refused as well, it ends the sign-in
	// instead of starting another refresh.
	renewed bool
	dead    bool
}

func newLiveCredential(renewer RemoteMCPCredentialRenewer, email, regName, serverID, bearer string) *liveCredential {
	return &liveCredential{
		regName: regName, email: email, serverID: serverID, renewer: renewer,
		renewing: make(chan struct{}, 1), bearer: bearer,
	}
}

// credentialUse records which generation a call's request carried.
type credentialUse struct{ generation int }

type credentialUseKey struct{}

// RoundTrip-side half: attach the current bearer to every request.
type liveCredentialTransport struct {
	inner http.RoundTripper
	cred  *liveCredential
}

func (t *liveCredentialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.cred.mu.Lock()
	bearer, generation, dead := t.cred.bearer, t.cred.generation, t.cred.dead
	t.cred.mu.Unlock()
	if dead {
		// A call that was already queued behind the one that found the
		// sign-in dead.
		return nil, t.cred.reauthRequired()
	}
	if use, ok := req.Context().Value(credentialUseKey{}).(*credentialUse); ok {
		use.generation = generation
	}
	r2 := req.Clone(req.Context()) // a RoundTripper must not modify the caller's request
	r2.Header.Set("Authorization", "Bearer "+bearer)
	return t.inner.RoundTrip(r2)
}

var errLiveCredentialRedirect = errors.New("refusing to follow a redirect with a connection's bearer")

// client is base with the live bearer attached. Like mcp.WithQueryParam it
// refuses redirects, because the transport would attach the bearer to
// whatever host the redirect names.
func (c *liveCredential) client(base *http.Client) *http.Client {
	cl := *base
	inner := cl.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	cl.Transport = &liveCredentialTransport{inner: inner, cred: c}
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return errLiveCredentialRedirect }
	return &cl
}

func (c *liveCredential) reauthRequired() error {
	return mcp.NewCallAuthError(mcp.CallAuthReauthRequired, c.regName)
}

func (c *liveCredential) isDead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dead
}

// accepted notes that the server took the bearer of this generation, so a
// later refusal of it is a new event (a token that ran out during a long run)
// and earns its own refresh.
func (c *liveCredential) accepted(generation int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation == generation {
		c.renewed = false
	}
}

// replaceRefused gets past a 401 on the bearer of the given generation. nil
// means the current bearer is one the server has not refused yet. Otherwise it
// returns the *mcp.CallAuthError the call ends with (or ctx's error).
func (c *liveCredential) replaceRefused(ctx context.Context, generation int) error {
	select {
	case c.renewing <- struct{}{}:
		defer func() { <-c.renewing }()
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.Lock()
	bearer, current, renewed, dead := c.bearer, c.generation, c.renewed, c.dead
	c.mu.Unlock()
	if dead {
		return c.reauthRequired()
	}
	if current != generation {
		return nil // another call renewed it while this one was in flight
	}

	var (
		next string
		err  error
	)
	if renewed {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retireTimeout)
		defer cancel()
		next, err = c.renewer.RetireRejectedCredential(rctx, c.email, c.serverID, bearer, rejectedCredentialDetail(http.StatusUnauthorized))
	} else {
		next, err = c.renewer.RenewRejectedCredential(ctx, c.email, c.serverID, bearer)
	}
	if err == nil && next != "" && next != bearer {
		c.mu.Lock()
		c.bearer, c.generation, c.renewed = next, c.generation+1, true
		c.mu.Unlock()
		logging.From(ctx).Info("remote-mcp: the server refused the sign-in during a call; renewed it", "reg_name", c.regName)
		return nil
	}
	if !renewed && err != nil && tokenSkipReason(err) != SkipReasonNeedsReauth {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		logging.From(ctx).Warn("remote-mcp: could not renew a refused sign-in", "reg_name", c.regName, "reason", connectFailureReason(bearer, err))
		return mcp.NewCallAuthError(mcp.CallAuthNotRenewed, c.regName)
	}
	// Dead: the renewal was refused, or the renewed bearer was. The breaker
	// opens even when the row could not be updated; this overlay's bearer is
	// refused either way.
	c.mu.Lock()
	c.dead = true
	c.mu.Unlock()
	if err != nil && tokenSkipReason(err) != SkipReasonNeedsReauth {
		logging.From(ctx).Error("remote-mcp: could not record the credential rejection", "reg_name", c.regName, "err", connectFailureReason(bearer, err))
	}
	logging.From(ctx).Warn("remote-mcp: the connection needs its owner to sign in again; refusing further calls this run", "reg_name", c.regName)
	return c.reauthRequired()
}

// callAuthBroker applies the recovery to the overlay's calls. Servers without
// a live credential pass through untouched.
type callAuthBroker struct {
	inner agentcore.MCPBroker
	creds map[string]*liveCredential
}

func (b *callAuthBroker) CallMCP(ctx context.Context, server, tool string, args map[string]any) (string, bool, error) {
	cred := b.creds[server]
	if cred == nil {
		return b.inner.CallMCP(ctx, server, tool, args)
	}
	if cred.isDead() {
		return "", false, mcp.MarkNotSent(cred.reauthRequired())
	}
	text, isErr, refused, err := b.attempt(ctx, cred, server, tool, args)
	if refused == nil {
		return text, isErr, err
	}
	if rerr := cred.replaceRefused(ctx, refused.generation); rerr != nil {
		return "", false, rerr
	}
	// Never repeat a call that can change data: it may have made some of its
	// Graph requests before the one that was refused.
	if !ms365mcp.ActiveToolReadOnly(tool) {
		return "", false, mcp.NewCallAuthError(mcp.CallAuthNotReplayed, server)
	}
	text, isErr, refused, err = b.attempt(ctx, cred, server, tool, args)
	if refused == nil {
		return text, isErr, err
	}
	if rerr := cred.replaceRefused(ctx, refused.generation); rerr != nil {
		return "", false, rerr
	}
	// The owner signed in again between the two refusals. One replay is the
	// limit, so the model may call again with the new sign-in.
	return "", false, mcp.NewCallAuthError(mcp.CallAuthNotRenewed, server)
}

// attempt makes the call once. refused is non-nil when the server refused the
// bearer (HTTP 401), and only then: a 403, a 429, a timeout or a tool error
// says nothing about the sign-in and is returned as it is.
func (b *callAuthBroker) attempt(ctx context.Context, cred *liveCredential, server, tool string, args map[string]any) (text string, isErr bool, refused *credentialUse, err error) {
	use := &credentialUse{}
	text, isErr, err = b.inner.CallMCP(context.WithValue(ctx, credentialUseKey{}, use), server, tool, args)
	if err == nil {
		cred.accepted(use.generation)
		return text, isErr, nil, nil
	}
	var auth *mcp.CallAuthError
	if errors.As(err, &auth) {
		return "", false, nil, mcp.MarkNotSent(auth) // the transport's breaker: nothing was sent
	}
	var hs *mcp.HTTPStatusError
	if errors.As(err, &hs) && hs.Unauthorized() {
		return "", false, use, err
	}
	return text, isErr, nil, err
}
