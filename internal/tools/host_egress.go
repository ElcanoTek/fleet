package tools

import (
	"errors"
	"fmt"
	"net"
	neturl "net/url"
	"strings"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// HostEgress is the network posture a run's HOST-side network tools follow:
// web_fetch, download_url and playwright_browser fetch from the fleet process,
// outside the sandbox, so the sandbox's own seal (--network=none) or egress
// proxy does not reach them. Each of them is built with the run's HostEgress so
// it cannot open a channel the run's sandbox is denied (ADR-0126):
//
//   - open: no host policy beyond the SSRF guard.
//   - allowlisted: the egress proxy's rule (HTTPS, port 443, an allowlisted
//     host) on the first request and on every redirect or browser request.
//   - sealed: no outside network. web_fetch and playwright_browser are not
//     offered; download_url still resolves fleet-download:// handles (the
//     brokered connector download a sealed run depends on) and refuses any
//     other URL.
//
// The zero value is sealed, so a caller that forgets to say otherwise fails
// closed. Build one with [HostEgressFor], or [OpenHostEgress] in tests.
type HostEgress struct {
	open        bool
	allowlisted bool
	allowlist   []string
}

// OpenHostEgress is the posture of a networked sandbox in open mode.
func OpenHostEgress() HostEgress { return HostEgress{open: true} }

// HostEgressFor maps a run's sandbox posture to the host tools' posture, with
// the same inputs the sandbox take uses: sealed is the run's own seal (an
// interactive conversation in Lockdown mode, or a scheduled task without
// allow_network), and mode/allowlist are the fleet-wide network mode and its
// allowlist (sandbox.Pool.EgressDefault). Fleet-wide lockdown seals every run;
// an unset mode is open, as it is for the sandbox; an unknown mode is sealed.
func HostEgressFor(sealed bool, mode string, allowlist []string) HostEgress {
	if sealed {
		return HostEgress{}
	}
	switch mode {
	case "", sandbox.NetworkModeOpen:
		return OpenHostEgress()
	case sandbox.NetworkModeAllowlisted:
		return HostEgress{allowlisted: true, allowlist: append([]string(nil), allowlist...)}
	default:
		return HostEgress{}
	}
}

// Sealed reports whether the run has no outside network at all.
func (e HostEgress) Sealed() bool { return !e.open && !e.allowlisted }

// Restricted reports whether the run's host network is limited at all
// (sealed or allowlisted).
func (e HostEgress) Restricted() bool { return !e.open }

// errEgressSealed is the refusal for any outside URL in a sealed run.
var errEgressSealed = errors.New("this conversation or task has no network access (Lockdown mode, or a scheduled task without network egress), so it cannot reach outside addresses")

// CheckURL reports whether u may be fetched under this posture: always in
// open mode, never when sealed, and in allowlisted mode only over HTTPS on
// port 443 to an allowlisted host.
func (e HostEgress) CheckURL(u *neturl.URL) error {
	switch {
	case e.open:
		return nil
	case e.allowlisted:
		return egressURLPolicy(e.allowlist)(u)
	default:
		return fmt.Errorf("%s refused: %w", u.Redacted(), errEgressSealed)
	}
}

// urlPolicy is CheckURL as the optional per-request hook web_fetch takes:
// nil when open, so an open run keeps the plain SSRF-guarded client.
func (e HostEgress) urlPolicy() func(*neturl.URL) error {
	if e.open {
		return nil
	}
	return e.CheckURL
}

// BrowserHostPolicy is the check a host-side browser's guard proxy applies to
// every connection the browser opens, given as host:port: nil when open. It
// is the egress proxy's rule for a connection: port 443 to an allowlisted
// host. A browser asks the proxy for plain-HTTP pages on port 80, which the
// sandbox's proxy does not carry either. playwright_browser, connector_studio
// and saved browser connectors all run their Chromium under it.
func (e HostEgress) BrowserHostPolicy() playwrightrunner.HostPolicy {
	if e.open {
		return nil
	}
	list := append([]string(nil), e.allowlist...)
	allowlisted := e.allowlisted
	return func(hostport string) error {
		if !allowlisted {
			return errEgressSealed
		}
		host, port, err := net.SplitHostPort(hostport)
		if err != nil {
			return fmt.Errorf("%s refused: not a host and port", hostport)
		}
		if port != "443" {
			return fmt.Errorf("%s refused: this deployment's network allowlist permits HTTPS on port 443 only", hostport)
		}
		if !sandbox.DomainAllowed(strings.Trim(host, "[]"), list) {
			return fmt.Errorf("%s refused: the host is not on this deployment's network allowlist", host)
		}
		return nil
	}
}

// Host egress postures as they cross a process boundary (the MCP broker's
// remote scope, ADR-0127). Anything else, the empty string included, reads
// back as sealed, so a peer that does not send one fails closed.
const (
	HostEgressPostureOpen        = "open"
	HostEgressPostureAllowlisted = "allowlisted"
	HostEgressPostureSealed      = "sealed"
)

// Posture is e as plain data: one of the HostEgressPosture* names and, when
// allowlisted, the allowlist. HostEgressFromPosture reverses it.
func (e HostEgress) Posture() (posture string, allowlist []string) {
	switch {
	case e.open:
		return HostEgressPostureOpen, nil
	case e.allowlisted:
		return HostEgressPostureAllowlisted, append([]string(nil), e.allowlist...)
	default:
		return HostEgressPostureSealed, nil
	}
}

// HostEgressFromPosture rebuilds the HostEgress that Posture described. An
// unknown or empty posture is sealed.
func HostEgressFromPosture(posture string, allowlist []string) HostEgress {
	switch posture {
	case HostEgressPostureOpen:
		return OpenHostEgress()
	case HostEgressPostureAllowlisted:
		return HostEgress{allowlisted: true, allowlist: append([]string(nil), allowlist...)}
	default:
		return HostEgress{}
	}
}

// CheckBrowserTargets refuses, before any browser starts, a browser call
// whose start URL or goto step this posture would refuse: a clear error up
// front, where the guard proxy (BrowserHostPolicy) would only make the page
// fail to load. urls are the call's start URLs; only the goto steps of steps
// are read. A value that is not an absolute URL is skipped: URL validation and
// the worker reject it. Under open egress it refuses nothing.
func CheckBrowserTargets(e HostEgress, urls []string, steps []playwrightrunner.Step) error {
	if !e.Restricted() {
		return nil
	}
	targets := append([]string(nil), urls...)
	for _, st := range steps {
		if strings.EqualFold(strings.TrimSpace(st.Action), "goto") {
			targets = append(targets, st.Value, st.Selector)
		}
	}
	for _, raw := range targets {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := neturl.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue
		}
		if err := e.CheckURL(u); err != nil {
			return err
		}
	}
	return nil
}
