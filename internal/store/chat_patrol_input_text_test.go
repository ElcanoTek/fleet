package store

import (
	"strings"
	"testing"
)

// The message a patrol or timer run starts with names its schedule once, by
// its kind, and ExtractChatPatrolPrompt still recovers the instructions from
// it (QA #2102: it read "this conversation's scheduled patrol schedule").
func TestChatPatrolInputTextNamesTheScheduleOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sched  ChatSchedule
		header string
		footer string
	}{
		{
			name:   "patrol",
			sched:  ChatSchedule{ID: "cs-1", Title: "Morning pacing", Prompt: "Check pacing.", CronExpr: "0 9 * * *"},
			header: "[Scheduled patrol: Morning pacing (run #3)]",
			footer: "(Triggered automatically by this conversation's patrol (schedule id=cs-1). ",
		},
		{
			name:   "timer",
			sched:  ChatSchedule{ID: "cs-2", Prompt: "Check the backfill.", DurationSeconds: 1800},
			header: "[Scheduled timer #3]",
			footer: "(Triggered automatically by this conversation's timer (schedule id=cs-2). ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := ChatPatrolInputText(tc.sched, 3)
			if !strings.HasPrefix(text, tc.header+"\n") {
				t.Fatalf("header: %q", text)
			}
			if !strings.Contains(text, tc.footer) {
				t.Fatalf("footer: want %q in %q", tc.footer, text)
			}
			for _, doubled := range []string{"patrol schedule", "timer schedule", "scheduled patrol", "scheduled timer"} {
				if strings.Contains(text, doubled) {
					t.Fatalf("%q repeats itself: %q", doubled, text)
				}
			}
			if !strings.Contains(text, "Carry out the "+tc.name+" instructions") {
				t.Fatalf("instructions line does not name the %s: %q", tc.name, text)
			}
			if got := ExtractChatPatrolPrompt(text); got != tc.sched.Prompt {
				t.Fatalf("ExtractChatPatrolPrompt = %q, want %q", got, tc.sched.Prompt)
			}
		})
	}
}

// The footer says what the run may not be shown, and a patrol set to keep its
// full history is promised it (docs/PATROL-COST-CONTROLS.md).
func TestChatPatrolInputTextSaysWhatTheRunIsShown(t *testing.T) {
	sched := ChatSchedule{ID: "cs-1", Title: "Pacing", Prompt: "Check pacing.", CronExpr: "0 9 * * *"}
	text := ChatPatrolInputText(sched, 1)
	for _, want := range []string{"carry-forward record", "people in the chat still see the whole conversation", "full_history=true"} {
		if !strings.Contains(text, want) {
			t.Errorf("default footer lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "full access to prior messages") {
		t.Errorf("default footer promises the full history:\n%s", text)
	}
	sched.FullHistory = true
	text = ChatPatrolInputText(sched, 1)
	if !strings.Contains(text, "full access to prior messages") || strings.Contains(text, "carry-forward") {
		t.Errorf("full-history footer:\n%s", text)
	}
	if got := ExtractChatPatrolPrompt(text); got != sched.Prompt {
		t.Errorf("ExtractChatPatrolPrompt = %q", got)
	}
}
