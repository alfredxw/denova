package interactive

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/agents/toolresult"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestTurnNarrativeRevisionClearsContinuationOnlyForEditedTurn(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	story, err := store.CreateStory(CreateStoryRequest{Title: "narrative revision", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderAnthropic, Protocol: providers.ProtocolAnthropicMessages,
		Model: "claude-sonnet-4-6",
	}
	cont1, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"t1","signature":"sig1"}`),
		json.RawMessage(`{"type":"text","text":"Original turn 1."}`),
		json.RawMessage(`{"type":"tool_use","id":"call-1","name":"submit_interactive_turn","input":{}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	cont2, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"t2","signature":"sig2"}`),
		json.RawMessage(`{"type":"text","text":"Original turn 2."}`),
		json.RawMessage(`{"type":"tool_use","id":"call-2","name":"submit_interactive_turn","input":{}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	turn1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "act 1", Narrative: "Original turn 1.",
		ModelContextMessages: []ModelContextMessage{
			{
				Role: "assistant", Content: "Original turn 1.",
				ToolCalls:            []ModelContextToolCall{{ID: "call-1", Type: "function", Function: ModelContextFunctionCall{Name: "submit_interactive_turn", Arguments: `{}`}}},
				ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: cont1},
			},
			{Role: "tool", ToolCallID: "call-1", ToolName: "submit_interactive_turn", Content: `{"ready":true}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{
		BranchID: "main", TurnID: turn1.ID, Narrative: "Edited turn 1.",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "act 2", Narrative: "Original turn 2.",
		ModelContextMessages: []ModelContextMessage{
			{
				Role: "assistant", Content: "Original turn 2.",
				ToolCalls:            []ModelContextToolCall{{ID: "call-2", Type: "function", Function: ModelContextFunctionCall{Name: "submit_interactive_turn", Arguments: `{}`}}},
				ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: cont2},
			},
			{Role: "tool", ToolCallID: "call-2", ToolName: "submit_interactive_turn", Content: `{"ready":true}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reloaded := NewStore(workspace)
	history, err := reloaded.ReadModelHistory(story.ID, StoryModelHistoryQuery{BranchID: "main", StartTurn: 0, EndTurn: 2})
	if err != nil {
		t.Fatal(err)
	}
	policy := toolresult.ContextPolicy{Enabled: true}
	t1Msgs := ModelTurnMessages(history.Turns[0], policy)
	t2Msgs := ModelTurnMessages(history.Turns[1], policy)
	if len(t1Msgs) != 3 || t1Msgs[1].Content != "Edited turn 1." {
		t.Fatalf("edited turn messages = %#v", t1Msgs)
	}
	if _, exists := t1Msgs[1].Extra[providers.ExtraKeyContinuation]; exists {
		t.Fatalf("edited turn retained stale continuation: %#v", t1Msgs[1].Extra)
	}
	if len(t2Msgs) != 3 || t2Msgs[1].Content != "Original turn 2." {
		t.Fatalf("unedited turn messages = %#v", t2Msgs)
	}
	if _, exists := t2Msgs[1].Extra[providers.ExtraKeyContinuation]; !exists {
		t.Fatal("unedited turn lost its provider continuation")
	}

	snap, err := reloaded.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	window, err := reloaded.ReadCanonicalWindow(context.Background(), story.ID, snap, 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 6 || window[1].Content != "Edited turn 1." {
		t.Fatalf("canonical window edited turn = %#v", window)
	}
	if _, exists := window[1].Extra[providers.ExtraKeyContinuation]; exists {
		t.Fatalf("canonical window retained stale continuation: %#v", window[1].Extra)
	}
	if _, exists := window[4].Extra[providers.ExtraKeyContinuation]; !exists {
		t.Fatal("canonical window dropped unedited turn continuation")
	}
}

func TestMigrateReleasedStoryContinuationJournalV080(t *testing.T) {
	workspace, novaDir := t.TempDir(), t.TempDir()
	store := NewStoreWithNovaDir(workspace, novaDir)
	story, err := store.CreateStory(CreateStoryRequest{Title: "v0.8.0 migration", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1",
	}
	contA, _ := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"rs_a","type":"reasoning","encrypted_content":"enc-a","summary":[]}`),
		json.RawMessage(`{"id":"msg_a","type":"message","role":"assistant","content":[{"type":"output_text","text":"Single-step prose."}]}`),
		json.RawMessage(`{"id":"fc_a","type":"function_call","call_id":"call-a","name":"submit_interactive_turn","arguments":"{}"}`),
	})
	contB, _ := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"msg_b","type":"message","role":"assistant","content":[{"type":"output_text","text":"Fallback prose."}]}`),
	})
	contC, _ := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"msg_c","type":"message","role":"assistant","content":[{"type":"output_text","text":"Plain prose."}]}`),
	})

	storyPath := store.storyPath(story.ID)
	meta, err := readStoryJournalHeader(storyPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	var rawProj noopStoryProjection
	rawJournal, err := conversationjournal.Open(
		context.Background(), storyPath,
		conversationjournal.Identity{ID: story.ID, Generation: storyJournalGeneration(meta)},
		&rawProj, conversationjournal.Options{},
	)
	if err != nil {
		t.Fatal(err)
	}
	appendLegacyTx := func(items ...any) {
		t.Helper()
		payloads := make([]json.RawMessage, 0, len(items))
		for _, item := range items {
			raw, marshalErr := json.Marshal(item)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			payloads = append(payloads, raw)
		}
		if _, appendErr := rawJournal.Append(context.Background(), conversationjournal.Guard{Cursor: rawJournal.Head().Cursor}, payloads...); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	branch := meta.Branches["main"]
	ts := "2026-11-18T12:00:00Z"

	// Case A: single-step tool-completed turn with duplicate turn_provider_continuation.
	var parentA any
	if branch.Head != "" {
		parentA = branch.Head
	}
	turnA := TurnEvent{
		V: schemaVersion, Type: StoryEventTypeTurn, ID: "ev_a", ParentID: parentA, BranchID: "main", Ts: ts,
		User: "u1", Narrative: "Single-step prose.",
		ModelContextMessages: []ModelContextMessage{
			{
				Role: "assistant", Content: "Single-step prose.",
				ToolCalls:            []ModelContextToolCall{{ID: "call-a", Type: "function", Function: ModelContextFunctionCall{Name: "submit_interactive_turn", Arguments: `{}`}}},
				ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: contA},
			},
			{Role: "tool", ToolCallID: "call-a", ToolName: "submit_interactive_turn", Content: `{"ready":true}`},
		},
	}
	mcContA, err := newModelContextProviderContinuationEvents(turnA.ID, "main", ts, turnA.ModelContextMessages)
	if err != nil {
		t.Fatal(err)
	}
	legacyContA := legacyProviderContinuationEvent{
		V: schemaVersion, Type: legacyStoryEventTypeProviderContinuation, ID: "tpc_a",
		ParentID: turnA.ID, BranchID: "main", Ts: ts, TurnID: turnA.ID,
		ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: contA},
	}
	branch.Head = turnA.ID
	meta.Branches["main"] = branch
	txA := append([]any{turnA}, mcContA...)
	txA = append(txA, legacyContA, meta)
	appendLegacyTx(txA...)

	// Case B: fallback turn (tool batch has no narrative candidate) + turn_provider_continuation.
	turnB := TurnEvent{
		V: schemaVersion, Type: StoryEventTypeTurn, ID: "ev_b", ParentID: turnA.ID, BranchID: "main", Ts: ts,
		User: "u2", Narrative: "Fallback prose.",
		ModelContextMessages: []ModelContextMessage{
			{Role: "assistant", Content: "", ToolCalls: []ModelContextToolCall{{ID: "call-b", Type: "function", Function: ModelContextFunctionCall{Name: "submit_interactive_turn", Arguments: `{}`}}}},
			{Role: "tool", ToolCallID: "call-b", ToolName: "submit_interactive_turn", Content: `{"ready":true}`},
		},
	}
	legacyContB := legacyProviderContinuationEvent{
		V: schemaVersion, Type: legacyStoryEventTypeProviderContinuation, ID: "tpc_b",
		ParentID: turnB.ID, BranchID: "main", Ts: ts, TurnID: turnB.ID,
		ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: contB},
	}
	branch.Head = turnB.ID
	meta.Branches["main"] = branch
	appendLegacyTx(turnB, legacyContB, meta)

	// Case C: plain text turn (no ModelContextMessages) + turn_provider_continuation + stale compaction record.
	turnC := TurnEvent{
		V: schemaVersion, Type: StoryEventTypeTurn, ID: "ev_c", ParentID: turnB.ID, BranchID: "main", Ts: ts,
		User: "u3", Narrative: "Plain prose.",
	}
	legacyContC := legacyProviderContinuationEvent{
		V: schemaVersion, Type: legacyStoryEventTypeProviderContinuation, ID: "tpc_c",
		ParentID: turnC.ID, BranchID: "main", Ts: ts, TurnID: turnC.ID,
		ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: contC},
	}
	staleCompaction := sessionjournal.Envelope{
		Type:     sessionjournal.RecordType,
		Key:      agentsession.Key{Namespace: "game", ID: story.ID + ":main"},
		Revision: 1,
		Kind:     "session.capability_set",
		Version:  1,
		Data:     json.RawMessage(`{"capability":"agent.compaction","state":{"id":"cmp-1","revision":1,"replacement_from":0,"replacement_to":4,"summary":"old summary"}}`),
	}
	branch.Head = turnC.ID
	meta.Branches["main"] = branch
	appendLegacyTx(turnC, legacyContC, staleCompaction, meta)
	if err := rawJournal.Close(); err != nil {
		t.Fatal(err)
	}

	// Cold reopen triggers backup-first migration.
	migrated := NewStoreWithNovaDir(workspace, novaDir)
	defer migrated.Close()
	history, err := migrated.ReadModelHistory(story.ID, StoryModelHistoryQuery{BranchID: "main", StartTurn: 0, EndTurn: 3})
	if err != nil {
		t.Fatal(err)
	}
	policy := toolresult.ContextPolicy{Enabled: true}
	msgsA := ModelTurnMessages(history.Turns[0], policy)
	msgsB := ModelTurnMessages(history.Turns[1], policy)
	msgsC := ModelTurnMessages(history.Turns[2], policy)

	// Case A: [user, assistant(submit, contA), tool] — no synthetic trailing assistant.
	if len(msgsA) != 3 || msgsA[1].Role != agentschema.Assistant || msgsA[2].Role != agentschema.ToolRole {
		t.Fatalf("migrated Case A messages = %#v", msgsA)
	}
	var decoded []json.RawMessage
	if matched, err := providers.DecodeContinuation(msgsA[1].Extra, modelConfig, &decoded); err != nil || !matched || len(decoded) != 3 {
		t.Fatalf("Case A lost continuation: matched=%t len=%d err=%v", matched, len(decoded), err)
	}
	// Case B: [user, assistant(submit), tool, assistant(fallback, contB)].
	if len(msgsB) != 4 || msgsB[3].Content != "Fallback prose." {
		t.Fatalf("migrated Case B messages = %#v", msgsB)
	}
	decoded = nil
	if matched, err := providers.DecodeContinuation(msgsB[3].Extra, modelConfig, &decoded); err != nil || !matched || len(decoded) != 1 || !strings.Contains(string(decoded[0]), "msg_b") {
		t.Fatalf("Case B lost continuation: matched=%t items=%s err=%v", matched, decoded, err)
	}
	// Case C: [user, assistant(plain, contC)].
	if len(msgsC) != 2 || msgsC[1].Content != "Plain prose." {
		t.Fatalf("migrated Case C messages = %#v", msgsC)
	}
	decoded = nil
	if matched, err := providers.DecodeContinuation(msgsC[1].Extra, modelConfig, &decoded); err != nil || !matched || len(decoded) != 1 || !strings.Contains(string(decoded[0]), "msg_c") {
		t.Fatalf("Case C lost continuation: matched=%t items=%s err=%v", matched, decoded, err)
	}

	rawAfter, err := os.ReadFile(migrated.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfter), legacyStoryEventTypeProviderContinuation) {
		t.Fatal("migrated journal still contains legacy turn_provider_continuation")
	}
	if !strings.Contains(string(rawAfter), `"session.capability_delete"`) {
		t.Fatal("migration did not clear stale agent.compaction after shrinking tool-completed turn")
	}
	backups, err := filepath.Glob(filepath.Join(novaDir, "backups", legacyStoryContinuationMigrationName, "*", "story-"+story.ID+".jsonl"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 verified migration backup, got %v (err=%v)", backups, err)
	}

	// Second open must be idempotent (no second backup, no rewrite).
	reopened := NewStoreWithNovaDir(workspace, novaDir)
	defer reopened.Close()
	if _, err := reopened.Snapshot(story.ID, "main"); err != nil {
		t.Fatal(err)
	}
	backupsAfter, err := filepath.Glob(filepath.Join(novaDir, "backups", legacyStoryContinuationMigrationName, "*", "story-"+story.ID+".jsonl"))
	if err != nil || len(backupsAfter) != 1 {
		t.Fatalf("migration was not idempotent, backups = %v (err=%v)", backupsAfter, err)
	}
}

type noopStoryProjection struct{}

func (*noopStoryProjection) Reset() error                            { return nil }
func (*noopStoryProjection) Apply(conversationjournal.Record) error  { return nil }
func (*noopStoryProjection) Checkpoint() (json.RawMessage, error)    { return json.RawMessage(`{}`), nil }
func (*noopStoryProjection) Restore(json.RawMessage) error           { return nil }
