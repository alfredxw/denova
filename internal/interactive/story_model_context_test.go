package interactive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"denova/internal/agents/conversationjournal"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestPlayerInputModelContextBatchAndDurableTurnIdempotency(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Durable Cycle"})
	id1 := DomainCommitIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	receipt := commitCycleInput(t, store, story.ID, "main", id1, "Inspect lock")
	if dup, err := store.CommitPlayerInput(story.ID, PlayerInputIntent{Identity: id1, BranchID: "main", Text: "Inspect lock", Hash: receipt.Hash}); err != nil || dup.Revision != receipt.Revision {
		t.Fatalf("idempotent CommitPlayerInput failed: %#v err=%v", dup, err)
	}
	if _, err := store.CommitPlayerInput(story.ID, ok(NewPlayerInputIntent(id1, "main", "Different input"))(t)); !errors.Is(err, ErrPlayerInputIdentityConflict) {
		t.Fatalf("expected input conflict, got %v", err)
	}

	cont := map[string]any{providers.ExtraKeyContinuation: map[string]any{"sig": "opaque-123"}}
	intents := ok(NewModelContextBatchIntents(id1, "main", 0, []ModelContextMessage{
		{Role: "assistant", Content: "Checking...", ToolCalls: []ModelContextToolCall{{ID: "call-1", Type: "function", Function: ModelContextFunctionCall{Name: "read_lore", Arguments: `{}`}}}, ProviderContinuation: cont},
		{Role: "tool", ToolCallID: "call-1", ToolName: "read_lore", Content: "rusty latch"},
	}))(t)
	if len(intents) != 1 || ok(store.AppendModelContextBatch(story.ID, intents[0]))(t).Revision == "" {
		t.Fatal("AppendModelContextBatch failed")
	}
	if snap := mustSnapshot(t, store, story.ID, "main"); snap.TurnCount != 0 || len(snap.PendingPlayerInputs) != 1 || len(snap.PendingModelContextBatches) != 1 || snap.PendingModelContextBatches[0].Messages[0].ProviderContinuation == nil {
		t.Fatalf("pending snapshot mismatch: %+v", snap)
	}

	req := AppendTurnWithStateRequest{
		BranchID: "main", User: "Inspect lock", Narrative: "The latch snaps open.",
		AgentCommandID: id1.CommandID, AgentOperationID: id1.OperationID, AgentCycle: id1.Cycle,
		FinalAssistant: &ModelContextMessage{Role: "assistant", Content: "The latch snaps open.", ProviderContinuation: cont},
	}
	turn, _, err := store.AppendTurnWithState(story.ID, req)
	must(t, err)
	if again, _, err := store.AppendTurnWithState(story.ID, req); err != nil || again.ID != turn.ID {
		t.Fatalf("idempotent AppendTurnWithState = %q want %q err=%v", again.ID, turn.ID, err)
	}
	conflictReq := req
	conflictReq.Narrative = "Mutated."
	if _, _, err := store.AppendTurnWithState(story.ID, conflictReq); !errors.Is(err, ErrAgentTurnIdentityConflict) {
		t.Fatalf("expected agent turn identity conflict, got %v", err)
	}
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", ExpectedParentID: strPtr("ev_wrong"), User: "Stale", Narrative: "No."}); !errors.Is(err, ErrStoryContextRevisionConflict) {
		t.Fatalf("expected stale parent conflict, got %v", err)
	}
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", User: "End", Narrative: "Curtain falls.", TerminalOutcome: &TerminalOutcome{Terminal: true, Type: "good_end", Reason: "done"}})
	must(t, err)
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", User: "After end", Narrative: "No."}); err == nil {
		t.Fatal("expected terminal branch rejection")
	}
}

