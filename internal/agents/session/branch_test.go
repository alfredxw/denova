package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func testPNGDataURL() string {
	// Valid 1x1 transparent PNG.
	raw := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
		0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
		0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
}

func TestStoreBranchNativeMultiTurnWithAssetsAndIndependence(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	store, err := NewStore(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	seed := conversationconfig.Config{
		AgentKind:     config.AgentKindGeneral,
		CustomAgentID: "editor-agent",
		ProfileID:     "profile-1",
		ThinkingLevel: "medium",
		ApprovalMode:  config.AgentApprovalWrite,
	}
	source, err := store.CreateWithRuntimeConfig("Character Discussion", seed)
	if err != nil {
		t.Fatal(err)
	}

	// Materialize a real user image attachment in the source session scope.
	attachments, err := agentattachment.Materialize(
		stateRoot,
		agentattachment.SessionScope(source.ID),
		"cmd-1",
		[]agentattachment.Upload{{Name: "ref.png", MediaType: "image/png", DataURL: testPNGDataURL()}},
	)
	if err != nil {
		t.Fatal(err)
	}
	userMsg1 := agentschema.UserMessageWithAttachments("Let's plan the protagonist.", attachments)
	if err := source.AppendWithMetadata(userMsg1, MessageMetadata{MessageID: "msg-user-1", RunID: "run-1", AgentCycle: 1}); err != nil {
		t.Fatal(err)
	}

	// Persist a real tool artifact in the source session artifact store.
	writer, err := source.ToolArtifactStore().BeginToolArtifact(ctx, agenttool.ToolArtifactRequest{
		ToolCallID: "call-1",
		Purpose:    agentschema.ToolArtifactPurposeCompleteToolOutput,
		MIMEType:   "text/plain",
		Extension:  ".txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("full artifact content")); err != nil {
		t.Fatal(err)
	}
	artifactRef, err := writer.Commit()
	if err != nil {
		t.Fatal(err)
	}

	// Record a display tool event referencing the artifact, followed by tool call/result context messages.
	if err := source.AppendDisplayEvent(DisplayEvent{
		ID:      "call-1",
		Role:    "tool_call",
		Name:    "read_file",
		Args:    `{"path":"notes.md"}`,
		Status:  "success",
		Result:  "Saved output to " + artifactRef.ReadablePath,
		RunID:   "run-1",
		AgentCycle: 1,
	}); err != nil {
		t.Fatal(err)
	}
	callMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{{
		ID:       "call-1",
		Type:     "function",
		Function: agentschema.FunctionCall{Name: "read_file", Arguments: `{"path":"notes.md"}`},
	}})
	toolMsg := &agentschema.Message{
		Role:       agentschema.ToolRole,
		ToolCallID: "call-1",
		ToolName:   "read_file",
		Content:    "Read complete: " + artifactRef.ReadablePath,
		ToolResult: &agentschema.ToolResultSummary{
			Status:          agentschema.ToolResultSuccess,
			ResultRetention: agentschema.ToolResultProtected,
			Artifacts:       []agentschema.ToolArtifactRef{artifactRef},
			ContextHints: &agentschema.ToolResultContextHints{
				Recovery: agentschema.ToolResultRecoveryHint{ArtifactPath: artifactRef.ReadablePath},
			},
			ProtectedReceipt: &agentschema.ToolResultProtectedReceipt{
				Outcome: "wrote " + artifactRef.ReadablePath,
			},
		},
	}
	if err := source.AppendContextMessages(callMsg, toolMsg); err != nil {
		t.Fatal(err)
	}

	// Commit turn 1 final assistant reply plus trailing turn metadata.
	if err := source.AppendWithMetadata(agentschema.AssistantMessage("Protagonist draft ready.", nil), MessageMetadata{
		MessageID:    "msg-assistant-1",
		RunID:        "run-1",
		AgentCycle:   1,
		AgentKind:    config.AgentKindGeneral,
		DisplayPhase: DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendDisplayEvent(DisplayEvent{
		ID:          "usage-1",
		Role:        "token_usage",
		RunID:       "run-1",
		AgentCycle:  1,
		TotalTokens: 420,
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendDisplayEvent(DisplayEvent{
		ID:        "summary-1",
		Role:      "execution_summary",
		RunID:     "run-1",
		RunStatus: "completed",
	}); err != nil {
		t.Fatal(err)
	}

	// Add turn 2 after the branch anchor.
	if err := source.AppendWithMetadata(agentschema.UserMessage("Go suspense direction."), MessageMetadata{MessageID: "msg-user-2", RunID: "run-2", AgentCycle: 1}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.AssistantMessage("Suspense outline.", nil), MessageMetadata{
		MessageID:    "msg-assistant-2",
		RunID:        "run-2",
		AgentCycle:   1,
		DisplayPhase: DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendDisplayEvent(DisplayEvent{
		ID:          "usage-2",
		Role:        "token_usage",
		RunID:       "run-2",
		AgentCycle:  1,
		TotalTokens: 999,
	}); err != nil {
		t.Fatal(err)
	}

	// Branch from turn 1.
	branched, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "msg-assistant-1",
		Title:           "Character Discussion (Branch)",
	})
	if err != nil {
		t.Fatalf("Branch failed: %v", err)
	}
	if branched.ID == source.ID {
		t.Fatal("branched session reused source session ID")
	}
	if branched.Title() != "Character Discussion (Branch)" {
		t.Fatalf("branched title = %q", branched.Title())
	}
	cfg, ok := branched.RuntimeConfig()
	if !ok || cfg.CustomAgentID != "editor-agent" || cfg.ProfileID != "profile-1" || cfg.Revision != 1 {
		t.Fatalf("branched runtime config = %+v ok=%v", cfg, ok)
	}

	// Check canonical messages in branched session: turn 1 + tool pair only, no turn 2.
	canonical, err := branched.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(canonical) != 4 {
		t.Fatalf("branched canonical count = %d, want 4", len(canonical))
	}
	if canonical[0].Content != "Let's plan the protagonist." || canonical[3].Content != "Protagonist draft ready." {
		t.Fatalf("unexpected branched messages: %+v", canonical)
	}

	// Verify user attachment was copied into branched session scope and rewritten.
	if len(canonical[0].Attachments) != 1 {
		t.Fatalf("expected 1 attachment, got %+v", canonical[0].Attachments)
	}
	branchedAtt := canonical[0].Attachments[0]
	if !strings.HasPrefix(branchedAtt.Path, agentattachment.ScopePrefix(agentattachment.SessionScope(branched.ID))) {
		t.Fatalf("branched attachment path = %q, not in branched scope", branchedAtt.Path)
	}
	if _, err := agentattachment.ProjectFiles(stateRoot, agentattachment.SessionScope(branched.ID), canonical[0].Attachments); err != nil {
		t.Fatalf("ProjectFiles on branch failed: %v", err)
	}
	if _, err := agentattachment.ReadImage(stateRoot, agentattachment.SessionScope(branched.ID), branchedAtt.ID); err != nil {
		t.Fatalf("ReadImage on branch failed: %v", err)
	}

	// Verify tool artifact was copied into branched session artifact directory and every path rewritten.
	branchedToolMsg := canonical[2]
	if branchedToolMsg.ToolResult == nil || len(branchedToolMsg.ToolResult.Artifacts) != 1 {
		t.Fatalf("missing branched tool artifacts: %+v", branchedToolMsg)
	}
	newArtifactPath := branchedToolMsg.ToolResult.Artifacts[0].ReadablePath
	if !strings.HasPrefix(newArtifactPath, branched.ID+".jsonl.artifacts/") {
		t.Fatalf("branched artifact path = %q", newArtifactPath)
	}
	if !strings.Contains(branchedToolMsg.Content, newArtifactPath) ||
		branchedToolMsg.ToolResult.ContextHints.Recovery.ArtifactPath != newArtifactPath ||
		!strings.Contains(branchedToolMsg.ToolResult.ProtectedReceipt.Outcome, newArtifactPath) {
		t.Fatalf("artifact path rewrite incomplete: content=%q hints=%+v receipt=%+v",
			branchedToolMsg.Content, branchedToolMsg.ToolResult.ContextHints, branchedToolMsg.ToolResult.ProtectedReceipt)
	}
	resolver := branched.ToolArtifactStore().(agenttool.ToolArtifactPathResolver)
	resolvedArtifact, err := resolver.ResolveToolArtifactPath(ctx, newArtifactPath)
	if err != nil {
		t.Fatalf("ResolveToolArtifactPath on branch failed: %v", err)
	}
	artifactData, err := os.ReadFile(resolvedArtifact)
	if err != nil || string(artifactData) != "full artifact content" {
		t.Fatalf("copied artifact content = %q err=%v", string(artifactData), err)
	}

	// Check UI history includes turn 1 trailing metadata and rewritten display result, and excludes turn 2.
	page, err := branched.ReadHistoryPage(ctx, -1, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawUsage1, sawSummary1, sawTurn2, sawRewrittenDisplay bool
	for _, entry := range page.Entries {
		if entry.ID == "usage-1" && entry.TotalTokens == 420 {
			sawUsage1 = true
		}
		if entry.ID == "summary-1" && entry.Role == "execution_summary" {
			sawSummary1 = true
		}
		if entry.ID == "msg-user-2" || entry.ID == "msg-assistant-2" || entry.ID == "usage-2" {
			sawTurn2 = true
		}
		if entry.ID == "call-1" && strings.Contains(entry.Result, newArtifactPath) {
			sawRewrittenDisplay = true
		}
		if entry.ID == "msg-assistant-1" && !entry.Canonical {
			t.Fatal("branched canonical assistant reply lost Canonical flag")
		}
	}
	if !sawUsage1 || !sawSummary1 || sawTurn2 || !sawRewrittenDisplay {
		t.Fatalf("unexpected branch history: usage1=%v summary1=%v turn2=%v displayRewritten=%v",
			sawUsage1, sawSummary1, sawTurn2, sawRewrittenDisplay)
	}

	// Append independent messages on both sides and confirm complete isolation.
	if err := branched.AppendWithMetadata(agentschema.UserMessage("Try comedy direction."), MessageMetadata{MessageID: "msg-branch-user-2"}); err != nil {
		t.Fatal(err)
	}
	if err := branched.AppendWithMetadata(agentschema.AssistantMessage("Comedy outline.", nil), MessageMetadata{MessageID: "msg-branch-assistant-2"}); err != nil {
		t.Fatal(err)
	}
	sourceMsgs, err := source.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range sourceMsgs {
		if strings.Contains(msg.Content, "Comedy") || strings.Contains(msg.Content, "comedy") {
			t.Fatalf("branch message leaked into source session: %q", msg.Content)
		}
	}

	// Nested branch from the branch's new reply.
	nested, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: branched.ID,
		TargetMessageID: "msg-branch-assistant-2",
		Title:           "Character Discussion (Branch 2)",
	})
	if err != nil {
		t.Fatalf("nested Branch failed: %v", err)
	}
	nestedMsgs, err := nested.ReadCanonicalMessages(ctx)
	if err != nil || len(nestedMsgs) != 6 || nestedMsgs[5].Content != "Comedy outline." {
		t.Fatalf("nested canonical messages = %d err=%v", len(nestedMsgs), err)
	}

	// Deleting the original source session must NOT break attachments or tool artifacts in the branch.
	if err := store.Delete(source.ID); err != nil {
		t.Fatalf("Delete source failed: %v", err)
	}
	if _, err := agentattachment.ReadImage(stateRoot, agentattachment.SessionScope(branched.ID), branchedAtt.ID); err != nil {
		t.Fatalf("branch attachment broke after source delete: %v", err)
	}
	if _, err := resolver.ResolveToolArtifactPath(ctx, newArtifactPath); err != nil {
		t.Fatalf("branch tool artifact broke after source delete: %v", err)
	}
}

func TestStoreBranchBakesNativeAskAnswersAndCancelsAbandonedPending(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	source, err := store.Create("Ask session")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.UserMessage("Pick a genre."), MessageMetadata{MessageID: "u-1", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	if err := source.RecordDisplayAsk(DisplayEvent{
		ID:     "ask-answered",
		Role:   "ask",
		Status: AskPending,
		RunID:  "run-1",
		Ask: &AskInteraction{
			Schema: "ask.pending.v1",
			ID:     "ask-answered",
			Status: AskPending,
			Questions: []AskQuestion{{
				ID:       "q1",
				Question: "Genre?",
				Options:  []AskOption{{ID: "opt-comedy", Label: "Comedy"}},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.RecordDisplayAsk(DisplayEvent{
		ID:     "ask-abandoned",
		Role:   "ask",
		Status: AskPending,
		RunID:  "run-0",
		Ask: &AskInteraction{
			Schema:    "ask.pending.v1",
			ID:        "ask-abandoned",
			Status:    AskPending,
			Questions: []AskQuestion{{ID: "q0", Question: "Abandoned?"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Write the Native agent_session interaction answer directly into source journal.
	agentKey := agentsession.Key{Namespace: "test", ID: source.ID}
	answerPayload, err := json.Marshal(struct {
		RunID         string                                `json:"run_id"`
		InteractionID string                                `json:"interaction_id"`
		State         string                                `json:"state"`
		Resolution    agentinteraction.InteractionResolution `json:"resolution"`
	}{
		RunID:         "run-1",
		InteractionID: "ask-answered",
		State:         "answered",
		Resolution: agentinteraction.InteractionResolution{
			Answers: []agentinteraction.InteractionAnswer{{QuestionID: "q1", Values: []string{"opt-comedy"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srcLog, err := OpenStoreAgentLog(ctx, store.dir, "", source.ID, "", agentKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcLog.Append(ctx, 0, agentsession.Record{
		Kind:    "turn.interaction_response",
		Version: 1,
		Data:    answerPayload,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srcLog.Close(); err != nil {
		t.Fatal(err)
	}

	if err := source.AppendWithMetadata(agentschema.AssistantMessage("Let's write a comedy.", nil), MessageMetadata{
		MessageID:    "a-1",
		RunID:        "run-1",
		DisplayPhase: DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}

	branched, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "a-1",
		Title:           "Ask session (Branch)",
	})
	if err != nil {
		t.Fatalf("Branch failed: %v", err)
	}
	branchedKeys, err := ListStoreAgentKeys(ctx, store.dir, branched.ID, false)
	if err != nil || len(branchedKeys) != 0 {
		t.Fatalf("branched session should not copy agent_session streams: keys=%+v err=%v", branchedKeys, err)
	}

	page, err := branched.ReadHistoryPage(ctx, -1, 50)
	if err != nil {
		t.Fatal(err)
	}
	foundAnswered := false
	foundAbandoned := false
	for _, entry := range page.Entries {
		if entry.Ask == nil {
			continue
		}
		if entry.Ask.ID == "ask-answered" {
			foundAnswered = true
			if entry.Ask.Status != AskAnswered || len(entry.Ask.Answers) != 1 || len(entry.Ask.Answers[0].SelectedOptions) != 1 || entry.Ask.Answers[0].SelectedOptions[0].Label != "Comedy" {
				t.Fatalf("baked answered ask mismatch: %+v", entry.Ask)
			}
		}
		if entry.Ask.ID == "ask-abandoned" {
			foundAbandoned = true
			if entry.Ask.Status != AskCancelled || entry.Status != AskCancelled {
				t.Fatalf("abandoned pending ask should be cancelled in branch: %+v", entry)
			}
		}
	}
	if !foundAnswered || !foundAbandoned {
		t.Fatalf("expected both asks in branch history: answered=%v abandoned=%v", foundAnswered, foundAbandoned)
	}
}

func TestStoreBranchExternalNormalSteeredPriorOutputAndIncompleteRejection(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	externalSeed := conversationconfig.Config{
		AgentKind: config.AgentKindGeneral,
		Runtime:   &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "codex-test"}},
	}
	source, err := store.CreateWithRuntimeConfig("External chat", externalSeed)
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := source.RuntimeConfig()
	if !ok {
		t.Fatal("missing runtime config")
	}
	rev := cfg.Revision
	makeExt := func(kind externaljournal.Kind, opID string, data any) externaljournal.Record {
		t.Helper()
		rec, err := externaljournal.NewRecord(kind, opID, rev, data)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	commitExt := func(tx ExternalTransaction) {
		t.Helper()
		if err := source.UpdateExternal(ctx, rev, func(ExternalState) (ExternalTransaction, error) { return tx, nil }); err != nil {
			t.Fatal(err)
		}
	}

	// Op 1: completed normally with one tool artifact and usage.
	writer, err := source.ToolArtifactStore().BeginToolArtifact(ctx, agenttool.ToolArtifactRequest{
		ToolCallID: "ext-exec-1",
		Purpose:    agentschema.ToolArtifactPurposeCompleteToolOutput,
		MIMEType:   "text/plain",
		Extension:  ".txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = writer.Write([]byte("external tool body"))
	extArtifact, err := writer.Commit()
	if err != nil {
		t.Fatal(err)
	}

	commitExt(ExternalTransaction{
		Records:  []externaljournal.Record{makeExt(externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "cmd-1", Fingerprint: "fp-1", Runtime: cfg.Engine(), InputMessageID: "in-1"})},
		Message:  agentschema.UserMessage("First external question"),
		Metadata: MessageMetadata{MessageID: "in-1", RunID: "op-1", AgentOperationID: "op-1", AgentCommandID: "cmd-1"},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.ToolStarted, "op-1", externaljournal.StartedTool{ExecutionID: "ext-exec-1", Tool: "read_file", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.ReadOnly})},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{
			ExecutionID: "ext-exec-1", Success: true, Result: "artifact: " + extArtifact.ReadablePath,
			Receipt: &externaljournal.ToolReceipt{Artifacts: []agentschema.ToolArtifactRef{extArtifact}},
		})},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.OperationClosed, "op-1", externaljournal.Closed{
			Status: externaljournal.Completed, MessageID: "op-1-output", AgentKind: config.AgentKindGeneral,
			Usage: &agentschema.TokenUsage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
		})},
		Message:  agentschema.AssistantMessage("First external answer", nil),
		Metadata: MessageMetadata{MessageID: "op-1-output", RunID: "op-1", AgentOperationID: "op-1", AgentCommandID: "cmd-1", AgentKind: config.AgentKindGeneral},
	})
	// Add a ContextCheckpoint that must be dropped on branch.
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.ContextCheckpoint, "", externaljournal.Checkpoint{
			Version: 1, Summary: "summary", SourceStart: 2, SourceEnd: 5, SourceHash: "abc", Runtime: config.RuntimeCodex, EngineVersion: "1.0",
		})},
	})

	// Op 2: steered mid-run with PriorOutput + unfinished tool before PriorOutput.
	commitExt(ExternalTransaction{
		Records:  []externaljournal.Record{makeExt(externaljournal.OperationAccepted, "op-2", externaljournal.Accepted{CommandID: "cmd-2", Fingerprint: "fp-2", Runtime: cfg.Engine(), InputMessageID: "in-2"})},
		Message:  agentschema.UserMessage("Second external question"),
		Metadata: MessageMetadata{MessageID: "in-2", RunID: "op-2", AgentOperationID: "op-2", AgentCommandID: "cmd-2"},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.ToolStarted, "op-2", externaljournal.StartedTool{ExecutionID: "ext-exec-2", Tool: "search", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.ReadOnly})},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.GuidanceDelivered, "op-2", externaljournal.DeliveredGuidance{CommandID: "cmd-steer-1", MessageID: "in-steer-1", Count: 1})},
		PriorOutput: &ExternalPriorOutput{
			Text: "Part before steer",
			Metadata: MessageMetadata{
				MessageID: "op-2-output-before-1", RunID: "op-2", AgentOperationID: "op-2",
				AgentCommandID: "cmd-2", AgentCycle: 1, AgentKind: config.AgentKindGeneral,
			},
		},
		Message:  agentschema.UserMessage("Actually change direction"),
		Metadata: MessageMetadata{MessageID: "in-steer-1", RunID: "op-2", AgentOperationID: "op-2", AgentCommandID: "cmd-steer-1"},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.ToolFinished, "op-2", externaljournal.FinishedTool{ExecutionID: "ext-exec-2", Success: true, Result: "late tool result"})},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.OperationClosed, "op-2", externaljournal.Closed{
			Status: externaljournal.Completed, MessageID: "op-2-output", AgentKind: config.AgentKindGeneral,
		})},
		Message:  agentschema.AssistantMessage("Part after steer", nil),
		Metadata: MessageMetadata{MessageID: "op-2-output", RunID: "op-2", AgentOperationID: "op-2", AgentCommandID: "cmd-2", AgentKind: config.AgentKindGeneral},
	})

	// Op 3: cancelled with partial final text (must NOT be branchable).
	commitExt(ExternalTransaction{
		Records:  []externaljournal.Record{makeExt(externaljournal.OperationAccepted, "op-3", externaljournal.Accepted{CommandID: "cmd-3", Fingerprint: "fp-3", Runtime: cfg.Engine(), InputMessageID: "in-3"})},
		Message:  agentschema.UserMessage("Cancelled turn"),
		Metadata: MessageMetadata{MessageID: "in-3", RunID: "op-3", AgentOperationID: "op-3", AgentCommandID: "cmd-3"},
	})
	commitExt(ExternalTransaction{
		Records: []externaljournal.Record{makeExt(externaljournal.OperationClosed, "op-3", externaljournal.Closed{
			Status: externaljournal.Cancelled, MessageID: "op-3-output", AgentKind: config.AgentKindGeneral,
		})},
		Message:  agentschema.AssistantMessage("Partial aborted text", nil),
		Metadata: MessageMetadata{MessageID: "op-3-output", RunID: "op-3", AgentOperationID: "op-3", AgentCommandID: "cmd-3", AgentKind: config.AgentKindGeneral},
	})

	// 1. Branch from Op 1 normal completion.
	branch1, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "op-1-output",
		Title:           "External chat (Branch)",
	})
	if err != nil {
		t.Fatalf("branch from op-1 failed: %v", err)
	}
	b1Cfg, ok := branch1.RuntimeConfig()
	if !ok || b1Cfg.Engine().Kind != config.RuntimeCodex {
		t.Fatalf("branch1 did not preserve Codex runtime config: %+v", b1Cfg)
	}
	if err := branch1.ReadExternal(ctx, func(state ExternalState) error {
		if state.Projection.Checkpoint != nil {
			t.Fatal("branch1 should not retain source ContextCheckpoint")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b1Msgs, err := branch1.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// User + external tool call + external tool result + Assistant = 4.
	if len(b1Msgs) != 4 || b1Msgs[3].Content != "First external answer" {
		t.Fatalf("branch1 canonical messages = %d last=%q", len(b1Msgs), b1Msgs[len(b1Msgs)-1].Content)
	}
	if !strings.Contains(b1Msgs[2].Content, branch1.ID+".jsonl.artifacts/") {
		t.Fatalf("branch1 external tool artifact path was not rewritten: %q", b1Msgs[2].Content)
	}

	// 2. Branch from Op 2 steered PriorOutput (same tx as guidance).
	branch2, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "op-2-output-before-1",
		Title:           "External chat (Branch 2)",
	})
	if err != nil {
		t.Fatalf("branch from steered PriorOutput failed: %v", err)
	}
	if err := branch2.ReadExternal(ctx, func(state ExternalState) error {
		return state.Projection.RequireIdle()
	}); err != nil {
		t.Fatalf("branch2 external projection is not idle: %v", err)
	}
	b2Msgs, err := branch2.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Op1(4) + Op2 User(1) + PriorOutput(1) = 6 (guidance and unfinished tool excluded).
	if len(b2Msgs) != 6 || b2Msgs[5].Content != "Part before steer" {
		t.Fatalf("branch2 canonical messages = %d, want 6 ending with PriorOutput", len(b2Msgs))
	}
	for _, msg := range b2Msgs {
		if strings.Contains(msg.Content, "Actually change direction") || strings.Contains(msg.Content, "Part after steer") {
			t.Fatalf("branch2 leaked post-steer message: %q", msg.Content)
		}
	}

	// 3. Cancelled external reply must NOT be marked Canonical or accepted by Branch.
	page, err := source.ReadHistoryPage(ctx, -1, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range page.Entries {
		if entry.ID == "op-3-output" && entry.Canonical {
			t.Fatal("cancelled external output must not be Canonical")
		}
		if entry.ID == "op-2-output-before-1" && !entry.Canonical {
			t.Fatal("steered PriorOutput must be Canonical")
		}
	}
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "op-3-output"}); !errors.Is(err, ErrBranchTargetNotFound) {
		t.Fatalf("expected ErrBranchTargetNotFound for cancelled external reply, got %v", err)
	}
}

func TestStoreBranchBeyondResidentWindowAndAfterClear(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	source, err := store.Create("Long conversation")
	if err != nil {
		t.Fatal(err)
	}
	// Turn 1 (will fall outside the 200-transaction resident window).
	if err := source.AppendWithMetadata(agentschema.UserMessage("Early prompt"), MessageMetadata{MessageID: "u-early"}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.AssistantMessage("Early reply", nil), MessageMetadata{MessageID: "a-early"}); err != nil {
		t.Fatal(err)
	}
	// Push 220 display events so turn 1 leaves the 200-tx resident window.
	for i := 0; i < 220; i++ {
		if err := source.AppendDisplayEvent(DisplayEvent{ID: fmt.Sprintf("ev-%d", i), Role: "thinking", Content: "step"}); err != nil {
			t.Fatal(err)
		}
	}
	if clearErr := appendReleasedClearMarker(source); clearErr != nil {
		t.Fatal(clearErr)
	}
	if err := source.AppendWithMetadata(agentschema.UserMessage("Post-clear prompt"), MessageMetadata{MessageID: "u-post"}); err != nil {
		t.Fatal(err)
	}
	if err := source.AppendWithMetadata(agentschema.AssistantMessage("Post-clear reply", nil), MessageMetadata{MessageID: "a-post"}); err != nil {
		t.Fatal(err)
	}

	// Reopen from disk to ensure resident window is bounded.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Branch from early reply beyond resident window (before clear).
	earlyBranch, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "a-early",
		Title:           "Early branch",
	})
	if err != nil {
		t.Fatalf("Branch from early reply failed: %v", err)
	}
	earlyMsgs, err := earlyBranch.ReadCanonicalMessages(ctx)
	if err != nil || len(earlyMsgs) != 2 || earlyMsgs[1].Content != "Early reply" {
		t.Fatalf("earlyBranch canonical = %d err=%v", len(earlyMsgs), err)
	}

	// Branch from post-clear reply: model context starts after clear while UI preserves history.
	postBranch, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: source.ID,
		TargetMessageID: "a-post",
		Title:           "Post-clear branch",
	})
	if err != nil {
		t.Fatalf("Branch from post-clear reply failed: %v", err)
	}
	postMsgs, err := postBranch.ReadCanonicalMessages(ctx)
	if err != nil || len(postMsgs) != 2 || postMsgs[0].Content != "Post-clear prompt" || postMsgs[1].Content != "Post-clear reply" {
		t.Fatalf("postBranch canonical after clear = %+v err=%v", postMsgs, err)
	}
}

