package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
)

// Per-conversation MCP process leasing (ADR-0131, docs/MCP-CONCURRENCY.md).
//
// Every chat turn opens a scope of its own, and used to start each selected
// stdio connector cold and kill it when the turn ended. The pool keeps those
// processes warm between the turns of ONE conversation. A lease is exclusive:
// while a scope holds a process nobody else can get it, and a second scope for
// the same key starts its own.
//
// What is reused is the process, never an authorization. The pool knows
// nothing about gates: each scope builds a fresh authorizer from the bundle
// and the turn's own policy (OpenScope), and every call is checked against it
// before it can reach a leased server (ADR-0042).

const (
	defaultMCPLeaseIdleSeconds = 300
	defaultMCPLeaseMaxServers  = 24
	// mcpLeasePingTimeout bounds the health check of a warm server before a
	// turn gets it. A live one answers in milliseconds.
	mcpLeasePingTimeout = time.Second
)

// mcpLeaseKey is everything a process's reach depends on. Two scopes share a
// process, one after the other, only when all of it is equal: the
// conversation, the signed-in user, the workspace, the server (its account
// variant included, which is part of the registration name) and the catalog
// entry it was bound from (which its tools report), the exact
// credentials and command it was started with, and the bundle generation
// those came from.
type mcpLeaseKey struct {
	conversation string
	user         string
	workspace    string
	server       string
	catalog      string
	credential   [sha256.Size]byte
	generation   uint64
}

// sameSeat reports whether k and o are one conversation's, user's and
// workspace's server, whatever its credentials or generation.
func (k mcpLeaseKey) sameSeat(o mcpLeaseKey) bool {
	return k.conversation == o.conversation && k.user == o.user && k.workspace == o.workspace && k.server == o.server
}

// mcpCredentialFingerprint digests a server's whole spawn definition: its
// command line, working directory, concurrency and resolved environment, so
// a changed credential is a different lease. The digest stays in this
// process's memory; it is never logged.
func mcpCredentialFingerprint(def mcp.ServerDef) ([sha256.Size]byte, error) {
	// json.Marshal writes map keys sorted, so equal environments digest equal.
	b, err := json.Marshal([]any{def.Command, def.Args, def.Dir, mcp.EffectiveMaxConcurrentCalls(def.MaxConcurrentCalls), def.Env})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(b), nil
}

// mcpLease is one leased process. All fields but server are guarded by the
// pool's mu; server is set before the lease is handed out.
type mcpLease struct {
	key    mcpLeaseKey
	server *mcp.Server
	// doomed ends the process when its scope closes (its conversation was
	// deleted meanwhile).
	doomed   bool
	released time.Time
	timer    *time.Timer
}

type mcpLeasePool struct {
	idleFor time.Duration
	max     int

	mu         sync.Mutex
	generation uint64
	idle       map[mcpLeaseKey]*mcpLease
	active     map[*mcpLease]struct{}
	// unpingable names servers that let a ping time out. They could not be
	// told from a wedged process, so they start cold every turn rather than
	// making each one wait out the ping first.
	unpingable map[string]bool
	closed     bool

	closing sync.WaitGroup
}

// newMCPLeasePool returns nil, meaning "no leasing", when either bound is 0.
func newMCPLeasePool(idleFor time.Duration, maxServers int) *mcpLeasePool {
	if idleFor <= 0 || maxServers <= 0 {
		return nil
	}
	return &mcpLeasePool{
		idleFor: idleFor, max: maxServers,
		idle: map[mcpLeaseKey]*mcpLease{}, active: map[*mcpLease]struct{}{}, unpingable: map[string]bool{},
	}
}

func mcpLeasePoolFromEnv() (*mcpLeasePool, error) {
	idle, err := config.EnvKnobInt("FLEET_MCP_LEASE_IDLE_SECONDS", defaultMCPLeaseIdleSeconds)
	if err != nil {
		return nil, err
	}
	maxServers, err := config.EnvKnobInt("FLEET_MCP_LEASE_MAX_SERVERS", defaultMCPLeaseMaxServers)
	if err != nil {
		return nil, err
	}
	return newMCPLeasePool(time.Duration(idle)*time.Second, maxServers), nil
}

// acquire returns the warm process for key, or starts one. The caller owns
// the lease until release.
func (p *mcpLeasePool) acquire(ctx context.Context, key mcpLeaseKey, def mcp.ServerDef) (*mcpLease, error) {
	if l := p.takeIdle(key); l != nil {
		err := l.server.Ping(ctx, mcpLeasePingTimeout)
		if err == nil {
			return l, nil
		}
		p.discard(l, errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil)
		logging.From(ctx).Info("mcp lease: warm server did not answer; starting a new one", "server", key.server)
	}
	l := &mcpLease{key: key}
	p.mu.Lock()
	// Room first, so memory peaks at the cap and not one selection above it.
	p.evictToLocked(p.max - 1)
	p.active[l] = struct{}{}
	p.mu.Unlock()
	server, err := mcp.StartStdioServer(ctx, def)
	if err != nil {
		p.mu.Lock()
		delete(p.active, l)
		p.mu.Unlock()
		return nil, err
	}
	l.server = server
	return l, nil
}

