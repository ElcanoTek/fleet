package mcp

// CallAuthFailure is why a tools/call ended without a usable sign-in. Fleet
// authors all of it: the value is safe to send across the broker boundary and
// to show the model, where a vendor's own 401 text is not.
type CallAuthFailure string

const (
	// CallAuthReauthRequired: the sign-in is dead (its renewal was refused, or
	// the renewed one was refused too). Terminal for the run: only a person
	// signing in again fixes it.
	CallAuthReauthRequired CallAuthFailure = "connector_reauth_required"
	// CallAuthNotReplayed: the sign-in was renewed, but the refused call can
	// change data and may have done part of it, so fleet did not repeat it.
	CallAuthNotReplayed CallAuthFailure = "connector_call_not_replayed"
	// CallAuthNotRenewed: the sign-in was refused and could not be renewed for
	// a reason that may pass (the sign-in service did not answer).
	CallAuthNotRenewed CallAuthFailure = "connector_sign_in_not_renewed"
)

var callAuthText = map[CallAuthFailure]string{
	CallAuthReauthRequired: "the connector no longer accepts this connection's sign-in, and it could not be renewed. The connection's owner must sign in again under Settings → Connections. Do not call this connector's tools again until then: every call will be refused",
	CallAuthNotReplayed:    "the connector refused the sign-in during this call (HTTP 401). The sign-in has been renewed, but this tool can change data, so fleet did not run it again. Part of it may already have happened: check before calling it again",
	CallAuthNotRenewed:     "the connector refused the sign-in (HTTP 401), and it could not be renewed just now. This may be temporary",
}

// CallAuthError is a tools/call that failed on the connection's sign-in.
type CallAuthError struct {
	Failure CallAuthFailure
	Server  string // registration name; not part of the text
}

func (e *CallAuthError) Error() string {
	return string(e.Failure) + ": " + callAuthText[e.Failure]
}

// NewCallAuthError returns the error for failure, or nil when this build does
// not know it (a newer peer's value).
func NewCallAuthError(failure CallAuthFailure, server string) *CallAuthError {
	if _, ok := callAuthText[failure]; !ok {
		return nil
	}
	return &CallAuthError{Failure: failure, Server: server}
}