func TestStoreBranchLegacyFallbackIDAndRollbackOnMissingAsset(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store, err := NewStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 1. Legacy message without MessageID (matched via history-<ts>-<pos>).
	legacy, err := store.Create("Legacy chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Append(agentschema.UserMessage("Old question")); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Append(agentschema.AssistantMessage("Old answer", nil)); err != nil {
		t.Fatal(err)
	}
	page, err := legacy.ReadHistoryPage(ctx, -1, 10)
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("legacy page = %+v err=%v", page, err)
	}
	legacyTargetID := historyRowID(page.Entries[1].ID, page.Entries[1].CreatedAt, 1)
	legacyBranch, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: legacy.ID,
		TargetMessageID: legacyTargetID,
		Title:           "Legacy branch",
	})
	if err != nil {
		t.Fatalf("Branch from legacy message failed: %v", err)
	}
	msgs, err := legacyBranch.ReadCanonicalMessages(ctx)
	if err != nil || len(msgs) != 2 || msgs[1].Content != "Old answer" {
		t.Fatalf("legacy branch messages = %+v err=%v", msgs, err)
	}

	// 2. Rollback cleanly when a referenced attachment copy is missing on disk.
	broken, err := store.Create("Broken attachment chat")
	if err != nil {
		t.Fatal(err)
	}
	files, err := agentattachment.Materialize(
		stateRoot,
		agentattachment.SessionScope(broken.ID),
		"cmd-broken",
		[]agentattachment.Upload{{Name: "missing.png", MediaType: "image/png", DataURL: testPNGDataURL()}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.AppendWithMetadata(agentschema.UserMessageWithAttachments("With image", files), MessageMetadata{MessageID: "u-broken"}); err != nil {
		t.Fatal(err)
	}
	if err := broken.AppendWithMetadata(agentschema.AssistantMessage("Reply", nil), MessageMetadata{MessageID: "a-broken"}); err != nil {
		t.Fatal(err)
	}
	if err := agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(broken.ID)); err != nil {
		t.Fatal(err)
	}

	beforeFiles, _ := filepath.Glob(filepath.Join(sessionsDir, "*.jsonl"))
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: broken.ID, TargetMessageID: "a-broken"}); err == nil {
		t.Fatal("expected branch with missing attachment file to fail")
	}
	afterFiles, _ := filepath.Glob(filepath.Join(sessionsDir, "*.jsonl"))
	if len(afterFiles) != len(beforeFiles) {
		t.Fatalf("failed branch left orphaned session files: before=%d after=%d", len(beforeFiles), len(afterFiles))
	}

	// 3. Missing source session & missing target message errors.
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: "does-not-exist", TargetMessageID: "a-1"}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound, got %v", err)
	}
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: legacy.ID, TargetMessageID: "missing-msg"}); !errors.Is(err, ErrBranchTargetNotFound) {
		t.Fatalf("expected ErrBranchTargetNotFound, got %v", err)
	}
	// Ensure conversationjournal.WriteNew rejects empty/invalid inputs cleanly.
	if err := conversationjournal.WriteNew(filepath.Join(t.TempDir(), "bad.jsonl"), conversationjournal.Identity{ID: "x", Generation: "g"}, nil, nil); err == nil {
		t.Fatal("expected WriteNew to reject empty header")
	}
	_ = time.Second
}

