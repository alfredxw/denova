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
	// Exact retry is idempotent; conflicting payload fails.
	if dup, err := store.CommitPlayerInput(story.ID, PlayerInputIntent{Identity: id1, BranchID: "main", Text: "Inspect lock", Hash: receipt.Hash}); err != nil || dup.Revision != receipt.Revision {
		t.Fatalf("idempotent CommitPlayerInput failed: %#v err=%v", dup, err)
	}
	badIntent, _ := NewPlayerInputIntent(id1, "main", "Different input")
	if _, err := store.CommitPlayerInput(story.ID, badIntent); !errors.Is(err, ErrPlayerInputIdentityConflict) {
		t.Fatalf("expected input conflict, got %v", err)
	}

	// Append model context batch with opaque provider continuation; branch head must NOT move.
	cont := map[string]any{providers.ExtraKeyContinuation: map[string]any{"sig": "opaque-123"}}
	batchMsgs := []ModelContextMessage{
		{Role: "assistant", Content: "Checking...", ToolCalls: []ModelContextToolCall{{ID: "call-1", Type: "function", Function: ModelContextFunctionCall{Name: "read_lore", Arguments: `{}`}}}, ProviderContinuation: cont},
		{Role: "tool", ToolCallID: "call-1", ToolName: "read_lore", Content: "rusty latch"},
	}
	intents, err := NewModelContextBatchIntents(id1, "main", 0, batchMsgs)
	if err != nil || len(intents) != 1 {
		t.Fatalf("NewModelContextBatchIntents = %d err=%v", len(intents), err)
	}
	bReceipt, err := store.AppendModelContextBatch(story.ID, intents[0])
	if err != nil || bReceipt.Revision == "" {
		t.Fatalf("AppendModelContextBatch failed: %v", err)
	}
	snap := mustSnapshot(t, store, story.ID, "main")
	if snap.TurnCount != 0 || len(snap.PendingPlayerInputs) != 1 || len(snap.PendingModelContextBatches) != 1 {
		t.Fatalf("pending snapshot = turns:%d inputs:%d batches:%d", snap.TurnCount, len(snap.PendingPlayerInputs), len(snap.PendingModelContextBatches))
	}
	if snap.PendingModelContextBatches[0].Messages[0].ProviderContinuation == nil {
		t.Fatal("expected provider continuation hydrated on pending batch")
	}

	// Commit final turn consuming pending input & batch; retry is idempotent; conflicting payload fails.
	req := AppendTurnWithStateRequest{
		BranchID: "main", User: "Inspect lock", Narrative: "The latch snaps open.",
		AgentCommandID: id1.CommandID, AgentOperationID: id1.OperationID, AgentCycle: id1.Cycle,
		FinalAssistant: &ModelContextMessage{Role: "assistant", Content: "The latch snaps open.", ProviderContinuation: cont},
	}
	turn, _, err := store.AppendTurnWithState(story.ID, req)
	if err != nil {
		t.Fatalf("AppendTurnWithState failed: %v", err)
	}
	again, _, err := store.AppendTurnWithState(story.ID, req)
	if err != nil || again.ID != turn.ID {
		t.Fatalf("idempotent AppendTurnWithState = %q want %q err=%v", again.ID, turn.ID, err)
	}
	conflictReq := req
	conflictReq.Narrative = "Mutated."
	if _, _, err := store.AppendTurnWithState(story.ID, conflictReq); !errors.Is(err, ErrAgentTurnIdentityConflict) {
		t.Fatalf("expected agent turn identity conflict, got %v", err)
	}

	// ExpectedParentID conflict & terminal branch lock.
	stale := "ev_wrong"
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", ExpectedParentID: &stale, User: "Stale", Narrative: "No."}); !errors.Is(err, ErrStoryContextRevisionConflict) {
		t.Fatalf("expected stale parent conflict, got %v", err)
	}
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "End", Narrative: "Curtain falls.",
		TerminalOutcome: &TerminalOutcome{Terminal: true, Type: "good_end", Reason: "done"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", User: "After end", Narrative: "No."}); err == nil {
		t.Fatal("expected terminal branch rejection")
	}
}

