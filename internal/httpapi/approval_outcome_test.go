package httpapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/store"
)

func TestApprovalOutcomeFlags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		a    store.Approval
		want map[string]any
	}{
		{
			name: "rejected has no execution flags",
			a:    store.Approval{Status: "rejected", ResultText: "User declined this action."},
			want: nil,
		},
		{
			name: "a record row declined because its record could not be written is not run",
			a:    store.Approval{Status: "rejected", ResultText: abandonedRecordText},
			want: map[string]any{"not_run": true},
		},
		{
			name: "pending has no execution flags",
			a:    store.Approval{Status: "pending"},
			want: nil,
		},
		{
			name: "failed execution echoes is_err true",
			a: store.Approval{
				Status:     "approved",
				ResultText: "send failed: boom",
				IsErr:      sql.NullBool{Valid: true, Bool: true},
			},
			want: map[string]any{"is_err": true},
		},
		{
			name: "successful execution echoes is_err false",
			a: store.Approval{
				Status:     "approved",
				ResultText: `{"status_code":202}`,
				IsErr:      sql.NullBool{Valid: true, Bool: false},
			},
			want: map[string]any{"is_err": false},
		},
		{
			name: "in-flight claim sentinel is executing, not success",
			a: store.Approval{
				Status:     "approved",
				ResultText: approvalExecutingSentinel,
			},
			want: map[string]any{"executing": true},
		},
		{
			name: "legacy approved row without is_err is execution_unknown",
			a: store.Approval{
				Status:     "approved",
				ResultText: `{"status_code":202}`,
			},
			want: map[string]any{"execution_unknown": true},
		},
		{
			name: "legacy suggestion approval proves atomic model pin succeeded",
			a:    store.Approval{ToolName: "suggest_advanced_model", Status: "approved"},
			want: map[string]any{"is_err": false},
		},
		{
			name: "legacy completed preview dismissal is known success",
			a:    store.Approval{ToolName: "preview_email", Status: "approved", ResultText: "Preview dismissed by user. No email was sent."},
			want: map[string]any{"is_err": false},
		},
		{
			name: "legacy preview without fixed result remains unknown",
			a:    store.Approval{ToolName: "preview_email", Status: "approved"},
			want: map[string]any{"execution_unknown": true},
		},
		{
			name: "legacy notify record is completed success, not unknown",
			a: store.Approval{
				Status:     "approved",
				ResultText: notifyRecordResultPrefix + ": this tool is declared notify-mode in the client bundle. Undo with rollback.",
			},
			want: map[string]any{"is_err": false},
		},
		{
			name: "a record whose call returned an unknown outcome is execution_unknown, not a legacy success",
			a: store.Approval{
				Status:     "approved",
				ResultText: store.NotifyRecordUnknownPrefix + ": this chat is in Autonomous mode.",
			},
			want: map[string]any{"execution_unknown": true},
		},
		{
			name: "a record the run's end refused is not run",
			a: store.Approval{
				Status:     "approved",
				ResultText: store.RefusedRecordText(agentcore.NotRunRefusal),
				IsErr:      sql.NullBool{Valid: true, Bool: true},
			},
			want: map[string]any{"is_err": true, "not_run": true},
		},
		{
			name: "a record that could not be written is not run",
			a: store.Approval{
				Status:     "approved",
				ResultText: store.RefusedRecordText(unwrittenRecordRefusal),
				IsErr:      sql.NullBool{Valid: true, Bool: true},
			},
			want: map[string]any{"is_err": true, "not_run": true},
		},
		{
			name: "a tool's own output ending with the not-run text is a failure, not not run",
			a: store.Approval{
				Status:     "approved",
				ResultText: "upstream said: " + agentcore.NotRunRefusal,
				IsErr:      sql.NullBool{Valid: true, Bool: true},
			},
			want: map[string]any{"is_err": true},
		},
		{
			name: "known is_err wins over sentinel text",
			a: store.Approval{
				Status:     "approved",
				ResultText: approvalExecutingSentinel,
				IsErr:      sql.NullBool{Valid: true, Bool: false},
			},
			want: map[string]any{"is_err": false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := approvalOutcomeFlags(&tc.a)
			if len(got) != len(tc.want) {
				t.Fatalf("flags = %#v, want %#v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("flags[%q] = %#v, want %#v", k, got[k], v)
				}
			}
		})
	}
}

