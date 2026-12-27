package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// connectErrorHolder is a self-marshalling value over a connection error: its
// own code picks the JSON form, so it must keep failing closed.
type connectErrorHolder struct{ Err *pgconn.ConnectError }

func (h connectErrorHolder) MarshalJSON() ([]byte, error) {
	return json.Marshal(h.Err.Config.Password)
}

// TestConnectErrorIsReadable — a failed Postgres connection logs why it
// failed. pgconn.ConnectError holds the whole Config, so the secret-field rule
// used to log it as {} (or "[unloggable value: …]" once wrapped): a wrong
// password or an unresolvable host stopped boot with no reason given.
func TestConnectErrorIsReadable(t *testing.T) {
	const password = "correct-horse-battery"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Port 1 on loopback: refused at once, no server needed.
	_, err := pgconn.Connect(ctx, "postgres://fleet:"+password+"@127.0.0.1:1/fleetdb?sslmode=disable")
	var ce *pgconn.ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("got %T %v, want a *pgconn.ConnectError", err, err)
	}

	for name, logged := range map[string]error{
		"bare":    ce,
		"wrapped": fmt.Errorf("ping postgres: %w", ce),
		"joined":  errors.Join(errors.New("first"), ce),
	} {
		var buf bytes.Buffer
		slog.New(newJSONHandler(&buf, slog.LevelInfo)).Error("fleet: failed", "err", logged, "all", []any{logged})
		out := buf.String()
		if n := strings.Count(out, "failed to connect to"); n != 2 || !strings.Contains(out, "database=fleetdb") {
			t.Errorf("%s: the reason is missing from the log line: %s", name, out)
		}
		if strings.Contains(out, password) {
			t.Errorf("%s: the password was logged: %s", name, out)
		}
	}

	// The exemption covers the error's own text only.
	var buf bytes.Buffer
	slog.New(newJSONHandler(&buf, slog.LevelInfo)).Error("x", "v", connectErrorHolder{ce})
	if out := buf.String(); strings.Contains(out, password) || !strings.Contains(out, "unloggable value") {
		t.Errorf("a self-marshalling holder must fail closed: %s", out)
	}
}

// secretCauseError is a connection error's cause that prints a secret-named field.
type secretCauseError struct{ Token string }

func (e secretCauseError) Error() string { return "cause " + e.Token }

// TestConnectErrorCauseStillChecked — only the Config is exempt: a cause with
// a secret-named field of its own still fails closed.
func TestConnectErrorCauseStillChecked(t *testing.T) {
	const token = "opaque-value-1234"
	cfg, err := pgconn.ParseConfig("postgres://fleet:pw@127.0.0.1:1/fleetdb?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ValidateConnect = nil
	cfg.LookupFunc = func(context.Context, string) ([]string, error) { return nil, secretCauseError{Token: token} }
	cfg.Host = "db.invalid"
	cfg.Fallbacks = nil
	_, err = pgconn.ConnectConfig(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), token) {
		t.Fatalf("setup: error %v does not carry the cause", err)
	}
	var buf bytes.Buffer
	slog.New(newJSONHandler(&buf, slog.LevelInfo)).Error("x", "err", err)
	if out := buf.String(); strings.Contains(out, token) {
		t.Errorf("the cause's secret was logged: %s", out)
	}
}
