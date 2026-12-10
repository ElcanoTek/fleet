package apikeys

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A user key (ADR-0108) names the account it acts as on the chat API, and
// carries no Operations Center scope at all.
func TestUserKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.CreateUserKey(ctx, "cli", "  ", 0, nil, ""); err == nil {
		t.Fatal("a user key without an account was minted")
	}
	if _, _, err := m.CreateTypedKey(ctx, "cli", KeyTypeUser, nil, 0, nil, ""); err == nil {
		t.Fatal("CreateTypedKey minted a user key with no account")
	}
	key, raw, err := m.CreateUserKey(ctx, "cli", " Me@Example.com ", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if key.Type != KeyTypeUser || key.UserEmail != "me@example.com" || len(key.Permissions) != 0 {
		t.Fatalf("key = %+v", key)
	}
	if kt, _, err := ParseAPIKey(raw); err != nil || kt != KeyTypeUser {
		t.Fatalf("ParseAPIKey = %q, %v", kt, err)
	}
	ok, got, _ := m.ValidateKey(ctx, raw, nil, nil, nil)
	if !ok || got.UserEmail != "me@example.com" {
		t.Fatalf("ValidateKey = %v %+v", ok, got)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if TypeAllowsMethod(KeyTypeUser, method) {
			t.Errorf("a user key may %s a scoped-key route", method)
		}
	}
	if resp := key.ToResponse(); resp.UserEmail != "me@example.com" || resp.Type != "user" {
		t.Errorf("response = %+v", resp)
	}
	// Rotation keeps the account.
	rotated, _, err := m.RotateKey(ctx, key.KeyID, 1)
	if err != nil || rotated.UserEmail != "me@example.com" || rotated.Type != KeyTypeUser {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
}

// Deleting an account deletes the user keys that act as it — a rotated key's
// outgoing token too — and nothing else: another account's user key and keys
// that name no account stay, in this Manager and in one that shares the file.
func TestDeleteUserKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	gone, goneRaw, err := m.CreateUserKey(ctx, "cli", "gone@x.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, rotatedIn, err := m.RotateKey(ctx, gone.KeyID, 24)
	if err != nil {
		t.Fatal(err)
	}
	_, secondRaw, err := m.CreateUserKey(ctx, "acp", "GONE@x.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, stayRaw, err := m.CreateUserKey(ctx, "cli", "stay@x.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, taskRaw, err := m.CreateTypedKey(ctx, "intake", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	// As a deletion does: the keys that name no account are bound to it
	// first, then deleted with it.
	if b, err := m.BindUnboundUserKeys(ctx, "gone@x.com", "gone-id"); err != nil || b != 2 {
		t.Fatalf("BindUnboundUserKeys = %d, %v; want 2 keys", b, err)
	}
	n, err := m.DeleteUserKeys(ctx, " Gone@X.com ", "gone-id")
	if err != nil || n != 2 {
		t.Fatalf("DeleteUserKeys = %d, %v; want 2 keys", n, err)
	}
	for _, mgr := range []*Manager{m, other} {
		for name, raw := range map[string]string{"rotated-out token": goneRaw, "rotated-in token": rotatedIn, "second key": secondRaw} {
			if ok, _, _ := mgr.ValidateKey(ctx, raw, nil, nil, nil); ok {
				t.Errorf("the deleted account's %s still authenticates", name)
			}
		}
		for name, raw := range map[string]string{"another account's user key": stayRaw, "task key": taskRaw} {
			if ok, _, reason := mgr.ValidateKey(ctx, raw, nil, nil, nil); !ok {
				t.Errorf("%s was removed with the account: %s", name, reason)
			}
		}
	}
	if n, err := m.DeleteUserKeys(ctx, "gone@x.com", "gone-id"); err != nil || n != 0 {
		t.Errorf("second DeleteUserKeys = %d, %v; want 0, nil", n, err)
	}
}

// DeleteUserKeys is limited to the deleted account: a key bound to it goes,
// and the address's keys recorded as acting as no one; a key bound to a later
// account under the same address stays, and so does a key that still names
// no account (the deletion binds those first: BindUnboundUserKeys).
func TestDeleteUserKeysSparesALaterAccount(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := m.CreateBoundUserKey(ctx, "old", "back@x.com", "old-id", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	later, _, err := m.CreateBoundUserKey(ctx, "later", "back@x.com", "later-id", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	unbound, _, err := m.CreateUserKey(ctx, "legacy", "back@x.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	none, _, err := m.CreateUserKey(ctx, "none", "back@x.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RecordUserKeyAccount(ctx, none.KeyID, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := m.DeleteUserKeys(ctx, "back@x.com", "old-id"); err != nil || n != 2 {
		t.Fatalf("DeleteUserKeys = %d, %v; want the old account's key and the one acting as no one", n, err)
	}
	if m.GetKey(old.KeyID) != nil || m.GetKey(none.KeyID) != nil {
		t.Fatal("the deleted account's key, or the key acting as no one, survived")
	}
	if m.GetKey(later.KeyID) == nil || m.GetKey(unbound.KeyID) == nil {
		t.Fatalf("later %v, unbound %v; want both kept", m.GetKey(later.KeyID) != nil, m.GetKey(unbound.KeyID) != nil)
	}
}

// A deletion binds the email's unbound keys to the account being deleted
// and records the deletion, in the key file: a key still unbound — written by
// a process that missed that, or minted before it — is never bound to a
// later account under the email, at first use (RecordUserKeyAccount) or at
// boot (BindUserKeys), in this Manager or in one reading the same file. A key
// of another email binds as before.
func TestNoKeyIsBoundAcrossADeletion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, _, _ := m.CreateUserKey(ctx, "legacy", "back@x.com", 0, nil, "")
	if b, err := m.BindUnboundUserKeys(ctx, "back@x.com", "old-id"); err != nil || b != 1 {
		t.Fatalf("BindUnboundUserKeys = %d, %v; want 1", b, err)
	}
	if k := m.GetKey(legacy.KeyID); k.AccountID != "old-id" {
		t.Fatalf("the unbound key = %+v, want bound to the account being deleted", k)
	}
	// Keys another process wrote before the deletion and this one never saw
	// bound: they predate the deletion marker.
	missedFirst, _, _ := m.CreateUserKey(ctx, "missed-first", "back@x.com", 0, nil, "")
	missedBoot, _, _ := m.CreateUserKey(ctx, "missed-boot", "back@x.com", 0, nil, "")
	other, _, _ := m.CreateUserKey(ctx, "other", "other@x.com", 0, nil, "")
	m.mu.Lock()
	for _, k := range []*APIKey{missedFirst, missedBoot} {
		k.CreatedAt = time.Now().Add(-time.Hour)
	}
	if err := m.save(); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	m.mu.Unlock()
	reread, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reread.RecordUserKeyAccount(ctx, missedFirst.KeyID, "new-id"); !errors.Is(err, ErrKeyFromDeletedAccount) {
		t.Fatalf("first use as the later account: err %v, want ErrKeyFromDeletedAccount", err)
	}
	lookup := func(context.Context, string) (string, bool, error) { return "new-id", true, nil }
	if b, missing, err := reread.BindUserKeys(ctx, lookup); err != nil || b != 1 || missing != 1 {
		t.Fatalf("BindUserKeys = %d bound, %d missing, %v; want the other email's key bound and one refused", b, missing, err)
	}
	for _, id := range []string{missedFirst.KeyID, missedBoot.KeyID} {
		if k := reread.GetKey(id); k.AccountID != "" || !k.AccountMissing {
			t.Fatalf("key %s = %+v, want acting as no one", id, k)
		}
	}
	if k := reread.GetKey(other.KeyID); k.AccountID != "new-id" {
		t.Fatalf("another email's key = %+v, want bound", k)
	}
}

// A bound user key records its account at mint; one for no account is not
// minted.
func TestCreateBoundUserKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.CreateBoundUserKey(ctx, "cli", "u@x.com", " ", 0, nil, ""); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("no account id: err = %v, want ErrNoAccount", err)
	}
	if n := len(m.ListKeys()); n != 0 {
		t.Fatalf("%d keys minted without an account", n)
	}
	key, raw, err := m.CreateBoundUserKey(ctx, "cli", "U@x.com", "acct-1", 0, nil, "")
	if err != nil || key.AccountID != "acct-1" || key.UserEmail != "u@x.com" || key.AccountMissing {
		t.Fatalf("CreateBoundUserKey = %+v, %v", key, err)
	}
	reloaded, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, got, _ := reloaded.ValidateKey(ctx, raw, nil, nil, nil); !ok || got.AccountID != "acct-1" {
		t.Fatalf("the account id did not persist: %+v", got)
	}
	if err := m.RecordUserKeyAccount(ctx, key.KeyID, "acct-1"); err != nil {
		t.Errorf("recording the same account again: %v", err)
	}
	if err := m.RecordUserKeyAccount(ctx, key.KeyID, "acct-2"); err == nil {
		t.Error("a bound key was bound to another account")
	}
}

// Keys minted before keys named their account are bound once, at boot: to the
// account their email has then, or marked as having none — and a key marked
// so is not bound later, when an account appears under its email.
func TestBindUserKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	has, _, _ := m.CreateUserKey(ctx, "a", "has@x.com", 0, nil, "")
	gone, _, _ := m.CreateUserKey(ctx, "b", "gone@x.com", 0, nil, "")
	flaky, _, _ := m.CreateUserKey(ctx, "c", "flaky@x.com", 0, nil, "")
	bound, _, _ := m.CreateBoundUserKey(ctx, "d", "has@x.com", "acct-old", 0, nil, "")
	accounts := map[string]string{"has@x.com": "acct-has"}
	lookup := func(_ context.Context, email string) (string, bool, error) {
		if email == "flaky@x.com" {
			return "", false, errors.New("db down")
		}
		id, ok := accounts[email]
		return id, ok, nil
	}
	b, missing, err := m.BindUserKeys(ctx, lookup)
	if err != nil || b != 1 || missing != 1 {
		t.Fatalf("BindUserKeys = %d bound, %d missing, %v; want 1, 1", b, missing, err)
	}
	if k := m.GetKey(has.KeyID); k.AccountID != "acct-has" || k.AccountMissing {
		t.Errorf("key for an account: %+v", k)
	}
	if k := m.GetKey(gone.KeyID); k.AccountID != "" || !k.AccountMissing {
		t.Errorf("key for no account: %+v", k)
	}
	if k := m.GetKey(flaky.KeyID); k.AccountID != "" || k.AccountMissing {
		t.Errorf("a key whose lookup failed was decided: %+v", k)
	}
	if k := m.GetKey(bound.KeyID); k.AccountID != "acct-old" {
		t.Errorf("an already bound key was rebound: %+v", k)
	}
	// The address gets an account later: the key marked as having none stays so.
	accounts["gone@x.com"] = "acct-new"
	if b, missing, err := m.BindUserKeys(ctx, lookup); err != nil || b != 0 || missing != 0 {
		t.Fatalf("second BindUserKeys = %d, %d, %v; want nothing to do", b, missing, err)
	}
	if k := m.GetKey(gone.KeyID); k.AccountID != "" || !k.AccountMissing {
		t.Errorf("a key marked as having no account was bound later: %+v", k)
	}
}

// Two processes writing the key store at once (here two Managers on one file,
// as the server and a `fleet sched apikey` CLI are) lose no key: every
// read-modify-write holds the file's lock and re-reads the file under it.
func TestConcurrentWritersLoseNoKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	a, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const each = 25
	var wg sync.WaitGroup
	for _, m := range []*Manager{a, b} {
		wg.Add(1)
		go func(m *Manager) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if _, _, err := m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, ""); err != nil {
					t.Error(err)
					return
				}
			}
		}(m)
	}
	wg.Wait()
	fresh, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(fresh.ListKeys()); n != 2*each {
		t.Fatalf("%d keys in the store, want %d", n, 2*each)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

// A user key bound at mint is written once, already bound.
func TestCreateBoundUserKeyWritesOnce(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	audit := filepath.Join(dir, "audit.jsonl")
	m, err := NewManager(filepath.Join(dir, "keys.json"), audit)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.CreateBoundUserKey(ctx, "cli", "u@x.com", "acct-1", 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	if entries := m.GetAuditLog(nil, nil, nil, 0); len(entries) != 1 || entries[0]["action"] != "create_key" {
		t.Fatalf("audit = %v, want one create_key (no separate binding write)", entries)
	}
}

// Another process holding the key file's lock (a stopped CLI, say) stalls a
// write only for the bounded wait, which then fails clearly, and never stalls
// authentication.
func TestHeldFileLockBoundsWritesAndNeverBlocksValidation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	m.lockWait = 200 * time.Millisecond
	_, raw, err := m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	holder, err := os.Open(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := m.CreateTypedKey(ctx, "k2", KeyTypeTask, nil, 0, nil, ""); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("a write with the lock held elsewhere: err = %v, want ErrStoreLocked", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the write waited %v", took)
	}
	start = time.Now()
	if ok, _, reason := m.ValidateKey(ctx, raw, nil, nil, nil); !ok {
		t.Fatalf("validation with the lock held elsewhere: %s", reason)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("validation waited %v for the file lock", took)
	}
}

// The lock file is readable by every user whatever the umask, so the service
// can lock one a root-run CLI created; one that cannot be opened at all lets
// writes go on without the cross-process lock.
func TestLockFileModeAndDegradedLocking(t *testing.T) {
	ctx := context.Background()
	old := unix.Umask(0o077)
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		unix.Umask(old)
		t.Fatal(err)
	}
	_, _, err = m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, "")
	unix.Umask(old)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "keys.json.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := st.Mode().Perm(); mode != 0o644 {
		t.Errorf("lock file mode %o, want 644", mode)
	}

	if os.Geteuid() == 0 {
		t.Skip("root opens any file: the unopenable lock file cannot be made")
	}
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "keys.json.lock"), nil, 0o000); err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(filepath.Join(dir2, "keys.json"), filepath.Join(dir2, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m2.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, ""); err != nil {
		t.Fatalf("a write with an unopenable lock file: %v", err)
	}
}

