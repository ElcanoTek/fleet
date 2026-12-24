package agent

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/ms365mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// remoteMounter mounts an overlay's connections. Each mount is several round
// trips to a vendor (a token, initialize, tools/list), so they run
// concurrently: one slow vendor delays a turn's first token by its own time,
// not by everyone's.
//
// Everything that decides or reports is sequential, in the connections' order:
// which connection gets a slot, and the overlay's Servers, Skipped and
// ConnectFailures. The result is the one a serial mount gives, whichever
// vendor answers first, so the rendered tool list and skip notices keep the
// bytes the prompt cache needs. (The catalog itself is sorted by server name,
// mcp.Client.GetAllTools.)
type remoteMounter struct {
	resolver   RemoteMCPResolver
	client     *mcp.Client
	httpClient *http.Client
	dataPlane  *http.Client
	email      string
	sel        RemoteMCPSelection
	shadowed   map[string]bool
	overlay    *RemoteMCPOverlay

	registered int
	capLogged  bool
}

// remoteMount is one connection's network result, written by its goroutine
// and read once the wave has finished.
type remoteMount struct {
	bearer   string
	cred     *liveCredential
	tokenErr error
	mountErr error
}

// mountAll mounts conns in waves. A wave takes the next connections in order,
// as many as there are free slots, because only a connection that mounted
// keeps its slot: when one fails, the next in line gets it.
func (m *remoteMounter) mountAll(ctx context.Context, conns []RemoteMCPConn) {
	for len(conns) > 0 {
		n, mounts := m.planWave(conns)
		var wg sync.WaitGroup
		for i, mount := range mounts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer safe.RecoverContext(ctx, "remote-mcp.mount", func(any) {
					mount.mountErr = errors.New("mount panicked")
				})
				m.mount(ctx, conns[i], mount)
			}()
		}
		wg.Wait()
		for i := range n {
			m.settle(ctx, conns[i], mounts[i])
		}
		conns = conns[n:]
	}
}

// planWave returns how many of conns the next wave settles, and the ones among
// them to mount, by index. With no free slot it settles all that is left.
func (m *remoteMounter) planWave(conns []RemoteMCPConn) (int, map[int]*remoteMount) {
	free := maxOverlayServers - m.registered
	mounts := make(map[int]*remoteMount, max(free, 0))
	if free <= 0 {
		return len(conns), mounts
	}
	names := make(map[string]bool, free)
	for i, conn := range conns {
		if m.collides(conn) || conn.NeedsReauth {
			continue
		}
		regName := agentcore.RegisteredMCPName(conn.Name, conn.Account)
		if len(mounts) == free || names[regName] {
			// Two connections that reduce to one registration name replace
			// each other in the client: a wave of its own keeps the later one
			// winning.
			return i, mounts
		}
		names[regName] = true
		mounts[i] = &remoteMount{}
	}
	return len(conns), mounts
}

func (m *remoteMounter) collides(conn RemoteMCPConn) bool {
	return m.shadowed[conn.Name] || m.shadowed[agentcore.RegisteredMCPName(conn.Name, conn.Account)]
}

// mount does one connection's network work. It runs concurrently with others:
// it may touch only its own result and the client, which locks itself.
func (m *remoteMounter) mount(ctx context.Context, conn RemoteMCPConn, out *remoteMount) {
	regName := agentcore.RegisteredMCPName(conn.Name, conn.Account)
	out.bearer, out.tokenErr = m.resolver.AcquireTokenByID(ctx, m.email, conn.ID)
	if out.tokenErr != nil {
		return
	}
	bearer := out.bearer
	if isCustomRemoteTransport(conn.Transport) {
		out.mountErr = mountCustomRemoteConnector(m.client, regName, conn, bearer, m.httpClient, m.sel.Egress)
		return
	}
	opts := mcp.HTTPServerOptions{HTTPClient: m.dataPlane}
	if bearer != "" {
		renewer, renews := m.resolver.(RemoteMCPCredentialRenewer)
		switch {
		case conn.AuthQuery != "":
			// Query-authenticated vendor: attach the key in the transport so
			// the registered URL (and every log/error that embeds it) stays
			// credential-free.
			opts.HTTPClient = mcp.WithQueryParam(m.dataPlane, conn.AuthQuery, bearer)
		case conn.AuthHeader != "":
			// api_key connection with a vendor-specific header: the key
			// under that header, behind the entry's scheme prefix when it
			// declares one ("Token token="), else raw — never Bearer.
			opts.Headers = map[string]string{conn.AuthHeader: conn.AuthPrefix + bearer}
		case renews && ms365mcp.ActiveServes(conn.URL):
			// The built-in Microsoft 365 connector finds out about a dead
			// token at call time, so its bearer can be renewed in place
			// (remote_mcp_call_auth.go).
			out.cred = newLiveCredential(renewer, m.email, regName, conn.ID, bearer)
			opts.HTTPClient = out.cred.client(m.dataPlane)
		default:
			opts.Headers = map[string]string{"Authorization": "Bearer " + bearer}
		}
	}
	// A scheduled run (ctx marked mcp.WithConnectRetry) retries a fast,
	// transient mount failure a few seconds apart, within the run's retry
	// budget, before skipping the connection; an interactive turn attempts
	// it once.
	out.mountErr = mcp.RetryTransientConnect(ctx, regName, func(attemptCtx context.Context) error {
		mountCtx, cancel := context.WithTimeout(attemptCtx, remoteMCPMountTimeout)
		defer cancel()
		return m.client.AddHTTPServerWithOptions(mountCtx, regName, conn.URL, opts)
	})
}

