package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"testing"
	"time"
)

// createNConvs provisions n conversations for userEmail and returns their IDs.
func createNConvs(t *testing.T, s *Store, userEmail string, n int) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		c, err := s.CreateConversation(ctx, userEmail, "", "victoria", "", false)
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		ids = append(ids, c.ID)
	}
	return ids
}

// TestDeleteByIDs_TargetedHardDelete proves the happy path: exactly the supplied
// IDs are hard-deleted and the returned count matches.
func TestDeleteByIDs_TargetedHardDelete(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()
	ids := createNConvs(t, s, "u@x.com", 3)

	n, err := s.DeleteByIDs(ctx, "u@x.com", ids)
	if err != nil {
		t.Fatalf("DeleteByIDs: %v", err)
	}
	if n != 3 {
		t.Errorf("deleted = %d, want 3", n)
	}
	// None survive.
	for _, id := range ids {
		if g, _ := s.Get(ctx, "u@x.com", id); g != nil {
			t.Errorf("conversation %s still present after delete", id)
		}
	}
}

// TestDeleteByIDs_ForeignIDRejected is the table-driven ownership path: any
// ID the caller doesn't own (foreign user's row, or a non-existent ID) aborts
// the whole request with ErrForeignConversation and leaves every row intact.
func TestDeleteByIDs_ForeignIDRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ids  func(ownerIDs, otherIDs []string) []string
	}{
		{
			name: "one foreign user's ID",
			ids:  func(owner, other []string) []string { return []string{owner[0], other[0]} },
		},
		{
			name: "one non-existent ID mixed in",
			ids: func(owner, _ []string) []string {
				return []string{owner[0], owner[1], "00000000-0000-0000-0000-000000000000"}
			},
		},
		{
			name: "all foreign",
			ids:  func(_, other []string) []string { return other },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			seedAccount(t, s, "owner@x.com", "intruder@x.com")
			ctx := context.Background()
			ownerIDs := createNConvs(t, s, "owner@x.com", 2)
			otherIDs := createNConvs(t, s, "intruder@x.com", 2)

			req := tc.ids(ownerIDs, otherIDs)
			n, err := s.DeleteByIDs(ctx, "owner@x.com", req)
			if !errors.Is(err, ErrForeignConversation) {
				t.Fatalf("err = %v, want ErrForeignConversation", err)
			}
			if n != 0 {
				t.Errorf("deleted = %d, want 0 (no-op on rejection)", n)
			}
			// Every owner row must still be present — a foreign ID never
			// produces a partial delete.
			for _, id := range ownerIDs {
				if g, _ := s.Get(ctx, "owner@x.com", id); g == nil {
					t.Errorf("owner conversation %s deleted by a rejected request", id)
				}
			}
		})
	}
}

// TestDeleteByIDs_SoftDelete proves the soft-delete path: deleted rows are
// tombstoned (deleted_at set) rather than removed, and are hidden from List
// and Get while still present in the DB.
func TestDeleteByIDs_SoftDelete(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	s.SetSoftDelete(true)
	ctx := context.Background()
	ids := createNConvs(t, s, "u@x.com", 2)

	n, err := s.DeleteByIDs(ctx, "u@x.com", ids)
	if err != nil {
		t.Fatalf("DeleteByIDs: %v", err)
	}
	if n != 2 {
		t.Errorf("deleted = %d, want 2", n)
	}

	// Hidden from List.
	list, err := s.List(ctx, "u@x.com", false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("List returned %d conversations, want 0 (soft-deleted hidden)", len(list))
	}
	// Hidden from Get.
	for _, id := range ids {
		if g, _ := s.Get(ctx, "u@x.com", id); g != nil {
			t.Errorf("Get returned soft-deleted conversation %s", id)
		}
	}
	// Still in the DB with a tombstone set.
	var deletedAt *time.Time
	for _, id := range ids {
		if err := s.db.QueryRowContext(ctx,
			`SELECT deleted_at FROM conversations WHERE id = $1`, id).Scan(&deletedAt); err != nil {
			t.Fatalf("query deleted_at: %v", err)
		}
		if deletedAt == nil {
			t.Errorf("conversation %s has NULL deleted_at (want tombstoned)", id)
		}
	}
}