// takeIdle checks out key's warm lease, and ends any for the same seat that
// key supersedes (other credentials, an older bundle).
func (p *mcpLeasePool) takeIdle(key mcpLeaseKey) *mcpLease {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, l := range p.idle {
		if k != key && k.sameSeat(key) && k.generation <= key.generation {
			p.evictLocked(l)
		}
	}
	l := p.idle[key]
	if l == nil {
		return nil
	}
	delete(p.idle, key)
	l.timer.Stop()
	p.active[l] = struct{}{}
	return l
}

// discard ends an active lease's process instead of returning it.
func (p *mcpLeasePool) discard(l *mcpLease, unpingable bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, l)
	if unpingable {
		p.unpingable[l.key.server] = true
	}
	p.closeLocked(l)
}

// release gives a lease back once its scope has no call in flight. The
// process stays warm unless something ended its usefulness: a reload, a
// deleted conversation, a crash or an abandoned call, or a second process
// already warm under the same key.
func (p *mcpLeasePool) release(l *mcpLease) {
	healthy := l.server.Reusable()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, l)
	if p.closed || l.doomed || !healthy || p.unpingable[l.key.server] ||
		l.key.generation != p.generation || p.idle[l.key] != nil {
		p.closeLocked(l)
		return
	}
	p.evictToLocked(p.max - 1)
	if len(p.idle)+len(p.active) >= p.max {
		p.closeLocked(l)
		return
	}
	l.released = time.Now()
	p.idle[l.key] = l
	l.timer = time.AfterFunc(p.idleFor, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		// The same lease may have been taken and returned since this timer
		// was set: only the timer of its latest return counts.
		if p.idle[l.key] == l && time.Since(l.released) >= p.idleFor {
			p.evictLocked(l)
		}
	})
}

// evictToLocked ends least recently used idle leases until at most n
// processes are left. Active ones are never touched.
func (p *mcpLeasePool) evictToLocked(n int) {
	for len(p.idle) > 0 && len(p.idle)+len(p.active) > n {
		var oldest *mcpLease
		for _, l := range p.idle {
			if oldest == nil || l.released.Before(oldest.released) {
				oldest = l
			}
		}
		p.evictLocked(oldest)
	}
}

func (p *mcpLeasePool) evictLocked(l *mcpLease) {
	delete(p.idle, l.key)
	l.timer.Stop()
	p.closeLocked(l)
}

// closeLocked ends the process off the caller's path: a server gets a grace
// period to exit, which no turn should wait out.
func (p *mcpLeasePool) closeLocked(l *mcpLease) {
	p.closing.Add(1)
	safe.Go("mcp.lease.close", func() {
		defer p.closing.Done()
		if err := l.server.Close(); err != nil {
			// An idle timer or another chat's turn may have ended it, so the
			// line names the lease's own conversation, not the caller's.
			ctx := logging.WithConversation(context.Background(), l.key.conversation)
			logging.From(ctx).Debug("mcp lease: server exited with an error", "server", l.key.server, "err", err)
		}
	})
}

// setGeneration ends every warm process of an earlier bundle. One in use
// finishes its turn and is ended on release.
func (p *mcpLeasePool) setGeneration(generation uint64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.generation = generation
	clear(p.unpingable)
	for _, l := range p.idle {
		p.evictLocked(l)
	}
}

// releaseConversation ends a deleted conversation's processes, those in use
// as soon as their scope closes.
func (p *mcpLeasePool) releaseConversation(id string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, l := range p.idle {
		if k.conversation == id {
			p.evictLocked(l)
		}
	}
	for l := range p.active {
		if l.key.conversation == id {
			l.doomed = true
		}
	}
}

// close ends every warm process and waits for the exits. Leases still active
// are ended as they are released.
func (p *mcpLeasePool) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	for _, l := range p.idle {
		p.evictLocked(l)
	}
	p.mu.Unlock()
	p.closing.Wait()
}

// scopeLeases is the leases one scope holds.
type scopeLeases struct {
	pool *mcpLeasePool
	key  mcpLeaseKey // server and credential are filled per server

	mu     sync.Mutex
	leases []*mcpLease
}

// start is the scope's agentcore.MCPStdioStarter.
func (s *scopeLeases) start(ctx context.Context, def mcp.ServerDef) (*mcp.Server, error) {
	key := s.key
	key.server = def.Name
	key.catalog = def.CatalogName()
	var err error
	if key.credential, err = mcpCredentialFingerprint(def); err != nil {
		return nil, fmt.Errorf("fingerprint server %q: %w", def.Name, err)
	}
	l, err := s.pool.acquire(ctx, key, def)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.leases = append(s.leases, l)
	s.mu.Unlock()
	return l.server, nil
}

// release returns the leases; the scope's client must be closed first.
func (s *scopeLeases) release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	leases := s.leases
	s.leases = nil
	s.mu.Unlock()
	for _, l := range leases {
		s.pool.release(l)
	}
}
