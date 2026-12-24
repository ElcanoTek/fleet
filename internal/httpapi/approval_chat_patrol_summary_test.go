package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ElcanoTek/fleet/internal/store"
)

// wholeSHA is the hex sha256 of a whole value, the digest a chat_patrol card
// and the schedules the page reads carry beside a name or instructions.
func wholeSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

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
				"title_sha256": wholeSHA("Morning pacing"), "prompt_sha256": wholeSHA("Check pacing."),
			},
		},
		{
			name:  "no zone is UTC, as the store saves it",
			input: `{"action":"start","prompt":"p","cron":"*/30 * * * *","allow_multiple":true,"full_history":true}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "prompt_sha256": wholeSHA("p"), "cron": "*/30 * * * *", "timezone": "UTC", "allow_multiple": true, "full_history": true},
		},
		{
			name:  "an inline zone becomes the zone",
			input: `{"action":"create","prompt":"p","cron":"CRON_TZ=America/New_York 0 9 * * 1-5"}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "prompt_sha256": wholeSHA("p"), "cron": "0 9 * * 1-5", "timezone": "America/New_York"},
		},
		{
			name:  "key case and a repeated key resolve as at execution",
			input: `{"action":"create","prompt":"p","Cron":"0 8 * * *","cron":"0 7 * * *","TimeZone":"Asia/Tokyo"}`,
			want:  map[string]any{"action": "create", "kind": "patrol", "prompt": "p", "prompt_sha256": wholeSHA("p"), "cron": "0 7 * * *", "timezone": "Asia/Tokyo"},
		},
		{
			name:  "create timer",
			input: `{"action":"create","title":"Backfill","prompt":"Check the backfill.","duration_seconds":1800,"max_runs":5}`,
			want: map[string]any{
				"action": "create", "kind": "timer", "title": "Backfill", "prompt": "Check the backfill.", "duration_seconds": float64(1800),
				"title_sha256": wholeSHA("Backfill"), "prompt_sha256": wholeSHA("Check the backfill."),
			},
		},
		{
			name:  "a create with both a cadence and a timer keeps the generic card",
			input: `{"action":"create","prompt":"p","cron":"0 9 * * *","duration_seconds":60}`,
		},
		{
			name:  "update carries only its changes",
			input: `{"action":"update","schedule_id":"cs-1","cron":" 0 */2 * * * ","max_runs":0,"title":"  ","full_history":false}`,
			want:  map[string]any{"action": "update", "schedule_id": "cs-1", "kind": "patrol", "cron": "0 */2 * * *", "max_runs": float64(0), "full_history": false},
		},
		{
			name:  "an update's timer length wins over a cadence and a run limit",
			input: `{"action":"edit","cron":"0 9 * * *","duration_seconds":600,"max_runs":3,"timezone":"UTC","prompt":"New."}`,
			want:  map[string]any{"action": "update", "kind": "timer", "duration_seconds": float64(600), "timezone": "UTC", "prompt": "New.", "prompt_sha256": wholeSHA("New.")},
		},
		{
			// An edit keeps the schedule's zone (applyChatSchedulePatch), so an
			// inline prefix names no zone on the card: it only comes off.
			name:  "an update's inline zone prefix is dropped, not shown as the zone",
			input: `{"action":"update","schedule_id":"cs-1","cron":"CRON_TZ=America/New_York 0 9 * * *"}`,
			want:  map[string]any{"action": "update", "schedule_id": "cs-1", "kind": "patrol", "cron": "0 9 * * *"},
		},
		{
			// Its digest is the whole name's.
			name:  "a long name is cut on the card",
			input: `{"action":"create","prompt":"p","cron":"0 9 * * *","timezone":"UTC","title":"` + strings.Repeat("é", 130) + `"}`,
			want: map[string]any{
				"action": "create", "kind": "patrol", "prompt": "p", "prompt_sha256": wholeSHA("p"), "cron": "0 9 * * *", "timezone": "UTC",
				"title": strings.Repeat("é", 120) + "…", "title_sha256": wholeSHA(strings.Repeat("é", 130)),
			},
		},
		{
			name:  "pause has no card summary of its own",
			input: `{"action":"pause"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := summarizeApprovalInput("chat_patrol", tc.input, "", true, "")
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

// patrolUpdatedEvent is the last patrol.updated event buf holds, as the page
// receives it.
func patrolUpdatedEvent(t *testing.T, buf *turnBuffer) map[string]any {
	t.Helper()
	buf.mu.Lock()
	var data []byte
	for _, ev := range buf.events {
		if ev.Name == "patrol.updated" {
			data = ev.Data
		}
	}
	buf.mu.Unlock()
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("no patrol.updated event: %v", err)
	}
	return out
}

// patrolCardFor is summary.patrol of a chat_patrol call with args, through
// JSON as the card receives it.
func patrolCardFor(t *testing.T, args map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(summarizeApprovalInput("chat_patrol", string(raw), "", true, ""))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Patrol map[string]any `json:"patrol"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Patrol == nil {
		t.Fatalf("no summary.patrol for %s", raw)
	}
	return got.Patrol
}

