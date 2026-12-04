package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/store"
)

type fakeSweepStore struct {
	report store.SweepReport
	paused []store.AdminSweepPauseRequest
}

func (f *fakeSweepStore) AdminSweepDeadWork(context.Context, store.SweepOptions) (store.SweepReport, error) {
	return f.report, nil
}

func (f *fakeSweepStore) AdminSweepPause(_ context.Context, _ store.AdminActor, req store.AdminSweepPauseRequest) (store.AdminSweepPauseResult, error) {
	f.paused = append(f.paused, req)
	res := store.AdminSweepPauseResult{}
	for _, it := range req.Items {
		res.PausedCount++
		res.Results = append(res.Results, store.SweepPauseItemResult{
			Kind:       it.Kind,
			ID:         it.ID,
			Title:      "Item " + it.ID,
			Paused:     true,
			NotePinned: req.PinNote && it.Kind == store.SweepKindPatrol,
		})
	}
	return res, nil
}

func TestSweepCLI_ScanAndPause(t *testing.T) {
	fake := &fakeSweepStore{
		report: store.SweepReport{
			LookbackDays:       14,
			TotalActivePatrols: 2,
			TotalActiveTasks:   1,
			FlaggedCount:       1,
			FlaggedSpendUSD:    407.71,
			Candidates: []store.SweepCandidate{
				{
					Kind:          store.SweepKindPatrol,
					ID:            "e961e499-ed33-4b0c-8d83-ebca475bdefd",
					Title:         "Recurring Patrol",
					OwnerEmail:    "user@client.example",
					Schedule:      "0 */2 * * * America/Toronto",
					RunsWindow:    168,
					BadRunsWindow: 0,
					SpendUSD:      407.71,
					Severity:      store.SweepSeverityHigh,
					Signals: []store.SweepSignal{
						{Code: "high_burn_unattended", Severity: store.SweepSeverityHigh, Detail: "$407.71 across 168 runs in 14d"},
					},
				},
			},
		},
	}
	orig := openSweepStore
	openSweepStore = func(string) (sweepAdminStore, func(), int) {
		return fake, func() {}, 0
	}
	t.Cleanup(func() { openSweepStore = orig })

	// 1. Read-only scan (table + JSON).
	var buf bytes.Buffer
	if code := sweepScan([]string{"--days", "14"}, &buf); code != 0 {
		t.Fatalf("sweepScan exit %d", code)
	}
	if !strings.Contains(buf.String(), "e961e499") || !strings.Contains(buf.String(), "$407.71") {
		t.Fatalf("unexpected table output:\n%s", buf.String())
	}

	buf.Reset()
	if code := sweepScan([]string{"--json"}, &buf); code != 0 {
		t.Fatalf("sweepScan --json exit %d", code)
	}
	var got store.SweepReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil || got.FlaggedCount != 1 {
		t.Fatalf("json output = %q, err = %v", buf.String(), err)
	}

	// 2. Preview without --yes must not call AdminSweepPause.
	buf.Reset()
	var errBuf bytes.Buffer
	if code := sweepPause([]string{"--all-flagged", "--reason", "Stopping runaway patrol"}, &buf, &errBuf); code != 0 {
		t.Fatalf("preview exit %d, stderr=%s", code, errBuf.String())
	}
	if len(fake.paused) != 0 {
		t.Fatalf("preview must not mutate, got %d pause calls", len(fake.paused))
	}
	if !strings.Contains(buf.String(), "Preview") || !strings.Contains(buf.String(), "overage") {
		t.Fatalf("unexpected preview output:\n%s", buf.String())
	}

	// 3. Execute with --yes pauses and pins note.
	buf.Reset()
	errBuf.Reset()
	if code := sweepPause([]string{"--all-flagged", "--reason", "Stopping runaway patrol", "--yes"}, &buf, &errBuf); code != 0 {
		t.Fatalf("execute exit %d, stderr=%s", code, errBuf.String())
	}
	if len(fake.paused) != 1 || len(fake.paused[0].Items) != 1 || !fake.paused[0].PinNote {
		t.Fatalf("unexpected pause call: %+v", fake.paused)
	}
	if !strings.Contains(buf.String(), "note pinned") {
		t.Fatalf("unexpected execute output:\n%s", buf.String())
	}
}
