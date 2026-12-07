package httpapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// A chat_patrol card says what it sets up or changes (QA #2102: it was "Run
// "Chat patrol"?" over `cron: 0 9 * * *`). summary.patrol is read the way the
// call will run; the generic rows stay for the card's Details.
func TestSummarizeChatPatrolInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  map[string]any // summary.patrol; nil = none
	}{
		{
			name:  "create patrol",
			input: `{"action":"create","title":" Morning pacing ","prompt":" Check pacing. ","cron":"0 9 * * *","timezone":"Europe/Prague","max_runs":10}`,
			want: map[string]any{
				"action": "create", "kind": "patrol", "title": "Morning pacing", "prompt": "Check pacing.",
				"cron": "0 9 * * *", "timezone": "Europe/Prague", "max_runs": float64(10),
			},
		},
		{
			name:  "no zone is UTC, as the store saves it",
			input: `{"action":"start","prompt":"p","cron":"*/30 * * * *","allow_multiple":true}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "cron": "*/30 * * * *", "timezone": "UTC", "allow_multiple": true},
		},
		{
			name:  "an inline zone becomes the zone",
			input: `{"action":"create","prompt":"p","cron":"CRON_TZ=America/New_York 0 9 * * 1-5"}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "cron": "0 9 * * 1-5", "timezone": "America/New_York"},
		},
		{
			name:  "key case and a repeated key resolve as at execution",
			input: `{"action":"create","prompt":"p","Cron":"0 8 * * *","cron":"0 7 * * *","TimeZone":"Asia/Tokyo"}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "cron": "0 7 * * *", "timezone": "Asia/Tokyo"},
		},
		{
			name:  "create timer",
			input: `{"action":"create","title":"Backfill","prompt":"Check the backfill.","duration_seconds":1800,"max_runs":5}`,
			want:  map[string]any{"action": "create", "kind": "timer", "title": "Backfill", "prompt": "Check the backfill.", "duration_seconds": float64(1800)},
		},
		{
			name:  "a create with both a cadence and a timer keeps the generic card",
			input: `{"action":"create","prompt":"p","cron":"0 9 * * *","duration_seconds":60}`,
		},
		{
			name:  "update carries only its changes",
			input: `{"action":"update","schedule_id":"cs-1","cron":" 0 */2 * * * ","max_runs":0,"title":"  "}`,
			want:  map[string]any{"action": "update", "schedule_id": "cs-1", "kind": "patrol", "cron": "0 */2 * * *", "max_runs": float64(0)},
		},
		{
			name:  "an update's timer length wins over a cadence and a run limit",
			input: `{"action":"edit","cron":"0 9 * * *","duration_seconds":600,"max_runs":3,"timezone":"UTC","prompt":"New."}`,
			want:  map[string]any{"action": "update", "kind": "timer", "duration_seconds": float64(600), "timezone": "UTC", "prompt": "New."},
		},
		{
			// An edit keeps the schedule's zone (applyChatSchedulePatch), so an
			// inline prefix names no zone on the card: it only comes off.
			name:  "an update's inline zone prefix is dropped, not shown as the zone",
			input: `{"action":"update","schedule_id":"cs-1","cron":"CRON_TZ=America/New_York 0 9 * * *"}`,
			want:  map[string]any{"action": "update", "schedule_id": "cs-1", "kind": "patrol", "cron": "0 9 * * *"},
		},
		{
			name:  "a long name is cut on the card",
			input: `{"action":"create","prompt":"p","cron":"0 9 * * *","timezone":"UTC","title":"` + strings.Repeat("é", 130) + `"}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "cron": "0 9 * * *", "timezone": "UTC", "title": strings.Repeat("é", 120) + "…"},
		},
		{
			name:  "pause has no card summary of its own",
			input: `{"action":"pause"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := summarizeApprovalInput("chat_patrol", tc.input, "", true)
			// Through JSON, as the card receives it.
			b, err := json.Marshal(summary)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			if _, ok := got["args"].([]any); !ok {
				t.Fatalf("the call's own arguments are gone: %v", got)
			}
			patrol, has := got["patrol"].(map[string]any)
			if tc.want == nil {
				if has {
					t.Fatalf("patrol = %v, want none", patrol)
				}
				return
			}
			if !reflect.DeepEqual(patrol, tc.want) {
				t.Fatalf("patrol = %v\nwant     %v", patrol, tc.want)
			}
		})
	}
}
