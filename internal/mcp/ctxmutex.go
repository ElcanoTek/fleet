package mcp

import (
	"context"
	"slices"
	"sync"
)

// ctxMutex is a shared/exclusive lock whose waiters can give up. A waiter is a
// blocked channel receive, not a goroutine, so a cancelled one simply leaves
// the queue: calls queued behind a slow one and then cancelled leave nothing
// behind, however many there are. The zero value is unlocked.
//
// Lock/Unlock are the exclusive side (a serial call, a restart, a reload, a
// close); RLock/RUnlock the shared side (calls on a server that takes them
// concurrently). The queue is first come, first served: an exclusive waiter
// holds back every later shared one, so a steady stream of calls can never
// starve a reload or a close.
type ctxMutex struct {
	mu      sync.Mutex
	readers int
	writer  bool
	waiters []*ctxWaiter
}

type ctxWaiter struct {
	exclusive bool
	ready     chan struct{} // closed, under ctxMutex.mu, once the lock is held
}

func (m *ctxMutex) Lock()   { _ = m.acquire(context.Background(), true) }
func (m *ctxMutex) Unlock() { m.release(true) }

func (m *ctxMutex) RUnlock() { m.release(false) }

func (m *ctxMutex) TryLock() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.waiters) == 0 && m.takeLocked(true)
}

// downgrade turns the exclusive lock the caller holds into a shared one
// without letting another exclusive holder in between.
func (m *ctxMutex) downgrade() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.writer {
		panic("mcp: downgrade of unlocked ctxMutex")
	}
	m.writer = false
	m.readers++
	m.grantLocked()
}

// takeLocked takes the lock if its current holders allow it.
func (m *ctxMutex) takeLocked(exclusive bool) bool {
	switch {
	case m.writer, exclusive && m.readers > 0:
		return false
	case exclusive:
		m.writer = true
	default:
		m.readers++
	}
	return true
}

// grantLocked hands the lock to the waiters at the head of the queue.
func (m *ctxMutex) grantLocked() {
	for len(m.waiters) > 0 && m.takeLocked(m.waiters[0].exclusive) {
		close(m.waiters[0].ready)
		m.waiters[0] = nil
		m.waiters = m.waiters[1:]
	}
}

func (m *ctxMutex) release(exclusive bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case exclusive && m.writer:
		m.writer = false
	case !exclusive && m.readers > 0:
		m.readers--
	default:
		panic("mcp: unlock of unlocked ctxMutex")
	}
	m.grantLocked()
}

func (m *ctxMutex) acquire(ctx context.Context, exclusive bool) error {
	m.mu.Lock()
	if len(m.waiters) == 0 && m.takeLocked(exclusive) {
		m.mu.Unlock()
		return nil
	}
	w := &ctxWaiter{exclusive: exclusive, ready: make(chan struct{})}
	m.waiters = append(m.waiters, w)
	m.mu.Unlock()

	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
	}
	m.mu.Lock()
	i := slices.Index(m.waiters, w)
	if i < 0 {
		// Granted just as ctx ended: hand it straight back.
		m.mu.Unlock()
		m.release(exclusive)
		return ctx.Err()
	}
	m.waiters = slices.Delete(m.waiters, i, i+1)
	// A departed exclusive waiter may have been all that held back the
	// shared ones behind it.
	m.grantLocked()
	m.mu.Unlock()
	return ctx.Err()
}

// lockWithContext takes mu exclusively, or gives up when ctx ends first
// (returning its error and holding nothing).
func lockWithContext(ctx context.Context, mu *ctxMutex) error { return mu.acquire(ctx, true) }

// rlockWithContext is lockWithContext for the shared side.
func rlockWithContext(ctx context.Context, mu *ctxMutex) error { return mu.acquire(ctx, false) }
