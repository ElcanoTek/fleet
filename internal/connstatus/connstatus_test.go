package connstatus

import "testing"

// A Detail is the English the row records, and the zero Detail the empty
// detail of a connected row.
func TestDetail(t *testing.T) {
	var zero Detail
	if !zero.IsZero() || zero.String() != "" {
		t.Errorf("zero Detail = %q (IsZero %v), want the empty detail", zero.String(), zero.IsZero())
	}
	detail := Detailf("the server rejected the stored credential (HTTP %d) — reconnect, or update the key, to use", 401)
	if detail.IsZero() {
		t.Error("a worded Detail reads as the empty one")
	}
	if got, want := detail.String(), "the server rejected the stored credential (HTTP 401) — reconnect, or update the key, to use"; got != want {
		t.Errorf("Detailf = %q, want %q", got, want)
	}
	// %% in a format is a percent sign, as in fmt.
	if got := Detailf("%d%% of the grant left", 5).String(); got != "5% of the grant left" {
		t.Errorf("Detailf = %q", got)
	}
}
