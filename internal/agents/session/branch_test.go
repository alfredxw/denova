package session

import (
	"bytes"
	"context"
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
	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func writeBranchArtifact(t *testing.T, sess *Session, callID, body string) agentschema.ToolArtifactRef {
	t.Helper()
	w, err := sess.ToolArtifactStore().BeginToolArtifact(context.Background(), agenttool.ToolArtifactRequest{
		ToolCallID: callID, Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: ".txt",
	})
	mustOK(t, err)
	_, err = w.Write([]byte(body))
	mustOK(t, err)
	ref, err := w.Commit()
	mustOK(t, err)
	return ref
}

func appendAgentCapRecords(t *testing.T, sessionsDir, stateRoot, sessID string, key agentsession.Key, expected agentsession.Revision, caps map[string]json.RawMessage) agentsession.Revision {
	t.Helper()
	log, err := OpenStoreAgentLog(context.Background(), sessionsDir, stateRoot, sessID, "ide", key)
	mustOK(t, err)
	defer log.Close()
	recs, err := buildCapabilityChangeRecords(nil, caps)
	mustOK(t, err)
	rev, err := log.Append(context.Background(), expected, recs...)
	mustOK(t, err)
	return rev
}

func TestStoreBranchNativeAssetsAskCapabilitiesAndElision(t *testing.T) {
	ctx := context.Background()

	t.Run("multi_turn_assets_isolation_and_nested_branch", func(t *testing.T) {
		stateRoot := t.TempDir()
		store := newTestStore(t, filepath.Join(stateRoot, "sessions"))
		seed := conversationconfig.Config{
			AgentKind: config.AgentKindGeneral, CustomAgentID: "editor-agent", ProfileID: "profile-1",
			ThinkingLevel: "medium", ApprovalMode: config.AgentApprovalWrite,
		}
		source, err := store.CreateWithRuntimeConfig("Character Discussion", seed)
		mustOK(t, err)

		atts, err := agentattachment.Materialize(stateRoot, agentattachment.SessionScope(source.ID), "cmd-1",
			[]agentattachment.Upload{{Name: "ref.png", MediaType: "image/png", DataURL: testPNGDataURL()}})
		mustOK(t, err)
		mustOK(t, source.AppendWithMetadata(agentschema.UserMessageWithAttachments("Plan protagonist.", atts), MessageMetadata{MessageID: "u-1", RunID: "run-1", AgentCycle: 1}))

		artRef := writeBranchArtifact(t, source, "call-1", "full artifact content")
		mustOK(t, source.AppendDisplayEvent(DisplayEvent{
			ID: "call-1", Role: "tool_call", Name: "read_file", Args: `{"path":"notes.md"}`,
			Status: "success", Result: "Saved to " + artRef.ReadablePath, RunID: "run-1", AgentCycle: 1,
		}))
		callMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "read_file", Arguments: `{"path":"notes.md"}`}}})
		toolMsg := &agentschema.Message{
			Role: agentschema.ToolRole, ToolCallID: "call-1", ToolName: "read_file", Content: "Read: " + artRef.ReadablePath,
			ToolResult: &agentschema.ToolResultSummary{
				Status: agentschema.ToolResultSuccess, ResultRetention: agentschema.ToolResultProtected,
				Artifacts:        []agentschema.ToolArtifactRef{artRef},
				ContextHints:     &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{ArtifactPath: artRef.ReadablePath}},
				ProtectedReceipt: &agentschema.ToolResultProtectedReceipt{Outcome: "wrote " + artRef.ReadablePath},
			},
		}
		mustOK(t, source.AppendContextMessages(callMsg, toolMsg))
		mustOK(t, source.AppendWithMetadata(agentschema.AssistantMessage("Protagonist ready.", nil), MessageMetadata{MessageID: "a-1", RunID: "run-1", AgentCycle: 1, AgentKind: config.AgentKindGeneral, DisplayPhase: DisplayPhaseFinal}))
		mustOK(t, source.AppendDisplayEvent(DisplayEvent{ID: "usage-1", Role: "token_usage", RunID: "run-1", AgentCycle: 1, TotalTokens: 420}))
		mustOK(t, source.AppendDisplayEvent(DisplayEvent{ID: "summary-1", Role: "execution_summary", RunID: "run-1", RunStatus: "completed"}))

		// Turn 2 after branch anchor must not leak.
		mustOK(t, source.AppendWithMetadata(agentschema.UserMessage("Suspense."), MessageMetadata{MessageID: "u-2", RunID: "run-2", AgentCycle: 1}))
		mustOK(t, source.AppendWithMetadata(agentschema.AssistantMessage("Suspense outline.", nil), MessageMetadata{MessageID: "a-2", RunID: "run-2", AgentCycle: 1, DisplayPhase: DisplayPhaseFinal}))
		mustOK(t, source.AppendDisplayEvent(DisplayEvent{ID: "usage-2", Role: "token_usage", RunID: "run-2", AgentCycle: 1, TotalTokens: 999}))

		branched, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "a-1", Title: "Branch 1"})
		mustOK(t, err)
		cfg, ok := branched.RuntimeConfig()
		if branched.ID == source.ID || branched.Title() != "Branch 1" || !ok || cfg.CustomAgentID != "editor-agent" || cfg.Revision != 1 {
			t.Fatalf("branched header/config mismatch: id=%s title=%q cfg=%+v", branched.ID, branched.Title(), cfg)
		}
		canonical, err := branched.ReadCanonicalMessages(ctx)
		mustOK(t, err)
		if len(canonical) != 4 || canonical[3].Content != "Protagonist ready." {
			t.Fatalf("branched canonical = %+v", canonical)
		}
		bAtt := canonical[0].Attachments[0]
		if !strings.HasPrefix(bAtt.Path, agentattachment.ScopePrefix(agentattachment.SessionScope(branched.ID))) {
			t.Fatalf("attachment not rewritten: %q", bAtt.Path)
		}
		_, err = agentattachment.ProjectFiles(stateRoot, agentattachment.SessionScope(branched.ID), canonical[0].Attachments)
		mustOK(t, err)
		newArt := canonical[2].ToolResult.Artifacts[0].ReadablePath
		if !strings.HasPrefix(newArt, branched.ID+".jsonl.artifacts/") ||
			!strings.Contains(canonical[2].Content, newArt) ||
			canonical[2].ToolResult.ContextHints.Recovery.ArtifactPath != newArt ||
			!strings.Contains(canonical[2].ToolResult.ProtectedReceipt.Outcome, newArt) {
			t.Fatalf("artifact rewrite incomplete: %+v", canonical[2])
		}
		resolver := branched.ToolArtifactStore().(agenttool.ToolArtifactPathResolver)
		resolvedPath, err := resolver.ResolveToolArtifactPath(ctx, newArt)
		mustOK(t, err)
		if data, err := os.ReadFile(resolvedPath); err != nil || string(data) != "full artifact content" {
			t.Fatalf("copied artifact mismatch: %q err=%v", data, err)
		}
		page, err := branched.ReadHistoryPage(ctx, -1, 50)
		mustOK(t, err)
		var sawUsage1, sawSummary1, sawTurn2, sawDisplay, sawCanonical bool
		for _, e := range page.Entries {
			switch e.ID {
			case "usage-1":
				sawUsage1 = e.TotalTokens == 420
			case "summary-1":
				sawSummary1 = e.Role == "execution_summary"
			case "u-2", "a-2", "usage-2":
				sawTurn2 = true
			case "call-1":
				sawDisplay = strings.Contains(e.Result, newArt)
			case "a-1":
				sawCanonical = e.Canonical
			}
		}
		if !sawUsage1 || !sawSummary1 || sawTurn2 || !sawDisplay || !sawCanonical {
			t.Fatalf("branch history flags: usage1=%v summary1=%v turn2=%v display=%v canonical=%v", sawUsage1, sawSummary1, sawTurn2, sawDisplay, sawCanonical)
		}

		// Independence, nested branch, and source deletion survival.
		mustOK(t, branched.AppendWithMetadata(agentschema.UserMessage("Comedy."), MessageMetadata{MessageID: "bu-2"}))
		mustOK(t, branched.AppendWithMetadata(agentschema.AssistantMessage("Comedy outline.", nil), MessageMetadata{MessageID: "ba-2"}))
		srcMsgs, err := source.ReadCanonicalMessages(ctx)
		mustOK(t, err)
		for _, m := range srcMsgs {
			if strings.Contains(m.Content, "Comedy") {
				t.Fatalf("branch leaked into source: %q", m.Content)
			}
		}
		nested, err := store.Branch(ctx, BranchRequest{SourceSessionID: branched.ID, TargetMessageID: "ba-2", Title: "Branch 2"})
		mustOK(t, err)
		if nMsgs, err := nested.ReadCanonicalMessages(ctx); err != nil || len(nMsgs) != 6 || nMsgs[5].Content != "Comedy outline." {
			t.Fatalf("nested canonical = %d err=%v", len(nMsgs), err)
		}
		mustOK(t, store.Delete(source.ID))
		if _, err := agentattachment.ReadImage(stateRoot, agentattachment.SessionScope(branched.ID), bAtt.ID); err != nil {
			t.Fatalf("branch attachment broke after source delete: %v", err)
		}
		if _, err := resolver.ResolveToolArtifactPath(ctx, newArt); err != nil {
			t.Fatalf("branch artifact broke after source delete: %v", err)
		}
	})

	t.Run("bakes_ask_answers_and_cancels_abandoned", func(t *testing.T) {
		store := newTestStore(t, filepath.Join(t.TempDir(), "sessions"))
		source, err := store.Create("Ask session")
		mustOK(t, err)
		mustOK(t, source.AppendWithMetadata(agentschema.UserMessage("Pick genre."), MessageMetadata{MessageID: "u-1", RunID: "run-1"}))
		mustOK(t, source.RecordDisplayAsk(DisplayEvent{
			ID: "ask-answered", Role: "ask", Status: AskPending, RunID: "run-1",
			Ask: &AskInteraction{Schema: "ask.pending.v1", ID: "ask-answered", Status: AskPending, Questions: []AskQuestion{{ID: "q1", Question: "Genre?", Options: []AskOption{{ID: "opt-comedy", Label: "Comedy"}}}}},
		}))
		mustOK(t, source.RecordDisplayAsk(DisplayEvent{
			ID: "ask-abandoned", Role: "ask", Status: AskPending, RunID: "run-0",
			Ask: &AskInteraction{Schema: "ask.pending.v1", ID: "ask-abandoned", Status: AskPending, Questions: []AskQuestion{{ID: "q0", Question: "Abandoned?"}}},
		}))
		srcLog, err := OpenStoreAgentLog(ctx, store.dir, "", source.ID, "", agentsession.Key{Namespace: "test", ID: source.ID})
		mustOK(t, err)
		ansData := mustMarshalJSON(t, map[string]any{
			"run_id": "run-1", "interaction_id": "ask-answered", "state": "answered",
			"resolution": agentinteraction.InteractionResolution{Answers: []agentinteraction.InteractionAnswer{{QuestionID: "q1", Values: []string{"opt-comedy"}}}},
		})
		_, err = srcLog.Append(ctx, 0, agentsession.Record{Kind: "turn.interaction_response", Version: 1, Data: json.RawMessage(ansData)})
		mustOK(t, err)
		mustOK(t, srcLog.Close())
		mustOK(t, source.AppendWithMetadata(agentschema.AssistantMessage("Comedy it is.", nil), MessageMetadata{MessageID: "a-1", RunID: "run-1", DisplayPhase: DisplayPhaseFinal}))

		branched, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "a-1"})
		mustOK(t, err)
		if keys, err := ListStoreAgentKeys(ctx, store.dir, branched.ID, false); err != nil || len(keys) != 0 {
			t.Fatalf("branched session should not copy interaction stream: %+v err=%v", keys, err)
		}
		page, err := branched.ReadHistoryPage(ctx, -1, 50)
		mustOK(t, err)
		var sawAns, sawCancel bool
		for _, e := range page.Entries {
			if e.Ask == nil {
				continue
			}
			if e.Ask.ID == "ask-answered" && e.Ask.Status == AskAnswered && len(e.Ask.Answers) == 1 && e.Ask.Answers[0].SelectedOptions[0].Label == "Comedy" {
				sawAns = true
			}
			if e.Ask.ID == "ask-abandoned" && e.Ask.Status == AskCancelled && e.Status == AskCancelled {
				sawCancel = true
			}
		}
		if !sawAns || !sawCancel {
			t.Fatalf("ask baking mismatch: answered=%v cancelled=%v", sawAns, sawCancel)
		}
	})

	t.Run("preserves_capabilities_and_elision_after_artifact_rewrite", func(t *testing.T) {
		stateRoot := t.TempDir()
		sessionsDir := filepath.Join(stateRoot, "sessions")
		store := newTestStore(t, sessionsDir)
		src, err := store.Create("Caps + Elision")
		mustOK(t, err)
		mustOK(t, src.AppendWithMetadata(agentschema.UserMessage("Read ch1"), MessageMetadata{MessageID: "u-1", RunID: "r-1"}))

		artRef := writeBranchArtifact(t, src, "call-1", "chapter 1 body")
		callMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"ch1.md"}`}}})
		toolRes := agentschema.TextToolResult("verbose tool output")
		toolRes.ContextHints = &agentschema.ToolResultContextHints{Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: artRef.ReadablePath}}
		toolRes.Artifacts = []agentschema.ToolArtifactRef{artRef}
		toolMsg := agentschema.ToolMessage(toolRes, "call-1", agentschema.WithToolName("read"))
		_, err = src.CommitContextBatch(ctx, src.ContextCursor(), DomainCommitIdentity{CommandID: "cmd-1", OperationID: "r-1", Cycle: 1}, 0, []*agentschema.Message{callMsg, toolMsg}, nil)
		mustOK(t, err)

		srcKey := agentsession.Key{Namespace: "denova.project.agent_chat", ID: "proj-1:" + src.ID, Attributes: map[string]string{"project": "proj-1", "session": src.ID, "agent_kind": "ide"}}
		compJSON := json.RawMessage(`{"id":"cmp-1","revision":1,"summary":"Early","replacement_from":0,"replacement_to":2}`)
		goalV1 := json.RawMessage(`{"goal":"Chapter 1","status":"active"}`)
		todoJSON := json.RawMessage(`{"items":[{"content":"Outline","status":"completed"}]}`)
		elisionJSON := json.RawMessage(mustMarshalJSON(t, agenthistory.ElisionRecord{Version: 1, Revision: 1, Replacements: []agenthistory.ElisionReplacement{{MessageIndex: 2}}}))
		rev := appendAgentCapRecords(t, sessionsDir, stateRoot, src.ID, srcKey, 0, map[string]json.RawMessage{
			agenthistory.CompactionCapability: compJSON, "agent.goal": goalV1, "agent.todo": todoJSON, agenthistory.ElisionCapability: elisionJSON,
		})
		mustOK(t, src.AppendWithMetadata(agentschema.AssistantMessage("Summary ch1.", nil), MessageMetadata{MessageID: "a-1", RunID: "r-1", DisplayPhase: DisplayPhaseFinal}))
		// Post-target goalV2 must NOT leak into branch at a-1.
		appendAgentCapRecords(t, sessionsDir, stateRoot, src.ID, srcKey, rev, map[string]json.RawMessage{"agent.goal": json.RawMessage(`{"goal":"Chapter 2"}`)})

		branched, err := store.Branch(ctx, BranchRequest{SourceSessionID: src.ID, TargetMessageID: "a-1"})
		mustOK(t, err)
		bKey := agentsession.Key{Namespace: "denova.project.agent_chat", ID: "proj-1:" + branched.ID, Attributes: map[string]string{"project": "proj-1", "session": branched.ID, "agent_kind": "ide"}}
		for name, want := range map[string]json.RawMessage{agenthistory.CompactionCapability: compJSON, "agent.goal": goalV1, "agent.todo": todoJSON} {
			if got, ok, err := branched.LoadCapability(ctx, bKey, name); err != nil || !ok || !bytes.Equal(got, want) {
				t.Fatalf("cap %s = %s ok=%t err=%v, want %s", name, got, ok, err, want)
			}
		}
		rawElision, ok, err := branched.LoadCapability(ctx, bKey, agenthistory.ElisionCapability)
		if err != nil || !ok {
			t.Fatalf("elision missing: ok=%t err=%v", ok, err)
		}
		var restoredElision agenthistory.ElisionRecord
		mustOK(t, json.Unmarshal(rawElision, &restoredElision))
		msgs, err := branched.ReadCanonicalMessages(ctx)
		mustOK(t, err)
		projected, err := restoredElision.Project(agentcanonical.CanonicalContextStateOrder(msgs))
		mustOK(t, err)
		if !strings.Contains(projected[2].Content, branched.ID+".jsonl.artifacts/") {
			t.Fatalf("elided placeholder did not point to branched artifact: %q", projected[2].Content)
		}
	})
}

func TestStoreBranchExternalSteeredCancelledAndMixedCompaction(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store := newTestStore(t, sessionsDir)

	extCfg := testRuntimeConfig(config.AgentKindGeneral)
	extCfg.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "codex-test"}}
	source, err := store.CreateWithRuntimeConfig("External chat", extCfg)
	mustOK(t, err)
	rev := uint64(1)
	extArt := writeBranchArtifact(t, source, "ext-exec-1", "external tool body")

	// Op 1: normal completion + artifact + checkpoint (checkpoint dropped on branch).
	commitExternalRec(t, source, rev, externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "cmd-1", Fingerprint: "fp-1", Runtime: extCfg.Engine(), InputMessageID: "in-1"},
		agentschema.UserMessage("First Q"), MessageMetadata{MessageID: "in-1", RunID: "op-1", AgentOperationID: "op-1", AgentCommandID: "cmd-1"})
	commitExternalRec(t, source, rev, externaljournal.ToolStarted, "op-1", externaljournal.StartedTool{ExecutionID: "ext-exec-1", Tool: "read_file", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.ReadOnly}, nil, MessageMetadata{})
	commitExternalRec(t, source, rev, externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{ExecutionID: "ext-exec-1", Success: true, Result: "art: " + extArt.ReadablePath, Receipt: &externaljournal.ToolReceipt{Artifacts: []agentschema.ToolArtifactRef{extArt}}}, nil, MessageMetadata{})
	commitExternalRec(t, source, rev, externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "op-1-output", AgentKind: config.AgentKindGeneral, Usage: &agentschema.TokenUsage{TotalTokens: 150}},
		agentschema.AssistantMessage("First A", nil), MessageMetadata{MessageID: "op-1-output", RunID: "op-1", AgentKind: config.AgentKindGeneral})
	commitExternalRec(t, source, rev, externaljournal.ContextCheckpoint, "", externaljournal.Checkpoint{Version: 1, Summary: "s", SourceStart: 2, SourceEnd: 5, SourceHash: "abc", Runtime: config.RuntimeCodex, EngineVersion: "1.0"}, nil, MessageMetadata{})

	// Op 2: steered mid-run with PriorOutput + unfinished tool.
	commitExternalRec(t, source, rev, externaljournal.OperationAccepted, "op-2", externaljournal.Accepted{CommandID: "cmd-2", Fingerprint: "fp-2", Runtime: extCfg.Engine(), InputMessageID: "in-2"},
		agentschema.UserMessage("Second Q"), MessageMetadata{MessageID: "in-2", RunID: "op-2"})
	commitExternalRec(t, source, rev, externaljournal.ToolStarted, "op-2", externaljournal.StartedTool{ExecutionID: "ext-exec-2", Tool: "search", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.ReadOnly}, nil, MessageMetadata{})
	steerRec, err := externaljournal.NewRecord(externaljournal.GuidanceDelivered, "op-2", rev, externaljournal.DeliveredGuidance{CommandID: "cmd-steer-1", MessageID: "in-steer-1", Count: 1})
	mustOK(t, err)
	mustOK(t, source.UpdateExternal(ctx, rev, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{
			Records:     []externaljournal.Record{steerRec},
			PriorOutput: &ExternalPriorOutput{Text: "Part before steer", Metadata: MessageMetadata{MessageID: "op-2-before", RunID: "op-2", AgentCycle: 1, AgentKind: config.AgentKindGeneral}},
			Message:     agentschema.UserMessage("Change direction"),
			Metadata:    MessageMetadata{MessageID: "in-steer-1", RunID: "op-2"},
		}, nil
	}))
	commitExternalRec(t, source, rev, externaljournal.ToolFinished, "op-2", externaljournal.FinishedTool{ExecutionID: "ext-exec-2", Success: true, Result: "late"}, nil, MessageMetadata{})
	commitExternalRec(t, source, rev, externaljournal.OperationClosed, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "op-2-output", AgentKind: config.AgentKindGeneral},
		agentschema.AssistantMessage("Part after steer", nil), MessageMetadata{MessageID: "op-2-output", RunID: "op-2"})

	// Op 3: cancelled partial output (not branchable).
	commitExternalRec(t, source, rev, externaljournal.OperationAccepted, "op-3", externaljournal.Accepted{CommandID: "cmd-3", Fingerprint: "fp-3", Runtime: extCfg.Engine(), InputMessageID: "in-3"},
		agentschema.UserMessage("Cancel"), MessageMetadata{MessageID: "in-3", RunID: "op-3"})
	commitExternalRec(t, source, rev, externaljournal.OperationClosed, "op-3", externaljournal.Closed{Status: externaljournal.Cancelled, MessageID: "op-3-output", AgentKind: config.AgentKindGeneral},
		agentschema.AssistantMessage("Aborted partial", nil), MessageMetadata{MessageID: "op-3-output", RunID: "op-3"})

	// 1. Branch from Op 1 normal completion.
	b1, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "op-1-output"})
	mustOK(t, err)
	mustOK(t, b1.ReadExternal(ctx, func(st ExternalState) error {
		if st.Projection.Checkpoint != nil {
			t.Fatal("branch retained source ContextCheckpoint")
		}
		return nil
	}))
	b1Msgs, err := b1.ReadCanonicalMessages(ctx)
	mustOK(t, err)
	if len(b1Msgs) != 4 || !strings.Contains(b1Msgs[2].Content, b1.ID+".jsonl.artifacts/") {
		t.Fatalf("b1 canonical mismatch: len=%d tool=%q", len(b1Msgs), b1Msgs[2].Content)
	}

	// 2. Branch from Op 2 steered PriorOutput.
	b2, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "op-2-before"})
	mustOK(t, err)
	mustOK(t, b2.ReadExternal(ctx, func(st ExternalState) error { return st.Projection.RequireIdle() }))
	b2Msgs, err := b2.ReadCanonicalMessages(ctx)
	mustOK(t, err)
	if len(b2Msgs) != 6 || b2Msgs[5].Content != "Part before steer" {
		t.Fatalf("b2 canonical = %d last=%q", len(b2Msgs), b2Msgs[len(b2Msgs)-1].Content)
	}

	// 3. Cancelled output rejected.
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: source.ID, TargetMessageID: "op-3-output"}); !errors.Is(err, ErrBranchTargetNotFound) {
		t.Fatalf("cancelled reply branch err = %v", err)
	}

	// 4. Mixed external ToolFinished (+2 canonical) + Native compaction preserved.
	nativeCfg := testRuntimeConfig(config.AgentKindGeneral)
	_, err = b1.SetRuntimeConfig(nativeCfg, 1)
	mustOK(t, err)
	mustOK(t, b1.AppendWithMetadata(agentschema.UserMessage("Ch2"), MessageMetadata{MessageID: "u-2", RunID: "r-2"}))
	compJSON := json.RawMessage(`{"id":"cmp-mixed","revision":1,"summary":"Mixed","replacement_from":0,"replacement_to":4}`)
	b1Key := agentsession.Key{Namespace: "denova.project.agent_chat", ID: "proj-1:" + b1.ID, Attributes: map[string]string{"project": "proj-1", "session": b1.ID}}
	appendAgentCapRecords(t, sessionsDir, stateRoot, b1.ID, b1Key, 0, map[string]json.RawMessage{"agent.compaction": compJSON})
	mustOK(t, b1.AppendWithMetadata(agentschema.AssistantMessage("Ch2 done.", nil), MessageMetadata{MessageID: "a-2", RunID: "r-2", DisplayPhase: DisplayPhaseFinal}))
	mixedBranch, err := store.Branch(ctx, BranchRequest{SourceSessionID: b1.ID, TargetMessageID: "a-2"})
	mustOK(t, err)
	mbKey := agentsession.Key{Namespace: "denova.project.agent_chat", ID: "proj-1:" + mixedBranch.ID, Attributes: map[string]string{"project": "proj-1", "session": mixedBranch.ID}}
	if got, ok, err := mixedBranch.LoadCapability(ctx, mbKey, "agent.compaction"); err != nil || !ok || !bytes.Equal(got, compJSON) {
		t.Fatalf("mixed compaction lost: ok=%t got=%s err=%v", ok, got, err)
	}
}

func TestStoreBranchWindowClearLegacyAndRollback(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store := newTestStore(t, sessionsDir)

	// Beyond resident window + after clear.
	src, err := store.Create("Long")
	mustOK(t, err)
	mustOK(t, src.AppendWithMetadata(agentschema.UserMessage("Early Q"), MessageMetadata{MessageID: "u-early"}))
	mustOK(t, src.AppendWithMetadata(agentschema.AssistantMessage("Early A", nil), MessageMetadata{MessageID: "a-early"}))
	for i := range 220 {
		mustOK(t, src.AppendDisplayEvent(DisplayEvent{ID: fmt.Sprintf("ev-%d", i), Role: "thinking", Content: "step"}))
	}
	mustOK(t, appendReleasedClearMarker(src))
	mustOK(t, src.AppendWithMetadata(agentschema.UserMessage("Post Q"), MessageMetadata{MessageID: "u-post"}))
	mustOK(t, src.AppendWithMetadata(agentschema.AssistantMessage("Post A", nil), MessageMetadata{MessageID: "a-post"}))
	mustOK(t, store.Close())

	early, err := store.Branch(ctx, BranchRequest{SourceSessionID: src.ID, TargetMessageID: "a-early"})
	mustOK(t, err)
	if m, err := early.ReadCanonicalMessages(ctx); err != nil || len(m) != 2 || m[1].Content != "Early A" {
		t.Fatalf("early branch = %+v err=%v", m, err)
	}
	post, err := store.Branch(ctx, BranchRequest{SourceSessionID: src.ID, TargetMessageID: "a-post"})
	mustOK(t, err)
	if m, err := post.ReadCanonicalMessages(ctx); err != nil || len(m) != 2 || m[0].Content != "Post Q" {
		t.Fatalf("post-clear branch = %+v err=%v", m, err)
	}

	// Legacy fallback ID without MessageID + rollback on missing attachment + not found errors.
	legacy, err := store.Create("Legacy")
	mustOK(t, err)
	mustOK(t, legacy.Append(agentschema.UserMessage("Old Q")))
	mustOK(t, legacy.Append(agentschema.AssistantMessage("Old A", nil)))
	page, err := legacy.ReadHistoryPage(ctx, -1, 10)
	mustOK(t, err)
	legBranch, err := store.Branch(ctx, BranchRequest{SourceSessionID: legacy.ID, TargetMessageID: historyRowID(page.Entries[1].ID, page.Entries[1].CreatedAt, 1)})
	mustOK(t, err)
	if m, err := legBranch.ReadCanonicalMessages(ctx); err != nil || len(m) != 2 || m[1].Content != "Old A" {
		t.Fatalf("legacy branch = %+v err=%v", m, err)
	}

	broken, err := store.Create("Broken")
	mustOK(t, err)
	files, err := agentattachment.Materialize(stateRoot, agentattachment.SessionScope(broken.ID), "cmd-b",
		[]agentattachment.Upload{{Name: "m.png", MediaType: "image/png", DataURL: testPNGDataURL()}})
	mustOK(t, err)
	mustOK(t, broken.AppendWithMetadata(agentschema.UserMessageWithAttachments("Img", files), MessageMetadata{MessageID: "u-b"}))
	mustOK(t, broken.AppendWithMetadata(agentschema.AssistantMessage("Rep", nil), MessageMetadata{MessageID: "a-b"}))
	mustOK(t, agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(broken.ID)))
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: broken.ID, TargetMessageID: "a-b"}); err == nil {
		t.Fatal("missing attachment must fail branch")
	}
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: "no-such-session", TargetMessageID: "a-1"}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing session err = %v", err)
	}
	if _, err := store.Branch(ctx, BranchRequest{SourceSessionID: legacy.ID, TargetMessageID: "missing"}); !errors.Is(err, ErrBranchTargetNotFound) {
		t.Fatalf("missing target err = %v", err)
	}

	// Bare legacy v0.9.0 JSONL messages branch via timestamped historyRowID.
	bareDir := filepath.Join(t.TempDir(), "bare")
	mustOK(t, os.MkdirAll(bareDir, 0o700))
	now := time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC)
	bareLines := mustMarshalJSON(t, map[string]any{"type": "session", "version": 3, "id": "bare-legacy", "incarnation_id": "inc-bare", "created_at": now, "updated_at": now}) + "\n" +
		mustMarshalJSON(t, agentschema.UserMessage("Bare Q")) + "\n" + mustMarshalJSON(t, agentschema.AssistantMessage("Bare A", nil)) + "\n"
	mustOK(t, os.WriteFile(filepath.Join(bareDir, "bare-legacy.jsonl"), []byte(bareLines), 0o644))
	bareStore := newTestStore(t, bareDir)
	bareSess, err := bareStore.Get("bare-legacy")
	mustOK(t, err)
	barePage, err := bareSess.ReadHistoryPage(ctx, -1, 10)
	mustOK(t, err)
	bareBranch, err := bareStore.Branch(ctx, BranchRequest{SourceSessionID: "bare-legacy", TargetMessageID: historyRowID(barePage.Entries[1].ID, barePage.Entries[1].CreatedAt, 1)})
	mustOK(t, err)
	if m, err := bareBranch.ReadCanonicalMessages(ctx); err != nil || len(m) != 2 || m[1].Content != "Bare A" {
		t.Fatalf("bare legacy branch = %+v err=%v", m, err)
	}
}
