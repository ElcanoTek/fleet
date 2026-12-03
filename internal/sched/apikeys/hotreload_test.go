package apikeys

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCLIMintedKeyVisibleWithoutRestart pins the operational contract behind
// `fleet sched apikey create`: a key appended to api_keys.json by a SEPARATE
// process (here: a second Manager on the same file) authenticates against an
// already-running Manager without a restart — the lookup miss triggers a
// staleness check + reload. Found live: a freshly minted fleet_task_ key got
// 401s until the server restarted.
func TestCLIMintedKeyVisibleWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api_keys.json")

	server, err := NewManager(path, "")
	if err != nil {
		t.Fatal(err)
	}
	// Sanity: garbage never validates and must not spin the file.
	if _, _, ok := server.LookupKeyMeta("fleet_task_garbage"); ok {
		t.Fatal("garbage key validated")
	}

	// A second Manager = the CLI process minting a key into the same file.
	cli, err := NewManager(path, "")
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := cli.CreateTypedKey(context.Background(), "ci-bot", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// mtime granularity can be 1s on some filesystems. Push the file's mtime
	// strictly past what the server loaded so the CLI write is visible without
	// waiting out that tick.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}

	if _, _, ok := server.LookupKeyMeta(raw); !ok {
		t.Error("LookupKeyMeta: CLI-minted key invisible to the running manager")
	}
	if kt, _, ok := server.LookupKeyType(raw); !ok || kt != KeyTypeTask {
		t.Errorf("LookupKeyType: ok=%v type=%q", ok, kt)
	}
	if valid, key, msg := server.ValidateKey(context.Background(), raw, nil, nil, nil); !valid {
		t.Errorf("ValidateKey: %s", msg)
	} else if key.Name != "ci-bot" {
		t.Errorf("key name %q", key.Name)
	}

	// A revoked-in-memory key must NOT be resurrected by a later refresh.
	if err := server.RevokeKey(context.Background(), func() string {
		id, _, _ := server.LookupKeyMeta(raw)
		return id
	}()); err != nil {
		t.Fatal(err)
	}
	if valid, _, _ := server.ValidateKey(context.Background(), raw, nil, nil, nil); valid {
		t.Error("revoked key still validates")
	}

	// An unchanged file on a miss = no reload storm (mtime check only).
	if _, _, ok := server.LookupKeyMeta("fleet_task_alsogarbage"); ok {
		t.Fatal("garbage validated after refresh")
	}
}

// TestKeyNamesSeesOtherProcessWrites pins KeyNames, the id → name snapshot the
// usage report and budgets table label key rows with (#2105 QA): it syncs
// from disk like every other read, so a key minted or deleted by another
// process (the CLI) is named or gone without a restart.
func TestKeyNamesSeesOtherProcessWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api_keys.json")
	server, err := NewManager(path, "")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := NewManager(path, "")
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := cli.CreateTypedKey(context.Background(), "ci-bot", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	bump := func(d time.Duration) {
		t.Helper()
		future := time.Now().Add(d)
		if err := os.Chtimes(path, future, future); err != nil {
			t.Fatal(err)
		}
	}
	bump(2 * time.Second)
	if got := server.KeyNames(); got[key.KeyID] != "ci-bot" || len(got) != 1 {
		t.Fatalf("KeyNames after a CLI create = %v, want only %s → ci-bot", got, key.KeyID)
	}
	if err := cli.DeleteKey(context.Background(), key.KeyID); err != nil {
		t.Fatal(err)
	}
	bump(4 * time.Second)
	if got := server.KeyNames(); len(got) != 0 {
		t.Fatalf("KeyNames after a CLI delete = %v, want empty", got)
	}
}