// TestBulkPatch_AdditiveFields proves each changes field is written when
// supplied, and that the mutation lands on every supplied ID in one round-trip.
func TestBulkPatch_AdditiveFields(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()
	ids := createNConvs(t, s, "u@x.com", 3)

	pin := true
	labels := []string{"done", "review"}
	n, err := s.BulkPatch(ctx, "u@x.com", ids, &pin, labels)
	if err != nil {
		t.Fatalf("BulkPatch: %v", err)
	}
	if n != 3 {
		t.Errorf("updated = %d, want 3", n)
	}
	for _, id := range ids {
		g, _ := s.Get(ctx, "u@x.com", id)
		if g == nil {
			t.Fatalf("Get %s: nil", id)
		}
		if !g.Pinned || len(g.Labels) != 2 {
			t.Errorf("conversation %s = %+v", id, g)
		}
	}
}

// TestBulkPatch_NilFieldsUntouched proves a nil pointer leaves the stored
// value alone (additive semantics) — only supplied fields are written.
func TestBulkPatch_NilFieldsUntouched(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()
	ids := createNConvs(t, s, "u@x.com", 1)

	// First patch: set labels.
	labels := []string{"keep"}
	if _, err := s.BulkPatch(ctx, "u@x.com", ids, nil, labels); err != nil {
		t.Fatalf("BulkPatch set: %v", err)
	}
	// Second patch: only flip pinned; labels must survive.
	pin := true
	if _, err := s.BulkPatch(ctx, "u@x.com", ids, &pin, nil); err != nil {
		t.Fatalf("BulkPatch pin: %v", err)
	}
	g, _ := s.Get(ctx, "u@x.com", ids[0])
	if g == nil {
		t.Fatal("Get: nil")
	}
	if !g.Pinned || len(g.Labels) != 1 || g.Labels[0] != "keep" {
		t.Errorf("nil-field untouched: %+v", g)
	}
}

// TestBulkPatch_ForeignIDRejected proves the ownership pre-check: a foreign
// ID aborts the transaction so no row is mutated.
func TestBulkPatch_ForeignIDRejected(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "owner@x.com", "intruder@x.com")
	ctx := context.Background()
	ownerIDs := createNConvs(t, s, "owner@x.com", 1)
	_ = createNConvs(t, s, "intruder@x.com", 1)

	// Seed an intruder conversation so we can grab its ID directly.
	intruderConv, _ := s.CreateConversation(ctx, "intruder@x.com", "", "victoria", "", false)

	req := []string{ownerIDs[0], intruderConv.ID}
	pin := true
	n, err := s.BulkPatch(ctx, "owner@x.com", req, &pin, nil)
	if !errors.Is(err, ErrForeignConversation) {
		t.Fatalf("err = %v, want ErrForeignConversation", err)
	}
	if n != 0 {
		t.Errorf("updated = %d, want 0 (transaction rolled back)", n)
	}
	// Owner row must be untouched (pinned still false).
	g, _ := s.Get(ctx, "owner@x.com", ownerIDs[0])
	if g == nil || g.Pinned {
		t.Errorf("owner row mutated by rejected BulkPatch: %+v", g)
	}
}

// TestDeleteAllMatching_Label proves filter-based bulk delete respects the
// optional label param and leaves non-matching rows alone.
func TestDeleteAllMatching_Label(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()

	mk := func(labels []string) string {
		c, _ := s.CreateConversation(ctx, "u@x.com", "", "victoria", "", false)
		_, _ = s.db.ExecContext(ctx,
			`UPDATE conversations SET labels = $1 WHERE id = $2`, labels, c.ID)
		return c.ID
	}
	keep := mk(nil)
	other := mk([]string{"keep"})
	tagged := mk([]string{"archived"})

	n, err := deleteAllMatching(ctx, s, "u@x.com", "archived")
	if err != nil {
		t.Fatalf("DeleteAllMatching: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted = %d, want 1 (only the tagged row)", n)
	}
	// The other two survive.
	for _, id := range []string{keep, other} {
		if g, _ := s.Get(ctx, "u@x.com", id); g == nil {
			t.Errorf("non-matching conversation %s was deleted", id)
		}
	}
	// The matched row is gone.
	if g, _ := s.Get(ctx, "u@x.com", tagged); g != nil {
		t.Errorf("matched conversation %s survived", tagged)
	}
}

