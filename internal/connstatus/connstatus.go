// Package connstatus words why a hosted connection needs its user again: the
// detail Settings → Connections shows under a connection whose status says
// so (remote_mcp_servers.status_detail, such as "signed out — reconnect to
// use").
//
// The server records that detail in English and the browser translates it
// where it shows it, from the inventory of known server messages
// (web/src/app/lib/i18n/backend-messages.json). So each reason must be in
// that inventory, and this package is how that holds for a reason added
// later too: every writer of the column takes a Detail, only Detailf makes
// one with words in it, and scripts' TestBackendErrorCatalog reads the
// format of every Detailf call outside tests (internal and cmd, this package
// included) into the inventory. It fails on a format it cannot read (not a
// literal or a constant), on a verb other than %d (and %% for a percent
// sign), and on Detailf used other than as a direct call. The store writes
// a reason into the column in one statement, which takes a Detail, and
// TestConnectionStatusDetailWrites (scripts) fails on any other statement or
// migration that names the column, except to set it to the empty string or
// in a reviewed read. docs/LOCALIZATION.md.
package connstatus

import "fmt"

// Detail is a connection's status detail. The zero Detail is the empty
// detail a connected row carries; any other comes from Detailf.
type Detail struct{ text string }

// Detailf words a status detail. format is a literal (or a constant) the
// browser's message inventory reads, and its only values are numbers (%d):
// a name or another message (a vendor's own error text) stays out of it,
// both because the browser would show it untranslated and because a
// user-supplied server writes it.
func Detailf(format string, args ...any) Detail {
	return Detail{text: fmt.Sprintf(format, args...)}
}

// String is the detail as the server records it, in English.
func (d Detail) String() string { return d.text }

// IsZero reports whether d is the empty detail.
func (d Detail) IsZero() bool { return d.text == "" }