func TestBranchPreservesNativeCapabilitiesAndSupportsBareLegacyMessages(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store, err := NewStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 1. Native session with compaction, goal, and todo capabilities before target,
	// plus a second goal update after target that must NOT leak into the branch.
	src, err := store.Create("Native capabilities")
	if err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.UserMessage("Turn 1"), MessageMetadata{MessageID: "u-1", RunID: "r-1"}); err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.AssistantMessage("Reply 1", nil), MessageMetadata{MessageID: "a-1", RunID: "r-1"}); err != nil {
		t.Fatal(err)
	}
	agentKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + src.ID,
		Attributes: map[string]string{"project": "proj-1", "session": src.ID, "agent_kind": "ide"},
	}
	compactionJSON := json.RawMessage(`{"id":"cmp-1","revision":1,"summary":"Early summary","replacement_from":0,"replacement_to":2}`)
	goalV1JSON := json.RawMessage(`{"goal":"Write chapter 1","status":"active"}`)
	todoJSON := json.RawMessage(`{"items":[{"content":"Draft outline","status":"completed"}]}`)
	goalV2JSON := json.RawMessage(`{"goal":"Write chapter 2","status":"active"}`)

	srcLog, err := OpenStoreAgentLog(ctx, sessionsDir, stateRoot, src.ID, "ide", agentKey)
	if err != nil {
		t.Fatal(err)
	}
	capRec := func(name string, state json.RawMessage) agentsession.Record {
		data, marshalErr := json.Marshal(struct {
			Capability string          `json:"capability"`
			State      json.RawMessage `json:"state"`
		}{Capability: name, State: state})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return agentsession.Record{Kind: "session.capability_set", Version: 1, Data: data}
	}
	rev, err := srcLog.Append(ctx, 0,
		capRec("agent.compaction", compactionJSON),
		capRec("agent.goal", goalV1JSON),
		capRec("agent.todo", todoJSON),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.UserMessage("Turn 2"), MessageMetadata{MessageID: "u-2", RunID: "r-2"}); err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.AssistantMessage("Reply 2", nil), MessageMetadata{MessageID: "a-2", RunID: "r-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srcLog.Append(ctx, rev, capRec("agent.goal", goalV2JSON)); err != nil {
		t.Fatal(err)
	}
	_ = srcLog.Close()

	// Branch at Reply 2 (after compaction/goalV1/todo, before goalV2).
	branched, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: src.ID,
		TargetMessageID: "a-2",
		Title:           "Branched with caps",
	})
	if err != nil {
		t.Fatalf("Branch failed: %v", err)
	}
	remappedKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + branched.ID,
		Attributes: map[string]string{"project": "proj-1", "session": branched.ID, "agent_kind": "ide"},
	}
	gotCompaction, ok, err := branched.LoadCapability(ctx, remappedKey, "agent.compaction")
	if err != nil || !ok || !bytes.Equal(gotCompaction, compactionJSON) {
		t.Fatalf("branched compaction = %s ok=%t err=%v, want %s", gotCompaction, ok, err, compactionJSON)
	}
	gotGoal, ok, err := branched.LoadCapability(ctx, remappedKey, "agent.goal")
	if err != nil || !ok || !bytes.Equal(gotGoal, goalV1JSON) {
		t.Fatalf("branched goal = %s ok=%t err=%v, want %s", gotGoal, ok, err, goalV1JSON)
	}
	gotTodo, ok, err := branched.LoadCapability(ctx, remappedKey, "agent.todo")
	if err != nil || !ok || !bytes.Equal(gotTodo, todoJSON) {
		t.Fatalf("branched todo = %s ok=%t err=%v, want %s", gotTodo, ok, err, todoJSON)
	}

	// 2. Bare legacy messages (type == "") migrated from v0.9.0 JSONL must branch
	// using the timestamped ID emitted by ReadHistoryPage.
	bareDir := filepath.Join(t.TempDir(), "bare-sessions")
	if err := os.MkdirAll(bareDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bareID := "bare-legacy"
	barePath := filepath.Join(bareDir, bareID+".jsonl")
	now := time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC)
	hdr, _ := json.Marshal(map[string]any{"type": "session", "version": 3, "id": bareID, "incarnation_id": "inc-bare", "created_at": now, "updated_at": now})
	bareUser, _ := json.Marshal(agentschema.UserMessage("Bare question"))
	bareAsst, _ := json.Marshal(agentschema.AssistantMessage("Bare answer", nil))
	if err := os.WriteFile(barePath, append(append(append(hdr, '\n'), append(bareUser, '\n')...), append(bareAsst, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}
	bareStore, err := NewStore(bareDir)
	if err != nil {
		t.Fatal(err)
	}
	defer bareStore.Close()
	bareSess, err := bareStore.Get(bareID)
	if err != nil {
		t.Fatal(err)
	}
	barePage, err := bareSess.ReadHistoryPage(ctx, -1, 10)
	if err != nil || len(barePage.Entries) != 2 {
		t.Fatalf("barePage = %+v err=%v", barePage, err)
	}
	targetID := historyRowID(barePage.Entries[1].ID, barePage.Entries[1].CreatedAt, 1)
	bareBranch, err := bareStore.Branch(ctx, BranchRequest{
		SourceSessionID: bareID,
		TargetMessageID: targetID,
		Title:           "Bare legacy branch",
	})
	if err != nil {
		t.Fatalf("Branch bare legacy failed (target=%q): %v", targetID, err)
	}
	bareMsgs, err := bareBranch.ReadCanonicalMessages(ctx)
	if err != nil || len(bareMsgs) != 2 || bareMsgs[1].Content != "Bare answer" {
		t.Fatalf("bare branch msgs = %+v err=%v", bareMsgs, err)
	}
}
