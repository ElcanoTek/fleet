package agentcore

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

// TestMCPHouseConnectorDownloads_NamedAccountSeatVaultsLikeDefaultSeat binds
// a bundled Pages connector through the real selection path under a named
// account ({pages, acct2} registers as pages_acct2) and calls its tool through
// the built roster. The seat is the same bundled connector as the default
// seat, so its signed export links must be vaulted into fleet-download://
// handles: a raw link would put the bearer token into model context, SSE and
// logs, and download_url could not fetch it under sealed egress (F-242).
//
// An independent bundle server whose NAME merely extends "pages"
// (pages_archive, its own catalog entry) is not the Pages connector and must
// not be trusted to mint handles: the seat's identity comes from the catalog
// entry it was bound from, never from a name prefix.
func TestMCPHouseConnectorDownloads_NamedAccountSeatVaultsLikeDefaultSeat(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	script, err := filepath.Abs(filepath.Join("testdata", "pages_export_server.py"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXPORT_TOKEN_ACCT2", "acct2-secret-tok")

	bases := map[string]MCPServerBase{
		"pages":         {Command: python, Args: []string{script}, BaseEnv: map[string]string{"EXPORT_TOKEN": "default-secret-tok"}},
		"pages_archive": {Command: python, Args: []string{script}, BaseEnv: map[string]string{"EXPORT_TOKEN": "archive-secret-tok"}},
	}
	selection := MCPSelection{{Server: "pages"}, {Server: "pages", Account: "acct2"}, {Server: "pages_archive"}}

	client := mcp.NewClient()
	t.Cleanup(func() { _ = client.Close() })
	registered, err := BindMCPSelection(context.Background(), client, selection, bases, "")
	if err != nil {
		t.Fatalf("BindMCPSelection: %v", err)
	}
	if len(registered) != 3 {
		t.Fatalf("registered = %v, want pages, pages_acct2 and pages_archive", registered)
	}

	built, _, err := buildFantasyTools(context.Background(), nil, client.GetAllTools(), NewLocalMCPBroker(client), nil, nil, nil, nil, toolBuildConfig{})
	if err != nil {
		t.Fatalf("buildFantasyTools: %v", err)
	}
	byName := map[string]fantasy.AgentTool{}
	for _, tool := range built {
		byName[tool.Info().Name] = tool
	}

	for _, tc := range []struct {
		tool       string
		secret     string
		wantHandle bool
	}{
		{"mcp_pages_get_page_data", "default-secret-tok", true},
		{"mcp_pages_acct2_get_page_data", "acct2-secret-tok", true},
		{"mcp_pages_archive_get_page_data", "archive-secret-tok", false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			tool, ok := byName[tc.tool]
			if !ok {
				t.Fatalf("roster has no %s", tc.tool)
			}
			resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "tc-" + tc.tool, Input: `{}`})
			if err != nil || resp.IsError {
				t.Fatalf("Run = (%+v, %v)", resp, err)
			}
			gotHandle := strings.Contains(resp.Content, "fleet-download://")
			if gotHandle != tc.wantHandle {
				t.Fatalf("handle minted = %v, want %v; content=%s", gotHandle, tc.wantHandle, resp.Content)
			}
			if tc.wantHandle && strings.Contains(resp.Content, tc.secret) {
				t.Fatalf("response leaked the signed export token %q: %s", tc.secret, resp.Content)
			}
		})
	}
}
