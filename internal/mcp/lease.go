package mcp

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Servers that outlive one Client (docs/MCP-CONCURRENCY.md, "Process
// leasing"). The credential broker opens a Client per turn; a stdio server it
// keeps warm between the turns of one conversation is started here, attached
// to each turn's Client in turn, and closed by its owner, not by that Client.

// StartStdioServer starts and initializes a stdio server that no Client owns.
// The caller closes it.
func StartStdioServer(ctx context.Context, def ServerDef) (*Server, error) {
	if def.Command == "" {
		return nil, fmt.Errorf("mcp server %q: not a stdio server", def.Name)
	}
	server, err := buildServer(ctx, def, nil)
	if err != nil {
		return nil, wrapBuildError(err, "failed to create stdio transport", "failed to initialize server")
	}
	return server, nil
}

// AttachServer registers a server the caller owns. Close waits for the calls
// this Client has in flight on it and then forgets it, still running.
func (c *Client) AttachServer(s *Server) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.servers[s.name] = s
	if c.attached == nil {
		c.attached = map[string]bool{}
	}
	c.attached[s.name] = true
}

// detachServers removes and returns the servers this Client does not own.
func (c *Client) detachServers() []*Server {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Server, 0, len(c.attached))
	for name := range c.attached {
		out = append(out, c.servers[name])
		delete(c.servers, name)
	}
	c.attached = nil
	return out
}

// Close retires the server: it waits for the calls in flight, then ends the
// transport. Later calls are refused.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return nil
	}
	s.retired = true
	return s.transport.Close()
}

// Reusable reports whether the server can serve another turn: not retired,
// and its transport neither broken nor left with a call nobody waits for.
func (s *Server) Reusable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reusableLocked()
}

func (s *Server) reusableLocked() bool {
	if s.retired {
		return false
	}
	switch t := s.transport.(type) {
	case *StdioTransport:
		t.mu.Lock()
		defer t.mu.Unlock()
		return !t.broken
	case *muxStdioTransport:
		return t.reusable()
	}
	return true
}

// Ping returns nil when the server answers a ping within timeout. Any
// JSON-RPC answer counts, a refusal included: it proves the process is there
// and reading. A server that crashed while idle is only found this way, since
// nothing reads a serial server's stdout between calls.
func (s *Server) Ping(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := lockWithContext(ctx, &s.mu); err != nil {
		return err
	}
	defer s.mu.Unlock()
	if !s.reusableLocked() {
		return errTransportDesynced
	}
	_, err := s.transport.Call(ctx, "ping", map[string]interface{}{})
	if rpcErr := (*RPCError)(nil); errors.As(err, &rpcErr) {
		return nil
	}
	return err
}
