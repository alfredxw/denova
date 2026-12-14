package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestExternalJournalLifecycleRestartAndClear(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newTestStore(t, dir)

	// Snapshot persists on GetOrCreateWithRuntimeConfig.
	extSeed := testRuntimeConfig(config.AgentKindGeneral)
	extSeed.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}
	created, err := store.GetOrCreateWithRuntimeConfig("external-init", extSeed)
	mustOK(t, err)
	if restored, ok := created.RuntimeConfig(); !ok || !reflect.DeepEqual(restored.Config, extSeed) {
		t.Fatalf("external initial snapshot lost: %#v", restored)
	}

	sess, err := store.GetOrCreate("external-writing")
	mustOK(t, err)
	native := testRuntimeConfig(config.AgentKindIDE)
	initial, err := sess.EnsureRuntimeConfig(native)
	mustOK(t, err)
	extCfg := native
	extCfg.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture-model"}}
	selected, err := sess.SetRuntimeConfig(extCfg, initial.Revision)
	mustOK(t, err)
	selected.Runtime.Codex.Model = "mutated-draft"
	selected, _ = sess.RuntimeConfig()
	if selected.Runtime.Codex.Model != "fixture-model" {
		t.Fatal("snapshot draft mutated stored model")
	}
	rev := selected.Revision

	makeRec := func(kind externaljournal.Kind, op string, data any) externaljournal.Record {
		r, err := externaljournal.NewRecord(kind, op, rev, data)
		mustOK(t, err)
		return r
	}
	commit := func(tx ExternalTransaction) error {
		return sess.UpdateExternal(ctx, rev, func(ExternalState) (ExternalTransaction, error) { return tx, nil })
	}

	accept := makeRec(externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "c-1", Fingerprint: "fp-1", Runtime: selected.Engine(), InputMessageID: "in-1"})
	if commit(ExternalTransaction{Records: []externaljournal.Record{accept}}) == nil {
		t.Fatal("acceptance committed without input message")
	}
	mustOK(t, commit(ExternalTransaction{Records: []externaljournal.Record{accept}, Message: agentschema.UserMessage("Revise opening."), Metadata: MessageMetadata{MessageID: "in-1", AgentOperationID: "op-1", AgentCommandID: "c-1"}}))
	mustOK(t, commit(ExternalTransaction{Records: []externaljournal.Record{makeRec(externaljournal.ToolStarted, "op-1", externaljournal.StartedTool{ExecutionID: "tool-1", Tool: "ask", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{"questions":[{"id":"tone","prompt":"private-question-token"}]}`)})}}))
	if _, err := sess.SetRuntimeConfig(native, rev); !errors.Is(err, externaljournal.ErrBusy) {
		t.Fatalf("runtime switched during pending ask: %v", err)
	}
	if commit(ExternalTransaction{Records: []externaljournal.Record{makeRec(externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-1"})}, Message: agentschema.AssistantMessage("Premature", nil), Metadata: MessageMetadata{MessageID: "out-1"}}) == nil {
		t.Fatal("completed while tool unsettled")
	}
	mustOK(t, commit(ExternalTransaction{Records: []externaljournal.Record{makeRec(externaljournal.OperationClosed, "op-1", externaljournal.Closed{Status: externaljournal.Interrupted})}}))
	mustOK(t, store.Close())

	store, sess = reopenTestSession(t, dir, "external-writing")
	mustOK(t, sess.ReadExternal(ctx, func(state ExternalState) error {
		op := state.Projection.Operations["op-1"]
		if op == nil || op.Status != externaljournal.Interrupted || op.Tools["tool-1"].Finished != nil {
			t.Fatalf("pending ask lost on reopen: %#v", op)
		}
		q, err := state.Read(op.Tools["tool-1"].Started)
		if err != nil || !bytes.Contains(q.Data, []byte("private-question-token")) {
			t.Fatalf("ask source lost: err=%v", err)
		}
		return nil
	}))

	answer := makeRec(externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{ExecutionID: "tool-1", Success: true, Result: `{"schema":"ask.result.v1","id":"ask-tool-1","status":"answered","answers":[{"question_id":"tone","custom_input":"Restrained"}]}`})
	mustOK(t, commit(ExternalTransaction{Records: []externaljournal.Record{answer}}))
	mustOK(t, commit(ExternalTransaction{
		Records:  []externaljournal.Record{makeRec(externaljournal.OperationAccepted, "op-2", externaljournal.Accepted{CommandID: "c-2", Fingerprint: "fp-2", Runtime: selected.Engine(), InputMessageID: "in-2", ContinuesOperationID: "op-1"})},
		Message:  agentschema.UserMessage("Continue."),
		Metadata: MessageMetadata{MessageID: "in-2"},
	}))
	mustOK(t, commit(ExternalTransaction{
		Records:  []externaljournal.Record{makeRec(externaljournal.OperationClosed, "op-2", externaljournal.Closed{Status: externaljournal.Completed, MessageID: "out-2", AgentKind: config.AgentKindIDE, Usage: &agentschema.TokenUsage{PromptTokens: 200, CompletionTokens: 50, TotalTokens: 250}})},
		Message:  agentschema.AssistantMessage("Final text.", nil),
		Metadata: MessageMetadata{MessageID: "out-2"},
	}))
	_, err = sess.SetRuntimeConfig(native, rev)
	mustOK(t, err)
	mustOK(t, store.Close())

	_, sess = reopenTestSession(t, dir, "external-writing")
	usageRows := 0
	for _, e := range sess.History() {
		if e.Role == "token_usage" {
			usageRows++
			if e.TotalTokens != 250 || e.ModelCalls != 0 {
				t.Fatalf("invalid restored usage: %+v", e)
			}
		}
	}
	if usageRows != 1 {
		t.Fatalf("restored %d usage rows", usageRows)
	}
	if err := commit(ExternalTransaction{Records: []externaljournal.Record{answer}}); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("stale result crossed config boundary: %v", err)
	}
	mustOK(t, appendReleasedClearMarker(sess))
	mustOK(t, sess.ReadExternal(ctx, func(state ExternalState) error {
		if len(state.Projection.Operations) != 0 {
			t.Fatal("clear left old operations active")
		}
		return nil
	}))
	page, err := sess.ReadHistoryPage(ctx, -1, 100)
	mustOK(t, err)
	answered := false
	for _, e := range page.Entries {
		if e.Ask != nil && e.Ask.ID == "ask-tool-1" && e.Ask.Status == AskAnswered && strings.Contains(e.Result, "Restrained") {
			answered = true
		}
	}
	if !answered {
		t.Fatal("paged history lost external ask answer after clear")
	}
}

func TestExternalContextCursorCheckpointAndRebuild(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newTestStore(t, dir)
	sel := testRuntimeConfig(config.AgentKindIDE)
	sel.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture"}}
	sess, err := store.GetOrCreateWithRuntimeConfig("cursor", sel)
	mustOK(t, err)

	readCursor := func(s *Session) conversationjournal.Cursor {
		var c conversationjournal.Cursor
		mustOK(t, s.ReadExternal(ctx, func(st ExternalState) error { c = st.ContextCursor; return nil }))
		return c
	}
	if readCursor(sess) != 0 {
		t.Fatal("initial ContextCursor must be 0")
	}
	commitExternalRec(t, sess, 1, externaljournal.OperationAccepted, "op-1", externaljournal.Accepted{CommandID: "c1", Fingerprint: "f1", Runtime: sel.Engine(), InputMessageID: "in-1"}, agentschema.UserMessage("Hello"), MessageMetadata{MessageID: "in-1"})
	afterInput := readCursor(sess)
	if afterInput == 0 {
		t.Fatal("user input did not advance ContextCursor")
	}

	// Non-context events must not advance ContextCursor.
	startRec, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-1", 1, externaljournal.StartedTool{ExecutionID: "ask-1", Tool: "ask", Recovery: externaljournal.ReadOnly, Arguments: json.RawMessage(`{"questions":[{"id":"q1","prompt":"Tone?"}]}`)})
	intRec, _ := externaljournal.NewRecord(externaljournal.OperationClosed, "op-1", 1, externaljournal.Closed{Status: externaljournal.Interrupted})
	mustOK(t, sess.UpdateExternal(ctx, 1, func(ExternalState) (ExternalTransaction, error) {
		return ExternalTransaction{Records: []externaljournal.Record{startRec, intRec}}, nil
	}))
	mustOK(t, sess.AppendDisplayEvent(DisplayEvent{ID: "u-1", Role: "token_usage", TotalTokens: 42}))
	mustOK(t, sess.UpdateCapabilities(ctx, agentsession.Key{Namespace: "denova.writing.writing", ID: "cursor"}, "", func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"denova.external.control.v1": json.RawMessage(`{"phase":"running"}`)}, nil
	}))
	if got := readCursor(sess); got != afterInput {
		t.Fatalf("non-context records moved ContextCursor: %d != %d", got, afterInput)
	}

	// ToolFinished and standalone ContextCheckpoint advance ContextCursor and survive reload.
	commitExternalRec(t, sess, 1, externaljournal.ToolFinished, "op-1", externaljournal.FinishedTool{ExecutionID: "ask-1", Success: true, Result: `{"schema":"ask.result.v1","id":"ask-ask-1","status":"answered","answers":[{"question_id":"q1","custom_input":"Calm"}]}`}, nil, MessageMetadata{})
	afterAsk := readCursor(sess)
	if afterAsk <= afterInput {
		t.Fatalf("ToolFinished did not advance ContextCursor: %d <= %d", afterAsk, afterInput)
	}
	commitExternalRec(t, sess, 1, externaljournal.ContextCheckpoint, "", externaljournal.Checkpoint{
		Version: 2, Summary: "Condensed", SourceStart: uint64(afterInput), SourceEnd: uint64(afterAsk),
		SourceHash: "hash-1", Runtime: config.RuntimeAntigravity, EngineVersion: "test-v1",
	}, nil, MessageMetadata{})
	afterCkpt := readCursor(sess)
	if afterCkpt <= afterAsk {
		t.Fatalf("ContextCheckpoint did not advance ContextCursor: %d <= %d", afterCkpt, afterAsk)
	}
	mustOK(t, store.Close())

	_, reloaded := reopenTestSession(t, dir, "cursor")
	mustOK(t, reloaded.ReadExternal(ctx, func(st ExternalState) error {
		if st.ContextCursor != afterCkpt || st.Projection.Checkpoint == nil {
			t.Fatalf("rebuilt checkpoint/cursor mismatch: cursor=%d ckpt=%#v", st.ContextCursor, st.Projection.Checkpoint)
		}
		return nil
	}))
}

func TestExternalContextScanIsolationAndClearEnforcement(t *testing.T) {
	dir := t.TempDir()
	store := newTestStore(t, dir)
	sess, err := store.GetOrCreate("history")
	mustOK(t, err)

	const total = 225
	for i := range total {
		m := agentschema.UserMessage(fmt.Sprintf("canonical-%03d", i))
		if i == 0 {
			m.ReasoningContent, m.ToolCallID = "private reasoning", "private-call"
		}
		mustOK(t, sess.Append(m))
	}
	var captured ExternalContextSource
	mustOK(t, sess.ReadExternal(t.Context(), func(st ExternalState) error { captured = st.ContextSource; return nil }))

	// Post-capture append + Native context batch must not enter captured interval, while current scan sees public batch content only.
	mustOK(t, sess.Append(agentschema.UserMessage("post-capture")))
	call := agentschema.AssistantMessage("Checking.", []agentschema.ToolCall{{ID: "priv-id", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}})
	call.ReasoningContent = "private tool reasoning"
	tool := agentschema.ToolMessage(agentschema.TextToolResult("Batch observation."), "priv-id", agentschema.WithToolName("read"))
	_, err = sess.CommitContextBatch(t.Context(), sess.ContextCursor(), DomainCommitIdentity{CommandID: "b1", OperationID: "bo1", Cycle: 1}, 0, []*agentschema.Message{call, tool}, nil)
	mustOK(t, err)
	mustOK(t, store.Close())

	_, reloaded := reopenTestSession(t, dir, "history")
	scan := func(ctx context.Context, src *ExternalContextSource) ([]*agentschema.Message, error) {
		var out []*agentschema.Message
		err := reloaded.ReadExternal(ctx, func(st ExternalState) error {
			use := st.ContextSource
			if src != nil {
				use = *src
			}
			return st.ScanContext(use, func(rec ExternalContextRecord) error {
				if rec.Message != nil {
					out = append(out, rec.Message)
				}
				return nil
			})
		})
		return out, err
	}

	gotCaptured, err := scan(t.Context(), &captured)
	if err != nil || len(gotCaptured) != total || gotCaptured[0].ReasoningContent != "" || gotCaptured[0].ToolCallID != "" {
		t.Fatalf("captured scan mismatch: len=%d err=%v", len(gotCaptured), err)
	}
	gotAll, err := scan(t.Context(), nil)
	if err != nil || len(gotAll) != total+3 || gotAll[len(gotAll)-1].Content != "Batch observation." || len(gotAll[len(gotAll)-2].ToolCalls) != 0 {
		t.Fatalf("full scan leaked private state or lost batch: len=%d err=%v", len(gotAll), err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := scan(cancelled, &captured); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan err = %v", err)
	}
	foreign := captured
	foreign.incarnation = "other"
	if _, err := scan(t.Context(), &foreign); !errors.Is(err, ErrContextRevisionConflict) {
		t.Fatalf("foreign incarnation err = %v", err)
	}

	// Concurrent clear during scan is rejected at both start and tail.
	for _, clearAt := range []int{1, 70} {
		t.Run(fmt.Sprintf("clear_mid_scan_%d", clearAt), func(t *testing.T) {
			d := t.TempDir()
			s1 := newTestStore(t, d)
			h1, err := s1.GetOrCreate("h")
			mustOK(t, err)
			for i := range 70 {
				mustOK(t, h1.Append(agentschema.UserMessage(fmt.Sprintf("m-%d", i))))
			}
			_, h2 := reopenTestSession(t, d, "h")
			visited := 0
			err = h1.ReadExternal(t.Context(), func(st ExternalState) error {
				return st.ScanContext(st.ContextSource, func(rec ExternalContextRecord) error {
					if rec.Message != nil {
						visited++
						if visited == clearAt {
							return appendReleasedClearMarker(h2)
						}
					}
					return nil
				})
			})
			if !errors.Is(err, ErrContextRevisionConflict) {
				t.Fatalf("mid-scan clear err = %v", err)
			}
		})
	}

	// Clear invalidates captured source and hides old messages.
	mustOK(t, appendReleasedClearMarker(reloaded))
	if got, err := scan(t.Context(), &captured); !errors.Is(err, ErrContextRevisionConflict) || len(got) != 0 {
		t.Fatalf("cleared source revived: len=%d err=%v", len(got), err)
	}
	mustOK(t, reloaded.Append(agentschema.UserMessage("After clear.")))
	if got, err := scan(t.Context(), nil); err != nil || len(got) != 1 || got[0].Content != "After clear." {
		t.Fatalf("post-clear scan = %+v err=%v", got, err)
	}
}
