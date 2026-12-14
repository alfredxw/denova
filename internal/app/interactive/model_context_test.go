package interactiveapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"denova/internal/agents"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationjournal"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/toolresult"
	"denova/internal/interactive"

	"github.com/alfredxw/denova/agent"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func assertGameCanonicalWindow(t *testing.T, c *Conversation) {
	t.Helper()
	full, err := c.CanonicalMessages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	full = agentcanonical.CanonicalContextStateOrder(full)
	archives := []*agenthistory.HistoryArchive{nil}
	if len(full) > 4 {
		archives = append(archives, &agenthistory.HistoryArchive{From: 1, To: len(full) - 2, Retained: []int{1, len(full) - 3}})
	}
	for _, archive := range archives {
		want, err := archive.SelectMessages(full)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.ReadCanonicalWindow(t.Context(), len(full), archive)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadCanonicalWindow mismatch: archive=%+v err=%v", archive, err)
		}
	}
}

func TestProviderContinuationAndToolResultSummaryRoundTrip(t *testing.T) {
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Continuation", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	mc := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1"}
	finalCont, err := providers.NewContinuation(mc, []json.RawMessage{
		json.RawMessage(`{"id":"r1","type":"reasoning","encrypted_content":"enc-final","summary":[]}`),
		json.RawMessage(`{"id":"m1","type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Door opens.","annotations":[]}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	toolCont, err := providers.NewContinuation(mc, []json.RawMessage{
		json.RawMessage(`{"id":"rt","type":"reasoning","encrypted_content":"enc-tool","summary":[]}`),
		json.RawMessage(`{"id":"c1","type":"function_call","call_id":"call-open","name":"open_gate","arguments":"{}"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.AppendTurnWithState(story.ID, interactive.AppendTurnWithStateRequest{
		BranchID: "main", User: "Open", Narrative: "Door opens.",
		FinalAssistant: &interactive.ModelContextMessage{Role: "assistant", Content: "Door opens.", ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: finalCont}},
		ModelContextMessages: []interactive.ModelContextMessage{
			{Role: "assistant", ToolCalls: []interactive.ModelContextToolCall{{ID: "call-open", Type: "function", Function: interactive.ModelContextFunctionCall{Name: "open_gate", Arguments: `{}`}}}, ProviderContinuation: map[string]any{providers.ExtraKeyContinuation: toolCont}},
			{Role: "tool", ToolCallID: "call-open", ToolName: "open_gate", Content: "opened"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	reloaded := interactive.NewStore(workspace)
	defer reloaded.Close()
	hist, err := reloaded.ReadModelHistory(story.ID, interactive.StoryModelHistoryQuery{BranchID: "main", StartTurn: 0, EndTurn: 1})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := BuildModelContextProjection(hist, nil, interactive.Snapshot{}, toolresult.ContextPolicy{Enabled: true}, agentrun.CycleIdentity{})
	if err != nil || len(proj.Messages) != 4 {
		t.Fatalf("projection = %d err=%v", len(proj.Messages), err)
	}
	var items []json.RawMessage
	if ok, err := providers.DecodeContinuation(proj.Messages[3].Extra, mc, &items); err != nil || !ok || !strings.Contains(string(items[0]), "enc-final") {
		t.Fatalf("final continuation lost: ok=%v err=%v", ok, err)
	}
	items = nil
	if ok, err := providers.DecodeContinuation(proj.Messages[1].Extra, mc, &items); err != nil || !ok || !strings.Contains(string(items[0]), "enc-tool") {
		t.Fatalf("tool continuation lost: ok=%v err=%v", ok, err)
	}
	snap, _ := reloaded.Snapshot(story.ID, "main")
	if raw, _ := json.Marshal(snap); strings.Contains(string(raw), "enc-final") || strings.Contains(string(raw), providers.ExtraKeyContinuation) {
		t.Fatalf("opaque provider continuation leaked into public snapshot")
	}
	assertGameCanonicalWindow(t, NewConversation(reloaded, "", workspace, story.ID, "main", "", 0, nil))

	// ToolResultSummary roundtrips cleanly through Story schema.
	rich := &agents.Message{
		Role: agents.RoleTool, Content: "bounded", ToolCallID: "c1", ToolName: "read",
		ToolResult: &agentschema.ToolResultSummary{
			Status: agentschema.ToolResultError, ModelTruncated: true, ResultRetention: agentschema.ToolResultProtected,
			ContextHints: &agentschema.ToolResultContextHints{
				ContextValue: agentschema.ToolResultContextDiscardable, SupersessionKey: "read:a.md",
				Recovery: agentschema.ToolResultRecoveryHint{Kind: agentschema.ToolResultRecoveryRead, ArtifactPath: ".denova/a.log", EstimatedBytes: 1024},
			},
			Artifacts: []agentschema.ToolArtifactRef{{ID: "a1", ReadablePath: ".denova/a.log", ContentType: "text/plain", EstimatedBytes: 1024, Complete: true}},
		},
	}
	icm, ok := interactiveContextMessageFromSchema(rich)
	if !ok {
		t.Fatal("interactiveContextMessageFromSchema returned false")
	}
	rtMsg := schemaMessagesFromInteractiveContext([]interactive.ModelContextMessage{icm})
	if len(rtMsg) != 1 || !reflect.DeepEqual(rtMsg[0].ToolResult, rich.ToolResult) {
		t.Fatalf("ToolResultSummary roundtrip mismatch: %+v", rtMsg)
	}
}

func TestGameCanonicalWindowBranchesVersionsAndPendingOrder(t *testing.T) {
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Window", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	var latest interactive.TurnEvent
	for i := range 10 {
		latest, err = store.AppendTurn(story.ID, interactive.AppendTurnRequest{
			BranchID: "main", User: fmt.Sprintf("req-%d", i), Narrative: fmt.Sprintf("nar-%d %s", i, strings.Repeat("body", 400)),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	fork, _ := store.CreateBranch(story.ID, interactive.CreateBranchRequest{ParentEventID: latest.ID, Title: "Fork"})
	_, _ = store.UpdateTurnNarrative(story.ID, interactive.UpdateTurnNarrativeRequest{BranchID: "main", TurnID: latest.ID, Narrative: "revised main"})
	ft, _ := store.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: fork.ID, User: "f-in", Narrative: "f-out"})
	rep, _, _ := store.AppendTurnWithState(story.ID, interactive.AppendTurnWithStateRequest{BranchID: fork.ID, ReplaceTurnID: ft.ID, User: "f-in", Narrative: "f-regen"})
	_ = store.SwitchTurnVersion(story.ID, interactive.SwitchTurnVersionRequest{BranchID: fork.ID, TurnID: rep.ID, VersionTurnID: ft.ID})
	path := fmt.Sprintf("%s/interactive/story/story-%s.jsonl", workspace, story.ID)
	_ = store.Close()
	canonical, _ := os.ReadFile(path)

	for _, mode := range []string{"valid", "missing", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "missing" {
				_ = os.Remove(conversationjournal.SidecarPath(path))
			} else if mode == "corrupt" {
				_ = os.WriteFile(conversationjournal.SidecarPath(path), []byte(`{"broken":true}`), 0o600)
			}
			cold := interactive.NewStore(workspace)
			defer cold.Close()
			for _, bid := range []string{"main", fork.ID} {
				c := NewConversation(cold, "", workspace, story.ID, bid, "", 0, nil)
				assertGameCanonicalWindow(t, c)
				full, _ := c.CanonicalMessages(t.Context())
				if _, err := c.ReadCanonicalWindow(t.Context(), len(full)+1, nil); err == nil {
					t.Fatal("stale message count accepted")
				}
			}
			assertGameCanonicalWindow(t, NewConversation(cold, "", workspace, story.ID, fork.ID, "", 0, nil).WithRegenerateTarget(ft.ID))
			if after, _ := os.ReadFile(path); !bytes.Equal(after, canonical) {
				t.Fatal("window recovery mutated canonical Story JSONL")
			}
		})
	}

	// Delayed & pending input ordering preserved across cold reopen.
	st2 := interactive.NewStore(t.TempDir())
	defer st2.Close()
	s2, _ := st2.CreateStory(interactive.CreateStoryRequest{Title: "Pending", StoryTellerID: "classic"})
	accept := func(cmd string) interactive.DomainCommitIdentity {
		id := interactive.DomainCommitIdentity{CommandID: cmd, OperationID: "op-" + cmd, Cycle: 1}
		in, _ := interactive.NewPlayerInputIntent(id, "main", "in-"+cmd)
		_, _ = st2.CommitPlayerInput(s2.ID, in)
		batch, _ := interactive.NewAgentContextBatchIntent(id, "main", 0, []interactive.ModelContextMessage{
			{Role: "assistant", ToolCalls: []interactive.ModelContextToolCall{{ID: "c1", Type: "function", Function: interactive.ModelContextFunctionCall{Name: "read", Arguments: `{}`}}}},
			{Role: "tool", ToolCallID: "c1", Content: "ev-" + cmd},
		})
		_, _ = st2.AppendModelContextBatch(s2.ID, batch)
		return id
	}
	accept("p1")
	_, _ = st2.AppendTurn(s2.ID, interactive.AppendTurnRequest{BranchID: "main", User: "mid", Narrative: "mid-ans"})
	cur := accept("p2")
	_, _, _ = st2.AppendTurnWithState(s2.ID, interactive.AppendTurnWithStateRequest{
		BranchID: "main", User: "in-p2", Narrative: "cur-ans", AgentCommandID: cur.CommandID, AgentOperationID: cur.OperationID, AgentCycle: cur.Cycle,
	})
	assertGameCanonicalWindow(t, NewConversation(st2, "", st2.Root(), s2.ID, "main", "", 0, nil))
}

func TestCanonicalCommitterAttachmentsAndIdempotentCycleBinding(t *testing.T) {
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	defer store.Close()
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Committer", Origin: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	c := NewConversation(store, t.TempDir(), workspace, story.ID, "main", "Inspect map", story.ReplyTargetChars, nil)
	ident := agentrun.CycleIdentity{CommandID: "att-cmd", OperationID: "att-op", Cycle: 1}
	c.BindAgentCycleIdentity(ident)
	committer, err := NewCanonicalCommitter(CanonicalCommitterConfig{Conversation: c})
	if err != nil {
		t.Fatal(err)
	}
	att := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "map.png", MediaType: "image/png", Size: 8, Path: "/state/map.png", SHA256: "digest"}
	if _, err := committer.MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{
		Identity: agentcanonical.CommitIdentity{CommandID: "att-cmd", RunID: "att-op", Cycle: 1, Stage: agentcanonical.CommitInput},
		Hash:     "h1", Input: agent.Input{Text: "Inspect map", Attachments: []agentschema.Attachment{att}},
	}); err != nil {
		t.Fatal(err)
	}
	snap, _ := store.Snapshot(story.ID, "")
	if len(snap.PendingPlayerInputs) != 1 || snap.PendingPlayerInputs[0].Attachments[0] != att {
		t.Fatalf("canonical input lost attachment: %+v", snap.PendingPlayerInputs)
	}
	assembled, err := c.AssembleModelContext(context.Background(), "Inspect map", agentcontext.ModelContextInput{
		UserMessage: "Inspect map", Attachments: []agentschema.Attachment{att}, Budget: c.ModelContextBudget(),
	})
	if err != nil || len(assembled.Messages[len(assembled.Messages)-1].Attachments) != 1 {
		t.Fatalf("assembled model input lost attachment: %v", err)
	}
	// Re-binding the same cycle identity retains pending interruption state.
	c.BindAgentCycleIdentity(ident)
	if err := c.MarkInterrupted("Inspect map", "Halfway prose", agentrun.AbortReasonUserRequested); err != nil {
		t.Fatal(err)
	}
	if p := c.PendingInterruption(); p == nil || p.UserMessage != "Inspect map" || p.AssistantContent != "Halfway prose" {
		t.Fatalf("pending interruption lost: %+v", p)
	}
}
