package playwrightrunner

import (
	"context"
	"errors"
	"net"
)

// HostPolicy decides whether the browser may open a connection to hostport,
// the host:port the browser asked the guard proxy for (a CONNECT tunnel's
// target, or a plain-HTTP request's host with its default port). It runs
// before the SSRF guard's dial, on every connection: the page, its
// subresources, redirects, clicks and the user's own input in a live view
// alike. With a policy set the proxy also refuses plain-HTTP requests
// (errPlainHTTPRefused). A nil policy admits every address the SSRF guard
// does. A live session keeps the policy it started with for its whole life:
// a session is never tightened or loosened later, because the browser keeps
// open connections the new rule would never see. The caller owns the rule; playwright_browser builds it from the run's network posture
// (tools.HostEgress, ADR-0126).
type HostPolicy func(hostport string) error

// hostPolicyError marks a connection the run's HostPolicy refused, so the
// proxy can name the reason instead of reporting a failed dial.
type hostPolicyError struct{ err error }

func (e *hostPolicyError) Error() string { return e.err.Error() }
func (e *hostPolicyError) Unwrap() error { return e.err }

// errPlainHTTPRefused refuses a plain-HTTP request under a HostPolicy. The
// policy is checked on host:port, after the URL's scheme is gone, so the
// guard proxy refuses cleartext requests itself, as the sandbox's egress
// proxy does: an allowlist names hosts reachable over HTTPS, and
// http://<listed-host>:443/ must not slip through as port 443.
var errPlainHTTPRefused = errors.New("plain HTTP refused: this run's network allowlist permits HTTPS only")

// policyDial returns next with policy checked first; next itself when policy
// is nil.
func policyDial(policy HostPolicy, next func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if policy == nil {
		return next
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := policy(addr); err != nil {
			return nil, &hostPolicyError{err: err}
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