func TestTurnDraftInterruptionAbandonmentAndHistoricalResolvedInputs(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Lifecycle"})

	idA := DomainCommitIdentity{CommandID: "cmd-a", OperationID: "op-a", Cycle: 1}
	inA := commitCycleInput(t, store, story.ID, "main", idA, "Check vault")
	draft := TurnDraft{Identity: idA, Narrative: "Half-written...", NarrativeSource: "complete_model_response", DisplayEvents: []DisplayEvent{{ID: "d1", Role: "thinking", Content: "hmm"}}}
	must(t, store.SaveTurnDraft(story.ID, "main", draft, nil))
	if loaded, found, err := store.LoadTurnDraft(story.ID, "main", idA); err != nil || !found || loaded.Narrative != draft.Narrative {
		t.Fatalf("LoadTurnDraft = %#v found=%t err=%v", loaded, found, err)
	}
	ok(store.MarkTurnInterrupted(story.ID, "main", inA.Event.ID, "Check vault", "Half-written...", "paused"))(t)
	if intr := ok(store.PendingTurnInterruption(story.ID, "main"))(t); intr == nil || intr.PlayerInputID != inA.Event.ID {
		t.Fatalf("PendingTurnInterruption = %#v", intr)
	}
	must(t, store.AbandonPendingTurn(story.ID, "main", inA.Event.ID))
	if intr := ok(store.PendingTurnInterruption(story.ID, "main"))(t); intr != nil {
		t.Fatalf("expected interruption cleared after abandon, got %#v", intr)
	}

	idB, idC := DomainCommitIdentity{CommandID: "cmd-b", OperationID: "op-b", Cycle: 1}, DomainCommitIdentity{CommandID: "cmd-c", OperationID: "op-c", Cycle: 1}
	inB := commitCycleInput(t, store, story.ID, "main", idB, "Listen at door")
	ok(store.CommitPlayerInput(story.ID, ok(ok(NewPlayerInputIntent(idC, "main", "Kick door open"))(t).WithContextOnly())(t)))(t)
	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Kick door open", Narrative: "The door splinters.",
		AgentCommandID: idC.CommandID, AgentOperationID: idC.OperationID, AgentCycle: idC.Cycle,
	})
	must(t, err)
	if !turn.UserContextOnly || len(turn.ResolvedPlayerInputContexts) != 1 || turn.ResolvedPlayerInputContexts[0].Input.ID != inB.Event.ID {
		t.Fatalf("unexpected resolved contexts: context_only=%t resolved=%#v", turn.UserContextOnly, turn.ResolvedPlayerInputContexts)
	}
	if snap := mustSnapshot(t, store, story.ID, "main"); len(snap.Graph.Nodes) != 1 || strings.Contains(snap.Graph.Nodes[0].Title, "Kick door") {
		t.Fatalf("context-only user text leaked into graph title: %#v", snap.Graph.Nodes)
	}
}

func TestReadModelHistoryCanonicalWindowAndHeadEpoch(t *testing.T) {
	store, ctx := newTestStore(t), context.Background()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Model Window"})
	head0 := ok(store.CanonicalHistoryHead(ctx, story.ID, "main"))(t)
	if head0.Revision != "empty" {
		t.Fatalf("initial head = %#v", head0)
	}
	var turns []TurnEvent
	for i := range 4 {
		turns = append(turns, appendSimpleTurn(t, store, story.ID, "main", fmt.Sprintf("Action %d", i), fmt.Sprintf("Scene %d.", i)))
	}
	if head1 := ok(store.CanonicalHistoryHead(ctx, story.ID, "main"))(t); head1.Identity != head0.Identity || head1.Revision != turns[3].ID {
		t.Fatalf("append head = %#v, want same identity %q", head1, head0.Identity)
	}
	ok(store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: turns[3].ID, Narrative: "Edited scene 3."}))(t)
	if head2 := ok(store.CanonicalHistoryHead(ctx, story.ID, "main"))(t); head2.Identity == head0.Identity {
		t.Fatalf("expected epoch identity change after narrative edit: %#v", head2)
	}
	if mh := ok(store.ReadModelHistory(story.ID, StoryModelHistoryQuery{BranchID: "main", StartTurn: 1, EndTurn: 4}))(t); len(mh.Turns) != 3 || mh.TotalTurns != 4 || mh.Turns[2].Narrative != "Edited scene 3." || !mh.Turns[2].NarrativeRevised {
		t.Fatalf("ReadModelHistory = %#v", mh)
	}
	_ = store.Close()
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	if msgs := ok(store.ReadCanonicalWindow(ctx, story.ID, mustSnapshot(t, store, story.ID, "main"), 8, nil))(t); len(msgs) != 8 || msgs[7].Role != agentschema.Assistant || msgs[7].Content != "Edited scene 3." {
		t.Fatalf("ReadCanonicalWindow = len:%d last:%v", len(msgs), msgs[len(msgs)-1])
	}
}
