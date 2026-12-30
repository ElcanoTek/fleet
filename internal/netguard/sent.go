package netguard

import (
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// neverConnectedError is a failed request that never had a connection to go
// out on. Its text is the failure's own.
type neverConnectedError struct{ err error }

func (e *neverConnectedError) Error() string { return e.err.Error() }
func (e *neverConnectedError) Unwrap() error { return e.err }

// NeverConnected reports whether err, or an error it wraps, is a failure Do
// returned for a request that provably never left: its name did not resolve,
// its address was refused (by the peer, or by DialContext's guard), its TLS
// handshake failed, or its deadline passed before any of that was done.
func NeverConnected(err error) bool {
	var n *neverConnectedError
	return errors.As(err, &n)
}

// Do is client.Do for a request that may act on the other side, whose caller
// must know whether a failed one can have been received (NeverConnected).
//
// The test is that the transport asked for a connection and got none, on any
// hop: a redirect whose first hop was sent and whose second could not be
// dialed was received once. It is read from the transport (httptrace) and not
// from the error, whose type differs per cause (a refused dial, a DNS error,
// the guard's plain sentinel, a certificate error) and says nothing about an
// earlier hop. In doubt, a request a round tripper that reports no connection
// events lost, one lost on a reused connection, the answer is "may have been
// received".
func Do(client *http.Client, req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &neverConnectedError{err}
	}
	var asked, connected atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GetConn: func(string) { asked.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))
	resp, err := client.Do(req) // #nosec G704 — each caller validates its URL and brings its own guarded client
	if err != nil && asked.Load() && !connected.Load() {
		return nil, &neverConnectedError{err}
	}
	return resp, err
}