func TestHandleApproval_IdempotentEchoesExecutionOutcome(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		approval   store.Approval
		wantErr    *bool
		executing  bool
		unknown    bool
		wantStatus string
	}{
		{
			name: "failed tool retry includes is_err",
			approval: store.Approval{
				ID: "a", ConversationID: "c", UserEmail: "u@example.com",
				ToolName: "mcp_pages_deploy_page", Status: "approved",
				ResultText: "action failed: boom",
				IsErr:      sql.NullBool{Valid: true, Bool: true},
			},
			wantErr:    boolPtr(true),
			wantStatus: "approved",
		},
		{
			name: "successful tool retry includes is_err false",
			approval: store.Approval{
				ID: "a", ConversationID: "c", UserEmail: "u@example.com",
				ToolName: "mcp_pages_deploy_page", Status: "approved",
				ResultText: "ok",
				IsErr:      sql.NullBool{Valid: true, Bool: false},
			},
			wantErr:    boolPtr(false),
			wantStatus: "approved",
		},
		{
			name: "in-flight sentinel is executing",
			approval: store.Approval{
				ID: "a", ConversationID: "c", UserEmail: "u@example.com",
				ToolName: "mcp_pages_deploy_page", Status: "approved",
				ResultText: approvalExecutingSentinel,
			},
			executing:  true,
			wantStatus: "approved",
		},
		{
			name: "legacy approved row is execution_unknown",
			approval: store.Approval{
				ID: "a", ConversationID: "c", UserEmail: "u@example.com",
				ToolName: "mcp_pages_deploy_page", Status: "approved",
				ResultText: "ok",
			},
			unknown:    true,
			wantStatus: "approved",
		},
		{
			name: "rejected has no execution flags",
			approval: store.Approval{
				ID: "a", ConversationID: "c", UserEmail: "u@example.com",
				ToolName: "mcp_pages_deploy_page", Status: "rejected",
				ResultText: "User declined this action.",
			},
			wantStatus: "rejected",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &expiredClickFakeStore{approval: tc.approval}
			s := &Server{store: fake}
			req := httptest.NewRequest(http.MethodPost, "/conversations/c/approvals/a",
				strings.NewReader(`{"approved":true}`))
			req = req.WithContext(asUser(req.Context(), "u@example.com"))
			rec := httptest.NewRecorder()
			s.handleApproval(rec, req, "c", "a")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Status           string `json:"status"`
				ResultText       string `json:"result_text"`
				IsErr            *bool  `json:"is_err"`
				Executing        bool   `json:"executing"`
				ExecutionUnknown bool   `json:"execution_unknown"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if resp.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", resp.Status, tc.wantStatus)
			}
			if tc.wantErr != nil {
				if resp.IsErr == nil || *resp.IsErr != *tc.wantErr {
					t.Errorf("is_err = %v, want %v", resp.IsErr, *tc.wantErr)
				}
			} else if resp.IsErr != nil {
				t.Errorf("is_err = %v, want omitted", *resp.IsErr)
			}
			if resp.Executing != tc.executing {
				t.Errorf("executing = %v, want %v", resp.Executing, tc.executing)
			}
			if resp.ExecutionUnknown != tc.unknown {
				t.Errorf("execution_unknown = %v, want %v", resp.ExecutionUnknown, tc.unknown)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

// testdata/contracts/approval-record-outcomes.json is how a reload reads the
// rows a record ends as: its status, result text, `recorded`, and outcome
// flags (approvalOutcomeFlags). The web hydrates each with its own reader
// (history.ts, approvalRecordOutcomes.contract.test.ts), with the flags and
// without them, so its text fallbacks cannot drift from the Go texts.
// Regenerate after changing a record text or a flag:
//
//	go test ./internal/httpapi -run TestApprovalRecordOutcomesContract -update
func TestApprovalRecordOutcomesContract(t *testing.T) {
	t.Parallel()
	const reason = ": this chat is in Autonomous mode."
	failed := sql.NullBool{Valid: true, Bool: true}
	type entry struct {
		Name       string         `json:"name"`
		Status     string         `json:"status"`
		ResultText string         `json:"result_text"`
		Recorded   bool           `json:"recorded"`
		Flags      map[string]any `json:"flags"`
	}
	rows := []struct {
		name string
		a    store.Approval
	}{
		{"a record whose call is still running", store.Approval{Status: "approved", ResultText: store.NotifyRecordRunningPrefix + reason}},
		{"a record that ran", store.Approval{Status: "approved", ResultText: notifyRecordResultPrefix + reason, IsErr: sql.NullBool{Valid: true}}},
		// Written before is_err existed: it reads as ran, as it always has.
		{"a record from before outcomes were recorded", store.Approval{Status: "approved", ResultText: notifyRecordResultPrefix + reason}},
		{"a record whose call failed", store.Approval{Status: "approved", ResultText: notifyRecordResultPrefix + reason, IsErr: failed}},
		{"a record whose call's outcome is unknown", store.Approval{Status: "approved", ResultText: store.NotifyRecordUnknownPrefix + reason}},
		{"a record the run's end refused", store.Approval{Status: "approved", ResultText: store.RefusedRecordText(agentcore.NotRunRefusal), IsErr: failed}},
		{"a record whose checks failed unexpectedly before it ran", store.Approval{Status: "approved", ResultText: store.RefusedRecordText(agentcore.NotRunCheckFailedRefusal), IsErr: failed}},
		{"a record refused by its argument check", store.Approval{Status: "approved", ResultText: store.RefusedRecordText("invalid arguments: unexpected end of JSON input"), IsErr: failed}},
		{"a record whose write committed after it failed", store.Approval{Status: "approved", ResultText: store.RefusedRecordText(unwrittenRecordRefusal), IsErr: failed}},
		{"a record row declined because its record could not be written", store.Approval{Status: "rejected", ResultText: abandonedRecordText}},
		{"a person's decline", store.Approval{Status: "rejected", ResultText: "User declined this action."}},
	}
	got := make([]entry, 0, len(rows))
	for _, row := range rows {
		flags := approvalOutcomeFlags(&row.a)
		if flags == nil {
			flags = map[string]any{}
		}
		got = append(got, entry{Name: row.name, Status: row.a.Status, ResultText: row.a.ResultText, Recorded: isNotifyRecordResult(row.a.ResultText), Flags: flags})
	}
	body, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("..", "..", "testdata", "contracts", "approval-record-outcomes.json")
	if *updateContract {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (regenerate with -update)", err)
	}
	if string(want) != string(body) {
		t.Errorf("%s is stale; regenerate with -update.\nwant:\n%s\ngot:\n%s", path, want, body)
	}
}
