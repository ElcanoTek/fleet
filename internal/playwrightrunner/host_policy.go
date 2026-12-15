package playwrightrunner

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
)

// HostPolicy decides whether the browser may open a connection to hostport,
// the host:port the browser asked the guard proxy for (a CONNECT tunnel's
// target, or a plain-HTTP request's host with its default port). It runs
// before the SSRF guard's dial, on every connection: the page, its
// subresources, redirects, clicks and the user's own input in a live view
// alike. A nil policy admits every address the SSRF guard does. The caller
// owns the rule; playwright_browser builds it from the run's network posture
// (tools.HostEgress, ADR-0126).
type HostPolicy func(hostport string) error

// hostPolicyError marks a connection the run's HostPolicy refused, so the
// proxy can name the reason instead of reporting a failed dial.
type hostPolicyError struct{ err error }

func (e *hostPolicyError) Error() string { return e.err.Error() }
func (e *hostPolicyError) Unwrap() error { return e.err }

// hostPolicyGate is the HostPolicy one guard proxy enforces. A live session
// keeps its gate, so a later call made under a restricted posture can hold
// the session's browser to it from then on (LiveSession.RestrictHosts).
type hostPolicyGate struct {
	policy atomic.Pointer[HostPolicy]
}

func newHostPolicyGate(p HostPolicy) *hostPolicyGate {
	g := &hostPolicyGate{}
	g.set(p)
	return g
}

func (g *hostPolicyGate) set(p HostPolicy) {
	if p == nil {
		return
	}
	g.policy.Store(&p)
}

// dial returns next with the gate's policy checked first.
func (g *hostPolicyGate) dial(next func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if p := g.policy.Load(); p != nil {
			if err := (*p)(addr); err != nil {
				return nil, &hostPolicyError{err: err}
			}
		}
		return next(ctx, network, addr)
	}
}

// hostPolicyRefusal returns the policy's reason when err is a HostPolicy
// refusal, else "".
func hostPolicyRefusal(err error) string {
	var pe *hostPolicyError
	if errors.As(err, &pe) {
		return pe.err.Error()
	}
	return ""
}