func isCustomRemoteTransport(transport string) bool {
	return transport == "http_tools" || transport == "playwright"
}

// settle records one connection's outcome on the overlay. mount is nil for a
// connection the wave did not dial: one that cannot be mounted, or one past
// the cap.
func (m *remoteMounter) settle(ctx context.Context, conn RemoteMCPConn, mount *remoteMount) {
	regName := agentcore.RegisteredMCPName(conn.Name, conn.Account)
	if m.collides(conn) {
		// A collision never takes a slot, so it is checked before the cap:
		// past the cap it would otherwise be reported as a connector the
		// user could free a slot for, which it can never use.
		logging.From(ctx).Warn("remote-mcp: skipping remote server — name collides with a built-in server", "reg_name", regName)
		return
	}
	if conn.NeedsReauth {
		// Unauthenticated row (login_required / needs_reauth): record as
		// skipped when the run explicitly asked for it (interactive opt-in
		// or a scheduled task's mcp_selection pin) so it neither takes a
		// slot nor fails the pin check as an unknown server. For unpinned
		// scheduled runs (RemoteMCPAllConnected without a pin for this
		// name), ignore it silently so unrelated background tasks do not
		// receive a skip notice for a connector they never requested.
		if m.sel.Filter || m.sel.namesServer(conn.Name) {
			logging.From(ctx).Warn("remote-mcp: skipping server — sign-in required", "reg_name", regName, "user", m.email)
			m.overlay.skipConn(conn, SkipReasonNeedsReauth)
		}
		return
	}
	if mount == nil {
		// Past the cap: record every one (the notice names them, and a
		// pinned name here is "left out", not "unknown"), log once.
		if !m.capLogged {
			logging.From(ctx).Warn("remote-mcp: overlay cap reached — skipping this and every further server", "max_servers", maxOverlayServers, "user", m.email, "reg_name", regName)
			m.capLogged = true
		}
		m.overlay.skipConn(conn, SkipReasonOverlayCap)
		return
	}
	if conn.Owner != "" {
		// Attribution for shared connections: the run belongs to email, but
		// tool calls authenticate with the OWNER's token host-side.
		logging.From(ctx).Info("remote-mcp: run uses a shared server", "user", m.email, "reg_name", regName, "owner", conn.Owner)
	}
	if mount.tokenErr != nil {
		// needs-reauth / refresh failure: skip this server, keep the rest, and
		// record it so the caller can tell the owner.
		logging.From(ctx).Warn("remote-mcp: skipping server — token unavailable", "reg_name", regName, "user", m.email)
		m.overlay.skipConn(conn, tokenSkipReason(mount.tokenErr))
		return
	}
	if mount.mountErr != nil {
		m.settleFailed(ctx, conn, regName, mount)
		return
	}
	m.overlay.Servers[regName] = true
	m.overlay.Seats[regName] = agentcore.MCPChoice{Server: conn.Name, Account: conn.Account}
	m.overlay.Conns[regName] = conn.ConnRef()
	if mount.cred != nil {
		m.overlay.credentials[regName] = mount.cred
	}
	m.registered++
}

func (m *remoteMounter) settleFailed(ctx context.Context, conn RemoteMCPConn, regName string, mount *remoteMount) {
	reason := connectFailureReason(mount.bearer, mount.mountErr)
	if isCustomRemoteTransport(conn.Transport) {
		logging.From(ctx).Warn("remote-mcp: skipping custom connector", "reg_name", regName, "user", m.email, "reason", reason)
		m.overlay.skipConn(conn, SkipReasonUnknown)
		return
	}
	// The reason matters: a 401 from the vendor (dead token, revoked
	// grant, org approval pending), a TLS or DNS failure and a handshake
	// timeout each want a different operator action, and a value-free
	// "failed to connect" left the GitHub verification in #1006 blind
	// to which one it was. The wire to the parent still carries only the
	// public name — this stays a host-side log line.
	logging.From(ctx).Warn("remote-mcp: skipping server — failed to connect", "reg_name", regName, "user", m.email, "reason", reason)
	m.overlay.skipConn(conn, connectSkipReason(mount.mountErr))
	failure := agentcore.NewMCPConnectFailure(regName, mount.mountErr)
	// The summary never quotes a URL or body, but a vendor's own
	// JSON-RPC message is quoted: mask the credential that rode the
	// request in case the vendor echoed it.
	failure.Detail = maskCredential(failure.Detail, mount.bearer, 1024)
	m.overlay.ConnectFailures = append(m.overlay.ConnectFailures, failure)
	recordRefusedMount(ctx, m.resolver, m.email, regName, conn, mount.mountErr)
}
