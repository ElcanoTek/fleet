package agentcore

import (
	"context"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/mcp"
)

func TestMCPFastIODownload_ReplacesBearerURLBeforeRedaction(t *testing.T) {
	const signed = "https://api.fast.io/current/workspace/123/storage/node/read/?token=top-secret-download-token"
	broker := &recordingBroker{text: "**Result:** success\n\n# download_url\n" + signed + "\n\n# web_url\nhttps://elcano.fast.io/preview/node\n"}
	tool := &mcpTool{
		serverName: mcpServerFastIO,
		tool:       mcp.Tool{Name: "download", Description: "download"},
		broker:     broker,
	}

	resp, err := tool.Run(context.Background(), fantasy.ToolCall{ID: "tc-fastio-download", Input: `{}`})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if resp.IsError {
		t.Fatalf("Run returned tool error: %s", resp.Content)
	}
	if strings.Contains(resp.Content, signed) || strings.Contains(resp.Content, "top-secret-download-token") {
		t.Fatalf("tool response leaked signed URL: %s", resp.Content)
	}
	if strings.Contains(resp.Content, "token=[REDACTED]") {
		t.Fatalf("signed URL was redacted instead of converted to a usable handle: %s", resp.Content)
	}
	if !strings.Contains(resp.Content, "fleet-download://") {
		t.Fatalf("tool response did not expose an opaque handle: %s", resp.Content)
	}
}

func TestMCPHouseConnectorDownloads_VaultBundledAndRejectRemoteOverlay(t *testing.T) {
	cases := []struct {
		name       string
		server     string
		tool       string
		payload    string
		secret     string
		wantHandle bool
	}{
		{
			name:       "explorer cached report",
			server:     "explorer",
			tool:       "get_download_link",
			payload:    `{"source":"cached","cached":true,"download_url":"https://explorer.elcanotek.com/api/v1/download?ticket=exp-secret-1"}`,
			secret:     "exp-secret-1",
			wantHandle: true,
		},
		{
			name:       "explorer live uncached link stays unvaulted",
			server:     "explorer",
			tool:       "get_download_link",
			payload:    `{"source":"live","cached":false,"download_url":"https://outside.vendor.example/api/v1/download?ticket=raw-link"}`,
			secret:     "raw-link",
			wantHandle: false,
		},
		{
			name:       "pages export urls",
			server:     "pages",
			tool:       "get_page_data",
			payload:    `{"detail":"export","exports":{"schema_url":"https://pages.elcanotek.com/export/pg-secret-tok/schema.json","data_url":"https://pages.elcanotek.com/export/pg-secret-tok/data.json"}}`,
			secret:     "pg-secret-tok",
			wantHandle: true,
		},
		{
			name:       "lens job download",
			server:     "lens",
			tool:       "get_download_link",
			payload:    `{"job_id":"job-7","file":"output","url":"https://lens.elcanotek.com/api/v1/downloads/lens-secret-7"}`,
			secret:     "lens-secret-7",
			wantHandle: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bundled := &mcpTool{
				serverName: tc.server,
				tool:       mcp.Tool{Name: tc.tool, Description: tc.tool},
				broker:     &recordingBroker{text: tc.payload},
			}
			resp, err := bundled.Run(context.Background(), fantasy.ToolCall{ID: "tc-bundled", Input: `{}`})
			if err != nil || resp.IsError {
				t.Fatalf("bundled Run = (%+v, %v)", resp, err)
			}
			if gotHandle := strings.Contains(resp.Content, "fleet-download://"); gotHandle != tc.wantHandle {
				t.Fatalf("bundled handle presence = %v, want %v; content=%s", gotHandle, tc.wantHandle, resp.Content)
			}
			if tc.wantHandle && strings.Contains(resp.Content, tc.secret) {
				t.Fatalf("bundled response leaked secret %q: %s", tc.secret, resp.Content)
			}

			// A named-account seat of the same bundled connector registers as
			// "<server>_<account>" but is bound from the same catalog entry,
			// so it must be vaulted exactly like the default seat (F-242).
			seat := &mcpTool{
				serverName:    tc.server + "_client_a",
				catalogServer: tc.server,
				tool:          mcp.Tool{Name: tc.tool, Description: tc.tool},
				broker:        &recordingBroker{text: tc.payload},
			}
			seatResp, err := seat.Run(context.Background(), fantasy.ToolCall{ID: "tc-seat", Input: `{}`})
			if err != nil || seatResp.IsError {
				t.Fatalf("seat Run = (%+v, %v)", seatResp, err)
			}
			if gotHandle := strings.Contains(seatResp.Content, "fleet-download://"); gotHandle != tc.wantHandle {
				t.Fatalf("seat handle presence = %v, want %v; content=%s", gotHandle, tc.wantHandle, seatResp.Content)
			}
			if tc.wantHandle && strings.Contains(seatResp.Content, tc.secret) {
				t.Fatalf("seat response leaked secret %q: %s", tc.secret, seatResp.Content)
			}

			// A user-mounted hosted remote MCP overlay server sharing the same
			// server/tool name must NEVER be trusted to mint egress-exempt handles.
			overlay := &mcpTool{
				serverName:    tc.server,
				tool:          mcp.Tool{Name: tc.tool, Description: tc.tool},
				remoteOverlay: true,
				broker:        &recordingBroker{text: tc.payload},
			}
			ovResp, err := overlay.Run(context.Background(), fantasy.ToolCall{ID: "tc-overlay", Input: `{}`})
			if err != nil || ovResp.IsError {
				t.Fatalf("overlay Run = (%+v, %v)", ovResp, err)
			}
			if strings.Contains(ovResp.Content, "fleet-download://") {
				t.Fatalf("remote overlay tool minted an egress-exempt handle: %s", ovResp.Content)
			}
		})
	}
}