// Recording "no account" on a key already recorded so is a no-op, so two
// first uses of a key whose email has no account both answer the refusal.
func TestRecordNoAccountTwice(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := m.CreateUserKey(ctx, "k", "none@x.com", 0, nil, "")
	for i := 0; i < 2; i++ {
		if err := m.RecordUserKeyAccount(ctx, key.KeyID, ""); err != nil {
			t.Fatalf("record no account (%d): %v", i+1, err)
		}
	}
	if err := m.RecordUserKeyAccount(ctx, key.KeyID, "acct-1"); err == nil {
		t.Fatal("a key recorded as having no account was bound later")
	}
}

// A write waiting for another process's lock on the key file holds nothing a
// key check needs: validation answers at once meanwhile.
func TestValidationWhileAWriterWaits(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	m.SetFileLockWait(10 * time.Second)
	holder, err := os.Open(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() {
		_, _, err := m.CreateTypedKey(ctx, "k2", KeyTypeTask, nil, 0, nil, "")
		wrote <- err
	}()
	time.Sleep(100 * time.Millisecond) // the writer is now waiting for the file lock
	for i := 0; i < 3; i++ {
		start := time.Now()
		if ok, _, reason := m.ValidateKey(ctx, raw, nil, nil, nil); !ok {
			t.Fatalf("validation while a writer waits: %s", reason)
		}
		if took := time.Since(start); took > 500*time.Millisecond {
			t.Fatalf("validation waited %v behind a waiting writer", took)
		}
		_ = m.ListKeys()
	}
	_ = unix.Flock(int(holder.Fd()), unix.LOCK_UN)
	if err := <-wrote; err != nil {
		t.Fatalf("the waiting write, once the lock was free: %v", err)
	}
}

// Using a rotated-out token past its grace retires it, and the retirement is
// saved to the file.
func TestRotatedTokenRetirementIsSaved(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	key, old, err := m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.RotateKey(ctx, key.KeyID, 0); err != nil { // no grace: past it at once
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if ok, _, reason := m.ValidateKey(ctx, old, nil, nil, nil); ok || reason != "API key has been rotated" {
		t.Fatalf("the rotated-out token: ok %v, %q", ok, reason)
	}
	fresh, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if k := fresh.GetKey(key.KeyID); k == nil || k.PreviousKeyHash != nil {
		t.Fatalf("the file still records the rotated-out token: %+v", k)
	}
}

// A bound user key whose account no longer holds the email once the key is
// saved — deleted, or replaced by a new account — is taken out again in the
// same locked section: nothing is minted, in this Manager or on disk. An
// account that still holds the email keeps its key.
func TestCreateBoundUserKeyCheckedTakesOutAKeyForAGoneAccount(t *testing.T) {
	ctx := context.Background()
	for name, lookup := range map[string]AccountLookup{
		"deleted":  func(context.Context, string) (string, bool, error) { return "", false, nil },
		"replaced": func(context.Context, string) (string, bool, error) { return "new-id", true, nil },
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "keys.json")
		m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = m.CreateBoundUserKeyChecked(ctx, "cli", "u@x.com", "old-id", lookup, 0, nil, "")
		if !errors.Is(err, ErrAccountGoneWhileMinting) {
			t.Fatalf("%s: err %v, want ErrAccountGoneWhileMinting", name, err)
		}
		reread, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if len(m.ListKeys()) != 0 || len(reread.ListKeys()) != 0 {
			t.Fatalf("%s: keys in memory %d, on disk %d; want none", name, len(m.ListKeys()), len(reread.ListKeys()))
		}
	}
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	same := func(context.Context, string) (string, bool, error) { return "old-id", true, nil }
	if key, _, err := m.CreateBoundUserKeyChecked(ctx, "cli", "u@x.com", "old-id", same, 0, nil, ""); err != nil || m.GetKey(key.KeyID) == nil {
		t.Fatalf("an account that still holds the email: key %v, err %v", key, err)
	}
}

// The key file records what was deleted, for the usage reports and the
// budgets table to tell a deleted key or account from one that never existed
// (#2105 QA): DeleteKey and DeleteUserKeys record each key_id, and an account
// deletion (BindUnboundUserKeys) its address. Another Manager on the same
// file, such as the server beside a CLI that deleted, reads both.
func TestDeletionRecords(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	m, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	kept, _, err := m.CreateTypedKey(ctx, "kept", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	dropped, _, err := m.CreateTypedKey(ctx, "dropped", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	userKey, _, err := m.CreateUserKey(ctx, "cli", "Gone@X.com", 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.DeletedKeyIDs(); len(got) != 0 {
		t.Fatalf("DeletedKeyIDs before any deletion = %v, want none", got)
	}

	if err := m.DeleteKey(ctx, dropped.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BindUnboundUserKeys(ctx, "gone@x.com", "gone-id"); err != nil {
		t.Fatal(err)
	}
	if n, err := m.DeleteUserKeys(ctx, "gone@x.com", "gone-id"); err != nil || n != 1 {
		t.Fatalf("DeleteUserKeys = %d, %v; want 1", n, err)
	}

	want := map[string]bool{dropped.KeyID: true, userKey.KeyID: true}
	for name, mgr := range map[string]*Manager{"this manager": m, "another on the file": other} {
		if got := mgr.DeletedKeyIDs(); len(got) != len(want) || !got[dropped.KeyID] || !got[userKey.KeyID] || got[kept.KeyID] {
			t.Errorf("%s: DeletedKeyIDs = %v, want %v", name, got, want)
		}
		if got := mgr.DeletedAccountEmails(); len(got) != 1 || !got["gone@x.com"] {
			t.Errorf("%s: DeletedAccountEmails = %v, want gone@x.com", name, got)
		}
	}
	// A reload from disk keeps them.
	reloaded, err := NewManager(path, filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.DeletedKeyIDs(); len(got) != 2 {
		t.Errorf("after reload DeletedKeyIDs = %v, want %v", got, want)
	}
	// Deleting a key that is not there records nothing.
	if err := m.DeleteKey(ctx, "key_never"); err == nil {
		t.Error("deleting an unknown key succeeded")
	}
	if got := m.DeletedKeyIDs(); got["key_never"] {
		t.Error("a key that never existed is recorded as deleted")
	}
}

// A deletion whose save fails records nothing: the key is still in the file.
func TestDeleteKeySaveFailureRecordsNothing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	m, err := NewManager(filepath.Join(keysDir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	k, _, err := m.CreateTypedKey(ctx, "k", KeyTypeTask, nil, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keysDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keysDir, 0o700) })
	if err := m.DeleteKey(ctx, k.KeyID); err == nil {
		t.Skip("the directory is still writable (running as root?)")
	}
	if got := m.DeletedKeyIDs(); got[k.KeyID] {
		t.Errorf("a deletion that was not saved is recorded: %v", got)
	}
	// The key is still in the file, so it is still a key, and the next write
	// that succeeds keeps it.
	if m.GetKey(k.KeyID) == nil {
		t.Fatal("the key is gone from memory after a failed delete; want it kept")
	}
	if err := os.Chmod(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.CreateTypedKey(ctx, "other", KeyTypeTask, nil, 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewManager(filepath.Join(keysDir, "keys.json"), filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.GetKey(k.KeyID) == nil {
		t.Error("the key is gone from the file after a later write: its deletion failed")
	}
}
