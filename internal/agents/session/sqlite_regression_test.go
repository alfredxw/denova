package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func TestStoreBranchPreservesValidElisionAfterArtifactRewrite(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store, err := NewStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	src, err := store.Create("Elision branch source")
	if err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.UserMessage("Read chapter 1"), MessageMetadata{MessageID: "u-1", RunID: "r-1"}); err != nil {
		t.Fatal(err)
	}

	artifactDir := filepath.Join(sessionsDir, src.ID+".jsonl.artifacts")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(artifactDir, "read-1.txt")
	if err := os.WriteFile(artifactPath, []byte("chapter 1 complete body"), 0o600); err != nil {
		t.Fatal(err)
	}
	relArtifactPath := src.ID + ".jsonl.artifacts/read-1.txt"

	callMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{{
		ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"ch1.md"}`},
	}})
	toolRes := agentschema.TextToolResult("verbose tool output that was elided")
	toolRes.ContextHints = &agentschema.ToolResultContextHints{
		Recovery: agentschema.ToolResultRecoveryHint{
			Kind:         agentschema.ToolResultRecoveryArtifact,
			ArtifactPath: relArtifactPath,
		},
	}
	toolRes.Artifacts = []agentschema.ToolArtifactRef{{
		ID:           "art-1",
		Purpose:      agentschema.ToolArtifactPurposeCompleteToolOutput,
		ReadablePath: relArtifactPath,
		ContentType:  "text/plain",
		Complete:     true,
	}}
	toolMsg := agentschema.ToolMessage(toolRes, "call-1", agentschema.WithToolName("read"))
	if _, err := src.CommitContextBatch(ctx, src.ContextCursor(), DomainCommitIdentity{
		CommandID: "cmd-1", OperationID: "r-1", Cycle: 1,
	}, 0, []*agentschema.Message{callMsg, toolMsg}, nil); err != nil {
		t.Fatal(err)
	}

	// Persist Native agent.elision pointing to toolMsg (canonical index 2) before final reply.
	agentKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + src.ID,
		Attributes: map[string]string{"project": "proj-1", "session": src.ID, "agent_kind": "ide"},
	}
	srcLog, err := OpenStoreAgentLog(ctx, sessionsDir, stateRoot, src.ID, "ide", agentKey)
	if err != nil {
		t.Fatal(err)
	}
	elisionRec := agenthistory.ElisionRecord{
		Version:      1,
		Revision:     1,
		Replacements: []agenthistory.ElisionReplacement{{MessageIndex: 2}},
	}
	elisionBytes, err := json.Marshal(elisionRec)
	if err != nil {
		t.Fatal(err)
	}
	capData, err := json.Marshal(map[string]any{
		"capability": agenthistory.ElisionCapability,
		"state":      json.RawMessage(elisionBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcLog.Append(ctx, 0, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: capData}); err != nil {
		t.Fatal(err)
	}
	if err := srcLog.Close(); err != nil {
		t.Fatal(err)
	}

	if err := src.AppendWithMetadata(agentschema.AssistantMessage("Summary of chapter 1.", nil), MessageMetadata{
		MessageID: "a-1", RunID: "r-1", DisplayPhase: DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}

	branched, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: src.ID,
		TargetMessageID: "a-1",
		Title:           "Elision branch copy",
	})
	if err != nil {
		t.Fatalf("Branch failed: %v", err)
	}

	// Verify the artifact file was copied and canonical transcript path was rewritten.
	branchedArtifact := filepath.Join(sessionsDir, branched.ID+".jsonl.artifacts", "read-1.txt")
	copiedBytes, err := os.ReadFile(branchedArtifact)
	if err != nil || string(copiedBytes) != "chapter 1 complete body" {
		t.Fatalf("branched artifact missing or changed: %q err=%v", copiedBytes, err)
	}
	canonicalMsgs, err := branched.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ordered := agentcanonical.CanonicalContextStateOrder(canonicalMsgs)
	if len(ordered) != 4 || !strings.Contains(ordered[2].Content, "") {
		t.Fatalf("unexpected branched canonical messages: %d", len(ordered))
	}
	if len(ordered[2].Attachments) != 0 || !strings.Contains(mustMarshalJSON(t, ordered[2]), branched.ID+".jsonl.artifacts/read-1.txt") {
		t.Fatalf("branched tool message did not rewrite artifact path: %s", mustMarshalJSON(t, ordered[2]))
	}

	// Verify agent.elision survived branching AND projects cleanly onto the rewritten transcript.
	remappedKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + branched.ID,
		Attributes: map[string]string{"project": "proj-1", "session": branched.ID, "agent_kind": "ide"},
	}
	rawElision, ok, err := branched.LoadCapability(ctx, remappedKey, agenthistory.ElisionCapability)
	if err != nil || !ok {
		t.Fatalf("branched session lost agent.elision capability: ok=%t err=%v", ok, err)
	}
	var restoredElision agenthistory.ElisionRecord
	if err := json.Unmarshal(rawElision, &restoredElision); err != nil {
		t.Fatal(err)
	}
	projected, err := restoredElision.Project(ordered)
	if err != nil {
		t.Fatalf("branched elision failed to project after artifact rewrite: %v", err)
	}
	if !strings.Contains(projected[2].Content, branched.ID+".jsonl.artifacts/read-1.txt") {
		t.Fatalf("elided placeholder did not reference branched artifact: %q", projected[2].Content)
	}
}

func TestStoreBranchMixedExternalToolAndNativeCompactionPreservesCompaction(t *testing.T) {
	ctx := context.Background()
	stateRoot := t.TempDir()
	sessionsDir := filepath.Join(stateRoot, "sessions")
	store, err := NewStore(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	nativeCfg := testRuntimeConfig(config.AgentKindIDE)
	extCfg := nativeCfg.Clone()
	extCfg.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}

	src, err := store.CreateWithRuntimeConfig("Mixed external and native", extCfg)
	if err != nil {
		t.Fatal(err)
	}
	rev := uint64(1)
	commitExt := func(kind externaljournal.Kind, opID string, value any, msg *agentschema.Message, meta MessageMetadata) {
		t.Helper()
		rec, err := externaljournal.NewRecord(kind, opID, rev, value)
		if err != nil {
			t.Fatal(err)
		}
		if err := src.UpdateExternal(ctx, rev, func(ExternalState) (ExternalTransaction, error) {
			return ExternalTransaction{Records: []externaljournal.Record{rec}, Message: msg, Metadata: meta}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	// External turn 1: User (1) + ToolFinished (+2: call + tool result) + Assistant (1) = 4 canonical messages.
	commitExt(externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{
		CommandID: "cmd-1", Fingerprint: "fp-1", InputMessageID: "u-1", Runtime: extCfg.Engine(),
	}, agentschema.UserMessage("Check draft"), MessageMetadata{MessageID: "u-1", RunID: "op-1"})
	commitExt(externaljournal.ToolStarted, "op-1", externaljournal.StartedTool{
		ExecutionID: "exec-1", Tool: "read", Arguments: json.RawMessage(`{"path":"draft.md"}`), Recovery: externaljournal.ReadOnly,
	}, nil, MessageMetadata{})
	commitExt(externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{
		ExecutionID: "exec-1", Success: true, Result: "Draft text",
	}, nil, MessageMetadata{})
	commitExt(externaljournal.OperationClosed, "op-1", externaljournal.Closed{
		Status: externaljournal.Completed, MessageID: "a-1", AgentKind: config.AgentKindIDE,
	}, agentschema.AssistantMessage("Checked draft.", nil), MessageMetadata{MessageID: "a-1", RunID: "op-1", DisplayPhase: DisplayPhaseFinal})

	// Switch to Native and compact messages [0, 4) (valid ONLY when external ToolFinished counts as +2!).
	if _, err := src.SetRuntimeConfig(nativeCfg, rev); err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.UserMessage("Write chapter 2"), MessageMetadata{MessageID: "u-2", RunID: "r-2"}); err != nil {
		t.Fatal(err)
	}
	agentKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + src.ID,
		Attributes: map[string]string{"project": "proj-1", "session": src.ID, "agent_kind": "ide"},
	}
	srcLog, err := OpenStoreAgentLog(ctx, sessionsDir, stateRoot, src.ID, "ide", agentKey)
	if err != nil {
		t.Fatal(err)
	}
	compactionJSON := json.RawMessage(`{"id":"cmp-mixed","revision":1,"summary":"Checked draft via external tool.","replacement_from":0,"replacement_to":4}`)
	capData, err := json.Marshal(map[string]any{"capability": "agent.compaction", "state": compactionJSON})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcLog.Append(ctx, 0, agentsession.Record{Kind: "session.capability_set", Version: 1, Data: capData}); err != nil {
		t.Fatal(err)
	}
	if err := srcLog.Close(); err != nil {
		t.Fatal(err)
	}
	if err := src.AppendWithMetadata(agentschema.AssistantMessage("Chapter 2 done.", nil), MessageMetadata{
		MessageID: "a-2", RunID: "r-2", DisplayPhase: DisplayPhaseFinal,
	}); err != nil {
		t.Fatal(err)
	}

	branched, err := store.Branch(ctx, BranchRequest{
		SourceSessionID: src.ID,
		TargetMessageID: "a-2",
		Title:           "Mixed branch",
	})
	if err != nil {
		t.Fatalf("Branch failed: %v", err)
	}
	msgs, err := branched.ReadCanonicalMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 6 {
		t.Fatalf("branched canonical messages = %d, want 6", len(msgs))
	}
	remappedKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + branched.ID,
		Attributes: map[string]string{"project": "proj-1", "session": branched.ID, "agent_kind": "ide"},
	}
	gotCompaction, ok, err := branched.LoadCapability(ctx, remappedKey, "agent.compaction")
	if err != nil || !ok || !bytes.Equal(gotCompaction, compactionJSON) {
		t.Fatalf("valid compaction over external ToolFinished was dropped or altered: ok=%t got=%s err=%v", ok, gotCompaction, err)
	}
}

func TestMigrateV090ToSQLiteBacksUpStripsSourceHashAndIsRetryable(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Simulate an interrupted prior migration leaving sessions.db.migrating behind.
	if err := os.WriteFile(filepath.Join(dir, "sessions.db.migrating"), []byte("partial-sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed v0.9.0 active.json.
	if err := os.WriteFile(filepath.Join(dir, "active.json"), []byte(`{"active_id":"sess-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed v0.9.0 children/<hash>.manifest.json and <hash>.jsonl directly.
	childKey := agentsession.Key{
		Namespace:  "task.researcher",
		ID:         "child-migrated",
		Attributes: map[string]string{"agent": "researcher"},
	}
	childDir := filepath.Join(dir, "children")
	if err := os.MkdirAll(childDir, 0o700); err != nil {
		t.Fatal(err)
	}
	childCanonical, err := agentsession.CanonicalKey(childKey)
	if err != nil {
		t.Fatal(err)
	}
	childSum := sha256.Sum256([]byte(childCanonical))
	childHex := hex.EncodeToString(childSum[:])
	manifestBytes, err := json.Marshal(map[string]any{
		"version":    2,
		"key_sha256": childHex,
		"key":        childKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childDir, childHex+".manifest.json"), manifestBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	txBytes, err := json.Marshal(map[string]any{
		"version": 2,
		"start":   0,
		"end":     1,
		"records": []agentsession.Record{{
			Kind:    "turn.started",
			Version: 1,
			Data:    json.RawMessage(`{"run_id":"child-run","command_id":"child-cmd","at":"2026-09-02T00:00:00Z"}`),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childDir, childHex+".jsonl"), append(txBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed v0.9.0 sess-1.jsonl with header, messages, display + patch, clear,
	// platform KV, embedded agent.elision containing legacy source_hash, and a
	// truncated trailing line.
	rootKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:sess-1"}
	legacyElisionData := json.RawMessage(`{"capability":"agent.elision","state":{"version":1,"revision":1,"replacements":[{"message_index":1,"source_hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}]}}`)
	toolRes := agentschema.TextToolResult("tool content")
	toolRes.ContextHints = &agentschema.ToolResultContextHints{
		Recovery: agentschema.ToolResultRecoveryHint{
			Kind:         agentschema.ToolResultRecoveryArtifact,
			ArtifactPath: "sessions/sess-1.jsonl.artifacts/a.txt",
		},
	}
	toolRes.Artifacts = []agentschema.ToolArtifactRef{{
		ID:           "art-1",
		Purpose:      agentschema.ToolArtifactPurposeCompleteToolOutput,
		ReadablePath: "sessions/sess-1.jsonl.artifacts/a.txt",
		ContentType:  "text/plain",
		Complete:     true,
	}}
	toolMsg := agentschema.ToolMessage(toolRes, "call-1", agentschema.WithToolName("read"))

	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	for _, rec := range []any{
		map[string]any{"type": "session", "version": 3, "id": "sess-1", "title": "Migrated Session", "incarnation_id": "inc-v09", "created_at": "2026-09-01T10:00:00Z"},
		map[string]any{"type": "message", "message": agentschema.UserMessage("Before clear"), "created_at": "2026-09-01T10:00:01Z"},
		map[string]any{"type": "clear", "created_at": "2026-09-01T10:00:02Z"},
		map[string]any{"type": "message", "message": agentschema.UserMessage("After clear prompt"), "created_at": "2026-09-01T10:00:03Z"},
		map[string]any{"type": "context_message", "message": toolMsg, "created_at": "2026-09-01T10:00:04Z"},
		map[string]any{"type": "display", "record_id": "d-tool", "id": "d-tool", "role": "tool_call", "name": "read", "args": `{"p":`, "status": "running", "created_at": "2026-09-01T10:00:05Z"},
		map[string]any{"type": "display_patch", "target_record_id": "d-tool", "args_append": `"a.md"}`, "result": "patched-ok", "status": "success", "created_at": "2026-09-01T10:00:06Z"},
		map[string]any{"type": "platform_session", "key": "custom.kv", "value": json.RawMessage(`{"flag":true}`)},
		sessionjournal.Envelope{Type: sessionjournal.RecordType, Key: rootKey, Revision: 1, Kind: "session.capability_set", Version: 1, Data: legacyElisionData},
	} {
		if err := enc.Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	// Append a truncated incomplete JSON tail line simulating crash mid-write.
	lines.WriteString(`{"type":"message","message":{"role":"user","content":"trunc`)
	if err := os.WriteFile(filepath.Join(dir, "sess-1.jsonl"), lines.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sess-1.idx.json"), []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore v0.9.0 migration failed: %v", err)
	}
	defer store.Close()

	// Backup directory must preserve legacy files; live dir must be cleaned up.
	backupDir := filepath.Join(dir, "sessions.v0.9.0.bak")
	for _, backedUp := range []string{
		filepath.Join(backupDir, "sess-1.jsonl"),
		filepath.Join(backupDir, "active.json"),
		filepath.Join(backupDir, "children"),
	} {
		if _, err := os.Stat(backedUp); err != nil {
			t.Fatalf("missing v0.9.0 backup artifact %s: %v", backedUp, err)
		}
	}
	for _, removed := range []string{
		filepath.Join(dir, "sess-1.jsonl"),
		filepath.Join(dir, "sess-1.idx.json"),
		filepath.Join(dir, "active.json"),
		filepath.Join(dir, "children"),
		filepath.Join(dir, "sessions.db.migrating"),
	} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("legacy artifact not cleaned up %s: %v", removed, err)
		}
	}

	activeID, err := store.ActiveID()
	if err != nil || activeID != "sess-1" {
		t.Fatalf("migrated active_id = %q err=%v, want sess-1", activeID, err)
	}
	sess, err := store.Get("sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Title() != "Migrated Session" {
		t.Fatalf("migrated title = %q", sess.Title())
	}
	effective := sess.GetEffectiveMessages()
	if len(effective) != 2 || effective[0].Content != "After clear prompt" || effective[1].Role != agentschema.ToolRole {
		t.Fatalf("migrated effective messages = %+v", effective)
	}
	history := sess.History()
	var patchedDisplay *HistoryEntry
	for i := range history {
		if history[i].ID == "d-tool" {
			patchedDisplay = &history[i]
		}
	}
	if patchedDisplay == nil || patchedDisplay.Args != `{"p":"a.md"}` || patchedDisplay.Result != "patched-ok" || patchedDisplay.Status != "success" {
		t.Fatalf("display_patch was not folded during migration: %+v", patchedDisplay)
	}

	kvVal, kvRev, err := sess.PlatformRecord(ctx, "custom.kv")
	if err != nil || kvRev == 0 || string(kvVal) != `{"flag":true}` {
		t.Fatalf("migrated platform KV = %s rev=%d err=%v", kvVal, kvRev, err)
	}

	elisionRaw, ok, err := sess.LoadCapability(ctx, rootKey, agenthistory.ElisionCapability)
	if err != nil || !ok {
		t.Fatalf("migrated elision capability missing: ok=%t err=%v", ok, err)
	}
	if bytes.Contains(elisionRaw, []byte("source_hash")) {
		t.Fatalf("migrated elision retained legacy source_hash: %s", elisionRaw)
	}
	var elision agenthistory.ElisionRecord
	if err := json.Unmarshal(elisionRaw, &elision); err != nil {
		t.Fatal(err)
	}
	if _, err := elision.Project(effective); err != nil {
		t.Fatalf("migrated elision failed to project: %v", err)
	}

	childKeys, err := ListStoreAgentKeys(ctx, dir, "", true)
	if err != nil || len(childKeys) != 1 || childKeys[0].ID != "child-migrated" {
		t.Fatalf("migrated child keys = %#v err=%v", childKeys, err)
	}
	childReader, err := OpenStoreChildAgentReader(ctx, dir, childKeys[0])
	if err != nil {
		t.Fatal(err)
	}
	defer childReader.Close()
	var childRecords []agentsession.Record
	if _, err := childReader.Replay(ctx, func(rec agentsession.Record) error {
		childRecords = append(childRecords, rec)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(childRecords) != 1 || childRecords[0].Kind != "turn.started" {
		t.Fatalf("migrated child records = %#v", childRecords)
	}
}

func TestSearchHistoryContentSingleAndTwoCharCJKAndUnicodeCase(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	sess, err := store.GetOrCreate("cjk-search")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Append(agentschema.UserMessage("主角手持长剑踏入古城，口中念着 ÜBER Dragon 咒语。")); err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendDisplayEvent(DisplayEvent{ID: "think-1", Role: "thinking", Content: "内部思考暗语"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		query string
		want  bool
	}{
		{"剑", true},
		{"长剑", true},
		{"古城", true},
		{"dragon", true},
		{"über", true},
		{"内部思考", false},
		{"不存在", false},
	} {
		excerpt, err := store.SearchHistoryContent(ctx, sess.ID, tc.query)
		if err != nil {
			t.Fatalf("query %q failed: %v", tc.query, err)
		}
		if (excerpt != "") != tc.want {
			t.Fatalf("query %q excerpt=%q wantFound=%t", tc.query, excerpt, tc.want)
		}
	}
}

func TestStoreCloseCheckpointsWALIntoSinglePortableFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create("Portable session")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Append(agentschema.UserMessage("Remember this after copy.")); err != nil {
		t.Fatal(err)
	}
	key := agentsession.Key{Namespace: "denova.writing.writing", ID: "proj:" + sess.ID}
	if err := sess.UpdateCapabilities(ctx, key, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"agent.goal": json.RawMessage(`{"objective":"Stay portable"}`)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// After final close, WAL must be truncated so copying ONLY sessions.db preserves all data.
	if info, err := os.Stat(filepath.Join(dir, "sessions.db-wal")); err == nil && info.Size() != 0 {
		t.Fatalf("sessions.db-wal not truncated on close: size=%d", info.Size())
	}
	rawDB, err := os.ReadFile(filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	copiedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(copiedDir, "sessions.db"), rawDB, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(copiedDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	gotSess, err := reopened.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msgs := gotSess.GetEffectiveMessages(); len(msgs) != 1 || msgs[0].Content != "Remember this after copy." {
		t.Fatalf("copied sessions.db lost messages: %+v", msgs)
	}
	goal, ok, err := gotSess.LoadCapability(ctx, key, "agent.goal")
	if err != nil || !ok || string(goal) != `{"objective":"Stay portable"}` {
		t.Fatalf("copied sessions.db lost capability: %s ok=%t err=%v", goal, ok, err)
	}
}

func TestDeletedSessionHandleCannotAppendIntoRecreatedSession(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	first, err := store.GetOrCreate("reused-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrCreate("sibling-id"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("reused-id"); err != nil {
		t.Fatal(err)
	}
	recreated, err := store.GetOrCreate("reused-id")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Append(agentschema.UserMessage("stale handle write")); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("stale deleted handle write err = %v, want ErrSessionClosed", err)
	}
	if got := recreated.GetEffectiveMessages(); len(got) != 0 {
		t.Fatalf("recreated session received stale handle write: %+v", got)
	}
}

func TestDisplayAskResolutionReloadsQuestionsAndAnswers(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.GetOrCreate("ask-reload")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.RecordDisplayAsk(DisplayEvent{
		ID: "ask-1", Role: "ask", Status: AskPending, RunID: "run-1",
		Ask: &AskInteraction{
			Schema:    "ask.pending.v1",
			ID:        "ask-1",
			Status:    AskPending,
			Questions: []AskQuestion{{ID: "q1", Question: "Tone?", Options: []AskOption{{ID: "dark", Label: "Dark"}}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	resolvedAt := time.Now().UTC()
	if err := sess.RecordDisplayAsk(DisplayEvent{
		ID: "ask-1", Role: "ask", Status: AskAnswered, RunID: "run-1",
		Ask: &AskInteraction{
			Schema:     "ask.result.v1",
			ID:         "ask-1",
			Status:     AskAnswered,
			ResolvedAt: &resolvedAt,
			Questions:  []AskQuestion{{ID: "q1", Question: "Tone?", Options: []AskOption{{ID: "dark", Label: "Dark"}}}},
			Answers:    []AskAnswerResult{{QuestionID: "q1", Question: "Tone?", SelectedOptions: []AskSelectedOption{{ID: "dark", Label: "Dark"}}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopenedStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedStore.Close()
	reopened, err := reopenedStore.Get("ask-reload")
	if err != nil {
		t.Fatal(err)
	}
	history := reopened.History()
	if len(history) != 1 || history[0].Ask == nil || history[0].Ask.Status != AskAnswered || len(history[0].Ask.Answers) != 1 {
		t.Fatalf("ask resolution did not reload cleanly in-place: %+v", history)
	}
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