// QA #2102 follow-up: a chat_patrol card shows instructions longer than
// manageTasksCardPromptRunes cut, and it told whether a call keeps the
// patrol's instructions by comparing that cut copy with the patrol's whole
// text, so the same long instructions read as "New instructions" (a long name
// the same way, as a name change). The card now carries the sha256 of the
// call's whole name and instructions, and the schedules the page reads carry
// the sha256 of theirs: equal exactly when the whole values are, whatever the
// cut hides.
func TestChatPatrolCardTellsLongValuesByTheirWholeText(t *testing.T) {
	t.Parallel()
	long := strings.TrimSpace(strings.Repeat("Check every deal's pacing and flag the ones that slipped. ", 150))
	if utf8.RuneCountInString(long) <= manageTasksCardPromptRunes {
		t.Fatalf("instructions of %d characters are not cut on the card", utf8.RuneCountInString(long))
	}
	longTitle := strings.TrimSpace(strings.Repeat("Deal pacing ", 15))
	if utf8.RuneCountInString(longTitle) <= chatPatrolCardTitleRunes {
		t.Fatalf("a name of %d characters is not cut on the card", utf8.RuneCountInString(longTitle))
	}

	// The patrol, made through the schedules route, as the page then reads it.
	st := newScheduleFakeStore()
	srv := newDefaultChatServer(t, &patrolRecordingEngine{}, st)
	defer srv.StopBackground()
	h := srv.Routes()
	const user = "trader@example.com"
	conv, err := st.CreateConversation(context.Background(), user, "Deals", "victoria", "", false)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any) map[string]any {
		t.Helper()
		var rb []byte
		if body != nil {
			if rb, err = json.Marshal(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(rb))
		req = req.WithContext(asUser(req.Context(), user))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Every list of schedules the page reads carries each one's digests: the
	// schedules routes (create, list, patch, run-now, delete), the
	// conversation, and the patrol.updated event. Two schedules, so the list a
	// delete answers with is not empty.
	srv.chatSchedules = &fakeChatScheduleEngine{st: st, srv: srv}
	digests := func(site string, raw any) []map[string]any {
		t.Helper()
		list, _ := raw.([]any)
		if len(list) == 0 {
			t.Fatalf("%s: schedules = %v", site, raw)
		}
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			sc, _ := item.(map[string]any)
			title, _ := sc["title"].(string)
			prompt, _ := sc["prompt"].(string)
			if sc["title_sha256"] != wholeSHA(title) || sc["prompt_sha256"] != wholeSHA(prompt) {
				t.Fatalf("%s: schedule %v carries digests %v / %v, want those of its whole name and instructions",
					site, sc["id"], sc["title_sha256"], sc["prompt_sha256"])
			}
			out = append(out, sc)
		}
		return out
	}
	path := "/conversations/" + conv.ID + "/schedules"
	digests("create", do(http.MethodPost, path, map[string]any{"title": longTitle, "prompt": long, "cron": "0 9 * * *", "timezone": "UTC"})["schedules"])
	// The fake store gives every schedule it creates the same id: the second
	// goes in directly.
	const secondID = "sched-2"
	st.mu.Lock()
	st.schedules[secondID] = store.ChatSchedule{
		ID: secondID, ConversationID: conv.ID, UserEmail: user, Title: "Backfill", Prompt: "Check the backfill.",
		Kind: store.ChatScheduleKindPatrol, CronExpr: "0 12 * * *", Timezone: "UTC", Status: store.ChatScheduleStatusActive,
	}
	st.mu.Unlock()
	var schedID, schedTitleSHA, schedPromptSHA string
	for _, sc := range digests("list", do(http.MethodGet, path, nil)["schedules"]) {
		// The page reads the schedule's whole values.
		if sc["prompt"] == long && sc["title"] == longTitle {
			schedID, _ = sc["id"].(string)
			schedTitleSHA, _ = sc["title_sha256"].(string)
			schedPromptSHA, _ = sc["prompt_sha256"].(string)
		}
	}
	if schedID == "" {
		t.Fatal("the list does not hold the schedule whole")
	}
	digests("conversation", do(http.MethodGet, "/conversations/"+conv.ID, nil)["schedules"])
	digests("patch", do(http.MethodPatch, path+"/"+secondID, map[string]any{"action": "pause"})["schedules"])
	digests("run-now", do(http.MethodPost, path+"/"+schedID+"/run-now", map[string]any{})["schedules"])
	buf := newTurnBuffer(conv.ID, "turn-1")
	srv.emitPatrolUpdate(context.Background(), user, conv.ID, buf, false, store.ConversationApprovalManual)
	digests("patrol.updated", patrolUpdatedEvent(t, buf)["schedules"])
	digests("delete", do(http.MethodDelete, path+"/"+secondID, nil)["schedules"])

	for _, action := range []string{"create", "update"} {
		t.Run(action, func(t *testing.T) {
			call := func(title, prompt string) map[string]any {
				args := map[string]any{"action": action, "cron": "0 10 * * *", "title": title, "prompt": prompt}
				if action == "update" {
					args["schedule_id"] = schedID
				}
				return patrolCardFor(t, args)
			}
			// The same values, spaced as a model may send them (the store
			// saves them trimmed), and values that differ only past the cut.
			same := call(" "+longTitle+"\n", "\n"+long+"  ")
			changed := call(longTitle+" v2", long+" Then email the team.")

			// The card's copies are cut, to the same text: they cannot tell
			// the two calls apart, and they say they are cut.
			for _, k := range []string{"title", "prompt"} {
				if same[k] != changed[k] {
					t.Fatalf("%s: the cut copies differ, so this does not test a change past the cut:\n%v\n%v", k, same[k], changed[k])
				}
			}
			if p, _ := same["prompt"].(string); !strings.HasSuffix(p, cardTruncatedMarker) || p == long {
				t.Fatalf("the instructions are not cut on the card (%d characters)", utf8.RuneCountInString(p))
			}
			if tt, _ := same["title"].(string); !strings.HasSuffix(tt, "…") || tt == longTitle {
				t.Fatalf("the name is not cut on the card: %q", tt)
			}

			// The digests of the whole values can.
			if same["prompt_sha256"] != schedPromptSHA || same["title_sha256"] != schedTitleSHA {
				t.Fatalf("the same name and instructions carry digests %v / %v, want the schedule's %v / %v",
					same["title_sha256"], same["prompt_sha256"], schedTitleSHA, schedPromptSHA)
			}
			if changed["prompt_sha256"] == schedPromptSHA || changed["title_sha256"] == schedTitleSHA {
				t.Fatal("a name and instructions that differ past the cut carry the schedule's digests")
			}
		})
	}

	// A failed read stays null on the wire: the page keeps what it has.
	if b, _ := json.Marshal(map[string]any{"schedules": browserChatSchedules(nil)}); string(b) != `{"schedules":null}` {
		t.Fatalf("a nil list = %s", b)
	}
}
