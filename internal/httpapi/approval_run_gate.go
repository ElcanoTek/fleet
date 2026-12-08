package httpapi

import (
	"context"
	"strings"
	"sync"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// DrainApprovalRuns stops admitting approved executions and blocks until
// every one already admitted has recorded its outcome, or ctx (the shutdown
// grace) fires; it reports which. From its first call on, a new approve POST
// is refused before its claim, so the card stays pending. An execution cut
// off by the process exit leaves its sentinel standing, and the next boot's
// RecoverStrandedApprovals records it as outcome unknown.
func (s *Server) DrainApprovalRuns(ctx context.Context) bool {
	return s.approvalRuns.drain(ctx)
}

// executingApprovalEntry is one approved action being executed, from just
// before its claim until its outcome, and everything recorded after it, is
// written. Every field but refs is set once, when it is registered.
type executingApprovalEntry struct {
	convID     string
	userEmail  string
	approvalID string
	ctx        context.Context
	cancel     context.CancelFunc
	// refs counts the registrations sharing the entry (guarded by the
	// registry's mu): the approve request that claims the card, the
	// execution it starts, and a concurrent request that loses the claim.
	// The entry lives until the last of them ends, so a loser ending never
	// cancels the winner's call.
	refs int
	// done is closed when the last registration ends.
	done chan struct{}
}

type executingApprovalRegistry struct {
	mu sync.Mutex
	m  map[string]*executingApprovalEntry
}

// register is admit with nothing refused.
func (r *executingApprovalRegistry) register(parent context.Context, convID, userEmail, approvalID string) context.Context {
	ctx, _ := r.admit(parent, convID, userEmail, approvalID, nil)
	return ctx
}

// admit registers one execution of approvalID, or joins the one already
// registered, and returns the context its action runs under. ok is false,
// and nothing is registered, when refuse (if set) reports true. refuse runs
// under the registry's lock, the lock stopAccountApprovals lists the
// executions under once it has closed an account's gate, so an execution
// is either refused or found, and stopped, by that listing.
func (r *executingApprovalRegistry) admit(parent context.Context, convID, userEmail, approvalID string, refuse func() bool) (_ context.Context, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refuse != nil && refuse() {
		return nil, false
	}
	if r.m == nil {
		r.m = make(map[string]*executingApprovalEntry)
	}
	if existing, ok := r.m[approvalID]; ok {
		existing.refs++
		return existing.ctx, true
	}
	ctx, cancel := context.WithCancel(parent)
	r.m[approvalID] = &executingApprovalEntry{
		convID:     strings.TrimSpace(convID),
		userEmail:  pgtext.EmailKey(userEmail),
		approvalID: approvalID,
		ctx:        ctx,
		cancel:     cancel,
		refs:       1,
		done:       make(chan struct{}),
	}
	return ctx, true
}

// unregister ends one registration of approvalID. The last one removes the
// entry, cancels its context and closes done.
func (r *executingApprovalRegistry) unregister(approvalID string) {
	r.mu.Lock()
	entry, ok := r.m[approvalID]
	if !ok {
		r.mu.Unlock()
		return
	}
	if entry.refs--; entry.refs > 0 {
		r.mu.Unlock()
		return
	}
	delete(r.m, approvalID)
	r.mu.Unlock()
	entry.cancel()
	close(entry.done)
}

// list returns the executions registered now.
func (r *executingApprovalRegistry) list() []*executingApprovalEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*executingApprovalEntry, 0, len(r.m))
	for _, e := range r.m {
		out = append(out, e)
	}
	return out
}

func (r *executingApprovalRegistry) convIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.m {
		if e.convID != "" {
			out = append(out, e.convID)
		}
	}
	return out
}

func (r *executingApprovalRegistry) cancelUnauthorized(convID, ownerEmail string, allowed map[string]bool, stops *approvalStopRegistry) []string {
	ownerKey := pgtext.EmailKey(ownerEmail)
	r.mu.Lock()
	var toCancel []*executingApprovalEntry
	for _, e := range r.m {
		if convID != "" && e.convID != convID {
			continue
		}
		if e.userEmail == "" || e.userEmail == ownerKey || allowed[e.userEmail] {
			continue
		}
		toCancel = append(toCancel, e)
	}
	r.mu.Unlock()
	senders := make([]string, 0, len(toCancel))
	for _, e := range toCancel {
		senders = append(senders, e.userEmail)
	}
	stopExecutingApprovals(toCancel, stops)
	return senders
}

// stopExecutingApprovals stops each of entries: it closes the stop signal of
// a call of a tool in critical_tool_stop (approval_stop.go), so its server
// is asked to stop it, and cancels the context its action runs under.
func stopExecutingApprovals(entries []*executingApprovalEntry, stops *approvalStopRegistry) {
	for _, e := range entries {
		if stops != nil {
			stops.mu.Lock()
			h := stops.m[e.approvalID]
			stops.mu.Unlock()
			if h != nil {
				h.stop()
			}
		}
		e.cancel()
	}
}

// approvalRunGate admits and counts approved executions for the shutdown
// drain. A sync.WaitGroup cannot do this job: an Add that races a Wait which
// has already seen zero breaks its contract, and the approve route stays
// reachable while the server drains. Admission and drain share one mutex, so
// once drain has started no execution can begin. The zero value is ready.
type approvalRunGate struct {
	mu       sync.Mutex
	active   int
	draining bool
	idle     chan struct{} // closed when draining and active reaches zero
}

// enter admits one execution, or refuses it once a drain has begun.
// Increment active before checking the filesystem drain sentinel so any updater
// that sets the sentinel after enter() succeeds is guaranteed to observe
// active > 0 on its subsequent /healthz probe.
func (g *approvalRunGate) enter() bool {
	g.mu.Lock()
	if g.draining {
		g.mu.Unlock()
		return false
	}
	g.active++
	g.mu.Unlock()
	if UpdateDrainActive() {
		g.leave()
		return false
	}
	return true
}

// leave ends one admitted execution.
func (g *approvalRunGate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.draining && g.active == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

func (g *approvalRunGate) activeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// drain refuses further admissions and waits for the admitted ones, or ctx.
func (g *approvalRunGate) drain(ctx context.Context) bool {
	g.mu.Lock()
	g.draining = true
	if g.active == 0 {
		g.mu.Unlock()
		return true
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}
