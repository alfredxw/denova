package interactiveapp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentexecution "denova/internal/agents/execution"
	agentinteractive "denova/internal/agents/interactive"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"
	"denova/internal/interactive"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	sdkexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

type scriptedContinuationModel struct {
	mu        sync.Mutex
	responses []*agentschema.Message
	inputs    [][]*agentschema.Message
}

func (m *scriptedContinuationModel) Generate(_ context.Context, input []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inputs = append(m.inputs, agentschema.CloneMessages(input))
	next := m.responses[0].Clone()
	m.responses = m.responses[1:]
	return next, nil
}

func (m *scriptedContinuationModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
}

func TestGameToolCompletedTurnsDoNotDuplicateOrCorruptProviderContinuation(t *testing.T) {
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1",
	}
	validSubmitArgs := `{"state_changes":[{"op":"replace","actor_id":"story","field_id":"当前事件","value":"Opening scene"}],"choices":["Enter","Wait","Inspect","Listen","Leave"]}`

	for _, mode := range []string{"single-step", "two-step"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			workspace, dataDir := t.TempDir(), t.TempDir()
			registry := project.NewRegistry(dataDir)
			record, err := registry.Add(workspace, project.TypeGeneral, "Continuation "+mode)
			if err != nil {
				t.Fatal(err)
			}
			store := interactive.NewStoreWithNovaDir(workspace, dataDir)
			defer store.Close()
			story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Cont " + mode, StoryTellerID: "classic"})
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Workspace: workspace, ProjectID: record.ID}
			seed := NewConversation(store, dataDir, workspace, story.ID, "main", "Begin", 800, cfg)
			submitTestTurnResult(t, seed, "Begin", "Establish the scene")
			if err := commitInteractiveAssistantForTest(t, seed, "The gate stands before you.", ""); err != nil {
				t.Fatal(err)
			}

			var turn1Responses []*agentschema.Message
			if mode == "single-step" {
				cont, err := providers.NewContinuation(modelConfig, []json.RawMessage{
					json.RawMessage(`{"id":"rs_single","type":"reasoning","encrypted_content":"enc-single","summary":[]}`),
					json.RawMessage(`{"id":"msg_single","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Turn one prose.","annotations":[]}]}`),
					json.RawMessage(`{"id":"fc_single","type":"function_call","call_id":"call-submit-1","name":"submit_interactive_turn","arguments":"{}"}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				m1 := agentschema.AssistantMessage("Turn one prose.", []agentschema.ToolCall{{
					ID: "call-submit-1", Type: "function",
					Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: validSubmitArgs},
				}})
				m1.Extra = map[string]any{providers.ExtraKeyContinuation: cont}
				turn1Responses = []*agentschema.Message{m1}
			} else {
				proseCont, err := providers.NewContinuation(modelConfig, []json.RawMessage{
					json.RawMessage(`{"id":"rs_prose","type":"reasoning","encrypted_content":"enc-prose","summary":[]}`),
					json.RawMessage(`{"id":"msg_prose","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Turn one prose.","annotations":[]}]}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				toolCont, err := providers.NewContinuation(modelConfig, []json.RawMessage{
					json.RawMessage(`{"id":"fc_only","type":"function_call","call_id":"call-submit-2","name":"submit_interactive_turn","arguments":"{}"}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				m1 := agentschema.AssistantMessage("Turn one prose.", nil)
				m1.Extra = map[string]any{providers.ExtraKeyContinuation: proseCont}
				m2 := agentschema.AssistantMessage("", []agentschema.ToolCall{{
					ID: "call-submit-2", Type: "function",
					Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: validSubmitArgs},
				}})
				m2.Extra = map[string]any{providers.ExtraKeyContinuation: toolCont}
				turn1Responses = []*agentschema.Message{m1, m2}
			}
			turn2Response := agentschema.AssistantMessage("Turn two prose.", []agentschema.ToolCall{{
				ID: "call-submit-next", Type: "function",
				Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: validSubmitArgs},
			}})

			model := &scriptedContinuationModel{responses: append(turn1Responses, turn2Response)}
			newCycle := func(req agentchat.ChatRequest) agentexecution.Cycle {
				conv := NewConversation(store, dataDir, workspace, story.ID, "main", req.Message, 800, cfg)
				contextSource, err := agentlifecycle.NewProjectInstructionsContextSource(cfg, agentrun.AgentKindInteractiveStory, book.NewState(workspace))
				if err != nil {
					t.Fatal(err)
				}
				defs, err := producttools.NewInteractiveTurn(producttools.InteractiveContext{
					Store: store, StoryID: story.ID, BranchID: "main",
					RequestTurnCompletion: agentinteractive.RequestTurnCompletion,
					SubmitTurnResult:      conv.SubmitTurnResult,
				})
				if err != nil {
					t.Fatal(err)
				}
				toolset, err := agenttool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.test.cont", Version: 1}, defs...)
				if err != nil {
					t.Fatal(err)
				}
				protocol := agentinteractive.NewTurnProtocolMiddleware(agentinteractive.InteractiveStoryToolContext{
					TurnResultReady:        conv.InteractiveNarrativeReady,
					LoadNarrativeCandidate: conv.LoadAgentNarrativeCandidate,
				})
				return agentexecution.Cycle{
					Definition: agent.Definition{
						Key: "test.game-cont", Name: "game", Model: model, Tools: toolset, Context: contextSource,
						Permission:    agentpermission.FullAccess(),
						ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.test.cont", Version: 1},
						Execution:     sdkexecution.ExecutionPolicy{ModelMaxAttempts: 1},
						Middlewares:   []agentmiddleware.Middleware{protocol},
					},
					Conversation: conv, Request: req,
					Options: agentrun.Options{
						AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: record.ID,
						StoryID: story.ID, BranchID: "main", Workspace: workspace, Mode: "interactive",
					},
				}
			}
			startRuntime := func() *agentexecution.Runtime {
				journalStore, err := canonicalstore.New(dataDir, registry)
				if err != nil {
					t.Fatal(err)
				}
				rt, err := agentexecution.NewAgentRuntime(ctx, dataDir,
					agentexecution.WithSessionStore(journalStore),
					agentexecution.WithProfiles(publicGameTestProfile{prepare: func(_ context.Context, r agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
						return newCycle(r.Request), nil
					}}),
					agentexecution.WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }),
				)
				if err != nil {
					t.Fatal(err)
				}
				return rt
			}

			rt1 := startRuntime()
			op1, err := rt1.Start(ctx, agentexecution.StartRequest{Cycle: newCycle(agentchat.ChatRequest{CommandID: "cmd-1", Message: "Open"})})
			if err != nil {
				t.Fatal(err)
			}
			if outcome := op1.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
				t.Fatalf("turn 1 failed: %+v", outcome)
			}
			if err := rt1.Close(ctx); err != nil {
				t.Fatal(err)
			}

			storyRaw, err := os.ReadFile(filepath.Join(workspace, "interactive", "story", "story-"+story.ID+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(storyRaw), `"turn_provider_continuation"`) {
				t.Fatal("story journal wrote legacy turn_provider_continuation event")
			}

			// Cold restart before turn 2 to verify canonical journal reload matches live transcript.
			rt2 := startRuntime()
			defer rt2.Close(context.Background())
			op2, err := rt2.Start(ctx, agentexecution.StartRequest{Cycle: newCycle(agentchat.ChatRequest{CommandID: "cmd-2", Message: "Step inside"})})
			if err != nil {
				t.Fatal(err)
			}
			if outcome := op2.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
				t.Fatalf("turn 2 failed: %+v", outcome)
			}

			turn2Input := model.inputs[len(model.inputs)-1]
			proseCount := 0
			seenItemIDs := make(map[string]bool)
			for _, msg := range turn2Input {
				if msg == nil || msg.Role != agentschema.Assistant {
					continue
				}
				if strings.Contains(msg.Content, "Turn one prose.") {
					proseCount++
				}
				var rawItems []json.RawMessage
				matched, err := providers.DecodeContinuation(msg.Extra, modelConfig, &rawItems)
				if err != nil {
					t.Fatal(err)
				}
				if !matched {
					continue
				}
				retainedCount := 0
				for _, raw := range rawItems {
					var item struct {
						ID     string `json:"id"`
						Type   string `json:"type"`
						CallID string `json:"call_id"`
					}
					if err := json.Unmarshal(raw, &item); err != nil {
						t.Fatal(err)
					}
					if item.Type == "function_call" {
						keep := false
						for _, call := range msg.ToolCalls {
							if call.ID == item.CallID {
								keep = true
								break
							}
						}
						if !keep {
							continue
						}
					}
					retainedCount++
					if item.ID != "" {
						if seenItemIDs[item.ID] {
							t.Fatalf("duplicate Responses continuation item id %q replayed on turn 2", item.ID)
						}
						seenItemIDs[item.ID] = true
					}
				}
				if retainedCount == 0 {
					t.Fatalf("two-step turn replayed an assistant message whose continuation filtered to zero items: %#v", msg)
				}
			}
			if proseCount != 1 {
				t.Fatalf("turn 1 prose appeared %d times in turn 2 input, want 1", proseCount)
			}
			if mode == "single-step" {
				if !seenItemIDs["rs_single"] || !seenItemIDs["msg_single"] || !seenItemIDs["fc_single"] {
					t.Fatalf("single-step turn lost expected continuation IDs: %v", seenItemIDs)
				}
			} else {
				if !seenItemIDs["rs_prose"] || !seenItemIDs["msg_prose"] || !seenItemIDs["fc_only"] {
					t.Fatalf("two-step turn lost expected continuation IDs: %v", seenItemIDs)
				}
			}
		})
	}
}