// TestDeleteAllMatching_EveryLabel: with more than one label the filter is
// the list's (ListFilter): only a chat carrying every label matches, in both
// delete modes.
func TestDeleteAllMatching_EveryLabel(t *testing.T) {
	t.Parallel()
	for _, soft := range []bool{false, true} {
		t.Run(fmt.Sprintf("soft=%v", soft), func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			s.SetSoftDelete(soft)
			seedAccount(t, s, "u@x.com")
			ctx := context.Background()
			mk := func(labels []string) string {
				c, err := s.CreateConversation(ctx, "u@x.com", "", "victoria", "", false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.ExecContext(ctx, `UPDATE conversations SET labels = $1 WHERE id = $2`, labels, c.ID); err != nil {
					t.Fatal(err)
				}
				return c.ID
			}
			onlyA, both, onlyB, none := mk([]string{"a"}), mk([]string{"b", "a"}), mk([]string{"b"}), mk([]string{})

			n, err := deleteAllMatching(ctx, s, "u@x.com", "a", "b")
			if err != nil {
				t.Fatalf("DeleteAllMatching: %v", err)
			}
			if n != 1 {
				t.Errorf("deleted = %d, want 1 (only the chat carrying both labels)", n)
			}
			if g, _ := s.Get(ctx, "u@x.com", both); g != nil {
				t.Errorf("the chat carrying both labels survived")
			}
			for _, id := range []string{onlyA, onlyB, none} {
				if g, _ := s.Get(ctx, "u@x.com", id); g == nil {
					t.Errorf("conversation %s, which does not carry both labels, was deleted", id)
				}
			}
		})
	}
}

// deleteAllUnpinned runs "Delete temporary chats" as the HTTP layer does,
// reading the set and then deleting it, and returns how many it deleted.
func deleteAllUnpinned(ctx context.Context, s *Store, user string) (int, error) {
	ids, err := s.TemporaryConversationIDs(ctx, user)
	if err != nil {
		return 0, err
	}
	deleted, err := s.DeleteAllUnpinned(ctx, user, ids)
	return len(deleted), err
}

// deleteAllMatching is deleteAllUnpinned for the all_matching bulk delete.
func deleteAllMatching(ctx context.Context, s *Store, user string, labels ...string) (int, error) {
	ids, err := s.MatchingConversationIDs(ctx, user, labels)
	if err != nil {
		return 0, err
	}
	deleted, err := s.DeleteAllMatching(ctx, user, labels, ids)
	return len(deleted), err
}

// TestFilteredBulkDeletesTakeOnlyTheSetTheyRead pins the two-step filter
// deletes: the caller reads the set and stops the chats' work, then deletes.
// The delete takes only the chats it was given that still match. A chat that
// started to match after the set was read (made since) is not deleted, since
// nothing stopped its work, and a chat that stopped matching (pinned since) is
// kept. The ids it reports are exactly the rows it removed, in both modes.
func TestFilteredBulkDeletesTakeOnlyTheSetTheyRead(t *testing.T) {
	t.Parallel()

	for _, soft := range []bool{false, true} {
		for _, matching := range []bool{false, true} {
			name := "temporary"
			if matching {
				name = "all_matching"
			}
			if soft {
				name += " soft delete"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := newTestStore(t)
				s.SetSoftDelete(soft)
				const user = "u@x.com"
				seedAccount(t, s, user)
				ctx := context.Background()
				read := func() []string {
					var ids []string
					var err error
					if matching {
						ids, err = s.MatchingConversationIDs(ctx, user, nil)
					} else {
						ids, err = s.TemporaryConversationIDs(ctx, user)
					}
					if err != nil {
						t.Fatal(err)
					}
					return ids
				}
				del := func(ids []string) []string {
					var out []string
					var err error
					if matching {
						out, err = s.DeleteAllMatching(ctx, user, nil, ids)
					} else {
						out, err = s.DeleteAllUnpinned(ctx, user, ids)
					}
					if err != nil {
						t.Fatal(err)
					}
					return out
				}

				ids := createNConvs(t, s, user, 3)
				set := read()
				if len(set) != 3 {
					t.Fatalf("read %v, want the 3 chats", set)
				}
				pinned := ids[0]
				if err := s.SetPinned(ctx, user, pinned, true); err != nil {
					t.Fatal(err)
				}
				late := createNConvs(t, s, user, 1)[0]
				deleted := del(set)
				if got, want := fmt.Sprint(sortedCopy(deleted)), fmt.Sprint(sortedCopy(ids[1:])); got != want {
					t.Errorf("deleted %s, want %s", got, want)
				}
				for _, id := range []string{pinned, late} {
					if g, _ := s.Get(ctx, user, id); g == nil {
						t.Errorf("conversation %s, not in the set the delete was given or pinned since, was deleted", id)
					}
				}
				if out := del(nil); len(out) != 0 {
					t.Errorf("an empty set deleted %v", out)
				}
				if g, _ := s.Get(ctx, user, late); g == nil {
					t.Error("an empty set deleted a chat")
				}
			})
		}
	}
}

