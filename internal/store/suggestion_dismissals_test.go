package store

import (
	"context"
	"testing"
	"time"
)

// Only a person's own "Dismiss" counts, a user is muted by two fleet-staged
// cards dismissed within the window, and the mute lasts the window from the
// second one, not until the first ages out.
func TestSuggestionDismissals(t *testing.T) {
	t.Parallel()

	const (
		user = "alice@x.com"
		day  = 24 * time.Hour
	)
	now := time.Unix(1_800_000_000, 0)
	type card struct {
		daysAgo int
		source  string
		text    string // SuggestionDismissedText when empty
		here    bool   // in the conversation asked about
	}
	cases := []struct {
		name  string
		cards []card
		want  SuggestionDismissals
	}{
		{"nothing", nil, SuggestionDismissals{}},
		{"one, elsewhere", []card{{daysAgo: 1, source: "signal"}}, SuggestionDismissals{}},
		{"one, here, long ago", []card{{daysAgo: 90, source: "signal", here: true}}, SuggestionDismissals{InConversation: true}},
		{"the assistant's card, here", []card{{daysAgo: 1, source: "model", here: true}}, SuggestionDismissals{InConversation: true}},
		{"two fleet cards", []card{{daysAgo: 5, source: "signal"}, {daysAgo: 1, source: "classifier"}}, SuggestionDismissals{UserMuted: true}},
		{"the assistant's cards do not mute", []card{{daysAgo: 5, source: "model"}, {daysAgo: 1, source: "signal"}}, SuggestionDismissals{}},
		{"13 days apart, muted from the second", []card{{daysAgo: 25, source: "signal"}, {daysAgo: 12, source: "signal"}}, SuggestionDismissals{UserMuted: true}},
		{"the mute has run out", []card{{daysAgo: 20, source: "signal"}, {daysAgo: 15, source: "signal"}}, SuggestionDismissals{}},
		{"too far apart", []card{{daysAgo: 20, source: "signal"}, {daysAgo: 1, source: "signal"}}, SuggestionDismissals{}},
		{"nobody dismissed these", []card{
			{daysAgo: 2, source: "signal", text: "Superseded by a newer call to this tool.", here: true},
			{daysAgo: 1, source: "signal", text: "Approval timed out — auto-denied. The action was not taken.", here: true},
		}, SuggestionDismissals{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			seedAccount(t, s, user)
			ctx := context.Background()
			newConv := func() string {
				conv, err := s.CreateConversation(ctx, user, "t", "victoria", "m-1", false)
				if err != nil {
					t.Fatalf("CreateConversation: %v", err)
				}
				return conv.ID
			}
			here, elsewhere := newConv(), newConv()
			add := func(conv, args, text string, at time.Time) {
				t.Helper()
				ap, err := s.CreateApproval(ctx, conv, user, "suggest_advanced_model", "", args, 0, ApprovalSeat{})
				if err != nil {
					t.Fatalf("CreateApproval: %v", err)
				}
				if ok, err := s.ClaimApproval(ctx, user, ap.ID, "rejected", text); err != nil || !ok {
					t.Fatalf("ClaimApproval: %v, %v", ok, err)
				}
				if _, err := s.db.ExecContext(ctx, `UPDATE approvals SET resolved_at = $1 WHERE id = $2`, at.Unix(), ap.ID); err != nil {
					t.Fatal(err)
				}
			}
			// A row whose args cannot be cast to jsonb must not fail the read.
			add(elsewhere, `{"reason":"\u0000","source":"signal"}`, SuggestionDismissedText, now)
			for _, k := range c.cards {
				conv, text := elsewhere, SuggestionDismissedText
				if k.here {
					conv = here
				}
				if k.text != "" {
					text = k.text
				}
				add(conv, `{"reason":"r","source":"`+k.source+`"}`, text, now.Add(-time.Duration(k.daysAgo)*day))
			}
			got, err := s.SuggestionDismissals(ctx, "Alice@X.com ", here, now, 14*day)
			if err != nil {
				t.Fatalf("SuggestionDismissals: %v", err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}
