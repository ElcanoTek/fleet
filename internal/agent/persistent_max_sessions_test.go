package agent

import "testing"

func TestPersistentMaxSessions(t *testing.T) {
	t.Parallel()

	const gib = uint64(1) << 30
	cases := []struct {
		name  string
		def   int
		set   bool
		limit string
		ram   uint64
		want  int
	}{
		{"large box keeps the default", 64, false, "512m", 128 * gib, 64},
		{"exactly the default fits", 64, false, "512m", 48 * gib, 64},
		{"8 GiB box", 64, false, "512m", 8 * gib, 10}, // 5.33 GiB / 0.5
		{"bigger containers, fewer sessions", 64, false, "2g", 16 * gib, 5},
		{"never below one", 64, false, "8g", 4 * gib, 1},
		{"operator value above the budget is kept", 64, true, "512m", 8 * gib, 64},
		{"operator 0 (no cap) is kept", 0, true, "512m", 8 * gib, 0},
		{"unknown host RAM", 64, false, "512m", 0, 64},
		{"unparseable limit", 64, false, "lots", 8 * gib, 64},
		{"zero limit (unlimited)", 64, false, "0", 8 * gib, 64},
	}
	for _, c := range cases {
		if got := persistentMaxSessions(c.def, c.set, c.limit, c.ram); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