// TestOwnsConversations pins DeleteByIDs's ownership check on its own: true
// only when every id is a live conversation of the caller's.
func TestOwnsConversations(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "owner@x.com")
	seedAccount(t, s, "other@x.com")
	ctx := context.Background()
	mine := createNConvs(t, s, "owner@x.com", 2)
	theirs := createNConvs(t, s, "other@x.com", 1)
	gone := createNConvs(t, s, "owner@x.com", 1)[0]
	if err := s.Delete(ctx, "owner@x.com", gone); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		ids  []string
		want bool
	}{
		{"all mine", mine, true},
		{"one of someone else's", []string{mine[0], theirs[0]}, false},
		{"one deleted", []string{mine[0], gone}, false},
		{"one unknown", []string{mine[0], "00000000-0000-0000-0000-000000000000"}, false},
	}
	for _, tc := range cases {
		got, err := s.OwnsConversations(ctx, "owner@x.com", tc.ids)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s: OwnsConversations = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestOwnedConversationIDs pins the owner's delete's second read: of the ids
// given, only the caller's live conversations come back.
func TestOwnedConversationIDs(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	s.SetSoftDelete(true)
	seedAccount(t, s, "owner@x.com")
	seedAccount(t, s, "other@x.com")
	ctx := context.Background()
	mine := createNConvs(t, s, "owner@x.com", 2)
	theirs := createNConvs(t, s, "other@x.com", 1)
	gone := createNConvs(t, s, "owner@x.com", 1)[0]
	if err := s.Delete(ctx, "owner@x.com", gone); err != nil {
		t.Fatal(err)
	}
	ids := []string{mine[0], theirs[0], gone, "00000000-0000-0000-0000-000000000000", mine[1]}
	got, err := s.OwnedConversationIDs(ctx, "owner@x.com", ids)
	if err != nil {
		t.Fatal(err)
	}
	if want := sortedCopy(mine); !slices.Equal(sortedCopy(got), want) {
		t.Fatalf("OwnedConversationIDs = %v, want %v", got, want)
	}
	if got, err := s.OwnedConversationIDs(ctx, "owner@x.com", nil); err != nil || got != nil {
		t.Fatalf("OwnedConversationIDs(nil) = %v, %v; want nothing", got, err)
	}
}

func sortedCopy(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

// TestSweepExpired_SoftDeletePurge proves the two-phase soft-delete contract:
// TTL sweep tombstones (not hard-deletes), and the 30-day purge step
// permanently removes rows whose deleted_at fell out of window.
func TestSweepExpired_SoftDeletePurge(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	s.SetSoftDelete(true)
	ctx := context.Background()

	// A fresh conversation that's past TTL → should be tombstoned, not purged.
	fresh, _ := s.CreateConversation(ctx, "u@x.com", "", "victoria", "", false)
	backdate := time.Now().Add(-30 * 24 * time.Hour).Unix()
	_, _ = s.db.ExecContext(ctx, `UPDATE conversations SET updated_at = $1 WHERE id = $2`, backdate, fresh.ID)

	// A conversation tombstoned >30 days ago → should be permanently purged.
	old, _ := s.CreateConversation(ctx, "u@x.com", "", "victoria", "", false)
	_, _ = s.db.ExecContext(ctx,
		`UPDATE conversations SET deleted_at = NOW() - INTERVAL '31 days' WHERE id = $1`, old.ID)

	expired, _, err := s.SweepExpired(ctx, 14*24*time.Hour, 100)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	// expired counts both the tombstoned fresh row (1) and the purged old row (1).
	if expired != 2 {
		t.Errorf("expired = %d, want 2 (1 tombstoned + 1 purged)", expired)
	}

	// The fresh row is now tombstoned (still in DB, hidden from reads).
	var freshTomb *time.Time
	_ = s.db.QueryRowContext(ctx, `SELECT deleted_at FROM conversations WHERE id = $1`, fresh.ID).Scan(&freshTomb)
	if freshTomb == nil {
		t.Error("fresh conversation was not tombstoned by the TTL sweep")
	}
	// The old row is permanently gone.
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM conversations WHERE id = $1`, old.ID).Scan(&n)
	if n != 0 {
		t.Error("soft-deleted conversation older than 30 days was not purged")
	}
}