func TestTurnDraftInterruptionAbandonmentAndHistoricalResolvedInputs(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Lifecycle"})

	// First cycle interrupted with draft and model context batch, then abandoned.
	idA := DomainCommitIdentity{CommandID: "cmd-a", OperationID: "op-a", Cycle: 1}
	inA := commitCycleInput(t, store, story.ID, "main", idA, "Check vault")
	draft := TurnDraft{
		Identity: idA, Narrative: "Half-written...", NarrativeSource: "complete_model_response",
		DisplayEvents: []DisplayEvent{{ID: "d1", Role: "thinking", Content: "hmm"}},
	}
	if err := store.SaveTurnDraft(story.ID, "main", draft, nil); err != nil {
		t.Fatalf("SaveTurnDraft failed: %v", err)
	}
	loaded, found, err := store.LoadTurnDraft(story.ID, "main", idA)
	if err != nil || !found || loaded.Narrative != draft.Narrative {
		t.Fatalf("LoadTurnDraft = %#v found=%t err=%v", loaded, found, err)
	}
	if _, err := store.MarkTurnInterrupted(story.ID, "main", inA.Event.ID, "Check vault", "Half-written...", "paused"); err != nil {
		t.Fatalf("MarkTurnInterrupted failed: %v", err)
	}
	if intr, err := store.PendingTurnInterruption(story.ID, "main"); err != nil || intr == nil || intr.PlayerInputID != inA.Event.ID {
		t.Fatalf("PendingTurnInterruption = %#v err=%v", intr, err)
	}
	if err := store.AbandonPendingTurn(story.ID, "main", inA.Event.ID); err != nil {
		t.Fatalf("AbandonPendingTurn failed: %v", err)
	}
	if intr, err := store.PendingTurnInterruption(story.ID, "main"); err != nil || intr != nil {
		t.Fatalf("expected interruption cleared after abandon, got %#v err=%v", intr, err)
	}

	// Second cycle interrupted (NOT abandoned), then closed by a third cycle's committed Turn -> preserved in ResolvedPlayerInputContexts!
	idB := DomainCommitIdentity{CommandID: "cmd-b", OperationID: "op-b", Cycle: 1}
	inB := commitCycleInput(t, store, story.ID, "main", idB, "Listen at door")
	idC := DomainCommitIdentity{CommandID: "cmd-c", OperationID: "op-c", Cycle: 1}
	inCIntent, _ := NewPlayerInputIntent(idC, "main", "Kick door open")
	inCIntent, _ = inCIntent.WithContextOnly()
	if _, err := store.CommitPlayerInput(story.ID, inCIntent); err != nil {
		t.Fatal(err)
	}
	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Kick door open", Narrative: "The door splinters.",
		AgentCommandID: idC.CommandID, AgentOperationID: idC.OperationID, AgentCycle: idC.Cycle,
	})
	if err != nil {
		t.Fatalf("AppendTurnWithState closing historical input failed: %v", err)
	}
	if !turn.UserContextOnly || len(turn.ResolvedPlayerInputContexts) != 1 || turn.ResolvedPlayerInputContexts[0].Input.ID != inB.Event.ID {
		t.Fatalf("unexpected resolved contexts: context_only=%t resolved=%#v", turn.UserContextOnly, turn.ResolvedPlayerInputContexts)
	}
	// Context-only turn uses Narrative (not hidden User instruction) for PlotNode title.
	snap := mustSnapshot(t, store, story.ID, "main")
	if len(snap.Graph.Nodes) != 1 || strings.Contains(snap.Graph.Nodes[0].Title, "Kick door") {
		t.Fatalf("context-only user text leaked into graph title: %#v", snap.Graph.Nodes)
	}
}

func TestReadModelHistoryCanonicalWindowAndHeadEpoch(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Model Window"})
	ctx := context.Background()

	head0, err := store.CanonicalHistoryHead(ctx, story.ID, "main")
	if err != nil || head0.Revision != "empty" {
		t.Fatalf("initial head = %#v err=%v", head0, err)
	}
	var turns []TurnEvent
	for i := 0; i < 4; i++ {
		turns = append(turns, appendSimpleTurn(t, store, story.ID, "main", fmt.Sprintf("Action %d", i), fmt.Sprintf("Scene %d.", i)))
	}
	head1, err := store.CanonicalHistoryHead(ctx, story.ID, "main")
	if err != nil || head1.Identity != head0.Identity || head1.Revision != turns[3].ID {
		t.Fatalf("append head = %#v, want same identity %q", head1, head0.Identity)
	}
	// Creator narrative revision changes epoch identity.
	if _, err := store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: turns[3].ID, Narrative: "Edited scene 3."}); err != nil {
		t.Fatal(err)
	}
	head2, err := store.CanonicalHistoryHead(ctx, story.ID, "main")
	if err != nil || head2.Identity == head1.Identity {
		t.Fatalf("expected epoch identity change after narrative edit: before=%#v after=%#v", head1, head2)
	}

	// ReadModelHistory returns exact slice and ReadCanonicalWindow matches after index rebuild.
	mh, err := store.ReadModelHistory(story.ID, StoryModelHistoryQuery{BranchID: "main", StartTurn: 1, EndTurn: 4})
	if err != nil || len(mh.Turns) != 3 || mh.TotalTurns != 4 || mh.Turns[2].Narrative != "Edited scene 3." || !mh.Turns[2].NarrativeRevised {
		t.Fatalf("ReadModelHistory = %#v err=%v", mh, err)
	}
	_ = store.Close()
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	snap := mustSnapshot(t, store, story.ID, "main")
	msgs, err := store.ReadCanonicalWindow(ctx, story.ID, snap, 8, nil)
	if err != nil || len(msgs) != 8 || msgs[7].Role != agentschema.Assistant || msgs[7].Content != "Edited scene 3." {
		t.Fatalf("ReadCanonicalWindow = len:%d last:%v err=%v", len(msgs), msgs[len(msgs)-1], err)
	}
}
