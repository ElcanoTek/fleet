package main

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// bootError is the value a failed start logs as "err": the error itself, except
// for one that wraps a pgconn.ConnectError. That type carries the connection
// config, which has a Password field, so the log redactor refuses its Error()
// text and the line reads "err":{} — on a box whose database is down, missing or
// refusing the role, exactly when the operator needs the reason. pgx builds that
// text from the user, database, host and server message, never the password, and
// as a plain string it still goes through the redactor's patterns.
func bootError(err error) any {
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) {
		return err.Error()
	}
	return err
}
