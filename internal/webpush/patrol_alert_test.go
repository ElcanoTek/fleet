package webpush

import (
	"context"
	"testing"

	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
)

func TestNotifyPatrolAlert(t *testing.T) {
	st := &fakeStore{subs: []store.PushSubscription{testSubscription(t, "https://fcm.googleapis.com/fcm/send/ep")}}
	relay := &fakeRelay{}
	svc := newTestService(t, st, relay)
	if err := svc.NotifyPatrolAlert(context.Background(), "u@x.com", "conv-1", models.PatrolAlertFailure, false, "Deal sweep", "The run could not start."); err != nil {
		t.Fatal(err)
	}
	if len(relay.requests) != 1 || relay.requests[0].Header.Get("Urgency") != "high" {
		t.Fatalf("relay requests = %d, want one of high urgency", len(relay.requests))
	}
	var none *Service
	if err := none.NotifyPatrolAlert(context.Background(), "u@x.com", "c", models.PatrolAlertFailure, false, "x", "y"); err != nil {
		t.Errorf("a service that is off: %v", err)
	}
}

func TestPatrolAlertTitle(t *testing.T) {
	for _, c := range []struct {
		kind  models.PatrolAlertKind
		timer bool
		want  string
	}{
		{models.PatrolAlertFailure, false, "✗ Patrol failed: Sweep"},
		{models.PatrolAlertProblem, false, "⚠ Patrol needs attention: Sweep"},
		{models.PatrolAlertPaused, false, "⏸ Patrol paused after repeated failures: Sweep"},
		{models.PatrolAlertFailure, true, "✗ Timer failed: Sweep"},
		{models.PatrolAlertProblem, true, "⚠ Timer needs attention: Sweep"},
	} {
		if got := PatrolAlertTitle(c.kind, c.timer, "Sweep"); got != c.want {
			t.Errorf("%s (timer %v) = %q, want %q", c.kind, c.timer, got, c.want)
		}
	}
}
