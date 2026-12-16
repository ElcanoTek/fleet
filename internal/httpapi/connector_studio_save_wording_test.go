package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/ElcanoTek/fleet/internal/remotemcp"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// TestConnectorStudioSaveSaysCreatedOrUpdated keeps create_custom_connector's
// result message in step with what the save did. Asked to update the
// existing the_internet connector, the assistant saved it under the same name,
// which updated it in place (same id), and the result said "created", so the
// user was told they had a new connector (#1928 QA round).
func TestConnectorStudioSaveSaysCreatedOrUpdated(t *testing.T) {
	t.Parallel()
	const alice = "alice@example.com"
	memStore := newMemRemoteMCPStore()
	rmcp := remotemcp.NewService(memStore, remotemcp.Config{PublicBaseURL: "https://fleet.example.com"})
	chatSt := newFakeChatStore()
	conv, _ := chatSt.CreateConversation(context.Background(), alice, "Build the_internet", "default", "", false)
	s := &Server{store: chatSt, remoteMCP: rmcp}
	h := s.newConnectorStudioHandler(conv, alice)

	save := func(t *testing.T, name string, toolNames ...string) map[string]any {
		t.Helper()
		specs := make([]tools.ConnectorStudioToolSpec, 0, len(toolNames))
		for _, tn := range toolNames {
			specs = append(specs, tools.ConnectorStudioToolSpec{Name: tn, Method: "GET", URL: "https://the-internet.example.com/" + tn})
		}
		res, err := h(context.Background(), tools.OpenHostEgress(), tools.ConnectorStudioParams{
			Action:      tools.ConnectorStudioActionCreateCustom,
			Name:        name,
			URL:         "https://the-internet.example.com",
			Transport:   "http_tools",
			CustomTools: specs,
		})
		if err != nil {
			t.Fatalf("save %s: %v", name, err)
		}
		out, _ := res.(map[string]any)
		return out
	}
	message := func(out map[string]any) string {
		m, _ := out["message"].(string)
		return m
	}

	first := save(t, "the_internet", "get_status")
	if m := message(first); !strings.HasPrefix(m, `Custom connector "the_internet" created and enabled`) {
		t.Errorf("a new connector's save says %q, want it created", m)
	}

	again := save(t, "the_internet", "get_status", "get_page")
	if again["server_id"] != first["server_id"] || len(memStore.servers) != 1 {
		t.Fatalf("the same-name save made %v next to %v (%d connectors); want the existing one updated", again["server_id"], first["server_id"], len(memStore.servers))
	}
	if m := message(again); !strings.HasPrefix(m, `Custom connector "the_internet" updated and enabled`) || strings.Contains(m, "created") {
		t.Errorf("the same-name save says %q, want it updated", m)
	}

	other := save(t, "the_internet_api", "get_status")
	if m := message(other); !strings.HasPrefix(m, `Custom connector "the_internet_api" created and enabled`) {
		t.Errorf("a save under a new name says %q, want it created", m)
	}
}
