package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/store"
)

// A database that does not answer must say so in the fatal line (it logged
// "err":{}), without the DSN's password (#2097).
func TestBootErrorNamesAnUnreachableDatabase(t *testing.T) {
	t.Parallel()
	const pw = "placeholder-not-a-secret"
	_, err := store.Open("postgres://fleet:"+pw+"@127.0.0.1:1/fleet?sslmode=disable", store.PoolConfig{})
	if err == nil {
		t.Fatal("opened a database on port 1")
	}
	var buf bytes.Buffer
	slog.New(logging.NewHandler("json", &buf, slog.LevelInfo)).Error("fleet: failed", "err", bootError(err))
	line := buf.String()
	if !strings.Contains(line, "ping postgres") || !strings.Contains(line, "127.0.0.1:1") {
		t.Errorf("the fatal line does not name the unreachable database: %s", line)
	}
	if strings.Contains(line, pw) {
		t.Errorf("the fatal line holds the password: %s", line)
	}

	other := errors.New("some other failure")
	if got := bootError(other); got != any(other) {
		t.Errorf("bootError(%v) = %v, want the error unchanged", other, got)
	}
}
