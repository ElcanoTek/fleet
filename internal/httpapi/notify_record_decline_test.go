// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/store"
)

func useNotifyPolicy(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{}) })
	agentcore.ConfigureAgentPolicy(agentcore.AgentPolicy{
		CriticalToolSuffixes: []string{"deploy_page"},
		CriticalToolModes:    map[string]string{"deploy_page": agentcore.ApprovalModeNotify},
	})
}

// A notify-mode call is recorded instead of staged only when nothing about
// the turn says it must be asked. An administrator's message (ADR-0115), a
// tool from a server the user connected themselves, and a session deny each
// do, so RecordAction declines and writes nothing: the gate then stages the
// call like any other critical tool, and Stage applies the rule.
func TestRecordAction_DeclinesWhatStagingMustDecide(t *testing.T) {
	useNotifyPolicy(t)
	destructive := true
	remoteCatalog := []mcp.ServerTool{
		{ServerName: "pages", Tool: mcp.Tool{Name: "deploy_page"}},
		{ServerName: "user_remote", Tool: mcp.Tool{Name: "deploy_page"}},
		{ServerName: "user_remote", Tool: mcp.Tool{Name: "wipe_deploy_page", Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}}},
	}
	denyAll := NewSessionApprovalRegistry()
	denyAll.RegisterForUser("c1", "owner@example.com", "mcp_pages_deploy_page", SessionApprovalPolicy{Mode: "deny"})

	for _, tc := range []struct {
		name  string
		tool  string
		setup func(a *approvalStager)
		// wantStage is what Stage returns for the same call once the gate
		// falls back to it: "card" for a pending card's id.
		wantStage string
	}{
		{
			name:      "administrator's message",
			tool:      "mcp_pages_deploy_page",
			setup:     func(a *approvalStager) { asAdminTurn(a, agent.InputKindAdminMessage) },
			wantStage: "card",
		},
		{
			name: "administrator's message in an Autonomous chat",
			tool: "mcp_pages_deploy_page",
			setup: func(a *approvalStager) {
				asAdminTurn(a, agent.InputKindAdminMessage)
				a.convApprovalMode = store.ConversationApprovalAutonomous
			},
			wantStage: "card",
		},
		{
			name: "resume of an administrator's message in an Autonomous chat",
			tool: "mcp_pages_deploy_page",
			setup: func(a *approvalStager) {
				asAdminTurn(a, agent.InputKindApprovalResume)
				a.convApprovalMode = store.ConversationApprovalAutonomous
			},
			wantStage: "card",
		},
		{
			name: "user-connected server",
			tool: "mcp_user_remote_deploy_page",
			setup: func(a *approvalStager) {
				a.mcpCatalog = remoteCatalog
				a.dynamicRemoteServers = map[string]bool{"user_remote": true}
			},
			wantStage: "card",
		},
		{
			name: "user-connected server, destructive tool, Auto chat",
			tool: "mcp_user_remote_wipe_deploy_page",
			setup: func(a *approvalStager) {
				a.mcpCatalog = remoteCatalog
				a.dynamicRemoteServers = map[string]bool{"user_remote": true}
				a.convApprovalMode = store.ConversationApprovalAuto
			},
			wantStage: "card",
		},
		{
			name:      "session deny",
			tool:      "mcp_pages_deploy_page",
			setup:     func(a *approvalStager) { a.sessionRegistry = denyAll },
			wantStage: agentcore.PreDeniedSentinel,
		},
		{
			name: "session deny on an administrator's message",
			tool: "mcp_pages_deploy_page",
			setup: func(a *approvalStager) {
				a.sessionRegistry = denyAll
				asAdminTurn(a, agent.InputKindAdminMessage)
			},
			wantStage: agentcore.PreDeniedSentinel,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &recordStageStore{}
			sink := &eventSink{}
			a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "owner@example.com", sink: sink}
			tc.setup(a)

			if err := a.RecordAction(tc.tool, "call-1", `{"slug":"home"}`, "Undo with rollback_page."); !errors.Is(err, agentcore.ErrRecordDeclined) {
				t.Fatalf("RecordAction = %v, want ErrRecordDeclined: a recorded call runs without the card this turn requires", err)
			}
			if st.created != nil {
				t.Fatalf("RecordAction wrote approval row %+v for a call it should leave to staging", st.created)
			}
			if eventNamed(sink, "tool.action_recorded") != nil {
				t.Fatal("RecordAction announced a record for a call it should leave to staging")
			}

			id, err := a.Stage(tc.tool, "call-1", `{"slug":"home"}`)
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}
			switch tc.wantStage {
			case "card":
				if id != "ap-new" || st.created == nil || st.created.Status != "pending" {
					t.Fatalf("Stage = %q (row %+v), want a pending card", id, st.created)
				}
				if want := adminSenderFrom(a.ctx); st.created.AdminEmail != want {
					t.Fatalf("the card records administrator %q, want %q", st.created.AdminEmail, want)
				}
			default:
				if id != tc.wantStage {
					t.Fatalf("Stage = %q, want %q", id, tc.wantStage)
				}
			}
		})
	}
}

// The owner's own turn on the bundle's server records the call as before, and
// so does a session approve: only a deny reaches back into a notify tool.
func TestRecordAction_StillRecordsTheOwnersOwnTurn(t *testing.T) {
	useNotifyPolicy(t)
	approveAll := NewSessionApprovalRegistry()
	approveAll.RegisterForUser("c1", "owner@example.com", "mcp_pages_deploy_page", SessionApprovalPolicy{Mode: "approve"})
	for name, setup := range map[string]func(a *approvalStager){
		"manual":           func(*approvalStager) {},
		"autonomous":       func(a *approvalStager) { a.convApprovalMode = store.ConversationApprovalAutonomous },
		"session approve":  func(a *approvalStager) { a.sessionRegistry = approveAll },
		"chat patrol turn": func(a *approvalStager) { a.inputKind = agent.InputKindChatPatrol },
		"another server is user-connected": func(a *approvalStager) {
			a.mcpCatalog = []mcp.ServerTool{
				{ServerName: "pages", Tool: mcp.Tool{Name: "deploy_page"}},
				{ServerName: "user_remote", Tool: mcp.Tool{Name: "deploy_page"}},
			}
			a.dynamicRemoteServers = map[string]bool{"user_remote": true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := &recordStageStore{}
			sink := &eventSink{}
			a := &approvalStager{ctx: context.Background(), store: st, conversationID: "c1", userEmail: "owner@example.com", sink: sink}
			setup(a)
			if err := a.RecordAction("mcp_pages_deploy_page", "call-1", `{"slug":"home"}`, ""); err != nil {
				t.Fatalf("RecordAction: %v", err)
			}
			if st.created == nil || eventNamed(sink, "tool.action_recorded") == nil {
				t.Fatal("the owner's notify-mode call was not recorded")
			}
		})
	}
}

// asAdminTurn makes a a turn of inputKind carrying out an administrator's
// message, with the administrator in its context as the queue drain puts it.
func asAdminTurn(a *approvalStager, inputKind string) {
	a.inputKind = inputKind
	a.ctx = withAdminSender(a.ctx, "admin@example.com")
}
