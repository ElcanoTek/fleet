package models

import "testing"

// TestUsageBucketKey pins the key usage rows are summed under: a user row's
// person as accounts are keyed — other capitals and surrounding spaces are
// one person — while an account id, the empty user, a look-alike of an ASCII
// letter and every other grouping keep their key exactly.
func TestUsageBucketKey(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ groupBy, key, want string }{
		{"user", "Alice@Example.com", "alice@example.com"},
		{"user", "  ALICE@example.com ", "alice@example.com"},
		{"user", "alice@example.com", "alice@example.com"},
		{"user", "ÉMILE@Example.com", "émile@example.com"},
		{"user", "6F1C0A2E-0000-4000-8000-000000000001", "6f1c0a2e-0000-4000-8000-000000000001"},
		{"user", "", ""},
		// U+212A KELVIN SIGN would lowercase onto ASCII k: kept exactly, so it
		// can never become another account's key.
		{"user", "Kelvin@Example.com", "Kelvin@Example.com"},
		{"model", "Vendor/Model", "Vendor/Model"},
		{"key", "key_ABC", "key_ABC"},
		{"project", "Proj", "Proj"},
		{"day", "2026-07-02", "2026-07-02"},
	} {
		if got := UsageBucketKey(c.groupBy, c.key); got != c.want {
			t.Errorf("UsageBucketKey(%q, %q) = %q, want %q", c.groupBy, c.key, got, c.want)
		}
	}
}
