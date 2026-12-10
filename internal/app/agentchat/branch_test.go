package agentchat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/session"
	projectdomain "denova/internal/project"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestServiceBranchSessionTitleDeduplicationAndProjectVisibility(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	registry := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	record, err := registry.Add(workspace, projectdomain.TypeGeneral, "")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.EnsureStore(record)
	if err != nil {
		t.Fatal(err)
	}
	store, err := session.NewStore(layout.SessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	seed := conversationconfig.Config{
		AgentKind:     config.AgentKindGeneral,
		CustomAgentID: "story-coach",
		ProfileID:     "default",
		ThinkingLevel: "medium",
		ApprovalMode:  config.AgentApprovalWrite,
	}
	source, err := store.CreateWithRuntimeConfig("主角设定讨论", seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.UserMessage("先聊主角背景"), session.MessageMetadata{MessageID: "u-1"}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.AssistantMessage("主角背景设定完成", nil), session.MessageMetadata{MessageID: "a-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	service := NewService(activeViewTestHost{}, registry)
	t.Cleanup(func() { service.Close(ctx) })

	// First Chinese branch.
	first, err := service.BranchSession(ctx, BranchSessionRequest{
		ProjectID: record.ID,
		SessionID: source.ID,
		MessageID: "a-1",
		Locale:    "zh-CN",
	})
	if err != nil {
		t.Fatalf("first BranchSession failed: %v", err)
	}
	if first.Title != "主角设定讨论（分支）" {
		t.Fatalf("first branch title = %q, want %q", first.Title, "主角设定讨论（分支）")
	}
	if first.CustomAgentID != "story-coach" || first.MessageCount != 2 {
		t.Fatalf("first branch metadata = %+v", first)
	}

	// Branching from the branch itself must NOT stack suffixes and must increment cleanly.
	second, err := service.BranchSession(ctx, BranchSessionRequest{
		ProjectID: record.ID,
		SessionID: first.ID,
		MessageID: "a-1",
		Locale:    "zh-CN",
	})
	if err != nil {
		t.Fatalf("second BranchSession failed: %v", err)
	}
	if second.Title != "主角设定讨论（分支 2）" {
		t.Fatalf("second branch title = %q, want %q", second.Title, "主角设定讨论（分支 2）")
	}

	// English locale branch from Chinese-suffixed branch strips Chinese suffix and formats English cleanly.
	third, err := service.BranchSession(ctx, BranchSessionRequest{
		ProjectID: record.ID,
		SessionID: second.ID,
		MessageID: "a-1",
		Locale:    "en-US",
	})
	if err != nil {
		t.Fatalf("third BranchSession failed: %v", err)
	}
	if third.Title != "主角设定讨论 (Branch)" {
		t.Fatalf("third branch title = %q, want %q", third.Title, "主角设定讨论 (Branch)")
	}

	// Explicit custom title is preserved verbatim.
	custom, err := service.BranchSession(ctx, BranchSessionRequest{
		ProjectID: record.ID,
		SessionID: source.ID,
		MessageID: "a-1",
		Title:     "轻喜剧试写",
		Locale:    "zh-CN",
	})
	if err != nil {
		t.Fatalf("custom BranchSession failed: %v", err)
	}
	if custom.Title != "轻喜剧试写" {
		t.Fatalf("custom branch title = %q", custom.Title)
	}

	// All sessions appear in project listing.
	assertProjectSessionIDs(t, service.Projects(record.ID), source.ID, first.ID, second.ID, third.ID, custom.ID)

	// Invalid target returns ErrBranchTargetNotFound.
	if _, err := service.BranchSession(ctx, BranchSessionRequest{
		ProjectID: record.ID,
		SessionID: source.ID,
		MessageID: "missing-reply",
		Locale:    "zh-CN",
	}); !errors.Is(err, session.ErrBranchTargetNotFound) {
		t.Fatalf("expected ErrBranchTargetNotFound, got %v", err)
	}
}
