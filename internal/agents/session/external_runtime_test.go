package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestExternalJournalAcceptanceToolsRestartAndAtomicCompletion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "外部 创作.jsonl")
	sess, err := createSessionWithRuntimeConfig("外部 创作", path, "External writing", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	native := testRuntimeConfig(config.AgentKindIDE)
	initial, err := sess.EnsureRuntimeConfig(native)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	externalConfig := native
	externalConfig.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}
	selected, err := sess.SetRuntimeConfig(externalConfig, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(path + ".pre-external-runtime-v1.bak")
	if err != nil || !bytes.Equal(backup, original) {
		t.Fatalf("runtime upgrade did not preserve the original: %v", err)
	}
	selected.Runtime.Codex.Model = "mutated-draft"
	selected, _ = sess.RuntimeConfig()
	if selected.Runtime.Codex.Model != "fixture-model" {
		t.Fatal("snapshot draft mutated the stored model")
	}
	revision := selected.Revision
	record := func(kind externaljournal.Kind, operation string, data any) externaljournal.Record {
		t.Helper()
		value, err := externaljournal.NewRecord(kind, operation, revision, data)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	commit := func(change ExternalTransaction) error {
		return sess.UpdateExternal(ctx, revision, func(ExternalState) (ExternalTransaction, error) { return change, nil })
	}
	accept := record(externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "command-1", Fingerprint: "fingerprint-1", Runtime: selected.Engine(), InputMessageID: "input-1"})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{accept}}); err == nil {
		t.Fatal("acceptance committed without its input")
	}
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{accept}, Message: agentschema.UserMessage("Revise the opening."), Metadata: MessageMetadata{MessageID: "input-1", AgentOperationID: "op-1", AgentCommandID: "command-1"}}); err != nil {
		t.Fatal(err)
	}
	start := record(externaljournal.ToolStarted, "op-1", externaljournal.StartedTool{ExecutionID: "tool-1", Tool: "ask", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{"questions":[{"id":"tone","prompt":"private-question-token"}]}`)})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{start}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.SetRuntimeConfig(native, revision); !errors.Is(err, externaljournal.ErrBusy) {
		t.Fatalf("runtime switched during a pending question: %v", err)
	}
	closed := record(externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "output-1"})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{closed}, Message: agentschema.AssistantMessage("Premature completion", nil), Metadata: MessageMetadata{MessageID: "output-1"}}); err == nil {
		t.Fatal("completed while a tool was unsettled")
	}
	interrupted := record(externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Interrupted})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{interrupted}}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	indexPath := path[:len(path)-len(".jsonl")] + ".idx.json"
	index, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(index, []byte("private-question-token")) {
		t.Fatal("rebuildable index copied private tool content")
	}
	if err := os.Remove(indexPath); err != nil {
		t.Fatal(err)
	}
	sess, err = loadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.ReadExternal(ctx, func(state ExternalState) error {
		op := state.Projection.Operations["op-1"]
		if op == nil || op.Status != externaljournal.Interrupted || op.Tools["tool-1"].Finished != nil {
			t.Fatalf("pending question did not survive replay: %#v", op)
		}
		question, err := state.Read(op.Tools["tool-1"].Started)
		if err != nil {
			return err
		}
		if !bytes.Contains(question.Data, []byte("private-question-token")) {
			t.Fatal("question source was lost")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	answer := record(externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{ExecutionID: "tool-1", Success: true, Result: `{"schema":"ask.result.v1","id":"ask-tool-1","status":"answered","answers":[{"question_id":"tone","custom_input":"Restrained"}]}`})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{answer}}); err != nil {
		t.Fatal(err)
	}
	continued := record(externaljournal.OperationAccepted, "op-2", externaljournal.Accepted{CommandID: "command-2", Fingerprint: "fingerprint-2", Runtime: selected.Engine(), InputMessageID: "input-2", ContinuesOperationID: "op-1"})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{continued}, Message: agentschema.UserMessage("Continue using the saved answer."), Metadata: MessageMetadata{MessageID: "input-2"}}); err != nil {
		t.Fatal(err)
	}
	final := record(externaljournal.OperationClosed, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "output-2", AgentKind: config.AgentKindIDE, Usage: &agentschema.TokenUsage{PromptTokens: 200, CompletionTokens: 50, TotalTokens: 250}})
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{final}, Message: agentschema.AssistantMessage("Confirmed final text.", nil), Metadata: MessageMetadata{MessageID: "output-2"}}); err != nil {
		t.Fatal(err)
	}
	if err := sess.ReadExternal(ctx, func(state ExternalState) error {
		op := state.Projection.Operations["op-2"]
		transaction, err := sess.journal.ReadRange(ctx, conversationjournal.Range{After: op.Closed.Cursor - 1, Through: op.Closed.Cursor})
		if err != nil {
			return err
		}
		if len(transaction) != 2 || !bytes.Contains(transaction[0].Payload, []byte("Confirmed final text.")) || !bytes.Contains(transaction[1].Payload, []byte("operation.closed")) {
			t.Fatal("final text and operation closure were not atomic")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.SetRuntimeConfig(native, revision); err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	sess, err = loadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	usageRows := 0
	for _, entry := range sess.records {
		if entry.display != nil && entry.display.Role == "token_usage" {
			usageRows++
			if entry.display.TotalTokens != 250 || entry.display.ModelCalls != 0 {
				t.Fatalf("invalid restored usage: %+v", entry.display)
			}
		}
	}
	if usageRows != 1 {
		t.Fatalf("restored %d usage rows", usageRows)
	}
	if _, _, ok := sess.LatestModelPromptUsage(config.AgentKindIDE); ok {
		t.Fatal("aggregate engine usage calibrated a Native request")
	}
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{answer}}); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("stale result crossed configuration boundary: %v", err)
	}
	if err := appendReleasedClearMarker(sess); err != nil {
		t.Fatal(err)
	}
	if err := sess.ReadExternal(ctx, func(state ExternalState) error {
		if len(state.Projection.Operations) != 0 {
			t.Fatal("clear left old operation handles active")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page, err := sess.ReadHistoryPage(ctx, -1, 100)
	if err != nil {
		t.Fatal(err)
	}
	answered := false
	for _, entry := range page.Entries {
		if entry.Ask != nil && entry.Ask.ID == "ask-tool-1" {
			answered = entry.Ask.Status == AskAnswered && strings.Contains(entry.Result, "Restrained")
		}
	}
	if !answered {
		t.Fatal("history paging lost the external question result after clear")
	}
}

func TestExternalRuntimeSnapshotHasReleasedReaderGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "external.jsonl")
	selection := testRuntimeConfig(config.AgentKindGeneral)
	selection.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}
	sess, err := createSessionWithRuntimeConfig("external", path, "External", &selection)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	restored, ok := sess.RuntimeConfig()
	if !ok || !reflect.DeepEqual(restored.Config, selection) {
		t.Fatalf("external initial snapshot was lost: %#v", restored)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(content), []byte{'\n'})
	var header sessionHeader
	if err := json.Unmarshal(lines[0], &header); err != nil {
		t.Fatal(err)
	}
	if header.RuntimeConfig != nil || len(lines) != 2 || !bytes.Contains(lines[1], []byte(`"type":"session_patch_v2"`)) {
		t.Fatal("released readers could silently interpret an external snapshot as Native")
	}
}

func TestExternalContextCursorTracksFactsAndStandaloneCheckpointAcrossRebuild(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cursor.jsonl")
	selection := testRuntimeConfig(config.AgentKindIDE)
	selection.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}
	sess, err := createSessionWithRuntimeConfig("cursor", path, "Cursor test", &selection)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()

	readCursor := func(s *Session) conversationjournal.Cursor {
		t.Helper()
		var cursor conversationjournal.Cursor
		if err := s.ReadExternal(ctx, func(state ExternalState) error {
			cursor = state.ContextCursor
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return cursor
	}

	if got := readCursor(sess); got != 0 {
		t.Fatalf("initial ContextCursor = %d, want 0", got)
	}
	accept, err := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-1", 1, externaljournal.Accepted{
		CommandID: "cmd-1", Fingerprint: "fp-1", Runtime: selection.Engine(), InputMessageID: "in-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.UpdateExternal(ctx, 1, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{accept}, Message: agentschema.UserMessage("Hello"), Metadata: MessageMetadata{MessageID: "in-1"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	afterInput := readCursor(sess)
	if afterInput == 0 {
		t.Fatal("user message did not advance ContextCursor")
	}

	// Non-context records (ToolStarted, display events, capability control state)
	// must not invalidate aligned provider cache boundaries.
	start, err := externaljournal.NewRecord(externaljournal.ToolStarted, "op-1", 1, externaljournal.StartedTool{
		ExecutionID: "ask-1", Tool: "ask", Recovery: externaljournal.ReadOnly,
		Arguments: json.RawMessage(`{"questions":[{"id":"q1","prompt":"Tone?"}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := externaljournal.NewRecord(externaljournal.OperationClosed, "op-1", 1, externaljournal.Closed{Status: externaljournal.Interrupted})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.UpdateExternal(ctx, 1, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{start, interrupted}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendDisplayEvent(DisplayEvent{ID: "usage-1", Role: "token_usage", TotalTokens: 42}); err != nil {
		t.Fatal(err)
	}
	capKey := agentsession.Key{Namespace: "denova.writing.writing", ID: "cursor"}
	if err := sess.UpdateCapabilities(ctx, capKey, "runtime-controls-v1", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"denova.external.control.v1": json.RawMessage(`{"phase":"running"}`)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := readCursor(sess); got != afterInput {
		t.Fatalf("non-context records moved ContextCursor: got %d want %d", got, afterInput)
	}

	// ToolFinished without a canonical message must advance ContextCursor.
	finish, err := externaljournal.NewRecord(externaljournal.ToolFinished, "op-1", 1, externaljournal.FinishedTool{
		ExecutionID: "ask-1", Success: true,
		Result: `{"schema":"ask.result.v1","id":"ask-ask-1","status":"answered","answers":[{"question_id":"q1","custom_input":"Calm"}]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.UpdateExternal(ctx, 1, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{finish}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	afterAsk := readCursor(sess)
	if afterAsk <= afterInput {
		t.Fatalf("ToolFinished did not advance ContextCursor: before=%d after=%d", afterInput, afterAsk)
	}

	// Standalone ContextCheckpoint (OperationID == "") must be accepted when idle
	// and advance ContextCursor.
	ckpt, err := externaljournal.NewRecord(externaljournal.ContextCheckpoint, "", 1, externaljournal.Checkpoint{
		Version: 2, Summary: "Condensed", SourceStart: uint64(afterInput), SourceEnd: uint64(afterAsk),
		SourceHash: "hash-1", Runtime: config.RuntimeAntigravity, EngineVersion: "test-v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.UpdateExternal(ctx, 1, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{ckpt}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	afterCheckpoint := readCursor(sess)
	if afterCheckpoint <= afterAsk {
		t.Fatalf("ContextCheckpoint did not advance ContextCursor: before=%d after=%d", afterAsk, afterCheckpoint)
	}

	// Rebuild from canonical JSONL after removing .idx.json.
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	indexPath := path[:len(path)-len(".jsonl")] + ".idx.json"
	if err := os.Remove(indexPath); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reloaded.Close() }()
	if err := reloaded.ReadExternal(ctx, func(state ExternalState) error {
		if state.ContextCursor != afterCheckpoint {
			t.Fatalf("rebuilt ContextCursor = %d, want %d", state.ContextCursor, afterCheckpoint)
		}
		if state.Projection.Checkpoint == nil {
			t.Fatal("rebuilt projection lost standalone checkpoint")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
